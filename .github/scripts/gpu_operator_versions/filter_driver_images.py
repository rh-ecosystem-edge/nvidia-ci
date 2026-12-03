"""Project raw OCP patches into effective signed-driver OCP versions."""

from __future__ import annotations

import json
import os
from collections.abc import Callable
from datetime import UTC, datetime
from pathlib import Path

from common.utils import logger
from packaging.version import Version

from gpu_operator_versions.driver_images import (
    check_driver_availability,
    release_payload,
)
from gpu_operator_versions.settings import Settings, build_support_policies
from gpu_operator_versions.update_versions import get_active_ocp_versions
from gpu_operator_versions.version_pipeline import (
    IgnoredOcpPatch,
    VersionState,
    load_state,
    save_state,
)

AvailabilityChecker = Callable[[str, str, Path], dict]

NO_MATCHING_DRIVER_TAGS = "no_matching_driver_tags"


def candidate_patches(
    raw_patch: str,
    tracked_patch: str | None,
    accepted_patches: list[str],
) -> list[str]:
    """Return unioned OCP patch candidates, newest first."""
    patches = {raw_patch, *accepted_patches}
    if tracked_patch:
        patches.add(tracked_patch)
    return sorted(patches, key=Version, reverse=True)


def project_ocp_versions(
    state: VersionState,
    active_minors: list[str],
    architecture: str,
    auth_file: Path,
    checker: AvailabilityChecker = check_driver_availability,
) -> tuple[dict[str, str], list[IgnoredOcpPatch], dict[tuple[str, str], dict]]:
    """Return the effective OCP map and diagnostics for signed-driver eligibility.

    A successful lookup with no matching driver tags makes a patch ineligible.
    Lookup, authentication, tool, and metadata errors propagate to the caller.
    """
    effective: dict[str, str] = {}
    ignored: list[IgnoredOcpPatch] = []
    results: dict[tuple[str, str], dict] = {}
    checked_at = datetime.now(UTC).isoformat()

    for minor in active_minors:
        raw_patch = state.raw_ocp_versions[minor]
        tracked_patch = state.old_versions.get("ocp", {}).get(minor)
        accepted = state.raw_ocp_patch_candidates.get(minor, [])
        selected: str | None = None
        unavailable: list[tuple[str, dict]] = []

        for patch in candidate_patches(raw_patch, tracked_patch, accepted):
            result = checker(release_payload(patch, architecture), architecture, auth_file)
            results[(minor, patch)] = result
            if result["available"]:
                selected = patch
                break
            unavailable.append((patch, result))

        if selected is not None:
            effective[minor] = selected
        for patch, result in unavailable:
            ignored.append(IgnoredOcpPatch(
                ocp_minor=minor,
                ocp_patch=patch,
                reason=NO_MATCHING_DRIVER_TAGS,
                kernel_version=result["kernel_version"],
                rhel_version=result["rhel_version"],
                gpu_repository=result["gpu_repository"],
                selected_patch=selected,
                checked_at=checked_at,
            ))

    return effective, ignored, results


def build_issue_records(
    state: VersionState,
    active_minors: list[str],
    effective: dict[str, str],
    results: dict[tuple[str, str], dict],
    architecture: str,
    checked_at: str,
) -> list[dict]:
    """Build generic issue records for the reusable issue-synchronization action."""
    records: list[dict] = []
    for minor in sorted(active_minors):
        raw_patch = state.raw_ocp_versions[minor]
        result = results[(minor, raw_patch)]
        selected_patch = effective.get(minor)
        resolved = selected_patch == raw_patch
        title = (
            f'Missing precompiled GPU driver for signed tests: '
            f'OCP {raw_patch} ({architecture})'
        )
        if resolved:
            body = (
                'A matching precompiled GPU driver image is now available.\n\n'
                f'- **OCP patch:** `{raw_patch}`\n'
                f'- **Architecture:** `{architecture}`\n'
                f'- **Driver versions:** `{", ".join(result["driver_versions"])}`\n'
                f'- **Resolved at:** `{checked_at}`\n'
            )
        else:
            body = (
                'The signed-driver workflow ignored this raw OCP patch because no matching '
                'precompiled GPU driver image was found.\n\n'
                f'- **Raw OCP patch:** `{raw_patch}`\n'
                f'- **Effective OCP patch:** `{selected_patch or "none"}`\n'
                f'- **Architecture:** `{architecture}`\n'
                f'- **Kernel:** `{result["kernel_version"]}`\n'
                f'- **Driver repository:** `registry.redhat.io/{result["gpu_repository"]}`\n'
                f'- **Checked at:** `{checked_at}`\n\n'
                'The workflow will reconsider this patch on the next run.'
            )
        records.append({
            'action': 'close' if resolved else 'open',
            'title': title,
            'body': body,
            'labels': ['missing-precompiled-driver'],
        })
    return records


def main() -> None:
    state_path = Path(os.environ.get("VERSION_STATE_PATH", "version_state.json"))
    issue_records_path = Path(os.environ.get("ISSUE_RECORDS_PATH", "issue_records.json"))
    architecture = os.environ.get("GPU_PREFLIGHT_ARCHITECTURE", "amd64")
    required_environment = ("REGISTRY_AUTH_FILE",)
    missing_environment = [name for name in required_environment if not os.environ.get(name)]
    if missing_environment:
        raise ValueError(f"filter_driver_images requires environment: {', '.join(missing_environment)}")

    settings = Settings()
    auth_file = Path(os.environ["REGISTRY_AUTH_FILE"])

    state = load_state(state_path)
    policies = build_support_policies(
        list(state.raw_ocp_versions), settings.support_matrix, settings.support_policies
    )
    active_minors = get_active_ocp_versions(list(state.raw_ocp_versions), policies)
    effective, ignored, results = project_ocp_versions(
        state, active_minors, architecture, auth_file
    )
    checked_at = datetime.now(UTC).isoformat()
    issue_records = build_issue_records(
        state, active_minors, effective, results, architecture, checked_at
    )
    with issue_records_path.open('w', encoding='utf-8') as stream:
        json.dump(issue_records, stream, indent=2)
        stream.write('\n')

    state.effective_ocp_versions = effective
    state.ignored_ocp_patches = ignored
    save_state(state_path, state)
    logger.info(
        "Signed OCP projection: %d raw minors, %d effective minors, %d ignored patches",
        len(state.raw_ocp_versions), len(effective), len(ignored),
    )


if __name__ == "__main__":
    main()
