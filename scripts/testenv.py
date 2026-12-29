#!/usr/bin/env python3
"""Load test settings as data and capture a public replay file."""

import fcntl
import json
import os
import re
import subprocess
import sys
import tempfile
from pathlib import Path
from urllib.parse import parse_qsl, urlsplit

PUBLISHABLE = set("""
TEST_FEATURES TEST_LABELS TEST_TRACE TEST_VERBOSE VERBOSE_SCRIPT NO_COLOR
VERBOSE_LEVEL DUMP_FAILED_TESTS DRY_RUN KUBERNETES_ROLE_PREFIX WORKER_LABEL CONTROL_PLANE_LABEL
DUMMY_REPORT_SUCCESS NFD_FALLBACK_CATALOGSOURCE_INDEX_IMAGE
DRA_CHART_SOURCE DRA_CHART_VERSION DRA_IMAGE_REGISTRY DRA_IMAGE_TAG
NVIDIAGPU_GPU_MACHINESET_INSTANCE_TYPE NVIDIAGPU_CATALOGSOURCE NVIDIAGPU_SUBSCRIPTION_CHANNEL
NVIDIAGPU_CLEANUP NVIDIAGPU_DEPLOY_FROM_BUNDLE NVIDIAGPU_BUNDLE_IMAGE
NVIDIAGPU_SUBSCRIPTION_UPGRADE_TO_CHANNEL NVIDIAGPU_GPU_FALLBACK_CATALOGSOURCE_INDEX_IMAGE
NVIDIAGPU_GPU_CLUSTER_POLICY_PATCH NVIDIAGPU_USE_PRECOMPILED_DRIVER NVIDIAGPU_PRECOMPILED_DRIVER_BRANCH
NVIDIANETWORK_CLEANUP_DRIVERS_ONLY NVIDIANETWORK_PREPARE_PRECOMPILED_ONLY NVIDIANETWORK_CATALOGSOURCE
NVIDIANETWORK_SUBSCRIPTION_CHANNEL NVIDIANETWORK_CLEANUP NVIDIANETWORK_REUSE_NNO
NVIDIANETWORK_DEPLOY_FROM_BUNDLE NVIDIANETWORK_BUNDLE_IMAGE NVIDIANETWORK_OFED_DRIVER_VERSION
NVIDIANETWORK_OFED_REPOSITORY NVIDIANETWORK_OFED_DRIVER_PULLSPEC NVIDIANETWORK_USE_PRECOMPILED_OFED
NVIDIANETWORK_RDMA_WORKLOAD_NAMESPACE NVIDIANETWORK_RDMA_LINK_TYPE NVIDIANETWORK_RDMA_TEST_IMAGE
NVIDIANETWORK_RDMA_NETWORK_TYPE NVIDIANETWORK_RDMA_GPUDIRECT
NVIDIANETWORK_MACVLANNETWORK_NAME NVIDIANETWORK_IPOIBNETWORK_NAME
NVIDIANETWORK_SUBSCRIPTION_UPGRADE_TO_CHANNEL NVIDIANETWORK_NNO_FALLBACK_CATALOGSOURCE_INDEX_IMAGE
NNO_SIGNED_DRIVER_MANIFEST_DIGEST NNO_SIGNED_DRIVER_CONFIG_DIGEST
""".split())

LAB = set("""
NVIDIANETWORK_RDMA_CLIENT_HOSTNAME NVIDIANETWORK_RDMA_SERVER_HOSTNAME NVIDIANETWORK_RDMA_MLX_DEVICE
NVIDIANETWORK_MELLANOX_ETH_INTERFACE_NAME NVIDIANETWORK_MELLANOX_IB_INTERFACE_NAME
NVIDIANETWORK_MACVLANNETWORK_IPAM_RANGE NVIDIANETWORK_MACVLANNETWORK_IPAM_GATEWAY
NVIDIANETWORK_IPOIBNETWORK_IPAM_RANGE NVIDIANETWORK_IPOIBNETWORK_IPAM_EXCLUDEIP1
NVIDIANETWORK_IPOIBNETWORK_IPAM_EXCLUDEIP2
NVIDIANETWORK_RDMA_SRIOV_NETWORK_NAME
""".split())
NNO_PREPARE_REQUIRED = {"NVIDIANETWORK_RDMA_CLIENT_HOSTNAME", "NVIDIANETWORK_RDMA_SERVER_HOSTNAME"}
# The suite setup checks these before dispatching to either RDMA network type,
# including the deploy-only spec and Ethernet runs.
NNO_RDMA_REQUIRED = (LAB - {
    "NVIDIANETWORK_MELLANOX_ETH_INTERFACE_NAME", "NVIDIANETWORK_MELLANOX_IB_INTERFACE_NAME",
}) | {"NVIDIANETWORK_RDMA_WORKLOAD_NAMESPACE", "NVIDIANETWORK_RDMA_LINK_TYPE"}
LOCAL_ONLY = LAB | {"KUBECONFIG", "ARTIFACT_DIR", "SHARED_DIR", "REPORTS_DUMP_DIR", "OPENSHIFT_CI"}
# envconfig tries these prefixed names before the documented names in its tags.
ENVCONFIG_ALIASES = {
    f"{prefix}_{key}"
    for prefix in ("NVIDIANETWORK", "NFD_", "DUMMY_")
    for key in PUBLISHABLE | LAB
    if key.startswith(prefix.rstrip("_") + "_")
}
EXCLUDED = {
    "NNO_STEP_NAME", "NNO_STEP_ATTEMPT", "PATH_TO_MUST_GATHER_SCRIPT", "BUILD_ID", "JOB_NAME",
    "TEST_ENV_FILE", "TEST_ENV_ARTIFACT", "TEST_ENV_REPLAY", "ARGS",
}
OFED_IMAGE_OBSERVATION = "OBSERVED_OFED_IMAGE"
OFED_DIGEST_OBSERVATION = "OBSERVED_OFED_MANIFEST_DIGEST"
OBSERVED = {
    "OBSERVED_OCP_VERSION", "OBSERVED_GPU_OPERATOR_VERSION", "OBSERVED_NNO_OPERATOR_VERSION",
    "OBSERVED_GPU_WORKER_KERNEL", "OBSERVED_NNO_WORKER_KERNEL",
    OFED_IMAGE_OBSERVATION, OFED_DIGEST_OBSERVATION,
}
REVISIONS = {"TEST_RUNNER_REVISION", "TEST_RUNNER_BASE_REVISION"}
METADATA = OBSERVED | REVISIONS | {"TEST_ENV_VERSION", "TEST_ARGS"}
EXACT_TRUE_FLAGS = {"TEST_TRACE", "TEST_VERBOSE", "VERBOSE_SCRIPT", "NO_COLOR"}
GO_BOOL_KEYS = {key for key in PUBLISHABLE if key.endswith(("_ONLY", "_CLEANUP"))} | {
    "DUMP_FAILED_TESTS", "DRY_RUN",
    "NVIDIAGPU_DEPLOY_FROM_BUNDLE", "NVIDIAGPU_USE_PRECOMPILED_DRIVER",
    "NVIDIANETWORK_REUSE_NNO", "NVIDIANETWORK_DEPLOY_FROM_BUNDLE",
    "NVIDIANETWORK_USE_PRECOMPILED_OFED", "NVIDIANETWORK_RDMA_GPUDIRECT", "DUMMY_REPORT_SUCCESS",
}
# Match strconv.ParseBool, which envconfig uses.
GO_BOOL_TRUE = {"1", "t", "T", "true", "True", "TRUE"}
GO_BOOL_VALUES = GO_BOOL_TRUE | {"0", "f", "F", "false", "False", "FALSE"}
LAB_MARKER = "<set-for-your-cluster>"
LAB_MARKERS = {LAB_MARKER, "<from-lab>"}
SRIOV_NETWORK_NAME = "NVIDIANETWORK_RDMA_SRIOV_NETWORK_NAME"
KEY = re.compile(r"[A-Z][A-Z0-9_]*")
SUITE = re.compile(r"[a-zA-Z0-9][a-zA-Z0-9_-]*")
REVISION = re.compile(r"[a-f0-9]{40}")
DIGEST = re.compile(r"sha256:[a-f0-9]{64}")
IMAGE = re.compile(r"[A-Za-z0-9][A-Za-z0-9._/-]*:[A-Za-z0-9._-]+")
OBSERVATION = re.compile(r"[A-Za-z0-9][A-Za-z0-9,._+\-]*")
PATCH_OPERATIONS = {"add", "remove", "replace", "move", "copy", "test"}
URL = re.compile(r"[a-zA-Z][a-zA-Z0-9+.-]*://[^\s\"'<>]+")
CREDENTIAL = re.compile(
    r"^(?:.*[-_])?(?:password|passwd|passphrase|token|credentials?|authorization|auths?|"
    r"private[-_]?key|secret|api[-_]?key|dockerconfigjson|signature)$", re.I
)
RUNNER = Path(__file__).resolve().with_name("test-runner.sh")


class InvalidSettings(ValueError):
    """An error safe to show without printing any settings values."""


def safe_text(value):
    if any(ord(char) < 32 or ord(char) == 127 for char in value):
        return False
    if re.search(r"-----BEGIN [A-Z ]*PRIVATE KEY-----", value):
        return False
    if re.search(r"(?:^|[/\s])[A-Za-z0-9_.%+-]+:[^/@\s]+@[^/\s]+/", value):
        return False
    for url in URL.findall(value):
        # OCI image digests use @ in the path, never in the authority.
        try:
            parsed = urlsplit(url)
        except ValueError:
            return False
        if parsed.username is not None or any(CREDENTIAL.search(key) for key, _ in parse_qsl(parsed.query)):
            return False
    return True


def credential_name(name):
    return CREDENTIAL.search(re.sub(r"([a-z0-9])([A-Z])", r"\1_\2", name))


def safe_structure(value):
    if isinstance(value, dict):
        if isinstance(value.get("name"), str) and "value" in value and credential_name(value["name"]):
            return False
        return all(
            not credential_name(key) and safe_structure(item) for key, item in value.items()
        )
    if isinstance(value, list):
        return all(safe_structure(item) for item in value)
    return not isinstance(value, str) or safe_text(value)


def parse_args(value):
    try:
        args = json.loads(value)
    except ValueError:
        raise InvalidSettings("TEST_ARGS must be a JSON array of suite arguments") from None
    if not isinstance(args, list) or any(not isinstance(arg, str) for arg in args):
        raise InvalidSettings("TEST_ARGS must be a JSON array of suite arguments")
    # The separator keeps file arguments out of Ginkgo's launcher flags, which
    # include command hooks. The old CLI still accepts its original argv.
    if args and args[0] != "--":
        raise InvalidSettings("TEST_ARGS must start with the suite flag separator --")
    for arg in args:
        name, separator, payload = arg.partition("=")
        if not safe_text(arg) or credential_name(name.lstrip("-")):
            raise InvalidSettings("TEST_ARGS contains a private or unsupported value")
        structured = payload if separator else arg
        if structured.startswith(("{", "[")):
            try:
                decoded = json.loads(structured)
            except ValueError:
                continue
            if not safe_structure(decoded):
                raise InvalidSettings("TEST_ARGS contains a private or unsupported value")
    return args


def validate_value(key, value):
    if not safe_text(value):
        raise InvalidSettings(f"{key} contains a private or unsupported value")
    if key == "TEST_ARGS":
        parse_args(value)
    elif key in REVISIONS and not REVISION.fullmatch(value):
        raise InvalidSettings(f"{key} must be a Git SHA")
    elif key in ("NNO_SIGNED_DRIVER_MANIFEST_DIGEST", "NNO_SIGNED_DRIVER_CONFIG_DIGEST", OFED_DIGEST_OBSERVATION):
        if (value or key == OFED_DIGEST_OBSERVATION) and not DIGEST.fullmatch(value):
            raise InvalidSettings(f"{key} must be a digest")
    elif key == OFED_IMAGE_OBSERVATION:
        if not IMAGE.fullmatch(value):
            raise InvalidSettings(f"{key} must be a tagged image")
    elif key in OBSERVED and not OBSERVATION.fullmatch(value):
        raise InvalidSettings(f"{key} has an invalid observation")
    elif key in EXACT_TRUE_FLAGS and value not in ("true", "false"):
        raise InvalidSettings(f"{key} must be a boolean written as true or false")
    elif key in GO_BOOL_KEYS and value not in GO_BOOL_VALUES:
        raise InvalidSettings(f"{key} must be a boolean")
    elif key == "NVIDIAGPU_GPU_CLUSTER_POLICY_PATCH" and value:
        try:
            patch = json.loads(value)
        except ValueError:
            raise InvalidSettings(f"{key} must be a JSON Patch array") from None
        if not isinstance(patch, list) or not all(valid_patch_operation(operation) for operation in patch):
            raise InvalidSettings(f"{key} must be a JSON Patch array without credentials")


def valid_patch_operation(operation):
    if not isinstance(operation, dict) or not safe_structure(operation):
        return False
    name = operation.get("op")
    if not isinstance(name, str) or name not in PATCH_OPERATIONS:
        return False
    if name in ("add", "replace", "test") and "value" not in operation:
        return False
    paths = [operation.get("path")]
    if name in ("move", "copy"):
        paths.append(operation.get("from"))
    return all(
        isinstance(path, str) and (not path or path.startswith("/"))
        and not any(credential_name(part) for part in path.split("/"))
        for path in paths
    )


def validate(settings):
    if settings.get("TEST_ENV_VERSION") != "1":
        raise InvalidSettings("expected TEST_ENV_VERSION=1")
    suites = settings.get("TEST_FEATURES", "").split(",")
    if any(not SUITE.fullmatch(suite) for suite in suites):
        raise InvalidSettings("TEST_FEATURES must list one or more comma-separated suites")
    for key, value in settings.items():
        validate_value(key, value)


def load(path):
    settings = {}
    with open(path, encoding="utf-8", newline="") as source:
        for number, raw in enumerate(source, 1):
            line = raw.removesuffix("\n").removesuffix("\r")
            if not line.strip() or line.lstrip().startswith("#"):
                continue
            key, separator, value = line.partition("=")
            if not separator or not KEY.fullmatch(key):
                raise InvalidSettings(f"line {number}: expected KEY=VALUE")
            if key not in PUBLISHABLE | LAB | METADATA:
                raise InvalidSettings(f"line {number}: unknown or non-file setting {key}")
            settings[key] = value
    validate(settings)
    return settings


def revision():
    """Prow tests a pull against a base. Keep both refs when available."""
    try:
        job = json.loads(os.environ.get("JOB_SPEC", "{}"))
    except ValueError:
        job = {}
    if isinstance(job, dict):
        extras = job.get("extra_refs") or []
        refs = [job.get("refs"), *(extras if isinstance(extras, list) else [])]
        for ref in refs:
            if not isinstance(ref, dict) or (ref.get("org"), ref.get("repo")) != ("rh-ecosystem-edge", "nvidia-ci"):
                continue
            pulls = ref.get("pulls") or []
            if not isinstance(pulls, list):
                return {}
            base = ref.get("base_sha")
            pull = pulls[0].get("sha") if len(pulls) == 1 and isinstance(pulls[0], dict) else None
            if len(pulls) > 1:
                return {}
            if valid_revision(pull):
                result = {"TEST_RUNNER_REVISION": pull}
                if valid_revision(base):
                    result["TEST_RUNNER_BASE_REVISION"] = base
                return result
            if valid_revision(base) and not pulls:
                return {"TEST_RUNNER_REVISION": base}
    if (os.environ.get("REPO_OWNER"), os.environ.get("REPO_NAME")) == ("rh-ecosystem-edge", "nvidia-ci"):
        pull = os.environ.get("PULL_PULL_SHA")
        base = os.environ.get("PULL_BASE_SHA")
        if valid_revision(pull):
            result = {"TEST_RUNNER_REVISION": pull}
            if valid_revision(base):
                result["TEST_RUNNER_BASE_REVISION"] = base
            return result
        if valid_revision(base) and not os.environ.get("PULL_NUMBER"):
            return {"TEST_RUNNER_REVISION": base}
    return {}


def valid_revision(value):
    return isinstance(value, str) and REVISION.fullmatch(value) is not None


def run_file(path):
    settings = load(path)
    args = parse_args(settings.get("TEST_ARGS", "[]"))
    inherited = os.environ
    lab_inputs = {key for key in LAB if settings.get(key) in LAB_MARKERS}
    values = {
        key: inherited.get(key, "") if key in lab_inputs else settings[key]
        for key in settings.keys() & (PUBLISHABLE | LAB | OBSERVED)
    }
    required = lab_inputs.copy()
    preparing = settings.get("NVIDIANETWORK_PREPARE_PRECOMPILED_ONLY") in GO_BOOL_TRUE
    cleanup = settings.get("NVIDIANETWORK_CLEANUP_DRIVERS_ONLY") in GO_BOOL_TRUE
    if "nvidianetwork" in settings["TEST_FEATURES"].split(",") and not cleanup:
        required.update(NNO_PREPARE_REQUIRED if preparing else NNO_RDMA_REQUIRED)
    missing = sorted(key for key in required if values.get(key, "").strip() in (LAB_MARKERS | {""}))
    if preparing:
        shared_dir = inherited.get("SHARED_DIR")
        if not shared_dir or not Path(shared_dir).is_dir():
            missing.append("SHARED_DIR (a local directory)")
    if missing:
        raise InvalidSettings("missing test inputs: " + ", ".join(missing))
    controlled = PUBLISHABLE | LAB | METADATA | EXCLUDED | ENVCONFIG_ALIASES
    ignored = sorted(
        key for key in inherited.keys() & (PUBLISHABLE | LAB | {"TEST_ARGS", "NNO_STEP_NAME"} | ENVCONFIG_ALIASES)
        if settings.get(key) != inherited[key] and key not in lab_inputs
    )
    if ignored:
        print("test env: ignoring shell settings: " + ", ".join(ignored), file=sys.stderr)
    env = {key: value for key, value in inherited.items() if key not in controlled}
    env.update(values)
    if "TEST_RUNNER_REVISION" in settings:
        try:
            current = subprocess.run(
                ["git", "rev-parse", "HEAD"], capture_output=True, text=True, check=False, cwd=RUNNER.parent,
            ).stdout.strip()
        except OSError:
            current = ""
        if valid_revision(current) and current != settings["TEST_RUNNER_REVISION"]:
            print("test env: warning: checkout differs from the recorded runner revision", file=sys.stderr)
    os.execve("/bin/bash", ["bash", str(RUNNER), "--test-env-replay", *args], env)


def capture(args, launch_error=False):
    root = Path(os.environ["ARTIFACT_DIR"]).resolve() / "test-env"
    root.mkdir(parents=True, exist_ok=True)
    # Keep naming and publication together so concurrent invocations cannot get
    # the same ordinal. Prow uses a separate artifact root for each step.
    with (root / ".capture.lock").open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        sequence = 1 + max(
            (int(match[1]) for path in root.iterdir() if (match := re.match(r"^(\d+)-", path.name))),
            default=0,
        )
        # Match the runner's comma replacement and Bash read of the first line.
        feature_line = os.environ.get("TEST_FEATURES", "").partition("\n")[0]
        suites = re.findall(r"[^ \t,]+", feature_line)
        slug = "-".join(suites)[:80] if suites and all(SUITE.fullmatch(suite) for suite in suites) else "tests"
        label = os.environ.get("TEST_LABELS")
        if suites == ["dra"] and label in ("dra-imex", "dra-gpu"):
            slug += "-" + label
        path = root / f"{sequence:02d}-{slug}.env"
        try:
            if launch_error:
                raise InvalidSettings("runner could not resolve its settings before launching")
            settings = {"TEST_ENV_VERSION": "1"}
            for key in sorted(os.environ.keys() & (PUBLISHABLE | LAB)):
                value = os.environ[key]
                if key == "TEST_FEATURES":
                    value = ",".join(suites)
                if key in EXACT_TRUE_FLAGS and value != "true":
                    value = "false"
                if key in LAB and value and (key, value) != (SRIOV_NETWORK_NAME, "unused"):
                    value = LAB_MARKER
                if key == "NVIDIAGPU_GPU_CLUSTER_POLICY_PATCH" and ("\n" in value or "\r" in value):
                    try:
                        value = json.dumps(json.loads(value), separators=(",", ":"))
                    except ValueError:
                        raise InvalidSettings(f"{key} must be a JSON Patch array") from None
                settings[key] = value
            if args:
                settings["TEST_ARGS"] = json.dumps(args, separators=(",", ":"))
            settings.update(revision())
            validate(settings)
            # A temporary file keeps a stopped process from publishing half a snapshot.
            with tempfile.NamedTemporaryFile(mode="w", encoding="utf-8", dir=root, prefix=".capture-", delete=False) as target:
                temporary = Path(target.name)
                try:
                    target.write("".join(f"{key}={value}\n" for key, value in settings.items()))
                    target.flush()
                    os.fchmod(target.fileno(), 0o644)
                    temporary.replace(path)
                finally:
                    temporary.unlink(missing_ok=True)
        except (InvalidSettings, OSError, UnicodeError) as error:
            reason = str(error) if isinstance(error, InvalidSettings) else "could not publish test settings"
            path.with_suffix(".capture-error.txt").write_text(reason + "\n", encoding="utf-8")
            raise InvalidSettings(reason) from None
    print(path)


def main(args):
    try:
        if len(args) == 2 and args[0] == "exec":
            run_file(args[1])
        elif args and args[0] == "capture":
            capture(args[2:] if args[1:2] == ["--"] else args[1:])
        elif args == ["capture-error"]:
            capture([], launch_error=True)
        else:
            raise InvalidSettings("expected exec FILE or capture [-- ARGS...]")
    except (InvalidSettings, OSError, UnicodeError) as error:
        reason = str(error) if isinstance(error, InvalidSettings) else "could not read or write test settings"
        print(f"test env: {reason}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
