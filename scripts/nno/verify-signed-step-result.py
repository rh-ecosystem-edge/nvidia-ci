#!/usr/bin/env python3
"""Compare the request with this invocation's existing reports and worker evidence."""

import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile

from signed_images import (command, compact_ofed_re, config_digest, digest, digest_re, error_message, image_info, metadata,
                           nno_channel, nno_version_matches, read_worker_image_ids, runtime_digests, strip_installer_suffix)


RESOLVED_DRIVER = "nno-resolved-driver.json"


def selected_image(shared, request):
    path = shared / "nno-discovery-result.json"
    if not path.exists():
        path = shared / RESOLVED_DRIVER
        if not path.exists():
            return None
    result = json.loads(path.read_text())
    pair = request["pairs"][0]
    selected = result["selected"]
    if result["outcome"] != "selected" or not selected:
        raise ValueError("discovery did not select an image")
    if (result["job_name"], str(result["build_id"])) != (os.environ.get("JOB_NAME", "local"), os.environ.get("BUILD_ID", "local")):
        raise ValueError("selection belongs to another invocation")
    driver = pair["driver_requested"]
    tagged = metadata(driver["image"])
    if pair["openshift_version"] != selected["release"]["installer_version"] or any(
            driver.get(field, tagged[field]) != selected[field] for field in ("image", "kernel", "architecture")):
        raise ValueError("selection does not match the normalized request")
    return selected


def resolve_compact_driver(shared, pair):
    tagged = metadata(pair["driver_requested"]["image"])
    with tempfile.TemporaryDirectory(prefix="nno-driver-auth-") as directory:
        # The preceding CI step has already merged the staging credential into this secret.
        command(["oc", "extract", "secret/pull-secret", "-n", "openshift-config",
                 "--keys=.dockerconfigjson", "--to=" + directory])
        auth = Path(directory) / ".dockerconfigjson"
        info = image_info(tagged["image"], tagged["architecture"], auth)
        pull_spec = tagged["repository"] + "@" + info["manifest_digest"]
        selected = dict(tagged, **info, config_digest=config_digest(pull_spec, auth),
                        release={"installer_version": pair["openshift_version"]})
    result = dict(outcome="selected", job_name=os.environ.get("JOB_NAME", "local"),
                  build_id=os.environ.get("BUILD_ID", "local"), selected=selected)
    encoded_result = json.dumps(result, indent=2, sort_keys=True) + "\n"
    artifacts = Path(os.environ["ARTIFACT_DIR"])
    artifacts.mkdir(parents=True, exist_ok=True)
    (artifacts / RESOLVED_DRIVER).write_text(encoded_result)
    (shared / RESOLVED_DRIVER).write_text(encoded_result)
    return selected


def image_digest(image_id, selected=None):
    if not isinstance(image_id, str):
        raise ValueError("result is missing running driver digest evidence")
    if re.fullmatch(r"[a-f0-9]{64}", image_id):
        # A bare runtime ID is config evidence only after checking trusted registry
        # metadata. Never interpret manifest/index bytes as a bare config ID.
        config = (selected or {}).get("config_digest")
        if not config:
            raise ValueError("bare runtime imageID requires trusted selected-image SHA-256 config metadata; "
                             "manual requests without it cannot verify bare IDs")
        if digest(config).removeprefix("sha256:") != image_id:
            raise ValueError("bare runtime imageID does not match the selected image config digest")
        return config
    qualified = image_id.rsplit("@", 1)[-1]
    if digest_re.fullmatch(qualified) is None:
        raise ValueError("result is missing running driver digest evidence")
    return qualified


def checked_reports(directory, step, attempt, image, channel):
    reports = [json.loads(path.read_text()) for path in directory.glob("nno-step-result-*.json")]
    reports = [report for report in reports if report.get("step") == step and report.get("attempt") == attempt]
    if not reports:
        raise ValueError(f"no result for signed step {step}, attempt {attempt}")
    required = ["requested_driver_policy", "requested_driver_running",
                "rdma_gpudirect" if step.endswith("gpudirect") else "nic_cluster_policy_ready"]
    for report in reports:
        if report.get("status") != "passed" or any(report.get("checks", {}).get(check) != "passed" for check in required):
            raise ValueError(f"signed step {step} did not pass all required driver/test checks")
        if not nno_version_matches(channel, report.get("nno_csv_version")):
            raise ValueError(f"installed NNO CSV {report.get('nno_csv_version')!r} does not match requested channel {channel}")
        if (report.get("precompiled_selection") or {}).get("pull_spec") != image:
            raise ValueError("result does not prove the requested exact OCP version and image")
    return reports


def verify_reports(artifact_dir, step, attempt, pair, selected):
    driver = pair["driver_requested"]
    tagged = metadata(driver["image"])
    # Installer packaging is absent from ClusterVersion; retain release prereleases.
    requested_version = strip_installer_suffix(pair["openshift_version"])
    reports = checked_reports(artifact_dir, step, attempt, driver["image"], nno_channel(tagged))
    report_digests = set()
    for report in reports:
        selection = report["precompiled_selection"]
        if report.get("ocp_version") != requested_version:
            raise ValueError("result does not prove the requested exact OCP version and image")
        for requested, observed in [("kernel", "kernel_version"), ("architecture", "architecture")]:
            if selection.get(observed) != tagged[requested] or driver.get(requested, selection[observed]) != selection[observed]:
                raise ValueError(f"result is missing or mismatches requested {requested}")
        report_digests.add(image_digest((report.get("configured_ofed_driver") or {}).get("image_id", ""), selected))
    return report_digests


def verify(artifact_dir, step, attempt, request, workers, selected=None):
    artifact_dir = Path(artifact_dir)
    pair = request["pairs"][0]
    driver = pair["driver_requested"]
    report_digests = verify_reports(artifact_dir, step, attempt, pair, selected)
    worker_ids = read_worker_image_ids(artifact_dir, step, attempt, driver["image"], workers)
    worker_digests = {image_digest(image_id, selected) for image_id in worker_ids}
    if "digest" in driver and worker_digests != {driver["digest"]}:
        raise ValueError("running driver digest does not match the requested runtime digest")
    if len(worker_digests) != 1 or report_digests != worker_digests:
        raise ValueError("reports and both workers must agree on the running driver digest")
    if selected and not worker_digests <= runtime_digests(selected):
        raise ValueError("worker runtime digest does not match the selected manifest/config/index")
    return worker_digests


def verify_prepared(directory, step, attempt, image, workers):
    reports = checked_reports(directory, step, attempt, image, nno_channel(metadata(image)))
    observed = read_worker_image_ids(directory, step, attempt, image, workers)
    # Match the runtime ID from the daily handoff without interpreting a bare ID as a digest.
    reported_ids = {(report.get("configured_ofed_driver") or {}).get("image_id") for report in reports}
    worker_ids = set(observed)
    if len(worker_ids) != 1 or worker_ids != reported_ids or not all(
            isinstance(image_id, str) and image_id.strip() for image_id in worker_ids):
        raise ValueError("reports and both workers must agree on the running driver image ID")
    return worker_ids.pop()


def verify_from_env(args):
    if args and args not in (["--preflight", "deploy"], ["--preflight", "gpudirect"]):
        raise ValueError("expected --preflight deploy|gpudirect or no arguments")

    shared = Path(os.environ["SHARED_DIR"])
    prepared = os.environ.get("NNO_USE_PREPARED_OFED") == "true"
    if prepared:
        image = (shared / "nno-precompiled-pullspec").read_text().strip()
        if os.environ["NVIDIANETWORK_OFED_DRIVER_PULLSPEC"] != image:
            raise ValueError("runner image does not match the prepared OFED handoff")
        if args:
            print(nno_channel(metadata(image)))
            return
    else:
        request = json.loads((shared / "nno-doca2-signed-request.json").read_text())
        pair = request["pairs"][0]
        image = pair["driver_requested"]["image"]
        tagged = metadata(image)
        channel = nno_channel(tagged)
        if ((shared / "dpf-openshift-version").read_text().strip() != pair["openshift_version"] or
                (shared / "ofed-pullspec").read_text().strip() != image):
            raise ValueError("shared handoff does not match the normalized request")
        selected = selected_image(shared, request)
        if args:
            if compact_ofed_re.fullmatch(tagged["version"]):
                if selected is None:
                    if args[1] != "deploy":
                        raise ValueError("the deploy step must resolve the compact driver tag before GPUDirect")
                    selected = resolve_compact_driver(shared, pair)
                print(channel, digest(selected["manifest_digest"]), digest(selected["config_digest"]))
            else:
                print(channel)
            return
        if os.environ.get("NVIDIANETWORK_SUBSCRIPTION_CHANNEL") != channel:
            raise ValueError("NNO subscription channel does not match the staging driver release")

    directory = Path(os.environ["ARTIFACT_DIR"])
    attempt = os.environ["NNO_STEP_ATTEMPT"]
    workers = [os.environ["NVIDIANETWORK_RDMA_CLIENT_HOSTNAME"], os.environ["NVIDIANETWORK_RDMA_SERVER_HOSTNAME"]]
    step = os.environ["NNO_STEP_NAME"]
    if prepared:
        image_id = verify_prepared(directory, step, attempt, image, workers)
        handoff = shared / "nno-precompiled-deployed.json"
        deployed = {"attempt": attempt, "pull_spec": image, "image_id": image_id}
        if step.endswith("-deploy"):
            handoff.write_text(json.dumps(deployed) + "\n")
        elif json.loads(handoff.read_text()) != deployed:
            raise ValueError("GPUDirect did not use the OFED image ID verified at deployment for this attempt")
    else:
        verify(directory, step, attempt, request, workers, selected)
    print("Signed DOCA2 step has passing driver evidence on both RDMA workers and test results")


if __name__ == "__main__":
    try:
        verify_from_env(sys.argv[1:])
    except (KeyError, IndexError, TypeError, OSError, ValueError, subprocess.SubprocessError) as error:
        print(f"signed DOCA2 result error: {error_message(error)}", file=sys.stderr)
        sys.exit(1)
