"""Detect raw OCP and GPU Operator versions for the version pipeline."""

from __future__ import annotations

import json
import os
from pathlib import Path

from common.utils import logger
from gpu_operator_versions.nvidia_gpu_operator import get_operator_versions, get_sha
from gpu_operator_versions.openshift import fetch_ocp_patch_candidates
from gpu_operator_versions.settings import Settings
from gpu_operator_versions.version_pipeline import (
    STATE_SCHEMA_VERSION,
    VersionState,
    save_state,
)
from gpu_operator_versions.version_utils import get_latest_versions


def main() -> None:
    settings = Settings()
    output_path = Path(os.environ.get("VERSION_STATE_PATH", "version_state.json"))
    source_commit = os.environ.get("SOURCE_COMMIT")
    if not source_commit:
        raise ValueError("SOURCE_COMMIT is required")

    gpu_main_latest = get_sha(settings)
    all_gpu_versions = get_operator_versions(settings)
    raw_ocp_patch_candidates = fetch_ocp_patch_candidates(settings)
    raw_ocp_versions = {
        minor: patches[0] for minor, patches in raw_ocp_patch_candidates.items() if patches
    }

    latest_gpu_channels = get_latest_versions(list(all_gpu_versions), 2)
    gpu_versions = {channel: all_gpu_versions[channel] for channel in latest_gpu_channels}

    with Path(settings.version_file_path).open(encoding="utf-8") as stream:
        old_versions = json.load(stream)

    state = VersionState(
        schema_version=STATE_SCHEMA_VERSION,
        source_commit=source_commit,
        raw_ocp_versions=raw_ocp_versions,
        raw_ocp_patch_candidates=raw_ocp_patch_candidates,
        gpu_versions=gpu_versions,
        gpu_main_latest=gpu_main_latest,
        old_versions=old_versions,
        latest_gpu_channels=latest_gpu_channels,
    )
    save_state(output_path, state)
    logger.info(
        "Raw version state written to %s: %d OCP minors, source=%s",
        output_path, len(raw_ocp_versions), source_commit,
    )


if __name__ == "__main__":
    main()
