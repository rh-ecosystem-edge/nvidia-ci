"""Select raw OCP minors whose latest patch has precompiled signed drivers."""

from __future__ import annotations

import json
import os
from pathlib import Path
from typing import Any

from common.utils import logger
from gpu_operator_versions.driver_images import (
    find_gpu_drivers_batch,
    gpu_driver_repository,
    normalize_architecture,
    release_info,
    rhel_major,
)
from gpu_operator_versions.openshift import fetch_ocp_versions
from gpu_operator_versions.settings import Settings


def _collect_release_infos(
    raw_ocp_versions: dict[str, str],
    architecture: str,
) -> dict[str, dict[str, Any]]:
    """Fetch release metadata for every OCP minor."""
    return {
        minor: release_info(raw_ocp_versions[minor], architecture)
        for minor in sorted(raw_ocp_versions)
    }


def _group_by_repository(
    release_infos: dict[str, dict[str, Any]],
) -> tuple[dict[str, dict[str, str]], dict[str, str]]:
    """Group kernel specs by driver repository.

    Returns:
        A tuple of (*groups*, *minor_to_repo*) where *groups* maps each
        repository to its ``kernel_version -> rhel_version`` dict and
        *minor_to_repo* maps each OCP minor to its repository.
    """
    groups: dict[str, dict[str, str]] = {}
    minor_to_repo: dict[str, str] = {}
    for minor, info in release_infos.items():
        kernel_version = info["kernel_version"]
        rhel_version = info["rhel_version"]
        major_version = rhel_major(rhel_version, kernel_version)
        repository = gpu_driver_repository(major_version)
        minor_to_repo[minor] = repository
        if repository not in groups:
            groups[repository] = {}
        groups[repository][kernel_version] = rhel_version
    return groups, minor_to_repo


def _batch_lookup_drivers(
    groups: dict[str, dict[str, str]],
    architecture: str,
) -> dict[str, dict[str, list[str]]]:
    """Run a batch Pyxis lookup for each repository group."""
    return {
        repo: find_gpu_drivers_batch(repo, kernel_specs, architecture)
        for repo, kernel_specs in groups.items()
    }


def _assemble_results(
    raw_ocp_versions: dict[str, str],
    release_infos: dict[str, dict[str, Any]],
    minor_to_repo: dict[str, str],
    batch_results: dict[str, dict[str, list[str]]],
) -> tuple[dict[str, str], list[dict[str, Any]]]:
    """Split OCP versions into effective (available) and delayed lists."""
    effective: dict[str, str] = {}
    delayed: list[dict[str, Any]] = []

    for minor in sorted(raw_ocp_versions):
        raw_patch = raw_ocp_versions[minor]
        info = release_infos[minor]
        kernel_version = info["kernel_version"]
        rhel_version = info["rhel_version"]
        repository = minor_to_repo[minor]
        versions = batch_results[repository].get(kernel_version, [])

        logger.info(
            "Driver image check for %s: kernel=%s rhel=%s repository=%s versions=%s",
            raw_patch,
            kernel_version,
            rhel_version,
            repository,
            versions,
        )

        if versions:
            effective[minor] = raw_patch
        else:
            delayed.append({
                "ocp_minor": minor,
                "raw_ocp_patch": raw_patch,
                "kernel_version": kernel_version,
                "rhel_version": rhel_version,
                "os_stream": info.get("os_stream"),
                "gpu_repository": repository,
                "driver_versions": versions,
            })

    return effective, delayed


def project_ocp_versions(
    raw_ocp_versions: dict[str, str],
    architecture: str,
) -> tuple[dict[str, str], list[dict[str, Any]]]:
    """Return testable OCP versions and delayed raw patches.

    Collects release metadata for every OCP version, groups by driver
    repository, performs a single batch Pyxis lookup per repository with
    early exit, then assembles the effective and delayed results.

    A minor is testable only when its raw patch has a matching driver image on
    the default supported RHCOS stream. A successful lookup with no matching
    images makes the patch ineligible and omits the minor from the effective
    map. Public API, OpenShift metadata, and parsing errors propagate so the
    workflow fails.
    """
    architecture = normalize_architecture(architecture)
    release_infos = _collect_release_infos(raw_ocp_versions, architecture)
    groups, minor_to_repo = _group_by_repository(release_infos)
    batch_results = _batch_lookup_drivers(groups, architecture)
    return _assemble_results(
        raw_ocp_versions, release_infos, minor_to_repo, batch_results,
    )


def _write_json(path: Path, value: Any) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    temporary = path.with_suffix(path.suffix + ".tmp")
    with temporary.open("w", encoding="utf-8") as stream:
        json.dump(value, stream, indent=2)
        stream.write("\n")
    temporary.replace(path)


def main() -> None:
    effective_path = Path(
        os.environ.get("EFFECTIVE_OCP_VERSIONS_FILE", "effective_ocp_versions.json")
    )
    delayed_path = Path(
        os.environ.get("DELAYED_DRIVER_IMAGES_FILE", "delayed_driver_images.json")
    )
    architecture = os.environ.get("GPU_DRIVER_ARCHITECTURE", "amd64")

    settings = Settings()
    raw_ocp_versions = fetch_ocp_versions(settings)
    effective, delayed = project_ocp_versions(
        raw_ocp_versions,
        architecture,
    )

    _write_json(effective_path, effective)
    _write_json(delayed_path, {
        "architecture": architecture,
        "delayed": delayed,
    })
    logger.info(
        "Signed OCP projection: %d raw minor(s), %d effective minor(s), "
        "%d delayed raw patch(es)",
        len(raw_ocp_versions),
        len(effective),
        len(delayed),
    )


if __name__ == "__main__":
    main()
