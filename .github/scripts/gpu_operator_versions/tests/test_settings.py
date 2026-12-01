import json
import os
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

from packaging.specifiers import InvalidSpecifier, SpecifierSet
from packaging.version import Version

from gpu_operator_versions.settings import Settings


class TestSettings(unittest.TestCase):
    """Validation of the support matrix consumed by update_versions."""

    def load_settings(self, support_matrix, extra_environment=None):
        with tempfile.TemporaryDirectory() as temp_dir:
            settings_file = Path(temp_dir) / "settings.json"
            settings_file.write_text(json.dumps(support_matrix))
            environment = {
                "VERSION_FILE_PATH": str(Path(temp_dir) / "versions.json"),
                "TEST_TO_TRIGGER_FILE_PATH": str(Path(temp_dir) / "tests.txt"),
                "SETTINGS_FILE_PATH": str(settings_file),
            }
            if extra_environment:
                environment.update(extra_environment)
            with patch.dict(os.environ, environment, clear=True):
                return Settings()

    def test_valid_support_matrix(self):
        settings = self.load_settings({
            "openshift_support": {
                "5.0": {
                    "gpu_operator_versions": [">=26.7"]
                }
            },
            "allowed_ocp_versions": ">=4.20"
        })

        self.assertEqual(settings.allowed_ocp_versions, ">=4.20")
        self.assertIsInstance(settings.allowed_ocp_specifiers, SpecifierSet)
        self.assertIn(Version("4.20"), settings.allowed_ocp_specifiers)
        self.assertEqual(settings.request_timeout_sec, 30)
        self.assertTrue(settings.warnings_file_path.endswith("tests.txt.warnings"))

        policy = settings.support_policies["5.0"]
        self.assertTrue(policy.is_active)
        self.assertEqual(policy.gpu_versions_config, (">=26.7",))
        self.assertIn(Version("26.7"), policy.gpu_specifiers[0])

    def test_removed_environment_fallbacks_are_ignored(self):
        """Removed env fallbacks must not override internal behavior."""
        settings = self.load_settings(
            {"openshift_support": {}},
            {
                "OCP_ALLOWED_VERSIONS": ">=9.0",
                "REQUEST_TIMEOUT_SECONDS": "99",
                "WARNINGS_FILE_PATH": "/tmp/should-not-be-used",
            },
        )

        self.assertEqual(settings.allowed_ocp_versions, "")
        self.assertEqual(settings.request_timeout_sec, 30)
        self.assertTrue(settings.warnings_file_path.endswith("tests.txt.warnings"))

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
