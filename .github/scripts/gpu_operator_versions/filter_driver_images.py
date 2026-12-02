"""Filter planned signed tests whose precompiled GPU driver images are absent."""

from __future__ import annotations

import os
from datetime import datetime, timezone
from pathlib import Path

from common.utils import logger
from gpu_operator_versions.driver_alerts import alert_driver_found, alert_missing_driver
from gpu_operator_versions.driver_images import check_driver_availability, release_payload
from gpu_operator_versions.version_pipeline import (
    filter_ocp_versions,
    load_state,
    required_ocp_versions,
    save_state,
)


def main() -> None:
    state_path = Path(os.environ.get("VERSION_STATE_PATH", "version_state.json"))
    architecture = os.environ.get("GPU_PREFLIGHT_ARCHITECTURE", "amd64")
    required_environment = ("REGISTRY_AUTH_FILE", "GITHUB_TOKEN", "GPU_PREFLIGHT_GITHUB_REPO")
    missing_environment = [name for name in required_environment if not os.environ.get(name)]
    if missing_environment:
        raise ValueError(f"filter_driver_images requires environment: {', '.join(missing_environment)}")
    auth_file = Path(os.environ["REGISTRY_AUTH_FILE"])
    github_token = os.environ["GITHUB_TOKEN"]
    github_repository = os.environ["GPU_PREFLIGHT_GITHUB_REPO"]

    state = load_state(state_path)
    required = required_ocp_versions(state)
    if not required:
        logger.info("No planned tests require a precompiled driver image check")
        save_state(state_path, state)
        return

    unavailable: set[str] = set()
    timestamp = datetime.now(timezone.utc).isoformat()
    for ocp_minor in required:
        ocp_patch = state.ocp_versions.get(ocp_minor)
        if not ocp_patch:
            raise ValueError(f"planned OCP version {ocp_minor} has no release patch")
        payload = release_payload(ocp_patch, architecture)
        result = check_driver_availability(payload, architecture, auth_file)
        result["ocp_minor"] = ocp_minor
        result["ocp_patch"] = ocp_patch
        if result["available"]:
            alert_driver_found(
                github_token, github_repository, ocp_patch, architecture, result, timestamp
            )
        else:
            unavailable.add(ocp_minor)
            alert_missing_driver(
                github_token, github_repository, ocp_patch, architecture, result, timestamp
            )

    filter_ocp_versions(state, unavailable)
    save_state(state_path, state)
    logger.info(
        "Driver filter complete: %d/%d required OCP versions have images",
        len(required) - len(unavailable), len(required),
    )


if __name__ == "__main__":
    main()
