import json
import os
from pathlib import Path
import subprocess
import tarfile

import pytest

from operator_yaml import add_file, archive_in_step, gather, handoff_path, stage


def snapshot(artifacts, run="run-first"):
    path = artifacts / "operator-yaml" / run / "nno/deploy/ready"
    path.mkdir(parents=True)
    (path / "policy.yaml").write_bytes(b"kind: NicClusterPolicy\n")
    (path / "snapshot.json").write_text(json.dumps({"entries": [{"file": "policy.yaml"}]}))


def test_run_archive_contains_each_step_and_keeps_direct_files(tmp_path):
    shared = tmp_path / "shared"
    shared.mkdir()
    artifacts = tmp_path / "nno-install"
    snapshot(artifacts)
    stage(artifacts, shared, "nno-install")
    snapshot(artifacts, "run-second")
    stage(artifacts, shared, "nno-install")
    other = tmp_path / "gpu-install"
    snapshot(other)
    stage(other, shared, "gpu-install")
    (shared / "kubeconfig").write_text("private-value")

    output = tmp_path / "gather"
    gather(output, shared, ["nno-install", "gpu-install", "rdma"])
    with tarfile.open(output / "operator-yaml.tar.gz") as archive:
        relative = "run-first/nno/deploy/ready/policy.yaml"
        assert archive.extractfile(f"nno-install/{relative}").read() == (artifacts / "operator-yaml" / relative).read_bytes()
        assert f"gpu-install/{relative}" in archive.getnames()
        assert "nno-install/run-second/nno/deploy/ready/policy.yaml" in archive.getnames()
        assert all(not name.endswith("/snapshot.json") for name in archive.getnames())
        index = json.load(archive.extractfile("index.json"))
        assert index["steps"][-1] == {"name": "rdma", "status": "missing", "reason": "no handoff available"}
        assert all("kubeconfig" not in name for name in archive.getnames())


def test_gather_rejects_unsafe_members(tmp_path):
    shared = tmp_path / "shared"
    shared.mkdir()
    with tarfile.open(handoff_path(shared, "nno-install"), "w:gz") as archive:
        add_file(archive, "../unexpected.yaml", b"invalid")
    output = tmp_path / "gather"
    gather(output, shared, ["nno-install"])
    with tarfile.open(output / "operator-yaml.tar.gz") as archive:
        assert archive.getnames() == ["index.json"]
        assert json.load(archive.extractfile("index.json"))["steps"][0]["status"] == "invalid"


@pytest.mark.parametrize("include_extra", [False, True])
def test_gather_rejects_inventory_mismatch(tmp_path, include_extra):
    shared = tmp_path / "shared"
    shared.mkdir()
    index = {"step": "install", "snapshots": [
        {"path": "run-first/nno/deploy/ready", "entries": [{"file": "policy.yaml"}]},
    ]}
    with tarfile.open(handoff_path(shared, "install"), "w:gz") as archive:
        add_file(archive, "index.json", json.dumps(index).encode())
        if include_extra:
            add_file(archive, "run-first/nno/deploy/ready/policy.yaml", b"kind: NicClusterPolicy\n")
            add_file(archive, "extra.json", b"{}")
    output = tmp_path / "gather"
    gather(output, shared, ["install"])
    with tarfile.open(output / "operator-yaml.tar.gz") as archive:
        assert archive.getnames() == ["index.json"]
        assert json.load(archive.extractfile("index.json"))["steps"][0]["status"] == "invalid"


def test_gather_reports_empty_handoff_with_capture_errors(tmp_path):
    shared = tmp_path / "shared"
    shared.mkdir()
    artifacts = tmp_path / "install"
    checkpoint = artifacts / "operator-yaml/run-first/nno/deploy/ready"
    checkpoint.mkdir(parents=True)
    entries = [{"resource": resource, "status": status} for resource, status in (
        ("nicclusterpolicies", "NotFound"), ("daemonsets", "Forbidden"), ("pods", "Timeout"),
    )]
    (checkpoint / "snapshot.json").write_text(json.dumps({"entries": entries}))
    stage(artifacts, shared, "install")

    output = tmp_path / "gather"
    gather(output, shared, ["install"])
    with tarfile.open(output / "operator-yaml.tar.gz") as archive:
        assert set(archive.getnames()) == {"index.json", "install/index.json"}
        index = json.load(archive.extractfile("index.json"))
        step_index = json.load(archive.extractfile("install/index.json"))
    assert index["steps"][0]["status"] == "empty"
    assert step_index["snapshots"][0]["entries"] == entries


def test_gather_indexes_precompiled_skip_and_signed_request(tmp_path):
    shared = tmp_path / "shared"
    shared.mkdir()
    (shared / "skip-nno-precompiled").touch()
    output = tmp_path / "gather"
    gather(output, shared, ["network-operator-e2e-precompiled", "network-operator-e2e-gpudirect"])
    index = json.loads((output / "operator-yaml-index.json").read_text())
    assert [step["status"] for step in index["steps"]] == ["skipped", "missing"]

    request = "nno-doca2-signed-request.json"
    (shared / request).write_text('{"test": "request contents"}')
    gather(output, shared, ["nno-install-signed-driver"])
    index = json.loads((output / "operator-yaml-index.json").read_text())
    assert index["relatedArtifacts"] == [{"step": "nno-read-signed-target", "file": request}]
    with tarfile.open(output / "operator-yaml.tar.gz") as archive:
        assert archive.getnames() == ["index.json"]


def test_overflow_keeps_prior_handoff_and_direct_artifacts(tmp_path, monkeypatch):
    shared = tmp_path / "shared"
    shared.mkdir()
    artifacts = tmp_path / "install"
    snapshot(artifacts)
    stage(artifacts, shared, "install")
    handoff = handoff_path(shared, "install")
    first = handoff.read_bytes()
    snapshot(artifacts, "run-second")
    monkeypatch.setattr("operator_yaml.SHARED_BUDGET", len(first))
    stage(artifacts, shared, "install")

    output = tmp_path / "gather"
    gather(output, shared, ["install"])
    assert handoff.read_bytes() == first
    assert (artifacts / "operator-yaml/run-second/nno/deploy/ready/policy.yaml").is_file()
    index = json.loads((output / "operator-yaml-index.json").read_text())
    assert index["steps"][0]["status"] == "partial"


def test_in_step_archive_collects_repeated_invocations(tmp_path, monkeypatch):
    monkeypatch.setattr("operator_yaml.SHARED_BUDGET", 1)
    snapshot(tmp_path)
    archive_in_step(tmp_path, "dra")
    snapshot(tmp_path, "run-second")
    archive_in_step(tmp_path, "dra")

    with tarfile.open(tmp_path / "operator-yaml.tar.gz") as archive:
        assert {
            "dra/run-first/nno/deploy/ready/policy.yaml",
            "dra/run-second/nno/deploy/ready/policy.yaml",
        } <= set(archive.getnames())


@pytest.mark.parametrize("archive_in_producer", [False, True])
def test_runner_preserves_failed_invocation_without_yaml(tmp_path, archive_in_producer):
    shared = tmp_path / "shared"
    artifacts = tmp_path / "install"
    ginkgo = tmp_path / "ginkgo"
    ginkgo.write_text("#!/bin/bash\nexit 37\n")
    ginkgo.chmod(0o755)
    repository = Path(__file__).resolve().parents[2]
    env = dict(os.environ, OPENSHIFT_CI="true", TEST_FEATURES="nvidianetwork", TEST_LABELS="",
               PATH=f"{tmp_path}:{os.environ['PATH']}", SHARED_DIR=str(shared), ARTIFACT_DIR=str(artifacts),
               OPERATOR_YAML_STEP="nno-install", NVIDIANETWORK_SUBSCRIPTION_CHANNEL="",
               OPERATOR_YAML_ARCHIVE_IN_STEP=str(archive_in_producer).lower())
    if not archive_in_producer:
        shared.mkdir()

    result = subprocess.run(["bash", "scripts/test-runner.sh"], cwd=repository, env=env)
    assert result.returncode == 37

    output = artifacts
    if not archive_in_producer:
        output = tmp_path / "gather"
        gather(output, shared, ["nno-install"])
    with tarfile.open(output / "operator-yaml.tar.gz") as archive:
        run_index = json.load(archive.extractfile("index.json"))
        step_index = json.load(archive.extractfile("nno-install/index.json"))
    assert [step["status"] for step in run_index["steps"]] == ["empty"]
    assert step_index["snapshots"] == []
    assert step_index["invocations"] == [{
        "path": "run-nvidianetwork", "name": "nvidianetwork", "applyOrder": [],
        "exitCode": 37, "status": "failed",
    }]


def test_archive_orders_accepted_requests_and_keeps_observations_separate(tmp_path):
    root = tmp_path / "operator-yaml" / "run-dra-gpu-allocation"
    for sequence in (2, 1):
        directory = root / "applied" / f"{sequence:06d}"
        directory.mkdir(parents=True)
        name = f"policy-{sequence}.yaml"
        (directory / name).write_text("kind: ClusterPolicy\n")
        (directory / "snapshot.json").write_text(json.dumps({
            "source": "apply-request", "operation": "create",
            "entries": [{"file": name, "status": "Captured"}],
        }))
    snapshot(tmp_path, root.name)
    (root / "exit-code").write_text("0\n")
    archive_in_step(tmp_path, "dra")
    with tarfile.open(tmp_path / "operator-yaml.tar.gz") as archive:
        index = json.load(archive.extractfile("dra/index.json"))
        invocation = index["invocations"][0]
        assert invocation["status"] == "passed"
        assert invocation["name"] == "dra-gpu-allocation"
        assert [item["file"] for item in invocation["applyOrder"]] == [
            f"{root.name}/applied/000001/policy-1.yaml",
            f"{root.name}/applied/000002/policy-2.yaml",
        ]
        assert all(f"dra/{item['file']}" in archive.getnames() for item in invocation["applyOrder"])


def test_signed_driver_index_keeps_digests_without_worker_names(tmp_path):
    digest = "sha256:" + "a" * 64
    snapshot(tmp_path)
    (tmp_path / "nno-signed-driver-images.json").write_text(json.dumps({
        "policy_version": digest,
        "workers": {"private-worker.example": f"registry.stage.redhat.io/nvidia/driver@{digest}"},
    }))
    archive_in_step(tmp_path, "nno-install-signed-driver")
    with tarfile.open(tmp_path / "operator-yaml.tar.gz") as archive:
        raw = archive.extractfile("nno-install-signed-driver/index.json").read()
        assert b"private-worker.example" not in raw
        assert json.loads(raw)["driverEvidence"] == {
            "artifact": "nno-signed-driver-images.json", "policyDigest": digest,
            "workerCount": 1, "observedDigests": [digest],
        }
