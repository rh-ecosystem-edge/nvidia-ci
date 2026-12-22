import json
import tarfile
from datetime import datetime, timezone

import requests

import archive_must_gather
import discover_operator_runs as discovery
from common import must_gather, prow_index
from nno_pair_report import collect
from publish_operator_run import pending_archives, stage_batch


GPU_JOB = "pull-ci-rh-ecosystem-edge-nvidia-ci-main-4.22-stable-nvidia-gpu-operator-e2e-26-3-x-signed"
GPU = f"pr-logs/pull/rh-ecosystem-edge_nvidia-ci/925/{GPU_JOB}/43"
NNO_JOB = "periodic-ci-rh-ecosystem-edge-nvidia-ci-main-nno-4.21-nno-e2e"
NNO = f"logs/{NNO_JOB}/42"
STEP = "artifacts/gpu/gpu-operator-e2e/artifacts/"
CUTOFF = datetime.fromtimestamp(discovery.SNOWFLAKE_EPOCH_MS / 1000, timezone.utc)


def test_discovery_reads_bounded_job_indexes(monkeypatch):
    def pages(params):
        if params["prefix"].startswith("pr-logs/directory/"):
            return [{"prefixes": [f"pr-logs/directory/{GPU_JOB}/", "pr-logs/directory/pull-ci-rh-ecosystem-edge-nvidia-ci-main-images/"]}]
        if params["prefix"] == f"logs/{NNO_JOB}/":
            assert params["startOffset"] == f"logs/{NNO_JOB}/40"
            return [{"prefixes": [NNO + "/", f"logs/{NNO_JOB}/39/"]}]
        return [{"prefixes": [f"logs/{NNO_JOB}/"]}]

    def presubmits(job, *, first_id):
        assert job == GPU_JOB and first_id == 40
        return [GPU]

    monkeypatch.setattr(prow_index, "pages", pages)
    monkeypatch.setattr(prow_index, "list_presubmit_builds", presubmits)
    assert discovery.discover(40) == ([("gpu", GPU), ("nno", NNO)], False)


def test_scheduled_nno_inventory_backfills_older_missing_builds(tmp_path, monkeypatch):
    cutoff = datetime(2026, 12, 15, tzinfo=timezone.utc)
    first_id = discovery.build_id_at(cutoff)
    prefix = f"logs/{NNO_JOB}/"
    saved, missing, unfinished, recent = (f"{prefix}{first_id + offset}" for offset in (-3, -2, -1, 1))
    history = [{"build_path": build, "run": {"status": status, "started_at": "2026-12-14T23:59:59Z"}}
               for build, status in ((saved, "success"), (unfinished, "unknown"))]
    artifact_listings = []
    stage_calls = []

    def pages(params):
        if params["prefix"] == "logs/periodic-" + discovery.JOB_PREFIX:
            return [{"prefixes": [prefix]}]
        if params["prefix"] == prefix:
            assert "startOffset" not in params
            assert params["delimiter"] == "/"
            return [{"prefixes": [build + "/" for build in (saved, missing, unfinished, recent)]}]
        assert params["prefix"] == "pr-logs/directory/pull-" + discovery.JOB_PREFIX
        return [{}]

    def artifacts(operator, build, *, report):
        assert operator == "nno" and report
        artifact_listings.append(build)
        return {"operator": operator, "files": [], "finished": {"result": "SUCCESS"}}

    def assemble(build, files, destination, **options):
        stage_calls.append(build)

    monkeypatch.setattr(prow_index, "pages", pages)
    monkeypatch.setattr(discovery, "list_build_artifacts", artifacts)
    monkeypatch.setattr(discovery, "assemble", assemble)

    inventory = {}
    assert not discovery.prepare({}, tmp_path, cutoff, nno_inventory=inventory, nno_history=history)
    assert artifact_listings == [missing, unfinished, recent]
    assert set(inventory) == {missing, unfinished, recent}
    assert stage_calls == [recent]


def test_failed_job_index_does_not_block_other_builds(tmp_path, monkeypatch, capsys):
    failed_job = GPU_JOB.replace("26-3-x", "26-2-x")
    staged = []

    def job_indexes(root, _):
        if root == "pr-logs/directory/":
            yield "gpu", failed_job, f"{root}{failed_job}/"
            yield "gpu", GPU_JOB, f"{root}{GPU_JOB}/"
        else:
            yield "nno", NNO_JOB, f"{root}{NNO_JOB}/"

    def presubmits(job, *, first_id):
        if job == failed_job:
            raise requests.Timeout
        return [GPU]

    def assemble(build, files, destination, **options):
        staged.append((build, destination.name))

    monkeypatch.setattr(discovery, "job_indexes", job_indexes)
    monkeypatch.setattr(prow_index, "list_presubmit_builds", presubmits)
    monkeypatch.setattr(discovery, "periodic_builds", lambda *_: [NNO])
    monkeypatch.setattr(discovery, "list_build_artifacts",
                        lambda operator, _, **kwargs: {"operator": operator, "files": [],
                                                       "finished": {"result": "SUCCESS"}})
    monkeypatch.setattr(discovery, "assemble", assemble)

    assert discovery.prepare({}, tmp_path, CUTOFF)
    assert staged == [(GPU, "build-43"), (NNO, "build-42")]
    assert f"::error::Could not read Prow build index for {failed_job} (Timeout)" in capsys.readouterr().out


def test_batch_stages_must_gather_yamls_and_completed_empty_run(tmp_path, monkeypatch):
    policy = STEP + must_gather.GPU_POLICY
    nfd = STEP + must_gather.NFD_CONFIGURATION
    empty_nfd = "artifacts/gpu/gpu-repeat/artifacts/" + must_gather.NFD_CONFIGURATION
    source = {
        policy: "apiVersion: nvidia.com/v1\nkind: ClusterPolicy\nspec:\n"
                "  toolkit: {enabled: true}\n"
                "  driver: {rdma: {enabled: false}, kernelModuleType: open}\n"
                "metadata: {name: gpu-cluster-policy}\n",
        nfd: "apiVersion: v1\nkind: List\nitems:\n- apiVersion: nfd.openshift.io/v1\n"
             "  kind: NodeFeatureDiscovery\n  spec: {enableTaints: false}\n",
        empty_nfd: "",
    }
    processed = []

    def listing(params):
        prefix = params["prefix"]
        processed.append(prefix)
        if prefix == GPU + "/":
            paths = ["finished.json", policy, nfd, empty_nfd, STEP + "unrelated/cluster_policy.yaml"]
        elif prefix == NNO + "/":
            paths = ["finished.json"]
        else:
            paths = []
        return [{"items": [{"name": prefix + path} for path in paths]}]

    def download(name, target):
        target.write_text(source[name.removeprefix(GPU + "/")])

    builds = [("gpu", GPU), ("nno", NNO), ("gpu", GPU), ("nno", NNO.replace("42", "44")),
              ("gpu", GPU.replace("43", "45"))]
    monkeypatch.setattr(discovery, "discover", lambda *_args, **_kwargs: (builds, False))
    monkeypatch.setattr(prow_index, "pages", listing)
    monkeypatch.setattr(discovery.gcs_utils, "fetch_gcs_file_content", lambda _: '{"result":"FAILURE"}')
    monkeypatch.setattr(archive_must_gather, "download_public", download)

    archives = tmp_path / "archives"
    assert not discovery.prepare({"45": {"package_ref": "published"}}, archives, CUTOFF)
    assert processed == [GPU + "/", NNO + "/", NNO.replace("42", "44") + "/"]
    with tarfile.open(archives / "build-43/must-gather.tar.gz") as bundle:
        assert set(bundle.getnames()) == {policy, nfd}
        assert bundle.extractfile(policy).read() == source[policy].encode()
        assert bundle.extractfile(nfd).read() == source[nfd].encode()

    (archives / "build-43/publication-digest").write_text("sha256:" + "a" * 64)
    (archives / "build-42/publication-digest").write_text("none")
    deploy = tmp_path / "deploy"
    assert stage_batch(archives, tmp_path / "pages", deploy, {}) == 2
    index = json.loads((deploy / "runs/index.json").read_text())
    assert "package_ref" in index["43"] and "package_ref" not in index["42"]
    assert index["43"]["has_yaml"] is True and index["42"]["has_yaml"] is False
    assert "No configuration captured" in (deploy / "runs/nno/42/index.html").read_text()
    assert "Node Feature Discovery" in (deploy / "runs/gpu/43/index.html").read_text()


def test_nno_report_reuses_finished_metadata_from_archive_discovery(tmp_path, monkeypatch):
    step_path = f"{NNO}/artifacts/nno-step-result.json"
    listed = []
    downloads = []

    def listing(params):
        listed.append(params["prefix"])
        assert "nno-step-result*.json" in params["matchGlob"]
        return [{"items": [{"name": f"{NNO}/finished.json"}, {"name": step_path}]}]

    def fetch(path):
        downloads.append(path)
        return '{"result":"FAILURE"}' if path.endswith("finished.json") else '{}'

    monkeypatch.setattr(discovery, "discover", lambda *_args, **_kwargs: ([("nno", NNO)], False))
    monkeypatch.setattr(prow_index, "pages", listing)
    monkeypatch.setattr(discovery.gcs_utils, "fetch_gcs_file_content", fetch)
    monkeypatch.setattr(collect, "normalize_artifacts", lambda *_: {"run": {}, "pairs": []})

    # A published run still feeds the report and is skipped by the archive stage.
    inventory = {}
    archives = tmp_path / "archives"
    assert not discovery.prepare({"42": {"package_ref": "published"}}, archives, CUTOFF, nno_inventory=inventory)
    assert collect.load_inventory(inventory) == [{"run": {"status": "failure"}, "pairs": []}]
    assert listed == [f"{NNO}/"]
    assert downloads == [f"{NNO}/finished.json", step_path, f"{NNO}/started.json"]
    assert not archives.exists()


def test_manual_and_scheduled_publication_upgrade_an_outcome_page_once(tmp_path, monkeypatch):
    pages = tmp_path / "pages"
    source = {}

    def listing(params):
        assert params["prefix"] == f"{NNO}/"
        return [{"items": [{"name": f"{NNO}/{path}"} for path in ("finished.json", *source)]}]

    def download(path, target):
        target.write_text(source[path.removeprefix(f"{NNO}/")])

    monkeypatch.setattr(discovery, "discover", lambda *_args, **_kwargs: ([("nno", NNO)], False))
    monkeypatch.setattr(prow_index, "pages", listing)
    monkeypatch.setattr(discovery.gcs_utils, "fetch_gcs_file_content", lambda _: '{"result":"SUCCESS"}')
    monkeypatch.setattr(archive_must_gather, "download_public", download)

    initial = tmp_path / "initial"
    assert not discovery.prepare({}, initial, CUTOFF)
    assert list(pending_archives(initial, pages)) == [initial / "build-42"]
    (initial / "build-42/publication-digest").write_text("none")
    assert stage_batch(initial, pages, tmp_path / "first-deploy", {}) == 1
    index = pages / "runs/index.json"
    published = json.loads(index.read_text())
    assert not published["42"]["has_yaml"]
    assert not list(pending_archives(initial, pages))
    assert not discovery.prepare(published, tmp_path / "still-empty", CUTOFF)
    assert not (tmp_path / "still-empty").exists()

    policy = "apiVersion: mellanox.com/v1alpha1\nkind: NicClusterPolicy\n"
    for step, precompiled in (("shared-device", "false"), ("precompiled", "true")):
        source[f"artifacts/nno/{step}/artifacts/{must_gather.NNO_POLICY}"] = (
            policy + f"spec: {{ofedDriver: {{forcePrecompiled: {precompiled}}}}}\n"
        )
    source[STEP + must_gather.GPU_POLICY] = "apiVersion: nvidia.com/v1\nkind: ClusterPolicy\n"
    source[STEP + must_gather.NFD_CONFIGURATION] = "apiVersion: nfd.openshift.io/v1\nkind: NodeFeatureDiscovery\n"

    scheduled = tmp_path / "scheduled"
    manual = tmp_path / "manual"
    assert not discovery.prepare(published, scheduled, CUTOFF)
    assert not discovery.prepare_build(must_gather.PROW_URL + NNO, published, manual)
    assert (scheduled / "build-42/index.json").read_bytes() == (manual / "build-42/index.json").read_bytes()
    with tarfile.open(manual / "build-42/must-gather.tar.gz") as bundle:
        assert bundle.getnames() == sorted(source)
    assert list(pending_archives(scheduled, pages)) == [scheduled / "build-42"]
    (scheduled / "build-42/publication-digest").write_text("sha256:" + "a" * 64)
    assert stage_batch(scheduled, pages, tmp_path / "upgrade-deploy", {}) == 1
    html = (pages / "runs/nno/42/index.html").read_text()
    assert "NicClusterPolicy (shared-device)" in html and "NicClusterPolicy (precompiled)" in html
    assert "GPU Operator</small>" in html and "Node Feature Discovery</small>" in html
    assert json.loads(index.read_text())["42"]["has_yaml"]
    assert not list(pending_archives(manual, pages))
    assert not discovery.prepare(json.loads(index.read_text()), tmp_path / "retry", CUTOFF)
    assert not (tmp_path / "retry").exists()
