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


def _extract_failed_step(clean_log: str) -> str | None:
    """Extract the Prow step that failed."""
    match = re.search(r"Step\s+(\S+)\s+failed", clean_log, re.IGNORECASE)
    if not match:
        return None
    return re.sub(r"[\s.,]+$", "", match.group(1))


def _nearest_failure_anchor(lines: list[str], start_index: int | None) -> int | None:
    """Find the nearest useful test-failure marker before the failed step."""
    if start_index is None:
        start_index = len(lines) - 1

    for index in range(start_index, -1, -1):
        if "• [FAILED]" in lines[index]:
            return index
    for index in range(start_index, -1, -1):
        if "[FAILED]" in lines[index]:
            return index
    for index in range(start_index, -1, -1):
        if re.search(r"level=fatal|level=error|panic:", lines[index], re.IGNORECASE):
            return index
    return start_index


def _extract_root_cause(lines: list[str], anchor_index: int | None) -> str | None:
    """Extract the first meaningful Ginkgo assertion near the failure anchor."""
    if anchor_index is None:
        return None

    for index in range(anchor_index, min(len(lines), anchor_index + 40)):
        if "[FAILED]" not in lines[index]:
            continue
        message = lines[index].split("[FAILED]", 1)[1].strip()
        if message and "in [It]" not in message and "seconds]" not in message:
            return message[:200]

    return lines[anchor_index][:200]


def extract_key_errors(log: str) -> dict:
    """
    Extract focused test-failure context for the AI summarizer.

    This deliberately does not classify the failure into a component-specific
    category. It locates the failed Prow step and the nearest Ginkgo/error
    marker so the model can summarize the actual log wording.
    """
    clean_log = strip_ansi(log)
    lines = clean_log.splitlines()
    failed_step = _extract_failed_step(clean_log)

    step_index = None
    if failed_step:
        step_index = next(
            (
                index
                for index, line in enumerate(lines)
                if failed_step in line and "failed" in line.lower()
            ),
            None,
        )

    anchor_index = _nearest_failure_anchor(lines, step_index)
    return {
        "failed_step": failed_step,
        "root_cause": _extract_root_cause(lines, anchor_index),
        "root_cause_category": "GPU test failure",
    }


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
    """Build a focused excerpt around the nearest test-failure marker."""
    clean_log = strip_ansi(log)
    lines = clean_log.splitlines()
    sections = []

    if key_errors.get("failed_step"):
        sections.append(f"FAILED STEP: {key_errors['failed_step']}")
    if key_errors.get("root_cause"):
        sections.append(f"KEY ASSERTION: {key_errors['root_cause']}")

    failed_step = key_errors.get("failed_step")
    step_index = None
    if failed_step:
        step_index = next(
            (
                index
                for index, line in enumerate(lines)
                if failed_step in line and "failed" in line.lower()
            ),
            None,
        )

    anchor_index = _nearest_failure_anchor(lines, step_index)
    if anchor_index is not None:
        start = max(0, anchor_index - 3)
        end = min(len(lines), anchor_index + 40)
        sections.append("\n--- FAILURE CONTEXT ---\n")
        sections.extend(line[:200] for line in lines[start:end] if line.strip())

    sections.append("\n--- FINAL STATUS ---\n")
    sections.extend(line[:200] for line in lines[-10:] if line.strip())

    result = "\n".join(sections)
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
    safe_job_name = job_name.replace("`", "'") if job_name else "Unknown"
    safe_failed_step = failed_step.replace("`", "'") if failed_step else None

    info_lines = []
    if safe_failed_step:
        info_lines.append(f"**Failed Step:** `{safe_failed_step}`")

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
