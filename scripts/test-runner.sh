#!/usr/bin/env bash

GOPATH="${GOPATH:-${HOME}/go}"
PATH="$PATH:$GOPATH/bin"
TEST_DIR="./tests"
testenv="$(dirname "$0")/testenv.py"

if [[ -n "${TEST_ENV_FILE:-}" ]]; then
    if [[ $# -ne 0 || -n "${ARGS:-}" ]]; then
        echo "ARGS cannot be used with TEST_ENV_FILE. Put suite flags in TEST_ARGS in the file." >&2
        exit 1
    fi
    exec python3 "$testenv" exec "$TEST_ENV_FILE"
fi

unset TEST_ENV_REPLAY TEST_ENV_ARTIFACT
if [[ "${1:-}" == "--test-env-replay" ]]; then
    export TEST_ENV_REPLAY=true
    shift
fi

capture_settings=false
if [[ -n "${ARTIFACT_DIR:-}" && ( -z "${TEST_ENV_REPLAY:-}" || "${OPENSHIFT_CI:-}" == true ) ]]; then
    capture_settings=true
fi

capture_launch_error() {
    if [[ "$capture_settings" == true ]]; then
        python3 "$testenv" capture-error || true
    fi
}

if [[ -n "${ARTIFACT_DIR}" ]]; then
    export REPORTS_DUMP_DIR="${ARTIFACT_DIR}"
fi

# Check that TEST_FEATURES environment variable has been set
if [[ -z "${TEST_FEATURES}" ]]; then
    echo "TEST_FEATURES environment variable is undefined"
    capture_launch_error
    exit 1
fi

# Resolve the daily stream before starting Go, following the signed workflow's explicit-channel pattern.
if [[ "${NVIDIANETWORK_SUBSCRIPTION_CHANNEL:-}" == "latest-ga" ]]; then
    if ! nno_channel=$(PYTHONPATH=scripts/nno python3 -c 'from signed_images import resolve_nno_channel; print(resolve_nno_channel())'); then
        capture_launch_error
        exit 1
    fi
    export NVIDIANETWORK_SUBSCRIPTION_CHANNEL="${nno_channel}"
fi

# The signed NNO workflow publishes this handoff before its GPU installation step.
# Its workload uses DMA-BUF, so override the release step's legacy RDMA patch
# before creating ClusterPolicy and starting driver deployment.
if [[ -z "${TEST_ENV_REPLAY:-}" && "${TEST_FEATURES}" == "nvidiagpu" && -n "${SHARED_DIR:-}" &&
      -s "${SHARED_DIR}/nno-doca2-signed-request.json" ]]; then
    if ! signed_gpu_patch=$(python3 - <<'PY'
import json
import os
import re
import sys

try:
    version = os.environ.get("NVIDIAGPU_PRECOMPILED_DRIVER_BRANCH", "")
    if version and not re.fullmatch(r"[0-9]+\.[0-9]+\.[0-9]+", version):
        raise ValueError("NVIDIAGPU_PRECOMPILED_DRIVER_BRANCH must be empty for automatic kernel discovery or select one full GPU release; floating and list selections are unsupported")
    patch = json.loads(os.environ.get("NVIDIAGPU_GPU_CLUSTER_POLICY_PATCH") or "[]")
    if not isinstance(patch, list):
        raise ValueError("ClusterPolicy patch must be a JSON array")
except ValueError as error:
    print("signed NNO GPU policy error: " + str(error), file=sys.stderr)
    sys.exit(1)

patch.extend([
    {"op": "add", "path": "/spec/driver/enabled", "value": True},
    {"op": "add", "path": "/spec/driver/rdma", "value": {"enabled": False}},
    {"op": "add", "path": "/spec/driver/kernelModuleType", "value": "open"},
])
print(json.dumps(patch))
PY
    ); then
        capture_launch_error
        exit 1
    fi
    export NVIDIAGPU_GPU_CLUSTER_POLICY_PATCH="${signed_gpu_patch}"
    export NVIDIAGPU_USE_PRECOMPILED_DRIVER=true
    echo "Signed NNO GPU installation uses production precompiled drivers (version: ${NVIDIAGPU_PRECOMPILED_DRIVER_BRANCH:-automatic kernel discovery}), open kernel modules and DMA-BUF (driver.rdma.enabled=false)"
fi

feature_dirs=()
if [[ "$TEST_FEATURES" == "all" ]]; then
    feature_dirs+=("$TEST_DIR")
else
    read -r -a features <<< "${TEST_FEATURES//,/ }"
    for feature in "${features[@]}"; do
        found=false
        while IFS= read -r directory; do
            feature_dirs+=("$directory")
            found=true
        done < <(find "$TEST_DIR" -type d -depth -name "$feature" -not -path '*/internal/*' 2>/dev/null)
        if [[ "$found" == false ]]; then
            if [[ -n "${TEST_ENV_REPLAY:-}" ]]; then
                echo "Unknown test suite: $feature" >&2
                exit 1
            fi
            if [[ "$VERBOSE_SCRIPT" == true ]]; then
                echo "Could not find any feature directories matching feature '$feature'"
            fi
        fi
    done
    if [[ "${#feature_dirs[@]}" -eq 0 ]]; then
        echo "Could not find any feature directories for provided features: $TEST_FEATURES"
        capture_launch_error
        exit 1
    fi
    if [[ "$VERBOSE_SCRIPT" == "true" ]]; then
        printf 'Feature directory: %s\n' "${feature_dirs[@]}"
    fi
fi

ginkgo_args=(-timeout=24h --keep-going --require-suite -r)
if [[ "$TEST_VERBOSE" == "true" ]]; then
    ginkgo_args+=(-vv)
fi
if [[ "$TEST_TRACE" == "true" ]]; then
    ginkgo_args+=(--trace)
fi
if [[ -n "$TEST_LABELS" ]]; then
    ginkgo_args+=("--label-filter=$TEST_LABELS")
fi

if [[ "$capture_settings" == true ]]; then
    if capture_path=$(python3 "$testenv" capture -- "$@"); then
        export TEST_ENV_ARTIFACT="$capture_path"
        printf 'Replay settings: %s\n' "$capture_path"
    fi
fi

export PATH_TO_MUST_GATHER_SCRIPT="$PWD/scripts/gpu-operator-tests-must-gather.sh"
exec ginkgo "${ginkgo_args[@]}" "${feature_dirs[@]}" "$@"
