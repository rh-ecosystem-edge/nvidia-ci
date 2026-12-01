import os
import json
from dataclasses import dataclass
from pathlib import Path

from packaging.specifiers import SpecifierSet


REQUEST_TIMEOUT_SECONDS = 30

STATUS_ACTIVE = "active"
STATUS_MAINTENANCE = "maintenance"

CONFIG_STATUS = "status"
CONFIG_GPU_OPERATOR_VERSIONS = "gpu_operator_versions"
CONFIG_OPENSHIFT_SUPPORT = "openshift_support"


@dataclass(frozen=True)
class SupportPolicy:
    """Normalized support policy for one OpenShift version."""

    status: str
    gpu_versions_config: tuple[str, ...]
    gpu_specifiers: tuple[SpecifierSet, ...]

    @property
    def is_active(self) -> bool:
        return self.status == STATUS_ACTIVE


def get_ocp_support_config(ocp_version: str, support_matrix: dict) -> dict:
    """Get and normalize support configuration for an OpenShift version."""
    ocp_support = support_matrix.get(CONFIG_OPENSHIFT_SUPPORT, {})
    if not isinstance(ocp_support, dict):
        raise ValueError(f"{CONFIG_OPENSHIFT_SUPPORT} must be an object")

    if ocp_version not in ocp_support:
        return {CONFIG_STATUS: STATUS_ACTIVE}

    config = ocp_support[ocp_version]
    location = f"{CONFIG_OPENSHIFT_SUPPORT}.{ocp_version}"
    if not isinstance(config, dict):
        raise ValueError(f"{location} must be an object")

    status = config.get(CONFIG_STATUS, STATUS_ACTIVE)
    if status not in (STATUS_ACTIVE, STATUS_MAINTENANCE):
        raise ValueError(
            f"{location}.{CONFIG_STATUS} must be '{STATUS_ACTIVE}' or "
            f"'{STATUS_MAINTENANCE}', got {status!r}"
        )
    return {**config, CONFIG_STATUS: status}


def parse_gpu_operator_specifiers(ocp_config: dict) -> list[SpecifierSet]:
    """Parse a support entry's GPU operator specifier list (OR semantics)."""
    values = ocp_config.get(CONFIG_GPU_OPERATOR_VERSIONS, [])
    if not isinstance(values, list) or not all(isinstance(value, str) for value in values):
        raise ValueError(
            f"{CONFIG_GPU_OPERATOR_VERSIONS} must be a list of PEP 440 specifier strings"
        )

    return [SpecifierSet(value, prereleases=True) for value in values]


def build_explicit_support_policies(support_matrix: dict) -> dict[str, SupportPolicy]:
    """Validate and parse each explicit support entry once."""
    if not isinstance(support_matrix, dict):
        raise ValueError("settings file must contain a JSON object")

    policies = {}
    openshift_support = support_matrix.get(CONFIG_OPENSHIFT_SUPPORT, {})
    if not isinstance(openshift_support, dict):
        raise ValueError(f"{CONFIG_OPENSHIFT_SUPPORT} must be an object")

    for ocp_version in openshift_support:
        config = get_ocp_support_config(ocp_version, support_matrix)
        values = config.get(CONFIG_GPU_OPERATOR_VERSIONS, [])
        if not isinstance(values, list) or not all(isinstance(value, str) for value in values):
            raise ValueError(
                f"{CONFIG_OPENSHIFT_SUPPORT}.{ocp_version}.{CONFIG_GPU_OPERATOR_VERSIONS} "
                "must be a list of PEP 440 specifier strings"
            )
        policies[ocp_version] = SupportPolicy(
            status=config[CONFIG_STATUS],
            gpu_versions_config=tuple(values),
            gpu_specifiers=tuple(parse_gpu_operator_specifiers(config)),
        )
    return policies


def build_support_policies(
    ocp_releases: list,
    support_matrix: dict,
    explicit_policies: dict[str, SupportPolicy] | None = None,
) -> dict[str, SupportPolicy]:
    """Build the shared policy map for the actual OpenShift release set."""
    if explicit_policies is None:
        explicit_policies = build_explicit_support_policies(support_matrix)

    default_policy = SupportPolicy(STATUS_ACTIVE, (), ())
    return {
        ocp_version: explicit_policies.get(ocp_version, default_policy)
        for ocp_version in ocp_releases
    }


class Settings:
    allowed_ocp_versions: str
    allowed_ocp_specifiers: SpecifierSet
    warnings_file_path: str
    version_file_path: str
    tests_to_trigger_file_path: str
    settings_file_path: str
    request_timeout_sec: int
    support_matrix: dict
    support_policies: dict[str, SupportPolicy]
    check_catalog_availability: bool
    test_command_suffix: str

    def __init__(self):
        self.version_file_path = os.getenv("VERSION_FILE_PATH")
        self.tests_to_trigger_file_path = os.getenv("TEST_TO_TRIGGER_FILE_PATH")
        self.request_timeout_sec = REQUEST_TIMEOUT_SECONDS
        self.check_catalog_availability = os.getenv("CHECK_CATALOG_AVAILABILITY", "false").lower() == "true"
        self.test_command_suffix = os.getenv("TEST_COMMAND_SUFFIX", "")

        # Settings file can be specified via env var or defaults to settings.json in same directory
        self.settings_file_path = os.getenv(
            "SETTINGS_FILE_PATH",
            str(Path(__file__).parent / "settings.json")
        )

        if not self.version_file_path:
            raise ValueError("VERSION_FILE_PATH must be specified")
        if not self.tests_to_trigger_file_path:
            raise ValueError("TEST_TO_TRIGGER_FILE_PATH must be specified")

        # Load and validate the support matrix before any remote calls or file
        # updates. A malformed matrix must fail the run with a clear error.
        self.support_matrix = self._load_support_matrix()
        self.support_policies = build_explicit_support_policies(self.support_matrix)

        raw = self.support_matrix.get("allowed_ocp_versions", "")
        if not isinstance(raw, str):
            raise ValueError("allowed_ocp_versions must be a string")
        raw = raw.strip()
        # Parse once and retain both the raw value for messages and the parsed
        # specifier set for selection.
        self.allowed_ocp_specifiers = SpecifierSet(raw, prereleases=True)
        self.allowed_ocp_versions = raw

        self.warnings_file_path = f"{self.tests_to_trigger_file_path}.warnings"

    def _load_support_matrix(self) -> dict:
        """Load the OpenShift support matrix configuration."""
        try:
            with open(self.settings_file_path, 'r') as f:
                return json.load(f)
        except FileNotFoundError as e:
            raise FileNotFoundError(
                f"Settings file not found: {self.settings_file_path}. "
                f"This file is required to determine which OpenShift versions are in maintenance mode "
                f"and which tests should be generated. Please ensure the file exists."
            ) from e

