"""Build the small HTML pages used to publish operator must-gather YAML."""

import json
from html import escape
from pathlib import Path

from common.templates import load_template, render_page, render_template
from operator_run_pages import must_gather
from operator_run_pages.must_gather import configuration_label


def status_badge(result: str) -> str:
    label = {"SUCCESS": "Passed", "FAILURE": "Failed", "ABORTED": "Aborted"}.get(result, result)
    style = result.lower() if result in {"SUCCESS", "FAILURE"} else ""
    return f"<span class='run-status {style}'>{escape(label)}</span>"


def write_json(path: Path, data) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(data, indent=2) + "\n", encoding="utf-8")


def load_json(path: Path):
    return json.loads(path.read_text(encoding="utf-8"))


def load_run_index(root: Path) -> dict:
    """Load a run index, treating an absent index as empty."""
    path = root / "runs/index.json"
    runs = load_json(path) if path.is_file() else {}
    if not isinstance(runs, dict):
        raise ValueError("run index must be an object")
    return runs


def write_run_index(root: Path, runs: dict) -> None:
    """Write both machine and human indexes for staged runs."""
    write_json(root / "runs/index.json", runs)
    (root / "runs/index.html").write_text(
        render_index_page(runs), encoding="utf-8"
    )


def write_workflow_outputs(path: Path | None, ready: bool, failed: bool) -> None:
    """Append shared publisher outputs to a GitHub Actions output file."""
    if path is None:
        return
    with path.open("a", encoding="utf-8") as output:
        output.write(f"ready={str(ready).lower()}\n")
        output.write(f"failed={str(failed).lower()}\n")


def render_run_page(run: dict, yamls: dict[str, str]) -> str:
    sections = []
    for filename, content in sorted(yamls.items()):
        label, component = configuration_label(filename, run["operator"])
        sections.append(
            render_template(
                "yaml_section.html",
                {
                    "__LABEL__": escape(label),
                    "__COMPONENT__": escape(component),
                    "__FILENAME__": escape(filename, quote=True),
                    "__YAML__": escape(content),
                },
            )
        )

    title = must_gather.OPERATOR_TITLES[run["operator"]]
    content = render_template(
        "run_page.html",
        {
            "__TITLE__": escape(title),
            "__STATUS_BADGE__": status_badge(run["result"]),
            "__JOB__": escape(run["job"]),
            "__PROW_URL__": escape(run["prow_url"], quote=True),
            "__BUILD_ID__": escape(run["build_id"]),
            "__YAML_SECTIONS__": "".join(sections),
        },
    )
    return render_page(
        title,
        content,
        "../../../",
        load_template("styles.css"),
    )


def render_index_page(runs: dict) -> str:
    rows = []
    for build_id, run in sorted(runs.items(), key=lambda item: int(item[0]), reverse=True):
        rows.append(
            render_template(
                "index_row.html",
                {
                    "__JOB__": escape(run["job"]),
                    "__BUILD_ID__": escape(build_id),
                    "__OPERATOR__": escape(must_gather.OPERATOR_LABELS.get(run["operator"], run["operator"])),
                    "__OPERATOR_PATH__": escape(run["operator"], quote=True),
                    "__STATUS_BADGE__": status_badge(run["result"]),
                },
            )
        )

    content = render_template("runs_index.html", {"__ROWS__": "".join(rows)})
    return render_page("Operator CI runs", content, "../", load_template("styles.css"))
