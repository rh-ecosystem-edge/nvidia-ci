import copy
import json
import os
import tempfile
import unittest
import unittest.mock
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

import requests

from packaging.specifiers import InvalidSpecifier

from gpu_operator_versions.settings import build_explicit_support_policies, build_support_policies
from gpu_operator_versions.update_versions import (
    calculate_diffs,
    collect_config_warnings,
    get_ocp_support_config,
    load_effective_ocp_versions,
    create_tests_commands,
    create_tests_matrix,
    filter_new_gpu_versions_by_catalog,
    get_gpu_releases_for_tests,
    main,
)


def create_tests_matrix_from_config(
    diff, ocp_releases, gpu_releases, support_matrix, gpu_catalog_entries=None
):
    policies = build_support_policies(ocp_releases, support_matrix)
    return create_tests_matrix(
        diff, ocp_releases, gpu_releases, policies, gpu_catalog_entries
    )


def create_tests_commands_from_config(
    diff, ocp_releases, gpu_releases, support_matrix,
    gpu_catalog_entries=None, test_command_suffix=""
):
    policies = build_support_policies(ocp_releases, support_matrix)
    return create_tests_commands(
        diff, ocp_releases, gpu_releases, policies,
        gpu_catalog_entries, test_command_suffix
    )

base_versions = {
    'gpu-main-latest': 'A',
    'gpu-operator': {
        '25.1': '25.1.0',
        '25.2': '25.2.0'
    },
    'ocp': {
        '4.12': '4.12.1',
        '4.14': '4.14.1'
    }
}

default_support_matrix = {
    "openshift_support": {}
}


class TestLoadEffectiveOcpVersions(unittest.TestCase):
    def test_loads_effective_map(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "effective.json"
            path.write_text(json.dumps({"4.22": "4.22.22"}))
            self.assertEqual(load_effective_ocp_versions(str(path)), {"4.22": "4.22.22"})

    def test_rejects_non_object_map(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "effective.json"
            path.write_text(json.dumps([]))
            with self.assertRaisesRegex(ValueError, "must be an object"):
                load_effective_ocp_versions(str(path))

    def test_rejects_non_string_patch(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "effective.json"
            path.write_text(json.dumps({"4.22": 22}))
            with self.assertRaisesRegex(ValueError, "map minor strings to patch strings"):
                load_effective_ocp_versions(str(path))


class TestCalculateDiffs(unittest.TestCase):

    def test_bundle_key_created(self):
        old_versions = {}
        new_versions = {'gpu-main-latest': 'XYZ'}
        diff, _ = calculate_diffs(old_versions, new_versions)
        self.assertEqual(diff, {'gpu-main-latest': 'XYZ'})

    def test_bundle_changed(self):
        old_versions = base_versions
        new_versions = copy.deepcopy(old_versions)
        new_versions['gpu-main-latest'] = 'B'
        diff, _ = calculate_diffs(old_versions, new_versions)
        self.assertEqual(diff, {'gpu-main-latest': 'B'})

    def test_gpu_versions_key_created(self):
        old_versions = {}
        new_versions = {'gpu-operator': {'25.1': '25.1.1'}}
        diff, _ = calculate_diffs(old_versions, new_versions)
        self.assertEqual(diff, {'gpu-operator': {'25.1': '25.1.1'}})

    def test_gpu_version_changed(self):
        old_versions = base_versions
        new_versions = copy.deepcopy(old_versions)
        new_versions['gpu-operator']['25.1'] = '25.1.1'
        diff, _ = calculate_diffs(old_versions, new_versions)
        self.assertEqual(diff, {'gpu-operator': {'25.1': '25.1.1'}})

    def test_gpu_version_added(self):
        old_versions = base_versions
        new_versions = copy.deepcopy(old_versions)
        new_versions['gpu-operator']['25.3'] = '25.3.0'
        diff, _ = calculate_diffs(old_versions, new_versions)
        self.assertEqual(diff, {'gpu-operator': {'25.3': '25.3.0'}})

    def test_gpu_version_removed(self):
        old_versions = base_versions
        new_versions = copy.deepcopy(old_versions)
        del new_versions['gpu-operator']['25.2']
        diff, _ = calculate_diffs(old_versions, new_versions)
        self.assertEqual(diff, {})

    def test_ocp_version_key_created(self):
        old_versions = {}
        new_versions = {'ocp': {'4.12': '4.12.2'}}
        diff, _ = calculate_diffs(old_versions, new_versions)
        self.assertEqual(diff, {'ocp': {'4.12': '4.12.2'}})

    def test_ocp_version_changed(self):
        old_versions = base_versions
        new_versions = copy.deepcopy(old_versions)
        new_versions['ocp']['4.12'] = '4.12.2'
        diff, _ = calculate_diffs(old_versions, new_versions)
        self.assertEqual(diff, {'ocp': {'4.12': '4.12.2'}})

    def test_ocp_version_added(self):
        old_versions = base_versions
        new_versions = copy.deepcopy(old_versions)
        new_versions['ocp']['4.15'] = '4.15.0'
        diff, _ = calculate_diffs(old_versions, new_versions)
        self.assertEqual(diff, {'ocp': {'4.15': '4.15.0'}})

    def test_ocp_version_removed(self):
        old_versions = base_versions
        new_versions = copy.deepcopy(old_versions)
        del new_versions['ocp']['4.14']
        diff, _ = calculate_diffs(old_versions, new_versions)
        self.assertEqual(diff, {})


class TestGetOcpSupportConfig(unittest.TestCase):
    def test_unlisted_ocp_version_is_active_by_default(self):
        """Unlisted versions require no fallback entry and are active."""
        self.assertEqual(
            get_ocp_support_config("4.99", {"openshift_support": {}}),
            {"status": "active"},
        )

    def test_missing_status_defaults_to_active(self):
        """Explicit active entries may omit status."""
        support_matrix = {
            "openshift_support": {
                "5.0": {"gpu_operator_versions": [">=26.7"]}
            }
        }
        self.assertEqual(
            get_ocp_support_config("5.0", support_matrix),
            {"gpu_operator_versions": [">=26.7"], "status": "active"},
        )


class TestCreateTestsMatrix(unittest.TestCase):

    def test_bundle_changed_generates_master_tests(self):
        diff = {'gpu-main-latest': 'B'}
        tests = create_tests_matrix_from_config(
            diff, ['4.14', '4.10', '4.11', '4.13'], ['21.3', '22.3'], default_support_matrix)
        self.assertEqual(tests, {('4.14', 'master', None), ('4.10', 'master', None)})

    def test_bundle_changed_with_maintenance(self):
        """Master should only test with active OCP versions."""
        diff = {'gpu-main-latest': 'B'}
        support_matrix = {
            "openshift_support": {
                "4.10": {"status": "maintenance", "gpu_operator_versions": ["==21.3"]},
                "4.11": {"status": "active"}
            },
        }
        tests = create_tests_matrix_from_config(
            diff, ['4.14', '4.10', '4.11', '4.13'], ['21.3', '22.3'], support_matrix)
        # Should only test with active versions: 4.14 (newest), 4.11 (oldest active)
        self.assertEqual(tests, {('4.14', 'master', None), ('4.11', 'master', None)})

    def test_gpu_version_changed_existing(self):
        """When existing GPU version is updated, test only with active OCP versions."""
        diff = {'gpu-operator': {'25.1': '25.1.1'}}
        tests = create_tests_matrix_from_config(
            diff, ['4.11', '4.13'], ['24.3', '25.1'], default_support_matrix)
        # Should test with both OCP versions since both are active and use latest 2 GPU versions
        self.assertEqual(tests, {('4.11', '25.1', None), ('4.13', '25.1', None)})

    def test_gpu_version_changed_with_maintenance(self):
        """When existing GPU version is updated, maintenance OCP versions should NOT test it."""
        diff = {'gpu-operator': {'25.1': '25.1.1'}}
        support_matrix = {
            "openshift_support": {
                "4.11": {"status": "maintenance", "gpu_operator_versions": ["==25.1"]}
            },
        }
        tests = create_tests_matrix_from_config(
            diff, ['4.11', '4.13'], ['25.1', '25.3'], support_matrix)
        # Should only test with active OCP (4.13), NOT maintenance (4.11) even though 25.1 is pinned
        self.assertEqual(tests, {('4.13', '25.1', None)})

    def test_gpu_version_added_new(self):
        """When new GPU version is added, test with active OCP versions only."""
        diff = {'gpu-operator': {'25.3': '25.3.0'}}
        support_matrix = {
            "openshift_support": {
                "4.11": {"status": "maintenance", "gpu_operator_versions": ["==25.1"]}
            },
        }
        tests = create_tests_matrix_from_config(
            diff, ['4.11', '4.13'], ['25.1', '25.3'], support_matrix)
        # Should only test with active OCP (4.13), not maintenance (4.11)
        self.assertEqual(tests, {('4.13', '25.3', None)})

    def test_ocp_version_changed_active(self):
        """When active OCP version gets patch, test with latest 2 GPU versions."""
        diff = {'ocp': {'4.12': '4.12.2'}}
        tests = create_tests_matrix_from_config(
            diff, ['4.12', '4.13'], ['24.4', '25.3'], default_support_matrix)
        self.assertEqual(tests, {('4.12', '24.4', None), ('4.12', '25.3', None)})

    def test_ocp_version_changed_maintenance(self):
        """When maintenance OCP version gets patch, test only with pinned GPU."""
        diff = {'ocp': {'4.12': '4.12.2'}}
        support_matrix = {
            "openshift_support": {
                "4.12": {"status": "maintenance", "gpu_operator_versions": ["==25.3"]}
            },
        }
        tests = create_tests_matrix_from_config(
            diff, ['4.12', '4.13'], ['24.4', '25.3'], support_matrix)
        # Should only test with pinned version
        self.assertEqual(tests, {('4.12', '25.3', None)})

    def test_ocp_version_changed_maintenance_multiple_pins(self):
        """Test maintenance OCP with multiple pinned GPU versions."""
        diff = {'ocp': {'4.12': '4.12.2'}}
        support_matrix = {
            "openshift_support": {
                "4.12": {"status": "maintenance", "gpu_operator_versions": ["==24.4", "==25.3"]}
            },
        }
        tests = create_tests_matrix_from_config(
            diff, ['4.12', '4.13'], ['24.4', '25.3'], support_matrix)
        # Should test with both pinned versions
        self.assertEqual(tests, {('4.12', '24.4', None), ('4.12', '25.3', None)})

    def test_unlisted_ocp_version_added_new(self):
        """An unlisted new OCP version is active and tests with latest 2 GPU."""
        diff = {'ocp': {'4.15': '4.15.0'}}
        tests = create_tests_matrix_from_config(
            diff, ['4.12', '4.13', '4.15'], ['24.4', '25.3'], default_support_matrix)
        self.assertEqual(tests, {('4.15', '24.4', None), ('4.15', '25.3', None)})

    def test_mixed_openshift_4_and_5_selection(self):
        """GPU changes select every active OpenShift 4 and 5 version."""
        diff = {'gpu-operator': {'26.7': '26.7.2'}}
        tests = create_tests_matrix_from_config(
            diff, ['4.20', '4.22', '5.0'], ['26.3', '26.7'], default_support_matrix
        )
        self.assertEqual(tests, {
            ('4.20', '26.7', None),
            ('4.22', '26.7', None),
            ('5.0', '26.7', None),
        })

    def test_active_ocp_with_version_constraint(self):
        """Active OCP with >=X.Y specifier should filter GPU versions."""
        diff = {'ocp': {'5.0': '5.0.2'}}
        support_matrix = {
            "openshift_support": {
                "5.0": {"status": "active", "gpu_operator_versions": [">=26.7"]}
            },
        }
        tests = create_tests_matrix_from_config(
            diff, ['4.20', '5.0'], ['26.3', '26.7'], support_matrix)
        # 26.3 should be excluded from OCP 5.0 tests (doesn't satisfy >=26.7)
        self.assertEqual(tests, {('5.0', '26.7', None)})

    def test_active_ocp_constraint_excludes_all(self):
        """When no GPU versions satisfy the specifier, no tests are generated."""
        diff = {'ocp': {'5.0': '5.0.2'}}
        support_matrix = {
            "openshift_support": {
                "5.0": {"status": "active", "gpu_operator_versions": [">=27.0"]}
            },
        }
        tests = create_tests_matrix_from_config(
            diff, ['5.0'], ['26.3', '26.7'], support_matrix)
        self.assertEqual(tests, set())

    def test_gpu_change_respects_ocp_constraint(self):
        """GPU operator changes should respect per-OCP version specifiers."""
        diff = {'gpu-operator': {'26.3': '26.3.5'}}
        support_matrix = {
            "openshift_support": {
                "5.0": {"status": "active", "gpu_operator_versions": [">=26.7"]}
            },
        }
        tests = create_tests_matrix_from_config(
            diff, ['4.20', '5.0'], ['26.3', '26.7'], support_matrix)
        # 26.3 should only test on 4.20 (active, no specifiers), not on 5.0
        self.assertEqual(tests, {('4.20', '26.3', None)})

    def test_gpu_change_satisfies_constraint(self):
        """GPU operator changes that satisfy the specifier should include that OCP version."""
        diff = {'gpu-operator': {'26.7': '26.7.2'}}
        support_matrix = {
            "openshift_support": {
                "5.0": {"status": "active", "gpu_operator_versions": [">=26.7"]}
            },
        }
        tests = create_tests_matrix_from_config(
            diff, ['4.20', '5.0'], ['26.3', '26.7'], support_matrix)
        # 26.7 satisfies >=26.7, so both OCP versions should be tested
        self.assertEqual(tests, {('4.20', '26.7', None), ('5.0', '26.7', None)})

    def test_mixed_maintenance_and_active_specifiers(self):
        """Mixed maintenance and active OCP versions, both using specifier lists."""
        diff = {'ocp': {'4.17': '4.17.5', '5.0': '5.0.2'}}
        support_matrix = {
            "openshift_support": {
                "4.17": {"status": "maintenance", "gpu_operator_versions": ["==26.3"]},
                "5.0": {"status": "active", "gpu_operator_versions": [">=26.7"]}
            },
        }
        tests = create_tests_matrix_from_config(
            diff, ['4.17', '5.0'], ['26.3', '26.7'], support_matrix)
        # 4.17 maintenance with ==26.3: test only with 26.3
        # 5.0 active with >=26.7: test only with 26.7
        self.assertEqual(tests, {('4.17', '26.3', None), ('5.0', '26.7', None)})

    def test_prerelease_gpu_version_included_by_specifier(self):
        """Pre-release GPU versions should be included when prereleases=True and they match."""
        diff = {'ocp': {'5.0': '5.0.2'}}
        support_matrix = {
            "openshift_support": {
                "5.0": {"status": "active", "gpu_operator_versions": [">=26.3"]}
            },
        }
        # 26.7rc1 is a PEP 440 pre-release that satisfies >=26.3
        tests = create_tests_matrix_from_config(
            diff, ['5.0'], ['26.3', '26.7rc1'], support_matrix)
        self.assertEqual(tests, {('5.0', '26.3', None), ('5.0', '26.7rc1', None)})

    def test_prerelease_gpu_version_excluded_by_specifier(self):
        """Pre-release GPU versions should be excluded when they don't match the specifier."""
        diff = {'ocp': {'5.0': '5.0.2'}}
        support_matrix = {
            "openshift_support": {
                "5.0": {"status": "active", "gpu_operator_versions": [">=27.0"]}
            },
        }
        # 26.7rc1 does NOT satisfy >=27.0
        tests = create_tests_matrix_from_config(
            diff, ['5.0'], ['26.3', '26.7rc1'], support_matrix)
        self.assertEqual(tests, set())

    def test_gpu_change_prerelease_respects_constraint(self):
        """GPU operator pre-release change should respect per-OCP specifiers."""
        diff = {'gpu-operator': {'26.7rc1': '26.7.0rc1'}}
        support_matrix = {
            "openshift_support": {
                "5.0": {"status": "active", "gpu_operator_versions": [">=26.7"]}
            },
        }
        # 26.7rc1 satisfies >=26.7 with prereleases=True (it's a prerelease of 26.7)
        # Note: PEP 440 treats 26.7rc1 < 26.7, so >=26.7 does NOT include 26.7rc1
        tests = create_tests_matrix_from_config(
            diff, ['4.20', '5.0'], ['26.3', '26.7rc1'], support_matrix)
        # 26.7rc1 < 26.7 in PEP 440, so it should NOT satisfy >=26.7 on 5.0
        # But it should still test on 4.20 (no specifier constraint)
        self.assertEqual(tests, {('4.20', '26.7rc1', None)})

    def test_gpu_change_prerelease_no_constraint(self):
        """GPU operator pre-release change with no constraint should test on all active OCP."""
        diff = {'gpu-operator': {'26.7rc1': '26.7.0rc1'}}
        tests = create_tests_matrix_from_config(
            diff, ['4.20', '5.0'], ['26.3', '26.7rc1'], default_support_matrix)
        # Both OCP versions are active with no constraints
        self.assertEqual(tests, {('4.20', '26.7rc1', None), ('5.0', '26.7rc1', None)})

    def test_no_changes(self):
        diff = {}
        tests = create_tests_matrix_from_config(
            diff, ['4.11', '4.13'], ['25.1', '25.3'], default_support_matrix)
        self.assertEqual(tests, set())


class TestSelectionPathValidation(unittest.TestCase):
    """Tests that validation is enforced in the selection code paths."""

    def test_ocp_change_with_invalid_specifier_raises(self):
        """OCP version change with invalid specifier should raise InvalidSpecifier."""
        diff = {'ocp': {'5.0': '5.0.2'}}
        support_matrix = {
            "openshift_support": {
                "5.0": {"status": "active", "gpu_operator_versions": ["=>26.7"]}
            },
        }
        with self.assertRaises(InvalidSpecifier):
            create_tests_matrix_from_config(diff, ['5.0'], ['26.3', '26.7'], support_matrix)

    def test_gpu_change_with_invalid_specifier_raises(self):
        """GPU operator change with invalid specifier on OCP should raise InvalidSpecifier."""
        diff = {'gpu-operator': {'26.7': '26.7.2'}}
        support_matrix = {
            "openshift_support": {
                "5.0": {"status": "active", "gpu_operator_versions": ["=>26.7"]}
            },
        }
        with self.assertRaises(InvalidSpecifier):
            create_tests_matrix_from_config(diff, ['4.20', '5.0'], ['26.3', '26.7'], support_matrix)

    def test_unsupported_gpu_versions_type_raises(self):
        """The configured value must be a list of specifier strings."""
        support_matrix = {
            "openshift_support": {
                "5.0": {"status": "active", "gpu_operator_versions": 26.7}
            },
        }
        with self.assertRaisesRegex(ValueError, "list of PEP 440 specifier strings"):
            create_tests_matrix_from_config(
                {'gpu-operator': {'26.7': '26.7.2'}},
                ['5.0'],
                ['26.7'],
                support_matrix,
            )


class TestFilterNewGpuVersionsByCatalog(unittest.TestCase):
    """Tests for catalog availability filtering."""

    def test_filters_out_unavailable_in_catalog(self):
        """Versions not in any catalog should be excluded."""
        gpu_diffs = {
            '25.3': '25.3.1',  # Not in catalog
            '25.2': '25.2.8',  # In catalog
        }
        ocp_versions = {'4.19': '4.19.0', '4.20': '4.20.0'}
        support_matrix = default_support_matrix

        # Mock catalog entries that show only 25.2 is available
        mock_entries = [
            {'version': '25.2.8', 'ocp_version': '4.19'},
            {'version': '25.2.8', 'ocp_version': '4.20'},
        ]

        with patch('gpu_operator_versions.update_versions.fetch_gpu_operator_catalog_entries',
                  return_value=mock_entries):
            filtered, _ = filter_new_gpu_versions_by_catalog(
                gpu_diffs, ocp_versions, support_matrix
            )

        # Only 25.2 should be included (available in catalog)
        self.assertEqual(filtered, {'25.2': '25.2.8'})

    def test_includes_all_versions_in_catalog(self):
        """All versions in catalog should be included regardless of minor version."""
        gpu_diffs = {
            '24.1': '24.1.5',  # Older version but in catalog
            '25.3': '25.3.1',  # Newer version and in catalog
            '25.2': '25.2.8',  # Another version in catalog
        }
        ocp_versions = {'4.19': '4.19.0', '4.20': '4.20.0'}
        support_matrix = default_support_matrix

        # Mock catalog entries showing all versions are available
        mock_entries = [
            {'version': '24.1.5', 'ocp_version': '4.19'},
            {'version': '25.3.1', 'ocp_version': '4.19'},
            {'version': '25.2.8', 'ocp_version': '4.20'},
        ]

        with patch('gpu_operator_versions.update_versions.fetch_gpu_operator_catalog_entries',
                  return_value=mock_entries):
            filtered, _ = filter_new_gpu_versions_by_catalog(
                gpu_diffs, ocp_versions, support_matrix
            )

        # All versions in catalog should be included
        self.assertEqual(filtered, {
            '24.1': '24.1.5',
            '25.3': '25.3.1',
            '25.2': '25.2.8',
        })

    def test_excludes_all_when_not_in_catalog(self):
        """Versions not in any catalog should all be excluded."""
        gpu_diffs = {
            '25.3': '25.3.1',  # Not in catalog
            '25.2': '25.2.8',  # Not in catalog
        }
        ocp_versions = {'4.19': '4.19.0', '4.20': '4.20.0'}
        support_matrix = default_support_matrix

        # Mock empty catalog entries
        mock_entries = []

        with patch('gpu_operator_versions.update_versions.fetch_gpu_operator_catalog_entries',
                  return_value=mock_entries):
            filtered, _ = filter_new_gpu_versions_by_catalog(
                gpu_diffs, ocp_versions, support_matrix
            )

        # Nothing should be included
        self.assertEqual(filtered, {})

    def test_available_in_at_least_one_ocp(self):
        """Version available in at least one OCP catalog should be included."""
        gpu_diffs = {
            '25.3': '25.3.1',
        }
        ocp_versions = {'4.19': '4.19.0', '4.20': '4.20.0'}
        support_matrix = default_support_matrix

        # Mock catalog showing version only in 4.20, not 4.19
        mock_entries = [
            {'version': '25.3.1', 'ocp_version': '4.20'},
        ]

        with patch('gpu_operator_versions.update_versions.fetch_gpu_operator_catalog_entries',
                  return_value=mock_entries):
            filtered, _ = filter_new_gpu_versions_by_catalog(
                gpu_diffs, ocp_versions, support_matrix
            )

        # Should be included since it's in at least one catalog
        self.assertEqual(filtered, {'25.3': '25.3.1'})

    def test_empty_gpu_diffs_returns_empty(self):
        """Empty diffs should return empty without calling catalog API."""
        with patch('gpu_operator_versions.update_versions.fetch_gpu_operator_catalog_entries') as mock_fetch:
            filtered, entries = filter_new_gpu_versions_by_catalog(
                {}, {'4.19': '4.19.0'}, default_support_matrix
            )
        self.assertEqual(filtered, {})
        self.assertEqual(entries, [])
        mock_fetch.assert_not_called()

    def test_catalog_request_failure_aborts_update(self):
        """Unknown catalog availability must fail the run before tests are generated."""
        gpu_diffs = {'25.3': '25.3.1'}
        ocp_versions = {'4.20': '4.20.0'}

        with patch(
            'gpu_operator_versions.update_versions.fetch_gpu_operator_catalog_entries',
            side_effect=requests.ConnectionError('catalog unavailable')
        ):
            with self.assertRaises(requests.ConnectionError):
                filter_new_gpu_versions_by_catalog(
                    gpu_diffs, ocp_versions, default_support_matrix
                )

    def test_no_active_ocp_returns_all_gpu_diffs(self):
        """When no active OCP versions exist, all GPU diffs should be kept."""
        gpu_diffs = {
            '25.3': '25.3.1',
            '25.2': '25.2.8',
        }
        ocp_versions = {'4.19': '4.19.0'}
        # Support matrix with only maintenance (no active) OCP versions
        support_matrix_no_active = {
            "openshift_support": {
                '4.19': {'status': 'maintenance', 'gpu_operator_versions': []}
            }
        }

        with patch('gpu_operator_versions.update_versions.fetch_gpu_operator_catalog_entries') as mock_fetch:
            filtered, entries = filter_new_gpu_versions_by_catalog(
                gpu_diffs, ocp_versions, support_matrix_no_active
            )

        # All GPU diffs should be kept when there are no active OCPs
        self.assertEqual(filtered, gpu_diffs)
        self.assertEqual(entries, [])
        # Catalog API should not be called
        mock_fetch.assert_not_called()

    def test_empty_effective_versions_skips_catalog_check(self):
        """No catalog lookup is needed when no signed OpenShift version is testable."""
        with tempfile.TemporaryDirectory() as temp_dir:
            temp_path = Path(temp_dir)
            version_file = temp_path / "versions.json"
            tests_file = temp_path / "tests_to_trigger.txt"
            warnings_file = temp_path / "config_warnings.txt"
            effective_file = temp_path / "effective_ocp_versions.json"
            old_versions = {
                "gpu-main-latest": "A",
                "gpu-operator": {"25.1": "25.1.0"},
                "ocp": {"4.12": "4.12.1", "4.14": "4.14.1"},
            }
            version_file.write_text(json.dumps(old_versions))
            tests_file.write_text("")
            warnings_file.write_text("")
            effective_file.write_text("{}")

            settings = SimpleNamespace(
                version_file_path=str(version_file),
                tests_to_trigger_file_path=str(tests_file),
                warnings_file_path=str(warnings_file),
                allowed_ocp_versions="",
                support_matrix=default_support_matrix,
                support_policies=build_explicit_support_policies(default_support_matrix),
                check_catalog_availability=True,
                test_command_suffix="-signed"
            )

            with patch.dict(os.environ, {
                "ENABLE_DRIVER_FILTERING": "true",
                "EFFECTIVE_OCP_VERSIONS_FILE": str(effective_file),
            }), patch(
                "gpu_operator_versions.update_versions.Settings",
                return_value=settings,
            ), patch(
                "gpu_operator_versions.update_versions.get_sha",
                return_value="A",
            ), patch(
                "gpu_operator_versions.update_versions.get_operator_versions",
                return_value={"25.1": "25.1.1"},
            ), patch(
                "gpu_operator_versions.update_versions.fetch_ocp_versions",
                return_value={"4.12": "4.12.1", "4.14": "4.14.2"},
            ), patch(
                "gpu_operator_versions.update_versions.fetch_gpu_operator_catalog_entries"
            ) as fetch_catalog:
                main()

            self.assertEqual(json.loads(version_file.read_text()), old_versions)
            self.assertEqual(tests_file.read_text(), "")
            self.assertEqual(warnings_file.read_text(), "")
            fetch_catalog.assert_not_called()

    def test_empty_effective_versions_with_empty_raw_versions_saves_allow_list_warning(self):
        """A genuinely empty raw OCP map must persist the allow-list warning."""
        with tempfile.TemporaryDirectory() as temp_dir:
            temp_path = Path(temp_dir)
            version_file = temp_path / "versions.json"
            tests_file = temp_path / "tests_to_trigger.txt"
            warnings_file = temp_path / "config_warnings.txt"
            effective_file = temp_path / "effective_ocp_versions.json"
            old_versions = {
                "gpu-main-latest": "A",
                "gpu-operator": {"25.1": "25.1.0"},
                "ocp": {"4.12": "4.12.1"},
            }
            version_file.write_text(json.dumps(old_versions))
            tests_file.write_text("stale command\n")
            warnings_file.write_text("stale warning\n")
            effective_file.write_text("{}")

            settings = SimpleNamespace(
                version_file_path=str(version_file),
                tests_to_trigger_file_path=str(tests_file),
                warnings_file_path=str(warnings_file),
                allowed_ocp_versions=">=9.0",
                support_matrix=default_support_matrix,
                support_policies=build_explicit_support_policies(default_support_matrix),
                check_catalog_availability=True,
                test_command_suffix="-signed"
            )

            with patch.dict(os.environ, {
                "ENABLE_DRIVER_FILTERING": "true",
                "EFFECTIVE_OCP_VERSIONS_FILE": str(effective_file),
            }), patch(
                "gpu_operator_versions.update_versions.Settings",
                return_value=settings,
            ), patch(
                "gpu_operator_versions.update_versions.get_sha",
                return_value="A",
            ), patch(
                "gpu_operator_versions.update_versions.get_operator_versions",
                return_value={"25.1": "25.1.1"},
            ), patch(
                "gpu_operator_versions.update_versions.fetch_ocp_versions",
                return_value={},
            ), patch(
                "gpu_operator_versions.update_versions.fetch_gpu_operator_catalog_entries"
            ) as fetch_catalog:
                main()

            self.assertEqual(json.loads(version_file.read_text()), old_versions)
            self.assertEqual(tests_file.read_text(), "")
            self.assertIn(
                'No OpenShift versions match allowed_ocp_versions ">=9.0"',
                warnings_file.read_text(),
            )
            fetch_catalog.assert_not_called()

    def test_catalog_filtering_in_calculate_diffs(self):
        """Catalog filtering should remove unavailable GPU versions from diffs."""
        old_versions = {
            'gpu-operator': {
                '25.1': '25.1.0',
                '25.2': '25.2.0'
            }
        }
        new_versions = {
            'gpu-operator': {
                '25.1': '25.1.0',
                '25.2': '25.2.0',
                '25.3': '25.3.1',  # New version, but not in catalog
                '25.4': '25.4.0',  # New version, in catalog
            }
        }
        ocp_versions = {'4.19': '4.19.0', '4.20': '4.20.0'}
        support_matrix = default_support_matrix

        # Mock catalog with only 25.4 available
        mock_entries = [
            {'version': '25.4.0', 'ocp_version': '4.19'},
            {'version': '25.4.0', 'ocp_version': '4.20'},
        ]

        with patch('gpu_operator_versions.update_versions.fetch_gpu_operator_catalog_entries',
                  return_value=mock_entries):
            diffs, _ = calculate_diffs(
                old_versions, new_versions, catalog_ocp_versions=ocp_versions,
                support_matrix=support_matrix, check_catalog=True
            )

        # Only 25.4 should be in diffs (25.3 filtered out due to catalog unavailability)
        self.assertIn('gpu-operator', diffs)
        self.assertEqual(diffs['gpu-operator'], {'25.4': '25.4.0'})
        self.assertNotIn('25.3', diffs['gpu-operator'])


class TestGetGpuReleasesForTests(unittest.TestCase):

    def test_historical_channels_do_not_replace_rejected_latest_channels(self):
        """Historical channels must not become eligible when a latest channel is filtered."""
        final_versions = {
            'gpu-operator': {
                '24.1': '24.1.5',
                '25.1': '25.1.5',
                '26.1': '26.1.0',
            }
        }
        latest_gpu_channels = ['26.1', '25.9']

        self.assertEqual(
            get_gpu_releases_for_tests(final_versions, latest_gpu_channels),
            ['26.1']
        )

    def test_latest_tracked_channels_remain_eligible(self):
        """Both latest channels remain eligible when both are tracked."""
        final_versions = {
            'gpu-operator': {
                '24.1': '24.1.5',
                '25.9': '25.9.0',
                '26.1': '26.1.0',
            }
        }
        latest_gpu_channels = ['26.1', '25.9']

        self.assertEqual(
            get_gpu_releases_for_tests(final_versions, latest_gpu_channels),
            ['25.9', '26.1']
        )


class TestConfigWarnings(unittest.TestCase):
    def test_active_constraint_with_no_matches_warns(self):
        support_matrix = {
            "openshift_support": {
                "5.0": {"status": "active", "gpu_operator_versions": [">=27.0"]}
            },
        }

        policies = build_support_policies(["5.0"], support_matrix)
        warnings = collect_config_warnings(["5.0"], ["26.3", "26.7"], policies)

        self.assertEqual(len(warnings), 1)
        self.assertIn("OCP 5.0", warnings[0])
        self.assertIn("matched no eligible releases", warnings[0])

    def test_maintenance_entry_without_constraint_warns(self):
        support_matrix = {
            "openshift_support": {
                "4.14": {"status": "maintenance"}
            },
        }

        policies = build_support_policies(["4.14"], support_matrix)
        warnings = collect_config_warnings(["4.14"], ["26.3", "26.7"], policies)

        self.assertEqual(len(warnings), 1)
        self.assertIn("maintenance support has no GPU operator constraint", warnings[0])


class TestMain(unittest.TestCase):

    def run_update(self, version_content: str, latest_sha: str):
        with tempfile.TemporaryDirectory() as temp_dir:
            temp_path = Path(temp_dir)
            version_file = temp_path / "versions.json"
            tests_file = temp_path / "tests_to_trigger.txt"
            warnings_file = temp_path / "config_warnings.txt"
            version_file.write_text(version_content)
            tests_file.write_text("stale command\n")

            settings = SimpleNamespace(
                version_file_path=str(version_file),
                tests_to_trigger_file_path=str(tests_file),
                warnings_file_path=str(warnings_file),
                allowed_ocp_versions="",
                support_matrix=default_support_matrix,
                support_policies=build_explicit_support_policies(default_support_matrix),
                check_catalog_availability=False,
                test_command_suffix=""
            )

            with patch("gpu_operator_versions.update_versions.Settings", return_value=settings), \
                 patch("gpu_operator_versions.update_versions.get_sha", return_value=latest_sha), \
                 patch(
                     "gpu_operator_versions.update_versions.get_operator_versions",
                     return_value=copy.deepcopy(base_versions["gpu-operator"])
                 ), \
                 patch(
                     "gpu_operator_versions.update_versions.fetch_ocp_versions",
                     return_value=copy.deepcopy(base_versions["ocp"])
                 ):
                main()

            return version_file.read_bytes(), tests_file.read_bytes(), warnings_file.read_bytes()

    def test_no_changes_leave_version_file_byte_identical(self):
        """A no-op update must not rewrite the tracked version file."""
        version_json = json.dumps(base_versions, indent=4)

        for description, version_content in (
            ("with trailing newline", version_json + "\n"),
            ("without trailing newline", version_json),
        ):
            with self.subTest(description):
                version_bytes, tests_bytes, warnings_bytes = self.run_update(
                    version_content, base_versions["gpu-main-latest"]
                )

                self.assertEqual(version_bytes, version_content.encode())
                self.assertEqual(tests_bytes, b"")
                self.assertEqual(warnings_bytes, b"")

    def test_invalid_config_fails_before_version_file_write(self):
        """A malformed constraint must fail before tracked state or triggers change."""
        with tempfile.TemporaryDirectory() as temp_dir:
            temp_path = Path(temp_dir)
            version_file = temp_path / "versions.json"
            tests_file = temp_path / "tests_to_trigger.txt"
            warnings_file = temp_path / "config_warnings.txt"
            version_content = json.dumps(base_versions, indent=4) + "\n"
            tests_content = b"stale command\n"
            version_file.write_text(version_content)
            tests_file.write_bytes(tests_content)

            class InvalidPolicySettings(SimpleNamespace):
                @property
                def support_policies(self):
                    raise InvalidSpecifier("Invalid specifier: '=>26.7'")

            settings = InvalidPolicySettings(
                version_file_path=str(version_file),
                tests_to_trigger_file_path=str(tests_file),
                warnings_file_path=str(warnings_file),
                allowed_ocp_versions="",
                support_matrix={
                    "openshift_support": {
                        "5.0": {
                            "gpu_operator_versions": ["=>26.7"]
                        }
                    },
                },
                check_catalog_availability=False,
                test_command_suffix=""
            )
            ocp_versions = {"4.12": "4.12.1", "4.14": "4.14.1", "5.0": "5.0.1"}

            with patch("gpu_operator_versions.update_versions.Settings", return_value=settings), \
                 patch("gpu_operator_versions.update_versions.get_sha", return_value="B"), \
                 patch(
                     "gpu_operator_versions.update_versions.get_operator_versions",
                     return_value=copy.deepcopy(base_versions["gpu-operator"])
                 ), \
                 patch(
                     "gpu_operator_versions.update_versions.fetch_ocp_versions",
                     return_value=ocp_versions
                 ):
                with self.assertRaises(InvalidSpecifier):
                    main()

            self.assertEqual(version_file.read_bytes(), version_content.encode())
            self.assertEqual(tests_file.read_bytes(), tests_content)

    def test_warnings_use_gpu_releases_after_catalog_filtering(self):
        """Warnings must reflect releases left eligible after catalog filtering."""
        with tempfile.TemporaryDirectory() as temp_dir:
            temp_path = Path(temp_dir)
            version_file = temp_path / "versions.json"
            tests_file = temp_path / "tests_to_trigger.txt"
            warnings_file = temp_path / "config_warnings.txt"
            old_versions = {
                "gpu-main-latest": "A",
                "gpu-operator": {"25.1": "25.1.0"},
                "ocp": {"4.12": "4.12.1", "5.0": "5.0.1"},
            }
            version_file.write_text(json.dumps(old_versions))
            tests_file.write_text("")
            warnings_file.write_text("")

            support_matrix = {
                "openshift_support": {
                    "5.0": {"gpu_operator_versions": [">=25.2"]}
                }
            }
            settings = SimpleNamespace(
                version_file_path=str(version_file),
                tests_to_trigger_file_path=str(tests_file),
                warnings_file_path=str(warnings_file),
                allowed_ocp_versions="",
                support_matrix=support_matrix,
                support_policies=build_explicit_support_policies(support_matrix),
                check_catalog_availability=True,
                test_command_suffix=""
            )
            operator_versions = {"25.1": "25.1.0", "25.2": "25.2.0"}
            ocp_versions = {"4.12": "4.12.1", "5.0": "5.0.1"}

            with patch("gpu_operator_versions.update_versions.Settings", return_value=settings), \
                 patch("gpu_operator_versions.update_versions.get_sha", return_value="B"), \
                 patch(
                     "gpu_operator_versions.update_versions.get_operator_versions",
                     return_value=operator_versions
                 ), \
                 patch(
                     "gpu_operator_versions.update_versions.fetch_ocp_versions",
                     return_value=ocp_versions
                 ), \
                 patch(
                     "gpu_operator_versions.update_versions.fetch_gpu_operator_catalog_entries",
                     return_value=[]
                 ):
                main()

            warnings = warnings_file.read_text()
            self.assertIn("OCP 5.0", warnings)
            self.assertIn("matched no eligible releases", warnings)

    def test_no_diff_run_still_refreshes_warnings(self):
        """A no-op update must still refresh stale configuration warnings."""
        with tempfile.TemporaryDirectory() as temp_dir:
            temp_path = Path(temp_dir)
            version_file = temp_path / "versions.json"
            tests_file = temp_path / "tests_to_trigger.txt"
            warnings_file = temp_path / "config_warnings.txt"
            versions = {
                "gpu-main-latest": "A",
                "gpu-operator": {"25.1": "25.1.0"},
                "ocp": {"4.12": "4.12.1", "5.0": "5.0.1"},
            }
            version_file.write_text(json.dumps(versions))
            tests_file.write_text("")
            warnings_file.write_text("stale warning\n")

            support_matrix = {
                "openshift_support": {
                    "5.0": {"gpu_operator_versions": [">=25.2"]}
                }
            }
            settings = SimpleNamespace(
                version_file_path=str(version_file),
                tests_to_trigger_file_path=str(tests_file),
                warnings_file_path=str(warnings_file),
                allowed_ocp_versions="",
                support_matrix=support_matrix,
                support_policies=build_explicit_support_policies(support_matrix),
                check_catalog_availability=False,
                test_command_suffix=""
            )

            with patch("gpu_operator_versions.update_versions.Settings", return_value=settings), \
                 patch("gpu_operator_versions.update_versions.get_sha", return_value="A"), \
                 patch(
                     "gpu_operator_versions.update_versions.get_operator_versions",
                     return_value={"25.1": "25.1.0"}
                 ), \
                 patch(
                     "gpu_operator_versions.update_versions.fetch_ocp_versions",
                     return_value={"4.12": "4.12.1", "5.0": "5.0.1"}
                 ):
                main()

            self.assertEqual(version_file.read_text(), json.dumps(versions))
            self.assertEqual(tests_file.read_text(), "")
            warnings = warnings_file.read_text()
            self.assertIn("OCP 5.0", warnings)
            self.assertIn("matched no eligible releases", warnings)

    def test_driver_filtering_skips_delayed_ocp_minor_commands(self):
        """A delayed OpenShift minor must not receive signed test commands."""
        with tempfile.TemporaryDirectory() as temp_dir:
            temp_path = Path(temp_dir)
            version_file = temp_path / "versions.json"
            tests_file = temp_path / "tests_to_trigger.txt"
            warnings_file = temp_path / "config_warnings.txt"
            effective_file = temp_path / "effective_ocp_versions.json"
            old_versions = {
                "gpu-main-latest": "A",
                "gpu-operator": {"25.1": "25.1.0"},
                "ocp": {"4.12": "4.12.1", "4.14": "4.14.1"},
            }
            version_file.write_text(json.dumps(old_versions))
            tests_file.write_text("stale command\n")
            warnings_file.write_text("")
            effective_file.write_text(json.dumps({"4.12": "4.12.1"}))

            settings = SimpleNamespace(
                version_file_path=str(version_file),
                tests_to_trigger_file_path=str(tests_file),
                warnings_file_path=str(warnings_file),
                allowed_ocp_versions="",
                support_matrix=default_support_matrix,
                support_policies=build_explicit_support_policies(default_support_matrix),
                check_catalog_availability=False,
                test_command_suffix="-signed"
            )

            with patch.dict(os.environ, {
                "ENABLE_DRIVER_FILTERING": "true",
                "EFFECTIVE_OCP_VERSIONS_FILE": str(effective_file),
            }), patch(
                "gpu_operator_versions.update_versions.Settings",
                return_value=settings,
            ), patch(
                "gpu_operator_versions.update_versions.get_sha",
                return_value="A",
            ), patch(
                "gpu_operator_versions.update_versions.get_operator_versions",
                return_value={"25.1": "25.1.1"},
            ), patch(
                "gpu_operator_versions.update_versions.fetch_ocp_versions",
                return_value={"4.12": "4.12.1", "4.14": "4.14.2"},
            ):
                main()

            expected_versions = copy.deepcopy(old_versions)
            expected_versions["gpu-operator"]["25.1"] = "25.1.1"
            self.assertEqual(json.loads(version_file.read_text()), expected_versions)
            self.assertEqual(
                tests_file.read_text(),
                "/test 4.12-stable-nvidia-gpu-operator-e2e-25-1-x-signed\n",
            )
            self.assertNotIn("4.14", tests_file.read_text())

    def test_master_test_does_not_authorize_untested_gpu_channel(self):
        """Master tests must not authorize writing an untested GPU channel."""
        with tempfile.TemporaryDirectory() as temp_dir:
            temp_path = Path(temp_dir)
            version_file = temp_path / "versions.json"
            tests_file = temp_path / "tests_to_trigger.txt"
            warnings_file = temp_path / "config_warnings.txt"
            old_versions = {
                "gpu-main-latest": "A",
                "gpu-operator": {"25.1": "25.1.0", "26.0": "26.0.0"},
                "ocp": {"4.12": "4.12.1"},
            }
            version_file.write_text(json.dumps(old_versions))
            tests_file.write_text("")
            warnings_file.write_text("")

            support_matrix = {
                "openshift_support": {
                    "4.12": {"gpu_operator_versions": [">=26.0"]}
                }
            }
            settings = SimpleNamespace(
                version_file_path=str(version_file),
                tests_to_trigger_file_path=str(tests_file),
                warnings_file_path=str(warnings_file),
                allowed_ocp_versions="",
                support_matrix=support_matrix,
                support_policies=build_explicit_support_policies(support_matrix),
                check_catalog_availability=False,
                test_command_suffix=""
            )

            with patch(
                "gpu_operator_versions.update_versions.Settings",
                return_value=settings,
            ), patch(
                "gpu_operator_versions.update_versions.get_sha",
                return_value="B",
            ), patch(
                "gpu_operator_versions.update_versions.get_operator_versions",
                return_value={"25.1": "25.1.1", "26.0": "26.0.1"},
            ), patch(
                "gpu_operator_versions.update_versions.fetch_ocp_versions",
                return_value={"4.12": "4.12.1"},
            ):
                main()

            expected_versions = copy.deepcopy(old_versions)
            expected_versions["gpu-main-latest"] = "B"
            expected_versions["gpu-operator"]["26.0"] = "26.0.1"
            self.assertEqual(json.loads(version_file.read_text()), expected_versions)

            commands = tests_file.read_text()
            self.assertIn(
                "/test 4.12-stable-nvidia-gpu-operator-e2e-master\n",
                commands,
            )
            self.assertIn(
                "/test 4.12-stable-nvidia-gpu-operator-e2e-26-0-x\n",
                commands,
            )
            self.assertNotIn("-25-1-x\n", commands)

    def test_changes_write_canonical_json_with_trailing_newline(self):
        """A real update should use stable JSON formatting."""
        version_json = json.dumps(base_versions, indent=4)
        version_bytes, tests_bytes, warnings_bytes = self.run_update(
            version_json, "B"
        )

        expected_versions = copy.deepcopy(base_versions)
        expected_versions["gpu-main-latest"] = "B"

        self.assertTrue(version_bytes.endswith(b"\n"))
        self.assertEqual(json.loads(version_bytes), expected_versions)
        self.assertIn(b"/test ", tests_bytes)
        self.assertEqual(warnings_bytes, b"")


class TestCreateTestsCommands(unittest.TestCase):

    def test_default_no_suffix(self):
        """Commands without suffix should match existing behavior."""
        diff = {'ocp': {'4.20': '4.20.36'}}
        commands = create_tests_commands_from_config(
            diff, ['4.20'], ['26.3'], default_support_matrix)
        self.assertIn('/test 4.20-stable-nvidia-gpu-operator-e2e-26-3-x', commands)

    def test_command_suffix(self):
        """Commands with suffix should append it to job names."""
        diff = {'ocp': {'4.20': '4.20.36'}}
        commands = create_tests_commands_from_config(
            diff, ['4.20'], ['26.3'], default_support_matrix,
            test_command_suffix='-custom')
        self.assertIn('/test 4.20-stable-nvidia-gpu-operator-e2e-26-3-x-custom', commands)
        self.assertNotIn('/test 4.20-stable-nvidia-gpu-operator-e2e-26-3-x', commands)

    def test_command_suffix_master(self):
        """Master bundle changes with suffix should include it in the command."""
        diff = {'gpu-main-latest': 'B'}
        commands = create_tests_commands_from_config(
            diff, ['4.21', '4.22'], ['26.3'], default_support_matrix,
            test_command_suffix='-custom')
        self.assertTrue(
            all('-custom' in cmd for cmd in commands if cmd.startswith('/test')))
        self.assertTrue(
            any('master-custom' in cmd for cmd in commands))

    def test_mixed_openshift_4_and_5_command_generation(self):
        """Mixed OCP changes generate standard and suffixed commands."""
        diff = {'ocp': {'4.22': '4.22.23', '5.0': '5.0.2'}}
        ocp_releases = ['4.20', '4.22', '5.0']
        gpu_releases = ['26.3', '26.7']

        commands = create_tests_commands_from_config(
            diff, ocp_releases, gpu_releases, default_support_matrix
        )
        suffixed_commands = create_tests_commands_from_config(
            diff,
            ocp_releases,
            gpu_releases,
            default_support_matrix,
            test_command_suffix='-custom',
        )

        self.assertEqual(commands, {
            '/test 4.22-stable-nvidia-gpu-operator-e2e-26-3-x',
            '/test 4.22-stable-nvidia-gpu-operator-e2e-26-7-x',
            '/test 5.0-stable-nvidia-gpu-operator-e2e-26-3-x',
            '/test 5.0-stable-nvidia-gpu-operator-e2e-26-7-x',
        })
        self.assertEqual(suffixed_commands, {
            '/test 4.22-stable-nvidia-gpu-operator-e2e-26-3-x-custom',
            '/test 4.22-stable-nvidia-gpu-operator-e2e-26-7-x-custom',
            '/test 5.0-stable-nvidia-gpu-operator-e2e-26-3-x-custom',
            '/test 5.0-stable-nvidia-gpu-operator-e2e-26-7-x-custom',
        })


if __name__ == '__main__':
    unittest.main()
