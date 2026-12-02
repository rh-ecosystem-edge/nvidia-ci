import json
import unittest
from unittest.mock import patch

from gpu_operator_versions import driver_images


class DriverImageTests(unittest.TestCase):
    def test_release_payload_maps_architecture(self):
        self.assertEqual(
            driver_images.release_payload("4.22.2", "arm64"),
            "quay.io/openshift-release-dev/ocp-release:4.22.2-aarch64",
        )

    def test_find_gpu_drivers_filters_and_deduplicates(self):
        tags = [
            "550.90.07-5.14.0-1.el9_4.x86_64-rhel9.4-amd64",
            "550-5.14.0-1.el9_4.x86_64-rhel9.4-amd64",
            "580.178.04-5.14.0-1.el9_4.x86_64-rhel9.4-amd64",
            "580.178.04-5.14.0-999.el9_4.x86_64-rhel9.4-amd64",
            "580.178.04-5.14.0-1.el9_4.aarch64-rhel9.4-arm64",
            "invalid",
        ]
        with patch.object(driver_images, "_run", return_value=json.dumps({"Tags": tags})):
            drivers = driver_images.find_gpu_drivers(
                "nvidia/gpu-driver-rhel9", "auth", "5.14.0-1.el9_4.x86_64", "amd64"
            )
        self.assertEqual(
            [item["driver_version"] for item in drivers],
            ["550.90.07", "580.178.04"],
        )

    def test_check_driver_availability_uses_dtk_metadata(self):
        with patch.object(driver_images, "release_info", return_value={
            "version": "4.22.2", "toolkit": "quay.io/toolkit@sha256:a"
        }), patch.object(driver_images, "dtk_labels", return_value={
            "KERNEL_VERSION": "5.14.0-1.el9_4.x86_64", "RHEL_VERSION": "9.4"
        }), patch.object(driver_images, "find_gpu_drivers", return_value=[
            {"driver_version": "550.90.07"}
        ]) as find:
            result = driver_images.check_driver_availability("payload", "amd64", "auth")
        self.assertTrue(result["available"])
        self.assertEqual(result["gpu_repository"], "nvidia/gpu-driver-rhel9")
        self.assertEqual(result["driver_versions"], ["550.90.07"])
        self.assertEqual(
            find.call_args.args[:3],
            ("nvidia/gpu-driver-rhel9", "auth", "5.14.0-1.el9_4.x86_64"),
        )

    def test_command_failure_is_not_converted_to_empty_data(self):
        with patch.object(driver_images, "_run", side_effect=RuntimeError("registry unavailable")):
            with self.assertRaisesRegex(RuntimeError, "registry unavailable"):
                driver_images.find_gpu_drivers("repo", "auth", "kernel", "amd64")


if __name__ == "__main__":
    unittest.main()
