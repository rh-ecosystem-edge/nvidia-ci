"""Constants and validation for public NNO must-gather artifacts."""

import re
from pathlib import PurePosixPath
from typing import NamedTuple


PROW_URL = "https://prow.ci.openshift.org/view/gs/test-platform-results-public/"
NNO_DIRECTORY = "nno-operator-tests-must-gather"
GPU_DIRECTORY = "gpu-operator-tests-must-gather"
NNO_POLICY = f"{NNO_DIRECTORY}/nic-cluster-policy.yaml"
GPU_POLICY = f"{GPU_DIRECTORY}/gpu-must-gather/cluster_policy.yaml"
NFD_CONFIGURATION = f"{GPU_DIRECTORY}/nfd-must-gather/nfd-resources/nodefeaturediscovery.yaml"
NNO_CONFIGURATION_PATHS = (NNO_POLICY, GPU_POLICY, NFD_CONFIGURATION)
ALLOWED_RESULTS = frozenset({"SUCCESS", "FAILURE", "ABORTED", "ERROR"})

NNO_PERIODIC_JOBS = (
    "periodic-ci-rh-ecosystem-edge-nvidia-ci-main-doca2-nno-e2e",
    "periodic-ci-rh-ecosystem-edge-nvidia-ci-main-nno-5.0-nno-e2e",
    "periodic-ci-rh-ecosystem-edge-nvidia-ci-main-nno-4.21-nno-e2e",
    "periodic-ci-rh-ecosystem-edge-nvidia-ci-main-nno-4.20-nno-e2e",
    "periodic-ci-rh-ecosystem-edge-nvidia-ci-main-nno-4.19-nno-e2e",
    "periodic-ci-rh-ecosystem-edge-nvidia-ci-main-nno-4.20-maintenance-nno-e2e",
    "periodic-ci-rh-ecosystem-edge-nvidia-ci-main-doca2-nno-signed-auto",
)

YAML_LABELS = {
    PurePosixPath(NNO_POLICY).name: ("NicClusterPolicy", "Network Operator"),
    PurePosixPath(GPU_POLICY).name: ("ClusterPolicy", "GPU Operator"),
    PurePosixPath(NFD_CONFIGURATION).name: (
        "NodeFeatureDiscovery",
        "Node Feature Discovery",
    ),
}

_BUILD_PATH = re.compile(r"logs/([A-Za-z0-9_.-]+)/([0-9]+)")
_STEP_ARTIFACT = re.compile(
    r"artifacts/(?P<test>[\w.-]+)/(?P<step>[\w.-]+)/artifacts/(?P<artifact>.+)"
)
_STEP_NAME = re.compile(r"[\w.-]+")
_CONFIGURATION_FILENAME = re.compile(
    r"(?P<test>[\w.-]+)/(?P<step>[\w.-]+)/(?P<filename>[\w.-]+\.yaml)"
)


class Build(NamedTuple):
    path: str
    job: str
    id: str
    url: str


def parse_build(value: str) -> Build:
    """Parse one allowlisted NNO periodic build."""
    path = value.strip().removeprefix(PROW_URL).rstrip("/")
    match = _BUILD_PATH.fullmatch(path)
    if match is None or match[1] not in NNO_PERIODIC_JOBS:
        raise ValueError("select an allowed NNO periodic Prow build")
    job, build_id = match.groups()
    return Build(path, job, build_id, f"{PROW_URL}{path}")


def configuration_path(path: str) -> str | None:
    """Return the approved gather path relative to its Prow step."""
    match = _STEP_ARTIFACT.fullmatch(path)
    if match is None or match.group("artifact") not in NNO_CONFIGURATION_PATHS:
        return None
    if set(path.split("/")) & {".", ".."}:
        return None
    return match.group("artifact")


def configuration_filename(path: str) -> str | None:
    """Return a per-test, per-step destination path for one gather artifact."""
    artifact = configuration_path(path)
    if artifact is None:
        return None
    match = _STEP_ARTIFACT.fullmatch(path)
    return f"{match.group('test')}/{match.group('step')}/{PurePosixPath(artifact).name}"


def configuration_label(filename: str) -> tuple[str, str]:
    """Return the display label and component for one destination file."""
    if not is_configuration_filename(filename):
        raise ValueError(f"unexpected configuration file: {filename}")
    path = PurePosixPath(filename)
    base_name = path.name
    label, component = YAML_LABELS[base_name]
    test, step, _ = path.parts
    return label, f"{component} · {test} · {step}"


def is_configuration_filename(filename: str) -> bool:
    """Whether a staged file is a safe, approved per-test artifact path."""
    if not isinstance(filename, str):
        return False
    match = _CONFIGURATION_FILENAME.fullmatch(filename)
    if match is None:
        return False
    if match.group("test") in {".", ".."} or match.group("step") in {".", ".."}:
        return False
    return match.group("filename") in YAML_LABELS
