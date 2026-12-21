"""Project approved public Prow configuration into one build archive."""

import json
import re
import shutil
import tarfile
from pathlib import Path
from tempfile import TemporaryDirectory
from urllib.parse import quote

import requests

from common import gcs_utils, must_gather
from operator_configuration import configuration_yaml

REPO_JOB = r"ci-rh-ecosystem-edge-nvidia-ci-[\w.-]+"
BUILD_PATH = re.compile(
    rf"(?:logs/periodic-{REPO_JOB}|"
    rf"pr-logs/pull/(?:rh-ecosystem-edge_nvidia-ci|openshift_release)/[0-9]+/"
    rf"(?:pull|rehearse-[0-9]+-pull|rehearse-[0-9]+-periodic)-{REPO_JOB})/[0-9]+",
    re.ASCII,
)
STEP_ARTIFACT = re.compile(r"artifacts/[\w.-]+/[\w.-]+/artifacts/(.+)", re.ASCII)


def build_path(value):
    path = value.strip().removeprefix(must_gather.PROW_URL).rstrip("/")
    if not BUILD_PATH.fullmatch(path):
        raise ValueError("provide a Prow URL or bucket path for an nvidia-ci build")
    return path


def configuration_path(path):
    """Return the approved gather path relative to its Prow step."""
    artifact = STEP_ARTIFACT.fullmatch(path)
    if artifact and artifact[1] in must_gather.NNO_CONFIGURATION_PATHS:
        if not set(path.split("/")) & {".", ".."}:
            return artifact[1]
    return None


def configuration_paths(values):
    paths = sorted(set(values))
    if any(configuration_path(path) is None for path in paths):
        raise ValueError("unexpected configuration artifact path")
    return paths


def download_public(path, destination):
    # Read the public bucket only. The publishing workflow needs no Prow credential.
    url = f"{gcs_utils.GCS_API_BASE_URL}/{quote(path, safe='')}"
    with requests.get(url, params={"alt": "media"}, stream=True, timeout=60) as response:
        response.raise_for_status()
        with destination.open("wb") as target:
            for data in response.iter_content(chunk_size=1024 * 1024):
                target.write(data)


def assemble(build, paths, output, *, result, skip_empty=False):
    """Stage a filtered archive and return whether it needs publishing."""
    build = build_path(build)
    paths = configuration_paths(paths)
    with TemporaryDirectory() as directory:
        staging = Path(directory)
        index = {"prow_url": must_gather.PROW_URL + build, "build_path": build,
                 "result": result, "files": [], "configuration": "selected fields"}
        file = staging / "file"
        with tarfile.open(staging / "must-gather.tar.gz", "w:gz") as archive:
            for name in paths:
                download_public(f"{build}/{name}", file)
                selected = configuration_yaml(Path(name).name, file.read_text(encoding="utf-8"))
                if selected is None:
                    continue
                file.write_text(selected, encoding="utf-8")
                archive.add(file, arcname=name)
                index["files"].append(name)
        if skip_empty and not index["files"]:
            return False
        (staging / "index.json").write_text(json.dumps(index, indent=2) + "\n")
        output.mkdir(parents=True, exist_ok=True)
        for name in ("index.json", "must-gather.tar.gz"):
            shutil.move(staging / name, output / name)
    return True
