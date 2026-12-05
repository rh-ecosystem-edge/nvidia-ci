"""Names and paths for Prow test artifacts."""

import re
from typing import Optional

SIGNED_REQUEST = "nno-doca2-signed-request.json"
DISCOVERY_RESULT = "nno-discovery-result.json"
SIGNED_DRIVER_IMAGES = "nno-signed-driver-images.json"
STEP_RESULT_STEM = "nno-step-result"
STEP_RESULT_PREFIX = f"{STEP_RESULT_STEM}-"


def presubmit_index_build_path(link: str, job: str, build_id: str) -> Optional[str]:
    """Resolve an index link only if it matches its job and build ID."""
    match = re.fullmatch(
        rf"gs://test-platform-results-public/(pr-logs/pull/rh-ecosystem-edge_nvidia-ci/[0-9]+/"
        rf"{re.escape(job)}/{re.escape(build_id)})",
        link,
    )
    return match[1] if match else None
