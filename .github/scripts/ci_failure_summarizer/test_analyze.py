"""Tests for CI failure evidence extraction and summary fallback."""

from pathlib import Path
from types import SimpleNamespace

import pytest

from ci_failure_summarizer import analyze


def _response(payload):
    return SimpleNamespace(
        status_code=200,
        raise_for_status=lambda: None,
        json=lambda: payload,
    )


def test_parse_junit_failures_extracts_failure_and_error():
    xml = """<testsuites>
      <testcase name="passed-test"/>
      <testcase name="failed-test">
        <failure message="GPU was unavailable"/>
      </testcase>
      <testcase name="errored-test">
        <error>cluster connection failed</error>
      </testcase>
    </testsuites>"""

    failures = analyze.parse_junit_failures(xml)

    assert failures == (
        analyze.TestFailure("failed-test", "GPU was unavailable"),
        analyze.TestFailure("errored-test", "cluster connection failed"),
    )


def test_collect_evidence_falls_back_to_log_when_junit_has_no_failures(monkeypatch):
    junit_xml = '<testsuite><testcase name="passed-test"/></testsuite>'
    build_log = "[FAILED] expected GPU failure\nStep gpu-tests failed"

    monkeypatch.setattr(analyze, "fetch_junit_xml", lambda bucket, path: junit_xml)
    monkeypatch.setattr(analyze, "fetch_file_from_gcs", lambda bucket, path: build_log)

    evidence = analyze._collect_evidence(
        "org/repo", "1", "job", "2", "bucket", "gpu-tests"
    )

    assert evidence.failed_tests == ()
    assert evidence.failed_step == "gpu-tests"
    assert "expected GPU failure" in evidence.log_excerpt


def test_extract_log_evidence_uses_failed_step_without_failure_marker():
    evidence = analyze.extract_log_evidence(
        "Step gpu-tests failed", known_failed_step="gpu-tests"
    )

    assert "Step gpu-tests failed" in evidence.log_excerpt
    assert evidence.failure_line == "Step gpu-tests failed"


def test_build_ai_user_prompt_preserves_failure_evidence():
    failures = tuple(
        analyze.TestFailure("t" * 100, "GPU failure evidence") for _ in range(60)
    )
    evidence = analyze.FailureEvidence(
        failed_step="gpu-tests",
        failed_tests=failures,
        log_excerpt="x" * analyze.MAX_AI_CONTEXT_CHARS,
    )

    prompt = analyze.build_ai_user_prompt("job", evidence)
    metadata, evidence_text = prompt.split("FAILURE EVIDENCE:\n", 1)

    assert len(prompt) <= analyze.MAX_AI_CONTEXT_CHARS + 1000
    assert evidence_text == evidence.log_excerpt
    assert len(metadata) <= 1000


def test_generate_summary_falls_back_when_model_response_is_malformed(monkeypatch):
    evidence = analyze.FailureEvidence(
        failed_step="gpu-tests",
        failed_tests=(analyze.TestFailure("failed-test", "GPU was unavailable"),),
    )
    malformed_response = _response({"choices": [None]})

    monkeypatch.setattr(
        analyze.requests, "post", lambda *args, **kwargs: malformed_response
    )

    summary = analyze.generate_summary("job", evidence)

    assert summary.startswith("AI summary unavailable; extracted JUnit failure:")
    assert "`failed-test`: GPU was unavailable" in summary


def test_generate_summary_falls_back_when_model_is_unreachable(monkeypatch):
    evidence = analyze.FailureEvidence(
        failed_step="gpu-tests",
        log_excerpt="setup line\n[FAILED] expected GPU failure",
        failure_line="[FAILED] expected GPU failure",
    )

    def unreachable(*args, **kwargs):
        raise analyze.requests.ConnectionError("model unavailable")

    monkeypatch.setattr(analyze.requests, "post", unreachable)

    summary = analyze.generate_summary("job", evidence)

    assert summary == (
        "AI summary unavailable; extracted log evidence: "
        "[FAILED] expected GPU failure"
    )


@pytest.mark.parametrize(
    "payload",
    [
        [],
        {"choices": []},
        {"choices": [None]},
        {"choices": [{"message": None}]},
        {"choices": [{"message": {}}]},
    ],
)
def test_response_content_rejects_malformed_payloads(payload):
    with pytest.raises(ValueError):
        analyze._response_content(_response(payload))


def test_workflow_escapes_ai_summary():
    workflow = Path(__file__).parents[2] / "workflows" / "analyze-ci-failures.yaml"
    text = workflow.read_text(encoding="utf-8")

    assert "const escapeSummary" in text
    assert "${escapeSummary(summary)}" in text
