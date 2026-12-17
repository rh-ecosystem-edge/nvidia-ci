#!/usr/bin/env python3
"""
CI Failure Analyzer — AI-powered analysis of GPU Operator test failures.

Uses a local Ollama instance with Llama 3.2 1B to generate concise summaries.
No external API keys required — model runs locally and is cached between runs.

Only runs for failures classified as 'ai_analysis' by classify.py (GPU test
failures in the 'test' phase). Pre/post infrastructure failures are handled
by classify.py directly (retrigger / merge_advice).

Expects PR_NUMBER, JOB_NAME, BUILD_ID env vars (from classify step outputs).
Outputs: summary, error_message via GitHub Actions step outputs.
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

ANSI_RE = re.compile(r"\x1b\[[0-9;]*m")


def strip_ansi(text: str) -> str:
    """Remove ANSI escape sequences before deterministic matching."""
    return ANSI_RE.sub("", text)

# Configuration
GCS_BUCKET = "test-platform-results-public"
DEFAULT_ORG_REPO = "rh-ecosystem-edge_nvidia-ci"
OLLAMA_MODEL = "llama3.2:1b"
OLLAMA_URL = "http://localhost:11434"

SYSTEM_PROMPT = """You are analyzing a CI failure from NVIDIA GPU Operator end-to-end tests on OpenShift.

Identify:
1. Which test(s) failed
2. The GPU component involved (driver/DTK build, ClusterPolicy, GPU device plugin, CUDA validation, NFD labeling, operator deployment)
3. The key error message

Respond in this format:
**Failed test:** <test name>
**Component:** <GPU component>
**Error:** <key error message or timeout>
**Summary:** <1-2 sentence description of what went wrong>

Focus only on GPU-related failures. Ignore infrastructure noise (AWS, networking, DNS).
Do NOT suggest fixes or next steps."""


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


def fetch_file_from_gcs(bucket: str, path: str) -> str:
    """Fetch a file from GCS. Raises on failure."""
    url = f"https://storage.googleapis.com/storage/v1/b/{bucket}/o/{urllib.parse.quote(path, safe='')}"
    response = requests.get(url, params={"alt": "media"}, timeout=60)
    response.raise_for_status()
    return response.text


def build_log_path(org_repo: str, pr_number: str, job_name: str, build_id: str) -> str:
    """Construct the GCS path for a build log."""
    return f"pr-logs/pull/{org_repo}/{pr_number}/{job_name}/{build_id}/build-log.txt"


def build_prow_url(org_repo: str, pr_number: str, job_name: str, build_id: str,
                   bucket: str = GCS_BUCKET) -> str:
    """Construct the Prow UI URL for a build."""
    return (
        f"https://prow.ci.openshift.org/view/gs/{bucket}/"
        f"pr-logs/pull/{org_repo}/{pr_number}/{job_name}/{build_id}"
    )


def _match_test_assertion(log: str) -> str | None:
    """[FAILED] lines with meaningful error messages."""
    for m in re.finditer(r"\[FAILED\]([^\n]*)", log):
        msg = m.group(1).strip()
        if msg and "in [It]" not in msg and "seconds]" not in msg:
            return f"[FAILED] {msg[:180]}"
    return None


def _match_nfd_label(log: str) -> str | None:
    """Expected NFD or MIG node label is missing or has the wrong value."""
    pattern = (
        r"(?:not all \(\d+\) nodes have the label"
        r"|NFD node label check failed to match label"
        r"|error waiting for nodes[^\n]*label"
        r"|Could not find at least one node with label)"
        r"\s+[\x27\x22]?([^\x27\x22 ]+)[\x27\x22]?"
    )
    match = re.search(pattern, log, re.IGNORECASE)
    return f"Missing expected node label {match.group(1)}" if match else None


def _match_object_readiness_timeout(log: str) -> str | None:
    """A GPU-related object did not reach its expected state in time."""
    pattern = (
        r"(?:error|Error)\s+waiting\s+for\s+"
        r"(ClusterPolicy|ClusterServiceVersion|NVIDIADriver|GPUCluster)"
        r"\s+to\s+(?:be\s+|become\s+|reach\s+)?(?:in\s+)?"
        r"(ready|Ready|succeeded|Succeeded|running|Running)"
        r"(?![^\n]*<nil>)[^\n]*"
    )
    match = re.search(pattern, log, re.IGNORECASE)
    if not match:
        return None
    obj, state = match.groups()
    return f"{obj} did not become {state.lower()}: {match.group(0)[:180]}"


def _match_operator_deployment_timeout(log: str) -> str | None:
    """NFD or GPU operator deployment did not complete in time."""
    pattern = (
        r"(?:timed out|timeout)\s+waiting\s+(?:for|to deploy)\s+"
        r"(?:NFD operator|GPU operator)"
        r"[^\n]*"
    )
    match = re.search(pattern, log, re.IGNORECASE)
    return match.group(0)[:200] if match else None


def _match_olm_csv_install(log: str) -> str | None:
    """GPU Operator or NFD OLM/CSV installation failed."""
    pattern = (
        r"(?:error getting (?:NFD|GPU) packagemanifest"
        r"|error creating custom (?:NFD|GPU) catalogsource"
        r"|error creating operatorgroup"
        r"|error creating subscription"
        r"|error from deploy\.DeployBundle\(\)"
        r"|error trying to pull GPU operator deployment"
        r"|error getting list of CSVs"
        r"|error pulling CSV from cluster"
        r"|Exactly one GPU operator CSV is expected"
        r"|CSV Phase is not succeeded"
        r"|Error from pulling almExamples from csv)"
        r"[^\n]*"
    )
    match = re.search(pattern, log, re.IGNORECASE)
    return match.group(0)[:200] if match else None


def _match_cluster_policy_create_pull(log: str) -> str | None:
    """ClusterPolicy creation, patching, or lookup failed."""
    pattern = (
        r"(?:Failed to parse existing ClusterPolicy patch"
        r"|Failed to marshal combined ClusterPolicy patch"
        r"|Error Creating ClusterPolicy from csv almExamples"
        r"|error pulling ClusterPolicy[^\n]*from cluster)"
        r"[^\n]*"
    )
    match = re.search(pattern, log, re.IGNORECASE)
    return match.group(0)[:200] if match else None


def _match_gpu_node_discovery(log: str) -> str | None:
    """GPU nodes or cluster architecture could not be discovered."""
    pattern = (
        r"(?:No GPU worker nodes found"
        r"|Failed to list GPU worker nodes"
        r"|error getting cluster architecture)"
        r"[^\n]*"
    )
    match = re.search(pattern, log, re.IGNORECASE)
    return match.group(0)[:200] if match else None


def _match_gpu_count(log: str) -> str | None:
    """GPU worker nodes did not expose a usable GPU count."""
    pattern = (
        r"(?:error getting GPU count from GPU nodes"
        r"|no GPU count found on nodes matching)"
        r"[^\n]*"
    )
    match = re.search(pattern, log, re.IGNORECASE)
    return match.group(0)[:200] if match else None


def _match_mig_state(log: str) -> str | None:
    """MIG state or labels did not reach the expected value."""
    pattern = (
        r"(?:error checking MIG status on GPU nodes"
        r"|Could not find at least one node with label[^\n]*set to 'success')"
        r"[^\n]*"
    )
    match = re.search(pattern, log, re.IGNORECASE)
    return match.group(0)[:200] if match else None


def _match_gpu_workload_setup(log: str) -> str | None:
    """A gpu-burn namespace, configmap, pod, or log could not be prepared."""
    pattern = (
        r"(?:error|Error)\s+(?:creating|labeling|pulling|getting|deleting)"
        r"[^\n]*gpu[- ]burn[^\n]*"
        r"(?:namespace|configmap|pod|logs)"
        r"[^\n]*"
    )
    match = re.search(pattern, log, re.IGNORECASE)
    return match.group(0)[:200] if match else None


def _match_gpu_workload_execution(log: str) -> str | None:
    """The gpu-burn workload did not schedule, run, or finish successfully."""
    pattern = (
        r"gpu[- ]burn[^\n]*"
        r"(?:was not scheduled"
        r"|did not reach Running or Succeeded phase"
        r"|timeout waiting for"
        r"|execution was FAILED)"
        r"[^\n]*"
    )
    match = re.search(pattern, log, re.IGNORECASE)
    return match.group(0)[:200] if match else None


def _match_precompiled_driver(log: str) -> str | None:
    """Precompiled driver version, branch, or image selection failed."""
    pattern = (
        r"(?:Failed to discover precompiled driver version"
        r"|NVIDIAGPU_PRECOMPILED_DRIVER_BRANCH=[^\n]*produced no valid branches"
        r"|Failed to determine precompiled driver image for kernel"
        r"|failed to update driver branch versions file with failure markers)"
        r"[^\n]*"
    )
    match = re.search(pattern, log, re.IGNORECASE)
    return match.group(0)[:200] if match else None


def _match_image_pull(log: str) -> str | None:
    """Image pull errors, preferring detailed 'Failed to pull' messages."""
    if not re.search(r"(ImagePullBackOff|ErrImagePull)", log, re.IGNORECASE):
        return None
    detailed = re.search(r"Failed to pull image[^\n]+", log, re.IGNORECASE)
    fallback = re.search(r"(ImagePullBackOff|ErrImagePull)[^\n]*", log, re.IGNORECASE)
    return (detailed or fallback).group(0)[:200]


def _match_fatal(log: str) -> str | None:
    """Fatal-level log messages."""
    match = re.search(r"level=fatal msg=[^\n]+", log)
    return match.group(0)[:200] if match else None


# Specific GPU test signatures are intentionally before generic fallbacks.
ERROR_PATTERNS = [
    ("NFD Label Missing", _match_nfd_label),
    ("GPU Count Missing", _match_gpu_count),
    ("GPU Workload Execution Failure", _match_gpu_workload_execution),
    ("GPU Workload Setup Failure", _match_gpu_workload_setup),
    ("Precompiled Driver Failure", _match_precompiled_driver),
    ("ClusterPolicy Create/Pull Failure", _match_cluster_policy_create_pull),
    ("MIG State Failure", _match_mig_state),
    ("OLM Install Failure", _match_olm_csv_install),
    ("Operator Deployment Timeout", _match_operator_deployment_timeout),
    ("Object Readiness Timeout", _match_object_readiness_timeout),
    ("Image Pull Failed", _match_image_pull),
    ("Test Assertion Failed", _match_test_assertion),
    ("Fatal Error", _match_fatal),
]


def extract_key_errors(log: str) -> dict:
    """
    Extract GPU test failure information from build log.

    Focused on errors relevant to GPU Operator e2e test failures — this
    function only runs for failures already classified as 'ai_analysis'
    (test phase). Infrastructure patterns (build timeout, bootstrap,
    cluster provisioning) are handled by classify.py.
    """
    clean_log = strip_ansi(log)
    result = {
        "failed_step": None,
        "root_cause": None,
        "root_cause_category": None,
    }

    step_match = re.search(r"Step\s+(\S+)\s+failed", clean_log, re.IGNORECASE)
    if step_match:
        result["failed_step"] = re.sub(r"[\s.,]+$", "", step_match.group(1))

    for category, matcher in ERROR_PATTERNS:
        root_cause = matcher(clean_log)
        if root_cause:
            result["root_cause"] = root_cause
            result["root_cause_category"] = category
            return result

    result["root_cause"] = "Could not determine specific error"
    result["root_cause_category"] = "Unknown"
    return result

def ai_fallback_detect_error(log: str) -> dict | None:
    """
    AI fallback for when deterministic patterns fail to detect the error.
    Returns dict with 'root_cause' and 'root_cause_category' or None if AI unavailable.
    """
    VALID_CATEGORIES = {
        "Image Pull Failed", "Out of Memory", "Connection Error",
        "Timeout", "Test Failed", "Unknown"
    }

    # Check if Ollama is available — return None if not (expected during setup)
    response = requests.get(f"{OLLAMA_URL}/api/tags", timeout=5)
    if response.status_code != 200:
        return None

    lines = log.split('\n')
    error_lines = []
    error_keywords = ['error', 'failed', 'fatal', 'unable', 'timeout', 'refused',
                      'backoff', 'crash', 'panic', 'oom']

    for i, line in enumerate(lines):
        if any(kw in line.lower() for kw in error_keywords):
            start = max(0, i - 1)
            end = min(len(lines), i + 2)
            for j in range(start, end):
                clean = re.sub(r'\x1b\[[0-9;]*m', '', lines[j])[:200]
                if clean.strip() and clean not in error_lines:
                    error_lines.append(clean)

    error_lines.append("\n--- FINAL OUTPUT ---")
    for line in lines[-30:]:
        clean = re.sub(r'\x1b\[[0-9;]*m', '', line)[:200]
        if clean.strip():
            error_lines.append(clean)

    log_excerpt = '\n'.join(error_lines[-50:])[:3000]

    detect_prompt = """You are analyzing a GPU Operator e2e test failure log.
Find the MOST SPECIFIC error — not just "failed" but WHY it failed.

Respond with ONLY these 2 lines (no other text):
CATEGORY: <one of: Image Pull Failed, Out of Memory, Connection Error, Timeout, Test Failed, Unknown>
ERROR: <the specific error message from the log, max 150 chars>"""

    payload = {
        "model": OLLAMA_MODEL,
        "messages": [
            {"role": "system", "content": detect_prompt},
            {"role": "user", "content": f"Find the root cause error in this log:\n\n{log_excerpt}"}
        ],
        "stream": False,
        "options": {"temperature": 0.1, "num_predict": 100},
    }

    response = requests.post(f"{OLLAMA_URL}/api/chat", json=payload, timeout=120)
    response.raise_for_status()
    result = response.json()

    if "message" not in result or "content" not in result["message"]:
        return None

    content = result["message"]["content"].strip()
    category_match = re.search(r'CATEGORY:\s*(.+)', content)
    error_match = re.search(r'ERROR:\s*(.+)', content)

    if category_match and error_match:
        category = category_match.group(1).strip()
        if category not in VALID_CATEGORIES:
            category = "Test Failed"
        return {
            "root_cause_category": f"[AI] {category}",
            "root_cause": error_match.group(1).strip()[:200]
        }

    return None


def extract_relevant_log(log: str, key_errors: dict, max_chars: int = 2000) -> str:
    """Build a focused summary of the log with extracted errors."""
    sections = []

    if key_errors.get("failed_step"):
        sections.append(f"FAILED STEP: {key_errors['failed_step']}")
    if key_errors.get("root_cause"):
        sections.append(f"ROOT CAUSE: {key_errors['root_cause']}")
    if key_errors.get("root_cause_category"):
        sections.append(f"CATEGORY: {key_errors['root_cause_category']}")

    sections.append("\n--- KEY LOG LINES ---\n")

    lines = log.split('\n')
    error_keywords = ['refused', 'timeout', 'failed to', 'unable to', 'fatal', 'panic', 'oomkilled', '[failed]']
    important_lines = []
    seen_ranges = set()

    for i, line in enumerate(lines):
        if '->' in line and '/' in line:
            continue
        line_lower = line.lower()
        if any(kw in line_lower for kw in error_keywords):
            start = max(0, i - 1)
            end = min(len(lines), i + 2)
            range_key = (start, end)
            if range_key not in seen_ranges:
                seen_ranges.add(range_key)
                for j in range(start, end):
                    clean = re.sub(r'\x1b\[[0-9;]*m', '', lines[j])
                    important_lines.append(clean[:150])
                important_lines.append("---")

    important_lines.append("\n--- FINAL STATUS ---")
    for line in lines[-10:]:
        clean = re.sub(r'\x1b\[[0-9;]*m', '', line)
        important_lines.append(clean[:150])

    sections.extend(important_lines[:20])

    result = '\n'.join(sections)
    if len(result) > max_chars:
        result = result[:max_chars]
    return result


def summarize_with_ollama(job_name: str, build_log: str, key_errors: dict) -> str:
    """Generate a TL;DR summary using local Ollama instance. Raises on failure."""
    relevant_log = extract_relevant_log(build_log, key_errors)

    payload = {
        "model": OLLAMA_MODEL,
        "messages": [
            {"role": "system", "content": SYSTEM_PROMPT},
            {"role": "user", "content": f"Job: {job_name}\n\nLog:\n{relevant_log}\n\nBriefly explain what failed:"}
        ],
        "stream": False,
        "options": {"temperature": 0.3, "num_predict": 100},
    }

    response = requests.post(f"{OLLAMA_URL}/api/chat", json=payload, timeout=180)
    response.raise_for_status()

    result = response.json()
    if "message" not in result or "content" not in result["message"]:
        raise ValueError("Unexpected Ollama response format: missing 'message.content'")

    return result["message"]["content"].strip()


def format_comment(job_name: str, build_id: str, summary: str, prow_url: str,
                   key_errors: dict) -> str:
    """Format the PR comment with prominent error display."""
    failed_step = key_errors.get("failed_step")
    root_cause = key_errors.get("root_cause")
    root_cause_category = key_errors.get("root_cause_category")

    safe_job_name = job_name.replace("`", "'") if job_name else "Unknown"
    safe_failed_step = failed_step.replace("`", "'") if failed_step else None

    info_lines = []
    if safe_failed_step:
        info_lines.append(f"**Failed Step:** `{safe_failed_step}`")
    if root_cause_category:
        info_lines.append(f"**Failure Type:** {root_cause_category}")

    info_section = "\n".join(info_lines)

    root_cause_section = ""
    if root_cause and root_cause != "Could not determine specific error":
        safe_root_cause = root_cause.replace("```", "``​`")
        root_cause_section = f"\n\n**Error:**\n```\n{safe_root_cause}\n```"

    return f"""## 🔴 CI Failure: `{safe_job_name}`

{info_section}{root_cause_section}

**Analysis:** {summary}

---
<sub>🤖 [View full logs]({prow_url}) | Build: `{build_id}`</sub>
"""


def main():
    """Run AI analysis on a classified GPU Operator test failure."""
    try:
        pr_number = os.environ.get("PR_NUMBER")
        job_name = os.environ.get("JOB_NAME")
        build_id = os.environ.get("BUILD_ID")
        org_repo = os.environ.get("ORG_REPO", DEFAULT_ORG_REPO)
        bucket = os.environ.get("GCS_BUCKET", GCS_BUCKET)

        if not all([pr_number, job_name, build_id]):
            logger.error("Missing required parameters: PR_NUMBER, JOB_NAME, BUILD_ID")
            sys.exit(1)

        log_path = build_log_path(org_repo, pr_number, job_name, build_id)
        build_log = fetch_file_from_gcs(bucket, log_path)

        key_errors = extract_key_errors(build_log)

        if key_errors.get("root_cause_category") == "Unknown":
            ai_result = ai_fallback_detect_error(build_log)
            if ai_result:
                key_errors["root_cause"] = ai_result["root_cause"]
                key_errors["root_cause_category"] = ai_result["root_cause_category"]

        summary = summarize_with_ollama(job_name, build_log, key_errors)

        prow_url = build_prow_url(org_repo, pr_number, job_name, build_id, bucket)
        comment = format_comment(job_name, build_id, summary, prow_url, key_errors)

        set_github_output("summary", comment)

        # Also print for local testing
        print("\n" + "=" * 60)
        print(comment)
        print("=" * 60 + "\n")

    except Exception as e:
        set_github_output("error_message", f"{type(e).__name__}: {e}")
        sys.exit(0)


if __name__ == "__main__":
    main()
