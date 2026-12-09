import json
import os

from packaging.specifiers import SpecifierSet
from packaging.version import Version

from common.utils import logger

from gpu_operator_versions.settings import (
    CONFIG_STATUS,
    STATUS_ACTIVE,
    Settings,
    SupportPolicy,
    build_support_policies,
    get_ocp_support_config,
)
from gpu_operator_versions.openshift import fetch_ocp_versions
from gpu_operator_versions.version_utils import get_latest_versions, get_earliest_versions
from gpu_operator_versions.nvidia_gpu_operator import get_operator_versions, get_sha
from gpu_operator_versions.catalog_checker import (
    fetch_gpu_operator_catalog_entries,
    is_available_in_catalog_entries
)

# Constants
test_command_template = "/test {ocp_version}-stable-nvidia-gpu-operator-e2e-{gpu_version}{suffix}"

# Version type constants
VERSION_MASTER = "master"
VERSION_GPU_MAIN_LATEST = "gpu-main-latest"
VERSION_GPU_OPERATOR = "gpu-operator"
VERSION_OCP = "ocp"



def save_tests_commands(tests_commands: set, file_path: str):
    with open(file_path, "w+") as f:
        for command in sorted(tests_commands):
            f.write(command + "\n")


def load_effective_ocp_versions(path: str) -> dict[str, str]:
    """Load and validate the OCP map produced by signed-driver filtering."""
    with open(path, encoding="utf-8") as stream:
        value = json.load(stream)

    if not isinstance(value, dict):
        raise ValueError(f"effective OCP versions must be an object: {path}")
    if not all(isinstance(key, str) and isinstance(patch, str) for key, patch in value.items()):
        raise ValueError(f"effective OCP versions must map minor strings to patch strings: {path}")
    return value


def save_config_warnings(config_warnings: list[str], file_path: str):
    with open(file_path, "w+") as f:
        for warning in sorted(set(config_warnings)):
            f.write(warning + "\n")


def filter_gpu_releases(
    gpu_releases: list, specifiers: tuple[SpecifierSet, ...]
) -> list:
    """Return releases matching any configured specifier, preserving release order."""
    return [
        release for release in gpu_releases
        if any(Version(release) in specifier for specifier in specifiers)
    ]


def collect_config_warnings(ocp_releases: list, gpu_releases: list,
                           policies: dict[str, SupportPolicy]) -> list[str]:
    """Return short, actionable warnings for support entries that select nothing."""
    warnings = []

    for ocp_version in ocp_releases:
        policy = policies[ocp_version]
        configured = policy.gpu_versions_config

        if not configured:
            if not policy.is_active:
                warnings.append(
                    f'OCP {ocp_version}: maintenance support has no GPU operator constraint; '
                    f'update or remove the entry'
                )
            continue

        if not filter_gpu_releases(gpu_releases, policy.gpu_specifiers):
            if policy.is_active:
                warnings.append(
                    f'OCP {ocp_version}: GPU operator constraint {configured} matched no eligible '
                    f'releases; update the constraint or wait for a compatible release'
                )
            else:
                warnings.append(
                    f'OCP {ocp_version}: maintenance GPU operator constraint {configured} matched '
                    f'no eligible releases; update or remove the maintenance entry'
                )

    return sorted(set(warnings))


def get_active_ocp_versions(ocp_releases: list, policies: dict[str, SupportPolicy]) -> list:
    """Get active OpenShift versions from a parsed policy map."""
    return [ocp for ocp in ocp_releases if policies[ocp].is_active]


def get_active_ocp_versions_from_support_matrix(
    ocp_releases: list,
    support_matrix: dict,
) -> list:
    """Get active OpenShift versions directly from a raw support matrix."""
    return [
        ocp for ocp in ocp_releases
        if get_ocp_support_config(ocp, support_matrix).get(CONFIG_STATUS) == STATUS_ACTIVE
    ]


def handle_master_bundle_changes(ocp_releases: list, policies: dict[str, SupportPolicy]) -> set[tuple]:
    """Generate tests for master bundle (gpu-main-latest) changes."""
    tests = set()
    active_ocp_versions = get_active_ocp_versions(ocp_releases, policies)

    # Test with newest active version
    for ocp_version in get_latest_versions(active_ocp_versions, 1):
        tests.add((ocp_version, VERSION_MASTER, None))

    # Test with oldest active version
    for ocp_version in get_earliest_versions(active_ocp_versions, 1):
        tests.add((ocp_version, VERSION_MASTER, None))

    return tests


def handle_ocp_version_changes(diffs: dict, ocp_releases: list, gpu_releases: list,
                               policies: dict[str, SupportPolicy]) -> set[tuple]:
    """Generate tests for OpenShift version changes (new patches)."""
    tests = set()

    for ocp_version in diffs.get(VERSION_OCP, {}):
        if ocp_version not in ocp_releases:
            logger.warning(
                f'OpenShift version "{ocp_version}" is not in the list of releases. '
                f'Check if there was an update to an old version.'
            )
            continue

        policy = policies[ocp_version]
        gpu_versions_config = policy.gpu_versions_config

        if gpu_versions_config:
            effective_gpu_releases = filter_gpu_releases(
                gpu_releases, policy.gpu_specifiers
            )
            logger.info(
                f'OCP {ocp_version}: filtered GPU releases by specifiers '
                f'{gpu_versions_config}: {effective_gpu_releases}')
            if not effective_gpu_releases:
                logger.warning(
                    f'OCP {ocp_version}: GPU operator specifiers {gpu_versions_config} '
                    f'matched none of the eligible releases {gpu_releases}'
                )
        elif policy.is_active:
            # Active OCP with no specifiers: test with all GPU releases
            effective_gpu_releases = gpu_releases
        else:
            # Maintenance with no specifiers: no tests
            effective_gpu_releases = []

        for gpu_version in effective_gpu_releases:
            tests.add((ocp_version, gpu_version, None))

    return tests


def handle_gpu_operator_changes(diffs: dict, ocp_releases: list, gpu_releases: list,
                                policies: dict[str, SupportPolicy],
                                gpu_catalog_entries: list[dict] | None = None) -> set[tuple]:
    """
    Generate tests for GPU operator version changes.

    Args:
        gpu_catalog_entries: Optional list of NVIDIA GPU operator catalog entries
                            to check availability. If provided and version is not
                            available, a warning comment will be included.

    Returns:
        Set of 3-tuples: (ocp_version, gpu_version, comment)
        - comment is None for normal tests
        - comment is a warning string if not available in catalog
    """
    tests = set()
    active_ocp_versions = get_active_ocp_versions(ocp_releases, policies)

    for gpu_version in diffs.get(VERSION_GPU_OPERATOR, {}):
        if gpu_version not in gpu_releases:
            logger.warning(
                f'GPU operator version "{gpu_version}" is not in the list of releases: {list(gpu_releases)}. '
                f'Check if there was an update to an old version.'
            )
            continue

        version = Version(gpu_version)
        for ocp_version in active_ocp_versions:
            policy = policies[ocp_version]
            if policy.gpu_specifiers and not any(
                version in specifier for specifier in policy.gpu_specifiers
            ):
                logger.info(
                    f'GPU operator {gpu_version} does not satisfy specifiers '
                    f'{policy.gpu_versions_config} '
                    f'for OCP {ocp_version} - skipping')
                continue

            comment = None

            # Check catalog availability if entries provided
            if gpu_catalog_entries:
                # Use full patch version for catalog check
                gpu_full_version = diffs[VERSION_GPU_OPERATOR][gpu_version]
                available = is_available_in_catalog_entries(gpu_catalog_entries, gpu_full_version, ocp_version)
                if not available:
                    comment = f"# WARNING: GPU {gpu_full_version} not in {ocp_version} catalog"
                    logger.warning(f"GPU {gpu_full_version} not available in OCP {ocp_version} catalog")

            tests.add((ocp_version, gpu_version, comment))

    return tests


def create_tests_matrix(diffs: dict, ocp_releases: list, gpu_releases: list,
                       policies: dict[str, SupportPolicy],
                       gpu_catalog_entries: list[dict] | None = None) -> set[tuple]:
    """
    Create test matrix based on version changes and support matrix.

    Rules:
    1. GPU main-latest changed: Test with newest/oldest active OCP versions
    2. OCP version changed: Active versions test with eligible GPU operators;
                           maintenance versions use configured GPU operator specifiers
    3. GPU operator changed: Test only with active OCP versions (maintenance is frozen)
                            Include warning comment if not available in catalog

    Args:
        gpu_catalog_entries: Optional NVIDIA GPU operator catalog entries for availability checking

    Returns:
        Set of 3-tuples: (ocp_version, gpu_version, comment)
        - comment is None for normal tests
        - comment is a string (e.g., warning) when additional context is needed
    """
    tests = set()

    if VERSION_GPU_MAIN_LATEST in diffs:
        tests.update(handle_master_bundle_changes(ocp_releases, policies))

    if VERSION_OCP in diffs:
        tests.update(handle_ocp_version_changes(diffs, ocp_releases, gpu_releases, policies))

    if VERSION_GPU_OPERATOR in diffs:
        tests.update(handle_gpu_operator_changes(
            diffs, ocp_releases, gpu_releases, policies, gpu_catalog_entries
        ))

    return tests


def find_untested_gpu_channels(
    diffs: dict,
    tests_commands: set[str],
    test_command_suffix: str = "",
) -> set[str]:
    """Return changed GPU channels that have no generated test command."""
    untested = set()
    for gpu_channel in diffs.get(VERSION_GPU_OPERATOR, {}):
        expected_suffix = (
            f"-nvidia-gpu-operator-e2e-{version2suffix(gpu_channel)}"
            f"{test_command_suffix}"
        )
        if not any(
            command.startswith("/test ") and command.endswith(expected_suffix)
            for command in tests_commands
        ):
            untested.add(gpu_channel)
    return untested


def create_tests_commands(diffs: dict, ocp_releases: list, gpu_releases: list,
                         policies: dict[str, SupportPolicy],
                         gpu_catalog_entries: list[dict] | None = None,
                         test_command_suffix: str = "") -> set[str]:
    """
    Create test commands from diffs.

    Args:
        gpu_catalog_entries: Optional NVIDIA GPU operator catalog entries for availability checking
        test_command_suffix: Suffix appended to test command job names

    Returns:
        Set of test command strings and comment strings (e.g., warnings)
    """
    tests_commands = set()
    tests = create_tests_matrix(
        diffs, ocp_releases, gpu_releases, policies, gpu_catalog_entries
    )

    for ocp_version, gpu_version, comment in tests:
        # Add comment if present (e.g., warning about catalog availability)
        if comment:
            tests_commands.add(comment)

        # Generate test command
        gpu_version_suffix = version2suffix(gpu_version)
        tests_commands.add(test_command_template.format(
            ocp_version=ocp_version, gpu_version=gpu_version_suffix, suffix=test_command_suffix))

    return tests_commands


def calculate_diffs(old_versions: dict, new_versions: dict, catalog_ocp_versions: dict | None = None,
                    support_matrix: dict | None = None, check_catalog: bool = False) -> tuple[dict, list[dict]]:
    """
    Calculate differences between old and new versions.

    Returns:
        Tuple of (diffs, gpu_catalog_entries) where gpu_catalog_entries are NVIDIA GPU
        operator catalog entries that can be used for warnings

    Catalog eligibility uses ``catalog_ocp_versions`` independently of the OCP
    versions selected for signed tests.
    """
    diffs = {}
    gpu_catalog_entries = []

    for key, value in new_versions.items():
        if isinstance(value, dict):
            logger.info(f'Comparing versions under "{key}"')
            sub_diff, _ = calculate_diffs(old_versions.get(key, {}), value)
            if sub_diff:
                diffs[key] = sub_diff
        else:
            if key not in old_versions or old_versions[key] != value:
                logger.info(f'Key "{key}" has changed: {old_versions.get(key)} > {value}')
                diffs[key] = value

    # Filter GPU operator diffs by catalog availability
    if check_catalog and VERSION_GPU_OPERATOR in diffs and catalog_ocp_versions and support_matrix:
        gpu_diffs = diffs[VERSION_GPU_OPERATOR]
        if gpu_diffs:
            filtered, gpu_catalog_entries = filter_new_gpu_versions_by_catalog(
                gpu_diffs,
                catalog_ocp_versions,
                support_matrix
            )
            if filtered:
                diffs[VERSION_GPU_OPERATOR] = filtered
            else:
                del diffs[VERSION_GPU_OPERATOR]

    return diffs, gpu_catalog_entries


def version2suffix(v: str):
    return v if v == VERSION_MASTER else f'{v.replace(".", "-")}-x'


def filter_new_gpu_versions_by_catalog(
    gpu_diffs: dict,
    catalog_ocp_versions: dict,
    support_matrix: dict
) -> tuple[dict, list[dict]]:
    """
    Filter out new GPU versions that aren't in any active OCP catalog.

    Catalog eligibility is evaluated against ``catalog_ocp_versions``, which callers
    should populate with raw active OCP minors even when signed test selection is
    filtered to an empty effective map.

    Returns:
        Tuple of (filtered_diffs, gpu_catalog_entries) where gpu_catalog_entries are
        NVIDIA GPU operator catalog entries that can be used to check availability
    """
    if not gpu_diffs:
        return gpu_diffs, []

    ocp_releases = list(catalog_ocp_versions.keys())
    active_ocp_versions = get_active_ocp_versions_from_support_matrix(
        ocp_releases, support_matrix
    )

    # If there are no active OCP versions, keep all new GPU versions as-is
    if not active_ocp_versions:
        logger.info('No active OCP versions - skipping catalog availability check')
        return gpu_diffs, []

    # Fetch GPU operator catalog entries using FULL patch versions
    full_patch_versions = [gpu_diffs[v] for v in gpu_diffs.keys()]
    logger.info(f'Checking catalog availability for {len(gpu_diffs)} new GPU version(s)')
    gpu_catalog_entries = fetch_gpu_operator_catalog_entries(
        gpu_versions=full_patch_versions,
        ocp_versions=active_ocp_versions,
        operator_package="gpu-operator-certified"
    )

    # Filter out versions not in any catalog
    filtered_diffs = {}
    for gpu_version, gpu_full_version in gpu_diffs.items():
        available_in_any = any(
            is_available_in_catalog_entries(gpu_catalog_entries, gpu_full_version, ocp)
            for ocp in active_ocp_versions
        )

        if not available_in_any:
            logger.warning(
                f'GPU operator {gpu_full_version} not available in any active OCP catalog - '
                f'excluding from versions.json (will retry next run)'
            )
        else:
            filtered_diffs[gpu_version] = gpu_full_version

    return filtered_diffs, gpu_catalog_entries


def get_gpu_releases_for_tests(final_versions: dict, latest_gpu_channels: list[str]) -> list[str]:
    """Get the latest two tracked channels that are still eligible for new tests."""
    tracked_gpu_channels = set(final_versions[VERSION_GPU_OPERATOR]) & set(latest_gpu_channels)
    return get_latest_versions(list(tracked_gpu_channels), 2)


def apply_diffs(old_versions: dict, diffs: dict) -> dict:
    """Apply diffs to old versions to create updated versions."""
    updated = dict(old_versions)
    for key, value in diffs.items():
        if isinstance(value, dict) and key in updated and isinstance(updated[key], dict):
            # Recursively apply nested diffs
            updated[key] = apply_diffs(updated[key], value)
        else:
            updated[key] = value
    return updated



def main():
    settings = Settings()
    sha = get_sha(settings)
    gpu_versions = get_operator_versions(settings)
    raw_ocp_versions = fetch_ocp_versions(settings)

    if os.getenv("ENABLE_DRIVER_FILTERING", "false").lower() == "true":
        effective_path = os.getenv("EFFECTIVE_OCP_VERSIONS_FILE")
        if not effective_path:
            raise ValueError("EFFECTIVE_OCP_VERSIONS_FILE must be specified")
        effective_ocp_versions = load_effective_ocp_versions(effective_path)
        unknown_minors = sorted(set(effective_ocp_versions) - set(raw_ocp_versions))
        if unknown_minors:
            raise ValueError(
                f"effective OCP versions contain unknown minors: {', '.join(unknown_minors)}"
            )
        ocp_versions = effective_ocp_versions
        logger.info(
            "Using %d effective OCP version(s) after signed-driver filtering",
            len(ocp_versions),
        )

        if not ocp_versions:
            logger.info("No effective OCP versions; skipping catalog check and version update")
            config_warnings = []
            if settings.allowed_ocp_versions and not raw_ocp_versions:
                config_warnings.append(
                    f'No OpenShift versions match allowed_ocp_versions '
                    f'"{settings.allowed_ocp_versions}"; update the allow-list'
                )
            save_config_warnings(config_warnings, settings.warnings_file_path)
            save_tests_commands(set(), settings.tests_to_trigger_file_path)
            return
    else:
        ocp_versions = raw_ocp_versions

    # Version tracking exists to decide which tests to trigger. Only the latest
    # GPU Operator channels are eligible for new tests, so historical channels
    # are not compared or backfilled into the version matrix.
    latest_gpu_channels = get_latest_versions(list(gpu_versions), 2)
    gpu_versions = {
        channel: gpu_versions[channel]
        for channel in latest_gpu_channels
    }

    ocp_releases = list(ocp_versions.keys())
    policies = build_support_policies(
        ocp_releases,
        settings.support_matrix,
        settings.support_policies
    )

    new_versions = {
        VERSION_GPU_MAIN_LATEST: sha,
        VERSION_GPU_OPERATOR: gpu_versions,
        VERSION_OCP: ocp_versions
    }

    with open(settings.version_file_path, "r") as json_f:
        old_versions = json.load(json_f)

        # Catalog eligibility uses raw active minors; test selection uses effective minors.
        diffs, gpu_catalog_entries = calculate_diffs(
            old_versions,
            new_versions,
            catalog_ocp_versions=raw_ocp_versions,
            support_matrix=settings.support_matrix,
            check_catalog=settings.check_catalog_availability
        )

    # Apply filtered diffs to get final versions
    final_versions = apply_diffs(old_versions, diffs)

    # Use final_versions (after catalog filtering) instead of raw gpu_versions
    # to ensure warnings and tests reflect versions actually tracked in versions.json.
    gpu_releases = get_gpu_releases_for_tests(final_versions, latest_gpu_channels)

    config_warnings = collect_config_warnings(
        ocp_releases,
        gpu_releases,
        policies
    )
    if settings.allowed_ocp_versions and not ocp_releases:
        config_warnings.append(
            f'No OpenShift versions match allowed_ocp_versions '
            f'"{settings.allowed_ocp_versions}"; update the allow-list'
        )
    save_config_warnings(config_warnings, settings.warnings_file_path)

    if not diffs:
        logger.info("No version changes detected; leaving version file unchanged")
        save_tests_commands(set(), settings.tests_to_trigger_file_path)
        return

    # Parse every consumed constraint and build test commands before changing
    # tracked state. A configuration error must not update versions.json and
    # leave the run without test commands.
    tests_commands = create_tests_commands(
        diffs,
        ocp_releases,
        gpu_releases,
        policies,
        gpu_catalog_entries,
        test_command_suffix=settings.test_command_suffix
    )

    untested_gpu_channels = find_untested_gpu_channels(
        diffs, tests_commands, settings.test_command_suffix
    )
    if untested_gpu_channels:
        logger.info(
            "No test command generated for GPU channel(s) %s; keeping previous value(s)",
            ", ".join(sorted(untested_gpu_channels)),
        )
        writable_diffs = dict(diffs)
        writable_diffs[VERSION_GPU_OPERATOR] = {
            channel: version
            for channel, version in diffs[VERSION_GPU_OPERATOR].items()
            if channel not in untested_gpu_channels
        }
        if not writable_diffs[VERSION_GPU_OPERATOR]:
            del writable_diffs[VERSION_GPU_OPERATOR]
        final_versions = apply_diffs(old_versions, writable_diffs)

    if not any(command.startswith("/test ") for command in tests_commands):
        logger.info("No test commands generated; leaving version file unchanged")
        save_tests_commands(set(), settings.tests_to_trigger_file_path)
        return

    with open(settings.version_file_path, "w") as json_f:
        json.dump(final_versions, json_f, indent=4)
        json_f.write("\n")

    save_tests_commands(tests_commands, settings.tests_to_trigger_file_path)


if __name__ == '__main__':
    main()
