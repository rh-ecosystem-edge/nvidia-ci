import json
import os
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

from packaging.specifiers import InvalidSpecifier

from gpu_operator_versions.settings import Settings


class TestSettings(unittest.TestCase):
    """Validation of the support matrix consumed by update_versions."""

    def load_settings(self, support_matrix):
        with tempfile.TemporaryDirectory() as temp_dir:
            settings_file = Path(temp_dir) / "settings.json"
            settings_file.write_text(json.dumps(support_matrix))
            environment = {
                "VERSION_FILE_PATH": str(Path(temp_dir) / "versions.json"),
                "TEST_TO_TRIGGER_FILE_PATH": str(Path(temp_dir) / "tests.txt"),
                "SETTINGS_FILE_PATH": str(settings_file),
            }
            with patch.dict(os.environ, environment, clear=True):
                return Settings()

    def test_valid_support_matrix(self):
        settings = self.load_settings({
            "openshift_support": {
                "5.0": {
                    "status": "active",
                    "gpu_operator_versions": [">=26.7"]
                }
            },
            "defaults": {"unlisted_versions": {"status": "active"}},
            "allowed_ocp_versions": ">=4.20"
        })

        self.assertEqual(settings.allowed_ocp_versions, ">=4.20")

    def test_invalid_gpu_specifier_propagates(self):
        with self.assertRaises(InvalidSpecifier):
            self.load_settings({
                "openshift_support": {
                    "5.0": {
                        "status": "active",
                        "gpu_operator_versions": ["=>26.7"]
                    }
                }
            })

    def test_unsupported_gpu_versions_type_is_rejected(self):
        with self.assertRaisesRegex(ValueError, "list of PEP 440 specifier"):
            self.load_settings({
                "openshift_support": {
                    "5.0": {"status": "active", "gpu_operator_versions": 26.7}
                }
            })

    def test_unknown_status_is_rejected(self):
        with self.assertRaisesRegex(ValueError, "status must be"):
            self.load_settings({
                "openshift_support": {
                    "5.0": {"status": "disabled", "gpu_operator_versions": [">=26.7"]}
                }
            })


if __name__ == "__main__":
    unittest.main()
