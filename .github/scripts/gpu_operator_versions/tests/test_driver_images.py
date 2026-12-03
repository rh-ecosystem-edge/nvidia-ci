import json
import unittest
from types import SimpleNamespace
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
                "nvidia/gpu-driver-rhel9",
                "auth",
                "5.14.0-1.el9_4.x86_64",
                "amd64",
            )

        self.assertEqual(
            [item["driver_version"] for item in drivers],
            ["550.90.07", "580.178.04"],
        )

    def test_no_matching_tags_is_unavailable_not_an_error(self):
        with patch.object(driver_images, "release_info", return_value={
            "version": "4.22.2",
            "toolkit": "quay.io/toolkit@sha256:a",
        }), patch.object(driver_images, "dtk_labels", return_value={
            "KERNEL_VERSION": "5.14.0-1.el9_4.x86_64",
            "RHEL_VERSION": "9.4",
        }), patch.object(
            driver_images, "find_gpu_drivers", return_value=[]
        ) as find:
            result = driver_images.check_driver_availability("payload", "amd64", "auth")

        self.assertFalse(result["available"])
        self.assertEqual(result["gpu_repository"], "nvidia/gpu-driver-rhel9")
        self.assertEqual(
            find.call_args.args[:3],
            ("nvidia/gpu-driver-rhel9", "auth", "5.14.0-1.el9_4.x86_64"),
        )

    def test_registry_failure_propagates(self):
        with patch.object(
            driver_images,
            "_run",
            side_effect=RuntimeError("registry authentication failed"),
        ):
            with self.assertRaisesRegex(RuntimeError, "registry authentication failed"):
                driver_images.find_gpu_drivers("repo", "auth", "kernel", "amd64")

    def test_command_error_does_not_expose_arguments(self):
        result = SimpleNamespace(returncode=1, stderr="lookup failed")
        with patch.object(
            driver_images,
            "subprocess",
        ) as subprocess_module:
            subprocess_module.run.return_value = result
            with self.assertRaises(RuntimeError) as context:
                driver_images._run(["skopeo", "--password", "secret-value"])

        message = str(context.exception)
        self.assertIn("command skopeo failed", message)
        self.assertNotIn("--password", message)
        self.assertNotIn("secret-value", message)

    def test_invalid_tag_json_fails(self):
        with patch.object(driver_images, "_run", return_value="{invalid"):
            with self.assertRaisesRegex(ValueError, "could not parse tags"):
                driver_images.find_gpu_drivers("repo", "auth", "kernel", "amd64")


if __name__ == "__main__":
    unittest.main()
