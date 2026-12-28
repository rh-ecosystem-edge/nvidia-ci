"""Discover NNO periodic builds and stage their public YAML pages."""

import argparse
from datetime import datetime, timedelta, timezone
import json
from pathlib import Path, PurePosixPath

import requests

from common import gcs_utils
from operator_run_pages import must_gather, prow_index, run_pages


SNOWFLAKE_EPOCH_MS = 1288834974657


def recent_build_id(now: datetime, days: int) -> int:
    cutoff = now - timedelta(days=days)
    return (int(cutoff.timestamp() * 1000) - SNOWFLAKE_EPOCH_MS) << 22


def is_not_found(error: requests.HTTPError) -> bool:
    return isinstance(error, gcs_utils.GCSFileNotFoundError) or (
        error.response is not None and error.response.status_code == 404
    )


def list_configuration_files(build: str) -> list[str]:
    """List approved YAML artifacts below one Prow build."""
    prefix = f"{build}/"
    names = ",".join(sorted({PurePosixPath(path).name for path in must_gather.NNO_CONFIGURATION_PATHS}))
    params = {
        "prefix": prefix,
        "matchGlob": f"{prefix}**/{{{names}}}",
        "maxResults": "1000",
        "fields": "items(name),nextPageToken",
    }
    files = []
    for page in prow_index.pages(params):
        files.extend(item["name"] for item in page.get("items", []))
    return sorted(
        path for path in (file.removeprefix(prefix) for file in files)
        if must_gather.configuration_path(path) is not None
    )


def prepare_build(build: str, output: Path) -> dict | None:
    """Stage one finished build, or return None when it has no YAML."""
    build = must_gather.parse_build(build)
    try:
        finished = json.loads(gcs_utils.fetch_gcs_file_content(f"{build.path}/finished.json"))
    except requests.HTTPError as error:
        if is_not_found(error):
            return None
        raise

    result = finished["result"]
    if result not in must_gather.ALLOWED_RESULTS:
        raise ValueError(f"unexpected Prow result: {result}")

    yamls = {}
    for source in list_configuration_files(build.path):
        try:
            content = gcs_utils.fetch_gcs_file_content(f"{build.path}/{source}")
        except requests.HTTPError as error:
            if is_not_found(error):
                continue
            raise
        if content.strip():
            filename = must_gather.configuration_filename(source)
            if filename is None:
                raise ValueError(f"unexpected configuration file: {source}")
            if filename in yamls:
                raise ValueError(f"multiple configuration files named {filename}")
            yamls[filename] = content
    if not yamls:
        return None

    run_dir = output / "runs" / "nno" / build.id
    run_dir.mkdir(parents=True, exist_ok=True)
    for filename, content in yamls.items():
        destination = run_dir / filename
        destination.parent.mkdir(parents=True, exist_ok=True)
        destination.write_text(content, encoding="utf-8")

    run = {
        "build_id": build.id,
        "operator": "nno",
        "job": build.job,
        "result": result,
        "prow_url": build.url,
        "files": sorted(yamls),
    }
    (run_dir / "index.html").write_text(run_pages.render_run_page(run, yamls), encoding="utf-8")
    return run


def discover_builds(first_id: int) -> tuple[list[str], bool]:
    builds = []
    failed = False
    for job in must_gather.NNO_PERIODIC_JOBS:
        try:
            builds.extend(prow_index.list_periodic_builds(job, first_id=first_id))
        except (requests.RequestException, ValueError, KeyError) as error:
            failed = True
            print(f"::error::Could not list Prow builds for {job} ({type(error).__name__})")
    return builds, failed


def prepare(builds: list[str], output: Path) -> tuple[dict, bool]:
    runs = {}
    failed = False
    for build in builds:
        try:
            run = prepare_build(build, output)
        except (requests.RequestException, ValueError, KeyError, OSError) as error:
            failed = True
            print(f"::error::Could not prepare {build} ({type(error).__name__})")
            continue
        if run is not None:
            runs[run["build_id"]] = run

    run_pages.write_json(output / "runs/index.json", runs)
    (output / "runs/index.html").write_text(run_pages.render_index_page(runs), encoding="utf-8")
    return runs, failed


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--output", required=True, type=Path)
    parser.add_argument("--github-output", type=Path)
    target = parser.add_mutually_exclusive_group(required=True)
    target.add_argument("--build", help="One NNO periodic Prow build URL or bucket path")
    target.add_argument("--lookback-days", type=int, help="Scheduled discovery window")
    args = parser.parse_args()

    if args.lookback_days is not None and args.lookback_days < 1:
        parser.error("--lookback-days must be positive")

    if args.build:
        builds = [args.build]
        discovery_failed = False
    else:
        first_id = recent_build_id(datetime.now(timezone.utc), args.lookback_days)
        builds, discovery_failed = discover_builds(first_id)

    runs, preparation_failed = prepare(builds, args.output)
    failed = discovery_failed or preparation_failed
    if args.github_output:
        with args.github_output.open("a", encoding="utf-8") as output:
            output.write(f"ready={str(bool(runs)).lower()}\n")
            output.write(f"failed={str(failed).lower()}\n")
    return int(failed and args.github_output is None)


if __name__ == "__main__":
    raise SystemExit(main())
