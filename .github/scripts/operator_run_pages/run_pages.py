"""Build the small HTML pages used to publish operator must-gather YAML."""

import json
from html import escape
from pathlib import Path

from operator_run_pages.must_gather import YAML_LABELS


PAGE_STYLES = """<style>
.run-page{max-width:980px;margin:auto}
.run-nav,.run-actions,.run-header,.run-label{display:flex;align-items:center;flex-wrap:wrap;gap:8px 16px}
.run-nav{font-size:14px;margin-bottom:16px}
.run-page a{color:#00796b;text-underline-offset:2px}
.run-header{justify-content:space-between}
.run-header h1{font-size:inherit;color:inherit;margin:0}
.run-status{padding:2px 8px;border-radius:4px;background:#eceff1;color:#455a64;font-size:13px;font-weight:600;white-space:nowrap}
.run-status.success{background:#d9eee7;color:#176a48}
.run-status.failure{background:#ffebee;color:#b52623}
.run-context{margin:0 0 7px;font-weight:600;overflow-wrap:anywhere}
.run-actions{margin:0 0 22px;font-size:14px}
.run-section{margin-top:22px}
.run-section .section-label{margin:0 0 9px}
.run-file{margin:0;border-top:1px solid #d9dfe1}
.run-file:last-child{border-bottom:1px solid #d9dfe1}
.run-file summary{cursor:pointer;padding:12px 8px;overflow-wrap:anywhere}
.run-file summary:hover{background:#f4f7f7}
.run-label{display:inline-flex;vertical-align:middle;gap:4px 12px;margin-left:6px;width:calc(100% - 1.65em)}
.run-label small{font-size:13px;color:#52636e}
.run-toggle{margin-left:auto;color:#00796b;font-size:13px}
.run-yaml{background:#f4f7f7;border:1px solid #d9dfe1;border-radius:4px;padding:12px;overflow:auto;font:13px/1.5 monospace;tab-size:2;max-height:27rem}
.run-raw{margin:2px 8px 0;font-size:13px}
.run-table-wrap{overflow-x:auto}
.run-table-wrap table{width:100%;margin:0}
.run-table-wrap td{overflow-wrap:anywhere;vertical-align:top}
@media(max-width:600px){.run-page .ocp-version-container{padding:14px}.run-table-wrap table{min-width:470px}}
</style>"""


def page(title: str, content: str, site_root: str) -> str:
    return (
        f'<!doctype html><html lang="en"><meta charset="utf-8">'
        f'<meta name="viewport" content="width=device-width, initial-scale=1">'
        f"<title>{escape(title)}</title>"
        f'<link rel="stylesheet" href="{site_root}styles.css">'
        f"{PAGE_STYLES}<main class='run-page'>{content}</main></html>\n"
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
            f"<details class='run-file'><summary>"
            f"<span class='run-label'><strong>{escape(label)}</strong>"
            f"<small>{escape(component)}</small>"
            f"<span class='run-toggle'>View YAML</span></span></summary>"
            f"<p class='run-raw'><a href='{escape(filename, quote=True)}'>Raw YAML</a></p>"
            f"<pre class='run-yaml'>{escape(content)}</pre></details>"
        )

    content = (
        "<nav class='run-nav' aria-label='Reports'>"
        "<a href='../../../index.html'>← Reports</a><a href='../../'>All runs</a></nav>"
        "<section class='ocp-version-container'>"
        "<header class='ocp-version-header run-header'><h1>Network Operator configuration</h1>"
        f"{status_badge(run['result'])}</header>"
        f"<p class='run-context'>{escape(run['job'])}</p>"
        "<div class='run-actions'>"
        f"<a href='{escape(run['prow_url'], quote=True)}'>Prow build {escape(run['build_id'])}</a>"
        "</div><section aria-labelledby='configuration-title'>"
        "<h2 class='section-label' id='configuration-title'>Must-gather YAML</h2>"
        f"{''.join(sections)}</section></section>"
    )
    return page("Network Operator configuration", content, "../../../")


def render_index_page(runs: dict) -> str:
    rows = []
    for build_id, run in sorted(runs.items(), key=lambda item: int(item[0]), reverse=True):
        rows.append(
            f"<tr><td>NNO</td><td>{escape(run['job'])}</td>"
            f"<td><a href='nno/{escape(build_id)}/'>{escape(build_id)}</a></td>"
            f"<td>{status_badge(run['result'])}</td></tr>"
        )
    content = (
        "<nav class='run-nav' aria-label='Reports'><a href='../index.html'>← Reports</a></nav>"
        "<section class='ocp-version-container'>"
        "<header class='ocp-version-header run-header'><h1>Operator CI runs</h1></header>"
        "<div class='run-table-wrap'><table><thead><tr>"
        "<th scope='col'>Operator</th><th scope='col'>Prow job</th>"
        "<th scope='col'>Build</th><th scope='col'>Result</th>"
        f"</tr></thead><tbody>{''.join(rows)}</tbody></table></div></section>"
    )
    return page("Operator CI runs", content, "../")
