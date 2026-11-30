import copy
import json
import tempfile
import unittest
import unittest.mock
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

import requests

from gpu_operator_versions.update_versions import (
    calculate_diffs,
    create_tests_commands,
    create_tests_matrix,
    filter_gpu_versions_by_constraint,
    filter_new_gpu_versions_by_catalog,
    get_gpu_releases_for_tests,
    is_version_constraint,
    main,
    normalize_gpu_operator_versions,
    validate_gpu_operator_config,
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
    "openshift_support": {},
    "defaults": {
        "unlisted_versions": {
            "status": "active"
        }
    }
}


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


class TestCreateTestsMatrix(unittest.TestCase):

    def test_bundle_changed(self):
        diff = {'gpu-main-latest': 'B'}
        tests = create_tests_matrix(
            diff, ['4.14', '4.10', '4.11', '4.13'], ['21.3', '22.3'], default_support_matrix)
        self.assertEqual(tests, {('4.14', 'master', None), ('4.10', 'master', None)})

    def test_bundle_changed_with_maintenance(self):
        """Master should only test with active OCP versions."""
        diff = {'gpu-main-latest': 'B'}
        support_matrix = {
            "openshift_support": {
                "4.10": {"status": "maintenance", "gpu_operator_versions": ["21.3"]},
                "4.11": {"status": "active"}
            },
            "defaults": {"unlisted_versions": {"status": "active"}}
        }
        tests = create_tests_matrix(
            diff, ['4.14', '4.10', '4.11', '4.13'], ['21.3', '22.3'], support_matrix)
        # Should only test with active versions: 4.14 (newest), 4.11 (oldest active)
        self.assertEqual(tests, {('4.14', 'master', None), ('4.11', 'master', None)})

    def test_gpu_version_changed_existing(self):
        """When existing GPU version is updated, test only with active OCP versions."""
        diff = {'gpu-operator': {'25.1': '25.1.1'}}
        tests = create_tests_matrix(
            diff, ['4.11', '4.13'], ['24.3', '25.1'], default_support_matrix)
        # Should test with both OCP versions since both are active and use latest 2 GPU versions
        self.assertEqual(tests, {('4.11', '25.1', None), ('4.13', '25.1', None)})

    def test_gpu_version_changed_with_maintenance(self):
        """When existing GPU version is updated, maintenance OCP versions should NOT test it."""
        diff = {'gpu-operator': {'25.1': '25.1.1'}}
        support_matrix = {
            "openshift_support": {
                "4.11": {"status": "maintenance", "gpu_operator_versions": ["25.1"]}
            },
            "defaults": {"unlisted_versions": {"status": "active"}}
        }
        tests = create_tests_matrix(
            diff, ['4.11', '4.13'], ['25.1', '25.3'], support_matrix)
        # Should only test with active OCP (4.13), NOT maintenance (4.11) even though 25.1 is pinned
        self.assertEqual(tests, {('4.13', '25.1', None)})

    def test_gpu_version_added_new(self):
        """When new GPU version is added, test with active OCP versions only."""
        diff = {'gpu-operator': {'25.3': '25.3.0'}}
        support_matrix = {
            "openshift_support": {
                "4.11": {"status": "maintenance", "gpu_operator_versions": ["25.1"]}
            },
            "defaults": {"unlisted_versions": {"status": "active"}}
        }
        tests = create_tests_matrix(
            diff, ['4.11', '4.13'], ['25.1', '25.3'], support_matrix)
        # Should only test with active OCP (4.13), not maintenance (4.11)
        self.assertEqual(tests, {('4.13', '25.3', None)})

    def test_ocp_version_changed_active(self):
        """When active OCP version gets patch, test with latest 2 GPU versions."""
        diff = {'ocp': {'4.12': '4.12.2'}}
        tests = create_tests_matrix(
            diff, ['4.12', '4.13'], ['24.4', '25.3'], default_support_matrix)
        self.assertEqual(tests, {('4.12', '24.4', None), ('4.12', '25.3', None)})

    def test_ocp_version_changed_maintenance(self):
        """When maintenance OCP version gets patch, test only with pinned GPU."""
        diff = {'ocp': {'4.12': '4.12.2'}}
        support_matrix = {
            "openshift_support": {
                "4.12": {"status": "maintenance", "gpu_operator_versions": ["25.3"]}
            },
            "defaults": {"unlisted_versions": {"status": "active"}}
        }
        tests = create_tests_matrix(
            diff, ['4.12', '4.13'], ['24.4', '25.3'], support_matrix)
        # Should only test with pinned version
        self.assertEqual(tests, {('4.12', '25.3', None)})

    def test_ocp_version_changed_maintenance_multiple_pins(self):
        """Test maintenance OCP with multiple pinned GPU versions."""
        diff = {'ocp': {'4.12': '4.12.2'}}
        support_matrix = {
            "openshift_support": {
                "4.12": {"status": "maintenance", "gpu_operator_versions": ["24.4", "25.3"]}
            },
            "defaults": {"unlisted_versions": {"status": "active"}}
        }
        tests = create_tests_matrix(
            diff, ['4.12', '4.13'], ['24.4', '25.3'], support_matrix)
        # Should test with both pinned versions
        self.assertEqual(tests, {('4.12', '24.4', None), ('4.12', '25.3', None)})

    def test_ocp_version_added_new(self):
        """New OCP version defaults to active, tests with latest 2 GPU."""
        diff = {'ocp': {'4.15': '4.15.0'}}
        tests = create_tests_matrix(
            diff, ['4.12', '4.13', '4.15'], ['24.4', '25.3'], default_support_matrix)
        self.assertEqual(tests, {('4.15', '24.4', None), ('4.15', '25.3', None)})

    def test_mixed_openshift_4_and_5_selection(self):
        """GPU changes select every active OpenShift 4 and 5 version."""
        diff = {'gpu-operator': {'26.7': '26.7.2'}}
        tests = create_tests_matrix(
            diff, ['4.20', '4.22', '5.0'], ['26.3', '26.7'], default_support_matrix
        )
        self.assertEqual(tests, {
            ('4.20', '26.7', None),
            ('4.22', '26.7', None),
            ('5.0', '26.7', None),
        })

    def test_active_ocp_with_version_constraint(self):
        """Active OCP with >=X.Y constraint should filter GPU versions."""
        diff = {'ocp': {'5.0': '5.0.2'}}
        support_matrix = {
            "openshift_support": {
                "5.0": {"status": "active", "gpu_operator_versions": ">=26.7"}
            },
            "defaults": {"unlisted_versions": {"status": "active"}}
        }
        tests = create_tests_matrix(
            diff, ['4.20', '5.0'], ['26.3', '26.7'], support_matrix)
        # 26.3 should be excluded from OCP 5.0 tests (doesn't satisfy >=26.7)
        self.assertEqual(tests, {('5.0', '26.7', None)})

    def test_active_ocp_constraint_excludes_all(self):
        """When no GPU versions satisfy the constraint, no tests are generated."""
        diff = {'ocp': {'5.0': '5.0.2'}}
        support_matrix = {
            "openshift_support": {
                "5.0": {"status": "active", "gpu_operator_versions": ">=27.0"}
            },
            "defaults": {"unlisted_versions": {"status": "active"}}
        }
        tests = create_tests_matrix(
            diff, ['5.0'], ['26.3', '26.7'], support_matrix)
        self.assertEqual(tests, set())

    def test_gpu_change_respects_ocp_constraint(self):
        """GPU operator changes should respect per-OCP version constraints."""
        diff = {'gpu-operator': {'26.3': '26.3.5'}}
        support_matrix = {
            "openshift_support": {
                "5.0": {"status": "active", "gpu_operator_versions": ">=26.7"}
            },
            "defaults": {"unlisted_versions": {"status": "active"}}
        }
        tests = create_tests_matrix(
            diff, ['4.20', '5.0'], ['26.3', '26.7'], support_matrix)
        # 26.3 should only test on 4.20 (active, no constraint), not on 5.0
        self.assertEqual(tests, {('4.20', '26.3', None)})

    def test_gpu_change_satisfies_constraint(self):
        """GPU operator changes that satisfy the constraint should include that OCP version."""
        diff = {'gpu-operator': {'26.7': '26.7.2'}}
        support_matrix = {
            "openshift_support": {
                "5.0": {"status": "active", "gpu_operator_versions": ">=26.7"}
            },
            "defaults": {"unlisted_versions": {"status": "active"}}
        }
        tests = create_tests_matrix(
            diff, ['4.20', '5.0'], ['26.3', '26.7'], support_matrix)
        # 26.7 satisfies >=26.7, so both OCP versions should be tested
        self.assertEqual(tests, {('4.20', '26.7', None), ('5.0', '26.7', None)})

    def test_mixed_maintenance_and_constraint(self):
        """Mixed maintenance (list) and active (constraint) OCP versions."""
        diff = {'ocp': {'4.17': '4.17.5', '5.0': '5.0.2'}}
        support_matrix = {
            "openshift_support": {
                "4.17": {"status": "maintenance", "gpu_operator_versions": ["26.3"]},
                "5.0": {"status": "active", "gpu_operator_versions": ">=26.7"}
            },
            "defaults": {"unlisted_versions": {"status": "active"}}
        }
        tests = create_tests_matrix(
            diff, ['4.17', '5.0'], ['26.3', '26.7'], support_matrix)
        # 4.17 maintenance: test with pinned 26.3
        # 5.0 active with >=26.7: test only with 26.7
        self.assertEqual(tests, {('4.17', '26.3', None), ('5.0', '26.7', None)})

    def test_no_changes(self):
        diff = {}
        tests = create_tests_matrix(
            diff, ['4.11', '4.13'], ['25.1', '25.3'], default_support_matrix)
        self.assertEqual(tests, set())


class TestVersionConstraint(unittest.TestCase):
    """Tests for PEP 440 version constraint parsing and filtering."""

    def test_is_version_constraint_gte(self):
        self.assertTrue(is_version_constraint(">=26.7"))
        self.assertTrue(is_version_constraint(">=1.0"))

    def test_is_version_constraint_other_operators(self):
        self.assertTrue(is_version_constraint("!=27.0"))
        self.assertTrue(is_version_constraint("<28.0"))
        self.assertTrue(is_version_constraint("<=26.7"))
        self.assertTrue(is_version_constraint(">26.3"))
        self.assertTrue(is_version_constraint("==26.7"))
        self.assertTrue(is_version_constraint("~=26.7"))

    def test_is_version_constraint_compound(self):
        self.assertTrue(is_version_constraint(">=26.7,!=27.0"))

    def test_is_version_constraint_whitespace_padded(self):
        self.assertTrue(is_version_constraint(" >=26.7"))
        self.assertTrue(is_version_constraint("  >=26.7"))
        self.assertTrue(is_version_constraint(" >=26.7 "))

    def test_is_version_constraint_false(self):
        self.assertFalse(is_version_constraint("26.7"))
        self.assertFalse(is_version_constraint(["26.7"]))
        self.assertFalse(is_version_constraint(None))

    def test_filter_gte_constraint(self):
        versions = ["25.3", "26.3", "26.7", "27.0"]
        self.assertEqual(
            filter_gpu_versions_by_constraint(versions, ">=26.7"),
            ["26.7", "27.0"])

    def test_filter_gte_constraint_exact_match(self):
        versions = ["26.3", "26.7"]
        self.assertEqual(
            filter_gpu_versions_by_constraint(versions, ">=26.7"),
            ["26.7"])

    def test_filter_gte_constraint_none_match(self):
        versions = ["25.3", "26.3"]
        self.assertEqual(
            filter_gpu_versions_by_constraint(versions, ">=26.7"),
            [])

    def test_filter_gte_constraint_all_match(self):
        versions = ["26.7", "27.0", "28.1"]
        self.assertEqual(
            filter_gpu_versions_by_constraint(versions, ">=26.7"),
            ["26.7", "27.0", "28.1"])

    def test_filter_compound_constraint(self):
        """Compound specifiers like '>=26.7,!=27.0' should exclude both."""
        versions = ["26.3", "26.7", "27.0", "27.1"]
        self.assertEqual(
            filter_gpu_versions_by_constraint(versions, ">=26.7,!=27.0"),
            ["26.7", "27.1"])

    def test_filter_lt_constraint(self):
        versions = ["25.3", "26.3", "26.7"]
        self.assertEqual(
            filter_gpu_versions_by_constraint(versions, "<26.7"),
            ["25.3", "26.3"])


class TestValidateGpuOperatorConfig(unittest.TestCase):
    """Tests for validate_gpu_operator_config."""

    def test_none_value_passes(self):
        """None value should not raise."""
        validate_gpu_operator_config("4.20", "active", None)

    def test_valid_constraint_on_active_passes(self):
        """A valid constraint on an active OCP version should not raise."""
        validate_gpu_operator_config("5.0", "active", ">=26.7")

    def test_valid_compound_constraint_on_active_passes(self):
        """A valid compound constraint on an active OCP version should not raise."""
        validate_gpu_operator_config("5.0", "active", ">=26.7,!=27.0")

    def test_valid_version_string_passes(self):
        """A valid bare version string should not raise."""
        validate_gpu_operator_config("4.17", "maintenance", "26.7")

    def test_valid_list_passes(self):
        """A valid list of versions should not raise."""
        validate_gpu_operator_config("4.17", "maintenance", ["26.3", "26.7"])

    def test_invalid_constraint_on_active_raises(self):
        """An invalid constraint string on an active OCP version should raise ValueError."""
        with self.assertRaises(ValueError) as ctx:
            validate_gpu_operator_config("5.0", "active", "=>26.7")
        self.assertIn("5.0", str(ctx.exception))
        self.assertIn("=>26.7", str(ctx.exception))

    def test_constraint_on_maintenance_raises(self):
        """A constraint string on a maintenance OCP version should raise ValueError."""
        with self.assertRaises(ValueError) as ctx:
            validate_gpu_operator_config("4.17", "maintenance", ">=26.7")
        self.assertIn("4.17", str(ctx.exception))
        self.assertIn(">=26.7", str(ctx.exception))

    def test_invalid_list_entry_raises(self):
        """A list with an invalid version string should raise ValueError."""
        with self.assertRaises(ValueError) as ctx:
            validate_gpu_operator_config("4.17", "maintenance", ["26.3", "bad"])
        self.assertIn("4.17", str(ctx.exception))

    def test_nonsense_string_raises(self):
        """A nonsense string should raise ValueError."""
        with self.assertRaises(ValueError):
            validate_gpu_operator_config("4.20", "active", "not-a-version")


class TestSelectionPathValidation(unittest.TestCase):
    """Tests that validation is enforced in the selection code paths."""

    def test_ocp_change_with_invalid_constraint_raises(self):
        """OCP version change with invalid constraint should raise ValueError."""
        diff = {'ocp': {'5.0': '5.0.2'}}
        support_matrix = {
            "openshift_support": {
                "5.0": {"status": "active", "gpu_operator_versions": "=>26.7"}
            },
            "defaults": {"unlisted_versions": {"status": "active"}}
        }
        with self.assertRaises(ValueError):
            create_tests_matrix(diff, ['5.0'], ['26.3', '26.7'], support_matrix)

    def test_gpu_change_with_invalid_constraint_raises(self):
        """GPU operator change with invalid constraint on OCP should raise ValueError."""
        diff = {'gpu-operator': {'26.7': '26.7.2'}}
        support_matrix = {
            "openshift_support": {
                "5.0": {"status": "active", "gpu_operator_versions": "=>26.7"}
            },
            "defaults": {"unlisted_versions": {"status": "active"}}
        }
        with self.assertRaises(ValueError):
            create_tests_matrix(diff, ['4.20', '5.0'], ['26.3', '26.7'], support_matrix)

    def test_ocp_change_maintenance_with_constraint_raises(self):
        """OCP version change for maintenance with constraint should raise ValueError."""
        diff = {'ocp': {'4.17': '4.17.5'}}
        support_matrix = {
            "openshift_support": {
                "4.17": {"status": "maintenance", "gpu_operator_versions": ">=26.7"}
            },
            "defaults": {"unlisted_versions": {"status": "active"}}
        }
        with self.assertRaises(ValueError):
            create_tests_matrix(diff, ['4.17'], ['26.3', '26.7'], support_matrix)

    def test_valid_constraint_filters_correctly(self):
        """Valid constraint should filter GPU versions correctly in selection path."""
        diff = {'ocp': {'5.0': '5.0.2'}}
        support_matrix = {
            "openshift_support": {
                "5.0": {"status": "active", "gpu_operator_versions": ">=26.7"}
            },
            "defaults": {"unlisted_versions": {"status": "active"}}
        }
        tests = create_tests_matrix(
            diff, ['5.0'], ['26.3', '26.7'], support_matrix)
        self.assertEqual(tests, {('5.0', '26.7', None)})

    def test_no_constraint_allows_all_versions(self):
        """No constraint should allow all GPU versions."""
        diff = {'ocp': {'4.20': '4.20.5'}}
        tests = create_tests_matrix(
            diff, ['4.20'], ['26.3', '26.7'], default_support_matrix)
        self.assertEqual(tests, {('4.20', '26.3', None), ('4.20', '26.7', None)})


class TestNormalizeGpuOperatorVersions(unittest.TestCase):
    """Tests for PEP 440 validation in normalize_gpu_operator_versions."""

    def test_none_returns_empty_list(self):
        self.assertEqual(normalize_gpu_operator_versions(None), [])

    def test_valid_version_string_returns_list(self):
        self.assertEqual(normalize_gpu_operator_versions("26.3"), ["26.3"])

    def test_valid_version_string_with_patch(self):
        self.assertEqual(normalize_gpu_operator_versions("26.3.1"), ["26.3.1"])

    def test_constraint_string_returned_as_is(self):
        result = normalize_gpu_operator_versions(">=26.7")
        self.assertEqual(result, ">=26.7")
        self.assertIsInstance(result, str)

    def test_compound_constraint_returned_as_is(self):
        result = normalize_gpu_operator_versions(">=26.7,!=27.0")
        self.assertEqual(result, ">=26.7,!=27.0")
        self.assertIsInstance(result, str)

    def test_valid_version_list(self):
        self.assertEqual(
            normalize_gpu_operator_versions(["26.3", "26.7"]),
            ["26.3", "26.7"])

    def test_invalid_string_raises_valueerror(self):
        with self.assertRaises(ValueError):
            normalize_gpu_operator_versions("not-a-version")

    def test_invalid_string_typo_raises_valueerror(self):
        with self.assertRaises(ValueError):
            normalize_gpu_operator_versions("26.3.x")

    def test_invalid_list_entry_raises_valueerror(self):
        with self.assertRaises(ValueError):
            normalize_gpu_operator_versions(["26.3", "bad"])

    def test_invalid_set_entry_raises_valueerror(self):
        with self.assertRaises(ValueError):
            normalize_gpu_operator_versions({"26.3", "bad"})

    def test_valid_set_returns_list(self):
        result = normalize_gpu_operator_versions({"26.3"})
        self.assertEqual(result, ["26.3"])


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
                '4.19': {'status': 'maintenance', 'pinned_gpu_operator': '24.6'}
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
                old_versions, new_versions, ocp_versions, support_matrix, check_catalog=True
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


class TestMain(unittest.TestCase):

    def run_update(self, version_content: str, latest_sha: str):
        with tempfile.TemporaryDirectory() as temp_dir:
            temp_path = Path(temp_dir)
            version_file = temp_path / "versions.json"
            tests_file = temp_path / "tests_to_trigger.txt"
            version_file.write_text(version_content)
            tests_file.write_text("stale command\n")

            settings = SimpleNamespace(
                version_file_path=str(version_file),
                tests_to_trigger_file_path=str(tests_file),
                support_matrix=default_support_matrix,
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

            return version_file.read_bytes(), tests_file.read_bytes()

    def test_no_changes_leave_version_file_byte_identical(self):
        """A no-op update must not rewrite the tracked version file."""
        version_json = json.dumps(base_versions, indent=4)

        for description, version_content in (
            ("with trailing newline", version_json + "\n"),
            ("without trailing newline", version_json),
        ):
            with self.subTest(description):
                version_bytes, tests_bytes = self.run_update(
                    version_content, base_versions["gpu-main-latest"]
                )

                self.assertEqual(version_bytes, version_content.encode())
                self.assertEqual(tests_bytes, b"")

    def test_changes_write_canonical_json_with_trailing_newline(self):
        """A real update should use stable JSON formatting."""
        version_json = json.dumps(base_versions, indent=4)
        version_bytes, tests_bytes = self.run_update(
            version_json, "B"
        )

        expected_versions = copy.deepcopy(base_versions)
        expected_versions["gpu-main-latest"] = "B"

        self.assertTrue(version_bytes.endswith(b"\n"))
        self.assertEqual(json.loads(version_bytes), expected_versions)
        self.assertIn(b"/test ", tests_bytes)


class TestCreateTestsCommands(unittest.TestCase):

    def test_default_no_suffix(self):
        """Commands without suffix should match existing behavior."""
        diff = {'ocp': {'4.20': '4.20.36'}}
        commands = create_tests_commands(
            diff, ['4.20'], ['26.3'], default_support_matrix)
        self.assertIn('/test 4.20-stable-nvidia-gpu-operator-e2e-26-3-x', commands)

    def test_command_suffix(self):
        """Commands with suffix should append it to job names."""
        diff = {'ocp': {'4.20': '4.20.36'}}
        commands = create_tests_commands(
            diff, ['4.20'], ['26.3'], default_support_matrix,
            test_command_suffix='-custom')
        self.assertIn('/test 4.20-stable-nvidia-gpu-operator-e2e-26-3-x-custom', commands)
        self.assertNotIn('/test 4.20-stable-nvidia-gpu-operator-e2e-26-3-x', commands)

    def test_command_suffix_master(self):
        """Master bundle changes with suffix should include it in the command."""
        diff = {'gpu-main-latest': 'B'}
        commands = create_tests_commands(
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

        commands = create_tests_commands(
            diff, ocp_releases, gpu_releases, default_support_matrix
        )
        suffixed_commands = create_tests_commands(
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
