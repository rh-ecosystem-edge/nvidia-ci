#!/usr/bin/env python3
"""Package apply requests and operator evidence across Prow steps."""

import argparse
import io
import json
import os
from pathlib import Path, PurePosixPath
import re
import tarfile
from tempfile import TemporaryDirectory


STEP_NAME = re.compile(r"[a-z0-9]+(?:-[a-z0-9]+)*\Z")
MANIFEST_DIGEST = re.compile(r"sha256:[0-9a-f]{64}\Z")
SHARED_BUDGET = 768 * 1024  # Leave room under the Secret's 1 MiB limit for subsequent handoffs.
MAX_EXPANDED_BYTES = 32 * 1024 * 1024


def check_step(step):
    if not STEP_NAME.fullmatch(step):
        raise ValueError("invalid Prow step name")
    return step


def handoff_path(shared, step):
    return shared / f"operator-yaml.{check_step(step)}.tar.gz"


def write_json(path, value):
    path.write_text(json.dumps(value, indent=2) + "\n", encoding="utf-8")


def artifact_path(name):
    path = PurePosixPath(name)
    if not path.parts or path.is_absolute() or ".." in path.parts or "\\" in name or path.as_posix() != name:
        raise ValueError("invalid artifact path")
    return path


def indexed_members(snapshots):
    if not isinstance(snapshots, list):
        raise ValueError("invalid step inventory")
    members = {"index.json"}
    for report in snapshots:
        directory = artifact_path(report["path"])
        entries = report["entries"]
        if not isinstance(entries, list):
            raise ValueError("invalid snapshot inventory")
        for entry in entries:
            if "file" in entry:
                filename = artifact_path(entry["file"])
                if len(filename.parts) != 1 or filename.suffix != ".yaml":
                    raise ValueError("invalid snapshot file name")
                members.add((directory / filename).as_posix())
    return members


def step_inventory(artifacts, step):
    root = artifacts / "operator-yaml"
    snapshots = []
    invocations = []
    runs = sorted(root.glob("run-*"), key=lambda path: (path.stat().st_mtime_ns, path.name))
    for run in runs:
        apply_order = []
        installations = []
        for manifest in sorted(run.rglob("snapshot.json")):
            report = json.loads(manifest.read_text(encoding="utf-8"))
            relative = manifest.parent.relative_to(root)
            report["path"] = relative.as_posix()
            snapshots.append(report)
            if report.get("source") == "apply-request":
                apply_order.extend({**indexed_entry(entry, relative), "operation": report["operation"]}
                                   for entry in report["entries"])
            if report.get("chart"):
                installations.append({"chart": report["chart"],
                                      **indexed_entry(report["entries"][0], relative)})
            elif report.get("bundle"):
                installations.append({"bundle": report["bundle"]})
        result = run / "exit-code"
        invocation = {"path": run.name, "name": run.name.removeprefix("run-"), "applyOrder": apply_order}
        if installations:
            invocation["installations"] = installations
        if result.is_file():
            code = int(result.read_text(encoding="utf-8"))
            invocation.update(exitCode=code, status="failed" if code else "passed")
        else:
            invocation["status"] = "incomplete"
        invocations.append(invocation)
    related = [path.name for name in ("nno-resolved-driver.json", "nno-signed-driver-images.json", "nno-step-result-*.json")
               for path in sorted(artifacts.glob(name)) if path.is_file()]
    index = {"schemaVersion": 2, "step": step, "snapshots": snapshots,
             "invocations": invocations, "relatedArtifacts": related}
    if evidence := signed_driver_evidence(artifacts):
        index["driverEvidence"] = evidence
    return index


def indexed_entry(entry, directory):
    if "file" not in entry:
        return entry
    return {**entry, "file": (directory / entry["file"]).as_posix()}


def signed_driver_evidence(artifacts):
    name = "nno-signed-driver-images.json"
    try:
        report = json.loads((artifacts / name).read_text(encoding="utf-8"))
        policy = report["policy_version"]
        workers = report["workers"]
        digests = {value.rsplit("@", 1)[-1] for value in workers.values()}
    except (OSError, UnicodeError, ValueError, TypeError, KeyError, AttributeError):
        return None
    if not isinstance(policy, str) or not MANIFEST_DIGEST.fullmatch(policy):
        return None
    return {"artifact": name, "policyDigest": policy, "workerCount": len(workers),
            "observedDigests": sorted(digest for digest in digests if MANIFEST_DIGEST.fullmatch(digest))}


def pack_handoff(candidate, root, members):
    root = root.resolve()
    with tarfile.open(candidate, "w:gz") as archive:
        for name in sorted(members):
            source = root / name
            if source.is_symlink() or not source.is_file() or root not in source.resolve().parents:
                raise ValueError("snapshot entry does not refer to a regular file")
            archive.add(source, arcname=name)


def publish_handoff(candidate, handoff):
    shared = handoff.parent
    overflow = handoff.with_suffix(".overflow")
    used = sum(path.stat().st_size for path in shared.iterdir() if path.is_file() and path not in (handoff, overflow))
    if used + candidate.stat().st_size > SHARED_BUDGET:
        # An earlier invocation may already have handed off a valid subset.
        existing = handoff.stat().st_size if handoff.is_file() else 0
        if used + existing <= SHARED_BUDGET:
            overflow.touch()
        return False

    candidate.replace(handoff)
    overflow.unlink(missing_ok=True)
    return True


def stage(artifacts, shared, step, *, limit_shared_budget=True):
    handoff = handoff_path(shared, step)
    root = artifacts / "operator-yaml"
    index = step_inventory(artifacts, step)
    if not index["snapshots"] and not index["invocations"]:
        return

    members = indexed_members(index["snapshots"])
    index_path = root / "index.json"
    write_json(index_path, index)
    with TemporaryDirectory(dir=shared.parent, prefix="operator-yaml-") as directory:
        candidate = Path(directory) / "handoff.tar.gz"
        pack_handoff(candidate, root, members)
        if not limit_shared_budget:
            candidate.replace(handoff)
        elif not publish_handoff(candidate, handoff):
            message = "Shared directory budget exceeded. See individual step artifacts."
            write_json(index_path, {**index, "handoffError": message})
            print(f"Operator YAML for {step}: {message}")


def read_handoff(path):
    members = {}
    total = 0
    with tarfile.open(path, "r:gz") as archive:
        for member in archive:
            name = artifact_path(member.name)
            if (not member.isfile() or member.name in members
                    or name.suffix not in {".yaml", ".json"}):
                raise ValueError("invalid archive member")
            total += member.size
            if total > MAX_EXPANDED_BYTES:
                raise ValueError("expanded archive exceeds size limit")
            with archive.extractfile(member) as source:
                members[member.name] = source.read()
    if "index.json" not in members:
        raise ValueError("step archive is missing its index")
    return members


def add_file(archive, name, contents):
    member = tarfile.TarInfo(name)
    member.size = len(contents)
    member.mode = 0o644
    archive.addfile(member, io.BytesIO(contents))


def load_step(shared, step, skipped):
    handoff = handoff_path(shared, step)
    incomplete = handoff.with_suffix(".overflow").is_file()
    if not handoff.is_file():
        if skipped:
            return {"name": step, "status": "skipped", "reason": skipped}, {}
        reason = "shared directory budget exceeded" if incomplete else "no handoff available"
        return {"name": step, "status": "missing", "reason": reason}, {}

    try:
        members = read_handoff(handoff)
        index = json.loads(members["index.json"])
        if index["step"] != step or members.keys() != indexed_members(index["snapshots"]):
            raise ValueError("handoff does not match the step index")
    except (OSError, tarfile.TarError, EOFError, ValueError, KeyError, TypeError):
        return {"name": step, "status": "invalid", "reason": "unreadable handoff"}, {}

    has_yaml = any(name.endswith(".yaml") for name in members)
    entry = {"name": step, "status": "collected" if has_yaml else "empty", "index": f"{step}/index.json"}
    if incomplete:
        entry.update(status="partial" if has_yaml else "empty", reason="shared directory budget exceeded")
    elif not has_yaml:
        entry["reason"] = "handoff contains no YAML snapshots"
    return entry, members


def skipped_steps(shared, steps):
    if (shared / "skip-work-steps").is_file():
        return dict.fromkeys(steps, "workflow skipped test steps")
    if (shared / "skip-nno-precompiled").is_file():
        return {"network-operator-e2e-precompiled": "workflow skipped precompiled driver testing"}
    return {}


def signed_request_artifacts(shared):
    discovery = (shared / "nno-discovery-result.json").is_file()
    step = "nno-discover-signed-target" if discovery else "nno-read-signed-target"
    return [{"step": step, "file": name} for name in ("nno-doca2-signed-request.json", "nno-discovery-result.json")
            if (shared / name).is_file()]


def gather(artifacts, shared, steps):
    summary = {"schemaVersion": 2, "steps": []}
    skipped = skipped_steps(shared, steps)
    if related := signed_request_artifacts(shared):
        summary["relatedArtifacts"] = related
    archive_path = artifacts / "operator-yaml.tar.gz"
    artifacts.mkdir(parents=True, exist_ok=True)
    with TemporaryDirectory(dir=artifacts, prefix=".operator-yaml-") as directory:
        candidate = Path(directory) / archive_path.name
        with tarfile.open(candidate, "w:gz") as archive:
            for step in dict.fromkeys(steps):
                entry, members = load_step(shared, step, skipped.get(step))
                summary["steps"].append(entry)
                for name, data in sorted(members.items()):
                    add_file(archive, f"{step}/{name}", data)

            add_file(archive, "index.json", (json.dumps(summary, indent=2) + "\n").encode("utf-8"))
        candidate.replace(archive_path)
    write_json(artifacts / "operator-yaml-index.json", summary)


def archive_in_step(artifacts, step):
    # A job with one producer can package its snapshots on local disk.
    with TemporaryDirectory() as directory:
        handoff_dir = Path(directory)
        stage(artifacts, handoff_dir, step, limit_shared_budget=False)
        gather(artifacts, handoff_dir, [step])


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("action", choices=("stage", "gather"))
    args = parser.parse_args()
    artifacts = Path(os.environ["ARTIFACT_DIR"])
    if args.action == "stage":
        step = os.environ["OPERATOR_YAML_STEP"]
        if os.environ.get("OPERATOR_YAML_ARCHIVE_IN_STEP") == "true":
            archive_in_step(artifacts, step)
        else:
            stage(artifacts, Path(os.environ["SHARED_DIR"]), step)
    else:
        gather(artifacts, Path(os.environ["SHARED_DIR"]), os.environ["OPERATOR_YAML_STEPS"].split())


if __name__ == "__main__":
    main()
