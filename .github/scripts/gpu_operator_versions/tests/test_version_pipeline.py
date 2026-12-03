import json
import tempfile
import unittest
from pathlib import Path
from types import SimpleNamespace

from gpu_operator_versions.create_test_commands import build_version_update
from gpu_operator_versions.filter_driver_images import (
    NO_MATCHING_DRIVER_TAGS,
    build_issue_records,
    candidate_patches,
    project_ocp_versions,
)
from gpu_operator_versions.version_pipeline import (
    STATE_SCHEMA_VERSION,
    VersionState,
    load_state,
    save_state,
)

SUPPORT = {
    "openshift_support": {},
    "defaults": {"unlisted_versions": {"status": "active"}},
}


def settings(suffix=""):
    return SimpleNamespace(
        support_matrix=SUPPORT,
        support_policies={},
        allowed_ocp_versions="",
        check_catalog_availability=False,
        test_command_suffix=suffix,
    )


def state(
    raw_ocp=None,
    old_ocp=None,
    gpu_versions=None,
    old_gpu=None,
    gpu_main="old-sha",
    effective=None,
):
    raw_ocp = raw_ocp or {"4.21": "4.21.1", "4.22": "4.22.22"}
    old_ocp = old_ocp or {"4.21": "4.21.1", "4.22": "4.22.22"}
    gpu_versions = gpu_versions or {"26.3": "26.3.0", "26.7": "26.7.0"}
    old_gpu = old_gpu or {"26.3": "26.3.0", "26.7": "26.7.0"}
    return VersionState(
        schema_version=STATE_SCHEMA_VERSION,
        source_commit="a" * 40,
        raw_ocp_versions=raw_ocp,
        raw_ocp_patch_candidates={
            minor: [patch] for minor, patch in raw_ocp.items()
        },
        gpu_versions=gpu_versions,
        gpu_main_latest=gpu_main,
        old_versions={
            "gpu-main-latest": "old-sha",
            "gpu-operator": old_gpu,
            "ocp": old_ocp,
        },
        latest_gpu_channels=["26.3", "26.7"],
        effective_ocp_versions=effective,
    )


def availability(available=True):
    return {
        "release_version": "4.22.22",
        "kernel_version": "kernel",
        "rhel_version": "9.4",
        "gpu_repository": "nvidia/gpu-driver-rhel9",
        "driver_versions": ["550"] if available else [],
        "available": available,
    }


class VersionStateTests(unittest.TestCase):
    def test_state_round_trip(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "state.json"
            original = state()
            save_state(path, original)
            restored = load_state(path)
        self.assertEqual(restored, original)

    def test_state_rejects_wrong_schema(self):
        value = state().to_dict()
        value["schema_version"] = 1
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "state.json"
            path.write_text(json.dumps(value))
            with self.assertRaisesRegex(ValueError, "unsupported version state schema"):
                load_state(path)

    def test_command_map_uses_effective_map_when_present(self):
        value = state(effective={"4.22": "4.22.21"})
        self.assertEqual(value.ocp_versions_for_commands(), {"4.22": "4.22.21"})

    def test_command_map_uses_raw_map_for_standard_flow(self):
        value = state()
        self.assertEqual(value.ocp_versions_for_commands(), value.raw_ocp_versions)


class ProjectionTests(unittest.TestCase):
    def checker(self, availability_by_patch):
        def check(payload, architecture, auth_file):
            patch = payload.rsplit(":", 1)[1].removesuffix("-x86_64")
            return availability_by_patch[patch]
        return check

    def test_candidate_order_includes_raw_and_tracked_patches(self):
        self.assertEqual(
            candidate_patches("4.22.23", "4.22.21", ["4.22.22", "4.22.20"]),
            ["4.22.23", "4.22.22", "4.22.21", "4.22.20"],
        )

    def test_candidate_order_handles_prerelease_patches(self):
        self.assertEqual(
            candidate_patches("4.22.0-rc.2", "4.21.9", ["4.22.0-rc.10", "4.22.0-rc.1"]),
            ["4.22.0-rc.10", "4.22.0-rc.2", "4.22.0-rc.1", "4.21.9"],
        )

    def test_selects_newest_available_patch(self):
        value = state(
            raw_ocp={"4.22": "4.22.23"},
            old_ocp={"4.22": "4.22.22"},
        )
        value.raw_ocp_patch_candidates["4.22"] = ["4.22.23", "4.22.22"]
        effective, ignored, results = project_ocp_versions(
            value, ["4.22"], "amd64", Path("auth"),
            self.checker({"4.22.23": availability(True), "4.22.22": availability(True)}),
        )
        self.assertEqual(effective, {"4.22": "4.22.23"})
        self.assertEqual(ignored, [])
        self.assertTrue(results[("4.22", "4.22.23")]["available"])

    def test_falls_back_to_older_patch(self):
        value = state(
            raw_ocp={"4.22": "4.22.23"},
            old_ocp={"4.22": "4.22.22"},
        )
        value.raw_ocp_patch_candidates["4.22"] = ["4.22.23", "4.22.22"]
        effective, ignored, _ = project_ocp_versions(
            value, ["4.22"], "amd64", Path("auth"),
            self.checker({"4.22.23": availability(False), "4.22.22": availability(True)}),
        )
        self.assertEqual(effective, {"4.22": "4.22.22"})
        self.assertEqual(len(ignored), 1)
        self.assertEqual(ignored[0].ocp_patch, "4.22.23")
        self.assertEqual(ignored[0].reason, NO_MATCHING_DRIVER_TAGS)
        self.assertEqual(ignored[0].selected_patch, "4.22.22")

    def test_omits_minor_when_no_candidate_has_driver(self):
        value = state(
            raw_ocp={"4.22": "4.22.23"},
            old_ocp={"4.22": "4.22.22"},
        )
        value.raw_ocp_patch_candidates["4.22"] = ["4.22.23", "4.22.22"]
        effective, ignored, _ = project_ocp_versions(
            value, ["4.22"], "amd64", Path("auth"),
            self.checker({"4.22.23": availability(False), "4.22.22": availability(False)}),
        )
        self.assertEqual(effective, {})
        self.assertEqual([item.ocp_patch for item in ignored], ["4.22.23", "4.22.22"])
        self.assertTrue(all(item.selected_patch is None for item in ignored))

    def test_projection_errors_propagate(self):
        value = state(raw_ocp={"4.22": "4.22.23"}, old_ocp={"4.22": "4.22.22"})
        def failing_checker(payload, architecture, auth_file):
            raise RuntimeError("registry authentication failed")
        with self.assertRaisesRegex(RuntimeError, "registry authentication failed"):
            project_ocp_versions(value, ["4.22"], "amd64", Path("auth"), failing_checker)

    def test_issue_records_are_structured_for_reusable_action(self):
        value = state(raw_ocp={"4.22": "4.22.23"}, old_ocp={"4.22": "4.22.22"})
        results = {("4.22", "4.22.23"): availability(False)}
        records = build_issue_records(
            value, ["4.22"], {"4.22": "4.22.22"}, results, "amd64", "now"
        )
        self.assertEqual(len(records), 1)
        self.assertEqual(records[0]["action"], "open")
        self.assertEqual(
            records[0]["title"],
            "Missing precompiled GPU driver for signed tests: OCP 4.22.23 (amd64)",
        )
        self.assertEqual(records[0]["labels"], ["missing-precompiled-driver"])
        self.assertIn("Effective OCP patch:** `4.22.22`", records[0]["body"])
        self.assertIn("Driver repository:** `registry.redhat.io/nvidia/gpu-driver-rhel9`", records[0]["body"])

    def test_issue_records_close_resolved_raw_patch(self):
        value = state(raw_ocp={"4.22": "4.22.23"}, old_ocp={"4.22": "4.22.22"})
        results = {("4.22", "4.22.23"): availability(True)}
        records = build_issue_records(
            value, ["4.22"], {"4.22": "4.22.23"}, results, "amd64", "now"
        )
        self.assertEqual(records[0]["action"], "close")
        self.assertIn("Driver versions:** `550`", records[0]["body"])
        self.assertEqual(records[0]["labels"], ["missing-precompiled-driver"])


class StandardRuleTests(unittest.TestCase):
    def test_ocp_diff_tests_latest_two_gpu_channels(self):
        value = state(
            raw_ocp={"4.22": "4.22.23"},
            old_ocp={"4.22": "4.22.22"},
        )
        diffs, final, tests, _commands, _, _ = build_version_update(value, settings())
        self.assertEqual(diffs, {"ocp": {"4.22": "4.22.23"}})
        self.assertEqual(
            {(item[0], item[1]) for item in tests},
            {("4.22", "26.3"), ("4.22", "26.7")},
        )
        self.assertEqual(final["ocp"], {"4.22": "4.22.23"})

    def test_gpu_diff_tests_all_active_ocp_versions(self):
        value = state(
            gpu_versions={"26.3": "26.3.0", "26.7": "26.7.1"},
        )
        diffs, _final, tests, _commands, _, _ = build_version_update(value, settings())
        self.assertEqual(diffs, {"gpu-operator": {"26.7": "26.7.1"}})
        self.assertEqual(
            {(item[0], item[1]) for item in tests},
            {("4.21", "26.7"), ("4.22", "26.7")},
        )

    def test_development_bundle_uses_newest_and_oldest_active_ocp(self):
        value = state(gpu_main="new-sha")
        diffs, _final, tests, _commands, _, _ = build_version_update(value, settings())
        self.assertEqual(diffs, {"gpu-main-latest": "new-sha"})
        self.assertEqual(
            {(item[0], item[1]) for item in tests},
            {("4.21", "master"), ("4.22", "master")},
        )

    def test_mixed_changes_union_and_deduplicate(self):
        value = state(
            raw_ocp={"4.21": "4.21.2", "4.22": "4.22.22"},
            old_ocp={"4.21": "4.21.1", "4.22": "4.22.22"},
            gpu_versions={"26.3": "26.3.0", "26.7": "26.7.1"},
            gpu_main="new-sha",
        )
        _diffs, _final, tests, _commands, _, _ = build_version_update(value, settings())
        self.assertEqual(
            {(item[0], item[1]) for item in tests},
            {
                ("4.21", "26.3"), ("4.21", "26.7"), ("4.21", "master"),
                ("4.22", "26.7"), ("4.22", "master"),
            },
        )


class SignedEffectiveMapTests(unittest.TestCase):
    def test_ocp_only_missing_newest_patch_is_no_op(self):
        value = state(
            raw_ocp={"4.22": "4.22.23"},
            old_ocp={"4.22": "4.22.22"},
            effective={"4.22": "4.22.22"},
        )
        diffs, final, tests, commands, _, _ = build_version_update(value, settings("-signed"))
        self.assertEqual(diffs, {})
        self.assertEqual(tests, set())
        self.assertEqual(commands, set())
        self.assertEqual(final["ocp"], {"4.22": "4.22.22"})

    def test_gpu_only_fallback_updates_gpu_but_not_ocp(self):
        value = state(
            raw_ocp={"4.22": "4.22.23"},
            old_ocp={"4.22": "4.22.22"},
            gpu_versions={"26.3": "26.3.0", "26.7": "26.7.1"},
            effective={"4.22": "4.22.22"},
        )
        diffs, final, tests, _commands, _, _ = build_version_update(value, settings("-signed"))
        self.assertEqual(diffs, {"gpu-operator": {"26.7": "26.7.1"}})
        self.assertEqual(
            {(item[0], item[1]) for item in tests}, {("4.22", "26.7")}
        )
        self.assertEqual(final["gpu-operator"]["26.7"], "26.7.1")
        self.assertEqual(final["ocp"], {"4.22": "4.22.22"})

    def test_mixed_fallback_updates_gpu_side_only(self):
        value = state(
            raw_ocp={"4.22": "4.22.23"},
            old_ocp={"4.22": "4.22.22"},
            gpu_versions={"26.3": "26.3.0", "26.7": "26.7.1"},
            gpu_main="new-sha",
            effective={"4.22": "4.22.22"},
        )
        diffs, final, tests, _commands, _, _ = build_version_update(value, settings("-signed"))
        self.assertEqual(
            diffs,
            {"gpu-main-latest": "new-sha", "gpu-operator": {"26.7": "26.7.1"}},
        )
        self.assertEqual(
            {(item[0], item[1]) for item in tests},
            {("4.22", "master"), ("4.22", "26.7")},
        )
        self.assertEqual(final["ocp"], {"4.22": "4.22.22"})

    def test_mixed_full_update_when_newest_patch_is_available(self):
        value = state(
            raw_ocp={"4.22": "4.22.23"},
            old_ocp={"4.22": "4.22.22"},
            gpu_versions={"26.3": "26.3.0", "26.7": "26.7.1"},
            gpu_main="new-sha",
            effective={"4.22": "4.22.23"},
        )
        diffs, _final, tests, _commands, _, _ = build_version_update(value, settings("-signed"))
        self.assertEqual(
            diffs,
            {
                "gpu-main-latest": "new-sha",
                "gpu-operator": {"26.7": "26.7.1"},
                "ocp": {"4.22": "4.22.23"},
            },
        )
        self.assertEqual(
            {(item[0], item[1]) for item in tests},
            {("4.22", "master"), ("4.22", "26.3"), ("4.22", "26.7")},
        )

    def test_no_effective_target_suppresses_gpu_and_bundle_updates(self):
        value = state(
            raw_ocp={"4.22": "4.22.23"},
            old_ocp={"4.22": "4.22.22"},
            gpu_versions={"26.3": "26.3.0", "26.7": "26.7.1"},
            gpu_main="new-sha",
            effective={},
        )
        diffs, final, tests, commands, _, _ = build_version_update(value, settings("-signed"))
        self.assertEqual(diffs, {})
        self.assertEqual(tests, set())
        self.assertEqual(commands, set())
        self.assertEqual(final["gpu-operator"]["26.7"], "26.7.0")
        self.assertEqual(final["gpu-main-latest"], "old-sha")
        self.assertEqual(final["ocp"], {"4.22": "4.22.22"})

    def test_omitted_effective_minor_does_not_remove_tracked_version(self):
        value = state(
            raw_ocp={"4.22": "4.22.23"},
            old_ocp={"4.22": "4.22.22"},
            gpu_versions={"26.3": "26.3.0", "26.7": "26.7.1"},
            effective={},
        )
        _, final, _, _, _, _ = build_version_update(value, settings("-signed"))
        self.assertEqual(final["ocp"], {"4.22": "4.22.22"})

    def test_standard_rules_are_identical_against_effective_map(self):
        effective = {"4.21": "4.21.2", "4.22": "4.22.22"}
        projected = state(
            raw_ocp={"4.21": "4.21.2", "4.22": "4.22.23"},
            old_ocp={"4.21": "4.21.1", "4.22": "4.22.21"},
            gpu_versions={"26.3": "26.3.0", "26.7": "26.7.1"},
            gpu_main="new-sha",
            effective=effective,
        )
        equivalent_raw = state(
            raw_ocp=effective,
            old_ocp={"4.21": "4.21.1", "4.22": "4.22.21"},
            gpu_versions={"26.3": "26.3.0", "26.7": "26.7.1"},
            gpu_main="new-sha",
        )
        self.assertEqual(
            build_version_update(projected, settings("-signed")),
            build_version_update(equivalent_raw, settings("-signed")),
        )


if __name__ == "__main__":
    unittest.main()
