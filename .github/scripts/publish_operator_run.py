"""Build GitHub Pages run views from Prow must-gather configuration archives."""

import argparse
import json
import re
import subprocess
import tarfile
from collections import Counter
from html import escape
from pathlib import Path
from string import Template
from tempfile import TemporaryDirectory
from urllib.parse import quote

from archive_must_gather import configuration_paths, publication_build
from common import must_gather
from common.templates import load_template


YAML_LABELS = {
    "cluster_policy.yaml": ("ClusterPolicy", "GPU Operator"),
    "nic-cluster-policy.yaml": ("NicClusterPolicy", "Network Operator"),
    "nodefeaturediscovery.yaml": ("NodeFeatureDiscovery", "Node Feature Discovery"),
}


def page(title, content, site_root):
    return Template(load_template("operator_run_layout.html")).substitute(
        title=escape(title), site_root=site_root, content=content,
    )


def status_badge(result):
    label = {"SUCCESS": "Passed", "FAILURE": "Failed", "ABORTED": "Aborted"}.get(result, result)
    style = result.lower() if result in {"SUCCESS", "FAILURE"} else ""
    return f'<span class="run-status {style}">{escape(label)}</span>'


def write_json(path, data):
    path.write_text(json.dumps(data, indent=2) + "\n", encoding="utf-8")


def render_configuration_file(template, label, component, relative_path, yaml_text):
    return template.substitute(
        label=escape(label),
        component=escape(component),
        raw_url=quote(relative_path.as_posix()),
        yaml_text=escape(yaml_text),
    )


def copy_configuration_yamls(run_dir, archive, files):
    """Copy and render only YAML files named in the publication index."""
    template = Template(load_template("operator_run_file.html"))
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
            rows.append(render_configuration_file(template, label, component, relative, content.decode("utf-8")))
    return "".join(rows)


def write_run_index(runs_dir, published=None):
    runs = {}
    for path in runs_dir.glob("*/*/index.json"):
        run = json.loads(path.read_text(encoding="utf-8"))
        build_id = run["build_id"]
        if build_id in runs:
            raise ValueError(f"multiple Pages entries for build {build_id}")
        runs[build_id] = run
    runs = dict(sorted({**(published or {}), **runs}.items(), reverse=True))
    rows = "".join(
        f'<tr><td>{run["operator"].upper()}</td><td>{escape(run["job"])}</td>'
        f'<td><a href="{run["operator"]}/{build_id}/">{build_id}</a></td>'
        f'<td>{status_badge(run["result"])}</td></tr>' for build_id, run in runs.items())
    content = Template(load_template("operator_runs_index.html")).substitute(rows=rows)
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
    title = f"{operator_name} configuration" if run["has_yaml"] else f"{operator_name} run"
    archive_action = ""
    archive_section = ""
    if run.get("package_public"):
        package_url = run.get("package_url")
        package_link = f'<p><a href="{escape(package_url)}">Open GitHub Package</a></p>' if package_url else ""
        archive_action = '<a href="#package">Archive</a>'
        archive_section = ('<section class="run-section" id="package" aria-labelledby="package-title">'
                           '<h2 class="section-label" id="package-title">Archive</h2>'
                           f'{package_link}'
                           f'<pre class="run-command">oras pull {escape(run["package_ref"])}</pre></section>')
    configuration = ('<p class="run-meta">YAML files available at first archive publication.</p>' + yamls
                     if yamls else "<p>No configuration captured.</p>")
    content = Template(load_template("operator_run.html")).substitute(
        title=escape(title),
        status=status_badge(run["result"]),
        context_class="run-context" if target else "run-meta",
        context=" · ".join(target) if target else escape(job),
        prow_url=escape(run["prow_url"]),
        job=escape(job),
        build_id=run["build_id"],
        archive_action=archive_action,
        archive_section=archive_section,
        configuration=configuration,
    )
    return page(title, content, "../../../")


def stage_run(archive_dir, pages_dir, digest, versions, *, update_index=True, published_pages=None,
              verified_gpu_builds=(), package_private=False):
    if digest is not None and not re.fullmatch(r"sha256:[0-9a-f]{64}", digest):
        raise ValueError("invalid package digest")
    manifest = json.loads((archive_dir / "index.json").read_text(encoding="utf-8"))
    source, operator = publication_build(manifest["build_path"], verified_gpu_builds)
    files = configuration_paths(manifest["files"])
    if bool(files) != bool(digest):
        raise ValueError("an archive digest is required for runs with configuration files")
    _, job, build_id = source.rsplit("/", 2)
    tag = must_gather.build_tag(build_id)
    runs_dir = pages_dir / "runs"
    run_dir = runs_dir / operator / build_id
    run = {
        "build_id": build_id, "operator": operator, "job": job, "result": manifest["result"],
        "prow_url": must_gather.PROW_URL + source,
    }
    if digest:
        run["package_ref"] = f"{must_gather.PACKAGE_REF}@{digest}"
        if package_private:
            run["package_public"] = False
        elif versions is not None:
            run["package_public"] = True
            version = versions.get(tag, {})
            if version.get("ref") == run["package_ref"]:
                run["package_url"] = version["url"]
    existing = run_dir / "index.json"
    baseline = (published_pages / existing.relative_to(pages_dir)) if published_pages is not None else existing
    if baseline.exists():
        previous = json.loads(baseline.read_text(encoding="utf-8"))
        if previous["prow_url"] != run["prow_url"] or (previous.get("package_ref") and
                                                      previous["package_ref"] != run.get("package_ref")):
            raise ValueError(f"different archive already staged for build {build_id}")

    run_dir.mkdir(parents=True, exist_ok=True)
    operator_name = "Network Operator" if operator == "nno" else "GPU Operator"
    yamls = copy_configuration_yamls(run_dir, archive_dir / "must-gather.tar.gz", files) if files else ""
    run["has_yaml"] = bool(yamls)
    (run_dir / "index.html").write_text(render_run_page(run, yamls, operator_name), encoding="utf-8")
    write_json(existing, run)
    if update_index:
        write_run_index(runs_dir)
    return run_dir.relative_to(pages_dir).as_posix() + "/"


def read_run_index(pages):
    index = pages / "runs/index.json"
    return json.loads(index.read_text(encoding="utf-8")) if index.exists() else {}


def unresolved_package_runs(published):
    return [run for run in published.values()
            if run.get("package_ref") and run.get("package_public") is None and not run.get("package_url")]


def pending_archives(archives, pages, verified_gpu_builds=()):
    """Check prepared archives against the latest Pages checkout under the publish queue."""
    published = read_run_index(pages)
    for path in sorted(archives.glob("build-*/index.json")):
        manifest = json.loads(path.read_text(encoding="utf-8"))
        source, _ = publication_build(manifest["build_path"], verified_gpu_builds)
        build_id = source.rsplit("/", 1)[-1]
        if path.parent.name != must_gather.build_tag(build_id):
            raise ValueError(f"archive directory does not match build {build_id}")
        if must_gather.needs_publication(published.get(build_id), has_files=bool(manifest["files"])):
            yield path.parent


def move_run(staging, deploy, run_path):
    destination = deploy / run_path
    destination.parent.mkdir(parents=True, exist_ok=True)
    (staging / run_path).rename(destination)


def refresh_package_visibility(run, pages, deploy, versions, package_private):
    source = run["prow_url"].removeprefix(must_gather.PROW_URL)
    _, operator = publication_build(source, {source})
    build_id = source.rsplit("/", 1)[-1]
    if run["build_id"] != build_id or run["operator"] != operator:
        raise ValueError("published run path does not match its Prow build")

    run_path = Path("runs", operator, build_id)
    with TemporaryDirectory(dir=deploy) as workspace:
        staging = Path(workspace)
        if package_private:
            run_dir = staging / run_path
            run_dir.mkdir(parents=True)
            write_json(run_dir / "index.json", {**run, "package_public": False})
        else:
            ref = run["package_ref"]
            repository, _, digest = ref.partition("@")
            if repository != must_gather.PACKAGE_REF or not re.fullmatch(r"sha256:[0-9a-f]{64}", digest):
                raise ValueError("invalid published archive reference")
            archive = staging / "archive"
            subprocess.run(["oras", "pull", ref, "--output", str(archive)], check=True)
            manifest = json.loads((archive / "index.json").read_text(encoding="utf-8"))
            if manifest["build_path"] != source:
                raise ValueError("published archive does not match its Prow build")
            stage_run(archive, staging, digest, versions, update_index=False,
                      published_pages=pages, verified_gpu_builds={source})
        move_run(staging, deploy, run_path)


def stage_batch(archives, pages, deploy, versions, verified_gpu_builds=(), *, package_private=False):
    count = 0
    failed = False
    deploy.mkdir(parents=True, exist_ok=True)
    for marker in sorted(archives.glob("build-*/publication-digest")):
        try:
            digest = marker.read_text(encoding="utf-8").strip()
            with TemporaryDirectory(dir=deploy) as workspace:
                staging = Path(workspace)
                run_path = stage_run(marker.parent, staging, None if digest == "none" else digest, versions,
                                     update_index=False, published_pages=pages, verified_gpu_builds=verified_gpu_builds,
                                     package_private=package_private)
                move_run(staging, deploy, run_path)
                count += 1
        except (OSError, ValueError, KeyError, tarfile.TarError) as error:
            failed = True
            print(f"::error::Could not stage run page for {marker.parent.name} ({type(error).__name__})")
    published = read_run_index(pages)
    if versions is not None or package_private:
        for run in unresolved_package_runs(published):
            try:
                refresh_package_visibility(run, pages, deploy, versions, package_private)
                count += 1
            except (OSError, ValueError, KeyError, tarfile.TarError, subprocess.CalledProcessError) as error:
                failed = True
                print(f"::error::Could not refresh package visibility for build {run['build_id']} ({type(error).__name__})")
    if count:
        write_run_index(deploy / "runs", published)
    return count, failed


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--archive", required=True, type=Path)
    parser.add_argument("--pages", required=True, type=Path)
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument("--digest")
    mode.add_argument("--deploy", type=Path)
    mode.add_argument("--list-pending", action="store_true")
    mode.add_argument("--list-unresolved-packages", action="store_true")
    visibility = parser.add_mutually_exclusive_group()
    visibility.add_argument("--package-versions", type=Path, help="Confirmed public package versions, possibly empty")
    visibility.add_argument("--package-private", action="store_true", help="The package is confirmed non-public")
    parser.add_argument("--verified-gpu-builds", type=Path, help="GPU builds verified by the publication job")
    parser.add_argument("--github-output", type=Path, help="Write batch staging results")
    args = parser.parse_args()
    versions = None
    if args.package_versions:
        versions = must_gather.package_versions(json.loads(args.package_versions.read_text(encoding="utf-8")))
    verified = set(json.loads(args.verified_gpu_builds.read_text(encoding="utf-8"))) if args.verified_gpu_builds else set()
    if args.list_pending:
        for archive in pending_archives(args.archive, args.pages, verified):
            print(archive)
    elif args.list_unresolved_packages:
        for run in unresolved_package_runs(read_run_index(args.pages)):
            print(run["build_id"])
    elif args.deploy:
        count, failed = stage_batch(args.archive, args.pages, args.deploy, versions, verified,
                                    package_private=args.package_private)
        print(count)
        if args.github_output:
            with args.github_output.open("a", encoding="utf-8") as output:
                output.write(f"ready={str(count > 0).lower()}\nfailed={str(failed).lower()}\n")
        return int(failed and args.github_output is None)
    else:
        print(stage_run(args.archive, args.pages, args.digest, versions, verified_gpu_builds=verified,
                        package_private=args.package_private))


if __name__ == "__main__":
    raise SystemExit(main())
