"""Merge staged operator run pages with the latest GitHub Pages index."""

import argparse
import shutil
import tempfile
from pathlib import Path

from operator_run_pages import must_gather, run_pages


def validate_run(build_id: str, run: dict) -> None:
    if not isinstance(run, dict):
        raise ValueError("run entry must be an object")
    if (
        not isinstance(build_id, str)
        or not build_id.isdigit()
        or run.get("build_id") != build_id
    ):
        raise ValueError("run build ID disagrees with the index key")
    operator = run.get("operator")
    if not isinstance(operator, str) or operator not in must_gather.OPERATORS:
        raise ValueError("run has an unsupported operator")
    if run.get("result") not in must_gather.ALLOWED_RESULTS:
        raise ValueError("run has an unexpected result")
    prow_url = run.get("prow_url")
    job = run.get("job")
    if not isinstance(prow_url, str) or not isinstance(job, str):
        raise ValueError("run has an invalid Prow build")
    build = must_gather.parse_build(prow_url, operator)
    if build.job != job or build.id != build_id:
        raise ValueError("run disagrees with its Prow build")
    files = run.get("files")
    if not isinstance(files, list) or not files:
        raise ValueError("run requires configuration YAML files")
    if any(not isinstance(file, str) for file in files):
        raise ValueError("configuration filenames must be strings")
    if len(files) != len(set(files)) or any(
        not must_gather.is_configuration_filename(file, operator) for file in files
    ):
        raise ValueError("run contains an unexpected configuration file")
    if sorted(files) != files:
        raise ValueError("run files must be sorted")


def copy_run(source: Path, deploy: Path, run: dict) -> None:
    """Copy one run through staging outside the deploy directory."""
    destination = deploy / "runs" / run["operator"] / run["build_id"]
    destination.parent.mkdir(parents=True, exist_ok=True)
    staging = Path(tempfile.mkdtemp(prefix="operator-run-pages-", dir=deploy.parent))
    try:
        staged = staging / destination.name
        shutil.copytree(source, staged)
        staged.replace(destination)
    finally:
        shutil.rmtree(staging, ignore_errors=True)


def publish(candidate: Path, pages: Path, deploy: Path) -> tuple[int, bool]:
    candidate_runs = run_pages.load_run_index(candidate)
    existing_runs = run_pages.load_run_index(pages)

    new_runs = {}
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
            copy_run(source, deploy, run)
            new_runs[build_id] = run
        except (OSError, ValueError) as error:
            failed = True
            print(f"::error::Could not publish run {build_id} ({error})")

    if not new_runs:
        return 0, failed

    merged_runs = {**existing_runs, **new_runs}

    run_pages.write_json(deploy / "runs/index.json", merged_runs)
    (deploy / "runs/index.html").write_text(
        run_pages.render_index_page(merged_runs), encoding="utf-8"
    )
    return len(new_runs), failed


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--candidate", required=True, type=Path)
    parser.add_argument("--pages", required=True, type=Path)
    parser.add_argument("--deploy", required=True, type=Path)
    parser.add_argument("--github-output", type=Path)
    args = parser.parse_args()

    count, failed = publish(args.candidate, args.pages, args.deploy)
    run_pages.write_workflow_outputs(args.github_output, count > 0, failed)
    return int(failed and args.github_output is None)


if __name__ == "__main__":
    raise SystemExit(main())
