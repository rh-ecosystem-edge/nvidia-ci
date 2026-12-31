from unittest import TestCase
from unittest.mock import patch
from datetime import datetime, timezone

from common.html_builders import build_notes, render_note
from operator_run_pages import must_gather
from gpu_operator_dashboard.generate_ci_dashboard import (
    build_bundle_info, build_catalog_table_rows, build_topbar,
    has_valid_semantic_versions, generate_test_matrix, sort_ocp_minor_versions)
from gpu_operator_dashboard.fetch_ci_data import (
    OCP_FULL_VERSION, GPU_OPERATOR_VERSION, DRIVER_BRANCH,
    STATUS_ABORTED, STATUS_SUCCESS, STATUS_FAILURE)


class TestBuildBundleInfo(TestCase):
    def test_empty_bundle_results(self):
        """Test build_bundle_info with empty bundle_results."""
        bundle_html = build_bundle_info([])
        self.assertEqual(bundle_html, "")

    def test_sorting_by_timestamp(self):
        """Test that bundles are sorted by timestamp (newest first)."""
        bundle_results = [
            {
                "test_status": STATUS_SUCCESS,
                "job_timestamp": 1712000000,  # Oldest
                "prow_job_url": "https://example.com/job1"
            },
            {
                "test_status": STATUS_FAILURE,
                "job_timestamp": 1712100000,  # Middle
                "prow_job_url": "https://example.com/job2"
            },
            {
                "test_status": STATUS_SUCCESS,
                "job_timestamp": 1712200000,  # Newest
                "prow_job_url": "https://example.com/job3"
            }
        ]

        bundle_html = build_bundle_info(bundle_results)

        # The newest timestamp should be used for the "Last Bundle Job Date"
        newest_date = datetime.fromtimestamp(
            1712200000, timezone.utc).strftime("%Y-%m-%d %H:%M:%S UTC")
        self.assertIn(
            f"Last Bundle Job Date:</strong> {newest_date}", bundle_html)

        # The order in the HTML should be newest to oldest
        # Check that the links appear in the correct order
        pos1 = bundle_html.find("https://example.com/job3")  # Newest
        pos2 = bundle_html.find("https://example.com/job2")  # Middle
        pos3 = bundle_html.find("https://example.com/job1")  # Oldest

        self.assertGreater(pos1, 0)  # Should be found
        self.assertGreater(pos2, pos1)  # Middle comes after newest
        self.assertGreater(pos3, pos2)  # Oldest comes after middle

    def test_html_structure(self):
        """Test the overall HTML structure and CSS classes."""
        bundle_results = [
            {
                "test_status": STATUS_SUCCESS,
                "job_timestamp": 1712200000,
                "prow_job_url": "https://example.com/job1"
            },
            {
                "test_status": STATUS_FAILURE,
                "job_timestamp": 1712100000,
                "prow_job_url": "https://example.com/job2"
            }
        ]

        bundle_html = build_bundle_info(bundle_results)

        # Check for required HTML elements and CSS classes
        self.assertIn('<div class="history-bar-inner history-bar-outer"', bundle_html)
        self.assertIn(
            '<div class=\'history-square history-success\'', bundle_html)
        self.assertIn(
            '<div class=\'history-square history-failure\'', bundle_html)
        self.assertIn("data-url='https://example.com/job1'", bundle_html)
        self.assertIn("data-url='https://example.com/job2'", bundle_html)
        self.assertIn("onclick='window.open(this.dataset.url, \"_blank\")'", bundle_html)

    def test_status_classes(self):
        """Test that different statuses get different CSS classes."""
        bundle_results = [
            {
                "test_status": STATUS_SUCCESS,
                "job_timestamp": 1712200000,
                "prow_job_url": "https://example.com/job1"
            },
            {
                "test_status": STATUS_FAILURE,
                "job_timestamp": 1712100000,
                "prow_job_url": "https://example.com/job2"
            },
            {
                "test_status": "UNKNOWN",  # Unknown status
                "job_timestamp": 1712000000,
                "prow_job_url": "https://example.com/job3"
            }
        ]

        bundle_html = build_bundle_info(bundle_results)

        # Verify CSS classes
        self.assertIn('history-square history-success', bundle_html)
        self.assertIn('history-square history-failure', bundle_html)
        # Unknown status uses aborted class
        self.assertIn('history-square history-aborted', bundle_html)

    def test_publication_manifest_uses_displayed_runs(self):
        success_build = (
            "pr-logs/pull/rh-ecosystem-edge_nvidia-ci/925/"
            "pull-ci-rh-ecosystem-edge-nvidia-ci-main-4.22-stable-"
            "nvidia-gpu-operator-e2e-26-3-x-signed/42"
        )
        failed_build = success_build.removesuffix("42") + "43"
        newer_failed_build = success_build.removesuffix("42") + "44"
        rows = [
            {
                OCP_FULL_VERSION: "4.22.1",
                GPU_OPERATOR_VERSION: version,
                "test_status": status,
                "job_timestamp": timestamp,
                "prow_job_url": must_gather.PROW_URL + path + "/artifacts/gpu",
            }
            for version, status, timestamp, path in (
                ("26.3.1", STATUS_SUCCESS, "100", success_build),
                ("26.3.1", STATUS_FAILURE, "200", failed_build),
                ("26.3.2", STATUS_FAILURE, "300", newer_failed_build),
            )
        ]

        publication_builds = set()
        build_catalog_table_rows(
            rows, publication_builds=publication_builds
        )

        self.assertEqual(publication_builds, {success_build, newer_failed_build})

    def test_publication_manifest_keeps_rendering_ineligible_links(self):
        eligible_url = must_gather.PROW_URL + (
            "pr-logs/pull/rh-ecosystem-edge_nvidia-ci/925/"
            "pull-ci-rh-ecosystem-edge-nvidia-ci-main-4.22-stable-"
            "nvidia-gpu-operator-e2e-26-3-x-signed/42"
        )
        ineligible_url = "https://storage.googleapis.com/example/older-result/43"
        rows = [
            {
                OCP_FULL_VERSION: "4.22.1",
                GPU_OPERATOR_VERSION: version,
                "test_status": STATUS_SUCCESS,
                "job_timestamp": timestamp,
                "prow_job_url": url,
            }
            for version, timestamp, url in (
                ("26.3.1", "100", eligible_url),
                ("26.3.2", "200", ineligible_url),
            )
        ]

        publication_builds = set()
        html = build_catalog_table_rows(
            rows, publication_builds=publication_builds
        )

        self.assertEqual(
            publication_builds,
            {eligible_url.removeprefix(must_gather.PROW_URL)},
        )
        self.assertIn('class="success-link">26.3.1</a>', html)
        self.assertIn('class="success-link">26.3.2</a>', html)

    def test_timestamp_formatting(self):
        """Test that timestamps are correctly formatted using the newest (leftmost) bundle."""
        bundle_results = [
            {
                "test_status": STATUS_FAILURE,
                "job_timestamp": 1712100000,
                "prow_job_url": "https://example.com/job2"
            },
            {
                "test_status": STATUS_SUCCESS,
                "job_timestamp": 1712200000,
                "prow_job_url": "https://example.com/job1"
            }
        ]
        # The newest (leftmost) bundle has job_timestamp 1712200000.
        expected_date = datetime.fromtimestamp(
            1712200000, timezone.utc).strftime("%Y-%m-%d %H:%M:%S UTC")
        bundle_html = build_bundle_info(bundle_results)

        # Verify that the "Last Bundle Job Date" is derived from the newest bundle.
        self.assertIn(
            f'Last Bundle Job Date:</strong> {expected_date}', bundle_html)
        # Also, check that the tooltip span for the newest bundle is correctly formatted.
        self.assertIn('history-square-tooltip', bundle_html)
        self.assertIn(
            f"Status: SUCCESS | Timestamp: {expected_date}", bundle_html)

    def test_catalog_regular_table_integrity(self):
        """Test that the catalog-regular table:
           - Contains only entries with test_status SUCCESS
           - Has no duplication of (OCP, GPU) combinations,
             retaining only the entry with the latest job_timestamp.
        """
        # Create a list of regular results with potential duplicates.
        regular_results = [
            {
                OCP_FULL_VERSION: "4.14.48",
                GPU_OPERATOR_VERSION: "24.6.2",
                "test_status": STATUS_SUCCESS,
                "prow_job_url": "https://example.com/1",
                "job_timestamp": 100
            },
            {
                OCP_FULL_VERSION: "4.14.48",
                GPU_OPERATOR_VERSION: "24.6.2",
                "test_status": STATUS_SUCCESS,
                "prow_job_url": "https://example.com/1-dup",
                "job_timestamp": 200  # Latest for this GPU
            },
            {
                OCP_FULL_VERSION: "4.14.48",
                GPU_OPERATOR_VERSION: "24.9.2",
                "test_status": STATUS_SUCCESS,
                "prow_job_url": "https://example.com/2",
                "job_timestamp": 150
            },
            {
                OCP_FULL_VERSION: "4.14.48",
                GPU_OPERATOR_VERSION: "25.0.0",
                "test_status": STATUS_FAILURE,  # Not SUCCESS, should be excluded
                "prow_job_url": "https://example.com/3-fail",
                "job_timestamp": 300
            },
        ]
        # Mimic the filtering done in the UI generation:
        filtered_regular = [r for r in regular_results if r.get(
            "test_status") == "SUCCESS"]
        html = build_catalog_table_rows(filtered_regular)

        # Ensure that each GPU version appears only once in the HTML.
        self.assertEqual(html.count("24.6.2"), 1)
        self.assertEqual(html.count("24.9.2"), 1)
        # Verify that the deduplication logic selected the entry with the latest job_timestamp.
        self.assertIn('href="https://example.com/1-dup"', html)
        # Ensure that the entry with test_status FAILURE (gpu "25.0.0") does not appear.
        self.assertNotIn("25.0.0", html)

    def test_failed_only_combinations_displayed(self):
        """Test that combinations with only failed results are displayed as failed."""
        regular_results = [
            # Combination 1: GPU version 23.9.0 has both success and failure - should show as success
            {
                OCP_FULL_VERSION: "4.14.1",
                GPU_OPERATOR_VERSION: "23.9.0",
                "test_status": STATUS_SUCCESS,
                "prow_job_url": "https://example.com/job1-success",
                "job_timestamp": "1712345678"
            },
            {
                OCP_FULL_VERSION: "4.14.1",
                GPU_OPERATOR_VERSION: "23.9.0",
                "test_status": STATUS_FAILURE,
                "prow_job_url": "https://example.com/job1-failure",
                "job_timestamp": "1712345679"
            },
            # Combination 2: GPU version 23.8.0 has only failures - should show as failed
            {
                OCP_FULL_VERSION: "4.14.1",
                GPU_OPERATOR_VERSION: "23.8.0",
                "test_status": STATUS_FAILURE,
                "prow_job_url": "https://example.com/job2-failure1",
                "job_timestamp": "1712345680"
            },
            {
                OCP_FULL_VERSION: "4.14.1",
                GPU_OPERATOR_VERSION: "23.8.0",
                "test_status": STATUS_FAILURE,
                "prow_job_url": "https://example.com/job2-failure2",
                "job_timestamp": "1712345681"
            }
        ]

        html = build_catalog_table_rows(regular_results)

        # Should contain both GPU versions
        self.assertIn("23.9.0", html)
        self.assertIn("23.8.0", html)

        # 23.9.0 should be marked as successful (has success-link class)
        self.assertIn('class="success-link">23.9.0</a>', html)

        # 23.8.0 should be marked as failed (has failed-link class and (Failed) suffix)
        self.assertIn('class="failed-link">23.8.0 (Failed)</a>', html)

        # Should link to the correct URLs (latest success for 23.9.0, latest failure for 23.8.0)
        self.assertIn('href="https://example.com/job1-success"', html)
        self.assertIn('href="https://example.com/job2-failure2"', html)

    def test_mixed_success_failure_priority(self):
        """Test that if any test succeeds for a combination, it's marked as successful."""
        regular_results = [
            # Older failure
            {
                OCP_FULL_VERSION: "4.13.5",
                GPU_OPERATOR_VERSION: "23.9.0",
                "test_status": STATUS_FAILURE,
                "prow_job_url": "https://example.com/old-failure",
                "job_timestamp": "1712345600"
            },
            # Newer success - this should be the one shown
            {
                OCP_FULL_VERSION: "4.13.5",
                GPU_OPERATOR_VERSION: "23.9.0",
                "test_status": STATUS_SUCCESS,
                "prow_job_url": "https://example.com/new-success",
                "job_timestamp": "1712345700"
            },
            # Even newer failure - should be ignored since we have a success
            {
                OCP_FULL_VERSION: "4.13.5",
                GPU_OPERATOR_VERSION: "23.9.0",
                "test_status": STATUS_FAILURE,
                "prow_job_url": "https://example.com/newer-failure",
                "job_timestamp": "1712345800"
            }
        ]

        html = build_catalog_table_rows(regular_results)

        # Should show as successful and link to the success URL
        self.assertIn('class="success-link">23.9.0</a>', html)
        self.assertIn('href="https://example.com/new-success"', html)

        # Should not contain the failed styling or failure URLs
        self.assertNotIn('23.9.0 (Failed)', html)
        self.assertNotIn('class="failed-link"', html)


class TestSemanticVersionValidation(TestCase):
    """Test cases for semantic version validation."""

    def test_valid_semantic_versions(self):
        """Test that valid semantic versions are accepted."""
        valid_result = {
            OCP_FULL_VERSION: "4.14.1",
            GPU_OPERATOR_VERSION: "23.9.0",
            "test_status": STATUS_SUCCESS,
            "prow_job_url": "https://example.com/job1",
            "job_timestamp": "1712345678"
        }

        self.assertTrue(has_valid_semantic_versions(valid_result, operator_key=GPU_OPERATOR_VERSION))

    def test_gpu_version_with_suffix(self):
        """Test that GPU versions with suffix (like bundle) are handled correctly."""
        result_with_suffix = {
            OCP_FULL_VERSION: "4.13.5",
            GPU_OPERATOR_VERSION: "23.9.0(bundle)",
            "test_status": STATUS_SUCCESS,
            "prow_job_url": "https://example.com/job1",
            "job_timestamp": "1712345678"
        }

        self.assertTrue(has_valid_semantic_versions(result_with_suffix, operator_key=GPU_OPERATOR_VERSION))

    def test_invalid_ocp_version(self):
        """Test that invalid OCP versions are rejected."""
        invalid_ocp_result = {
            OCP_FULL_VERSION: "4.14.invalid",
            GPU_OPERATOR_VERSION: "23.9.0",
            "test_status": STATUS_SUCCESS,
            "prow_job_url": "https://example.com/job1",
            "job_timestamp": "1712345678"
        }

        self.assertFalse(has_valid_semantic_versions(invalid_ocp_result, operator_key=GPU_OPERATOR_VERSION))

    def test_invalid_gpu_version(self):
        """Test that invalid GPU operator versions are rejected."""
        invalid_gpu_result = {
            OCP_FULL_VERSION: "4.14.1",
            GPU_OPERATOR_VERSION: "invalid.version",
            "test_status": STATUS_SUCCESS,
            "prow_job_url": "https://example.com/job1",
            "job_timestamp": "1712345678"
        }

        self.assertFalse(has_valid_semantic_versions(invalid_gpu_result, operator_key=GPU_OPERATOR_VERSION))

    def test_missing_versions(self):
        """Test that missing version fields are rejected."""
        # Missing OCP version
        missing_ocp = {
            GPU_OPERATOR_VERSION: "23.9.0",
            "test_status": STATUS_SUCCESS,
            "prow_job_url": "https://example.com/job1",
            "job_timestamp": "1712345678"
        }
        self.assertFalse(has_valid_semantic_versions(missing_ocp, operator_key=GPU_OPERATOR_VERSION))

        # Missing GPU version
        missing_gpu = {
            OCP_FULL_VERSION: "4.14.1",
            "test_status": STATUS_SUCCESS,
            "prow_job_url": "https://example.com/job1",
            "job_timestamp": "1712345678"
        }
        self.assertFalse(has_valid_semantic_versions(missing_gpu, operator_key=GPU_OPERATOR_VERSION))

    def test_empty_versions(self):
        """Test that empty version fields are rejected."""
        empty_versions = {
            OCP_FULL_VERSION: "",
            GPU_OPERATOR_VERSION: "",
            "test_status": STATUS_SUCCESS,
            "prow_job_url": "https://example.com/job1",
            "job_timestamp": "1712345678"
        }

        self.assertFalse(has_valid_semantic_versions(empty_versions, operator_key=GPU_OPERATOR_VERSION))

    def test_master_version_rejected(self):
        """Test that 'master' GPU version is rejected for regular results."""
        master_version = {
            OCP_FULL_VERSION: "4.14.1",
            GPU_OPERATOR_VERSION: "master",
            "test_status": STATUS_SUCCESS,
            "prow_job_url": "https://example.com/job1",
            "job_timestamp": "1712345678"
        }

        self.assertFalse(has_valid_semantic_versions(master_version, operator_key=GPU_OPERATOR_VERSION))

    def test_integration_with_table_rows(self):
        """Test that invalid semantic versions are filtered out in the full processing flow."""
        # This test demonstrates the integration between semantic version validation
        # and the table generation
        regular_results = [
            # Valid entry - should appear
            {
                OCP_FULL_VERSION: "4.14.1",
                GPU_OPERATOR_VERSION: "23.9.0",
                "test_status": STATUS_SUCCESS,
                "prow_job_url": "https://example.com/valid",
                "job_timestamp": "1712345678"
            },
            # Invalid OCP version - should be filtered out before reaching build_catalog_table_rows
            {
                OCP_FULL_VERSION: "invalid.ocp",
                GPU_OPERATOR_VERSION: "23.9.0",
                "test_status": STATUS_SUCCESS,
                "prow_job_url": "https://example.com/invalid-ocp",
                "job_timestamp": "1712345679"
            },
            # Invalid GPU version - should be filtered out before reaching build_catalog_table_rows
            {
                OCP_FULL_VERSION: "4.14.1",
                GPU_OPERATOR_VERSION: "invalid.gpu",
                "test_status": STATUS_SUCCESS,
                "prow_job_url": "https://example.com/invalid-gpu",
                "job_timestamp": "1712345680"
            }
        ]

        # Filter results using the same logic as the main code
        filtered_results = [r for r in regular_results if has_valid_semantic_versions(r, operator_key=GPU_OPERATOR_VERSION)]

        # Only the valid entry should remain
        self.assertEqual(len(filtered_results), 1)
        self.assertEqual(filtered_results[0]["prow_job_url"], "https://example.com/valid")

        # Generate HTML table with filtered results
        html = build_catalog_table_rows(filtered_results)

        # Should contain the valid entry
        self.assertIn("23.9.0", html)
        self.assertIn("4.14.1", html)
        self.assertIn("https://example.com/valid", html)

        # Should not contain the invalid entries
        self.assertNotIn("invalid-ocp", html)
        self.assertNotIn("invalid-gpu", html)


class TestManualNoteRendering(TestCase):
    def test_renders_markdown_link(self):
        """Markdown links render as clickable, escaped HTML anchors."""
        note = "See [OCPBUGS-1](https://example.com/issues/1) for details."

        rendered = render_note(note)

        self.assertIn(
            '<a href="https://example.com/issues/1" '
            'target="_blank" rel="noopener noreferrer">OCPBUGS-1</a>',
            rendered,
        )

    def test_renders_bold_and_italic(self):
        """Manual notes support simple bold and italic markup."""
        rendered = render_note("**Important** and *note*")

        self.assertEqual(rendered, "<strong>Important</strong> and <em>note</em>")

    def test_escapes_html_in_note_text(self):
        """Raw HTML in manual notes remains escaped."""
        rendered = render_note("<script>alert('x')</script>")

        self.assertNotIn("<script>", rendered)
        self.assertIn("&lt;script&gt;", rendered)

    def test_build_notes_uses_safe_renderer(self):
        """build_notes renders manual-note markup without exposing raw HTML."""
        html_result = build_notes([
            "See [issue](https://example.com/issue) and **bold** text"
        ])

        self.assertIn('href="https://example.com/issue"', html_result)
        self.assertIn("<strong>bold</strong>", html_result)
        self.assertIn('class="note-item"', html_result)

    def test_malformed_url_renders_safe_literal_note(self):
        """A malformed URL keeps its note visible as escaped literal text."""
        note = "Broken [<script>](https://[invalid) end"

        rendered = render_note(note)

        self.assertNotIn("<a ", rendered)
        self.assertNotIn("<script>", rendered)
        self.assertIn("Broken", rendered)
        self.assertIn("&lt;script&gt;", rendered)
        self.assertIn("https://[invalid", rendered)
        self.assertIn("end", rendered)


class TestSortOpenShiftVersions(TestCase):
    def test_sorts_mixed_openshift_4_and_5_numerically(self):
        """OpenShift 5.0 sorts ahead of all OpenShift 4 minor versions."""
        result = sort_ocp_minor_versions(['4.22', '5.0', '4.10', '4.9'])
        self.assertEqual(result, ['5.0', '4.22', '4.10', '4.9'])


class TestGenerateTestMatrix(TestCase):
    """Test cases for the main generate_test_matrix function with separated data structure."""

    @patch('gpu_operator_dashboard.generate_ci_dashboard.load_template')
    def test_generate_test_matrix_with_separated_structure(self, mock_load_template):
        """Test that generate_test_matrix works with the new separated bundle_tests and release_tests structure."""
        # Mock templates
        mock_load_template.side_effect = [
            '<html><head><title>Test Matrix</title></head><body>',  # header.html
            '<div id="ocp-{ocp_key}"><h2>{ocp_key}</h2>{notes}{table_rows}{bundle_info}</div>',  # main_table.html
            '<div class="footer">Last updated: {LAST_UPDATED}</div></body></html>'  # footer.html
        ]

        # Test data with new separated structure
        ocp_data = {
            '4.14': {
                'notes': ['Test note for 4.14'],
                'bundle_tests': [
                    {
                        OCP_FULL_VERSION: '4.14.1',
                        GPU_OPERATOR_VERSION: 'master',
                        'test_status': STATUS_SUCCESS,
                        'prow_job_url': 'https://example.com/bundle-job1',
                        'job_timestamp': '1712345678'
                    },
                    {
                        OCP_FULL_VERSION: '4.14.1',
                        GPU_OPERATOR_VERSION: 'master',
                        'test_status': STATUS_FAILURE,
                        'prow_job_url': 'https://example.com/bundle-job2',
                        'job_timestamp': '1712345680'
                    }
                ],
                'release_tests': [
                    {
                        OCP_FULL_VERSION: '4.14.1',
                        GPU_OPERATOR_VERSION: '23.9.0',
                        'test_status': STATUS_SUCCESS,
                        'prow_job_url': 'https://example.com/release-job1',
                        'job_timestamp': '1712345679'
                    },
                    {
                        OCP_FULL_VERSION: '4.14.2',
                        GPU_OPERATOR_VERSION: '24.3.0',
                        'test_status': STATUS_SUCCESS,
                        'prow_job_url': 'https://example.com/release-job2',
                        'job_timestamp': '1712345681'
                    }
                ]
            },
            '4.13': {
                'notes': [],
                'bundle_tests': [],
                'release_tests': [
                    {
                        OCP_FULL_VERSION: '4.13.5',
                        GPU_OPERATOR_VERSION: '23.6.0',
                        'test_status': STATUS_SUCCESS,
                        'prow_job_url': 'https://example.com/release-job3',
                        'job_timestamp': '1712345682'
                    }
                ]
            }
        }

        # Generate HTML
        html_result = generate_test_matrix(ocp_data)

        # Verify that the function ran without errors and generated HTML
        self.assertIsInstance(html_result, str)
        self.assertGreater(len(html_result), 100)  # Should generate substantial HTML

        # Verify basic HTML structure
        self.assertIn('<html>', html_result)
        self.assertIn('</html>', html_result)
        self.assertIn('<title>Test Matrix</title>', html_result)

        # Verify OCP versions are processed (sorted in reverse order)
        self.assertIn('4.14', html_result)
        self.assertIn('4.13', html_result)

        # Verify release test results appear in the table
        self.assertIn('23.9.0', html_result)
        self.assertIn('24.3.0', html_result)
        self.assertIn('23.6.0', html_result)

        # Verify bundle test results appear in bundle info section
        self.assertIn('https://example.com/bundle-job1', html_result)
        self.assertIn('https://example.com/bundle-job2', html_result)

        # Verify release test URLs appear
        self.assertIn('https://example.com/release-job1', html_result)
        self.assertIn('https://example.com/release-job2', html_result)
        self.assertIn('https://example.com/release-job3', html_result)

        # Verify notes appear
        self.assertIn('Test note for 4.14', html_result)

        # Verify last updated timestamp is added
        self.assertIn('Last updated:', html_result)

    @patch('gpu_operator_dashboard.generate_ci_dashboard.load_template')
    def test_generate_test_matrix_renders_mixed_openshift_4_and_5(self, mock_load_template):
        """Mixed 4.x/5.x sections sort correctly and preserve routing links."""
        mock_load_template.side_effect = [
            '<html><body>',
            '<a id="ocp-{ocp_key}"></a><div>{table_rows}{bundle_info}</div>',
            '</body></html>'
        ]

        def version_data(full_version, job_url):
            return {
                'bundle_tests': [],
                'release_tests': [{
                    OCP_FULL_VERSION: full_version,
                    GPU_OPERATOR_VERSION: '26.3.3',
                    'test_status': STATUS_SUCCESS,
                    'prow_job_url': job_url,
                    'job_timestamp': '1788519296'
                }]
            }

        html_result = generate_test_matrix({
            '4.22': version_data('4.22.22', 'https://example.com/4-22'),
            '4.20': version_data('4.20.46', 'https://example.com/4-20'),
            '5.0': version_data('5.0.2', 'https://example.com/5-0'),
        })

        self.assertLess(html_result.find('id="ocp-5.0"'), html_result.find('id="ocp-4.22"'))
        self.assertLess(html_result.find('id="ocp-4.22"'), html_result.find('id="ocp-4.20"'))
        self.assertIn('href="#ocp-5.0"', html_result)
        self.assertIn('href="https://example.com/5-0"', html_result)
        self.assertIn('href="https://example.com/4-22"', html_result)
        self.assertIn('href="https://example.com/4-20"', html_result)

    @patch('gpu_operator_dashboard.generate_ci_dashboard.load_template')
    def test_generate_test_matrix_with_empty_sections(self, mock_load_template):
        """Test generate_test_matrix with empty bundle_tests and release_tests sections."""
        # Mock templates
        mock_load_template.side_effect = [
            '<html><body>',  # header.html
            '<div id="ocp-{ocp_key}">{table_rows}{bundle_info}</div>',  # main_table.html
            '</body></html>'  # footer.html
        ]

        # Test data with empty sections
        ocp_data = {
            '4.15': {
                'notes': [],
                'bundle_tests': [],  # Empty
                'release_tests': []  # Empty
            }
        }

        # Should not raise an error
        html_result = generate_test_matrix(ocp_data)

        # Should generate basic HTML structure even with no data
        self.assertIsInstance(html_result, str)
        self.assertIn('<html>', html_result)
        self.assertIn('4.15', html_result)

    @patch('gpu_operator_dashboard.generate_ci_dashboard.load_template')
    def test_generate_test_matrix_filters_invalid_versions(self, mock_load_template):
        """Test that generate_test_matrix properly filters out invalid semantic versions from release tests."""
        # Mock templates
        mock_load_template.side_effect = [
            '<html><body>',  # header.html
            '<div>{table_rows}</div>',  # main_table.html
            '</body></html>'  # footer.html
        ]

        # Test data with invalid versions that should be filtered out
        ocp_data = {
            '4.14': {
                'notes': [],
                'bundle_tests': [],
                'release_tests': [
                    # Valid entry - should appear
                    {
                        OCP_FULL_VERSION: '4.14.1',
                        GPU_OPERATOR_VERSION: '23.9.0',
                        'test_status': STATUS_SUCCESS,
                        'prow_job_url': 'https://example.com/valid-job',
                        'job_timestamp': '1712345678'
                    },
                    # Invalid OCP version - should be filtered out
                    {
                        OCP_FULL_VERSION: 'invalid.ocp',
                        GPU_OPERATOR_VERSION: '23.9.0',
                        'test_status': STATUS_SUCCESS,
                        'prow_job_url': 'https://example.com/invalid-ocp-job',
                        'job_timestamp': '1712345679'
                    },
                    # Invalid GPU version - should be filtered out
                    {
                        OCP_FULL_VERSION: '4.14.1',
                        GPU_OPERATOR_VERSION: 'invalid.gpu',
                        'test_status': STATUS_SUCCESS,
                        'prow_job_url': 'https://example.com/invalid-gpu-job',
                        'job_timestamp': '1712345680'
                    },
                    # ABORTED status - should be filtered out
                    {
                        OCP_FULL_VERSION: '4.14.1',
                        GPU_OPERATOR_VERSION: '23.8.0',
                        'test_status': STATUS_ABORTED,
                        'prow_job_url': 'https://example.com/aborted-job',
                        'job_timestamp': '1712345681'
                    }
                ]
            }
        }

        html_result = generate_test_matrix(ocp_data)

        # Should contain the valid entry
        self.assertIn('23.9.0', html_result)
        self.assertIn('https://example.com/valid-job', html_result)

        # Should not contain the invalid entries
        self.assertNotIn('invalid-ocp-job', html_result)
        self.assertNotIn('invalid-gpu-job', html_result)
        self.assertNotIn('aborted-job', html_result)
        self.assertNotIn('23.8.0', html_result)


class TestDriverBranchRendering(TestCase):
    """Test cases for driver branch column rendering, including failed-branch markers."""

    def test_failed_branches_rendered_in_red(self):
        """Test that branches with :failed suffix get the failed-branch CSS class."""
        results = [
            {
                OCP_FULL_VERSION: "4.22.17",
                GPU_OPERATOR_VERSION: "26.3.3",
                "test_status": STATUS_SUCCESS,
                "prow_job_url": "https://example.com/job1",
                "job_timestamp": "1712345678",
                DRIVER_BRANCH: "580.173.02, 595.71.05, 615.71.09:failed",
            }
        ]
        html = build_catalog_table_rows(results, show_driver_branch=True)

        self.assertIn("580.173.02", html)
        self.assertIn("595.71.05", html)
        self.assertIn('<span class="failed-branch">615.71.09</span>', html)
        self.assertNotIn("615.71.09:failed", html)

    def test_all_branches_passed(self):
        """Test that branches without :failed suffix render as plain text."""
        results = [
            {
                OCP_FULL_VERSION: "4.22.17",
                GPU_OPERATOR_VERSION: "26.3.3",
                "test_status": STATUS_SUCCESS,
                "prow_job_url": "https://example.com/job1",
                "job_timestamp": "1712345678",
                DRIVER_BRANCH: "580.173.02, 595.71.05, 610.57.04",
            }
        ]
        html = build_catalog_table_rows(results, show_driver_branch=True)

        self.assertIn("580.173.02", html)
        self.assertIn("595.71.05", html)
        self.assertIn("610.57.04", html)
        self.assertNotIn("failed-branch", html)

    def test_duplicate_branch_failed_wins(self):
        """Test that when a branch appears both with and without :failed, it renders as failed."""
        results = [
            {
                OCP_FULL_VERSION: "4.22.17",
                GPU_OPERATOR_VERSION: "26.3.3",
                "test_status": STATUS_SUCCESS,
                "prow_job_url": "https://example.com/job1",
                "job_timestamp": "1712345678",
                DRIVER_BRANCH: "580.173.02, 615.71.09",
            },
            {
                OCP_FULL_VERSION: "4.22.17",
                GPU_OPERATOR_VERSION: "26.7.1",
                "test_status": STATUS_SUCCESS,
                "prow_job_url": "https://example.com/job2",
                "job_timestamp": "1712345679",
                DRIVER_BRANCH: "580.173.02, 615.71.09:failed",
            },
        ]
        html = build_catalog_table_rows(results, show_driver_branch=True)

        self.assertIn("580.173.02", html)
        self.assertNotIn("failed-branch\">580.173.02", html)
        self.assertIn('<span class="failed-branch">615.71.09</span>', html)
        self.assertEqual(html.count("615.71.09"), 1)

    def test_failed_branch_preserved_from_dropped_duplicate_row(self):
        """Test that failure markers survive when final_results drops the row that carried them.

        When the same GPU version has two runs (older failed, newer succeeded),
        final_results picks the successful row. The failed branch marker from
        the older row must still appear in the rendered output.
        """
        results = [
            {
                OCP_FULL_VERSION: "4.22.17",
                GPU_OPERATOR_VERSION: "26.3.3",
                "test_status": STATUS_FAILURE,
                "prow_job_url": "https://example.com/job-old",
                "job_timestamp": "1712345670",
                DRIVER_BRANCH: "580.173.02, 615.71.09:failed",
            },
            {
                OCP_FULL_VERSION: "4.22.17",
                GPU_OPERATOR_VERSION: "26.3.3",
                "test_status": STATUS_SUCCESS,
                "prow_job_url": "https://example.com/job-new",
                "job_timestamp": "1712345680",
                DRIVER_BRANCH: "580.173.02, 615.71.09",
            },
        ]
        html = build_catalog_table_rows(results, show_driver_branch=True)

        self.assertIn('<span class="failed-branch">615.71.09</span>', html)
        self.assertEqual(html.count("615.71.09"), 1)

    def test_no_driver_branch_column_when_disabled(self):
        """Test that driver branch cell is omitted when show_driver_branch is False."""
        results = [
            {
                OCP_FULL_VERSION: "4.22.17",
                GPU_OPERATOR_VERSION: "26.3.3",
                "test_status": STATUS_SUCCESS,
                "prow_job_url": "https://example.com/job1",
                "job_timestamp": "1712345678",
                DRIVER_BRANCH: "580.173.02, 615.71.09:failed",
            }
        ]
        html = build_catalog_table_rows(results, show_driver_branch=False)

        self.assertNotIn("580.173.02", html)
        self.assertNotIn("615.71.09", html)


class TestSiblingLink(TestCase):
    """Test cases for the sibling link (standard/signed toggle)."""

    def test_sibling_link_with_url_and_label(self):
        """Test that sibling link generates correct HTML."""
        result = build_topbar("gpu_operator_signed_matrix.html", "Precompiled/Signed")
        self.assertIn('href="gpu_operator_signed_matrix.html"', result)
        self.assertIn("View Precompiled/Signed matrix", result)

    def test_sibling_link_empty_url(self):
        """Test that empty sibling URL omits the sibling link but keeps external links."""
        result = build_topbar("", "Precompiled/Signed")
        self.assertNotIn("View Precompiled/Signed matrix", result)
        self.assertIn("Driver delivery (VPN)", result)

    def test_sibling_link_empty_label(self):
        """Test that empty sibling label omits the sibling link but keeps external links."""
        result = build_topbar("gpu_operator_signed_matrix.html", "")
        self.assertNotIn("View", result)
        self.assertIn("Driver delivery (VPN)", result)

    def test_generated_dashboard_embeds_index_driven_run_links(self):
        eligible_url = must_gather.PROW_URL + (
            "pr-logs/pull/rh-ecosystem-edge_nvidia-ci/925/"
            "pull-ci-rh-ecosystem-edge-nvidia-ci-main-4.22-stable-"
            "nvidia-gpu-operator-e2e-26-3-x-signed/42"
        ) + "/artifacts/gpu"
        bundle_url = eligible_url.replace("26-3-x-signed/42", "master/44")
        newest_bundle = bundle_url.replace("/44/", "/45/")
        other_patch_bundle = bundle_url.replace("/44/", "/46/")
        ineligible_url = "https://storage.googleapis.com/example/older-result/43"
        ocp_data = {
            "4.14": {
                "notes": [],
                "bundle_tests": [
                    {
                        OCP_FULL_VERSION: ocp_patch,
                        GPU_OPERATOR_VERSION: "26.3.1(bundle)",
                        "test_status": STATUS_SUCCESS,
                        "job_timestamp": timestamp,
                        "prow_job_url": url,
                    }
                    for ocp_patch, timestamp, url in (
                        ("4.14.1", "300", bundle_url),
                        ("4.14.1", "400", newest_bundle),
                        ("4.14.2", "500", other_patch_bundle),
                    )
                ],
                "release_tests": [
                    {
                        OCP_FULL_VERSION: "4.14.1",
                        GPU_OPERATOR_VERSION: version,
                        "test_status": STATUS_SUCCESS,
                        "job_timestamp": timestamp,
                        "prow_job_url": url,
                    }
                    for version, timestamp, url in (
                        ("26.3.1", "100", eligible_url),
                        ("26.3.2", "200", ineligible_url),
                    )
                ],
            },
        }

        publication_builds = set()
        html_result = generate_test_matrix(ocp_data, publication_builds=publication_builds)

        self.assertEqual(publication_builds, {
            url.removeprefix(must_gather.PROW_URL).removesuffix("/artifacts/gpu")
            for url in (eligible_url, bundle_url, newest_bundle, other_patch_bundle)
        })
        self.assertIn('fetch("runs/index.json"', html_result)
        self.assertIn("showPublishedRunIndex();", html_result)
        self.assertIn("decoratePublishedRunLinks();", html_result)
        self.assertIn('data-published-run-id="42"', html_result)
        self.assertIn(f"data-url='{bundle_url}'\n         onclick=", html_result)
        self.assertIn(
            '>26.3.1</a></span><span data-published-bundle-run-ids="45 44" data-published-run-operator="gpu"></span>',
            html_result,
        )
        self.assertEqual(html_result.count('data-published-bundle-run-ids="'), 1)
        self.assertIn('data-published-run-operator="gpu"', html_result)
        self.assertEqual(html_result.count("data-published-run-id="), 1)
        self.assertIn('href="runs/" data-operator-runs-index hidden', html_result)

    def test_sibling_link_escapes_html(self):
        """Test that sibling link properly escapes HTML special characters."""
        result = build_topbar("file.html", 'Label with "quotes" & <brackets>')
        self.assertNotIn('"quotes"', result)
        self.assertNotIn("<brackets>", result)
        self.assertIn("&amp;", result)

    @patch('gpu_operator_dashboard.generate_ci_dashboard.load_template')
    def test_generate_test_matrix_with_sibling_link(self, mock_load_template):
        """Test that generate_test_matrix injects the sibling link into the header."""
        mock_load_template.side_effect = [
            '<html><head><title>Test Matrix: NVIDIA GPU Operator on Red Hat OpenShift</title></head><body><h2>Test Matrix: NVIDIA GPU Operator on Red Hat OpenShift</h2>{sibling_link}',
            '<div id="ocp-{ocp_key}"><h2>{ocp_key}</h2>{notes}{table_rows}{bundle_info}{extra_headers}</div>',
            '<div class="footer">Last updated: {LAST_UPDATED}</div></body></html>'
        ]

        ocp_data = {
            '4.14': {
                'notes': [],
                'bundle_tests': [],
                'release_tests': [{
                    OCP_FULL_VERSION: '4.14.1',
                    GPU_OPERATOR_VERSION: '23.9.0',
                    'test_status': STATUS_SUCCESS,
                    'prow_job_url': 'https://example.com/job1',
                    'job_timestamp': '1712345678'
                }]
            }
        }

        html_result = generate_test_matrix(
            ocp_data,
            sibling_url="gpu_operator_signed_matrix.html",
            sibling_label="Precompiled/Signed"
        )
        self.assertIn('href="gpu_operator_signed_matrix.html"', html_result)
        self.assertIn("View Precompiled/Signed matrix", html_result)


if __name__ == '__main__':
    from unittest import main
    main()
