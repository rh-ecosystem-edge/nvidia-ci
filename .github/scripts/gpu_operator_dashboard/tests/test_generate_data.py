import json
import os
import tempfile
import unittest
from pathlib import Path
from unittest import mock, TestCase

from gpu_operator_dashboard.fetch_ci_data import (
    apply_manual_notes, merge_and_save_results, process_tests_for_pr,
    OCP_FULL_VERSION,
    GPU_OPERATOR_VERSION, DRIVER_BRANCH, CLUSTER_POLICY_URL, STATUS_SUCCESS, STATUS_FAILURE,
    STATUS_ABORTED)

# Testing final logic of generate_ci_dashboard.py which stores the JSON test data


class TestSaveToJson(TestCase):
    def setUp(self):
        # Create a temporary directory for test files
        self.temp_dir = tempfile.TemporaryDirectory()
        self.output_dir = self.temp_dir.name
        self.test_file = "test_data.json"

    def tearDown(self):
        # Clean up the temporary directory
        self.temp_dir.cleanup()

    def test_save_new_data_to_empty_existing(self):
        """Test saving new data when existing_data is empty."""
        new_data = {
            "4.14": {
                "release_tests": [
                    {
                        OCP_FULL_VERSION: "4.14.1",
                        GPU_OPERATOR_VERSION: "23.9.0",
                        "test_status": STATUS_SUCCESS,
                        "prow_job_url": "https://prow.ci.openshift.org/view/gs/test-platform-results/pr-logs/pull/rh-ecosystem-edge_nvidia-ci/123/pull-ci-rh-ecosystem-edge-nvidia-ci-main-4.14-stable-nvidia-gpu-operator-e2e-23-9-x/456",
                        "job_timestamp": "1712345678"
                    }
                ],
                "bundle_tests": []
            }
        }
        existing_data = {}

        data_file = os.path.join(self.output_dir, self.test_file)
        merge_and_save_results(new_data, data_file, existing_data)

        # Read the saved file and verify its contents
        with open(data_file, 'r') as f:
            saved_data = json.load(f)

        # The saved data should have the separated structure
        expected_data = {
            "4.14": {
                "notes": [],
                "bundle_tests": [],
                "release_tests": [
                    {
                        OCP_FULL_VERSION: "4.14.1",
                        GPU_OPERATOR_VERSION: "23.9.0",
                        "test_status": STATUS_SUCCESS,
                        "prow_job_url": "https://prow.ci.openshift.org/view/gs/test-platform-results/pr-logs/pull/rh-ecosystem-edge_nvidia-ci/123/pull-ci-rh-ecosystem-edge-nvidia-ci-main-4.14-stable-nvidia-gpu-operator-e2e-23-9-x/456",
                        "job_timestamp": "1712345678"
                    }
                ],
                "job_history_links": []
            }
        }
        self.assertEqual(saved_data, expected_data)

    def test_merge_with_no_duplicates(self):
        """Test merging when no duplicates exist."""
        new_data = {
            "4.14": {
                "release_tests": [
                    {
                        OCP_FULL_VERSION: "4.14.1",
                        GPU_OPERATOR_VERSION: "23.9.0",
                        "test_status": STATUS_SUCCESS,
                        "prow_job_url": "https://prow.ci.openshift.org/view/gs/test-platform-results/pr-logs/pull/rh-ecosystem-edge_nvidia-ci/123/pull-ci-rh-ecosystem-edge-nvidia-ci-main-4.14-stable-nvidia-gpu-operator-e2e-23-9-x/456",
                        "job_timestamp": "1712345678"
                    }
                ],
                "bundle_tests": []
            }
        }
        existing_data = {
            "4.14": {
                "bundle_tests": [],
                "release_tests": [
                    {
                        OCP_FULL_VERSION: "4.14.2",
                        GPU_OPERATOR_VERSION: "24.3.0",
                        "test_status": STATUS_SUCCESS,
                        "prow_job_url": "https://prow.ci.openshift.org/view/gs/test-platform-results/pr-logs/pull/rh-ecosystem-edge_nvidia-ci/124/pull-ci-rh-ecosystem-edge-nvidia-ci-main-4.13-stable-nvidia-gpu-operator-e2e-23-9-x/457",
                        "job_timestamp": "1712345679"
                    }
                ]
            }
        }

        data_file = os.path.join(self.output_dir, self.test_file)
        merge_and_save_results(new_data, data_file, existing_data)

        # Read the saved file and verify its contents
        with open(data_file, 'r') as f:
            saved_data = json.load(f)

        # Both entries should be present
        self.assertEqual(len(saved_data["4.14"]["release_tests"]), 2)
        self.assertTrue(any(item[GPU_OPERATOR_VERSION]
                        == "23.9.0" for item in saved_data["4.14"]["release_tests"]))
        self.assertTrue(any(item[GPU_OPERATOR_VERSION]
                        == "24.3.0" for item in saved_data["4.14"]["release_tests"]))

    def test_release_version_deduplication(self):
        """Test that release tests keep only one result per version combination."""
        # Two different builds testing the same version combination
        item1 = {
            OCP_FULL_VERSION: "4.14.1",
            GPU_OPERATOR_VERSION: "23.9.0",
            "test_status": STATUS_SUCCESS,
            "prow_job_url": "https://prow.ci.openshift.org/view/gs/test-platform-results/pr-logs/pull/rh-ecosystem-edge_nvidia-ci/123/pull-ci-rh-ecosystem-edge-nvidia-ci-main-4.14-stable-nvidia-gpu-operator-e2e-23-9-x/456",
            "job_timestamp": "1712345678"
        }

        item2 = {
            OCP_FULL_VERSION: "4.14.1",  # Same version combination
            GPU_OPERATOR_VERSION: "23.9.0",  # Same version combination
            "test_status": STATUS_FAILURE,  # Different result from different build
            "prow_job_url": "https://prow.ci.openshift.org/view/gs/test-platform-results/pr-logs/pull/rh-ecosystem-edge_nvidia-ci/124/pull-ci-rh-ecosystem-edge-nvidia-ci-main-4.14-stable-nvidia-gpu-operator-e2e-23-9-x/457",
            "job_timestamp": "1712345680"  # Later timestamp
        }

        new_data = {
            "4.14": {
                "release_tests": [item1],
                "bundle_tests": []
            }
        }
        existing_data = {
            "4.14": {
                "bundle_tests": [],
                "release_tests": [item2]
            }
        }

        data_file = os.path.join(self.output_dir, self.test_file)
        merge_and_save_results(new_data, data_file, existing_data)

        with open(data_file, 'r') as f:
            saved_data = json.load(f)

        # Only one entry should be present per version combination (SUCCESS preferred)
        self.assertEqual(len(saved_data["4.14"]["release_tests"]), 1)
        self.assertEqual(saved_data["4.14"]["release_tests"][0]["test_status"], STATUS_SUCCESS)

    def test_different_ocp_keys(self):
        """Test merging data with different OCP keys."""
        new_data = {
            "4.14": {
                "release_tests": [
                    {
                        OCP_FULL_VERSION: "4.14.1",
                        GPU_OPERATOR_VERSION: "23.9.0",
                        "test_status": STATUS_SUCCESS,
                        "prow_job_url": "https://prow.ci.openshift.org/view/gs/test-platform-results/pr-logs/pull/rh-ecosystem-edge_nvidia-ci/123/pull-ci-rh-ecosystem-edge-nvidia-ci-main-4.14-stable-nvidia-gpu-operator-e2e-23-9-x/456",
                        "job_timestamp": "1712345678"
                    }
                ],
                "bundle_tests": []
            }
        }
        existing_data = {
            "4.13": {
                "bundle_tests": [],
                "release_tests": [
                    {
                        OCP_FULL_VERSION: "4.13.5",
                        GPU_OPERATOR_VERSION: "23.9.0",
                        "test_status": STATUS_SUCCESS,
                        "prow_job_url": "https://prow.ci.openshift.org/view/gs/test-platform-results/pr-logs/pull/rh-ecosystem-edge_nvidia-ci/124/pull-ci-rh-ecosystem-edge-nvidia-ci-main-4.13-stable-nvidia-gpu-operator-e2e-23-9-x/457",
                        "job_timestamp": "1712345679"
                    }
                ]
            }
        }

        data_file = os.path.join(self.output_dir, self.test_file)
        merge_and_save_results(new_data, data_file, existing_data)

        with open(data_file, 'r') as f:
            saved_data = json.load(f)

        # Both OCP keys should be present
        self.assertIn("4.14", saved_data)
        self.assertIn("4.13", saved_data)
        self.assertEqual(len(saved_data["4.14"]["release_tests"]), 1)
        self.assertEqual(len(saved_data["4.13"]["release_tests"]), 1)

    def test_release_success_preference(self):
        """Test that SUCCESS is preferred over FAILURE for same version combination."""
        new_item = {
            OCP_FULL_VERSION: "4.14.1",
            GPU_OPERATOR_VERSION: "23.9.0",
            "test_status": STATUS_SUCCESS,
            "prow_job_url": "https://prow.ci.openshift.org/view/gs/test-platform-results/pr-logs/pull/rh-ecosystem-edge_nvidia-ci/123/pull-ci-rh-ecosystem-edge-nvidia-ci-main-4.14-stable-nvidia-gpu-operator-e2e-23-9-x/456",
            "job_timestamp": "1712345678"
        }

        existing_item = {
            OCP_FULL_VERSION: "4.14.1",  # Same version combination
            GPU_OPERATOR_VERSION: "23.9.0",  # Same version combination
            "test_status": STATUS_FAILURE,  # Different test_status from different build
            "prow_job_url": "https://prow.ci.openshift.org/view/gs/test-platform-results/pr-logs/pull/rh-ecosystem-edge_nvidia-ci/124/pull-ci-rh-ecosystem-edge-nvidia-ci-main-4.14-stable-nvidia-gpu-operator-e2e-23-9-x/457",
            "job_timestamp": "1712345680"  # Different timestamp
        }

        new_data = {
            "4.14": {
                "release_tests": [new_item],
                "bundle_tests": []
            }
        }
        existing_data = {
            "4.14": {
                "bundle_tests": [],
                "release_tests": [existing_item]
            }
        }

        data_file = os.path.join(self.output_dir, self.test_file)
        merge_and_save_results(new_data, data_file, existing_data)

        with open(data_file, 'r') as f:
            saved_data = json.load(f)

        # Only one entry should remain (SUCCESS should be preferred over FAILURE)
        self.assertEqual(len(saved_data["4.14"]["release_tests"]), 1)
        self.assertEqual(saved_data["4.14"]["release_tests"][0]["test_status"], STATUS_SUCCESS)

    def test_bundle_tests_chronological_merge(self):
        """Test that bundle tests preserve all results chronologically."""
        existing_item = {
            OCP_FULL_VERSION: "4.14.1",
            GPU_OPERATOR_VERSION: "master",
            "test_status": STATUS_SUCCESS,
            "prow_job_url": "https://prow.ci.openshift.org/view/gs/test-platform-results/pr-logs/pull/rh-ecosystem-edge_nvidia-ci/123/pull-ci-rh-ecosystem-edge-nvidia-ci-main-4.14-stable-nvidia-gpu-operator-e2e-master/456",
            "job_timestamp": "1712345678"
        }
        new_item = {
            OCP_FULL_VERSION: "4.14.1",
            GPU_OPERATOR_VERSION: "master",
            "test_status": STATUS_FAILURE,  # Different build result
            "prow_job_url": "https://prow.ci.openshift.org/view/gs/test-platform-results/pr-logs/pull/rh-ecosystem-edge_nvidia-ci/125/pull-ci-rh-ecosystem-edge-nvidia-ci-main-4.14-stable-nvidia-gpu-operator-e2e-master/458",
            "job_timestamp": "1712345680"
        }

        new_data = {
            "4.14": {
                "bundle_tests": [new_item],
                "release_tests": []
            }
        }
        existing_data = {
            "4.14": {
                "bundle_tests": [existing_item],
                "release_tests": []
            }
        }

        data_file = os.path.join(self.output_dir, self.test_file)
        merge_and_save_results(new_data, data_file, existing_data)

        with open(data_file, 'r') as f:
            saved_data = json.load(f)

        # Both bundle test results should be preserved (different builds)
        self.assertEqual(len(saved_data["4.14"]["bundle_tests"]), 2)

        # Check that both items are present
        found_existing = any(
            item["test_status"] == STATUS_SUCCESS and "456" in item["prow_job_url"]
            for item in saved_data["4.14"]["bundle_tests"]
        )
        self.assertTrue(found_existing)

        found_new = any(
            item["test_status"] == STATUS_FAILURE and "458" in item["prow_job_url"]
            for item in saved_data["4.14"]["bundle_tests"]
        )
        self.assertTrue(found_new)

    @mock.patch('json.dump')
    def test_empty_new_data(self, mock_json_dump):
        """Test with empty new_data."""
        new_data = {}
        existing_data = {
            "4.14": {
                "bundle_tests": [],
                "release_tests": [
                    {
                        OCP_FULL_VERSION: "4.14.1",
                        GPU_OPERATOR_VERSION: "23.9.0",
                        "test_status": STATUS_SUCCESS,
                        "prow_job_url": "https://prow.ci.openshift.org/view/gs/test-platform-results/pr-logs/pull/rh-ecosystem-edge_nvidia-ci/123/pull-ci-rh-ecosystem-edge-nvidia-ci-main-4.14-stable-nvidia-gpu-operator-e2e-23-9-x/456",
                        "job_timestamp": "1712345678"
                    }
                ]
            }
        }

        data_file = os.path.join(self.output_dir, self.test_file)
        merge_and_save_results(new_data, data_file, existing_data)

        # Verify json.dump was called with the correct arguments
        mock_json_dump.assert_called_once()
        args, _ = mock_json_dump.call_args
        saved_data = args[0]

        # The existing data should remain unchanged
        self.assertEqual(saved_data, existing_data)

    def test_bundle_result_limit(self):
        """Test that bundle result limit is applied correctly."""
        bundle_items = []
        for i in range(5):
            bundle_items.append({
                OCP_FULL_VERSION: "4.14.1",
                GPU_OPERATOR_VERSION: "master",
                "test_status": STATUS_SUCCESS,
                "prow_job_url": f"https://prow.ci.openshift.org/view/gs/test-platform-results/pr-logs/pull/rh-ecosystem-edge_nvidia-ci/{123+i}/pull-ci-rh-ecosystem-edge-nvidia-ci-main-4.14-stable-nvidia-gpu-operator-e2e-master/{456+i}",
                "job_timestamp": str(1712345678 + i)
            })

        new_data = {
            "4.14": {
                "bundle_tests": bundle_items,
                "release_tests": []
            }
        }
        existing_data = {}

        data_file = os.path.join(self.output_dir, self.test_file)
        # Apply limit of 3 bundle results
        merge_and_save_results(new_data, data_file, existing_data, bundle_result_limit=3)

        with open(data_file, 'r') as f:
            saved_data = json.load(f)

        # Should only keep 3 most recent bundle results
        self.assertEqual(len(saved_data["4.14"]["bundle_tests"]), 3)
        # Should be sorted newest first
        timestamps = [int(item["job_timestamp"]) for item in saved_data["4.14"]["bundle_tests"]]
        self.assertEqual(timestamps, sorted(timestamps, reverse=True))

    def test_release_latest_timestamp_preference(self):
        """Test that for same status, latest timestamp is preferred in release tests."""
        # Two SUCCESS results with same version combination
        older_success = {
            OCP_FULL_VERSION: "4.14.1",
            GPU_OPERATOR_VERSION: "23.9.0",
            "test_status": STATUS_SUCCESS,
            "prow_job_url": "https://prow.ci.openshift.org/view/gs/test-platform-results/pr-logs/pull/rh-ecosystem-edge_nvidia-ci/123/pull-ci-rh-ecosystem-edge-nvidia-ci-main-4.14-stable-nvidia-gpu-operator-e2e-23-9-x/456",
            "job_timestamp": "1712345678"
        }

        newer_success = {
            OCP_FULL_VERSION: "4.14.1",  # Same version combination
            GPU_OPERATOR_VERSION: "23.9.0",  # Same version combination
            "test_status": STATUS_SUCCESS,  # Same status
            "prow_job_url": "https://prow.ci.openshift.org/view/gs/test-platform-results/pr-logs/pull/rh-ecosystem-edge_nvidia-ci/124/pull-ci-rh-ecosystem-edge-nvidia-ci-main-4.14-stable-nvidia-gpu-operator-e2e-23-9-x/457",
            "job_timestamp": "1712345680"  # Later timestamp
        }

        new_data = {
            "4.14": {
                "release_tests": [older_success],
                "bundle_tests": []
            }
        }
        existing_data = {
            "4.14": {
                "bundle_tests": [],
                "release_tests": [newer_success]
            }
        }

        data_file = os.path.join(self.output_dir, self.test_file)
        merge_and_save_results(new_data, data_file, existing_data)

        with open(data_file, 'r') as f:
            saved_data = json.load(f)

        # Should keep only the newer SUCCESS result
        self.assertEqual(len(saved_data["4.14"]["release_tests"]), 1)
        self.assertEqual(saved_data["4.14"]["release_tests"][0]["job_timestamp"], "1712345680")


    def test_driver_branch_preserved_through_merge(self):
        """Test that driver_branch is preserved when present and absent when not."""
        item_with_branch = {
            OCP_FULL_VERSION: "4.22.13",
            GPU_OPERATOR_VERSION: "26.3.3",
            "test_status": STATUS_SUCCESS,
            "prow_job_url": "https://prow.ci.openshift.org/view/gs/test-platform-results/pr-logs/pull/rh-ecosystem-edge_nvidia-ci/648/pull-ci-rh-ecosystem-edge-nvidia-ci-main-4.22-stable-nvidia-gpu-operator-e2e-26-3-x-signed/100",
            "job_timestamp": "1788519296",
            DRIVER_BRANCH: "580.178.04"
        }
        item_without_branch = {
            OCP_FULL_VERSION: "4.22.12",
            GPU_OPERATOR_VERSION: "26.3.3",
            "test_status": STATUS_SUCCESS,
            "prow_job_url": "https://prow.ci.openshift.org/view/gs/test-platform-results/pr-logs/pull/rh-ecosystem-edge_nvidia-ci/647/pull-ci-rh-ecosystem-edge-nvidia-ci-main-4.22-stable-nvidia-gpu-operator-e2e-26-3-x/200",
            "job_timestamp": "1788519200",
        }

        new_data = {
            "4.22": {
                "release_tests": [item_with_branch],
                "bundle_tests": []
            }
        }
        existing_data = {
            "4.22": {
                "bundle_tests": [],
                "release_tests": [item_without_branch]
            }
        }

        data_file = os.path.join(self.output_dir, self.test_file)
        merge_and_save_results(new_data, data_file, existing_data)

        with open(data_file, 'r') as f:
            saved_data = json.load(f)

        results = saved_data["4.22"]["release_tests"]
        self.assertEqual(len(results), 2)

        result_with = next(r for r in results if r[OCP_FULL_VERSION] == "4.22.13")
        self.assertEqual(result_with[DRIVER_BRANCH], "580.178.04")

        result_without = next(r for r in results if r[OCP_FULL_VERSION] == "4.22.12")
        self.assertNotIn(DRIVER_BRANCH, result_without)


class TestManualNotes(TestCase):
    def setUp(self):
        self.temp_dir = tempfile.TemporaryDirectory()
        self.output_dir = self.temp_dir.name
        self.test_file = "test_data.json"

    def tearDown(self):
        self.temp_dir.cleanup()

    def test_manual_notes_create_missing_sections(self):
        """Manual notes create an OCP section even when no results exist."""
        manual_notes = {
            "5.0": ["Use a RHEL 10-compatible driver image."]
        }
        data_file = os.path.join(self.output_dir, self.test_file)

        merge_and_save_results(
            {}, data_file, existing_results={}, manual_notes=manual_notes
        )

        with open(data_file, "r", encoding="utf-8") as f:
            saved_data = json.load(f)

        self.assertEqual(saved_data, {
            "5.0": {
                "notes": ["Use a RHEL 10-compatible driver image."],
                "bundle_tests": [],
                "release_tests": [],
                "job_history_links": [],
            }
        })

    def test_manual_notes_replace_baseline_notes(self):
        """Manual notes replace any notes carried in the baseline data."""
        results = {
            "5.0": {
                "notes": ["Baseline-only note"],
                "bundle_tests": [],
                "release_tests": [],
                "job_history_links": [],
            }
        }

        results = apply_manual_notes(
            results,
            {"5.0": ["Manual note"]},
        )

        self.assertEqual(results["5.0"]["notes"], ["Manual note"])

    def test_manual_notes_remove_unmanaged_baseline_notes(self):
        """Baseline notes are not retained when no manual note is defined."""
        results = {
            "4.14": {
                "notes": ["Baseline-only note"],
                "bundle_tests": [],
                "release_tests": [],
                "job_history_links": [],
            }
        }

        results = apply_manual_notes(results, {"5.0": ["Manual note"]})

        self.assertEqual(results["4.14"]["notes"], [])
        self.assertEqual(results["5.0"]["notes"], ["Manual note"])


class TestProcessTestsForOpenShiftFive(TestCase):
    @mock.patch('gpu_operator_dashboard.fetch_ci_data.fetch_gcs_file_content')
    @mock.patch('gpu_operator_dashboard.fetch_ci_data.http_get_json')
    @mock.patch.dict(os.environ, {'PROW_TOKEN': ''})
    def test_groups_openshift_5_build_by_minor_version(self, mock_list, mock_fetch_content):
        """Share one filtered listing and one outcome read with targeted packaging."""
        job_name = (
            'pull-ci-rh-ecosystem-edge-nvidia-ci-main-'
            '5.0-stable-nvidia-gpu-operator-e2e-26-3-x'
        )
        build_path = f'pr-logs/pull/rh-ecosystem-edge_nvidia-ci/123/{job_name}/100'
        finished_file = {'name': f'{build_path}/finished.json'}
        artifact_path = (
            f'{build_path}/artifacts/nvidia-gpu-operator-e2e-26-3-x/'
            'gpu-operator-e2e/artifacts'
        )
        ocp_file = {'name': f'{artifact_path}/ocp.version'}
        gpu_file = {'name': f'{artifact_path}/operator.version'}
        policy_path = f'{artifact_path}/gpu-operator-tests-must-gather/gpu-must-gather/cluster_policy.yaml'
        policy_file = {'name': policy_path}
        public_policy = policy_path.replace('/gpu-must-gather/', '/public-configuration/')
        nfd_path = f'{artifact_path}/gpu-operator-tests-must-gather/public-configuration/nodefeaturediscovery.yaml'
        nfd_file = {'name': nfd_path}
        unfinished_policy = {'name': policy_path.replace('/100/artifacts/', '/101/artifacts/')}
        unrelated_policy = {'name': f'{artifact_path}/example/cluster_policy.yaml'}
        other_variant = {'name': finished_file['name'].replace('-26-3-x/', '-26-3-x-signed/')}

        def listing(_url, params, headers):
            for name in ('finished.json', 'ocp.version', 'operator.version', 'cluster_policy.yaml', 'nodefeaturediscovery.yaml'):
                self.assertIn(name, params['matchGlob'])
            return {'items': [finished_file, ocp_file, gpu_file, policy_file, {'name': public_policy}, nfd_file,
                              unfinished_policy, unrelated_policy, other_variant]}

        mock_list.side_effect = listing

        def file_content(path):
            if path.endswith('finished.json'):
                return '{"result": "SUCCESS", "timestamp": "1788519296"}'
            if path.endswith('ocp.version'):
                return '5.0.2'
            if path.endswith('operator.version'):
                return '26.3.3'
            raise AssertionError(f'Unexpected file requested: {path}')

        mock_fetch_content.side_effect = file_content

        job_history_url = (
            'https://prow.ci.openshift.org/job-history/'
            'gs/test-platform-results-public/pr-logs/directory/'
            f'{job_name}'
        )

        results_by_ocp = {}
        with tempfile.TemporaryDirectory() as directory:
            inventory = Path(directory) / 'inventory.json'
            process_tests_for_pr('123', results_by_ocp, inventory_output=inventory)
            builds = json.loads(inventory.read_text())
        self.assertEqual(list(builds), [build_path])
        self.assertIn(public_policy.removeprefix(f'{build_path}/'), builds[build_path]['files'])
        self.assertNotIn(policy_path.removeprefix(f'{build_path}/'), builds[build_path]['files'])
        self.assertIn(nfd_path.removeprefix(f'{build_path}/'), builds[build_path]['files'])
        mock_list.assert_called_once()
        self.assertEqual(mock_fetch_content.call_args_list.count(mock.call(finished_file['name'])), 1)
        self.assertEqual(list(results_by_ocp), ['5.0'])
        release_tests = results_by_ocp['5.0']['release_tests']
        self.assertEqual(len(release_tests), 1)
        self.assertEqual(release_tests[0][OCP_FULL_VERSION], '5.0.2')
        self.assertEqual(release_tests[0][GPU_OPERATOR_VERSION], '26.3.3')
        self.assertEqual(release_tests[0][CLUSTER_POLICY_URL],
                         f'https://gcs.ci.openshift.org/gcs/test-platform-results-public/{policy_path}')
        self.assertIn(job_name, release_tests[0]['prow_job_url'])
        self.assertIn(job_history_url, results_by_ocp['5.0']['job_history_links'])


if __name__ == '__main__':
    unittest.main()
