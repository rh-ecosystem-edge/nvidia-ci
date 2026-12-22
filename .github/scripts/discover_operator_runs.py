"""Stage configuration for completed GPU and NNO Prow builds."""

import argparse
from datetime import datetime, timedelta, timezone
import json
from pathlib import Path
import re

import requests

from archive_must_gather import assemble, build_path, configuration_path
from common import gcs_utils, must_gather, prow_index
from nno_pair_report.collect import REPORT_JOBS, needs_refresh, report_artifact_names


JOB_PREFIX = "ci-rh-ecosystem-edge-nvidia-ci-main-"
JOB_FAMILIES = {
    "gpu": re.compile(r"\d+\.\d+-(?:stable-nvidia-gpu-operator-e2e-(?:master|\d+-\d+-x)(?:-signed)?|dra-nvidia-dra-gpu-e2e)"),
    "nno": re.compile(r"(?:doca\d+|nno-\d+\.\d+(?:-maintenance)?)-nno-(?:e2e|signed(?:-auto)?)"),
}
ARTIFACTS = {
    "gpu": must_gather.GPU_CONFIGURATION_PATHS,
    "nno": must_gather.NNO_CONFIGURATION_PATHS,
}
SNOWFLAKE_EPOCH_MS = 1288834974657
LOOKBACK_DAYS = 7


def build_id_at(cutoff):
    return (int(cutoff.timestamp() * 1000) - SNOWFLAKE_EPOCH_MS) << 22


def job_operator(job):
    family = job.partition(JOB_PREFIX)[2]
    return next((operator for operator, pattern in JOB_FAMILIES.items() if pattern.fullmatch(family)), None)


def job_indexes(root, job_prefix):
    params = {"prefix": root + job_prefix, "delimiter": "/", "fields": "prefixes,nextPageToken"}
    for page in prow_index.pages(params):
        for job_path in page.get("prefixes", []):
            job = job_path.removeprefix(root).rstrip("/")
            if operator := job_operator(job):
                yield operator, job, job_path


def discover(first_id, *, include_nno_history=False):
    """Return available build paths and whether any Prow index failed."""
    builds = []
    failed = False
    for root, trigger in (("pr-logs/directory/", "pull"), ("logs/", "periodic")):
        job_prefix = f"{trigger}-{JOB_PREFIX}"
        try:
            for operator, job, job_path in job_indexes(root, job_prefix):
                try:
                    start = None if include_nno_history and job in REPORT_JOBS else first_id
                    paths = (prow_index.list_presubmit_builds(job, first_id=start) if trigger == "pull"
                             else periodic_builds(job_path, start))
                    builds.extend((operator, path) for path in paths)
                except (requests.RequestException, ValueError, KeyError) as error:
                    failed = True
                    print(f"::error::Could not read Prow build index for {job} ({type(error).__name__})")
        except (requests.RequestException, ValueError, KeyError) as error:
            failed = True
            print(f"::error::Could not list {trigger} Prow jobs ({type(error).__name__})")
    return builds, failed


def periodic_builds(prefix, first_id):
    params = {"prefix": prefix, "delimiter": "/", "fields": "prefixes,nextPageToken"}
    if first_id is not None:
        params["startOffset"] = f"{prefix}{first_id}"
    for page in prow_index.pages(params):
        for path in page.get("prefixes", []):
            build_id = path.removeprefix(prefix).rstrip("/")
            if re.fullmatch(r"[0-9]+", build_id) and (first_id is None or int(build_id) >= first_id):
                yield path.rstrip("/")


def list_build_artifacts(operator, build, *, report=False):
    names = {"finished.json", *(Path(path).name for path in ARTIFACTS[operator])}
    if report:
        names.update(report_artifact_names(include_metadata=True))
    prefix = f"{build}/"
    params = {"prefix": prefix, "matchGlob": f"{prefix}**/{{{','.join(sorted(names))}}}",
              "fields": "items(name),nextPageToken"}
    files = sorted(item["name"].removeprefix(prefix) for page in prow_index.pages(params)
                   for item in page.get("items", []))
    finished = None
    if "finished.json" in files:
        finished = json.loads(gcs_utils.fetch_gcs_file_content(prefix + "finished.json"))
    return {"operator": operator, "files": files, "finished": finished}


def stage_archives(inventory, published, output):
    failed = False
    for build, entry in inventory.items():
        build_id = build.rsplit("/", 1)[-1]
        previous = published.get(build_id)
        if not must_gather.needs_publication(previous) or entry["finished"] is None:
            continue
        try:
            result = entry["finished"]["result"]
            if result not in {"SUCCESS", "FAILURE", "ABORTED", "ERROR"}:
                raise ValueError("unexpected Prow result")
            files = [path for path in entry["files"] if configuration_path(path) in ARTIFACTS[entry["operator"]]]
            if assemble(build, files, output / must_gather.build_tag(build_id), result=result,
                        skip_empty=previous is not None):
                print(f"{build_id}: {result}, {len(files)} configuration artifact candidates")
        except (requests.RequestException, ValueError, KeyError, OSError) as error:
            failed = True
            print(f"::error::Could not prepare build {build_id} ({type(error).__name__})")
    return failed


def prepare_build(value, published, output):
    build = build_path(value)
    _, job, build_id = build.rsplit("/", 2)
    operator = job_operator(job)
    if operator is None:
        raise ValueError("select a supported GPU or NNO build")
    if not must_gather.needs_publication(published.get(build_id)):
        print(f"{build_id}: configuration already published")
        return False
    entry = list_build_artifacts(operator, build)
    if entry["finished"] is None:
        raise ValueError("wait for the Prow build to finish before preparing its archive")
    return stage_archives({build: entry}, published, output)


def prepare(published, output, cutoff, *, nno_inventory=None, nno_history=()):
    first_id = build_id_at(cutoff)
    builds, failed = discover(first_id, include_nno_history=nno_inventory is not None)
    history = {entry["build_path"]: entry for entry in nno_history}
    archives = {}
    seen = set()
    for operator, build in builds:
        _, job, build_id = build.rsplit("/", 2)
        archive = int(build_id) >= first_id and must_gather.needs_publication(published.get(build_id))
        report = nno_inventory is not None and job in REPORT_JOBS and needs_refresh(history.get(build), cutoff)
        if build in seen or not (archive or report):
            continue
        seen.add(build)
        try:
            entry = list_build_artifacts(operator, build, report=report)
        except (requests.RequestException, ValueError, KeyError, OSError) as error:
            failed = True
            print(f"::error::Could not list artifacts for build {build_id} ({type(error).__name__})")
            continue
        if archive:
            archives[build] = entry
        if report:
            nno_inventory[build] = entry
    return stage_archives(archives, published, output) or failed


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--index", required=True, type=Path)
    parser.add_argument("--output", required=True, type=Path)
    parser.add_argument("--lookback-days", type=int, default=LOOKBACK_DAYS)
    parser.add_argument("--github-output", type=Path)
    target = parser.add_mutually_exclusive_group()
    target.add_argument("--build", help="Package one finished GPU or NNO Prow build by URL or bucket path")
    target.add_argument("--gpu-inventory", type=Path, help="Package builds listed by the GPU dashboard")
    parser.add_argument("--nno-inventory", type=Path, help="Write the shared NNO dashboard inventory")
    parser.add_argument("--nno-history", type=Path, help="Read existing history for NNO report backfill")
    args = parser.parse_args()
    if args.lookback_days < 1:
        parser.error("--lookback-days must be positive")
    published = json.loads(args.index.read_text(encoding="utf-8")) if args.index.exists() else {}
    if args.build:
        try:
            failed = prepare_build(args.build, published, args.output)
        except ValueError as error:
            parser.error(str(error))
    elif args.gpu_inventory:
        failed = stage_archives(json.loads(args.gpu_inventory.read_text()), published, args.output)
    else:
        nno_inventory = {} if args.nno_inventory else None
        history = json.loads(args.nno_history.read_text()) if args.nno_history and args.nno_history.exists() else {}
        cutoff = datetime.now(timezone.utc) - timedelta(days=args.lookback_days)
        failed = prepare(published, args.output, cutoff, nno_inventory=nno_inventory,
                         nno_history=history.get("builds", []))
        if args.nno_inventory:
            args.nno_inventory.write_text(json.dumps(nno_inventory) + "\n")
    if args.github_output:
        with args.github_output.open("a", encoding="utf-8") as output:
            output.write(f"discovery_failed={str(failed).lower()}\n")
    return int(failed and args.github_output is None)


if __name__ == "__main__":
    raise SystemExit(main())
