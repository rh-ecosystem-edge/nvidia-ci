"""Merge staged operator run pages with the latest GitHub Pages index."""

import argparse
import shutil
import tempfile
from pathlib import Path

from operator_run_pages import must_gather, run_pages


def validate_run(build_id: str, run: dict) -> None:
    if not isinstance(run, dict):
        raise ValueError("run entry must be an object")
    if not build_id.isdigit() or run.get("build_id") != build_id:
        raise ValueError("run build ID disagrees with the index key")
    if run.get("operator") != "nno":
        raise ValueError("only NNO runs can be published")
    if run.get("job") not in must_gather.NNO_PERIODIC_JOBS:
        raise ValueError("run is not from an allowed NNO periodic job")
    if run.get("result") not in must_gather.ALLOWED_RESULTS:
        raise ValueError("run has an unexpected result")
    if not str(run.get("prow_url", "")).startswith(must_gather.PROW_URL):
        raise ValueError("run has an invalid Prow URL")
    files = run.get("files")
    if not isinstance(files, list) or not files:
        raise ValueError("run requires configuration YAML files")
    if len(files) != len(set(files)) or any(file not in must_gather.YAML_LABELS for file in files):
        raise ValueError("run contains an unexpected configuration file")
    if sorted(files) != files:
        raise ValueError("run files must be sorted")


def copy_run(source: Path, deploy: Path, run: dict) -> None:
    """Copy one run through staging outside the deploy directory."""
    destination = deploy / "runs" / run["operator"] / run["build_id"]
    destination.parent.mkdir(parents=True, exist_ok=True)
    staging = Path(
        tempfile.mkdtemp(
            prefix=f"operator-run-pages-{run['build_id']}-",
            dir=deploy.parent,
        )
    )
    try:
        staged = staging / destination.relative_to(deploy)
        staged.parent.mkdir(parents=True)
        shutil.copytree(source, staged)
        staged.replace(destination)
    finally:
        shutil.rmtree(staging, ignore_errors=True)


def publish(candidate: Path, pages: Path, deploy: Path) -> tuple[int, bool]:
    candidate_runs = run_pages.load_json(candidate / "runs/index.json")
    if not isinstance(candidate_runs, dict):
        raise ValueError("candidate run index must be an object")
    existing_runs = run_pages.load_json(pages / "runs/index.json") if (pages / "runs/index.json").exists() else {}
    if not isinstance(existing_runs, dict):
        raise ValueError("published run index must be an object")

    valid_runs = {}
    failed = False
    for build_id, run in candidate_runs.items():
        if build_id in existing_runs:
            continue
        try:
            validate_run(build_id, run)
            source = candidate / "runs" / run["operator"] / build_id
            if not (source / "index.html").is_file():
                raise ValueError("run page is missing")
            for filename in run["files"]:
                if not (source / filename).is_file():
                    raise ValueError(f"configuration file is missing: {filename}")
            valid_runs[build_id] = run
        except (ValueError, OSError) as error:
            failed = True
            print(f"::error::Could not publish run {build_id} ({error})")

    if not valid_runs:
        return 0, failed

    copied_runs = {}
    for build_id, run in valid_runs.items():
        source = candidate / "runs" / run["operator"] / build_id
        try:
            copy_run(source, deploy, run)
            copied_runs[build_id] = run
        except (OSError, ValueError) as error:
            failed = True
            print(f"::error::Could not copy run {build_id} ({error})")

    if not copied_runs:
        return 0, failed

    merged_runs = {**existing_runs, **copied_runs}

    run_pages.write_json(deploy / "runs/index.json", merged_runs)
    (deploy / "runs/index.html").write_text(
        run_pages.render_index_page(merged_runs), encoding="utf-8"
    )
    return len(copied_runs), failed


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--candidate", required=True, type=Path)
    parser.add_argument("--pages", required=True, type=Path)
    parser.add_argument("--deploy", required=True, type=Path)
    parser.add_argument("--github-output", type=Path)
    args = parser.parse_args()

    count, failed = publish(args.candidate, args.pages, args.deploy)
    if args.github_output:
        with args.github_output.open("a", encoding="utf-8") as output:
            output.write(f"ready={str(count > 0).lower()}\n")
            output.write(f"failed={str(failed).lower()}\n")
    return int(failed and args.github_output is None)


if __name__ == "__main__":
    raise SystemExit(main())
