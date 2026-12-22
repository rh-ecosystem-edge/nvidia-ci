import json

import pytest

from common import must_gather
from gpu_operator_dashboard import generate_ci_dashboard, prepare_publication


HEAD = "a" * 40
BASE = "b" * 40
JOB = "pull-ci-rh-ecosystem-edge-nvidia-ci-main-4.22-stable-nvidia-gpu-operator-e2e-26-3-x-signed"
BUILD = f"pr-logs/pull/rh-ecosystem-edge_nvidia-ci/925/{JOB}/42"
CONTEXT = "ci/prow/4.22-stable-nvidia-gpu-operator-e2e-26-3-x-signed"
VERSION_FILE = ".github/scripts/gpu_operator_versions/signed_versions.json"


def test_status_must_be_terminal_and_come_from_openshift_ci(monkeypatch):
    target = must_gather.PROW_URL + BUILD
    entries = [{"context": CONTEXT, "target_url": url, "creator": {"login": actor}, "state": state}
               for url, actor, state in ((target, "openshift-ci[bot]", "failure"),
                                         (target + "0", "openshift-ci[bot]", "pending"),
                                         (target + "1", "another-bot", "success"))]
    monkeypatch.setattr(prepare_publication, "github", lambda _: entries)
    prepare_publication.terminal_prow_statuses.cache_clear()
    try:
        assert prepare_publication.terminal_prow_statuses(HEAD) == {(CONTEXT, target)}
    finally:
        prepare_publication.terminal_prow_statuses.cache_clear()


@pytest.mark.parametrize("rejection", [None, "unmerged", "stale-head", "untrusted-job", "unrelated-file", "untrusted-base"])
def test_gpu_publication_requires_provenance_for_the_exact_candidate(monkeypatch, rejection):
    repo = {"full_name": prepare_publication.REPO}
    pr = {
        "merged": rejection != "unmerged", "user": {"login": "github-actions[bot]"},
        "base": {"ref": "main", "repo": repo}, "head": {"ref": "update-versions/123", "sha": HEAD, "repo": repo},
    }
    responses = {
        "actions/runs/123": {"path": ".github/workflows/update-versions-signed.yaml", "head_branch": "main"},
        f"compare/{BASE}...main?per_page=1": {"status": "diverged" if rejection == "untrusted-base" else "ahead"},
        f"compare/{BASE}...{HEAD}?per_page=1": {
            "files": [{"filename": "Containerfile" if rejection == "unrelated-file" else VERSION_FILE, "status": "modified"}],
        },
    }
    refs = {"org": "rh-ecosystem-edge", "repo": "nvidia-ci", "base_ref": "main", "base_sha": BASE,
            "pulls": [{"number": 925, "sha": BASE if rejection == "stale-head" else HEAD}]}
    spec = {"spec": {"job": JOB, "refs": refs, "type": "presubmit"}}
    status_url = must_gather.PROW_URL + (BUILD + "0" if rejection == "untrusted-job" else BUILD)
    monkeypatch.setattr(prepare_publication, "github", responses.__getitem__)
    monkeypatch.setattr(prepare_publication, "terminal_prow_statuses", lambda _: {(CONTEXT, status_url)})
    monkeypatch.setattr(prepare_publication.gcs_utils, "fetch_gcs_file_content", lambda _: json.dumps(spec))

    identity = must_gather.GPU_VERIFICATION_BUILD.fullmatch(BUILD)
    assert prepare_publication.verified_build(BUILD, identity, pr) == (rejection is None)


def test_manifest_uses_the_same_runs_as_the_dashboard():
    failed = BUILD.removesuffix("42") + "43"
    latest_failed = BUILD.removesuffix("42") + "44"
    rows = [
        {"ocp_full_version": "4.22.1", "gpu_operator_version": version, "test_status": status,
         "job_timestamp": timestamp, "prow_job_url": must_gather.PROW_URL + path + "/artifacts/gpu"}
        for version, status, timestamp, path in (
            ("26.3.1", "SUCCESS", "100", BUILD),
            ("26.3.1", "FAILURE", "200", failed),
            ("26.3.2", "FAILURE", "300", latest_failed),
        )
    ]

    candidates = set()
    generate_ci_dashboard.build_catalog_table_rows(rows, publication_builds=candidates)
    assert candidates == {BUILD, latest_failed}
