#!/usr/bin/env python3
"""Compare the request with this invocation's existing reports and worker evidence."""

import json
import os
from pathlib import Path
import re
import sys

from signed_images import digest, error_message, metadata, nno_channel, nno_version_matches, runtime_digests, strip_installer_suffix


def selected_image(shared, request):
    path = shared / "nno-discovery-result.json"
    if not path.exists():
        return None
    result = json.loads(path.read_text())
    pair = request["pairs"][0]
    selected = result["selected"]
    if result["outcome"] != "selected" or not selected:
        raise ValueError("discovery did not select an image")
    if (result["job_name"], str(result["build_id"])) != (os.environ.get("JOB_NAME", "local"), os.environ.get("BUILD_ID", "local")):
        raise ValueError("selection belongs to another invocation")
    if pair["openshift_version"] != selected["release"]["installer_version"] or any(
            pair["driver_requested"].get(field) != selected[field] for field in ("image", "kernel", "architecture")):
        raise ValueError("selection does not match the normalized request")
    return selected


def image_digest(image_id, selected=None):
    if not isinstance(image_id, str):
        raise ValueError("result is missing running driver digest evidence")
    if re.fullmatch(r"[a-f0-9]{64}", image_id):
        # A bare runtime ID is config evidence only after checking trusted discovery
        # metadata. Never interpret manifest/index bytes as a bare config ID.
        config = (selected or {}).get("config_digest")
        if not config:
            raise ValueError("bare runtime imageID requires trusted selected-image SHA-256 config metadata; "
                             "use the discovery handoff (manual requests without it cannot verify bare IDs)")
        if digest(config).removeprefix("sha256:") != image_id:
            raise ValueError("bare runtime imageID does not match the selected image config digest")
        return config
    qualified = image_id.rsplit("@", 1)[-1]
    if re.fullmatch(r"sha256:[a-f0-9]{64}", qualified) is None:
        raise ValueError("result is missing running driver digest evidence")
    return qualified


def check_reports(reports, step, attempt, image, required):
    reports = [report for report in reports if report.get("step") == step and report.get("attempt") == attempt]
    if not reports:
        raise ValueError(f"no result for signed step {step}, attempt {attempt}")
    channel = nno_channel(image)
    for report in reports:
        if report.get("status") != "passed" or any(report.get("checks", {}).get(check) != "passed" for check in required):
            raise ValueError(f"signed step {step} did not pass all required driver/test checks")
        if not nno_version_matches(channel, report.get("nno_csv_version")):
            raise ValueError(f"installed NNO CSV {report.get('nno_csv_version')!r} does not match requested channel {channel}")
        if (report.get("precompiled_selection") or {}).get("pull_spec") != image:
            raise ValueError(f"signed step {step} did not use the selected OFED image")
    return reports


def worker_images(directory, step, attempt, image, workers):
    evidence = json.loads((directory / "nno-signed-driver-images.json").read_text())
    if (evidence.get("step"), evidence.get("attempt"), evidence.get("pull_spec")) != (step, attempt, image):
        raise ValueError("worker image evidence does not belong to this signed invocation")
    observed = evidence.get("workers") or {}
    if len(workers) != 2 or len(set(workers)) != 2 or not all(workers) or set(observed) != set(workers):
        raise ValueError("driver evidence must cover both configured RDMA workers")
    return observed


def check_stage(directory, step, attempt, image, workers):
    reports = [json.loads(path.read_text()) for path in directory.glob("nno-step-result-*.json")]
    required = ["requested_driver_policy", "requested_driver_running",
                "rdma_gpudirect" if step.endswith("gpudirect") else "nic_cluster_policy_ready"]
    return (check_reports(reports, step, attempt, image, required),
            worker_images(directory, step, attempt, image, workers))


def verify(artifact_dir, step, attempt, request, workers, selected=None):
    pair = request["pairs"][0]
    driver = pair["driver_requested"]
    tagged = metadata(driver["image"])
    # Installer packaging is absent from ClusterVersion; retain release prereleases.
    requested_version = strip_installer_suffix(pair["openshift_version"])
    reports, observed_workers = check_stage(Path(artifact_dir), step, attempt, driver["image"], workers)
    for report in reports:
        selection = report.get("precompiled_selection") or {}
        if report.get("ocp_version") != requested_version:
            raise ValueError("result does not prove the requested exact OCP version and image")
        for requested, observed in [("kernel", "kernel_version"), ("architecture", "architecture")]:
            if selection.get(observed) != tagged[requested] or driver.get(requested, selection[observed]) != selection[observed]:
                raise ValueError(f"result is missing or mismatches requested {requested}")
        image_digest((report.get("configured_ofed_driver") or {}).get("image_id", ""), selected)

    for image_id in observed_workers.values():
        digest = image_digest(image_id, selected)
        # This assertion refers to the worker's runtime digest, not an OCI index digest.
        if driver.get("digest", digest) != digest:
            raise ValueError("running driver digest does not match the requested runtime digest")
    worker_digests = {image_digest(value, selected) for value in observed_workers.values()}
    if len(worker_digests) != 1 or any(
            image_digest(report["configured_ofed_driver"]["image_id"], selected) not in worker_digests for report in reports):
        raise ValueError("reports and both workers must agree on the running driver digest")
    if selected and not worker_digests <= runtime_digests(selected):
        raise ValueError("worker runtime digest does not match the selected manifest/config/index")
    return worker_digests


def verify_prepared(directory, step, attempt, image, workers):
    reports, observed = check_stage(Path(directory), step, attempt, image, workers)
    # The daily handoff carries the selected tag. The Ginkgo check verifies that tag
    # on each running pod. Compare runtime IDs without treating a bare ID as a digest.
    reported_ids = {(report.get("configured_ofed_driver") or {}).get("image_id") for report in reports}
    worker_ids = set(observed.values())
    if len(worker_ids) != 1 or worker_ids != reported_ids or not all(
            isinstance(image_id, str) and image_id.strip() for image_id in worker_ids):
        raise ValueError("reports and both workers must agree on the running driver image ID")
    return worker_ids.pop()


def verify_from_env(args):
    shared = Path(os.environ["SHARED_DIR"])
    prepared = os.environ.get("NNO_USE_PREPARED_OFED") == "true"
    if prepared:
        image = (shared / "nno-precompiled-pullspec").read_text().strip()
        if os.environ["NVIDIANETWORK_OFED_DRIVER_PULLSPEC"] != image:
            raise ValueError("runner image does not match the prepared OFED handoff")
    else:
        request = json.loads((shared / "nno-doca2-signed-request.json").read_text())
        pair = request["pairs"][0]
        image = pair["driver_requested"]["image"]
        if (shared / "dpf-openshift-version").read_text().strip() != pair["openshift_version"] or \
                (shared / "ofed-pullspec").read_text().strip() != image:
            raise ValueError("shared handoff does not match the normalized request")
        selected = selected_image(shared, request)
    channel = nno_channel(image)
    if args == ["--preflight"]:
        print(channel)
        return
    if args:
        raise ValueError("expected --preflight or no arguments")
    if not prepared and os.environ.get("NVIDIANETWORK_SUBSCRIPTION_CHANNEL") != channel:
        raise ValueError("NNO subscription channel does not match the staging driver release")
    directory = os.environ["ARTIFACT_DIR"]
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
    except (KeyError, IndexError, TypeError, OSError, ValueError) as error:
        print(f"signed DOCA2 result error: {error_message(error)}", file=sys.stderr)
        sys.exit(1)
