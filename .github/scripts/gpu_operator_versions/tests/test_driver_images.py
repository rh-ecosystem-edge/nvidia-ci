import unittest
from types import SimpleNamespace
from unittest.mock import patch

import requests

from gpu_operator_versions import driver_images


def response(payload):
    return SimpleNamespace(
        raise_for_status=lambda: None,
        json=lambda: payload,
    )


def pyxis_image(driver_version, kernel, arch, tag, repository="nvidia/gpu-driver-rhel9"):
    return {
        "parsed_data": {
            "labels": [
                {"name": "driver_version", "value": driver_version},
                {"name": "kernel_version", "value": kernel},
                {"name": "arch", "value": arch},
            ]
        },
        "repositories": [
            {
                "repository": repository,
                "tags": [{"name": tag}],
            }
        ],
    }


class DriverImageTests(unittest.TestCase):
    def test_release_controller_url_maps_architecture_and_stream(self):
        self.assertEqual(
            driver_images.release_controller_url("4.22.2", "arm64"),
            "https://arm64.ocp.releases.ci.openshift.org/api/v1/"
            "releasestream/4-stable/release/4.22.2",
        )

    def test_release_info_selects_default_rhel_coreos_stream_for_ocp_4(self):
        release = {
            "name": "4.22.24",
            "nodeImageStreams": [
                {
                    "name": "Red Hat Enterprise Linux CoreOS 9.8",
                    "tag": "rhel-coreos",
                    "rpmDiff": {
                        "changed": {
                            "kernel": {"old": "5.14.0-1.el9_8", "new": "5.14.0-2.el9_8"}
                        }
                    },
                },
                {
                    "name": "Red Hat Enterprise Linux CoreOS 10.2",
                    "tag": "rhel-coreos-10",
                    "rpmDiff": {
                        "changed": {
                            "kernel": {"old": "6.12.0-1.el10_2", "new": "6.12.0-2.el10_2"}
                        }
                    },
                },
            ],
        }

        with patch.object(
            driver_images.requests, "get", return_value=response(release)
        ) as get:
            info = driver_images.release_info("4.22.24", "amd64")

        self.assertEqual(info["kernel_version"], "5.14.0-2.el9_8")
        self.assertEqual(info["rhel_version"], "9.8")
        self.assertEqual(info["os_stream"], "rhel-coreos")
        self.assertIn("amd64.ocp.releases.ci.openshift.org", get.call_args.args[0])
        self.assertIn("/4-stable/release/4.22.24", get.call_args.args[0])

    def test_release_info_selects_default_rhel_coreos_10_stream_for_ocp_5(self):
        release = {
            "name": "5.0.3",
            "nodeImageStreams": [
                {
                    "name": "Red Hat Enterprise Linux CoreOS 9.8",
                    "tag": "rhel-coreos",
                    "rpmDiff": {
                        "changed": {
                            "kernel": {"old": "5.14.0-1.el9_8", "new": "5.14.0-2.el9_8"}
                        }
                    },
                },
                {
                    "name": "Red Hat Enterprise Linux CoreOS 10.2",
                    "tag": "rhel-coreos-10",
                    "rpmDiff": {
                        "changed": {
                            "kernel": {"old": "6.12.0-1.el10_2", "new": "6.12.0-2.el10_2"}
                        }
                    },
                },
            ],
        }

        with patch.object(driver_images.requests, "get", return_value=response(release)):
            info = driver_images.release_info("5.0.3", "amd64")

        self.assertEqual(info["kernel_version"], "6.12.0-2.el10_2")
        self.assertEqual(info["rhel_version"], "10.2")
        self.assertEqual(info["os_stream"], "rhel-coreos-10")

    def test_release_info_rejects_mismatched_release_name(self):
        release = {"name": "4.22.23", "nodeImageStreams": []}
        with patch.object(driver_images.requests, "get", return_value=response(release)):
            with self.assertRaisesRegex(ValueError, "expected '4.22.24'"):
                driver_images.release_info("4.22.24", "amd64")

    def test_find_gpu_drivers_filters_and_deduplicates(self):
        kernel = "5.14.0-1.el9_4.x86_64"
        images = [
            pyxis_image(
                "550.90.07", kernel, "x86_64",
                "550.90.07-5.14.0-1.el9_4.x86_64-rhel9.4",
            ),
            pyxis_image(
                "550", kernel, "x86_64",
                "550-5.14.0-1.el9_4.x86_64-rhel9.4",
            ),
            pyxis_image(
                "580.178.04", kernel, "x86_64",
                "580.178.04-5.14.0-1.el9_4.x86_64-rhel9.4",
            ),
            pyxis_image(
                "580.178.04", "5.14.0-999.el9_4.x86_64", "x86_64",
                "580.178.04-5.14.0-999.el9_4.x86_64-rhel9.4",
            ),
            pyxis_image(
                "580.178.04", kernel, "aarch64",
                "580.178.04-5.14.0-1.el9_4.aarch64-rhel9.4",
            ),
            pyxis_image(
                "580.178.04", kernel, "x86_64",
                "580.178.04-5.14.0-1.el9_4.x86_64-rhcos4.20",
            ),
        ]

        with patch.object(driver_images, "_iter_pyxis_images", return_value=iter(images)):
            drivers = driver_images.find_gpu_drivers(
                "nvidia/gpu-driver-rhel9", kernel, "9.4", "amd64"
            )

        self.assertEqual(
            [item["driver_version"] for item in drivers],
            ["550.90.07", "580.178.04"],
        )
        self.assertEqual(
            drivers[1]["tag"],
            "580.178.04-5.14.0-1.el9_4.x86_64-rhel9.4",
        )

    def test_no_matching_tags_is_unavailable_not_an_error(self):
        with patch.object(driver_images, "release_info", return_value={
            "version": "4.22.2",
            "kernel_version": "5.14.0-1.el9_4.x86_64",
            "rhel_version": "9.4",
            "os_stream": "rhel-coreos",
        }), patch.object(driver_images, "find_gpu_drivers", return_value=[]):
            result = driver_images.check_driver_availability("4.22.2", "amd64")

        self.assertFalse(result["available"])
        self.assertEqual(result["gpu_repository"], "nvidia/gpu-driver-rhel9")
        self.assertEqual(result["os_stream"], "rhel-coreos")

    def test_request_failure_propagates(self):
        with patch.object(
            driver_images.requests,
            "get",
            side_effect=requests.ConnectionError("public API unavailable"),
        ):
            with self.assertRaisesRegex(requests.ConnectionError, "public API unavailable"):
                driver_images.release_info("4.22.2", "amd64")

    def test_invalid_json_fails(self):
        invalid_response = SimpleNamespace(
            raise_for_status=lambda: None,
            json=lambda: (_ for _ in ()).throw(ValueError("invalid JSON")),
        )
        with patch.object(driver_images.requests, "get", return_value=invalid_response):
            with self.assertRaisesRegex(ValueError, "invalid JSON"):
                driver_images.release_info("4.22.2", "amd64")


if __name__ == "__main__":
    unittest.main()
