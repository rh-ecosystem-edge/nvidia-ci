"""Build the small HTML pages used to publish operator must-gather YAML."""

import json
from html import escape
from pathlib import Path

from common.templates import load_template
from operator_run_pages.must_gather import YAML_LABELS


def render_template(name: str, replacements: dict[str, str]) -> str:
    rendered = load_template(name)
    for placeholder, value in replacements.items():
        rendered = rendered.replace(placeholder, value)
    return rendered


def page(title: str, content: str, site_root: str) -> str:
    return render_template(
        "page.html",
        {
            "__TITLE__": escape(title),
            "__SITE_ROOT__": escape(site_root, quote=True),
            "__STYLES__": load_template("styles.css"),
            "__CONTENT__": content,
        },
    )


def status_badge(result: str) -> str:
    label = {"SUCCESS": "Passed", "FAILURE": "Failed", "ABORTED": "Aborted"}.get(result, result)
    style = result.lower() if result in {"SUCCESS", "FAILURE"} else ""
    return f"<span class='run-status {style}'>{escape(label)}</span>"


def write_json(path: Path, data) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(data, indent=2) + "\n", encoding="utf-8")


def load_json(path: Path):
    return json.loads(path.read_text(encoding="utf-8"))


def render_run_page(run: dict, yamls: dict[str, str]) -> str:
    sections = []
    for filename, content in sorted(yamls.items()):
        label, component = YAML_LABELS[filename]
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

    content = render_template(
        "run_page.html",
        {
            "__STATUS_BADGE__": status_badge(run["result"]),
            "__JOB__": escape(run["job"]),
            "__PROW_URL__": escape(run["prow_url"], quote=True),
            "__BUILD_ID__": escape(run["build_id"]),
            "__YAML_SECTIONS__": "".join(sections),
        },
    )
    return page("Network Operator configuration", content, "../../../")


def render_index_page(runs: dict) -> str:
    rows = []
    for build_id, run in sorted(runs.items(), key=lambda item: int(item[0]), reverse=True):
        rows.append(
            render_template(
                "index_row.html",
                {
                    "__JOB__": escape(run["job"]),
                    "__BUILD_ID__": escape(build_id),
                    "__STATUS_BADGE__": status_badge(run["result"]),
                },
            )
        )

    content = render_template("runs_index.html", {"__ROWS__": "".join(rows)})
    return page("Operator CI runs", content, "../")
