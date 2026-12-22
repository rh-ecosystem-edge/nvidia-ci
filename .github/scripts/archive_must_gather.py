"""Package the selected Prow must-gather YAMLs without rewriting them."""

import json
import re
import shutil
import tarfile
from pathlib import Path
from tempfile import TemporaryDirectory
from urllib.parse import quote

import requests

from common import gcs_utils, must_gather

PERIODIC_BUILD = re.compile(r"logs/([^/]+)/[0-9]+")
STEP_ARTIFACT = re.compile(r"artifacts/[\w.-]+/[\w.-]+/artifacts/(.+)", re.ASCII)
PUBLICATION_JOBS = {
    "periodic-ci-rh-ecosystem-edge-nvidia-ci-main-4.21-dra-nvidia-dra-gpu-e2e": "gpu",
    "periodic-ci-rh-ecosystem-edge-nvidia-ci-main-doca2-nno-e2e": "nno",
    "periodic-ci-rh-ecosystem-edge-nvidia-ci-main-doca2-nno-signed-auto": "nno",
    "periodic-ci-rh-ecosystem-edge-nvidia-ci-main-nno-4.19-nno-e2e": "nno",
    "periodic-ci-rh-ecosystem-edge-nvidia-ci-main-nno-4.20-maintenance-nno-e2e": "nno",
    "periodic-ci-rh-ecosystem-edge-nvidia-ci-main-nno-4.20-nno-e2e": "nno",
    "periodic-ci-rh-ecosystem-edge-nvidia-ci-main-nno-4.21-nno-e2e": "nno",
    "periodic-ci-rh-ecosystem-edge-nvidia-ci-main-nno-5.0-nno-e2e": "nno",
}


def publication_operator(path):
    match = PERIODIC_BUILD.fullmatch(path)
    return PUBLICATION_JOBS.get(match[1]) if match else None


def publication_build(value):
    """Accept only configured periodic builds from the Prow periodic root."""
    path = value.strip().removeprefix(must_gather.PROW_URL).rstrip("/")
    operator = publication_operator(path)
    if operator is None:
        raise ValueError("select a build from an allowlisted periodic Prow job")
    return path, operator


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
    """Stage the available YAML files and return whether the run needs publishing."""
    build, _ = publication_build(build)
    paths = configuration_paths(paths)
    with TemporaryDirectory() as directory:
        staging = Path(directory)
        index = {"prow_url": must_gather.PROW_URL + build, "build_path": build,
                 "result": result, "files": []}
        file = staging / "file"
        with tarfile.open(staging / "must-gather.tar.gz", "w:gz") as archive:
            for name in paths:
                download_public(f"{build}/{name}", file)
                if file.stat().st_size == 0:
                    continue
                archive.add(file, arcname=name)
                index["files"].append(name)
        if skip_empty and not index["files"]:
            return False
        (staging / "index.json").write_text(json.dumps(index, indent=2) + "\n")
        output.mkdir(parents=True, exist_ok=True)
        for name in ("index.json", "must-gather.tar.gz"):
            shutil.move(staging / name, output / name)
    return True
