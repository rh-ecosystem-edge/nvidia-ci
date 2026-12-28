import json

import pytest

from gpu_operator_dashboard import prepare_publication
from operator_run_pages import must_gather


HEAD = "a" * 40
BASE = "b" * 40
JOB = (
    "pull-ci-rh-ecosystem-edge-nvidia-ci-main-4.22-stable-"
    "nvidia-gpu-operator-e2e-26-3-x-signed"
)
BUILD = f"pr-logs/pull/rh-ecosystem-edge_nvidia-ci/925/{JOB}/42"
CONTEXT = "ci/prow/4.22-stable-nvidia-gpu-operator-e2e-26-3-x-signed"
VERSION_FILE = ".github/scripts/gpu_operator_versions/signed_versions.json"


def make_gpu_run(build_id="42"):
    return {
        "build_id": build_id,
        "operator": "gpu",
        "job": JOB,
        "result": "SUCCESS",
        "prow_url": must_gather.PROW_URL + BUILD.removesuffix("42") + build_id,
        "files": [
            "nvidia-gpu-operator-e2e-26-3-x-signed/gpu-operator-e2e/cluster_policy.yaml",
        ],
    }


@pytest.mark.parametrize(
    "rejection",
    [
        None,
        "unmerged",
        "stale-head",
        "untrusted-job",
        "wrong-pull",
        "unrelated-file",
        "untrusted-base",
    ],
)
def test_gpu_publication_requires_provenance(monkeypatch, rejection):
    repo = {"full_name": prepare_publication.REPO}
    pr = {
        "merged": rejection != "unmerged",
        "user": {"login": "github-actions[bot]"},
        "base": {"ref": "main", "repo": repo},
        "head": {
            "ref": "update-versions/123",
            "sha": HEAD,
            "repo": repo,
        },
    }
    responses = {
        "actions/runs/123": {
            "path": ".github/workflows/update-versions-signed.yaml",
            "head_branch": "main",
        },
        f"compare/{BASE}...main?per_page=1": {
            "status": "diverged" if rejection == "untrusted-base" else "ahead",
        },
        f"compare/{BASE}...{HEAD}?per_page=1": {
            "files": [
                {
                    "filename": "Containerfile" if rejection == "unrelated-file" else VERSION_FILE,
                    "status": "modified",
                }
            ],
        },
    }
    refs = {
        "org": "rh-ecosystem-edge",
        "repo": "nvidia-ci",
        "base_ref": "main",
        "base_sha": BASE,
        "pulls": [
            {
                "number": 926 if rejection == "wrong-pull" else 925,
                "sha": BASE if rejection == "stale-head" else HEAD,
            }
        ],
    }
    spec = {"spec": {"job": JOB, "refs": refs, "type": "presubmit"}}
    status_url = must_gather.PROW_URL + (
        BUILD + "0" if rejection == "untrusted-job" else BUILD
    )

    monkeypatch.setattr(prepare_publication, "github", responses.__getitem__)
    monkeypatch.setattr(
        prepare_publication,
        "terminal_prow_statuses",
        lambda _head: {(CONTEXT, status_url)},
    )
    monkeypatch.setattr(
        prepare_publication.gcs_utils,
        "fetch_gcs_file_content",
        lambda _path: json.dumps(spec),
    )

    build = must_gather.parse_build(BUILD, "gpu")
    assert prepare_publication.verified_build(build, pr) == (rejection is None)


def test_prepare_gpu_builds_skips_published_runs_without_network_calls(
    tmp_path, monkeypatch
):
    pages = tmp_path / "pages"
    pages.mkdir()
    candidate = tmp_path / "candidate"
    (pages / "runs").mkdir()
    (pages / "runs/index.json").write_text(json.dumps({"42": make_gpu_run()}))

    def fail(_endpoint):
        raise AssertionError("published runs must not be verified again")

    monkeypatch.setattr(prepare_publication, "github", fail)
    monkeypatch.setattr(prepare_publication, "verified_build", fail)
    monkeypatch.setattr(prepare_publication.prepare, "prepare_build", fail)

    runs, failed = prepare_publication.prepare_gpu_builds(
        [BUILD], pages, candidate
    )

    assert runs == {}
    assert failed is False
    assert json.loads((candidate / "runs/index.json").read_text()) == {}


def test_prepare_gpu_builds_continues_after_one_failure(tmp_path, monkeypatch):
    pages = tmp_path / "pages"
    pages.mkdir()
    output = tmp_path / "candidate"
    second_build = BUILD.removesuffix("42") + "43"
    good_run = make_gpu_run("43")
    calls = []

    def verified_build(build, _pr):
        calls.append(build.id)
        if build.id == "42":
            raise ValueError("verification failed")
        return True

    def prepare_build(_build, _output, operator="gpu"):
        assert operator == "gpu"
        return good_run

    monkeypatch.setattr(
        prepare_publication,
        "github",
        lambda endpoint: {"merged": True} if endpoint == "pulls/925" else {},
    )
    monkeypatch.setattr(prepare_publication, "verified_build", verified_build)
    monkeypatch.setattr(prepare_publication.prepare, "prepare_build", prepare_build)

    runs, failed = prepare_publication.prepare_gpu_builds(
        [BUILD, second_build], pages, output
    )

    assert calls == ["42", "43"]
    assert failed is True
    assert runs == {"43": good_run}
