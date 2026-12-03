"""Precompiled GPU driver image discovery for the signed version workflow."""

from __future__ import annotations

import json
import re
import subprocess
from pathlib import Path
from typing import Any

from common.utils import logger

PRODUCTION_REGISTRY = "registry.redhat.io"
GPU_DRIVER_NAMESPACE = "nvidia"

EL_MAJOR_RE = re.compile(r"\.el(\d+)")
GPU_TAG_RE = re.compile(
    r"^(?P<driver_version>[0-9][A-Za-z0-9._-]*)-"
    r"(?P<kernel>[0-9]+\.[0-9]+\.[0-9]+-[A-Za-z0-9._+-]*\.el[0-9]+_[0-9]+\."
    r"(?:x86_64|aarch64|ppc64le|s390x))-"
    r"(?P<rhel>rhel[0-9]+\.[0-9]+)-"
    r"(?P<arch>amd64|arm64|ppc64le|s390x)$"
)


def _run(command: list[str]) -> str:
    result = subprocess.run(
        command,
        text=True,
        capture_output=True,
        timeout=120,
        check=False,
    )
    if result.returncode:
        raise RuntimeError(
            f"command failed with exit code {result.returncode}: {' '.join(command)}\n"
            f"stderr: {result.stderr.strip() or '<empty>'}"
        )
    return result.stdout


def architecture_suffix(architecture: str) -> str:
    return {"amd64": "x86_64", "arm64": "aarch64"}.get(architecture, architecture)


def release_payload(ocp_patch: str, architecture: str) -> str:
    return (
        "quay.io/openshift-release-dev/ocp-release:"
        f"{ocp_patch}-{architecture_suffix(architecture)}"
    )


def release_info(payload: str, architecture: str, auth_file: str | Path) -> dict[str, Any]:
    output = _run([
        "oc", "adm", "release", "info", payload, "-o", "json",
        f"--filter-by-os=linux/{architecture}",
        f"--registry-config={auth_file}",
    ])
    try:
        info = json.loads(output)
    except json.JSONDecodeError as error:
        raise ValueError(f"could not parse release information for {payload}") from error

    if info.get("config", {}).get("architecture") != architecture:
        raise ValueError(f"release architecture does not match {architecture}: {payload}")
    references = info.get("references", {}).get("spec", {}).get("tags", [])
    toolkit = next(
        (
            tag.get("from", {}).get("name")
            for tag in references
            if tag.get("name") == "driver-toolkit"
        ),
        None,
    )
    if not toolkit:
        raise ValueError(f"release has no driver-toolkit image: {payload}")

    version = info.get("metadata", {}).get("version")
    if not version:
        raise ValueError(f"release has no version metadata: {payload}")

    return {"version": version, "toolkit": toolkit}


def dtk_labels(image: str, auth_file: str | Path) -> dict[str, str]:
    output = _run([
        "skopeo", "inspect", "--authfile", str(auth_file), f"docker://{image}"
    ])
    try:
        labels = json.loads(output).get("Labels") or {}
    except json.JSONDecodeError as error:
        raise ValueError(f"could not parse Driver Toolkit metadata for {image}") from error

    kernel = labels.get("KERNEL_VERSION") or labels.get("kernel-version")
    rhel = labels.get("RHEL_VERSION") or labels.get("rhel-version")
    if not kernel:
        raise ValueError(f"driver-toolkit image has no kernel-version label: {image}")
    return {"KERNEL_VERSION": kernel, "RHEL_VERSION": rhel or ""}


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


def find_gpu_drivers(
    repository: str,
    auth_file: str | Path,
    kernel_version: str,
    architecture: str,
) -> list[dict[str, str]]:
    output = _run([
        "skopeo", "list-tags", "--authfile", str(auth_file),
        f"docker://{PRODUCTION_REGISTRY}/{repository}",
    ])
    try:
        tags = json.loads(output).get("Tags", [])
    except json.JSONDecodeError as error:
        raise ValueError(
            f"could not parse tags for {PRODUCTION_REGISTRY}/{repository}"
        ) from error

    matched: dict[str, dict[str, str]] = {}
    for tag in tags:
        match = GPU_TAG_RE.fullmatch(tag)
        if not match:
            continue

        entry = {
            "driver_version": match.group("driver_version"),
            "tag": tag,
            "kernel": match.group("kernel"),
            "rhel": match.group("rhel"),
            "arch": match.group("arch"),
        }
        if entry["kernel"] != kernel_version or entry["arch"] != architecture:
            continue

        major = entry["driver_version"].split(".", 1)[0]
        existing = matched.get(major)
        if existing is None or len(entry["driver_version"]) > len(existing["driver_version"]):
            matched[major] = entry

    return [matched[key] for key in sorted(matched)]


def check_driver_availability(
    payload: str,
    architecture: str,
    auth_file: str | Path,
) -> dict[str, Any]:
    """Check whether a precompiled GPU driver exists for an OCP release.

    Tool, registry, authentication, metadata, and parsing errors propagate. A
    successful tag lookup that returns no matching tags is reported as an
    ordinary unavailable result.
    """
    info = release_info(payload, architecture, auth_file)
    labels = dtk_labels(info["toolkit"], auth_file)
    kernel_version = labels["KERNEL_VERSION"]
    rhel_version = labels["RHEL_VERSION"]
    major = rhel_major(rhel_version, kernel_version)
    repository = gpu_driver_repository(major)
    drivers = find_gpu_drivers(repository, auth_file, kernel_version, architecture)
    versions = [entry["driver_version"] for entry in drivers]

    logger.info(
        "Driver image check for %s: kernel=%s rhel=%s repository=%s versions=%s",
        payload,
        kernel_version,
        rhel_version or "<unknown>",
        repository,
        versions,
    )
    return {
        "release_version": info["version"],
        "kernel_version": kernel_version,
        "rhel_version": rhel_version,
        "gpu_repository": repository,
        "driver_versions": versions,
        "available": bool(versions),
    }
