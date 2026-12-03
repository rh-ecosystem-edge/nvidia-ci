"""Project raw OCP patches onto versions with precompiled signed drivers."""

from __future__ import annotations

import json
import os
from collections.abc import Callable
from pathlib import Path
from typing import Any

from packaging.version import Version

from common.utils import logger
from gpu_operator_versions.driver_images import (
    check_driver_availability,
    release_payload,
)
from gpu_operator_versions.openshift import fetch_ocp_patch_candidates
from gpu_operator_versions.settings import Settings, build_support_policies
from gpu_operator_versions.update_versions import get_active_ocp_versions

AvailabilityChecker = Callable[[str, str, Path], dict[str, Any]]


def candidate_patches(
    raw_patch: str,
    tracked_patch: str | None,
    accepted_patches: list[str],
) -> list[str]:
    """Return the deduplicated candidate set, newest first."""
    patches = {raw_patch, *accepted_patches}
    if tracked_patch:
        patches.add(tracked_patch)
    return sorted(patches, key=Version, reverse=True)


def project_ocp_versions(
    raw_ocp_versions: dict[str, str],
    accepted_patches: dict[str, list[str]],
    old_ocp_versions: dict[str, str],
    active_minors: list[str],
    architecture: str,
    auth_file: Path,
    checker: AvailabilityChecker = check_driver_availability,
) -> tuple[dict[str, str], list[dict[str, Any]]]:
    """Return effective OCP versions and delayed raw patches.

    A successful lookup with no matching driver tags makes a patch ineligible.
    Tool, registry, authentication, OCP metadata, Driver Toolkit metadata, and
    parsing errors propagate so the workflow fails.
    """
    effective: dict[str, str] = {}
    delayed: list[dict[str, Any]] = []

    for minor in sorted(active_minors):
        raw_patch = raw_ocp_versions[minor]
        tracked_patch = old_ocp_versions.get(minor)
        raw_result = checker(
            release_payload(raw_patch, architecture), architecture, auth_file
        )

        if raw_result["available"]:
            effective[minor] = raw_patch
            continue

        selected: str | None = None
        for patch in candidate_patches(
            raw_patch,
            tracked_patch,
            accepted_patches.get(minor, []),
        ):
            if patch == raw_patch:
                continue
            result = checker(release_payload(patch, architecture), architecture, auth_file)
            if result["available"]:
                selected = patch
                break

        if selected is not None:
            effective[minor] = selected

        if not raw_result["available"]:
            delayed.append({
                "ocp_minor": minor,
                "raw_ocp_patch": raw_patch,
                "effective_ocp_patch": selected,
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
    accepted_patches = fetch_ocp_patch_candidates(settings)
    raw_ocp_versions = {
        minor: patches[0]
        for minor, patches in accepted_patches.items()
        if patches
    }
    with open(settings.version_file_path, encoding="utf-8") as stream:
        old_versions = json.load(stream)
    old_ocp_versions = old_versions.get("ocp", {})

    policies = build_support_policies(
        list(raw_ocp_versions), settings.support_matrix, settings.support_policies
    )
    active_minors = get_active_ocp_versions(list(raw_ocp_versions), policies)
    effective, delayed = project_ocp_versions(
        raw_ocp_versions,
        accepted_patches,
        old_ocp_versions,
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
