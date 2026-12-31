import json
import shutil
from pathlib import Path

import pytest
import requests

from operator_run_pages import must_gather, prepare, prow_index, publish, run_pages


BUILD = "logs/periodic-ci-rh-ecosystem-edge-nvidia-ci-main-nno-4.21-nno-e2e/42"
OTHER_BUILD = "logs/periodic-ci-rh-ecosystem-edge-nvidia-ci-main-nno-5.0-nno-e2e/43"
PERIODIC_GPU_BUILD = (
    "logs/periodic-ci-rh-ecosystem-edge-nvidia-ci-main-4.21-stable-"
    "nvidia-gpu-operator-e2e-master/44"
)
GPU_BUILD = (
    "pr-logs/pull/rh-ecosystem-edge_nvidia-ci/925/"
    "pull-ci-rh-ecosystem-edge-nvidia-ci-main-4.22-stable-"
    "nvidia-gpu-operator-e2e-26-3-x-signed/42"
)
STEP = "artifacts/nno-e2e/gpu-operator-e2e/artifacts/"


def not_found():
    response = requests.Response()
    response.status_code = 404
    return requests.HTTPError(response=response)


def make_run(
    build_id="42",
    job=None,
    result="SUCCESS",
    files=("nno-e2e/gpu-operator-e2e/cluster_policy.yaml",),
):
    job = job or must_gather.NNO_PERIODIC_JOBS[2]
    return {
        "build_id": build_id,
        "operator": "nno",
        "job": job,
        "result": result,
        "prow_url": f"{must_gather.PROW_URL}logs/{job}/{build_id}",
        "files": list(files),
    }


def make_gpu_run(build_id="42"):
    job = GPU_BUILD.split("/")[-2]
    return {
        "build_id": build_id,
        "operator": "gpu",
        "job": job,
        "result": "SUCCESS",
        "prow_url": must_gather.PROW_URL + GPU_BUILD,
        "files": [
            "nvidia-gpu-operator-e2e-26-3-x-signed/gpu-operator-e2e/cluster_policy.yaml",
            "nvidia-gpu-operator-e2e-26-3-x-signed/gpu-operator-e2e/nodefeaturediscovery.yaml",
        ],
    }


def write_candidate(root, runs):
    for build_id, run in runs.items():
        run_dir = root / "runs" / run["operator"] / build_id
        run_dir.mkdir(parents=True)
        (run_dir / "index.html").write_text(f"page {build_id}", encoding="utf-8")
        for filename in run["files"]:
            if not isinstance(filename, str):
                continue
            destination = run_dir / filename
            destination.parent.mkdir(parents=True, exist_ok=True)
            destination.write_text(f"{filename}: {build_id}\n", encoding="utf-8")
    run_pages.write_json(root / "runs/index.json", runs)
    (root / "runs/index.html").write_text("candidate index", encoding="utf-8")


def test_parse_build_only_allows_nno_periodic_jobs():
    build = must_gather.parse_build(must_gather.PROW_URL + BUILD)
    assert build.path == BUILD
    assert build.job == must_gather.NNO_PERIODIC_JOBS[2]
    assert build.id == "42"
    assert build.url == must_gather.PROW_URL + BUILD
    with pytest.raises(ValueError, match="allowed NNO periodic"):
        must_gather.parse_build(PERIODIC_GPU_BUILD)
    with pytest.raises(ValueError, match="allowed NNO periodic"):
        must_gather.parse_build("pr-logs/pull/rh-ecosystem-edge_nvidia-ci/1/pull-ci-test/42")


def test_parse_build_only_allows_gpu_verification_presubmits():
    build = must_gather.parse_build(must_gather.PROW_URL + GPU_BUILD, "gpu")
    assert build.path == GPU_BUILD
    assert build.job == GPU_BUILD.split("/")[-2]
    assert build.id == "42"
    assert build.pr == "925"
    assert build.variant == "26-3-x-signed"
    with pytest.raises(ValueError, match="allowed GPU verification"):
        must_gather.parse_build(BUILD, "gpu")
    with pytest.raises(ValueError, match="unsupported operator"):
        must_gather.parse_build(GPU_BUILD, "unknown")


def test_configuration_path_accepts_only_approved_step_artifacts():
    cluster = STEP + must_gather.GPU_POLICY
    assert must_gather.configuration_path(cluster) == must_gather.GPU_POLICY
    assert (
        must_gather.configuration_filename(cluster)
        == "nno-e2e/gpu-operator-e2e/cluster_policy.yaml"
    )
    assert must_gather.is_configuration_filename(
        "nno-e2e/gpu-operator-e2e/cluster_policy.yaml"
    )
    assert not must_gather.is_configuration_filename("../cluster_policy.yaml")
    assert not must_gather.is_configuration_filename("cluster_policy.yaml")
    assert not must_gather.is_configuration_filename(None)
    assert not must_gather.is_configuration_filename(
        "./gpu-operator-e2e/cluster_policy.yaml"
    )
    assert not must_gather.is_configuration_filename(
        "../gpu-operator-e2e/cluster_policy.yaml"
    )
    assert not must_gather.is_configuration_filename(
        "nno-e2e/./cluster_policy.yaml"
    )
    assert not must_gather.is_configuration_filename(
        "nno-e2e/../cluster_policy.yaml"
    )
    assert must_gather.configuration_path(STEP + "../secret.yaml") is None
    assert must_gather.configuration_path(STEP + "gpu-operator-tests-must-gather/other.yaml") is None
    assert must_gather.configuration_path(must_gather.GPU_POLICY) is None


def test_gpu_configuration_path_accepts_only_gpu_artifacts():
    cluster = STEP + must_gather.GPU_POLICY
    nfd = STEP + must_gather.NFD_CONFIGURATION
    policy = STEP + must_gather.NNO_POLICY
    assert must_gather.configuration_path(cluster, "gpu") == must_gather.GPU_POLICY
    assert must_gather.configuration_path(nfd, "gpu") == must_gather.NFD_CONFIGURATION
    assert must_gather.configuration_path(policy, "gpu") is None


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

    monkeypatch.setattr(prepare.gcs_utils, "pages", fake_pages)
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
        prepare.gcs_utils,
        "pages",
        lambda _params: (
            {
                "items": [
                    {"name": f"{BUILD}/{cluster_path}"},
                    {"name": f"{BUILD}/{nfd_path}"},
                ]
            },
        ),
    )
    output = tmp_path / "candidate"
    run = prepare.prepare_build(BUILD, output)

    assert run == {
        "build_id": "42",
        "operator": "nno",
        "job": must_gather.NNO_PERIODIC_JOBS[2],
        "result": "FAILURE",
        "prow_url": must_gather.PROW_URL + BUILD,
        "files": [
            "nno-e2e/gpu-operator-e2e/cluster_policy.yaml",
            "nno-e2e/gpu-operator-e2e/nodefeaturediscovery.yaml",
        ],
    }
    run_dir = output / "runs/nno/42"
    assert (
        run_dir / "nno-e2e/gpu-operator-e2e/cluster_policy.yaml"
    ).read_text() == cluster
    assert (
        run_dir / "nno-e2e/gpu-operator-e2e/nodefeaturediscovery.yaml"
    ).read_text() == nfd
    page = (run_dir / "index.html").read_text()
    assert "ClusterPolicy" in page
    assert "Raw YAML" in page
    assert must_gather.PROW_URL + BUILD in page


def test_prepare_build_stages_multiple_nic_cluster_policies(tmp_path, monkeypatch):
    precompiled = "apiVersion: nvidia.com/v1\nkind: NicClusterPolicy\nmetadata:\n  name: precompiled\n"
    shared_device = "apiVersion: nvidia.com/v1\nkind: NicClusterPolicy\nmetadata:\n  name: shared-device\n"
    precompiled_source = (
        "artifacts/nno-e2e/network-operator-e2e-precompiled/artifacts/"
        + must_gather.NNO_POLICY
    )
    shared_device_source = (
        "artifacts/nno-e2e/network-operator-e2e-shared-device/artifacts/"
        + must_gather.NNO_POLICY
    )

    def fetch(path):
        if path == f"{BUILD}/finished.json":
            return '{"result":"SUCCESS"}'
        if path == f"{BUILD}/{precompiled_source}":
            return precompiled
        if path == f"{BUILD}/{shared_device_source}":
            return shared_device
        raise not_found()

    monkeypatch.setattr(prepare.gcs_utils, "fetch_gcs_file_content", fetch)
    monkeypatch.setattr(
        prepare.gcs_utils,
        "pages",
        lambda _params: (
            {
                "items": [
                    {"name": f"{BUILD}/{precompiled_source}"},
                    {"name": f"{BUILD}/{shared_device_source}"},
                ]
            },
        ),
    )

    run = prepare.prepare_build(BUILD, tmp_path / "candidate")

    assert run["files"] == [
        "nno-e2e/network-operator-e2e-precompiled/nic-cluster-policy.yaml",
        "nno-e2e/network-operator-e2e-shared-device/nic-cluster-policy.yaml",
    ]
    run_dir = tmp_path / "candidate/runs/nno/42"
    assert (
        run_dir
        / "nno-e2e/network-operator-e2e-precompiled/nic-cluster-policy.yaml"
    ).read_text() == precompiled
    assert (
        run_dir
        / "nno-e2e/network-operator-e2e-shared-device/nic-cluster-policy.yaml"
    ).read_text() == shared_device
    page = (run_dir / "index.html").read_text()
    assert "network-operator-e2e-precompiled" in page
    assert "network-operator-e2e-shared-device" in page


def test_prepare_build_stages_gpu_yaml(tmp_path, monkeypatch):
    cluster = "apiVersion: nvidia.com/v1\nkind: ClusterPolicy\n"
    nfd = "apiVersion: nfd.openshift.io/v1\nkind: NodeFeatureDiscovery\n"
    gpu_step = (
        "artifacts/nvidia-gpu-operator-e2e-26-3-x-signed/gpu-operator-e2e/artifacts/"
    )
    cluster_path = gpu_step + must_gather.GPU_POLICY
    nfd_path = gpu_step + must_gather.NFD_CONFIGURATION

    def fetch(path):
        if path == f"{GPU_BUILD}/finished.json":
            return '{"result":"SUCCESS"}'
        if path == f"{GPU_BUILD}/{cluster_path}":
            return cluster
        if path == f"{GPU_BUILD}/{nfd_path}":
            return nfd
        raise not_found()

    monkeypatch.setattr(prepare.gcs_utils, "fetch_gcs_file_content", fetch)
    monkeypatch.setattr(
        prepare.gcs_utils,
        "pages",
        lambda _params: (
            {
                "items": [
                    {"name": f"{GPU_BUILD}/{cluster_path}"},
                    {"name": f"{GPU_BUILD}/{nfd_path}"},
                ]
            },
        ),
    )

    run = prepare.prepare_build(GPU_BUILD, tmp_path / "candidate", operator="gpu")

    assert run == make_gpu_run()
    run_dir = tmp_path / "candidate/runs/gpu/42"
    assert (
        run_dir
        / "nvidia-gpu-operator-e2e-26-3-x-signed/gpu-operator-e2e/cluster_policy.yaml"
    ).read_text() == cluster
    assert (
        run_dir
        / "nvidia-gpu-operator-e2e-26-3-x-signed/gpu-operator-e2e/nodefeaturediscovery.yaml"
    ).read_text() == nfd
    page = (run_dir / "index.html").read_text()
    assert "<h1>GPU Operator configuration</h1>" in page


def test_prepare_build_uses_the_gpu_artifact_filter(tmp_path, monkeypatch):
    cluster = "apiVersion: nvidia.com/v1\nkind: ClusterPolicy\n"
    gpu_step = (
        "artifacts/nvidia-gpu-operator-e2e-26-3-x-signed/gpu-operator-e2e/artifacts/"
    )
    cluster_path = gpu_step + must_gather.GPU_POLICY
    nno_path = gpu_step + must_gather.NNO_POLICY
    requested = []

    def fetch(path):
        requested.append(path)
        if path == f"{GPU_BUILD}/finished.json":
            return '{"result":"SUCCESS"}'
        if path == f"{GPU_BUILD}/{cluster_path}":
            return cluster
        raise not_found()

    monkeypatch.setattr(prepare.gcs_utils, "fetch_gcs_file_content", fetch)
    monkeypatch.setattr(
        prepare.gcs_utils,
        "pages",
        lambda _params: (
            {
                "items": [
                    {"name": f"{GPU_BUILD}/{cluster_path}"},
                    {"name": f"{GPU_BUILD}/{nno_path}"},
                ]
            },
        ),
    )

    run = prepare.prepare_build(GPU_BUILD, tmp_path, operator="gpu")

    assert run["files"] == [
        "nvidia-gpu-operator-e2e-26-3-x-signed/gpu-operator-e2e/cluster_policy.yaml"
    ]
    assert f"{GPU_BUILD}/{nno_path}" not in requested
    assert not (
        tmp_path
        / "runs/gpu/42/nvidia-gpu-operator-e2e-26-3-x-signed/gpu-operator-e2e/nic-cluster-policy.yaml"
    ).exists()


def test_prepare_build_namespaces_same_step_from_different_tests(tmp_path, monkeypatch):
    first = "apiVersion: nvidia.com/v1\nkind: NicClusterPolicy\nmetadata:\n  name: first\n"
    second = "apiVersion: nvidia.com/v1\nkind: NicClusterPolicy\nmetadata:\n  name: second\n"
    step = "network-operator-e2e-shared-device"
    first_source = f"artifacts/nno-e2e/{step}/artifacts/{must_gather.NNO_POLICY}"
    second_source = f"artifacts/second-test/{step}/artifacts/{must_gather.NNO_POLICY}"

    def fetch(path):
        if path == f"{BUILD}/finished.json":
            return '{"result":"SUCCESS"}'
        if path == f"{BUILD}/{first_source}":
            return first
        if path == f"{BUILD}/{second_source}":
            return second
        raise not_found()

    monkeypatch.setattr(prepare.gcs_utils, "fetch_gcs_file_content", fetch)
    monkeypatch.setattr(
        prepare.gcs_utils,
        "pages",
        lambda _params: (
            {
                "items": [
                    {"name": f"{BUILD}/{first_source}"},
                    {"name": f"{BUILD}/{second_source}"},
                ]
            },
        ),
    )

    run = prepare.prepare_build(BUILD, tmp_path / "candidate")

    assert run["files"] == [
        f"nno-e2e/{step}/nic-cluster-policy.yaml",
        f"second-test/{step}/nic-cluster-policy.yaml",
    ]
    run_dir = tmp_path / "candidate/runs/nno/42"
    assert (run_dir / f"nno-e2e/{step}/nic-cluster-policy.yaml").read_text() == first
    assert (
        run_dir / f"second-test/{step}/nic-cluster-policy.yaml"
    ).read_text() == second


def test_prepare_build_skips_run_without_yaml(tmp_path, monkeypatch):
    def fetch(path):
        if path == f"{BUILD}/finished.json":
            return '{"result":"SUCCESS"}'
        raise not_found()

    monkeypatch.setattr(prepare.gcs_utils, "fetch_gcs_file_content", fetch)
    monkeypatch.setattr(
        prepare, "list_configuration_files", lambda _build, operator="nno": []
    )
    assert prepare.prepare_build(BUILD, tmp_path) is None
    assert not (tmp_path / "runs/nno/42").exists()


def test_prepare_continues_after_one_bad_build(tmp_path, monkeypatch):
    good_run = make_run()

    def fake_prepare(build, output, operator="nno"):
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


def test_publish_rejects_non_string_filenames_and_continues_good_runs(tmp_path):
    candidate = tmp_path / "candidate"
    pages = tmp_path / "pages"
    deploy = tmp_path / "deploy"
    bad_run = make_run(build_id="41", files=[None])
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

    def copytree(*args, **kwargs):
        source, destination = args[:2]
        if Path(destination).name == "41":
            raise OSError("copy failed")
        return real_copytree(*args, **kwargs)

    monkeypatch.setattr(publish.shutil, "copytree", copytree)

    count, failed = publish.publish(candidate, pages, deploy)

    assert (count, failed) == (1, True)
    assert set(run_pages.load_json(deploy / "runs/index.json")) == {"42"}
    assert not (pages / "runs/nno/41").exists()
    assert not (deploy / "runs/nno/41").exists()
    assert (deploy / "runs/nno/42/index.html").is_file()


def test_publish_accepts_gpu_runs_and_index_links_use_gpu_path(tmp_path):
    candidate = tmp_path / "candidate"
    pages = tmp_path / "pages"
    deploy = tmp_path / "deploy"
    run = make_gpu_run()
    write_candidate(candidate, {"42": run})
    pages.mkdir()

    publish.validate_run("42", run)
    assert publish.publish(candidate, pages, deploy) == (1, False)
    assert (deploy / "runs/gpu/42/index.html").is_file()
    html = (deploy / "runs/index.html").read_text()
    assert ">GPU</td>" in html
    assert 'href="gpu/42/"' in html


def test_run_page_escapes_untrusted_content():
    run = make_run(job="periodic-job&<script>")
    html = run_pages.render_run_page(
        run,
        {"nno-e2e/gpu-operator-e2e/cluster_policy.yaml": "<script>alert(1)</script>"},
    )
    assert "&lt;script&gt;" in html
    assert "periodic-job&amp;&lt;script&gt;" in html
    assert "nno-e2e" in html
    assert "gpu-operator-e2e" in html


def test_run_index_helpers_round_trip_and_reject_invalid_index(tmp_path):
    run = make_run()
    assert run_pages.load_run_index(tmp_path) == {}

    run_pages.write_run_index(tmp_path, {"42": run})

    assert run_pages.load_run_index(tmp_path) == {"42": run}
    assert (tmp_path / "runs/index.html").is_file()
    run_pages.write_json(tmp_path / "runs/index.json", [])
    with pytest.raises(ValueError, match="run index must be an object"):
        run_pages.load_run_index(tmp_path)


def test_workflow_output_helper_writes_shared_outputs(tmp_path):
    output = tmp_path / "github-output"
    run_pages.write_workflow_outputs(None, False, False)
    assert not output.exists()

    run_pages.write_workflow_outputs(output, True, False)

    assert output.read_text() == "ready=true\nfailed=false\n"
