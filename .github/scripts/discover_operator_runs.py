"""Stage configuration for completed GPU and NNO Prow builds."""

import argparse
from datetime import datetime, timedelta, timezone
import json
from pathlib import Path
import re

import requests

from archive_must_gather import PUBLICATION_JOBS, assemble, configuration_path, publication_build, publication_operator
from common import gcs_utils, must_gather, prow_index
from nno_pair_report.collect import REPORT_JOBS, needs_refresh, report_artifact_names


ARTIFACTS = {
    "gpu": must_gather.GPU_CONFIGURATION_PATHS,
    "nno": must_gather.NNO_CONFIGURATION_PATHS,
}
SNOWFLAKE_EPOCH_MS = 1288834974657
LOOKBACK_DAYS = 7


def build_id_at(cutoff):
    return (int(cutoff.timestamp() * 1000) - SNOWFLAKE_EPOCH_MS) << 22


def discover(first_id, *, include_archives=True, include_nno_history=False):
    """Return available build paths and whether any Prow index failed."""
    builds = []
    failed = False
    jobs = set(PUBLICATION_JOBS) if include_archives else set()
    if include_nno_history:
        jobs.update(REPORT_JOBS)
    for job in sorted(jobs):
        start = None if include_nno_history and job in REPORT_JOBS else first_id
        try:
            paths = (prow_index.list_presubmit_builds(job, first_id=start) if job.startswith("pull-")
                     else periodic_builds(f"logs/{job}/", start))
            builds.extend(paths)
        except (requests.RequestException, ValueError, KeyError) as error:
            failed = True
            print(f"::error::Could not read Prow build index for {job} ({type(error).__name__})")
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


def stage_archives(inventory, published, output, *, verified_gpu_builds=()):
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
                        skip_empty=previous is not None, verified_gpu_builds=verified_gpu_builds):
                print(f"{build_id}: {result}, {len(files)} configuration artifact candidates")
        except (requests.RequestException, ValueError, KeyError, OSError) as error:
            failed = True
            print(f"::error::Could not prepare build {build_id} ({type(error).__name__})")
    return failed


def prepare_build(value, published, output):
    build, operator = publication_build(value)
    build_id = build.rsplit("/", 1)[-1]
    if not must_gather.needs_publication(published.get(build_id)):
        print(f"{build_id}: configuration already published")
        return False
    entry = list_build_artifacts(operator, build)
    if entry["finished"] is None:
        raise ValueError("wait for the Prow build to finish before preparing its archive")
    return stage_archives({build: entry}, published, output)


def prepare(published, output, cutoff, *, nno_inventory=None, nno_history=()):
    first_id = build_id_at(cutoff)
    builds, failed = discover(first_id, include_archives=output is not None,
                              include_nno_history=nno_inventory is not None)
    history = {entry["build_path"]: entry for entry in nno_history}
    archives = {}
    seen = set()
    for build in builds:
        _, job, build_id = build.rsplit("/", 2)
        operator = publication_operator(build)
        archive = (output is not None and operator is not None and int(build_id) >= first_id
                   and must_gather.needs_publication(published.get(build_id)))
        report = nno_inventory is not None and job in REPORT_JOBS and needs_refresh(history.get(build), cutoff)
        if build in seen or not (archive or report):
            continue
        seen.add(build)
        try:
            entry = list_build_artifacts(operator or "nno", build, report=report)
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
    parser.add_argument("--index", type=Path, help="Existing published run index")
    parser.add_argument("--output", type=Path, help="Stage archives in this directory")
    parser.add_argument("--lookback-days", type=int, default=LOOKBACK_DAYS)
    parser.add_argument("--github-output", type=Path)
    parser.add_argument("--build", help="Package one allowlisted periodic Prow build by URL or bucket path")
    parser.add_argument("--nno-inventory", type=Path, help="Write the shared NNO dashboard inventory")
    parser.add_argument("--nno-history", type=Path, help="Read existing history for NNO report backfill")
    args = parser.parse_args()
    if args.lookback_days < 1:
        parser.error("--lookback-days must be positive")
    if not args.output and (args.build or not args.nno_inventory):
        parser.error("--output is required when preparing archives")
    published = json.loads(args.index.read_text(encoding="utf-8")) if args.index and args.index.exists() else {}
    if args.build:
        try:
            failed = prepare_build(args.build, published, args.output)
        except ValueError as error:
            parser.error(str(error))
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
