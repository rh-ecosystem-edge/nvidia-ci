import json
import unittest
from types import SimpleNamespace
from unittest.mock import patch

import requests

from gpu_operator_versions import driver_images


def response(payload):
    body = payload if isinstance(payload, bytes) else json.dumps(payload).encode()
    return SimpleNamespace(
        raise_for_status=lambda: None,
        iter_content=lambda chunk_size: iter([body]),
        close=lambda: None,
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


def release_tag_payload(stream_builds):
    return {
        "references": {
            "spec": {
                "tags": [
                    {
                        "name": name,
                        "annotations": {
                            "io.openshift.build.versions": f"machine-os={build}"
                        },
                    }
                    for name, build in stream_builds
                ]
            }
        }
    }


def commitmeta_payload(build, architecture, kernel):
    return {
        "version": build,
        "coreos-assembler.basearch": architecture,
        "ostree.linux": kernel,
    }


class DriverImageTests(unittest.TestCase):
    def test_release_controller_url_maps_architecture_and_stream(self):
        self.assertEqual(
            driver_images.release_controller_url("4.22.2", "arm64"),
            "https://arm64.ocp.releases.ci.openshift.org/api/v1/"
            "releasestream/4-stable-arm64/release/4.22.2",
        )
        self.assertEqual(
            driver_images.release_controller_url("5.0.3", "amd64"),
            "https://amd64.ocp.releases.ci.openshift.org/api/v1/"
            "releasestream/5-stable/release/5.0.3",
        )

    def test_release_controller_url_accepts_rc_versions(self):
        self.assertEqual(
            driver_images.release_controller_url("4.23.0-rc.0", "amd64"),
            "https://amd64.ocp.releases.ci.openshift.org/api/v1/"
            "releasestream/4-stable/release/4.23.0-rc.0",
        )
        self.assertEqual(
            driver_images.release_controller_url("5.1.0-rc.0", "amd64"),
            "https://amd64.ocp.releases.ci.openshift.org/api/v1/"
            "releasestream/5-stable/release/5.1.0-rc.0",
        )

    def test_release_controller_url_rejects_incomplete_version(self):
        with self.assertRaisesRegex(ValueError, "major, minor, and patch"):
            driver_images.release_controller_url("4.23", "amd64")

    def test_release_controller_url_normalizes_architecture_aliases(self):
        self.assertEqual(
            driver_images.release_controller_url("4.22.2", "x86_64"),
            "https://amd64.ocp.releases.ci.openshift.org/api/v1/"
            "releasestream/4-stable/release/4.22.2",
        )
        self.assertEqual(
            driver_images.release_controller_url("5.0.3", "aarch64"),
            "https://arm64.ocp.releases.ci.openshift.org/api/v1/"
            "releasestream/5-stable-arm64/release/5.0.3",
        )

    def test_release_controller_url_rejects_multi(self):
        with self.assertRaisesRegex(ValueError, "unsupported release-controller architecture: multi"):
            driver_images.release_controller_url("4.22.2", "multi")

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

        self.assertEqual(info["kernel_version"], "5.14.0-2.el9_8.x86_64")
        self.assertEqual(info["rhel_version"], "9.8")
        self.assertEqual(info["os_stream"], "rhel-coreos")
        self.assertEqual(info["source"], "release-controller-rpm-diff")
        self.assertIn("amd64.ocp.releases.ci.openshift.org", get.call_args.args[0])
        self.assertIn("/4-stable/release/4.22.24", get.call_args.args[0])
        self.assertEqual(get.call_count, 1)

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

        self.assertEqual(info["kernel_version"], "6.12.0-2.el10_2.x86_64")
        self.assertEqual(info["rhel_version"], "10.2")
        self.assertEqual(info["os_stream"], "rhel-coreos-10")

    def test_release_info_accepts_rc_versions(self):
        releases = {
            "4.23.0-rc.0": {
                "name": "4.23.0-rc.0",
                "nodeImageStreams": [
                    {
                        "tag": "rhel-coreos",
                        "rpmDiff": {"changed": {"kernel": {"new": "5.14.0-1.el9_8"}}},
                    },
                    {
                        "tag": "rhel-coreos-10",
                        "rpmDiff": {"changed": {"kernel": {"new": "6.12.0-1.el10_2"}}},
                    },
                ],
            },
            "5.1.0-rc.0": {
                "name": "5.1.0-rc.0",
                "nodeImageStreams": [
                    {
                        "tag": "rhel-coreos",
                        "rpmDiff": {"changed": {"kernel": {"new": "5.14.0-1.el9_8"}}},
                    },
                    {
                        "tag": "rhel-coreos-10",
                        "rpmDiff": {"changed": {"kernel": {"new": "6.12.0-1.el10_2"}}},
                    },
                ],
            },
        }
        expected = {
            "4.23.0-rc.0": ("5.14.0-1.el9_8.x86_64", "rhel-coreos"),
            "5.1.0-rc.0": ("6.12.0-1.el10_2.x86_64", "rhel-coreos-10"),
        }

        for version, (kernel, stream) in expected.items():
            with self.subTest(version=version):
                with patch.object(
                    driver_images.requests,
                    "get",
                    return_value=response(releases[version]),
                ):
                    info = driver_images.release_info(version, "amd64")

                self.assertEqual(info["version"], version)
                self.assertEqual(info["kernel_version"], kernel)
                self.assertEqual(info["os_stream"], stream)

    def test_missing_rpm_diff_kernel_uses_release_tag_commitmeta(self):
        release = {
            "name": "4.21.44",
            "nodeImageStreams": [
                {"tag": "rhel-coreos", "rpmDiff": {"changed": {}}},
                {"tag": "rhel-coreos-10", "rpmDiff": {"changed": {}}},
            ],
        }
        release_tag = release_tag_payload([
            ("rhel-coreos", "9.6.20261120-0"),
            ("rhel-coreos-10", "10.2.20260521-0"),
        ])
        commitmeta = commitmeta_payload(
            "9.6.20261120-0",
            "x86_64",
            "5.14.0-570.159.1.el9_6.x86_64",
        )

        with patch.object(
            driver_images.requests,
            "get",
            side_effect=[
                response(release),
                response(release_tag),
                response(commitmeta),
            ],
        ) as get:
            info = driver_images.release_info("4.21.44", "amd64")

        self.assertEqual(info["kernel_version"], "5.14.0-570.159.1.el9_6.x86_64")
        self.assertEqual(info["rhel_version"], "9.6")
        self.assertEqual(info["os_stream"], "rhel-coreos")
        self.assertEqual(info["source"], "rhcos-commitmeta")
        self.assertIn("/releasetag/4.21.44/json", get.call_args_list[1].args[0])
        self.assertIn(
            "streams/rhel-9.6/builds/9.6.20261120-0/x86_64/commitmeta.json",
            get.call_args_list[2].args[0],
        )

    def test_invalid_api_kernel_uses_release_tag_commitmeta(self):
        release = {
            "name": "4.22.24",
            "nodeImageStreams": [
                {
                    "tag": "rhel-coreos",
                    "rpmDiff": {"changed": {"kernel": {"new": "not-a-kernel"}}},
                }
            ],
        }
        release_tag = release_tag_payload([
            ("rhel-coreos", "9.8.20261123-0"),
        ])
        commitmeta = commitmeta_payload(
            "9.8.20261123-0",
            "x86_64",
            "5.14.0-687.69.1.el9_8.x86_64",
        )

        with patch.object(
            driver_images.requests,
            "get",
            side_effect=[
                response(release),
                response(release_tag),
                response(commitmeta),
            ],
        ):
            info = driver_images.release_info("4.22.24", "amd64")

        self.assertEqual(info["kernel_version"], "5.14.0-687.69.1.el9_8.x86_64")
        self.assertEqual(info["source"], "rhcos-commitmeta")

    def test_release_tag_commitmeta_supports_rc_and_ocp_five(self):
        release = {
            "name": "5.1.0-rc.0",
            "nodeImageStreams": [
                {"tag": "rhel-coreos", "rpmDiff": {"changed": {}}},
                {"tag": "rhel-coreos-10", "rpmDiff": {"changed": {}}},
            ],
        }
        release_tag = release_tag_payload([
            ("rhel-coreos", "9.8.20261130-0"),
            ("rhel-coreos-10", "10.2.20261108-0"),
        ])
        commitmeta = commitmeta_payload(
            "10.2.20261108-0",
            "x86_64",
            "6.12.0-211.74.1.el10_2.x86_64",
        )

        with patch.object(
            driver_images.requests,
            "get",
            side_effect=[
                response(release),
                response(release_tag),
                response(commitmeta),
            ],
        ):
            info = driver_images.release_info("5.1.0-rc.0", "amd64")

        self.assertEqual(info["version"], "5.1.0-rc.0")
        self.assertEqual(info["kernel_version"], "6.12.0-211.74.1.el10_2.x86_64")
        self.assertEqual(info["rhel_version"], "10.2")
        self.assertEqual(info["os_stream"], "rhel-coreos-10")
        self.assertEqual(info["source"], "rhcos-commitmeta")

    def test_release_tag_commitmeta_rejects_kernel_rhel_mismatch(self):
        release = {
            "name": "5.0.3",
            "nodeImageStreams": [
                {"tag": "rhel-coreos-10", "rpmDiff": {"changed": {}}}
            ],
        }
        release_tag = release_tag_payload([
            ("rhel-coreos-10", "10.2.20261124-1"),
        ])
        commitmeta = commitmeta_payload(
            "10.2.20261124-1",
            "x86_64",
            "6.12.0-211.77.1.el9_8.x86_64",
        )

        with patch.object(
            driver_images.requests,
            "get",
            side_effect=[
                response(release),
                response(release_tag),
                response(commitmeta),
            ],
        ):
            with self.assertRaisesRegex(
                ValueError,
                "commitmeta kernel RHEL 9.8 does not match machine-os build",
            ):
                driver_images.release_info("5.0.3", "amd64")

    def test_conflicting_kernel_architecture_is_invalid(self):
        with self.assertRaisesRegex(ValueError, "does not match requested architecture suffix"):
            driver_images.normalize_kernel_version("5.14.0-1.el9_8.aarch64", "amd64")

    def test_release_info_rejects_mismatched_release_name(self):
        release = {"name": "4.22.23", "nodeImageStreams": []}
        with patch.object(driver_images.requests, "get", return_value=response(release)):
            with self.assertRaisesRegex(ValueError, "expected '4.22.24'"):
                driver_images.release_info("4.22.24", "amd64")

    def test_find_gpu_drivers_filters_and_deduplicates(self):
        kernel = "5.14.0-1.el9_4.x86_64"
        images = [
            pyxis_image(
                "550.90.07", "5.14.0-1.el9_4", "x86_64",
                "550.90.07-5.14.0-1.el9_4.x86_64-rhel9.4",
            ),
            pyxis_image(
                "550", "5.14.0-1.el9_4", "x86_64",
                "550-5.14.0-1.el9_4.x86_64-rhel9.4",
            ),
            pyxis_image(
                "580.178.04", "5.14.0-1.el9_4", "x86_64",
                "580.178.04-5.14.0-1.el9_4.x86_64-rhel9.4",
            ),
            pyxis_image(
                "580.178.04", "5.14.0-999.el9_4", "x86_64",
                "580.178.04-5.14.0-999.el9_4.x86_64-rhel9.4",
            ),
            pyxis_image(
                "580.178.04", "5.14.0-1.el9_4", "aarch64",
                "580.178.04-5.14.0-1.el9_4.aarch64-rhel9.4",
            ),
            pyxis_image(
                "580.178.04", "5.14.0-1.el9_4", "x86_64",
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
        self.assertEqual(drivers[1]["kernel"], "5.14.0-1.el9_4")

    def test_no_matching_tags_is_unavailable_not_an_error(self):
        with patch.object(driver_images, "release_info", return_value={
            "version": "4.22.2",
            "architecture": "amd64",
            "kernel_version": "5.14.0-1.el9_4.x86_64",
            "rhel_version": "9.4",
            "os_stream": "rhel-coreos",
            "source": "release-controller-rpm-diff",
            "source_url": "https://example.invalid/release",
        }), patch.object(driver_images, "find_gpu_drivers", return_value=[]):
            result = driver_images.check_driver_availability("4.22.2", "amd64")

        self.assertFalse(result["available"])
        self.assertEqual(result["gpu_repository"], "nvidia/gpu-driver-rhel9")
        self.assertEqual(result["os_stream"], "rhel-coreos")

    def test_pyxis_response_must_have_data_list(self):
        with patch.object(driver_images, "_get_json", return_value={}):
            with self.assertRaisesRegex(ValueError, "invalid data"):
                list(driver_images._iter_pyxis_images("nvidia/gpu-driver-rhel9"))

    def test_request_failure_propagates(self):
        with patch.object(
            driver_images.requests,
            "get",
            side_effect=requests.ConnectionError("public API unavailable"),
        ):
            with self.assertRaisesRegex(requests.ConnectionError, "public API unavailable"):
                driver_images.release_info("4.22.2", "amd64")

    def test_invalid_json_fails(self):
        with patch.object(driver_images.requests, "get", return_value=response(b"not json")):
            with self.assertRaisesRegex(ValueError, "Expecting value"):
                driver_images.release_info("4.22.2", "amd64")


if __name__ == "__main__":
    unittest.main()
