import os
import json
from pathlib import Path

from packaging.specifiers import InvalidSpecifier, SpecifierSet

class Settings:
    ignored_ocp_versions: str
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

        # Load support matrix
        self.support_matrix = self._load_support_matrix()

        # Get ignored_ocp_versions from support matrix or fall back to env var
        raw = self.support_matrix.get(
            "ignored_ocp_versions",
            os.getenv("OCP_IGNORED_VERSIONS", "")
        ).strip()
        try:
            SpecifierSet(raw)
        except InvalidSpecifier as e:
            raise ValueError(
                f'Invalid ignored_ocp_versions specifier "{raw}": {e}'
            ) from e
        self.ignored_ocp_versions = raw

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

