import os
import json
from pathlib import Path

from packaging.specifiers import SpecifierSet


class Settings:
    allowed_ocp_versions: str
    config_warnings_file_path: str
    version_file_path: str
    tests_to_trigger_file_path: str
    settings_file_path: str
    request_timeout_sec: int
    support_matrix: dict
    check_catalog_availability: bool
    test_command_suffix: str

    def __init__(self):
        self.version_file_path = os.getenv("VERSION_FILE_PATH")
        self.tests_to_trigger_file_path = os.getenv("TEST_TO_TRIGGER_FILE_PATH")
        self.request_timeout_sec = int(os.getenv("REQUEST_TIMEOUT_SECONDS", 30))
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
        self._validate_support_matrix()

        # Get allowed_ocp_versions from support matrix or fall back to env var.
        raw = self.support_matrix.get(
            "allowed_ocp_versions",
            os.getenv("OCP_ALLOWED_VERSIONS", "")
        )
        if not isinstance(raw, str):
            raise ValueError("allowed_ocp_versions must be a string")
        raw = raw.strip()
        # Let packaging.InvalidSpecifier propagate with its original message.
        SpecifierSet(raw, prereleases=True)
        self.allowed_ocp_versions = raw

        self.config_warnings_file_path = os.getenv(
            "CONFIG_WARNINGS_FILE_PATH",
            str(Path(self.tests_to_trigger_file_path).with_suffix(".warnings"))
        )

    def _validate_support_matrix(self) -> None:
        """Validate every support-matrix entry that update_versions consumes."""
        if not isinstance(self.support_matrix, dict):
            raise ValueError("settings file must contain a JSON object")

        openshift_support = self.support_matrix.get("openshift_support", {})
        if not isinstance(openshift_support, dict):
            raise ValueError("openshift_support must be an object")

        for ocp_version, config in openshift_support.items():
            self._validate_support_entry(f"openshift_support.{ocp_version}", config)

        defaults = self.support_matrix.get("defaults", {})
        if not isinstance(defaults, dict):
            raise ValueError("defaults must be an object")

        unlisted_versions = defaults.get("unlisted_versions")
        if unlisted_versions is not None:
            self._validate_support_entry("defaults.unlisted_versions", unlisted_versions)

    def _validate_support_entry(self, location: str, config: object) -> None:
        if not isinstance(config, dict):
            raise ValueError(f"{location} must be an object")

        status = config.get("status")
        if status not in ("active", "maintenance"):
            raise ValueError(f"{location}.status must be 'active' or 'maintenance', got {status!r}")

        gpu_versions = config.get("gpu_operator_versions", [])
        if not isinstance(gpu_versions, list) or not all(
            isinstance(specifier, str) for specifier in gpu_versions
        ):
            raise ValueError(
                f"{location}.gpu_operator_versions must be a list of PEP 440 specifier strings"
            )

        for specifier in gpu_versions:
            # Let packaging.InvalidSpecifier propagate with its original message.
            SpecifierSet(specifier, prereleases=True)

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

