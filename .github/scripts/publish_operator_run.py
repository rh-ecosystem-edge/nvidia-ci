"""Build GitHub Pages run views from public must-gather configuration archives."""

import argparse
import json
import re
import shutil
import tarfile
from collections import Counter
from html import escape
from pathlib import Path
from urllib.parse import quote

from archive_must_gather import build_path, configuration_paths
from common import must_gather


STYLES = """<style>
.run-page{max-width:980px;margin:auto}
.run-nav,.run-actions,.run-header,.run-label{display:flex;align-items:center;flex-wrap:wrap;gap:8px 16px}
.run-nav{font-size:14px;margin-bottom:16px}
.run-page a{color:#00796b;text-underline-offset:2px}
.run-page a:focus-visible,.run-page summary:focus-visible{outline:2px solid #00796b;outline-offset:3px}
.run-header{justify-content:space-between}
.run-header h1{font-size:inherit;color:inherit;margin:0}
.run-status{display:inline-block;padding:2px 8px;border-radius:4px;background:#eceff1;color:#455a64;font-size:13px;font-weight:600;white-space:nowrap}
.run-status.success{background:#d9eee7;color:#176a48}
.run-status.failure{background:#ffebee;color:#b52623}
.run-context{margin:0 0 7px;font-weight:600}
.run-meta,.run-context,.run-label small{overflow-wrap:anywhere}
.run-meta,.run-label small{font-size:13px;color:#52636e}
.run-actions{margin:0 0 22px;font-size:14px}
.run-section{margin-top:22px}
.run-section .section-label{margin:0 0 9px}
.run-file{margin:0;border-top:1px solid #d9dfe1}
.run-file:last-child{border-bottom:1px solid #d9dfe1}
.run-file summary{cursor:pointer;padding:12px 8px;overflow-wrap:anywhere}
.run-file summary:hover{background:#f4f7f7}
.run-label{display:inline-flex;vertical-align:middle;gap:4px 12px;margin-left:6px;width:calc(100% - 1.65em)}
.run-toggle{margin-left:auto;color:#00796b;font-size:13px}
.run-file[open] .run-toggle{visibility:hidden}
.run-yaml,.run-command{background:#f4f7f7;border:1px solid #d9dfe1;border-radius:4px;padding:12px;overflow:auto;font:13px/1.5 monospace;tab-size:2}
.run-yaml{max-height:27rem}
.run-raw{margin:2px 8px 0;font-size:13px}
.run-table-wrap{overflow-x:auto}
.run-table-wrap table{width:100%;margin:0}
.run-table-wrap td{overflow-wrap:anywhere;vertical-align:top}
@media(max-width:600px){.run-page .ocp-version-container{padding:14px}.run-table-wrap table{min-width:470px}}
</style>"""
YAML_LABELS = {
    "cluster_policy.yaml": ("ClusterPolicy", "GPU Operator"),
    "nic-cluster-policy.yaml": ("NicClusterPolicy", "Network Operator"),
    "nodefeaturediscovery.yaml": ("NodeFeatureDiscovery", "Node Feature Discovery"),
}


def page(title, content, site_root):
    return (f'<!doctype html><html lang="en"><meta charset="utf-8">'
            f'<meta name="viewport" content="width=device-width, initial-scale=1">'
            f'<title>{escape(title)}</title><link rel="stylesheet" href="{site_root}styles.css">'
            f'{STYLES}<main class="run-page">{content}</main></html>\n')


def status_badge(result):
    label = {"SUCCESS": "Passed", "FAILURE": "Failed", "ABORTED": "Aborted"}.get(result, result)
    style = result.lower() if result in {"SUCCESS", "FAILURE"} else ""
    return f'<span class="run-status {style}">{escape(label)}</span>'


def write_json(path, data):
    path.write_text(json.dumps(data, indent=2) + "\n", encoding="utf-8")


def copy_configuration_yamls(run_dir, archive, files):
    """Copy and render only YAML files named in the publication index."""
    counts = Counter(Path(name).name for name in files)
    rows = []
    with tarfile.open(archive) as bundle:
        for name in files:
            source = bundle.getmember(name)
            if not source.isfile():
                raise ValueError("configuration YAML must be an archive file")
            filename = Path(name).name
            relative = Path(filename) if counts[filename] == 1 else Path("files", name)
            target = run_dir / relative
            target.parent.mkdir(parents=True, exist_ok=True)
            with bundle.extractfile(source) as stream:
                content = stream.read()
            target.write_bytes(content)
            label, component = YAML_LABELS[filename]
            if counts[filename] > 1:
                label += f" ({Path(name).parts[2]})"
            rows.append(
                f'<details class="run-file"><summary><span class="run-label"><strong>{escape(label)}</strong>'
                f'<small>{escape(component)}</small><span class="run-toggle">View YAML</span></span></summary>'
                f'<p class="run-raw"><a href="{quote(relative.as_posix())}">Raw YAML</a></p>'
                f'<pre class="run-yaml">{escape(content.decode("utf-8"))}</pre></details>')
    return "".join(rows)


def write_run_index(runs_dir):
    runs = {}
    for path in sorted(runs_dir.glob("*/*/index.json"), key=lambda path: path.parent.name, reverse=True):
        run = json.loads(path.read_text(encoding="utf-8"))
        build_id = run["build_id"]
        if build_id in runs:
            raise ValueError(f"multiple Pages entries for build {build_id}")
        runs[build_id] = run
    rows = "".join(
        f'<tr><td>{run["operator"].upper()}</td><td>{escape(run["job"])}</td>'
        f'<td><a href="{run["operator"]}/{build_id}/">{build_id}</a></td>'
        f'<td>{status_badge(run["result"])}</td></tr>' for build_id, run in runs.items())
    content = ('<nav class="run-nav" aria-label="Reports"><a href="../index.html">← Reports</a></nav>'
               '<section class="ocp-version-container"><header class="ocp-version-header run-header">'
               '<h1>Operator CI runs</h1></header><div class="run-table-wrap">'
               '<table><thead><tr><th scope="col">Operator</th><th scope="col">Prow job</th>'
               '<th scope="col">Build</th><th scope="col">Result</th></tr></thead>'
               f'<tbody>{rows}</tbody></table></div></section>')
    (runs_dir / "index.html").write_text(page("Operator CI runs", content, "../"), encoding="utf-8")
    write_json(runs_dir / "index.json", runs)


def render_run_page(run, yamls, operator_name):
    job = run["job"]
    target = []
    if ocp := re.search(r"-(\d+\.\d+)-", job):
        target.append(f"OpenShift {ocp[1]}")
    if gpu := re.search(r"-gpu-operator-e2e-(\d+)-(\d+)-x", job):
        target.append(f"GPU Operator {gpu[1]}.{gpu[2]}.x")
    if "-signed" in job:
        target.append("Signed")
    context = (f'<p class="run-context">{" · ".join(target)}</p>' if target else
               f'<p class="run-meta">{escape(job)}</p>')
    title = f"{operator_name} configuration" if run["has_yaml"] else f"{operator_name} run"
    package_link = (f'<p><a href="{escape(run["package_url"])}">Open GitHub Package</a></p>'
                    if "package_url" in run else "")
    archive_action = ""
    archive_section = ""
    if package_ref := run.get("package_ref"):
        archive_action = '<a href="#package">Archive</a>'
        archive_section = ('<section class="run-section" id="package" aria-labelledby="package-title">'
                           '<h2 class="section-label" id="package-title">Archive</h2>'
                           f'{package_link}<pre class="run-command">oras pull {escape(package_ref)}</pre></section>')
    scope = '<p class="run-meta">Lab-specific values may be marked [redacted].</p>' if run.get("configuration") and yamls else ""
    content = (
        '<nav class="run-nav" aria-label="Reports"><a href="../../../index.html">← Reports</a>'
        '<a href="../../">All runs</a></nav>'
        '<section class="ocp-version-container">'
        f'<header class="ocp-version-header run-header"><h1>{title}</h1>{status_badge(run["result"])}</header>'
        f'{context}'
        '<div class="run-actions">'
        f'<a href="{escape(run["prow_url"])}" title="{escape(job)}">Prow build {run["build_id"]}</a>'
        f'{archive_action}</div>'
        '<section aria-labelledby="configuration-title">'
        '<h2 class="section-label" id="configuration-title">Applied configuration</h2>'
        f'{scope}{yamls or "<p>No configuration captured.</p>"}</section>{archive_section}</section>')
    return page(title, content, "../../../")


def stage_run(archive_dir, pages_dir, digest, versions, *, update_index=True):
    if digest is not None and not re.fullmatch(r"sha256:[0-9a-f]{64}", digest):
        raise ValueError("invalid package digest")
    manifest = json.loads((archive_dir / "index.json").read_text(encoding="utf-8"))
    source = build_path(manifest["build_path"])
    files = configuration_paths(manifest["files"])
    if bool(files) != bool(digest):
        raise ValueError("an archive digest is required for runs with configuration files")
    _, job, build_id = source.rsplit("/", 2)
    tag = must_gather.build_tag(build_id)
    operator = "nno" if "-nno-" in job else "gpu"
    runs_dir = pages_dir / "runs"
    run_dir = runs_dir / operator / build_id
    run = {
        "build_id": build_id, "operator": operator, "job": job, "result": manifest["result"],
        "prow_url": must_gather.PROW_URL + source,
    }
    if manifest.get("configuration"):
        run["configuration"] = manifest["configuration"]
    if digest:
        run["package_ref"] = f"{must_gather.PACKAGE_REF}@{digest}"
        version = versions.get(tag, {}) if versions is not None else {}
        if version.get("ref") == run["package_ref"]:
            run["package_url"] = version["url"]
    existing = run_dir / "index.json"
    if existing.exists():
        previous = json.loads(existing.read_text(encoding="utf-8"))
        if previous["prow_url"] != run["prow_url"] or (previous.get("package_ref") and
                                                      previous["package_ref"] != run.get("package_ref")):
            raise ValueError(f"different archive already staged for build {build_id}")
        if versions is None and "package_url" in previous:
            run["package_url"] = previous["package_url"]

    run_dir.mkdir(parents=True, exist_ok=True)
    operator_name = "Network Operator" if operator == "nno" else "GPU Operator"
    yamls = copy_configuration_yamls(run_dir, archive_dir / "must-gather.tar.gz", files) if files else ""
    run["has_yaml"] = bool(yamls)
    (run_dir / "index.html").write_text(render_run_page(run, yamls, operator_name), encoding="utf-8")
    write_json(existing, run)
    if update_index:
        write_run_index(runs_dir)
    return run_dir.relative_to(pages_dir).as_posix() + "/"


def pending_archives(archives, pages):
    """Check prepared archives against the latest Pages checkout under the publish queue."""
    index = pages / "runs/index.json"
    published = json.loads(index.read_text(encoding="utf-8")) if index.exists() else {}
    for path in sorted(archives.glob("build-*/index.json")):
        manifest = json.loads(path.read_text(encoding="utf-8"))
        build_id = build_path(manifest["build_path"]).rsplit("/", 1)[-1]
        if path.parent.name != must_gather.build_tag(build_id):
            raise ValueError(f"archive directory does not match build {build_id}")
        if must_gather.needs_publication(published.get(build_id), has_files=bool(manifest["files"])):
            yield path.parent


def stage_batch(archives, pages, deploy, versions):
    count = 0
    for marker in sorted(archives.glob("build-*/publication-digest")):
        digest = marker.read_text(encoding="utf-8").strip()
        run_path = stage_run(marker.parent, pages, None if digest == "none" else digest, versions, update_index=False)
        shutil.copytree(pages / run_path, deploy / run_path)
        count += 1
    if count:
        write_run_index(pages / "runs")
        for name in ("index.html", "index.json"):
            shutil.copyfile(pages / "runs" / name, deploy / "runs" / name)
    return count


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--archive", required=True, type=Path)
    parser.add_argument("--pages", required=True, type=Path)
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument("--digest")
    mode.add_argument("--deploy", type=Path)
    mode.add_argument("--list-pending", action="store_true")
    parser.add_argument("--package-versions", type=Path)
    args = parser.parse_args()
    versions = None
    if args.package_versions:
        versions = must_gather.package_versions(json.loads(args.package_versions.read_text(encoding="utf-8")))
    if args.list_pending:
        for archive in pending_archives(args.archive, args.pages):
            print(archive)
    elif args.deploy:
        print(stage_batch(args.archive, args.pages, args.deploy, versions))
    else:
        print(stage_run(args.archive, args.pages, args.digest, versions))


if __name__ == "__main__":
    main()
