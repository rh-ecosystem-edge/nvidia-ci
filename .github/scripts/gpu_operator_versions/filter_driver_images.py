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
    effective: dict[str, str] = {}
    delayed: list[dict[str, Any]] = []

    architecture = normalize_architecture(architecture)

    # Phase 1: Collect release info for all OCP versions.
    release_infos: dict[str, dict[str, Any]] = {}
    for minor in sorted(raw_ocp_versions):
        raw_patch = raw_ocp_versions[minor]
        release_infos[minor] = release_info(raw_patch, architecture)

    # Phase 2: Group by repository and collect kernel_specs.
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

    # Phase 3: Batch lookup for each repository group.
    batch_results: dict[str, dict[str, list[str]]] = {}
    for repo, kernel_specs in groups.items():
        batch_results[repo] = find_gpu_drivers_batch(
            repo, kernel_specs, architecture,
        )

    # Phase 4: Assemble results.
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
