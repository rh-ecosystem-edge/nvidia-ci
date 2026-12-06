"""Public API lookup for precompiled GPU driver images."""

from __future__ import annotations

import re
from collections.abc import Iterator
from typing import Any

import requests

from common.utils import logger

RELEASE_CONTROLLER_ARCHITECTURES = {"amd64", "arm64", "ppc64le", "s390x"}
RELEASE_CONTROLLER_URL = (
    "https://{architecture}.ocp.releases.ci.openshift.org/api/v1/"
    "releasestream/{stream}/release/{version}"
)
PYXIS_REPOSITORY_IMAGES_URL = (
    "https://catalog.redhat.com/api/containers/v1/repositories/registry/"
    "registry.access.redhat.com/repository/{repository}/images"
)
DEFAULT_OS_STREAMS = {
    "4": "rhel-coreos",
    "5": "rhel-coreos-10",
}
GPU_DRIVER_NAMESPACE = "nvidia"
PAGE_SIZE = 100
REQUEST_TIMEOUT_SEC = 30

EL_MAJOR_RE = re.compile(r"\.el(\d+)")
RHEL_VERSION_RE = re.compile(r"\.el(?P<major>\d+)_(?P<minor>\d+)")


def _get_json(url: str, params: dict[str, Any] | None = None) -> dict[str, Any]:
    response = requests.get(url, params=params, timeout=REQUEST_TIMEOUT_SEC)
    response.raise_for_status()
    return response.json()


def architecture_suffix(architecture: str) -> str:
    return {"amd64": "x86_64", "arm64": "aarch64"}.get(architecture, architecture)


def release_controller_url(ocp_patch: str, architecture: str) -> str:
    if architecture not in RELEASE_CONTROLLER_ARCHITECTURES:
        raise ValueError(f"unsupported release-controller architecture: {architecture}")

    major = ocp_patch.split(".", 1)[0]
    return RELEASE_CONTROLLER_URL.format(
        architecture=architecture,
        stream=f"{major}-stable",
        version=ocp_patch,
    )


def default_os_stream(ocp_patch: str) -> str:
    major = ocp_patch.split(".", 1)[0]
    try:
        return DEFAULT_OS_STREAMS[major]
    except KeyError as error:
        raise ValueError(f"unsupported OpenShift major version: {major}") from error


def _select_default_node_image_stream(
    release: dict[str, Any], os_stream: str
) -> dict[str, Any]:
    # OCP 4 defaults to RHCOS 9; OCP 5 defaults new installations to RHCOS 10.
    for stream in release.get("nodeImageStreams", []):
        if stream.get("tag") == os_stream:
            return stream

    raise ValueError(f"release has no {os_stream} node image stream")


def _kernel_from_stream(stream: dict[str, Any]) -> str:
    kernel = (
        stream.get("rpmDiff", {})
        .get("changed", {})
        .get("kernel", {})
        .get("new")
    )
    if not kernel:
        raise ValueError(f"{stream.get('tag', 'node image stream')} has no kernel version")

    return kernel


def rhel_version_from_kernel(kernel_version: str) -> str:
    match = RHEL_VERSION_RE.search(kernel_version)
    if not match:
        raise ValueError(f"cannot determine RHEL version from kernel {kernel_version!r}")

    return f"{match.group('major')}.{match.group('minor')}"


def rhel_major(rhel_version: str, kernel_version: str) -> str:
    if rhel_version and "." in rhel_version:
        return rhel_version.split(".", 1)[0]

    match = EL_MAJOR_RE.search(kernel_version)
    if not match:
        raise ValueError(
            "cannot determine RHEL major version from "
            f"RHEL {rhel_version!r} or kernel {kernel_version!r}"
        )
    return match.group(1)


def gpu_driver_repository(rhel_major_version: str) -> str:
    return f"{GPU_DRIVER_NAMESPACE}/gpu-driver-rhel{rhel_major_version}"


def release_info(ocp_patch: str, architecture: str) -> dict[str, Any]:
    release = _get_json(release_controller_url(ocp_patch, architecture))
    if release.get("name") != ocp_patch:
        raise ValueError(
            f"release API returned {release.get('name')!r}, expected {ocp_patch!r}"
        )

    os_stream = default_os_stream(ocp_patch)
    stream = _select_default_node_image_stream(release, os_stream)
    kernel_version = _kernel_from_stream(stream)
    rhel_version = rhel_version_from_kernel(kernel_version)

    return {
        "version": release.get("name", ocp_patch),
        "kernel_version": kernel_version,
        "rhel_version": rhel_version,
        "os_stream": stream.get("tag", os_stream),
    }


def _label_value(image: dict[str, Any], name: str) -> str | None:
    for label in image.get("parsed_data", {}).get("labels", []):
        if label.get("name") == name:
            return label.get("value")
    return None


def _matching_tag(
    image: dict[str, Any],
    repository: str,
    rhel_version: str,
) -> str | None:
    suffix = f"-rhel{rhel_version}"
    for repository_entry in image.get("repositories", []):
        if repository_entry.get("repository") != repository:
            continue
        for tag in repository_entry.get("tags", []):
            name = tag.get("name", "")
            if name.endswith(suffix):
                return name
    return None


def _iter_pyxis_images(repository: str) -> Iterator[dict[str, Any]]:
    url = PYXIS_REPOSITORY_IMAGES_URL.format(repository=repository)
    page = 0

    while True:
        payload = _get_json(url, {"page": page, "page_size": PAGE_SIZE})
        images = payload.get("data", [])
        if not images:
            break

        yield from images

        total = payload.get("total")
        if total is not None and (page + 1) * PAGE_SIZE >= total:
            break
        if len(images) < PAGE_SIZE:
            break
        page += 1


def find_gpu_drivers(
    repository: str,
    kernel_version: str,
    rhel_version: str,
    architecture: str,
) -> list[dict[str, str]]:
    matched: dict[str, dict[str, str]] = {}
    expected_arch = architecture_suffix(architecture)

    for image in _iter_pyxis_images(repository):
        if _label_value(image, "kernel_version") != kernel_version:
            continue
        if _label_value(image, "arch") != expected_arch:
            continue

        tag = _matching_tag(image, repository, rhel_version)
        driver_version = _label_value(image, "driver_version")
        if not tag or not driver_version:
            continue

        major = driver_version.split(".", 1)[0]
        existing = matched.get(major)
        if existing is None or len(driver_version) > len(existing["driver_version"]):
            matched[major] = {
                "driver_version": driver_version,
                "tag": tag,
                "kernel": kernel_version,
                "rhel": f"rhel{rhel_version}",
                "arch": architecture,
            }

    return [matched[key] for key in sorted(matched)]


def check_driver_availability(
    ocp_patch: str,
    architecture: str,
) -> dict[str, Any]:
    """Check whether a precompiled GPU driver exists for an OCP release.

    Public API, metadata, and parsing errors propagate. A successful lookup
    that returns no matching images is reported as an ordinary unavailable
    result.
    """
    info = release_info(ocp_patch, architecture)
    kernel_version = info["kernel_version"]
    rhel_version = info["rhel_version"]
    major = rhel_major(rhel_version, kernel_version)
    repository = gpu_driver_repository(major)
    drivers = find_gpu_drivers(repository, kernel_version, rhel_version, architecture)
    versions = [entry["driver_version"] for entry in drivers]

    logger.info(
        "Driver image check for %s: kernel=%s rhel=%s repository=%s versions=%s",
        ocp_patch,
        kernel_version,
        rhel_version,
        repository,
        versions,
    )
    return {
        "release_version": info["version"],
        "kernel_version": kernel_version,
        "rhel_version": rhel_version,
        "os_stream": info["os_stream"],
        "gpu_repository": repository,
        "driver_versions": versions,
        "available": bool(versions),
    }
