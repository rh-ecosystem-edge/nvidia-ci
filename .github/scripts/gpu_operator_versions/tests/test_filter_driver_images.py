import unittest
from pathlib import Path

from gpu_operator_versions.filter_driver_images import project_ocp_versions


def availability(available):
    return {
        "release_version": "4.22.22",
        "kernel_version": "5.14.0-1.el9_4.x86_64",
        "rhel_version": "9.4",
        "gpu_repository": "nvidia/gpu-driver-rhel9",
        "driver_versions": ["580.178.04"] if available else [],
        "available": available,
    }


class FilterDriverImagesTests(unittest.TestCase):
    def checker(self, available_by_patch):
        def check(payload, architecture, auth_file):
            patch = payload.rsplit(":", 1)[1].removesuffix("-x86_64")
            return availability(available_by_patch[patch])

        return check

    def test_missing_raw_patch_skips_ocp_minor(self):
        effective, delayed = project_ocp_versions(
            {"4.22": "4.22.23"},
            ["4.22"],
            "amd64",
            Path("auth"),
            self.checker({"4.22.23": False, "4.22.22": True}),
        )

        self.assertEqual(effective, {})
        self.assertEqual(len(delayed), 1)
        self.assertEqual(delayed[0]["raw_ocp_patch"], "4.22.23")

    def test_available_raw_patch_is_not_delayed(self):
        effective, delayed = project_ocp_versions(
            {"4.22": "4.22.23"},
            ["4.22"],
            "amd64",
            Path("auth"),
            self.checker({"4.22.23": True}),
        )

        self.assertEqual(effective, {"4.22": "4.22.23"})
        self.assertEqual(delayed, [])

    def test_lookup_error_fails_projection(self):
        def failing_checker(payload, architecture, auth_file):
            raise RuntimeError("Driver Toolkit metadata lookup failed")

        with self.assertRaisesRegex(RuntimeError, "Driver Toolkit metadata lookup failed"):
            project_ocp_versions(
                {"4.22": "4.22.23"},
                ["4.22"],
                "amd64",
                Path("auth"),
                failing_checker,
            )


if __name__ == "__main__":
    unittest.main()
