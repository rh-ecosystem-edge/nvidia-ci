"""Unit tests for the versioned file and its Makefile entry point."""

import json
import os
import re
import subprocess
import sys
from pathlib import Path

import pytest

import testenv

REPO = Path(__file__).resolve().parents[1]
MAKE = ["make", "-o", "get-gpu-operator-must-gather", "-o", "get-nfd-must-gather", "run-tests"]


@pytest.fixture
def run(tmp_path):
    binary = tmp_path / "ginkgo"
    binary.write_text(
        f"#!{sys.executable}\n"
        "import json, os, sys\n"
        "from pathlib import Path\n"
        "Path(os.environ['RESULT']).write_text(json.dumps([sys.argv[1:], dict(os.environ)]))\n"
        "sys.exit(int(os.environ.get('GINKGO_EXIT', '0')))\n",
        encoding="utf-8",
    )
    binary.chmod(0o755)
    artifacts = tmp_path / "artifacts"
    result = tmp_path / "result.json"
    env = {
        "HOME": os.environ["HOME"], "PATH": f"{tmp_path}:{os.environ['PATH']}",
        "ARTIFACT_DIR": str(artifacts), "RESULT": str(result),
        "KUBECONFIG": "/local/kubeconfig"
    }

    def invoke(*args, **settings):
        result.unlink(missing_ok=True)
        process = subprocess.run(MAKE + list(args), cwd=REPO, env=env | settings, capture_output=True, text=True)
        launched = json.loads(result.read_text()) if result.exists() else None
        return process, launched

    return invoke, artifacts / "test-env"


def write_file(path, body):
    path.write_text("TEST_ENV_VERSION=1\nTEST_FEATURES=nvidiagpu\n" + body, encoding="utf-8")
    return path


@pytest.mark.parametrize(
    "name, settings",
    [
        ("nvidiagpu", {"TEST_FEATURES": "nvidiagpu", "NVIDIAGPU_SUBSCRIPTION_CHANNEL": "v26.3", "TEST_TRACE": "true"}),
        ("dra-dra-imex", {"TEST_FEATURES": "dra", "TEST_LABELS": "dra-imex", "DRA_CHART_VERSION": "26.3.1"}),
        ("dra-dra-gpu", {"TEST_FEATURES": "dra", "TEST_LABELS": "dra-gpu", "DRA_CHART_VERSION": "26.3.1"}),
        ("nvidianetwork", {
            "TEST_FEATURES": "nvidianetwork", "TEST_LABELS": "deploy || rdma-shared-dev",
            "NVIDIANETWORK_RDMA_CLIENT_HOSTNAME": "private-worker",
            "NVIDIANETWORK_RDMA_SERVER_HOSTNAME": "another-private-worker",
            "NVIDIANETWORK_USE_PRECOMPILED_OFED": "true",
            "NVIDIANETWORK_OFED_DRIVER_PULLSPEC": "registry.stage.redhat.io/nvidia/ofed:fixture",
            "NNO_SIGNED_DRIVER_MANIFEST_DIGEST": "sha256:" + "1" * 64,
            "NNO_SIGNED_DRIVER_CONFIG_DIGEST": "sha256:" + "2" * 64,
            "NNO_STEP_NAME": "network-operator-e2e-signed-deploy",
        }),
    ],
)
def test_capture_and_replay(run, name, settings):
    invoke, artifacts = run
    process, original = invoke('ARGS=-- --nvidia-ci.burntime=120 --sample="x y=z"', **settings)
    assert process.returncode == 0, process.stderr
    artifact = artifacts / f"01-{name}.env"
    contents = artifact.read_text()
    assert "/local/kubeconfig" not in contents
    assert "private-worker" not in contents
    assert "NNO_STEP_NAME" not in contents
    assert json.loads(testenv.load(artifact)["TEST_ARGS"]) == ["--", "--nvidia-ci.burntime=120", "--sample=x y=z"]
    local = {key: value for key, value in settings.items() if key in testenv.LAB}
    process, replay = invoke(f"TEST_ENV_FILE={artifact}", **local)
    assert process.returncode == 0, process.stderr
    assert replay[0] == original[0]
    for key in settings.keys() & (testenv.PUBLISHABLE | testenv.LAB):
        assert replay[1][key] == original[1][key]
    assert "NNO_STEP_NAME" not in replay[1]


def test_signed_gpu_replay_does_not_reapply_handoff(run, tmp_path):
    invoke, artifacts = run
    handoff = tmp_path / "nno-doca2-signed-request.json"
    handoff.write_text("{}", encoding="utf-8")
    patch = '[{"op":"add","path":"/spec/toolkit/enabled","value":true}]'
    process, original = invoke(TEST_FEATURES="nvidiagpu", SHARED_DIR=str(tmp_path), NVIDIAGPU_GPU_CLUSTER_POLICY_PATCH=patch)
    assert process.returncode == 0, process.stderr
    artifact = artifacts / "01-nvidiagpu.env"
    process, replay = invoke(f"TEST_ENV_FILE={artifact}", SHARED_DIR=str(tmp_path))
    assert process.returncode == 0, process.stderr
    assert replay[1]["NVIDIAGPU_GPU_CLUSTER_POLICY_PATCH"] == original[1]["NVIDIAGPU_GPU_CLUSTER_POLICY_PATCH"]
    assert replay[1]["NVIDIAGPU_USE_PRECOMPILED_DRIVER"] == "true"


def test_ci_file_invocation_publishes_effective_settings(run, tmp_path):
    invoke, artifacts = run
    preset = write_file(tmp_path / "job.env", 'NVIDIAGPU_SUBSCRIPTION_CHANNEL=v26.3\n')
    process, original = invoke(f"TEST_ENV_FILE={preset}", OPENSHIFT_CI="true",
                               NVIDIAGPU_SUBSCRIPTION_CHANNEL="v99.0")
    assert process.returncode == 0, process.stderr
    saved = artifacts / "01-nvidiagpu.env"
    assert original[1]["TEST_ENV_ARTIFACT"] == str(saved)
    assert testenv.load(saved)["NVIDIAGPU_SUBSCRIPTION_CHANNEL"] == "v26.3"

    process, replay = invoke(f"TEST_ENV_FILE={saved}")
    assert process.returncode == 0, process.stderr
    assert replay[0] == original[0]
    assert "TEST_ENV_ARTIFACT" not in replay[1]
    assert list(artifacts.glob("*.env")) == [saved]


def test_literal_values_empty_defaults_and_last_occurrence(run, tmp_path):
    invoke, _ = run
    label = 'deploy || "$(printf fixture)"'
    artifact = write_file(
        tmp_path / "saved.env", f"# example\n\nNVIDIAGPU_SUBSCRIPTION_CHANNEL=v26.3\n"
        f"NVIDIAGPU_SUBSCRIPTION_CHANNEL=\nTEST_LABELS={label}\n",
    )
    process, launched = invoke(
        f"TEST_ENV_FILE={artifact}", NVIDIAGPU_CLEANUP="false",
        NVIDIAGPU_SUBSCRIPTION_CHANNEL="v99.0", TEST_TRACE="true",
    )
    assert process.returncode == 0, process.stderr
    argv, env = launched
    assert f"--label-filter={label}" in argv
    assert env["NVIDIAGPU_SUBSCRIPTION_CHANNEL"] == ""
    assert "NVIDIAGPU_CLEANUP" not in env
    assert "--trace" not in argv
    assert "NVIDIAGPU_SUBSCRIPTION_CHANNEL" in process.stderr
    assert "NVIDIAGPU_CLEANUP" in process.stderr
    assert "v99.0" not in process.stderr


@pytest.mark.parametrize("body, error", [
    ("TEST_ENV_VERSION=2\n", "expected TEST_ENV_VERSION=1"),
    ("TEST_TRCAE=true\n", "unknown"),
    ("export TEST_TRACE=true\n", "expected KEY=VALUE"),
    ("KUBECONFIG=/local/path\n", "non-file setting"),
    ("TEST_ARGS=not-json\n", "JSON array"),
    ('TEST_ARGS=["--focus","fixture"]\n', "suite flag separator"),
    ("TEST_TRACE=invalid\n", "boolean"),
    ("NVIDIANETWORK_RDMA_CLIENT_HOSTNAME=<from-lab>\n", "missing local inputs"),
    ("DRA_CHART_SOURCE=https://user:private@example.com/chart\n", "private or unsupported"),
    ('NVIDIAGPU_GPU_CLUSTER_POLICY_PATCH=[{"op":"add","path":"/spec/env/-","value":{"name":"CI_TOKEN","value":"private"}}]\n',
     "without credentials"),
])
def test_invalid_file_never_launches_ginkgo(run, tmp_path, body, error):
    invoke, _ = run
    artifact = write_file(tmp_path / "invalid.env", body)
    process, launched = invoke(f"TEST_ENV_FILE={artifact}")
    assert process.returncode != 0
    assert launched is None
    assert error in process.stderr
    assert "private@example.com" not in process.stderr


def test_make_rejects_args_before_expanding_them(run, tmp_path):
    invoke, _ = run
    artifact = write_file(tmp_path / "saved.env", "")
    process, launched = invoke(f"TEST_ENV_FILE={artifact}", "ARGS=$(error ARGS was expanded)")
    assert process.returncode != 0
    assert "ARGS cannot be used" in process.stderr
    assert "ARGS was expanded" not in process.stderr
    assert launched is None


def test_ordinals_and_nonfatal_invocation_error(run):
    invoke, artifacts = run
    for feature, label in (("nvidiagpu", ""), ("dra", "dra-imex"), ("dra", "dra-gpu")):
        process, _ = invoke(TEST_FEATURES=feature, TEST_LABELS=label)
        assert process.returncode == 0, process.stderr
    assert sorted(path.name for path in artifacts.glob("*.env")) == [
        "01-nvidiagpu.env", "02-dra-dra-imex.env", "03-dra-dra-gpu.env",
    ]
    process, ginkgo = invoke(TEST_FEATURES="nvidiagpu", DRA_CHART_SOURCE="https://user:private@example.com/chart")
    assert process.returncode == 0
    assert ginkgo is not None
    assert "private@example.com" not in (artifacts / "04-nvidiagpu.capture-error.txt").read_text()
    process, ginkgo = invoke(TEST_FEATURES="nvidiagpu", GINKGO_EXIT="9")
    assert process.returncode != 0
    assert ginkgo is not None
    assert (artifacts / "05-nvidiagpu.env").is_file()


def test_publishes_only_test_repo_provenance(run):
    invoke, artifacts = run
    refs = {"org": "rh-ecosystem-edge", "repo": "nvidia-ci", "base_sha": "a" * 40,
            "pulls": [{"number": 42, "sha": "b" * 40}]}
    process, _ = invoke(TEST_FEATURES="nvidiagpu", JOB_SPEC=json.dumps({
        "refs": {"org": "openshift", "repo": "release", "base_sha": "c" * 40}, "extra_refs": [refs],
    }))
    assert process.returncode == 0, process.stderr
    saved = testenv.load(artifacts / "01-nvidiagpu.env")
    assert saved["TEST_RUNNER_REVISION"] == "b" * 40
    assert saved["TEST_RUNNER_BASE_REVISION"] == "a" * 40


def test_all_suite_variables_are_classified():
    tags = re.compile(r'envconfig:"([A-Z0-9_]+)"')
    reads = re.compile(r'\bos\.(?:Getenv|LookupEnv)\(("[A-Z0-9_]+"|[\w.]+)\)')
    declarations = re.compile(r'\b(\w+)\s*=\s*"([A-Z0-9_]+)"')
    names = set()
    symbols = {}
    indirect_reads = set()
    for folder in ("internal", "pkg", "tests"):
        for path in (REPO / folder).rglob("*.go"):
            source = path.read_text()
            names.update(tags.findall(source))
            symbols.update(declarations.findall(source))
            if path.parent.name == "testenv":
                continue  # The artifact helper itself looks up validated field names.
            for read in reads.findall(source):
                if read.startswith('"'):
                    names.add(read.strip('"'))
                else:
                    indirect_reads.add(read.rsplit(".", 1)[-1])
    assert indirect_reads <= symbols.keys(), f"unclassified Go lookups: {indirect_reads - symbols.keys()}"
    names.update(symbols[read] for read in indirect_reads)
    runner = (REPO / "scripts/test-runner.sh").read_text()
    names.update(re.findall(r'\$\{?([A-Z][A-Z0-9_]*)(?![a-zA-Z0-9_])', runner))
    names -= {"GOPATH", "HOME", "PATH", "PWD", "TEST_DIR"}
    assert names <= testenv.PUBLISHABLE | testenv.LOCAL_ONLY | testenv.EXCLUDED
    assert not (testenv.PUBLISHABLE & testenv.LOCAL_ONLY)
    assert not (testenv.PUBLISHABLE & testenv.EXCLUDED)
    for path in (REPO / "configs/examples").glob("*.env"):
        testenv.load(path)
