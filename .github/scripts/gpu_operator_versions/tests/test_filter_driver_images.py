import unittest

from gpu_operator_versions.filter_driver_images import project_ocp_versions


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
            ["4.22"],
            "amd64",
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
            self.checker({"4.22.23": True}),
        )

        self.assertEqual(effective, {"4.22": "4.22.23"})
        self.assertEqual(delayed, [])

    def test_rc_patch_uses_availability_result(self):
        effective, delayed = project_ocp_versions(
            {"4.23": "4.23.0-rc.0", "5.1": "5.1.0-rc.0"},
            ["4.23", "5.1"],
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
                ["4.22"],
                "amd64",
                failing_checker,
            )


if __name__ == "__main__":
    unittest.main()
