#!/usr/bin/env bash

GOPATH="${GOPATH:-${HOME}/go}"
PATH=$PATH:$GOPATH/bin
TEST_DIR="./tests"

test_config_command=(go run ./cmd/testconfig)
if command -v nvidia-ci-test-config >/dev/null 2>&1; then
    test_config_command=(nvidia-ci-test-config)
fi

if [[ -n "${TEST_CONFIG:-}" ]]; then
    if [[ $# -ne 0 || -n "${ARGS:-}" ]]; then
        echo "ARGS is incompatible with TEST_CONFIG; put suite flags in run.suiteFlags" >&2
        exit 1
    fi
    exec "${test_config_command[@]}" run
fi

# Override REPORTS_DUMP_DIR if ARTIFACT_DIR is set
if [[ -n "${ARTIFACT_DIR}" ]]; then
    # `export` passes the variable down to a child process,
    # which is needed because of the `eval`
    export REPORTS_DUMP_DIR=${ARTIFACT_DIR}
fi

# Check that TEST_FEATURES environment variable has been set
if [[ -z "${TEST_FEATURES}" ]]; then
    echo "TEST_FEATURES environment variable is undefined"
    exit 1
fi

# Resolve the daily stream before starting Go, following the signed workflow's explicit-channel pattern.
if [[ "${NVIDIANETWORK_SUBSCRIPTION_CHANNEL:-}" == "latest-ga" ]]; then
    if ! nno_channel=$(PYTHONPATH=scripts/nno python3 -c 'from signed_images import resolve_nno_channel; print(resolve_nno_channel())'); then
        exit 1
    fi
    export NVIDIANETWORK_SUBSCRIPTION_CHANNEL="${nno_channel}"
fi

# The signed NNO workflow publishes this handoff before its GPU installation step.
# Its workload uses DMA-BUF, so override the release step's legacy RDMA patch
# before creating ClusterPolicy and starting driver deployment.
if [[ "${TEST_FEATURES}" == "nvidiagpu" && -n "${SHARED_DIR:-}" &&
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
        exit 1
    fi
    export NVIDIAGPU_GPU_CLUSTER_POLICY_PATCH="${signed_gpu_patch}"
    export NVIDIAGPU_USE_PRECOMPILED_DRIVER=true
    export NVIDIA_CI_LEGACY_SIGNED_GPU=true
    echo "Signed NNO GPU installation uses production precompiled drivers (version: ${NVIDIAGPU_PRECOMPILED_DRIVER_BRANCH:-automatic kernel discovery}), open kernel modules and DMA-BUF (driver.rdma.enabled=false)"
fi

# Set feature_dirs to top-level test directory when "all" feature provided
if [[ "${TEST_FEATURES}" == "all" ]]; then
    feature_dirs=${TEST_DIR}
else
    # Find all test directories matching provided features
    for feature in ${TEST_FEATURES}; do
        discovered_features=$(find $TEST_DIR -depth -name "${feature}" -not -path '*/internal/*' 2> /dev/null)
        if [[ ! -z $discovered_features ]]; then
            feature_dirs+=" "$discovered_features
        else
            if [[ "${VERBOSE_SCRIPT}" == "true" ]]; then
                echo "Could not find any feature directories matching ${feature}"
            fi
        fi
    done

    if [[ -z "${feature_dirs}" ]]; then
        echo "Could not find any feature directories for provided features: ${TEST_FEATURES}"
        exit 1
    fi

    if [[ "${VERBOSE_SCRIPT}" == "true" ]]; then
        echo "Found feature directories:"
        for directory in $feature_dirs; do printf "$directory\n"; done
    fi
fi


# Build ginkgo command
cmd="PATH_TO_MUST_GATHER_SCRIPT=$(pwd)/scripts/gpu-operator-tests-must-gather.sh ginkgo -timeout=24h --keep-going --require-suite -r"

if [[ "${TEST_VERBOSE}" == "true" ]]; then
    cmd+=" -vv"
fi

if [[ "${TEST_TRACE}" == "true" ]]; then
    cmd+=" --trace"
fi

if [[ ! -z "${TEST_LABELS}" ]]; then
    cmd+=" --label-filter=\"${TEST_LABELS}\""
fi
cmd+=" "$feature_dirs" $@"   # + user args --xxx=yyy...


# Execute ginkgo command
unset NVIDIA_CI_CONFIG_OBSERVATIONS
if [[ -n "${ARTIFACT_DIR:-}" ]]; then
    if replay_dir=$("${test_config_command[@]}" capture "$@"); then
        export NVIDIA_CI_CONFIG_OBSERVATIONS="$replay_dir"
    else
        echo "Could not publish test config for this legacy invocation" >&2
    fi
fi

echo $cmd
eval $cmd
result=$?
if [[ -n "${replay_dir:-}" ]]; then
    "${test_config_command[@]}" finish "$replay_dir" "$result" ||
        echo "Could not finish publishing the legacy replay config" >&2
fi
exit "$result"
