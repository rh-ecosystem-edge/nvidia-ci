#!/usr/bin/env python3
"""Validate the manual request before any lab action; no discovery or defaults."""

import argparse
from contextlib import suppress
import json
import os
import sys
from pathlib import Path

from signed_images import (architecture_re, digest_re, metadata, nno_channel, pair_id_re,
                           strip_installer_suffix, version_re)


def fail(message):
    print("signed DOCA2 request error: " + message, file=sys.stderr)
    raise SystemExit(1)


def load_planned_pair(matrix_path):
    if not matrix_path.is_file():
        fail("required file %s is missing; no default or discovery fallback is allowed" % matrix_path)
    try:
        matrix = json.loads(matrix_path.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError) as error:
        fail("cannot read valid JSON from %s: %s" % (matrix_path, error))

    if not isinstance(matrix, dict):
        fail("top-level JSON value must be an object")
    if type(matrix.get("schema_version")) is not int or matrix["schema_version"] != 1:
        fail("schema_version must be integer 1")
    pairs = matrix.get("pairs")
    if not isinstance(pairs, list):
        fail("pairs must be an array")
    planned = [pair for pair in pairs if isinstance(pair, dict) and pair.get("status") == "planned"]
    if len(planned) != 1:
        fail("expected exactly one pair with status planned, found %d" % len(planned))
    return planned[0]


def optional_driver_field(driver, field):
    value = driver.get(field)
    if value is not None and not isinstance(value, str):
        fail(f"driver_requested.{field} must be a string when provided")
    return (value or "").strip()


def normalize_driver(driver):
    if not isinstance(driver, dict):
        fail("the planned pair must have driver_requested as an object")
    image = driver.get("image")
    if not isinstance(image, str):
        fail("driver_requested.image must be a complete staging pull specification")
    image = image.strip()
    try:
        tagged = metadata(image)
        channel = nno_channel(tagged)
    except ValueError as error:
        fail(str(error))

    expected_kernel = optional_driver_field(driver, "kernel")
    if expected_kernel and expected_kernel != tagged["kernel"]:
        fail("driver_requested.kernel %r does not match image tag kernel %r" % (
            expected_kernel, tagged["kernel"]
        ))

    expected_architecture = optional_driver_field(driver, "architecture")
    if expected_architecture and architecture_re.fullmatch(expected_architecture) is None:
        fail("driver_requested.architecture must be one of amd64, arm64, ppc64le or s390x")
    if expected_architecture and expected_architecture != tagged["architecture"]:
        fail("driver_requested.architecture %r does not match image tag architecture %r" % (
            expected_architecture, tagged["architecture"]
        ))

    expected_digest = optional_driver_field(driver, "digest")
    if expected_digest and digest_re.fullmatch(expected_digest) is None:
        fail("driver_requested.digest must be a sha256 digest")

    fields = {"image": image, "kernel": expected_kernel, "architecture": expected_architecture, "digest": expected_digest}
    return {field: value for field, value in fields.items() if value}, tagged["architecture"], channel


def normalize_pair(pair):
    pair_id = pair.get("id")
    if not isinstance(pair_id, str) or pair_id_re.fullmatch(pair_id.strip()) is None:
        fail("the planned pair must have a non-empty id containing only letters, digits, '.', '_' or '-'")

    version = pair.get("openshift_version")
    if not isinstance(version, str):
        fail("the planned pair must have openshift_version as a string")
    version = version.strip()
    if version_re.fullmatch(version) is None:
        fail("openshift_version %r is not an exact z-stream version (expected major.minor.patch with an optional installer suffix)" % version)

    driver, architecture, channel = normalize_driver(pair.get("driver_requested"))
    normalized_pair = {
        "id": pair_id.strip(),
        "status": "planned",
        "openshift_version": version,
        "driver_requested": driver,
    }
    if "openshift_release_digest" in pair:
        release_digest = pair["openshift_release_digest"]
        if not isinstance(release_digest, str) or digest_re.fullmatch(release_digest) is None:
            fail("openshift_release_digest must be a sha256 digest")
        if architecture != "amd64" or strip_installer_suffix(version) != version:
            fail("openshift_release_digest requires an amd64 driver and an OpenShift version without an installer suffix")
        normalized_pair["openshift_release_digest"] = release_digest
    return normalized_pair, channel


def publish_request(pair, shared, artifacts):
    provenance = {}
    for source, key in (
        ("JOB_NAME", "job_name"),
        ("BUILD_ID", "build_id"),
        ("PULL_NUMBER", "pull_number"),
        ("PULL_PULL_SHA", "pull_sha"),
        ("PULL_REFS", "pull_refs"),
    ):
        value = os.environ.get(source, "").strip()
        if value:
            provenance[key] = value
    normalized = {
        "schema_version": 1,
        "pairs": [pair],
        "provenance": provenance,
    }

    shared.mkdir(parents=True, exist_ok=True)
    artifacts.mkdir(parents=True, exist_ok=True)
    handoff = {"dpf-openshift-version": pair["openshift_version"], "ofed-pullspec": pair["driver_requested"]["image"]}
    if "openshift_release_digest" in pair:
        handoff["dpf-release-payload"] = f"quay.io/openshift-release-dev/ocp-release@{pair['openshift_release_digest']}"
    else:
        with suppress(FileNotFoundError):
            (shared / "dpf-release-payload").unlink()
    for name, value in handoff.items():
        (shared / name).write_text(value + "\n", encoding="utf-8")

    request_json = json.dumps(normalized, indent=2, sort_keys=True) + "\n"
    (shared / "nno-doca2-signed-request.json").write_text(request_json, encoding="utf-8")
    (artifacts / "nno-doca2-signed-request.json").write_text(request_json, encoding="utf-8")


def main():
    parser = argparse.ArgumentParser(description="Validate and publish one manual NNO DOCA2 signed request")
    parser.add_argument("--matrix", default=os.environ.get("NNO_DOCA2_SIGNED_MATRIX") or "nno_doca2_signed_matrix.json")
    parser.add_argument("--shared-dir", default=os.environ.get("SHARED_DIR", ""))
    parser.add_argument("--artifact-dir", default=os.environ.get("ARTIFACT_DIR", ""))
    args = parser.parse_args()

    pair, channel = normalize_pair(load_planned_pair(Path(args.matrix)))
    shared_dir = args.shared_dir.strip()
    artifact_dir = args.artifact_dir.strip()
    if not shared_dir:
        fail("SHARED_DIR is required")
    if not artifact_dir:
        fail("ARTIFACT_DIR is required to publish the normalized request")
    publish_request(pair, Path(shared_dir), Path(artifact_dir))
    print("signed target pair=%s openshift_version=%s nno_channel=%s image=%s" % (
        pair["id"], pair["openshift_version"], channel, pair["driver_requested"]["image"]))


if __name__ == "__main__":
    main()
