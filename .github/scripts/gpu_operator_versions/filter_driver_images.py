"""Select raw OCP minors whose latest patch has precompiled signed drivers."""

from __future__ import annotations

import json
import os
from collections.abc import Callable
from pathlib import Path
from typing import Any

from common.utils import logger
from gpu_operator_versions.driver_images import (
    check_driver_availability,
    release_payload,
)
from gpu_operator_versions.openshift import fetch_ocp_versions
from gpu_operator_versions.settings import Settings, build_support_policies
from gpu_operator_versions.update_versions import get_active_ocp_versions

AvailabilityChecker = Callable[[str, str, Path], dict[str, Any]]


def project_ocp_versions(
    raw_ocp_versions: dict[str, str],
    active_minors: list[str],
    architecture: str,
    auth_file: Path,
    checker: AvailabilityChecker = check_driver_availability,
) -> tuple[dict[str, str], list[dict[str, Any]]]:
    """Return testable OCP versions and delayed raw patches.

    A minor is testable only when its raw patch has a matching driver image. A
    successful lookup with no matching tags makes the patch ineligible and omits
    the minor from the effective map. Tool, registry, authentication, OCP
    metadata, Driver Toolkit metadata, and parsing errors propagate so the
    workflow fails.
    """
    effective: dict[str, str] = {}
    delayed: list[dict[str, Any]] = []

    for minor in sorted(active_minors):
        raw_patch = raw_ocp_versions[minor]
        raw_result = checker(
            release_payload(raw_patch, architecture), architecture, auth_file
        )

        if raw_result["available"]:
            effective[minor] = raw_patch
            continue

        delayed.append({
            "ocp_minor": minor,
            "raw_ocp_patch": raw_patch,
            "kernel_version": raw_result["kernel_version"],
            "rhel_version": raw_result["rhel_version"],
            "gpu_repository": raw_result["gpu_repository"],
            "driver_versions": raw_result["driver_versions"],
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
    auth_file = Path(os.environ["REGISTRY_AUTH_FILE"])

    settings = Settings()
    raw_ocp_versions = fetch_ocp_versions(settings)
    policies = build_support_policies(
        list(raw_ocp_versions), settings.support_matrix, settings.support_policies
    )
    active_minors = get_active_ocp_versions(list(raw_ocp_versions), policies)
    effective, delayed = project_ocp_versions(
        raw_ocp_versions,
        active_minors,
        architecture,
        auth_file,
    )

    _write_json(effective_path, effective)
    _write_json(delayed_path, {
        "architecture": architecture,
        "delayed": delayed,
    })
    logger.info(
        "Signed OCP projection: %d active minor(s), %d effective minor(s), "
        "%d delayed raw patch(es)",
        len(active_minors),
        len(effective),
        len(delayed),
    )


if __name__ == "__main__":
    main()
