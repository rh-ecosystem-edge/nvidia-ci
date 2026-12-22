#!/usr/bin/env python
import argparse
import json
import os
import re
from pathlib import Path
from dataclasses import dataclass
from functools import cache
from typing import Any, Dict, List, Optional, Tuple

from pydantic import BaseModel
import semver

from common.utils import logger
from common.must_gather import GPU_CONFIGURATION_PATHS, GPU_DIRECTORY, GPU_POLICY
from common.gcs_utils import (
    GCS_API_BASE_URL,
    GCS_MAX_RESULTS_PER_REQUEST,
    http_get_json,
    fetch_gcs_file_content,
    build_public_artifact_url,
    build_prow_job_url,
)
from common.data_fetching import int_or_none


# Constants for version field names
OCP_FULL_VERSION = "ocp_full_version"
GPU_OPERATOR_VERSION = "gpu_operator_version"
DRIVER_BRANCH = "driver_branch"
CLUSTER_POLICY_URL = "cluster_policy_url"

GPU_STEP_ARTIFACTS = "/gpu-operator-e2e/artifacts/"
STEP_FILE_TYPES = {
    "ocp.version": "ocp",
    "operator.version": "gpu",
    "driver.branches": "driver_branch",
    GPU_POLICY: "cluster_policy",
}

# Constants for job statuses
STATUS_SUCCESS = "SUCCESS"
STATUS_FAILURE = "FAILURE"
STATUS_ABORTED = "ABORTED"


# Regular expression to match test result paths.
# Initialized with the default pattern (no suffix); main() overrides when --job-suffix is provided.


def build_test_result_regex(job_suffix=""):
    """Build the regex for matching test result paths.

    Args:
        job_suffix: Optional suffix appended to job names (e.g. "-signed").
                    When set, only jobs ending with that suffix are matched,
                    and the "master" variant is excluded.
    """
    if job_suffix:
        gpu_version_pattern = r"\d+-\d+-x|master"
        suffix = re.escape(job_suffix)
    else:
        gpu_version_pattern = r"\d+-\d+-x|master"
        suffix = ""

    return re.compile(
        r"pr-logs/pull/(?P<repo>[^/]+)/(?P<pr_number>\d+)/"
        r"(?P<job_name>(?:rehearse-\d+-)?pull-ci-rh-ecosystem-edge-nvidia-ci-main-"
        r"(?P<ocp_version>\d+\.\d+)-stable-nvidia-gpu-operator-e2e-"
        r"(?P<gpu_version>" + gpu_version_pattern + r")" + suffix + r")/"
        r"(?P<build_id>[^/]+)"
    )


TEST_RESULT_PATH_REGEX = build_test_result_regex()


# =============================================================================
# Data Fetching & JSON Update Functions
# =============================================================================

# --- Pydantic Model and Domain Model for Test Results ---


class TestResultKey(BaseModel):
    ocp_full_version: str
    gpu_operator_version: str
    test_status: str
    pr_number: str
    job_name: str
    build_id: str

    class Config:
        frozen = True


@dataclass(frozen=True)
class TestResult:
    """Represents a single test run result."""
    ocp_full_version: str
    gpu_operator_version: str
    test_status: str
    prow_job_url: str
    job_timestamp: str
    driver_branch: str = ""
    cluster_policy_url: str = ""

    def to_dict(self) -> Dict[str, Any]:
        result = {
            OCP_FULL_VERSION: self.ocp_full_version,
            GPU_OPERATOR_VERSION: self.gpu_operator_version,
            "test_status": self.test_status,
            "prow_job_url": self.prow_job_url,
            "job_timestamp": self.job_timestamp,
        }
        if self.driver_branch:
            result[DRIVER_BRANCH] = self.driver_branch
        if self.cluster_policy_url:
            result[CLUSTER_POLICY_URL] = self.cluster_policy_url
        return result

    def composite_key(self) -> TestResultKey:
        repo, pr_number, job_name, build_id = extract_build_components(self.prow_job_url)
        return TestResultKey(
            ocp_full_version=self.ocp_full_version,
            gpu_operator_version=self.gpu_operator_version,
            test_status=self.test_status,
            pr_number=pr_number,
            job_name=job_name,
            build_id=build_id
        )

    def build_key(self) -> Tuple[str, str, str]:
        """Get the PR number, job name and build ID for deduplication purposes."""
        repo, pr_number, job_name, build_id = extract_build_components(self.prow_job_url)
        return (pr_number, job_name, build_id)

    def has_exact_versions(self) -> bool:
        """Check if this result has exact semantic versions (not base versions from URL)."""
        try:
            ocp = self.ocp_full_version
            gpu = self.gpu_operator_version.split("(")[0].strip()
            semver.VersionInfo.parse(ocp)
            semver.VersionInfo.parse(gpu)
        except (ValueError, TypeError):
            return False
        else:
            return True


def fetch_filtered_files(pr_number: str, glob_pattern: str) -> List[Dict[str, Any]]:
    """Fetch files matching a specific glob pattern for a PR (GCS JSON API only)."""
    logger.info(f"Fetching files matching pattern: {glob_pattern}")

    params = {
        "prefix": f"pr-logs/pull/rh-ecosystem-edge_nvidia-ci/{pr_number}/",
        "alt": "json",
        "matchGlob": glob_pattern,
        "maxResults": str(GCS_MAX_RESULTS_PER_REQUEST),
        "projection": "noAcl",
        "fields": "items(name),nextPageToken",
    }
    headers = {"Accept": "application/json"}

    all_items = []
    next_page_token = None

    # Handle pagination
    while True:
        if next_page_token:
            params["pageToken"] = next_page_token

        response_data = http_get_json(
            GCS_API_BASE_URL, params=params, headers=headers)
        items = response_data.get("items", [])
        all_items.extend(items)

        next_page_token = response_data.get("nextPageToken")
        if not next_page_token:
            break

    logger.info(f"Found {len(all_items)} files matching {glob_pattern}")
    return all_items


def fetch_pr_files(pr_number: str, *, include_public_configuration=False) -> tuple[list[dict[str, Any]], list[dict[str, Any]]]:
    """Fetch all required file types for a PR using targeted filtering."""
    if os.environ.get("PROW_TOKEN"):
        return _fetch_pr_files_gcsweb(pr_number, include_public_configuration=include_public_configuration)

    logger.info(f"Fetching files for PR #{pr_number}")

    step_paths = set(STEP_FILE_TYPES)
    if include_public_configuration:
        step_paths.update(GPU_CONFIGURATION_PATHS)
    names = sorted({"finished.json", *(path.rsplit("/", 1)[-1] for path in step_paths)})
    items = fetch_filtered_files(pr_number, f"**/{{{','.join(names)}}}")
    all_finished_files = [item for item in items if item["name"].endswith("/finished.json")]
    step_artifacts = [item for item in items
                      if item["name"].partition(GPU_STEP_ARTIFACTS)[2] in step_paths]
    return all_finished_files, step_artifacts


def _fetch_pr_files_gcsweb(pr_number: str, *, include_public_configuration=False) -> tuple[list[dict[str, Any]], list[dict[str, Any]]]:
    """Fetch PR files via gcsweb with targeted directory traversal.

    Instead of crawling the entire tree, walks only the directories
    that contain the files we need: top-level finished.json per build
    and gpu-operator-e2e step artifacts.
    """
    from common.gcs_utils import list_gcsweb_directory

    base = f"pr-logs/pull/rh-ecosystem-edge_nvidia-ci/{pr_number}/"

    finished_files: List[Dict[str, Any]] = []
    step_artifacts: List[Dict[str, Any]] = []

    job_dirs, _ = list_gcsweb_directory(base)

    for job in job_dirs:
        if not TEST_RESULT_PATH_REGEX.match(f"{base}{job}/_"):
            continue

        build_dirs, _ = list_gcsweb_directory(f"{base}{job}/")

        for build in build_dirs:
            build_path = f"{base}{job}/{build}/"
            subdirs, files = list_gcsweb_directory(build_path)

            if "finished.json" in files:
                finished_files.append({"name": f"{build_path}finished.json"})

            if "artifacts" not in subdirs:
                continue

            containers, _ = list_gcsweb_directory(f"{build_path}artifacts/")

            for container in containers:
                step_path = f"{build_path}artifacts/{container}/gpu-operator-e2e/"
                step_subdirs, step_files = list_gcsweb_directory(step_path)

                if not step_subdirs and not step_files:
                    continue

                if "finished.json" in step_files:
                    finished_files.append({"name": f"{step_path}finished.json"})

                if "artifacts" in step_subdirs:
                    art_path = f"{step_path}artifacts/"
                    art_dirs, art_files = list_gcsweb_directory(art_path)
                    step_artifacts.extend({"name": art_path + name} for name in art_files if name in STEP_FILE_TYPES)
                    if GPU_DIRECTORY in art_dirs:
                        selected = (GPU_POLICY, *GPU_CONFIGURATION_PATHS) if include_public_configuration else (GPU_POLICY,)
                        directories = {}
                        for gather_path in selected:
                            directory, filename = gather_path.rsplit("/", 1)
                            if directory not in directories:
                                _, directories[directory] = list_gcsweb_directory(f"{art_path}{directory}/")
                            if filename in directories[directory]:
                                step_artifacts.append({"name": art_path + gather_path})

    logger.info(
        f"PR #{pr_number} via gcsweb: {len(finished_files)} finished.json, "
        f"{len(step_artifacts)} GPU step artifacts"
    )
    return finished_files, step_artifacts


def extract_build_components(path: str) -> Tuple[str, str, str, str]:
    """Extract build components (repo, pr_number, job_name, build_id) from URL or file path.

    Args:
        path: File path or URL (e.g., "pr-logs/.../build-id/..." or "pr-logs/.../build-id/artifacts/...")

    Returns:
        Tuple of (repo, pr_number, job_name, build_id)

    Raises:
        ValueError: If path doesn't match expected pattern
    """
    # For nested files, get base path by removing everything after build_id
    original_path = path
    if '/artifacts/' in path:
        path = path.split('/artifacts/')[0] + '/'

    # Search for our pattern (works with both paths and full URLs)
    match = TEST_RESULT_PATH_REGEX.search(path)
    if not match:
        msg = "GPU operator path regex mismatch" if "nvidia-gpu-operator-e2e" in original_path else "Unexpected path format"
        raise ValueError(msg)

    # Extract values directly from regex groups
    repo = match.group("repo")
    pr_number = match.group("pr_number")
    job_name = match.group("job_name")
    build_id = match.group("build_id")

    return (repo, pr_number, job_name, build_id)


def filter_gpu_finished_files(all_finished_files: List[Dict[str, Any]]) -> Tuple[List[Dict[str, Any]], Dict[Tuple[str, str, str], Dict[str, Dict[str, Any]]]]:
    """Filter GPU operator E2E finished.json files, preferring nested when available.

    For each build, returns the preferred finished.json file:
    - If nested finished.json exists (artifacts/nvidia-gpu-operator-e2e-{gpu_suffix}/gpu-operator-e2e/finished.json), use it
    - Otherwise, use top-level finished.json

    The prow job URL is derived directly from the returned file path, eliminating the need for separate metadata.

    Returns:
        Tuple of (preferred_files, dual_builds_info)
        - preferred_files: List of preferred finished.json file items for each build
        - dual_builds_info: Dict mapping build_key to {'nested': file_item, 'top_level': file_item}
                           for builds that have both nested and top-level finished.json files
    """
    preferred_files = {}  # {build_key: (file_item, is_nested)}
    all_build_files = {}  # {build_key: {'nested': file_item, 'top_level': file_item}}

    for file_item in all_finished_files:
        path = file_item.get("name", "")

        # Check if it's a GPU operator E2E finished.json file
        if not ("nvidia-gpu-operator-e2e" in path and path.endswith('/finished.json')):
            continue

        # Determine file type and extract build key
        is_nested = '/artifacts/nvidia-gpu-operator-e2e-' in path and '/gpu-operator-e2e/finished.json' in path
        is_top_level = not is_nested and '/artifacts/' not in path

        if not (is_nested or is_top_level):
            continue

        try:
            repo, pr_number, job_name, build_id = extract_build_components(path)
            build_key = (pr_number, job_name, build_id)
        except ValueError:
            continue

        # Track all files for each build
        if build_key not in all_build_files:
            all_build_files[build_key] = {}

        if is_nested:
            all_build_files[build_key]['nested'] = file_item
        else:
            all_build_files[build_key]['top_level'] = file_item

        # Store file, preferring nested over top-level
        if build_key not in preferred_files or is_nested:
            preferred_files[build_key] = (file_item, is_nested)

    # Extract file items and find builds with both nested and top-level files
    result = [file_item for file_item, _ in preferred_files.values()]
    dual_builds = {k: v for k, v in all_build_files.items()
                   if 'nested' in v and 'top_level' in v}

    return result, dual_builds


def build_files_lookup(
    finished_files: List[Dict[str, Any]],
    step_artifacts: List[Dict[str, Any]],
) -> Dict[Tuple[str, str, str], Dict[str, Dict[str, Any]]]:
    """Attach step artifacts to builds with a recorded outcome."""
    build_files = {}
    for item in finished_files:
        _, pr_number, job_name, build_id = extract_build_components(item["name"])
        if build_id not in {"latest-build.txt", "latest-build"}:
            build_files[pr_number, job_name, build_id] = {"finished": item}

    for item in step_artifacts:
        path = item["name"]
        _, separator, relative = path.rpartition(GPU_STEP_ARTIFACTS)
        file_type = STEP_FILE_TYPES.get(relative)
        if not separator or not file_type:
            continue
        try:
            _, pr_number, job_name, build_id = extract_build_components(path)
        except ValueError:
            continue
        files = build_files.get((pr_number, job_name, build_id))
        if files is not None:
            files[file_type] = item

    return build_files


def read_finished(path):
    return json.loads(fetch_gcs_file_content(path))


def process_single_build(
    pr_number_arg: str,
    job_name: str,
    build_id: str,
    ocp_version: str,
    gpu_suffix: str,
    build_files: Dict[Tuple[str, str, str], Dict[str, Dict[str, Any]]],
    dual_builds_info: Optional[Dict[Tuple[str, str, str], Dict[str, Dict[str, Any]]]] = None,
    *, read_outcome=read_finished,
) -> TestResult:
    """Process a single build and return its test result."""
    # No need to reconstruct path - versions already extracted by caller

    # Get all files for this build
    key = (pr_number_arg, job_name, build_id)
    build_file_set = build_files[key]

    # Get build status and timestamp from finished.json
    finished_file = build_file_set['finished']
    finished_data = read_outcome(finished_file['name'])
    status = finished_data["result"]
    timestamp = finished_data["timestamp"]

    # Check for mismatch between nested GPU operator test and top-level build result
    if dual_builds_info and key in dual_builds_info:
        dual_files = dual_builds_info[key]
        if 'nested' in dual_files and 'top_level' in dual_files:
            # Fetch both statuses for comparison
            nested_status = read_outcome(dual_files['nested']['name'])["result"]
            top_level_status = read_outcome(dual_files['top_level']['name'])["result"]

            # Warn if GPU operator succeeded but overall build failed
            if nested_status == STATUS_SUCCESS and top_level_status != STATUS_SUCCESS:
                logger.warning(
                    f"Build {build_id}: GPU operator tests SUCCEEDED but overall build has finished with status {top_level_status}."
                )

    # Build prow job URL directly from the finished.json file path
    job_url = build_prow_job_url(finished_file['name'])

    logger.info(f"Built prow job URL for build {build_id} from path {finished_file['name']}: {job_url}")

    # Get exact versions if files exist (regardless of build status)
    ocp_version_file = build_file_set.get('ocp')
    gpu_version_file = build_file_set.get('gpu')

    # Read driver branch artifact if present
    driver_branch = ""
    driver_branch_file = build_file_set.get('driver_branch')
    if driver_branch_file:
        raw = fetch_gcs_file_content(driver_branch_file['name']).strip()
        driver_branch = ", ".join(line for line in raw.splitlines() if line.strip())
        logger.info(f"Found driver branch for build {build_id}: {driver_branch}")

    exact_ocp = ocp_version
    exact_gpu_version = gpu_suffix
    if ocp_version_file and gpu_version_file:
        exact_ocp = fetch_gcs_file_content(ocp_version_file['name']).strip()
        exact_gpu_version = fetch_gcs_file_content(gpu_version_file['name']).strip()

    policy = build_file_set.get("cluster_policy")
    policy_url = build_public_artifact_url(policy["name"]) if policy else ""
    return TestResult(exact_ocp, exact_gpu_version, status, job_url, timestamp,
                      driver_branch=driver_branch, cluster_policy_url=policy_url)


def archive_inventory(finished_files, step_artifacts, read_outcome):
    """Keep every completed build of the selected dashboard variant."""
    inventory = {}
    for item in finished_files:
        path = item["name"]
        build = path.removesuffix("/finished.json")
        match = TEST_RESULT_PATH_REGEX.fullmatch(build)
        if match and match["build_id"].isascii() and match["build_id"].isdecimal():
            inventory[build] = {"operator": "gpu", "finished": read_outcome(path), "files": []}
    for item in step_artifacts:
        path = item["name"]
        build, _, artifact = path.partition("/artifacts/")
        if build in inventory and path.partition(GPU_STEP_ARTIFACTS)[2] in GPU_CONFIGURATION_PATHS:
            inventory[build]["files"].append(f"artifacts/{artifact}")
    return inventory


def process_tests_for_pr(pr_number: str, results_by_ocp: Dict[str, Dict[str, Any]], *, inventory_output=None) -> None:
    """Retrieve and store test results for all jobs under a single PR using targeted file filtering.

    Results are separated into bundle_tests and release_tests at fetch time for efficiency.
    """
    logger.info(f"Fetching test data for PR #{pr_number}")

    # Step 1: Fetch all required files
    all_finished_files, step_artifacts = fetch_pr_files(pr_number, include_public_configuration=inventory_output is not None)
    read_outcome = cache(read_finished)

    # Step 2: Filter to get the preferred finished.json files (nested when available, otherwise top-level)
    finished_files, dual_builds_info = filter_gpu_finished_files(all_finished_files)

    # Step 3: Build single unified lookup for all file types
    build_files = build_files_lookup(finished_files, step_artifacts)

    logger.info(f"Found {len(build_files)} builds to process")

    # Step 4: Process each job/build combination
    processed_count = 0

    for pr_num, job_name, build_id in sorted(build_files):
        # Determine repository from job name pattern
        if job_name.startswith("rehearse-"):
            repo = "openshift_release"
        else:
            repo = "rh-ecosystem-edge_nvidia-ci"

        # Extract OCP version for logging
        job_path = f"pr-logs/pull/{repo}/{pr_num}/{job_name}/"
        full_path = f"{job_path}{build_id}"
        match = TEST_RESULT_PATH_REGEX.search(full_path)
        if not match:
            logger.warning(f"Could not parse versions from components: {pr_num}, {job_name}, {build_id}")
            continue
        ocp_version = match.group("ocp_version")
        gpu_suffix = match.group("gpu_version")

        logger.info(
            f"Processing build {build_id} for {ocp_version} + {gpu_suffix}")

        result = process_single_build(
            pr_num, job_name, build_id, ocp_version, gpu_suffix, build_files, dual_builds_info,
            read_outcome=read_outcome)

        # Initialize the OCP version structure if it doesn't exist
        results_by_ocp.setdefault(ocp_version, {"bundle_tests": [], "release_tests": [], "job_history_links": set()})

        # Add job history link for this job name
        job_history_url = f"https://prow.ci.openshift.org/job-history/gs/test-platform-results-public/pr-logs/directory/{job_name}"
        results_by_ocp[ocp_version]["job_history_links"].add(job_history_url)

        # Determine if this is a bundle test (job ends with '-master') or release test
        if gpu_suffix == 'master':
            results_by_ocp[ocp_version]["bundle_tests"].append(result.to_dict())
        else:
            # Only include in release tests if it has exact semantic versions and is not ABORTED
            if result.has_exact_versions() and result.test_status != STATUS_ABORTED:
                results_by_ocp[ocp_version]["release_tests"].append(result.to_dict())
            else:
                logger.debug(f"Excluded release test for build {build_id}: status={result.test_status}, exact_versions={result.has_exact_versions()}")

        processed_count += 1

    logger.info(f"Processed {processed_count} builds for PR #{pr_number}")
    if inventory_output is not None:
        inventory = archive_inventory(all_finished_files, step_artifacts, read_outcome)
        inventory_output.write_text(json.dumps(inventory) + "\n")


def process_closed_prs(results_by_ocp: Dict[str, Dict[str, List[Dict[str, Any]]]]) -> None:
    """Retrieve and store test results for all closed PRs against the main branch."""
    logger.info("Retrieving PR history...")
    url = "https://api.github.com/repos/rh-ecosystem-edge/nvidia-ci/pulls"
    params = {"state": "closed", "base": "main",
              "per_page": "100", "page": "1"}
    headers = {
        "Accept": "application/vnd.github+json",
        "X-GitHub-Api-Version": "2022-11-28",
    }
    token = os.getenv("GITHUB_TOKEN")
    if token:
        headers["Authorization"] = f"Bearer {token}"
    response_data = http_get_json(url, params=params, headers=headers)
    for pr in response_data:
        pr_number = str(pr["number"])
        logger.info(f"Processing PR #{pr_number}")
        process_tests_for_pr(pr_number, results_by_ocp)


def merge_bundle_tests(
    new_tests: List[Dict[str, Any]],
    existing_tests: List[Dict[str, Any]],
    limit: Optional[int] = None
) -> List[Dict[str, Any]]:
    """Merge bundle tests with existing bundle tests and apply limit while keeping the most recent results.

    """
    # Build a map of all entries by build key for deduplication
    all_tests_by_build = {}

    # Add existing tests first
    for item in existing_tests:
        result = TestResult(**item)
        build_key = result.build_key()
        all_tests_by_build[build_key] = item

    # Add new tests (will overwrite duplicates - newer data takes precedence)
    for item in new_tests:
        result = TestResult(**item)
        build_key = result.build_key()
        all_tests_by_build[build_key] = item

    # Sort by timestamp (newest first) and apply limit
    all_tests = list(all_tests_by_build.values())
    all_tests.sort(key=lambda x: int(x.get('job_timestamp', '0')), reverse=True)

    if limit is not None:
        return all_tests[:limit]

    return all_tests


def get_version_key(result: TestResult) -> Tuple[str, str]:
    """Get the version combination key (OCP, GPU operator) for grouping."""
    return (result.ocp_full_version, result.gpu_operator_version.split("(")[0].strip())


def merge_release_tests(
    new_tests: List[Dict[str, Any]],
    existing_tests: List[Dict[str, Any]]
) -> List[Dict[str, Any]]:
    """Merge release tests keeping one result per version combination.

    Groups by (OCP version, GPU operator version) and keeps the best result
    for each combination. Prefers SUCCESS over other statuses, then latest timestamp.

    Note: Both inputs are filtered to exclude ABORTED and non-exact semantic versions.
    """
    # Group all results by version combination.
    # New results go first so that on equal timestamps the stable sort
    # keeps freshly fetched data ahead of existing baseline entries.
    results_by_version = {}  # {(ocp_version, gpu_version): [results]}

    for item in new_tests:
        result = TestResult(**item)
        if result.has_exact_versions() and result.test_status != STATUS_ABORTED:
            version_key = get_version_key(result)
            results_by_version.setdefault(version_key, []).append(result)

    for item in existing_tests:
        result = TestResult(**item)
        if result.has_exact_versions() and result.test_status != STATUS_ABORTED:
            version_key = get_version_key(result)
            results_by_version.setdefault(version_key, []).append(result)

    # Keep exactly one result per version key
    final_results = []
    for version_results in results_by_version.values():
        # Separate by status
        success_results = [r for r in version_results if r.test_status == STATUS_SUCCESS]
        other_results = [r for r in version_results if r.test_status != STATUS_SUCCESS]

        # Select single best result for this version key
        selected_result = None
        if success_results:
            # Prefer latest SUCCESS result
            success_results.sort(key=lambda x: int(x.job_timestamp), reverse=True)
            selected_result = success_results[0]
        elif other_results:
            # Otherwise, use latest non-SUCCESS result
            other_results.sort(key=lambda x: int(x.job_timestamp), reverse=True)
            selected_result = other_results[0]

        # Add exactly one result for this version key
        if selected_result:
            final_results.append(selected_result.to_dict())

    # Sort final results by timestamp (newest first)
    final_results.sort(key=lambda x: int(x.get('job_timestamp', '0')), reverse=True)

    return final_results


def merge_ocp_version_results(
    new_version_data: Dict[str, List[Dict[str, Any]]],
    existing_version_data: Dict[str, Any],
    bundle_result_limit: Optional[int] = None
) -> Dict[str, Any]:
    """Merge results for a single OCP version."""
    # Initialize the structure
    merged_version_data = {"notes": [], "bundle_tests": [], "release_tests": [], "job_history_links": []}
    merged_version_data.update(existing_version_data)

    # Merge bundle tests with limit
    new_bundle_tests = new_version_data.get("bundle_tests", [])
    existing_bundle_tests = merged_version_data.get("bundle_tests", [])
    merged_version_data["bundle_tests"] = merge_bundle_tests(
        new_bundle_tests, existing_bundle_tests, bundle_result_limit
    )

    # Merge release tests without limit
    new_release_tests = new_version_data.get("release_tests", [])
    existing_release_tests = merged_version_data.get("release_tests", [])
    merged_version_data["release_tests"] = merge_release_tests(
        new_release_tests, existing_release_tests
    )

    # Merge job history links - combine and deduplicate
    new_job_history_links = new_version_data.get("job_history_links", set())
    existing_job_history_links = merged_version_data.get("job_history_links", [])

    # Convert existing list back to set, then merge with new set
    all_job_history_links = set(existing_job_history_links)
    all_job_history_links.update(new_job_history_links)
    # Convert back to sorted list for JSON serialization
    merged_version_data["job_history_links"] = sorted(list(all_job_history_links))

    return merged_version_data


def load_manual_notes() -> Dict[str, List[str]]:
    """Load source-controlled manual notes for OpenShift versions."""
    manual_notes_path = Path(__file__).parent / "manual_notes.json"
    with manual_notes_path.open("r", encoding="utf-8") as f:
        return json.load(f)


def apply_manual_notes(
    results: Dict[str, Dict[str, Any]],
    manual_notes: Dict[str, List[str]],
) -> Dict[str, Dict[str, Any]]:
    """Replace baseline notes with source-controlled manual notes."""
    for version_data in results.values():
        version_data["notes"] = []

    for ocp_version, notes in manual_notes.items():
        version_data = results.setdefault(
            ocp_version,
            {
                "notes": [],
                "bundle_tests": [],
                "release_tests": [],
                "job_history_links": [],
            },
        )
        version_data["notes"] = notes
    return results


def merge_and_save_results(
    new_results: Dict[str, Dict[str, List[Dict[str, Any]]]],
    output_file: str,
    existing_results: Dict[str, Dict[str, Any]] = None,
    bundle_result_limit: Optional[int] = None,
    manual_notes: Optional[Dict[str, List[str]]] = None
) -> None:
    """Merge and save test results with separated bundle and release test keys.

    Args:
        new_results: Dict with OCP versions as keys, each containing {'bundle_tests': [], 'release_tests': [], 'job_history_links': set()}
        bundle_result_limit: Maximum number of bundle results to keep per version.
    """
    merged_results = existing_results.copy() if existing_results else {}

    for ocp_version, version_data in new_results.items():
        existing_version_data = merged_results.get(ocp_version, {})
        merged_version_data = merge_ocp_version_results(
            version_data, existing_version_data, bundle_result_limit
        )
        merged_results[ocp_version] = merged_version_data

    if manual_notes is not None:
        merged_results = apply_manual_notes(merged_results, manual_notes)

    with open(output_file, "w") as f:
        json.dump(merged_results, f, indent=4)

    logger.info(f"Results saved to {output_file}")



# =============================================================================
# Main Workflow: Update JSON
# =============================================================================

def main() -> None:
    parser = argparse.ArgumentParser(description="Test Matrix Utility")
    parser.add_argument("--pr_number", default="all",
                        help="PR number to process; use 'all' for full history")
    parser.add_argument("--baseline_data_filepath", required=True,
                        help="Path to the baseline data file")
    parser.add_argument("--merged_data_filepath", required=True,
                        help="Path to the updated (merged) data file")
    parser.add_argument("--bundle_result_limit", type=int_or_none, default=None,
                        help="Number of latest bundle results (jobs ending with '-master') to keep per version. Non-bundle results are kept without limit. Omit or use 'unlimited' for no limit. (default: unlimited)")
    parser.add_argument("--job-suffix", default="",
                        help="Suffix appended to job names to filter (e.g. '-signed'). "
                             "Only jobs ending with this suffix will be matched.")
    parser.add_argument("--inventory-output", type=Path, help="Write archive candidates for one targeted PR")
    args = parser.parse_args()

    global TEST_RESULT_PATH_REGEX
    TEST_RESULT_PATH_REGEX = build_test_result_regex(args.job_suffix)

    # Update JSON data.
    try:
        with open(args.baseline_data_filepath, "r") as f:
            existing_results: Dict[str, Dict[str, Any]] = json.load(f)
        logger.info(f"Loaded baseline data with {len(existing_results)} OCP versions")
    except FileNotFoundError:
        logger.info(f"No baseline data at {args.baseline_data_filepath}, starting fresh")
        existing_results = {}

    local_results: Dict[str, Dict[str, List[Dict[str, Any]]]] = {}
    if args.pr_number.lower() == "all":
        if args.inventory_output:
            parser.error("--inventory-output requires a single PR number")
        process_closed_prs(local_results)
    else:
        process_tests_for_pr(args.pr_number, local_results, inventory_output=args.inventory_output)
    merge_and_save_results(
        local_results,
        args.merged_data_filepath,
        existing_results=existing_results,
        bundle_result_limit=args.bundle_result_limit,
        manual_notes=load_manual_notes(),
    )


if __name__ == "__main__":
    main()
