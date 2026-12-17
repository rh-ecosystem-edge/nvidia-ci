"""Public API lookup for precompiled GPU driver images."""

from __future__ import annotations

import json
import re
from collections.abc import Iterator
from typing import Any

import requests
from packaging.version import InvalidVersion, Version
from requests.adapters import HTTPAdapter
from urllib3.util.retry import Retry

from common.utils import logger

RELEASE_CONTROLLER_ARCHITECTURES = {"amd64", "arm64", "ppc64le", "s390x"}
RELEASE_CONTROLLER_STREAMS = {
    "amd64": "{major}-stable",
    "arm64": "{major}-stable-arm64",
    "ppc64le": "{major}-stable-ppc64le",
    "s390x": "{major}-stable-s390x",
}
ARCHITECTURE_ALIASES = {"x86_64": "amd64", "aarch64": "arm64"}
RELEASE_CONTROLLER_URL = (
    "https://{architecture}.ocp.releases.ci.openshift.org/api/v1/"
    "releasestream/{stream}/release/{version}"
)
RELEASE_TAG_URL = (
    "https://{architecture}.ocp.releases.ci.openshift.org/releasetag/"
    "{version}/json"
)
RHCOS_COMMITMETA_URL = (
    "https://rhcos.mirror.openshift.com/art/storage/prod/streams/{stream}/"
    "builds/{build}/{rpm_architecture}/commitmeta.json"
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
MAX_RESPONSE_BYTES = 10 * 1024 * 1024

RHCOS_BUILD_RE = re.compile(
    r"(?P<major>\d+)\.(?P<minor>\d+)\.\d{8}-\d+"
)
KERNEL_ARCHITECTURE_RE = re.compile(
    r"\.(?P<architecture>x86_64|aarch64|ppc64le|s390x)$"
)
EL_MAJOR_RE = re.compile(r"\.el(\d+)")
RHEL_VERSION_RE = re.compile(r"\.el(?P<major>\d+)_(?P<minor>\d+)")


_retry = Retry(
    total=3,
    backoff_factor=2,
    status_forcelist=[500, 502, 503, 504],
    connect=3,
)
_session = requests.Session()
_session.mount("https://", HTTPAdapter(max_retries=_retry))
_session.mount("http://", HTTPAdapter(max_retries=_retry))


class KernelMetadataUnavailable(ValueError):
    """The selected source does not contain usable absolute kernel metadata."""


def _request(url: str, params: dict[str, Any] | None = None) -> bytes:
    response = _session.get(
        url, params=params, timeout=REQUEST_TIMEOUT_SEC, stream=True
    )
    try:
        response.raise_for_status()
        chunks: list[bytes] = []
        size = 0
        for chunk in response.iter_content(chunk_size=64 * 1024):
            if not chunk:
                continue
            size += len(chunk)
            if size > MAX_RESPONSE_BYTES:
                raise ValueError(
                    f"response from {url} exceeds {MAX_RESPONSE_BYTES} bytes"
                )
            chunks.append(chunk)
        return b"".join(chunks)
    finally:
        response.close()


def _get_json(url: str, params: dict[str, Any] | None = None) -> dict[str, Any]:
    payload = json.loads(_request(url, params).decode("utf-8"))
    if not isinstance(payload, dict):
        raise ValueError(f"JSON response from {url} is not an object")
    return payload


def normalize_architecture(architecture: str) -> str:
    architecture = ARCHITECTURE_ALIASES.get(architecture, architecture)
    if architecture not in RELEASE_CONTROLLER_ARCHITECTURES:
        raise ValueError(f"unsupported release-controller architecture: {architecture}")
    return architecture


def architecture_suffix(architecture: str) -> str:
    architecture = normalize_architecture(architecture)
    return {
        "amd64": "x86_64",
        "arm64": "aarch64",
        "ppc64le": "ppc64le",
        "s390x": "s390x",
    }[architecture]


def _ocp_version(ocp_patch: str) -> Version:
    try:
        version = Version(ocp_patch)
    except InvalidVersion as error:
        raise ValueError(
            f"OpenShift version must be a valid PEP 440 "
            f"major.minor.patch version: {ocp_patch!r}"
        ) from error
    if len(version.release) != 3:
        raise ValueError(
            f"OpenShift version must have major, minor, and patch "
            f"components: {ocp_patch!r}"
        )
    return version


def release_controller_url(ocp_patch: str, architecture: str) -> str:
    architecture = normalize_architecture(architecture)
    major = str(_ocp_version(ocp_patch).major)
    return RELEASE_CONTROLLER_URL.format(
        architecture=architecture,
        stream=RELEASE_CONTROLLER_STREAMS[architecture].format(major=major),
        version=ocp_patch,
    )


def default_os_stream(ocp_patch: str) -> str:
    major = str(_ocp_version(ocp_patch).major)
    try:
        return DEFAULT_OS_STREAMS[major]
    except KeyError as error:
        raise ValueError(f"unsupported OpenShift major version: {major}") from error


def _select_default_node_image_stream(
    release: dict[str, Any], os_stream: str
) -> dict[str, Any]:
    streams = release.get("nodeImageStreams")
    if not isinstance(streams, list):
        raise ValueError("release nodeImageStreams is not a list")

    # OCP 4 defaults to RHCOS 9; OCP 5 defaults new installations to RHCOS 10.
    matches = [stream for stream in streams if stream.get("tag") == os_stream]
    if len(matches) != 1:
        raise ValueError(
            f"release has {len(matches)} {os_stream} node image streams"
        )

    return matches[0]


def canonical_kernel_version(kernel_version: str) -> str:
    return KERNEL_ARCHITECTURE_RE.sub("", kernel_version)


def normalize_kernel_version(kernel_version: str, architecture: str) -> str:
    suffix = architecture_suffix(architecture)
    match = KERNEL_ARCHITECTURE_RE.search(kernel_version)
    if match is None:
        return f"{kernel_version}.{suffix}"
    if match.group("architecture") != suffix:
        raise ValueError(
            f"kernel architecture {match.group('architecture')!r} does not match "
            f"requested architecture suffix {suffix!r}"
        )
    return kernel_version


def _kernel_from_stream(stream: dict[str, Any], architecture: str) -> str:
    kernel = (
        stream.get("rpmDiff", {})
        .get("changed", {})
        .get("kernel", {})
        .get("new")
    )
    if not isinstance(kernel, str) or not kernel:
        raise KernelMetadataUnavailable(
            f"{stream.get('tag', 'node image stream')} has no kernel version in its RPM diff"
        )

    try:
        return normalize_kernel_version(kernel, architecture)
    except ValueError as error:
        raise KernelMetadataUnavailable(
            f"{stream.get('tag', 'node image stream')} has an invalid kernel version: {error}"
        ) from error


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


def _api_release_info(
    ocp_patch: str, architecture: str, os_stream: str
) -> dict[str, Any]:
    source_url = release_controller_url(ocp_patch, architecture)
    release = _get_json(source_url)
    if release.get("name") != ocp_patch:
        raise ValueError(
            f"release API returned {release.get('name')!r}, expected {ocp_patch!r}"
        )

    stream = _select_default_node_image_stream(release, os_stream)
    kernel_version = _kernel_from_stream(stream, architecture)
    try:
        rhel_version = rhel_version_from_kernel(kernel_version)
    except ValueError as error:
        raise KernelMetadataUnavailable(
            f"cannot determine RHEL version for {os_stream}: {error}"
        ) from error

    return {
        "version": release["name"],
        "architecture": architecture,
        "kernel_version": kernel_version,
        "rhel_version": rhel_version,
        "os_stream": stream.get("tag", os_stream),
        "source": "release-controller-rpm-diff",
        "source_url": source_url,
    }


def _rhcos_major(os_stream: str) -> str:
    if os_stream == "rhel-coreos":
        return "9"
    match = re.fullmatch(r"rhel-coreos-(\d+)", os_stream)
    if match:
        return match.group(1)
    raise ValueError(f"unsupported RHCOS component: {os_stream}")


def _selected_release_tag_component(
    release_tag: dict[str, Any], os_stream: str
) -> dict[str, Any]:
    tags = (
        release_tag.get("references", {})
        .get("spec", {})
        .get("tags", [])
    )
    if not isinstance(tags, list):
        raise KernelMetadataUnavailable("release-tag references.spec.tags is not a list")

    matches = [
        tag
        for tag in tags
        if isinstance(tag, dict) and tag.get("name") == os_stream
    ]
    if len(matches) != 1:
        raise KernelMetadataUnavailable(
            f"release tag has {len(matches)} {os_stream} components"
        )

    return matches[0]


def _machine_os_build(component: dict[str, Any], os_stream: str) -> str:
    annotations = component.get("annotations")
    if not isinstance(annotations, dict):
        raise KernelMetadataUnavailable(
            f"{os_stream} release-tag component has no annotations"
        )

    versions = annotations.get("io.openshift.build.versions")
    if not isinstance(versions, str):
        raise KernelMetadataUnavailable(
            f"{os_stream} release-tag component has no build versions"
        )

    for entry in versions.split(","):
        key, separator, value = entry.partition("=")
        if separator and key.strip() == "machine-os":
            return value.strip()

    raise KernelMetadataUnavailable(
        f"{os_stream} release-tag component has no machine-os build"
    )


def _release_tag_release_info(
    ocp_patch: str, architecture: str, os_stream: str
) -> dict[str, Any]:
    rpm_architecture = architecture_suffix(architecture)
    release_tag_url = RELEASE_TAG_URL.format(
        architecture=architecture, version=ocp_patch
    )
    release_tag = _get_json(release_tag_url)
    component = _selected_release_tag_component(release_tag, os_stream)
    build = _machine_os_build(component, os_stream)
    build_match = RHCOS_BUILD_RE.fullmatch(build)
    if build_match is None:
        raise KernelMetadataUnavailable(f"invalid machine-os build {build!r}")

    stream_major = _rhcos_major(os_stream)
    if build_match.group("major") != stream_major:
        raise KernelMetadataUnavailable(
            f"machine-os build {build} does not match {os_stream}"
        )

    expected_rhel_version = (
        f"{build_match.group('major')}.{build_match.group('minor')}"
    )
    source_url = RHCOS_COMMITMETA_URL.format(
        stream=f"rhel-{expected_rhel_version}",
        build=build,
        rpm_architecture=rpm_architecture,
    )
    metadata = _get_json(source_url)
    if metadata.get("version") != build:
        raise KernelMetadataUnavailable(
            f"commitmeta returned {metadata.get('version')!r}, expected {build!r}"
        )
    if metadata.get("coreos-assembler.basearch") != rpm_architecture:
        raise KernelMetadataUnavailable(
            f"commitmeta architecture does not match {rpm_architecture}"
        )

    kernel = metadata.get("ostree.linux")
    if not isinstance(kernel, str) or not kernel:
        raise KernelMetadataUnavailable("commitmeta has no ostree.linux kernel")
    try:
        kernel_version = normalize_kernel_version(kernel, architecture)
        rhel_version = rhel_version_from_kernel(kernel_version)
    except ValueError as error:
        raise KernelMetadataUnavailable(
            f"commitmeta has invalid kernel metadata: {error}"
        ) from error
    if rhel_version != expected_rhel_version:
        raise KernelMetadataUnavailable(
            f"commitmeta kernel RHEL {rhel_version} does not match "
            f"machine-os build {build}"
        )

    return {
        "version": ocp_patch,
        "architecture": architecture,
        "kernel_version": kernel_version,
        "rhel_version": rhel_version,
        "os_stream": os_stream,
        "source": "rhcos-commitmeta",
        "source_url": source_url,
    }


def release_info(ocp_patch: str, architecture: str) -> dict[str, Any]:
    architecture = normalize_architecture(architecture)
    os_stream = default_os_stream(ocp_patch)

    try:
        return _api_release_info(ocp_patch, architecture, os_stream)
    except KernelMetadataUnavailable as api_error:
        try:
            return _release_tag_release_info(ocp_patch, architecture, os_stream)
        except KernelMetadataUnavailable as release_tag_error:
            raise ValueError(
                f"unable to retrieve a verified kernel for OpenShift {ocp_patch} "
                f"{architecture}/{os_stream}: {api_error}; {release_tag_error}"
            ) from release_tag_error


def _pyxis_architecture(architecture: str) -> str:
    """Map script architecture names to Pyxis API architecture names."""
    return ARCHITECTURE_ALIASES.get(architecture, architecture)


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


def _iter_pyxis_images(
    repository: str, architecture: str = "",
) -> Iterator[dict[str, Any]]:
    url = PYXIS_REPOSITORY_IMAGES_URL.format(repository=repository)
    base_params: dict[str, Any] = {}
    if architecture:
        base_params["filter"] = f"architecture=={_pyxis_architecture(architecture)}"
        base_params["sort_by"] = "creation_date[desc]"

    page = 0

    while True:
        params = {**base_params, "page": page, "page_size": PAGE_SIZE}
        payload = _get_json(url, params)
        images = payload.get("data")
        if not isinstance(images, list):
            raise ValueError(f"Pyxis response from {url} has invalid data")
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
    architecture = normalize_architecture(architecture)
    matched: dict[str, dict[str, str]] = {}
    expected_arch = architecture_suffix(architecture)
    canonical_kernel = canonical_kernel_version(kernel_version)

    for image in _iter_pyxis_images(repository, architecture):
        if _label_value(image, "kernel_version") != canonical_kernel:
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
                "kernel": canonical_kernel,
                "rhel": f"rhel{rhel_version}",
                "arch": architecture,
            }

    return [matched[key] for key in sorted(matched)]


def _build_canonical_kernel_map(
    kernel_specs: dict[str, str],
) -> dict[str, str]:
    """Map canonical (arch-stripped) kernel strings to full kernel_version."""
    return {
        canonical_kernel_version(kv): kv
        for kv in kernel_specs
    }


def _try_match_driver(
    image: dict[str, Any],
    repository: str,
    rhel_version: str,
    expected_arch: str,
) -> str | None:
    """Return the driver version if *image* matches arch and RHEL tag."""
    if _label_value(image, "arch") != expected_arch:
        return None
    if not _matching_tag(image, repository, rhel_version):
        return None
    return _label_value(image, "driver_version")


def _update_best_driver(
    results: dict[str, dict[str, str]],
    kernel_version: str,
    driver_version: str,
    pending: set[str],
) -> None:
    """Record *driver_version*, keeping only the best per major branch."""
    major = driver_version.split(".", 1)[0]
    existing = results[kernel_version].get(major)
    if existing is None or len(driver_version) > len(existing):
        results[kernel_version][major] = driver_version
    pending.discard(kernel_version)


def find_gpu_drivers_batch(
    repository: str,
    kernel_specs: dict[str, str],
    architecture: str,
) -> dict[str, list[str]]:
    """Batch-find GPU driver versions for multiple kernel versions.

    Iterates Pyxis images page by page.  For each image whose
    ``kernel_version`` label matches one of the requested kernel versions,
    extracts the driver version using the same matching logic as
    :func:`find_gpu_drivers`.  Stops fetching pages once every requested
    kernel version has at least one matching driver version.

    Args:
        repository: Pyxis repository path (e.g. ``"nvidia/gpu-driver-rhel9"``).
        kernel_specs: Mapping of *kernel_version* -> *rhel_version*.
        architecture: Architecture name (e.g. ``"amd64"``).

    Returns:
        Mapping of *kernel_version* -> sorted list of driver version strings.
    """
    architecture = normalize_architecture(architecture)
    expected_arch = architecture_suffix(architecture)
    canonical_to_kernel = _build_canonical_kernel_map(kernel_specs)

    results: dict[str, dict[str, str]] = {kv: {} for kv in kernel_specs}
    pending = set(kernel_specs)

    count = 0
    for image in _iter_pyxis_images(repository, architecture):
        img_kernel = _label_value(image, "kernel_version")
        if img_kernel in canonical_to_kernel:
            kernel_version = canonical_to_kernel[img_kernel]
            rhel_version = kernel_specs[kernel_version]
            driver_version = _try_match_driver(
                image, repository, rhel_version, expected_arch,
            )
            if driver_version:
                _update_best_driver(
                    results, kernel_version, driver_version, pending,
                )

        count += 1
        if count % PAGE_SIZE == 0 and not pending:
            break

    return {
        kv: [majors[k] for k in sorted(majors)]
        for kv, majors in results.items()
    }


def check_driver_availability(
    ocp_patch: str,
    architecture: str,
) -> dict[str, Any]:
    """Check whether a precompiled GPU driver exists for an OCP release.

    Public API, metadata, and parsing errors propagate. A successful lookup
    that returns no matching images is reported as an ordinary unavailable
    result.
    """
    architecture = normalize_architecture(architecture)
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
        "architecture": architecture,
        "kernel_version": kernel_version,
        "rhel_version": rhel_version,
        "os_stream": info["os_stream"],
        "kernel_source": info["source"],
        "kernel_source_url": info["source_url"],
        "gpu_repository": repository,
        "driver_versions": versions,
        "available": bool(versions),
    }
