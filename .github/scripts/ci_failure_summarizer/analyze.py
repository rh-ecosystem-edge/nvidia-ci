#!/usr/bin/env python3
"""
CI Failure Analyzer — AI-powered analysis of GPU Operator test failures.

Uses a local llama.cpp server with Qwen3 1.7B Q8_0 to generate concise summaries.
No external API keys required — model runs locally and is cached between runs.

Only runs for failures classified as 'ai_analysis' by classify.py (GPU test
failures in the 'test' phase). Pre/post infrastructure failures are handled
by classify.py directly (retrigger / merge_advice).

Expects PR_NUMBER, JOB_NAME, BUILD_ID, and optionally FAILED_STEP env vars.
Outputs: summary, error_message via GitHub Actions step outputs.
"""

import os
import re
import sys
import time
import urllib.parse
import xml.etree.ElementTree as ET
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
LLAMA_CPP_MODEL = os.environ.get("LLAMA_CPP_MODEL", "Qwen3-1.7B-Q8_0")
LLAMA_CPP_URL = os.environ.get("LLAMA_CPP_URL", "http://localhost:8080/v1")
JUNIT_FILENAME = "gpu_suite_test_junit.xml"
JUNIT_RETRY_ATTEMPTS = 3
JUNIT_RETRY_DELAY = 1.0
SYSTEM_PROMPT = """Summarize this NVIDIA GPU Operator end-to-end test failure in 1-2 sentences.

Mention the failed test and the key error. Focus only on the GPU test failure and ignore infrastructure noise.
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


def build_junit_path(org_repo: str, pr_number: str, job_name: str, build_id: str,
                    failed_step: str) -> str:
    """Construct the GCS path for the GPU suite JUnit XML artifact."""
    return (
        f"pr-logs/pull/{org_repo}/{pr_number}/{job_name}/{build_id}/"
        f"artifacts/{failed_step}/gpu-operator-e2e/artifacts/{JUNIT_FILENAME}"
    )


def fetch_junit_xml(bucket: str, path: str) -> str | None:
    """Fetch JUnit XML, retrying transient GCS 503 responses."""
    delay = JUNIT_RETRY_DELAY
    for attempt in range(1, JUNIT_RETRY_ATTEMPTS + 1):
        try:
            return fetch_file_from_gcs(bucket, path)
        except requests.HTTPError as error:
            response = error.response
            if response is not None and response.status_code == 404:
                logger.info("JUnit XML artifact not found at %s", path)
                return None
            if response is not None and response.status_code == 503 and attempt < JUNIT_RETRY_ATTEMPTS:
                logger.warning(
                    "GCS returned HTTP 503 for %s; retrying in %.1f seconds",
                    path, delay,
                )
                time.sleep(delay)
                delay *= 2
                continue
            raise


def extract_junit_failure(xml_text: str, failed_step: str | None) -> dict | None:
    """Extract the first failed testcase from a JUnit XML artifact."""
    root = ET.fromstring(xml_text)

    for testcase in root.iter("testcase"):
        failure = testcase.find("failure")
        if failure is None:
            continue

        test_name = testcase.get("name") or "Unknown GPU test"
        failure_message = failure.get("message") or (failure.text or "").strip()
        if not failure_message:
            continue

        return {
            "failed_step": failed_step or "unknown",
            "failed_test": test_name,
            "root_cause": failure_message,
            "root_cause_category": "GPU test failure",
            "context": (
                f"FAILED STEP: {failed_step or 'unknown'}\n"
                f"FAILED TEST: {test_name}\nFAILURE: {failure_message}"
            ),
        }

    return None


def _extract_failed_step(clean_log: str) -> str | None:
    """Extract the Prow step that failed."""
    match = re.search(r"Step\s+(\S+)\s+failed", clean_log, re.IGNORECASE)
    if not match:
        return None
    return re.sub(r"[\s.,]+$", "", match.group(1))


def _nearest_failure_anchor(lines: list[str], start_index: int | None) -> int | None:
    """Find the nearest useful test-failure marker before the failed step."""
    if not lines:
        return None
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
    return None


def _find_failed_step_index(lines: list[str], failed_step: str | None) -> int | None:
    """Find the actual `Step ... failed` record for the extracted step."""
    if not failed_step:
        return None
    pattern = re.compile(rf"Step\s+{re.escape(failed_step)}\s+failed", re.IGNORECASE)
    return next((index for index, line in enumerate(lines) if pattern.search(line)), None)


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

    step_index = _find_failed_step_index(lines, failed_step)
    anchor_index = _nearest_failure_anchor(lines, step_index)
    root_cause = _extract_root_cause(lines, anchor_index)
    return {
        "failed_step": failed_step,
        "root_cause": root_cause,
        "root_cause_category": "GPU test failure" if root_cause else "Unknown",
    }


AI_FALLBACK_CATEGORIES = frozenset({
    "Image Pull Failed", "Out of Memory", "Connection Error",
    "Timeout", "Test Failed", "Unknown",
})

AI_FALLBACK_PROMPT = """You are analyzing a GPU Operator e2e test failure log.
Find the MOST SPECIFIC error — not just "failed" but WHY it failed.

Respond with ONLY these 2 lines (no other text):
CATEGORY: <one of: Image Pull Failed, Out of Memory, Connection Error, Timeout, Test Failed, Unknown>
ERROR: <the specific error message from the log, max 150 chars>"""


def _fallback_error_lines(log: str) -> list[str]:
    """Select unique error lines and the final output for the fallback prompt."""
    lines = strip_ansi(log).splitlines()
    keywords = ("error", "failed", "fatal", "unable", "timeout", "refused",
                "backoff", "crash", "panic", "oom")
    selected: list[str] = []
    seen: set[str] = set()

    def add_line(line: str) -> None:
        clean = line[:200]
        if clean.strip() and clean not in seen:
            seen.add(clean)
            selected.append(clean)

    for index, line in enumerate(lines):
        if any(keyword in line.lower() for keyword in keywords):
            for context_index in range(max(0, index - 1), min(len(lines), index + 2)):
                add_line(lines[context_index])

    selected.append("\n--- FINAL OUTPUT ---")
    for line in lines[-30:]:
        clean = line[:200]
        if clean.strip():
            selected.append(clean)

    return selected[-50:]


def _fallback_payload(log: str) -> dict:
    """Build the concise fallback request payload."""
    log_excerpt = "\n".join(_fallback_error_lines(log))[:3000]
    return {
        "model": LLAMA_CPP_MODEL,
        "messages": [
            {"role": "system", "content": AI_FALLBACK_PROMPT},
            {"role": "user", "content": f"Find the root cause error in this log:\n\n{log_excerpt}"},
        ],
        "temperature": 0.1,
        "max_tokens": 128,
    }


def _parse_fallback_content(content: str) -> dict | None:
    """Parse the preferred two-line response or a meaningful plain-text reply."""
    category_match = re.search(r"CATEGORY:\s*(.+)", content)
    error_match = re.search(r"ERROR:\s*(.+)", content)
    if category_match and error_match:
        category = category_match.group(1).strip()
        if category not in AI_FALLBACK_CATEGORIES:
            category = "Test Failed"
        return {
            "root_cause_category": f"[AI] {category}",
            "root_cause": error_match.group(1).strip()[:200],
        }

    plain_text = content.strip()
    if plain_text:
        return {
            "root_cause_category": "[AI] Test Failed",
            "root_cause": plain_text[:200],
        }

    return None


def ai_fallback_detect_error(log: str) -> dict:
    """Use the local model to identify an error missed by deterministic extraction."""
    response = requests.post(
        f"{LLAMA_CPP_URL}/chat/completions", json=_fallback_payload(log), timeout=120,
    )
    response.raise_for_status()
    content = response.json()["choices"][0]["message"]["content"].strip()
    return _parse_fallback_content(content)


def extract_relevant_log(log: str, key_errors: dict, max_chars: int = 2000) -> str:
    """Build a focused excerpt around the nearest test-failure marker."""
    if key_errors.get("context"):
        return key_errors["context"][:max_chars]

    clean_log = strip_ansi(log)
    lines = clean_log.splitlines()
    sections = []

    if key_errors.get("failed_step"):
        sections.append(f"FAILED STEP: {key_errors['failed_step']}")
    if key_errors.get("root_cause"):
        sections.append(f"KEY ASSERTION: {key_errors['root_cause']}")

    failed_step = key_errors.get("failed_step")
    step_index = _find_failed_step_index(lines, failed_step)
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


def summarize_with_llama_cpp(job_name: str, build_log: str, key_errors: dict) -> str:
    """Generate a concise summary using a local llama.cpp server."""
    relevant_log = extract_relevant_log(build_log, key_errors)
    payload = {
        "model": LLAMA_CPP_MODEL,
        "messages": [
            {"role": "system", "content": SYSTEM_PROMPT},
            {"role": "user", "content": f"Job: {job_name}\n\nLog:\n{relevant_log}\n\nBriefly explain what failed:"},
        ],
        "temperature": 0.3,
        "max_tokens": 128,
    }
    response = requests.post(f"{LLAMA_CPP_URL}/chat/completions", json=payload, timeout=180)
    response.raise_for_status()
    result = response.json()
    if not result.get("choices"):
        raise ValueError("Unexpected llama.cpp response format: missing choices")
    content = result["choices"][0].get("message", {}).get("content")
    if not content:
        raise ValueError("Unexpected llama.cpp response format: missing message content")
    return content.strip()


def format_comment(job_name: str, build_id: str, summary: str, prow_url: str,
                   key_errors: dict) -> str:
    """Format a concise summary-only PR comment."""
    failed_step = key_errors.get("failed_step")
    safe_job_name = job_name.replace("`", "'") if job_name else "Unknown"
    safe_failed_step = failed_step.replace("`", "'") if failed_step else None

    info_lines = []
    if safe_failed_step:
        info_lines.append(f"**Failed Step:** `{safe_failed_step}`")

    info_section = "\n".join(info_lines)

    return f"""## 🔴 CI Failure: `{safe_job_name}`

{info_section}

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

        failed_step = os.environ.get("FAILED_STEP")
        junit_result = None
        if failed_step:
            junit_path = build_junit_path(
                org_repo, pr_number, job_name, build_id, failed_step
            )
            junit_xml = fetch_junit_xml(bucket, junit_path)
            junit_result = extract_junit_failure(junit_xml, failed_step) if junit_xml else None

        if junit_result:
            logger.info("Using JUnit XML artifact for failure extraction")
            key_errors = junit_result
            build_log = ""
        else:
            log_path = build_log_path(org_repo, pr_number, job_name, build_id)
            build_log = fetch_file_from_gcs(bucket, log_path)
            key_errors = extract_key_errors(build_log)

        if key_errors.get("root_cause_category") == "Unknown":
            ai_result = ai_fallback_detect_error(build_log)
            if ai_result:
                key_errors["root_cause"] = ai_result["root_cause"]
                key_errors["root_cause_category"] = ai_result["root_cause_category"]

        summary = summarize_with_llama_cpp(job_name, build_log, key_errors)

        prow_url = build_prow_url(org_repo, pr_number, job_name, build_id, bucket)
        comment = format_comment(job_name, build_id, summary, prow_url, key_errors)

        set_github_output("summary", comment)
        set_github_output("raw_summary", summary)

        # Also print for local testing
        print("\n" + "=" * 60)
        print(comment)
        print("=" * 60 + "\n")

    except Exception as e:
        set_github_output("error_message", f"{type(e).__name__}: {e}")
        sys.exit(0)


if __name__ == "__main__":
    main()
