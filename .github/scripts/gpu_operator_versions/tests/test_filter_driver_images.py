import json
import os
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

from gpu_operator_versions.filter_driver_images import main, project_ocp_versions


def _release_info_fixture(patch_version, architecture):
    return {
        "version": patch_version,
        "architecture": architecture,
        "kernel_version": "5.14.0-1.el9_4.x86_64",
        "rhel_version": "9.4",
        "os_stream": "rhel-coreos",
        "source": "fixture",
        "source_url": "https://example.invalid/release",
    }


class FilterDriverImagesTests(unittest.TestCase):
    def test_missing_raw_patch_skips_ocp_minor(self):
        with patch(
            "gpu_operator_versions.filter_driver_images.release_info",
            side_effect=_release_info_fixture,
        ), patch(
            "gpu_operator_versions.filter_driver_images.find_gpu_drivers_batch",
            return_value={"5.14.0-1.el9_4.x86_64": []},
        ):
            effective, delayed = project_ocp_versions(
                {"4.22": "4.22.23"},
                "amd64",
            )

        self.assertEqual(effective, {})
        self.assertEqual(len(delayed), 1)
        self.assertEqual(delayed[0]["raw_ocp_patch"], "4.22.23")

    def test_available_raw_patch_is_not_delayed(self):
        with patch(
            "gpu_operator_versions.filter_driver_images.release_info",
            side_effect=_release_info_fixture,
        ), patch(
            "gpu_operator_versions.filter_driver_images.find_gpu_drivers_batch",
            return_value={"5.14.0-1.el9_4.x86_64": ["580.178.04"]},
        ):
            effective, delayed = project_ocp_versions(
                {"4.22": "4.22.23"},
                "amd64",
            )

        self.assertEqual(effective, {"4.22": "4.22.23"})
        self.assertEqual(delayed, [])

    def test_rc_patch_uses_availability_result(self):
        kernel_423 = "5.14.0-1.el9_4.x86_64"
        kernel_51 = "5.14.0-2.el9_4.x86_64"

        def mock_release_info(patch_version, architecture):
            kv = kernel_423 if patch_version == "4.23.0-rc.0" else kernel_51
            return {
                "version": patch_version,
                "architecture": architecture,
                "kernel_version": kv,
                "rhel_version": "9.4",
                "os_stream": "rhel-coreos",
                "source": "fixture",
                "source_url": "https://example.invalid/release",
            }

        with patch(
            "gpu_operator_versions.filter_driver_images.release_info",
            side_effect=mock_release_info,
        ), patch(
            "gpu_operator_versions.filter_driver_images.find_gpu_drivers_batch",
            return_value={kernel_423: [], kernel_51: ["580.178.04"]},
        ):
            effective, delayed = project_ocp_versions(
                {"4.23": "4.23.0-rc.0", "5.1": "5.1.0-rc.0"},
                "amd64",
            )

        self.assertEqual(effective, {"5.1": "5.1.0-rc.0"})
        self.assertEqual(len(delayed), 1)
        self.assertEqual(delayed[0]["raw_ocp_patch"], "4.23.0-rc.0")

    def test_lookup_error_fails_projection(self):
        with patch(
            "gpu_operator_versions.filter_driver_images.release_info",
            side_effect=RuntimeError("public release metadata lookup failed"),
        ):
            with self.assertRaisesRegex(RuntimeError, "public release metadata lookup failed"):
                project_ocp_versions(
                    {"4.22": "4.22.23"},
                    "amd64",
                )

    def test_main_checks_available_maintenance_minor(self):
        raw_versions = {"4.20": "4.20.49", "4.21": "4.21.45"}
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            settings_file = root / "settings.json"
            effective_file = root / "effective.json"
            delayed_file = root / "delayed.json"
            settings_file.write_text(json.dumps({
                "openshift_support": {
                    "4.20": {
                        "status": "maintenance",
                        "gpu_operator_versions": ["==26.3"],
                    },
                },
                "allowed_ocp_versions": ">=4.20",
            }))
            environment = {
                "VERSION_FILE_PATH": str(root / "versions.json"),
                "TEST_TO_TRIGGER_FILE_PATH": str(root / "tests.txt"),
                "SETTINGS_FILE_PATH": str(settings_file),
                "EFFECTIVE_OCP_VERSIONS_FILE": str(effective_file),
                "DELAYED_DRIVER_IMAGES_FILE": str(delayed_file),
            }
            info = {
                "kernel_version": "5.14.0-1.el9_6.x86_64",
                "rhel_version": "9.6",
                "os_stream": "rhel-coreos",
                "source": "fixture",
                "source_url": "https://example.invalid/release",
            }

            with patch.dict(os.environ, environment), patch(
                "gpu_operator_versions.filter_driver_images.fetch_ocp_versions",
                return_value=raw_versions,
            ), patch(
                "gpu_operator_versions.filter_driver_images.release_info",
                side_effect=lambda patch_version, architecture: {
                    **info, "version": patch_version,
                },
            ), patch(
                "gpu_operator_versions.filter_driver_images.find_gpu_drivers_batch",
                return_value={"5.14.0-1.el9_6.x86_64": ["580.1"]},
            ) as find_batch:
                main()

            self.assertEqual(json.loads(effective_file.read_text()), raw_versions)
            self.assertEqual(json.loads(delayed_file.read_text())["delayed"], [])
            self.assertEqual(find_batch.call_count, 1)


if __name__ == "__main__":
    unittest.main()
