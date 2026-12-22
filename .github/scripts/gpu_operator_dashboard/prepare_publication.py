"""Verify GPU report candidates against GitHub and Prow before staging YAML."""

import argparse
import json
import os
import re
from functools import cache
from pathlib import Path

import requests

from archive_must_gather import gpu_artifact_paths
from common import gcs_utils, must_gather
from discover_operator_runs import list_build_artifacts, stage_archives
from publish_operator_run import read_run_index


REPO = "rh-ecosystem-edge/nvidia-ci"
GITHUB_API = f"https://api.github.com/repos/{REPO}"
REVISION = re.compile(r"[0-9a-f]{40}")
JOB_PREFIX = "pull-ci-rh-ecosystem-edge-nvidia-ci-main-"


@cache
def github(endpoint):
    token = os.environ.get("GITHUB_TOKEN")
    headers = {"Authorization": f"Bearer {token}"} if token else None
    return gcs_utils.http_get_json(f"{GITHUB_API}/{endpoint}", headers=headers)


@cache
def terminal_prow_statuses(head):
    statuses = set()
    page = 1
    while True:
        entries = github(f"commits/{head}/statuses?per_page=100&page={page}")
        statuses.update((item["context"], item["target_url"]) for item in entries
                        if item["creator"]["login"] == "openshift-ci[bot]"
                        and item["state"] in {"success", "failure", "error"})
        if len(entries) < 100:
            return statuses
        page += 1


def updater_head(pr, signed):
    head = pr["head"]
    run = re.fullmatch(r"update-versions/([0-9]+)", head["ref"])
    if not (pr["merged"] and pr["user"]["login"] == "github-actions[bot]" and run
            and pr["base"]["ref"] == "main" and pr["base"]["repo"]["full_name"] == REPO
            and (head.get("repo") or {}).get("full_name") == REPO and REVISION.fullmatch(head["sha"])):
        return None
    workflow = github(f"actions/runs/{run[1]}")
    name = "update-versions-signed.yaml" if signed else "update-versions.yaml"
    if workflow["path"] == f".github/workflows/{name}" and workflow["head_branch"] == "main":
        return head["sha"]
    return None


def verified_build(build, identity, pr):
    signed = identity["variant"].endswith("-signed")
    head = updater_head(pr, signed)
    job = identity["job"]
    context = "ci/prow/" + job.removeprefix(JOB_PREFIX)
    if not head or (context, must_gather.PROW_URL + build) not in terminal_prow_statuses(head):
        return False

    spec = json.loads(gcs_utils.fetch_gcs_file_content(f"{build}/prowjob.json"))["spec"]
    refs = spec["refs"]
    pulls = refs["pulls"]
    base = refs["base_sha"]
    if not (spec["type"] == "presubmit" and spec["job"] == job and not spec.get("extra_refs")
            and f"{refs['org']}/{refs['repo']}" == REPO and refs["base_ref"] == "main"
            and len(pulls) == 1 and str(pulls[0]["number"]) == identity["pr"] and pulls[0]["sha"] == head
            and REVISION.fullmatch(base)):
        return False

    if github(f"compare/{base}...main?per_page=1")["status"] not in {"ahead", "identical"}:
        return False
    changes = github(f"compare/{base}...{head}?per_page=1")["files"]
    filename = "signed_versions.json" if signed else "versions.json"
    return [(file["filename"], file["status"]) for file in changes] == [
        (f".github/scripts/gpu_operator_versions/{filename}", "modified"),
    ]


def prepare_gpu_builds(candidates, pr_number, published, output):
    inventory = {}
    failed = False
    for build in sorted(set(candidates)):
        identity = must_gather.GPU_VERIFICATION_BUILD.fullmatch(build)
        if not identity or identity["pr"] != pr_number or not must_gather.needs_publication(published.get(identity["id"])):
            continue
        try:
            if not verified_build(build, identity, github(f"pulls/{pr_number}")):
                print(f"{identity['id']}: GPU report build did not meet publication eligibility")
                continue
            entry = list_build_artifacts("gpu", build)
            allowed = gpu_artifact_paths(identity["variant"])
            entry["files"] = [path for path in entry["files"] if path in allowed]
            inventory[build] = entry
        except (requests.RequestException, ValueError, KeyError, OSError) as error:
            failed = True
            print(f"::error::Could not verify or list GPU build {identity['id']} ({type(error).__name__})")
    failed = stage_archives(inventory, published, output, verified_gpu_builds=inventory) or failed
    verified = {build for build in inventory
                if (output / must_gather.build_tag(build.rsplit("/", 1)[-1]) / "index.json").is_file()}
    return verified, failed


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--pr", required=True)
    parser.add_argument("--candidates", required=True, type=Path)
    parser.add_argument("--archive", required=True, type=Path)
    parser.add_argument("--pages", required=True, type=Path)
    parser.add_argument("--verified", required=True, type=Path)
    parser.add_argument("--github-output", required=True, type=Path)
    args = parser.parse_args()
    if not re.fullmatch(r"[0-9]+", args.pr):
        parser.error("--pr must be a pull request number")
    candidates = json.loads(args.candidates.read_text(encoding="utf-8"))
    if not isinstance(candidates, list) or not all(isinstance(path, str) for path in candidates):
        parser.error("invalid GPU publication manifest")
    verified, failed = prepare_gpu_builds(candidates, args.pr, read_run_index(args.pages), args.archive)
    args.verified.write_text(json.dumps(sorted(verified)) + "\n", encoding="utf-8")
    with args.github_output.open("a", encoding="utf-8") as output:
        output.write(f"failed={str(failed).lower()}\n")


if __name__ == "__main__":
    main()
