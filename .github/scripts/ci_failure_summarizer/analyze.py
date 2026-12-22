#!/usr/bin/env python3
"""Generate a concise summary for a failed NVIDIA GPU Operator test phase."""

import os
import re
import sys
import uuid
import xml.etree.ElementTree as ET
from dataclasses import dataclass
from pathlib import Path

import requests

sys.path.insert(0, str(Path(__file__).parent.parent))
from ci_failure_summarizer.gcs_artifacts import fetch_file_from_gcs
from common.utils import get_logger

logger = get_logger(__name__)

ANSI_RE = re.compile(r"\x1b\[[0-9;]*m")
GCS_BUCKET = "test-platform-results-public"
DEFAULT_ORG_REPO = "rh-ecosystem-edge_nvidia-ci"
JUNIT_FILENAME = "gpu_suite_test_junit.xml"
LLAMA_CPP_MODEL = os.environ.get("LLAMA_CPP_MODEL", "Qwen3-1.7B-Q8_0")
LLAMA_CPP_URL = os.environ.get("LLAMA_CPP_URL", "http://localhost:8080/v1")
MAX_AI_CONTEXT_CHARS = 4000
MAX_FALLBACK_MESSAGE_CHARS = 600

SYSTEM_PROMPT = """Summarize the cause of this NVIDIA GPU Operator end-to-end test failure in one or two sentences. Use only the provided evidence, do not suggest fixes or next steps, and do not include labels such as CATEGORY or ERROR. If the evidence does not explain why the test failed, say that the cause is not available in the extracted evidence."""


@dataclass(frozen=True)
class TestFailure:
    """A failed test and its JUnit failure message."""

    test_name: str
    message: str


@dataclass(frozen=True)
class FailureEvidence:
    """Structured facts and bounded evidence used for AI summarization."""

    failed_step: str
    failed_tests: tuple[TestFailure, ...] = ()
    log_excerpt: str = ""
    failure_line: str = ""


def strip_ansi(text: str) -> str:
    """Remove ANSI escape sequences before structural extraction."""
    return ANSI_RE.sub("", text)


def set_github_output(name: str, value: str) -> None:
    """Set a multiline-safe GitHub Actions output."""
    github_output = os.environ.get("GITHUB_OUTPUT")
    if github_output:
        delimiter = f"ghadelimiter_{uuid.uuid4().hex}"
        with open(github_output, "a", encoding="utf-8") as output_file:
            output_file.write(f"{name}<<{delimiter}\n{value}\n{delimiter}\n")
    else:
        preview = value[:100] + "..." if len(value) > 100 else value
        print(f"[LOCAL OUTPUT] {name}={preview}")


def build_log_path(org_repo: str, pr_number: str, job_name: str, build_id: str) -> str:
    """Construct the GCS path for a build log."""
    return f"pr-logs/pull/{org_repo}/{pr_number}/{job_name}/{build_id}/build-log.txt"


def build_junit_path(org_repo: str, pr_number: str, job_name: str, build_id: str,
                     failed_step: str) -> str:
    """Construct the GCS path for the GPU suite JUnit XML artifact."""
    return (
        f"pr-logs/pull/{org_repo}/{pr_number}/{job_name}/{build_id}/"
        f"artifacts/{failed_step}/gpu-operator-e2e/artifacts/{JUNIT_FILENAME}"
    )


def fetch_junit_xml(bucket: str, path: str) -> str | None:
    """Fetch JUnit XML, treating only HTTP 404 as an unavailable artifact."""
    try:
        return fetch_file_from_gcs(bucket, path)
    except requests.HTTPError as error:
        if error.response is not None and error.response.status_code == 404:
            logger.info("JUnit XML artifact not found at %s", path)
            return None
        raise


def _local_name(tag: str) -> str:
    """Return an XML tag name without its optional namespace."""
    return tag.rsplit("}", 1)[-1]


def parse_junit_failures(xml_text: str) -> tuple[TestFailure, ...]:
    """Extract all failed or errored testcases from a JUnit XML report."""
    root = ET.fromstring(xml_text)
    failures: list[TestFailure] = []

    for testcase in root.iter():
        if _local_name(testcase.tag) != "testcase":
            continue

        failure = next(
            (
                child
                for child in testcase
                if _local_name(child.tag) in {"failure", "error"}
            ),
            None,
        )
        if failure is None:
            continue

        message = strip_ansi(
            failure.get("message") or "".join(failure.itertext())
        ).strip()
        if not message:
            continue

        failures.append(
            TestFailure(
                test_name=testcase.get("name") or "Unknown GPU test",
                message=message,
            )
        )

    return tuple(failures)


def _format_test_failures(failures: tuple[TestFailure, ...]) -> str:
    """Render bounded JUnit failure evidence for the model."""
    sections: list[str] = []
    for failure in failures:
        sections.extend((
            f"FAILED TEST: {failure.test_name}",
            "FAILURE MESSAGE:",
            failure.message[:MAX_AI_CONTEXT_CHARS],
        ))
    return "\n".join(sections)[:MAX_AI_CONTEXT_CHARS]


def extract_junit_evidence(xml_text: str, failed_step: str | None) -> FailureEvidence:
    """Build structured evidence from a JUnit XML artifact."""
    failures = parse_junit_failures(xml_text)
    return FailureEvidence(
        failed_step=failed_step or "unknown",
        failed_tests=failures,
        log_excerpt=_format_test_failures(failures),
    )


def _find_failed_step_index(lines: list[str], failed_step: str | None) -> int | None:
    """Find the `Step ... failed` record for the known failed step."""
    if not failed_step:
        return None
    pattern = re.compile(rf"Step\s+{re.escape(failed_step)}\s+failed", re.IGNORECASE)
    return next(
        (index for index, line in enumerate(lines) if pattern.search(line)),
        None,
    )


def _nearest_failure_anchor(lines: list[str], start_index: int | None) -> int | None:
    """Find the nearest Ginkgo or error marker before the failed step."""
    if not lines:
        return None
    if start_index is None:
        start_index = len(lines) - 1

    for index in range(start_index, -1, -1):
        if "• [FAILED]" in lines[index] or "[FAILED]" in lines[index]:
            return index
    for index in range(start_index, -1, -1):
        if re.search(r"level=fatal|level=error|panic:", lines[index], re.IGNORECASE):
            return index
    return None


def _bounded_lines(lines: list[str], start: int, end: int) -> str:
    """Select and bound a log window for the model prompt."""
    selected = lines[max(0, start):min(len(lines), end)]
    excerpt = "\n".join(line[:200] for line in selected if line.strip())
    return excerpt[:MAX_AI_CONTEXT_CHARS]


def extract_log_evidence(log: str, known_failed_step: str | None = None) -> FailureEvidence:
    """Build a bounded evidence window around the actual test failure."""
    clean_log = strip_ansi(log)
    lines = clean_log.splitlines()
    failed_step = known_failed_step or "unknown"
    step_index = _find_failed_step_index(lines, failed_step)
    anchor_index = _nearest_failure_anchor(lines, step_index)
    if anchor_index is None:
        anchor_index = step_index

    if anchor_index is None:
        raise ValueError("Build log contains no test-failure details")

    excerpt = _bounded_lines(lines, anchor_index - 3, anchor_index + 40)
    return FailureEvidence(
        failed_step=failed_step or "unknown",
        log_excerpt=excerpt,
        failure_line=lines[anchor_index],
    )


def build_ai_user_prompt(job_name: str, evidence: FailureEvidence) -> str:
    """Provide known facts and bounded evidence without asking the model to classify."""
    metadata = [f"Job: {job_name}", f"FAILED STEP: {evidence.failed_step}"]
    evidence_heading = "FAILURE EVIDENCE:"
    metadata_budget = (
        MAX_AI_CONTEXT_CHARS + 1000
        - len(evidence_heading)
        - len(evidence.log_excerpt)
        - 2
    )
    if evidence.failed_tests:
        metadata.append("FAILED TESTS:")
        for failure in evidence.failed_tests:
            candidate = f"- {failure.test_name}"
            if len("\n".join(metadata + [candidate])) > metadata_budget:
                break
            metadata.append(candidate)

    metadata_text = "\n".join(metadata)[:max(0, metadata_budget)]
    return f"{metadata_text}\n{evidence_heading}\n{evidence.log_excerpt}"


def _response_content(response: requests.Response) -> str:
    """Validate and return the chat completion text."""
    payload = response.json()
    if not isinstance(payload, dict):
        raise ValueError("llama.cpp response is not an object")

    choices = payload.get("choices")
    if not isinstance(choices, list) or not choices:
        raise ValueError("llama.cpp response is missing choices")

    choice = choices[0]
    if not isinstance(choice, dict):
        raise ValueError("llama.cpp response has an invalid choice")

    message = choice.get("message")
    if not isinstance(message, dict):
        raise ValueError("llama.cpp response is missing message")

    content = message.get("content")
    if not isinstance(content, str) or not content.strip():
        raise ValueError("llama.cpp response is missing message content")
    return content.strip()


def summarize_with_llama_cpp(job_name: str, evidence: FailureEvidence) -> str:
    """Generate one concise local-model summary from structured evidence."""
    payload = {
        "model": LLAMA_CPP_MODEL,
        "messages": [
            {"role": "system", "content": SYSTEM_PROMPT},
            {"role": "user", "content": build_ai_user_prompt(job_name, evidence)},
        ],
        "temperature": 0.3,
        "max_tokens": 128,
    }
    response = requests.post(
        f"{LLAMA_CPP_URL}/chat/completions", json=payload, timeout=180,
    )
    response.raise_for_status()
    return _response_content(response)


def _safe_inline(value: str) -> str:
    """Keep metadata safe inside Markdown inline code."""
    return value.replace("`", "'").replace("\n", " ")


def _fallback_summary(evidence: FailureEvidence) -> str:
    """Show bounded structured evidence when the local model is unavailable."""
    if evidence.failed_tests:
        details = []
        for failure in evidence.failed_tests[:3]:
            message = _safe_inline(failure.message[:MAX_FALLBACK_MESSAGE_CHARS])
            details.append(f"`{_safe_inline(failure.test_name)}`: {message}")
        summary = "AI summary unavailable; extracted JUnit failure: " + "; ".join(details)
    else:
        first_line = evidence.failure_line or next(
            (line.strip() for line in evidence.log_excerpt.splitlines() if line.strip()),
            "No failure details were extracted",
        )
        summary = (
            "AI summary unavailable; extracted log evidence: "
            f"{_safe_inline(first_line[:MAX_FALLBACK_MESSAGE_CHARS])}"
        )
    return summary


def generate_summary(job_name: str, evidence: FailureEvidence) -> str:
    """Generate an AI summary, falling back to bounded extracted evidence."""
    try:
        return summarize_with_llama_cpp(job_name, evidence)
    except (requests.RequestException, ValueError) as error:
        logger.warning("AI summary unavailable; using extracted evidence: %s", error)
        return _fallback_summary(evidence)


def _collect_evidence(org_repo: str, pr_number: str, job_name: str, build_id: str,
                      bucket: str, failed_step: str | None) -> FailureEvidence:
    """Prefer structural JUnit evidence, then fall back to a bounded log window."""
    if failed_step:
        junit_path = build_junit_path(
            org_repo, pr_number, job_name, build_id, failed_step,
        )
        junit_xml = fetch_junit_xml(bucket, junit_path)
        if junit_xml is not None:
            evidence = extract_junit_evidence(junit_xml, failed_step)
            if evidence.failed_tests:
                logger.info("Using JUnit XML artifact for failure evidence")
                return evidence
            logger.info("JUnit XML artifact contains no failed testcase")

    logger.info("Using build-log evidence")
    build_log = fetch_file_from_gcs(
        bucket,
        build_log_path(org_repo, pr_number, job_name, build_id),
    )
    return extract_log_evidence(build_log, failed_step)


def main() -> None:
    """Run AI analysis on a classified GPU Operator test failure."""
    try:
        pr_number = os.environ.get("PR_NUMBER")
        job_name = os.environ.get("JOB_NAME")
        build_id = os.environ.get("BUILD_ID")
        org_repo = os.environ.get("ORG_REPO", DEFAULT_ORG_REPO)
        bucket = os.environ.get("GCS_BUCKET", GCS_BUCKET)

        if not all([pr_number, job_name, build_id]):
            raise ValueError("PR_NUMBER, JOB_NAME, and BUILD_ID are required")

        evidence = _collect_evidence(
            org_repo, pr_number, job_name, build_id, bucket,
            os.environ.get("FAILED_STEP"),
        )
        summary = generate_summary(job_name, evidence)
        set_github_output("summary", summary)
        print("\n" + "=" * 60)
        print(summary)
        print("=" * 60 + "\n")

    except Exception as error:
        set_github_output("error_message", f"{type(error).__name__}: {error}")
        sys.exit(0)


if __name__ == "__main__":
    main()
