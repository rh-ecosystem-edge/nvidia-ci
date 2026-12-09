import json
import os
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

from gpu_operator_versions.filter_driver_images import main, project_ocp_versions


def availability(available):
    return {
        "release_version": "4.22.22",
        "kernel_version": "5.14.0-1.el9_4.x86_64",
        "rhel_version": "9.4",
        "os_stream": "rhel-coreos",
        "gpu_repository": "nvidia/gpu-driver-rhel9",
        "driver_versions": ["580.178.04"] if available else [],
        "available": available,
    }


class FilterDriverImagesTests(unittest.TestCase):
    def checker(self, available_by_patch):
        def check(ocp_patch, architecture):
            self.assertEqual(architecture, "amd64")
            return availability(available_by_patch[ocp_patch])

        return check

    def test_missing_raw_patch_skips_ocp_minor(self):
        effective, delayed = project_ocp_versions(
            {"4.22": "4.22.23"},
            "amd64",
            self.checker({"4.22.23": False, "4.22.22": True}),
        )

        self.assertEqual(effective, {})
        self.assertEqual(len(delayed), 1)
        self.assertEqual(delayed[0]["raw_ocp_patch"], "4.22.23")

    def test_available_raw_patch_is_not_delayed(self):
        effective, delayed = project_ocp_versions(
            {"4.22": "4.22.23"},
            "amd64",
            self.checker({"4.22.23": True}),
        )

        self.assertEqual(effective, {"4.22": "4.22.23"})
        self.assertEqual(delayed, [])

    def test_rc_patch_uses_availability_result(self):
        effective, delayed = project_ocp_versions(
            {"4.23": "4.23.0-rc.0", "5.1": "5.1.0-rc.0"},
            "amd64",
            self.checker({"4.23.0-rc.0": False, "5.1.0-rc.0": True}),
        )

        self.assertEqual(effective, {"5.1": "5.1.0-rc.0"})
        self.assertEqual(len(delayed), 1)
        self.assertEqual(delayed[0]["raw_ocp_patch"], "4.23.0-rc.0")

    def test_lookup_error_fails_projection(self):
        def failing_checker(ocp_patch, architecture):
            raise RuntimeError("public release metadata lookup failed")

        with self.assertRaisesRegex(RuntimeError, "public release metadata lookup failed"):
            project_ocp_versions(
                {"4.22": "4.22.23"},
                "amd64",
                failing_checker,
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
            release_info = {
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
                "gpu_operator_versions.driver_images.release_info",
                side_effect=lambda patch_version, architecture: {
                    **release_info, "version": patch_version,
                },
            ), patch(
                "gpu_operator_versions.driver_images.find_gpu_drivers",
                return_value=[{"driver_version": "580.1"}],
            ) as find_drivers:
                main()

            self.assertEqual(json.loads(effective_file.read_text()), raw_versions)
            self.assertEqual(json.loads(delayed_file.read_text())["delayed"], [])
            self.assertEqual(find_drivers.call_count, 2)


if __name__ == "__main__":
    unittest.main()
