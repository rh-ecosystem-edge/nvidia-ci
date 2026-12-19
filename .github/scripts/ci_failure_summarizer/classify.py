#!/usr/bin/env python3
"""
CI Failure Classifier — parse Prow URL, fetch build log, classify failure action.

Outputs GitHub Actions step outputs:
  pr_number, job_name, build_id, org_repo, bucket, action, failed_step, error_message
"""

import os
import re
import sys
import urllib.parse
import uuid
from pathlib import Path

import requests

sys.path.insert(0, str(Path(__file__).parent.parent))
from common.utils import get_logger

logger = get_logger(__name__)

# Configuration
GCS_BUCKET = "test-platform-results-public"
DEFAULT_ORG_REPO = "rh-ecosystem-edge_nvidia-ci"


def set_github_output(name: str, value: str):
    """Set a GitHub Actions output variable (handles multiline)."""
    github_output = os.environ.get("GITHUB_OUTPUT")
    if github_output:
        delimiter = f"ghadelimiter_{uuid.uuid4().hex}"
        with open(github_output, "a") as f:
            f.write(f"{name}<<{delimiter}\n{value}\n{delimiter}\n")
    else:
        preview = value[:100] + "..." if len(value) > 100 else value
        print(f"[LOCAL OUTPUT] {name}={preview}")


def parse_prow_url(url: str) -> dict | None:
    """
    Parse a Prow URL to extract job info.

    Expected formats:
    - https://prow.ci.openshift.org/view/gs/{bucket}/pr-logs/pull/org_repo/PR/job-name/build-id
    - gs://{bucket}/pr-logs/pull/org_repo/PR/job-name/build-id
    """
    match = re.search(r'(?:view/gs|gs:/)/([^/]+)/pr-logs/pull/([^/]+)/(\d+)/([^/]+)/(\d+)', url)
    if match:
        return {
            "bucket": match.group(1),
            "org_repo": match.group(2),
            "pr_number": match.group(3),
            "job_name": match.group(4),
            "build_id": match.group(5),
        }
    match = re.search(r'pr-logs/pull/([^/]+)/(\d+)/([^/]+)/(\d+)', url)
    if match:
        return {
            "bucket": GCS_BUCKET,
            "org_repo": match.group(1),
            "pr_number": match.group(2),
            "job_name": match.group(3),
            "build_id": match.group(4),
        }
    return None


def fetch_file_from_gcs(bucket: str, path: str) -> str:
    """Fetch a file from GCS. Raises on failure."""
    url = f"https://storage.googleapis.com/storage/v1/b/{bucket}/o/{urllib.parse.quote(path, safe='')}"
    response = requests.get(url, params={"alt": "media"}, timeout=60)
    response.raise_for_status()
    return response.text


def build_log_path(org_repo: str, pr_number: str, job_name: str, build_id: str) -> str:
    """Construct the GCS path for a build log."""
    return f"pr-logs/pull/{org_repo}/{pr_number}/{job_name}/{build_id}/build-log.txt"


def extract_failed_step(log: str) -> str | None:
    """Extract the first failed step name from the build log."""
    step_match = re.search(r'Step\s+(\S+)\s+failed', log, re.IGNORECASE)
    if step_match:
        step_name = step_match.group(1)
        return re.sub(r'[\s\.\,]+$', '', step_name)
    return None


def classify_action(build_log: str) -> str:
    """
    Determine triage action from the build log's multi-stage phase markers.

    Scans backwards from the failed step line to find the most recent
    ``Running multi-stage phase (pre|test|post)`` marker and maps it:
      pre  → "retrigger"
      test → "ai_analysis"
      post → "merge_advice"
    Falls back to "ai_analysis" (safest default) when no marker is found.
    """
    phase_map = {"pre": "retrigger", "test": "ai_analysis", "post": "merge_advice"}
    lines = build_log.split("\n")

    step_match = re.search(r'Step\s+(\S+)\s+failed', build_log, re.IGNORECASE)
    if step_match:
        fail_idx = build_log.count("\n", 0, step_match.start())
    else:
        fail_idx = None

    start = fail_idx if fail_idx is not None else len(lines) - 1
    for i in range(start, -1, -1):
        m = re.search(r"Running multi-stage phase (\w+)", lines[i])
        if m:
            return phase_map.get(m.group(1), "ai_analysis")

    return "ai_analysis"


def main():
    """Classify a Prow job failure and output results for GitHub Actions."""
    prow_url = os.environ.get("PROW_URL")
    if not prow_url:
        logger.error("PROW_URL environment variable is required")
        sys.exit(1)

    parsed = parse_prow_url(prow_url)
    if not parsed:
        set_github_output("error_message", f"Could not parse Prow URL: {prow_url}")
        sys.exit(0)

    pr_number = parsed["pr_number"]
    job_name = parsed["job_name"]
    build_id = parsed["build_id"]
    org_repo = parsed["org_repo"]
    bucket = parsed["bucket"]

    set_github_output("pr_number", pr_number)
    set_github_output("job_name", job_name)
    set_github_output("build_id", build_id)
    set_github_output("org_repo", org_repo)
    set_github_output("bucket", bucket)

    # For automatic status triggers, skip PRs that are not version updates
    if os.environ.get("GITHUB_EVENT_NAME") == "status":
        github_repo = os.environ.get("GITHUB_REPOSITORY", "")
        gh_token = os.environ.get("GH_TOKEN", "")
        labels_url = f"https://api.github.com/repos/{github_repo}/issues/{pr_number}/labels"
        headers = {"Authorization": f"Bearer {gh_token}"} if gh_token else {}
        try:
            resp = requests.get(labels_url, headers=headers, timeout=10)
            resp.raise_for_status()
            labels = [l["name"] for l in resp.json()]
        except requests.RequestException as e:
            set_github_output("skip", "true")
            set_github_output("error_message", f"Failed to check PR #{pr_number} labels: {e}")
            sys.exit(0)

        is_version_update = any(
            name.startswith("gpu-operator-verification:") for name in labels
        )
        if not is_version_update:
            logger.info(
                "PR #%s has no gpu-operator-verification label; skipping analysis",
                pr_number,
            )
            set_github_output("skip", "true")
            sys.exit(0)
        logger.info("PR #%s is an automatic version update PR; continuing", pr_number)

    log_path = build_log_path(org_repo, pr_number, job_name, build_id)
    try:
        build_log = fetch_file_from_gcs(bucket, log_path)
    except Exception as e:
        set_github_output("error_message", f"Could not fetch build log from {log_path}: {e}")
        sys.exit(0)

    failed_step = extract_failed_step(build_log) or "unknown"
    action = classify_action(build_log)

    set_github_output("action", action)
    set_github_output("failed_step", failed_step)


if __name__ == "__main__":
    main()
