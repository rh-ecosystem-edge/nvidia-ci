"""Names shared by the must-gather publisher and CI reports."""

import re

from common.gcs_utils import GCS_BUCKET

PACKAGE = "nvidia-ci-must-gather"
PACKAGE_REF = f"ghcr.io/rh-ecosystem-edge/{PACKAGE}"
NNO_DIRECTORY = "nno-operator-tests-must-gather"
GPU_DIRECTORY = "gpu-operator-tests-must-gather"
NNO_POLICY = f"{NNO_DIRECTORY}/nic-cluster-policy.yaml"
GPU_POLICY = f"{GPU_DIRECTORY}/gpu-must-gather/cluster_policy.yaml"
NFD_CONFIGURATION = f"{GPU_DIRECTORY}/nfd-must-gather/nfd-resources/nodefeaturediscovery.yaml"
GPU_CONFIGURATION_PATHS = (GPU_POLICY, NFD_CONFIGURATION)
NNO_CONFIGURATION_PATHS = (NNO_POLICY, *GPU_CONFIGURATION_PATHS)
PROW_URL = f"https://prow.ci.openshift.org/view/gs/{GCS_BUCKET}/"
GPU_VERIFICATION_BUILD = re.compile(
    r"pr-logs/pull/rh-ecosystem-edge_nvidia-ci/(?P<pr>[0-9]+)/"
    r"(?P<job>pull-ci-rh-ecosystem-edge-nvidia-ci-main-[0-9]+\.[0-9]+-stable-"
    r"nvidia-gpu-operator-e2e-(?P<variant>[0-9]+-[0-9]+-x(?:-signed)?))/(?P<id>[0-9]+)"
)


def build_tag(build_id):
    if not re.fullmatch(r"[0-9]+", str(build_id)):
        raise ValueError("invalid Prow build ID")
    return f"build-{build_id}"


def needs_publication(published_run, *, has_files=True):
    """Publish new runs and upgrade outcome pages when configuration becomes available."""
    return published_run is None or (has_files and not published_run.get("package_ref"))


def package_versions(pages):
    """Map published versions to the build tags used by the publisher."""
    versions = {}
    for page in pages:
        for version in page:
            digest = version.get("name", "")
            url = version.get("html_url", "")
            if not re.fullmatch(r"sha256:[0-9a-f]{64}", digest) or not url.startswith("https://github.com/"):
                continue
            for tag in version.get("metadata", {}).get("container", {}).get("tags", []):
                if re.fullmatch(r"build-[0-9]+", tag):
                    versions[tag] = {"url": url, "ref": f"{PACKAGE_REF}@{digest}"}
    return versions
