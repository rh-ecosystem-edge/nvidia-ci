import json
import shutil
from pathlib import Path
from types import SimpleNamespace

import pytest
import requests
import yaml

from operator_run_pages import must_gather, prepare, prow_index, publish, run_pages


BUILD = "logs/periodic-ci-rh-ecosystem-edge-nvidia-ci-main-nno-4.21-nno-e2e/42"
OTHER_BUILD = "logs/periodic-ci-rh-ecosystem-edge-nvidia-ci-main-nno-5.0-nno-e2e/43"
GPU_BUILD = "logs/periodic-ci-rh-ecosystem-edge-nvidia-ci-main-4.21-stable-nvidia-gpu-operator-e2e-master/44"
STEP = "artifacts/nno-e2e/gpu-operator-e2e/artifacts/"


def not_found():
    response = requests.Response()
    response.status_code = 404
    return requests.HTTPError(response=response)


def make_run(build_id="42", job=None, result="SUCCESS", files=("cluster_policy.yaml",)):
    job = job or must_gather.NNO_PERIODIC_JOBS[2]
    return {
        "build_id": build_id,
        "operator": "nno",
        "job": job,
        "result": result,
        "prow_url": f"{must_gather.PROW_URL}logs/{job}/{build_id}",
        "files": list(files),
    }


def write_candidate(root, runs):
    for build_id, run in runs.items():
        run_dir = root / "runs" / "nno" / build_id
        run_dir.mkdir(parents=True)
        (run_dir / "index.html").write_text(f"page {build_id}", encoding="utf-8")
        for filename in run["files"]:
            (run_dir / filename).write_text(f"{filename}: {build_id}\n", encoding="utf-8")
    run_pages.write_json(root / "runs/index.json", runs)
    (root / "runs/index.html").write_text("candidate index", encoding="utf-8")


def test_build_path_only_allows_nno_periodic_jobs():
    assert must_gather.build_path(must_gather.PROW_URL + BUILD) == BUILD
    assert must_gather.build_id(BUILD) == "42"
    with pytest.raises(ValueError, match="allowed NNO periodic"):
        must_gather.build_path(GPU_BUILD)
    with pytest.raises(ValueError, match="allowed NNO periodic"):
        must_gather.build_path("pr-logs/pull/rh-ecosystem-edge_nvidia-ci/1/pull-ci-test/42")


def test_configuration_path_accepts_only_approved_step_artifacts():
    cluster = STEP + must_gather.GPU_POLICY
    assert must_gather.configuration_path(cluster) == must_gather.GPU_POLICY
    assert must_gather.configuration_path(STEP + "../secret.yaml") is None
    assert must_gather.configuration_path(STEP + "gpu-operator-tests-must-gather/other.yaml") is None
    assert must_gather.configuration_path(must_gather.GPU_POLICY) is None


def test_list_periodic_builds_pages_and_uses_start_offset():
    job = must_gather.NNO_PERIODIC_JOBS[0]
    requests_seen = []

    def fetch_page(params):
        requests_seen.append(dict(params))
        if len(requests_seen) == 1:
            return {
                "prefixes": [f"logs/{job}/100/", f"logs/{job}/not-a-build/"],
                "nextPageToken": "next",
            }
        return {"prefixes": [f"logs/{job}/99/"]}

    builds = list(prow_index.list_periodic_builds(job, first_id=99, fetch_page=fetch_page))
    assert builds == [f"logs/{job}/100", f"logs/{job}/99"]
    assert requests_seen[0]["startOffset"] == f"logs/{job}/99"
    assert requests_seen[1]["pageToken"] == "next"


def test_list_configuration_files_filters_to_approved_paths(monkeypatch):
    cluster = STEP + must_gather.GPU_POLICY
    nfd = STEP + must_gather.NFD_CONFIGURATION
    other = STEP + "gpu-operator-tests-must-gather/gpu-must-gather/gpu_operator_pod.yaml"
    traversal = STEP + "../cluster_policy.yaml"

    def fake_pages(params):
        assert params["prefix"] == f"{BUILD}/"
        assert "cluster_policy.yaml" in params["matchGlob"]
        yield {
            "items": [
                {"name": f"{BUILD}/{cluster}"},
                {"name": f"{BUILD}/{nfd}"},
                {"name": f"{BUILD}/{other}"},
                {"name": f"{BUILD}/{traversal}"},
            ]
        }

    monkeypatch.setattr(prepare.prow_index, "pages", fake_pages)
    assert prepare.list_configuration_files(BUILD) == [cluster, nfd]


def test_prepare_build_stages_available_yaml_and_skips_missing_yaml(tmp_path, monkeypatch):
    cluster = "apiVersion: nvidia.com/v1\nkind: ClusterPolicy\n"
    nfd = "apiVersion: nfd.openshift.io/v1\nkind: NodeFeatureDiscovery\n"
    cluster_path = STEP + must_gather.GPU_POLICY
    nfd_path = STEP + must_gather.NFD_CONFIGURATION

    def fetch(path):
        if path == f"{BUILD}/finished.json":
            return '{"result":"FAILURE"}'
        if path == f"{BUILD}/{cluster_path}":
            return cluster
        if path == f"{BUILD}/{nfd_path}":
            return nfd
        raise not_found()

    monkeypatch.setattr(prepare.gcs_utils, "fetch_gcs_file_content", fetch)
    monkeypatch.setattr(
        prepare,
        "list_configuration_files",
        lambda _build: [cluster_path, nfd_path],
    )
    output = tmp_path / "candidate"
    run = prepare.prepare_build(BUILD, output)

    assert run == {
        "build_id": "42",
        "operator": "nno",
        "job": must_gather.NNO_PERIODIC_JOBS[2],
        "result": "FAILURE",
        "prow_url": must_gather.PROW_URL + BUILD,
        "files": ["cluster_policy.yaml", "nodefeaturediscovery.yaml"],
    }
    run_dir = output / "runs/nno/42"
    assert (run_dir / "cluster_policy.yaml").read_text() == cluster
    assert (run_dir / "nodefeaturediscovery.yaml").read_text() == nfd
    page = (run_dir / "index.html").read_text()
    assert "ClusterPolicy" in page
    assert "Raw YAML" in page
    assert must_gather.PROW_URL + BUILD in page


def test_prepare_build_skips_run_without_yaml(tmp_path, monkeypatch):
    def fetch(path):
        if path == f"{BUILD}/finished.json":
            return '{"result":"SUCCESS"}'
        raise not_found()

    monkeypatch.setattr(prepare.gcs_utils, "fetch_gcs_file_content", fetch)
    monkeypatch.setattr(prepare, "list_configuration_files", lambda _build: [])
    assert prepare.prepare_build(BUILD, tmp_path) is None
    assert not (tmp_path / "runs/nno/42").exists()


def test_prepare_continues_after_one_bad_build(tmp_path, monkeypatch):
    good_run = make_run()

    def fake_prepare(build, output):
        if build == BUILD:
            raise requests.ConnectionError("network failed")
        run_dir = output / "runs/nno/43"
        run_dir.mkdir(parents=True)
        (run_dir / "index.html").write_text("page", encoding="utf-8")
        return good_run | {"build_id": "43"}

    monkeypatch.setattr(prepare, "prepare_build", fake_prepare)
    runs, failed = prepare.prepare([BUILD, OTHER_BUILD], tmp_path)
    assert failed is True
    assert runs == {"43": good_run | {"build_id": "43"}}
    assert json.loads((tmp_path / "runs/index.json").read_text()) == runs


def test_publish_preserves_existing_index_and_skips_a_second_run(tmp_path):
    candidate = tmp_path / "candidate"
    pages = tmp_path / "pages"
    deploy = tmp_path / "deploy"
    existing_run = make_run(build_id="41")
    new_run = make_run("42")
    write_candidate(candidate, {"42": new_run})
    pages.mkdir()
    run_pages.write_json(pages / "runs/index.json", {"41": existing_run})

    count, failed = publish.publish(candidate, pages, deploy)
    assert (count, failed) == (1, False)
    merged = run_pages.load_json(deploy / "runs/index.json")
    assert set(merged) == {"41", "42"}
    assert set(run_pages.load_json(pages / "runs/index.json")) == {"41"}
    assert not (pages / "runs/nno/42").exists()
    assert (deploy / "runs/nno/42/index.html").is_file()

    second_deploy = tmp_path / "second-deploy"
    published_pages = tmp_path / "published-pages"
    published_pages.mkdir()
    run_pages.write_json(
        published_pages / "runs/index.json",
        run_pages.load_json(deploy / "runs/index.json"),
    )
    assert publish.publish(candidate, published_pages, second_deploy) == (0, False)
    assert not second_deploy.exists()


def test_publish_rejects_unapproved_paths_and_continues_good_runs(tmp_path):
    candidate = tmp_path / "candidate"
    pages = tmp_path / "pages"
    deploy = tmp_path / "deploy"
    bad_run = make_run(build_id="41", files=["../secret.yaml"])
    good_run = make_run("42")
    write_candidate(candidate, {"41": bad_run, "42": good_run})
    pages.mkdir()

    count, failed = publish.publish(candidate, pages, deploy)
    assert (count, failed) == (1, True)
    assert set(run_pages.load_json(deploy / "runs/index.json")) == {"42"}
    assert (deploy / "runs/nno/42/index.html").is_file()


def test_publish_continues_after_one_copy_failure(tmp_path, monkeypatch):
    candidate = tmp_path / "candidate"
    pages = tmp_path / "pages"
    deploy = tmp_path / "deploy"
    bad_run = make_run(build_id="41")
    good_run = make_run("42")
    write_candidate(candidate, {"41": bad_run, "42": good_run})
    pages.mkdir()
    real_copytree = shutil.copytree

    def copytree(source, destination, **kwargs):
        if destination.name == "41":
            raise OSError("copy failed")
        return real_copytree(source, destination, **kwargs)

    monkeypatch.setattr(publish.shutil, "copytree", copytree)

    count, failed = publish.publish(candidate, pages, deploy)

    assert (count, failed) == (1, True)
    assert set(run_pages.load_json(deploy / "runs/index.json")) == {"42"}
    assert not (pages / "runs/nno/41").exists()
    assert not (deploy / "runs/nno/41").exists()
    assert (deploy / "runs/nno/42/index.html").is_file()


def test_workflow_reports_publication_failures():
    workflow_path = Path(__file__).parents[3] / ".github/workflows/publish_operator_runs.yaml"
    workflow = yaml.safe_load(workflow_path.read_text(encoding="utf-8"))
    assert workflow["jobs"]["publish"]["outputs"]["failed"] == "${{ steps.publish.outputs.failed }}"
    report_condition = workflow["jobs"]["report"]["steps"][0]["if"]
    assert "needs.publish.outputs.failed == 'true'" in report_condition
    assert (
        workflow["jobs"]["report"]["if"]
        == "${{ !cancelled() && needs.prepare.result != 'skipped' }}"
    )


def test_run_page_escapes_untrusted_content():
    run = make_run(job="periodic-job&<script>")
    html = run_pages.render_run_page(run, {"cluster_policy.yaml": "<script>alert(1)</script>"})
    assert "&lt;script&gt;" in html
    assert "periodic-job&amp;&lt;script&gt;" in html
