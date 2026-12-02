import json
import tempfile
import unittest
from pathlib import Path

from gpu_operator_versions.update_versions import commands_from_tests
from gpu_operator_versions.version_pipeline import (
    STATE_SCHEMA_VERSION,
    TestTarget,
    VersionState,
    filter_ocp_versions,
    load_state,
    required_ocp_versions,
    save_state,
)


def state():
    return VersionState(
        schema_version=STATE_SCHEMA_VERSION,
        source_commit="a" * 40,
        ocp_versions={"4.21": "4.21.1", "4.22": "4.22.2"},
        gpu_versions={"26.3": "26.3.1", "26.7": "26.7.1"},
        latest_gpu_channels=["26.3", "26.7"],
        diffs={"ocp": {"4.21": "4.21.1", "4.22": "4.22.2"}},
        gpu_catalog_entries=[],
        final_versions={
            "gpu-main-latest": "sha",
            "gpu-operator": {"26.3": "26.3.1", "26.7": "26.7.1"},
            "ocp": {"4.21": "4.21.1", "4.22": "4.22.2"},
        },
        gpu_releases=["26.3", "26.7"],
        planned_tests=[
            TestTarget("4.21", "26.3"),
            TestTarget("4.21", "26.7"),
            TestTarget("4.22", "26.7"),
        ],
        update_version_file=True,
    )


class VersionPipelineTests(unittest.TestCase):
    def test_required_ocp_versions_follow_planned_tests(self):
        self.assertEqual(required_ocp_versions(state()), ["4.21", "4.22"])

    def test_test_targets_have_deterministic_order(self):
        targets = [TestTarget("4.22", "26.3"), TestTarget("4.21", "26.7"), TestTarget("4.21", "26.3")]
        self.assertEqual(
            [target.to_tuple() for target in sorted(targets)],
            [("4.21", "26.3", None), ("4.21", "26.7", None), ("4.22", "26.3", None)],
        )

    def test_filter_removes_tests_and_tracking_for_unavailable_versions(self):
        value = state()
        filter_ocp_versions(value, {"4.21"})
        self.assertEqual([target.ocp_version for target in value.planned_tests], ["4.22"])
        self.assertEqual(value.diffs["ocp"], {"4.22": "4.22.2"})
        self.assertEqual(value.final_versions["ocp"], {"4.22": "4.22.2"})
        self.assertEqual(value.filtered_ocp_versions, ["4.21"])
        self.assertTrue(value.update_version_file)

    def test_filter_can_remove_all_ocp_diffs_while_preserving_retry_update(self):
        value = state()
        value.diffs = {"ocp": {"4.21": "4.21.1"}}
        filter_ocp_versions(value, {"4.21"})
        self.assertNotIn("ocp", value.diffs)
        self.assertTrue(value.update_version_file)

    def test_state_round_trip(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "state.json"
            original = state()
            save_state(path, original)
            restored = load_state(path)
        self.assertEqual(restored, original)

    def test_state_rejects_wrong_schema(self):
        value = state().to_dict()
        value["schema_version"] = 99
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "state.json"
            path.write_text(json.dumps(value))
            with self.assertRaisesRegex(ValueError, "unsupported version state schema"):
                load_state(path)

    def test_commands_from_planned_tests(self):
        commands = commands_from_tests(
            {("4.22", "26.7", None), ("4.21", "master", "# warning")},
            "-signed",
        )
        self.assertEqual(commands, {
            "/test 4.22-stable-nvidia-gpu-operator-e2e-26-7-x-signed",
            "/test 4.21-stable-nvidia-gpu-operator-e2e-master-signed",
            "# warning",
        })


if __name__ == "__main__":
    unittest.main()
