#!/bin/bash
set -euo pipefail

case "${1:-}" in
  deploy) label=deploy; gpudirect=false ;;
  gpudirect) label=rdma-shared-dev; gpudirect=true ;;
  *) echo "Usage: $0 deploy | gpudirect" >&2; exit 1 ;;
esac

prepared="${NNO_USE_PREPARED_OFED:-false}"
if [[ -f "${SHARED_DIR}/skip-work-steps" ||
      ( "${prepared}" == "true" && -f "${SHARED_DIR}/skip-nno-precompiled" ) ]]; then
  echo "Skipping work step: skip marker is present."
  exit 0
fi

cd "$(dirname "${BASH_SOURCE[0]}")/../.."
profile="${CLUSTER_PROFILE_DIR}/nno-e2e-env"
if [[ ! -f "${profile}" ]]; then
  echo "Missing cluster-profile file nno-e2e-env" >&2
  exit 1
fi
requested_channel="${NNO_SUBSCRIPTION_CHANNEL:-}"
requested_fallback="${NVIDIANETWORK_NNO_FALLBACK_CATALOGSOURCE_INDEX_IMAGE:-}"
set -o allexport
# shellcheck disable=SC1090
source "${profile}"
set +o allexport

export NNO_USE_PREPARED_OFED="${prepared}"
if [[ "${prepared}" == "true" ]]; then
  image_file=nno-precompiled-pullspec
  handoff_files=(nno-precompiled-pullspec nno-precompiled-attempt)
else
  image_file=ofed-pullspec
  handoff_files=(dpf-openshift-version ofed-pullspec nno-doca2-signed-request.json)
fi
for file in "${handoff_files[@]}"; do
  if [[ ! -s "${SHARED_DIR}/${file}" ]]; then
    echo "Missing or empty signed request handoff ${file}" >&2
    exit 1
  fi
done
if [[ "${prepared}" != "true" && -z "$(tr -d '\n' < "${SHARED_DIR}/dpf-openshift-version")" ]]; then
  echo "Signed request has an empty dpf-openshift-version" >&2
  exit 1
fi
NVIDIANETWORK_OFED_DRIVER_PULLSPEC="$(tr -d '\n' < "${SHARED_DIR}/${image_file}")"
export NVIDIANETWORK_OFED_DRIVER_PULLSPEC
if [[ -z "${NVIDIANETWORK_OFED_DRIVER_PULLSPEC}" ]]; then
  echo "Signed request has an empty ${image_file}" >&2
  exit 1
fi
# Apply the explicit image after the profile so its defaults cannot replace it.
export NVIDIANETWORK_DEPLOY_FROM_BUNDLE=false
unset NVIDIANETWORK_OFED_DRIVER_VERSION NVIDIANETWORK_OFED_REPOSITORY
export NVIDIANETWORK_USE_PRECOMPILED_OFED=true
export TEST_FEATURES=nvidianetwork
export TEST_LABELS="${label}"
export NVIDIANETWORK_CLEANUP=false
export NVIDIANETWORK_RDMA_LINK_TYPE=ethernet
export NVIDIANETWORK_RDMA_NETWORK_TYPE=shared-device
export NVIDIANETWORK_RDMA_WORKLOAD_NAMESPACE=default
export NVIDIANETWORK_RDMA_GPUDIRECT="${gpudirect}"
if [[ "${prepared}" == "true" ]]; then
  export KUBECONFIG="${SHARED_DIR}/kubeconfig"
  export NVIDIANETWORK_REUSE_NNO=true
  export NVIDIANETWORK_PREPARE_PRECOMPILED_ONLY=false
  if [[ -n "${requested_channel}" ]]; then
    export NVIDIANETWORK_SUBSCRIPTION_CHANNEL="${requested_channel}"
  fi
  if [[ -n "${requested_fallback}" ]]; then
    export NVIDIANETWORK_NNO_FALLBACK_CATALOGSOURCE_INDEX_IMAGE="${requested_fallback}"
  fi
  export NNO_STEP_NAME="network-operator-e2e-precompiled-${1}"
  NNO_STEP_ATTEMPT="$(cat "${SHARED_DIR}/nno-precompiled-attempt")"
  if [[ ! "${NNO_STEP_ATTEMPT}" =~ ^[[:alnum:]_.-]+$ ]]; then
    echo "Invalid prepared OFED attempt" >&2
    exit 1
  fi
else
  export NNO_STEP_NAME="network-operator-e2e-signed-${1}"
  NNO_STEP_ATTEMPT="${BUILD_ID:-local}-$(date +%s)-$$"
fi
export NNO_STEP_ATTEMPT
# Preflight resolves compact tags by digest and reuses that resolution for GPUDirect.
preflight="$(python3 scripts/nno/verify-signed-step-result.py --preflight "$1")"
read -r image_channel NNO_SIGNED_DRIVER_MANIFEST_DIGEST NNO_SIGNED_DRIVER_CONFIG_DIGEST <<< "${preflight}"
export NNO_SIGNED_DRIVER_MANIFEST_DIGEST NNO_SIGNED_DRIVER_CONFIG_DIGEST
if [[ "${prepared}" != "true" ]]; then
  export NVIDIANETWORK_SUBSCRIPTION_CHANNEL="${image_channel}"
fi
echo "Signed OFED image channel: ${image_channel}"
make run-tests
python3 scripts/nno/verify-signed-step-result.py
