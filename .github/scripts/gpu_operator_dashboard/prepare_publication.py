"""Verify GPU report candidates before staging public run pages."""

import argparse
import json
import os
import re
from functools import cache
from pathlib import Path

import requests

from common import gcs_utils
from operator_run_pages import must_gather, prepare, run_pages


REPO = "rh-ecosystem-edge/nvidia-ci"
GITHUB_API = f"https://api.github.com/repos/{REPO}"
REVISION = re.compile(r"[0-9a-f]{40}")
JOB_PREFIX = "pull-ci-rh-ecosystem-edge-nvidia-ci-main-"


@cache
def github(endpoint: str):
    """Read one GitHub API endpoint with the workflow token when available."""
    token = os.environ.get("GITHUB_TOKEN")
    headers = {"Authorization": f"Bearer {token}"} if token else None
    return gcs_utils.http_get_json(f"{GITHUB_API}/{endpoint}", headers=headers)


@cache
def terminal_prow_statuses(head: str) -> set[tuple[str, str]]:
    statuses = set()
    page = 1
    while True:
        entries = github(f"commits/{head}/statuses?per_page=100&page={page}")
        statuses.update(
            (item["context"], item["target_url"])
            for item in entries
            if item["creator"]["login"] == "openshift-ci[bot]"
            and item["state"] in {"success", "failure", "error"}
        )
        if len(entries) < 100:
            return statuses
        page += 1


def updater_head(pr: dict, signed: bool) -> str | None:
    """Return the head SHA when a merged PR belongs to the version updater."""
    head = pr["head"]
    run = re.fullmatch(r"update-versions/([0-9]+)", head["ref"])
    if not (
        pr["merged"]
        and pr["user"]["login"] == "github-actions[bot]"
        and run
        and pr["base"]["ref"] == "main"
        and pr["base"]["repo"]["full_name"] == REPO
        and (head.get("repo") or {}).get("full_name") == REPO
        and REVISION.fullmatch(head["sha"])
    ):
        return None

    workflow = github(f"actions/runs/{run[1]}")
    name = "update-versions-signed.yaml" if signed else "update-versions.yaml"
    if workflow["path"] == f".github/workflows/{name}" and workflow["head_branch"] == "main":
        return head["sha"]
    return None


def verified_build(build: must_gather.Build, pr: dict) -> bool:
    """Whether one report build is the tested result of its merged updater PR."""
    signed = build.variant.endswith("-signed")
    head = updater_head(pr, signed)
    context = "ci/prow/" + build.job.removeprefix(JOB_PREFIX)
    if not head or (context, must_gather.PROW_URL + build.path) not in terminal_prow_statuses(head):
        return False

    spec = json.loads(gcs_utils.fetch_gcs_file_content(f"{build.path}/prowjob.json"))["spec"]
    refs = spec["refs"]
    pulls = refs["pulls"]
    base = refs["base_sha"]
    if not (
        spec["type"] == "presubmit"
        and spec["job"] == build.job
        and not spec.get("extra_refs")
        and f"{refs['org']}/{refs['repo']}" == REPO
        and refs["base_ref"] == "main"
        and len(pulls) == 1
        and str(pulls[0]["number"]) == build.pr
        and pulls[0]["sha"] == head
        and REVISION.fullmatch(base)
    ):
        return False

    if github(f"compare/{base}...main?per_page=1")["status"] not in {"ahead", "identical"}:
        return False
    changes = github(f"compare/{base}...{head}?per_page=1")["files"]
    filename = "signed_versions.json" if signed else "versions.json"
    return [(file["filename"], file["status"]) for file in changes] == [
        (f".github/scripts/gpu_operator_versions/{filename}", "modified"),
    ]


def prepare_gpu_builds(candidates: list[str], pages: Path, output: Path) -> tuple[dict, bool]:
    """Stage eligible report builds while preserving partial success."""
    builds = [must_gather.parse_build(candidate, "gpu") for candidate in sorted(set(candidates))]
    published = run_pages.load_run_index(pages)

    runs = {}
    failed = False
    for build in builds:
        if build.id in published:
            continue
        try:
            if not verified_build(build, github(f"pulls/{build.pr}")):
                print(f"{build.id}: GPU report build did not meet publication eligibility")
                continue
            run = prepare.prepare_build(build.path, output, operator="gpu")
            if run is not None:
                runs[run["build_id"]] = run
        except (requests.RequestException, ValueError, KeyError, OSError) as error:
            failed = True
            print(
                f"::error::Could not verify or prepare GPU build {build.id} "
                f"({type(error).__name__})"
            )

    run_pages.write_run_index(output, runs)
    return runs, failed


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--candidates", required=True, type=Path)
    parser.add_argument("--pages", required=True, type=Path)
    parser.add_argument("--output", required=True, type=Path)
    parser.add_argument("--github-output", type=Path)
    args = parser.parse_args()

    candidates = json.loads(args.candidates.read_text(encoding="utf-8"))
    if not isinstance(candidates, list) or not all(
        isinstance(candidate, str) for candidate in candidates
    ):
        raise ValueError("GPU publication manifest must be a list of build paths")

    runs, failed = prepare_gpu_builds(candidates, args.pages, args.output)
    run_pages.write_workflow_outputs(args.github_output, bool(runs), failed)
    return int(failed and args.github_output is None)


if __name__ == "__main__":
    raise SystemExit(main())
