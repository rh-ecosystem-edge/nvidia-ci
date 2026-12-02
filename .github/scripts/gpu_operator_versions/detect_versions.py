"""Detect version changes and produce the initial version pipeline state."""

from __future__ import annotations

import json
import os
from pathlib import Path

from common.utils import logger
from gpu_operator_versions.settings import Settings
from gpu_operator_versions.openshift import fetch_ocp_versions
from gpu_operator_versions.nvidia_gpu_operator import get_operator_versions, get_sha
from gpu_operator_versions.settings import build_support_policies
from gpu_operator_versions.update_versions import (
    VERSION_GPU_MAIN_LATEST,
    VERSION_GPU_OPERATOR,
    VERSION_OCP,
    apply_diffs,
    calculate_diffs,
    create_tests_matrix,
    get_gpu_releases_for_tests,
)
from gpu_operator_versions.version_utils import get_latest_versions
from gpu_operator_versions.version_pipeline import (
    STATE_SCHEMA_VERSION,
    TestTarget,
    VersionState,
    save_state,
)


def main() -> None:
    settings = Settings()
    output_path = Path(os.environ.get("VERSION_STATE_PATH", "version_state.json"))
    source_commit = os.environ.get("SOURCE_COMMIT")
    if not source_commit:
        raise ValueError("SOURCE_COMMIT is required")

    sha = get_sha(settings)
    all_gpu_versions = get_operator_versions(settings)
    ocp_versions = fetch_ocp_versions(settings)

    latest_gpu_channels = get_latest_versions(list(all_gpu_versions), 2)
    gpu_versions = {channel: all_gpu_versions[channel] for channel in latest_gpu_channels}
    new_versions = {
        VERSION_GPU_MAIN_LATEST: sha,
        VERSION_GPU_OPERATOR: gpu_versions,
        VERSION_OCP: ocp_versions,
    }

    with Path(settings.version_file_path).open(encoding="utf-8") as stream:
        old_versions = json.load(stream)

    diffs, gpu_catalog_entries = calculate_diffs(
        old_versions,
        new_versions,
        ocp_versions=ocp_versions,
        support_matrix=settings.support_matrix,
        check_catalog=settings.check_catalog_availability,
    )
    final_versions = apply_diffs(old_versions, diffs) if diffs else old_versions
    gpu_releases = get_gpu_releases_for_tests(final_versions, latest_gpu_channels)
    policies = build_support_policies(
        list(ocp_versions), settings.support_matrix, settings.support_policies
    )
    tests = create_tests_matrix(
        diffs,
        list(ocp_versions),
        gpu_releases,
        policies,
        gpu_catalog_entries,
    )
    state = VersionState(
        schema_version=STATE_SCHEMA_VERSION,
        source_commit=source_commit,
        ocp_versions=ocp_versions,
        gpu_versions=gpu_versions,
        latest_gpu_channels=latest_gpu_channels,
        diffs=diffs,
        gpu_catalog_entries=gpu_catalog_entries,
        final_versions=final_versions,
        gpu_releases=gpu_releases,
        planned_tests=sorted(TestTarget.from_tuple(item) for item in tests),
        update_version_file=bool(diffs),
    )
    save_state(output_path, state)
    logger.info(
        "Version state written to %s: %d planned tests, source=%s",
        output_path, len(state.planned_tests), source_commit,
    )


if __name__ == "__main__":
    main()
