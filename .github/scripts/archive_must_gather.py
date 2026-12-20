"""Copy explicitly reviewed public Prow artifacts into one build archive."""

import argparse
import json
import re
import shutil
import tarfile
from pathlib import Path
from tempfile import TemporaryDirectory
from urllib.parse import quote

import requests

from common import gcs_utils, must_gather

REPO_JOB = r"ci-rh-ecosystem-edge-nvidia-ci-[\w.-]+"
BUILD_PATH = re.compile(
    rf"(?:logs/periodic-{REPO_JOB}|"
    rf"pr-logs/pull/(?:rh-ecosystem-edge_nvidia-ci|openshift_release)/[0-9]+/"
    rf"(?:pull|rehearse-[0-9]+-pull|rehearse-[0-9]+-periodic)-{REPO_JOB})/[0-9]+",
    re.ASCII,
)
STEP_ARTIFACT = re.compile(r"artifacts/[\w.-]+/[\w.-]+/artifacts/(.+)", re.ASCII)
GATHER_ROOTS = {must_gather.NNO_DIRECTORY, must_gather.GPU_DIRECTORY, "must-gather"}
GATHER_FILES = {"must-gather.tar.gz", "nno-resolved-driver.json", "nno-signed-driver-images.json"}


def build_path(value):
    path = value.strip().removeprefix(must_gather.PROW_URL).rstrip("/")
    if not BUILD_PATH.fullmatch(path):
        raise ValueError("provide a Prow URL or bucket path for an nvidia-ci build")
    return path


def reviewed_paths(values):
    """Accept exact gather paths so a later run cannot add files implicitly."""
    paths = sorted(set(values))
    if not paths:
        raise ValueError("select at least one reviewed artifact path")
    includes_gather = False
    for name in paths:
        parts = name.split("/")
        artifact = STEP_ARTIFACT.fullmatch(name)
        if (not artifact or not re.fullmatch(r"[a-zA-Z0-9_./-]+", name)
                or any(part in {"", ".", ".."} for part in parts)):
            raise ValueError("provide artifact paths relative to the Prow build")
        root, slash, _ = artifact[1].partition("/")
        if (slash and root not in GATHER_ROOTS) or (not slash and root not in GATHER_FILES):
            raise ValueError("select must-gather files or the associated OFED evidence")
        includes_gather = includes_gather or bool(slash) or root == "must-gather.tar.gz"
    if not includes_gather:
        raise ValueError("select at least one must-gather file")
    return paths


def download_public(path, destination):
    # Read the public bucket only. The publishing workflow needs no Prow credential.
    url = f"{gcs_utils.GCS_API_BASE_URL}/{quote(path, safe='')}"
    with requests.get(url, params={"alt": "media"}, stream=True, timeout=60) as response:
        response.raise_for_status()
        with destination.open("wb") as target:
            for data in response.iter_content(chunk_size=1024 * 1024):
                target.write(data)


def assemble(build, paths, output, *, result=None, configuration=None):
    build = build_path(build)
    paths = reviewed_paths(paths) if paths or configuration is None else []
    with TemporaryDirectory() as directory:
        staging = Path(directory)
        if result is None:
            download_public(f"{build}/finished.json", staging / "finished.json")
            result = json.loads((staging / "finished.json").read_text())["result"]
        index = {"prow_url": must_gather.PROW_URL + build, "build_path": build,
                 "result": result, "files": []}
        if configuration is not None:
            index["configuration"] = "selected fields"
        file = staging / "file"
        with tarfile.open(staging / "must-gather.tar.gz", "w:gz") as archive:
            for name in paths:
                download_public(f"{build}/{name}", file)
                if configuration is not None:
                    selected = configuration(Path(name).name, file.read_text(encoding="utf-8"))
                    if selected is None:
                        continue
                    file.write_text(selected, encoding="utf-8")
                archive.add(file, arcname=name)
                index["files"].append(name)
        (staging / "index.json").write_text(json.dumps(index, indent=2) + "\n")
        output.mkdir(parents=True, exist_ok=True)
        for name in ("index.json", "must-gather.tar.gz"):
            shutil.move(staging / name, output / name)
    return must_gather.build_tag(build.rsplit("/", 1)[-1])


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--build", required=True)
    parser.add_argument("--files", required=True, help="Space-separated exact artifact paths reviewed for republication")
    parser.add_argument("--output", type=Path, required=True)
    args = parser.parse_args()
    print(assemble(args.build, args.files.split(), args.output))


if __name__ == "__main__":
    main()
