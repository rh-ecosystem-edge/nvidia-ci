#!/usr/bin/env python

import unittest
from unittest.mock import patch, MagicMock
from requests.exceptions import RequestException

from packaging.specifiers import SpecifierSet

from gpu_operator_versions.openshift import fetch_ocp_versions, RELEASE_URL_API


class TestOpenShift(unittest.TestCase):
    """Test cases for gpu_operator_versions/openshift.py functions."""

    @patch('gpu_operator_versions.openshift.Settings')
    @patch('gpu_operator_versions.openshift.requests.get')
    def test_fetch_ocp_versions_basic(self, mock_get, mock_settings):
        """Test basic functionality of fetch_ocp_versions."""
        # Mock settings
        mock_settings.allowed_ocp_versions = ""  # No allow-list restriction
        mock_settings.allowed_ocp_specifiers = SpecifierSet("", prereleases=True)
        mock_settings.request_timeout_sec = 30

        # Mock API response
        mock_response = MagicMock()
        mock_response.json.return_value = {
            '4-stable': ['4.10.1', '4.10.2', '4.11.0', '4.12.3'],
            '5-stable': []}
        mock_response.raise_for_status = MagicMock()
        mock_get.return_value = mock_response

        # Call the function
        result = fetch_ocp_versions(mock_settings)

        # Verify the results
        expected = {
            '4.10': '4.10.2',  # Highest patch for 4.10
            '4.11': '4.11.0',  # Only patch for 4.11
            '4.12': '4.12.3',  # Only patch for 4.12
        }
        self.assertEqual(result, expected)

        # Verify the correct URL was called with timeout
        mock_get.assert_called_once_with(RELEASE_URL_API, timeout=30)
        mock_response.raise_for_status.assert_called_once()

    @patch('gpu_operator_versions.openshift.Settings')
    @patch('gpu_operator_versions.openshift.requests.get')
    def test_fetch_ocp_versions_allowed_with_rc_filtering(self, mock_get, mock_settings):
        """Test that a PEP 440 allow-list can filter stable and RC versions."""
        # Keep 4.11 and 4.19.0-rc.0, but exclude 4.10, 4.12, and 4.19.0-rc.1.
        mock_settings.allowed_ocp_versions = ">=4.11,<4.20,!=4.12.*,!=4.19.0rc1"
        mock_settings.allowed_ocp_specifiers = SpecifierSet(">=4.11,<4.20,!=4.12.*,!=4.19.0rc1", prereleases=True)
        mock_settings.request_timeout_sec = 30

        mock_response = MagicMock()
        mock_response.json.return_value = {
            '4-stable': [
                '4.10.1', '4.10.2', '4.11.0', '4.12.3',
                '4.19.0-rc.0', '4.19.0-rc.1'],
            '5-stable': []}
        mock_response.raise_for_status = MagicMock()
        mock_get.return_value = mock_response

        result = fetch_ocp_versions(mock_settings)

        expected = {
            '4.11': '4.11.0',
            '4.19': '4.19.0-rc.0',
        }
        self.assertEqual(result, expected)

    @patch('gpu_operator_versions.openshift.Settings')
    @patch('gpu_operator_versions.openshift.requests.get')
    def test_fetch_ocp_versions_allowed_exact_patch(self, mock_get, mock_settings):
        """A full-version allow-list can select one patch without selecting its whole minor."""
        mock_settings.allowed_ocp_versions = "==4.11.5"
        mock_settings.allowed_ocp_specifiers = SpecifierSet("==4.11.5", prereleases=True)
        mock_settings.request_timeout_sec = 30

        mock_response = MagicMock()
        mock_response.json.return_value = {
            '4-stable': ['4.11.3', '4.11.5', '4.11.6'],
            '5-stable': []}
        mock_response.raise_for_status = MagicMock()
        mock_get.return_value = mock_response

        result = fetch_ocp_versions(mock_settings)

        self.assertEqual(result, {'4.11': '4.11.5'})

    @patch('gpu_operator_versions.openshift.Settings')
    @patch('gpu_operator_versions.openshift.requests.get')
    def test_fetch_ocp_versions_allowed_whole_minor(self, mock_get, mock_settings):
        """A wildcard specifier can allow a whole minor stream."""
        mock_settings.allowed_ocp_versions = "==4.11.*"
        mock_settings.allowed_ocp_specifiers = SpecifierSet("==4.11.*", prereleases=True)
        mock_settings.request_timeout_sec = 30

        mock_response = MagicMock()
        mock_response.json.return_value = {
            '4-stable': ['4.10.9', '4.11.3', '4.11.5', '4.11.6', '4.12.0'],
            '5-stable': []}
        mock_response.raise_for_status = MagicMock()
        mock_get.return_value = mock_response

        result = fetch_ocp_versions(mock_settings)

        self.assertEqual(result, {'4.11': '4.11.6'})

    @patch('gpu_operator_versions.openshift.Settings')
    @patch('gpu_operator_versions.openshift.requests.get')
    def test_fetch_ocp_versions_highest_patch(self, mock_get, mock_settings):
        """Test that highest patch version is selected for each minor version."""
        # Mock settings
        mock_settings.allowed_ocp_versions = ""  # No allow-list restriction
        mock_settings.allowed_ocp_specifiers = SpecifierSet("", prereleases=True)
        mock_settings.request_timeout_sec = 30

        # Mock API response with multiple patch versions for the same minor version
        mock_response = MagicMock()
        mock_response.json.return_value = {
            '4-stable': [
                '4.10.0', '4.10.1', '4.10.2', '4.10.1-rc.3',
                '4.11.5', '4.11.3', '4.11.8', '4.11.4'],
            '5-stable': [
                '5.0.0', '5.0.1', '5.0.2', '5.0.1-rc.3',
                '5.1.5', '5.1.3', '5.1.8', '5.1.4']}
        mock_response.raise_for_status = MagicMock()
        mock_get.return_value = mock_response

        # Call the function
        result = fetch_ocp_versions(mock_settings)

        # Verify the highest patch version is selected for each minor version
        expected = {
            '4.10': '4.10.2',     # Highest patch for 4.10
            '4.11': '4.11.8',     # Highest patch for 4.11
            '5.0': '5.0.2',       # Highest patch for 5.0
            '5.1': '5.1.8',       # Highest patch for 5.1
        }
        self.assertEqual(result, expected)

    @patch('gpu_operator_versions.openshift.Settings')
    @patch('gpu_operator_versions.openshift.requests.get')
    def test_fetch_ocp_versions_mixed_streams(self, mock_get, mock_settings):
        """Test that versions from OpenShift 4 and 5 streams are merged."""
        mock_settings.allowed_ocp_versions = ""
        mock_settings.allowed_ocp_specifiers = SpecifierSet("", prereleases=True)
        mock_settings.request_timeout_sec = 30

        mock_response = MagicMock()
        mock_response.json.return_value = {
            '4-stable': ['4.18.9', '4.19.5'],
            '5-stable': ['5.0.2', '5.0.1', '5.1.0']
        }
        mock_response.raise_for_status = MagicMock()
        mock_get.return_value = mock_response

        result = fetch_ocp_versions(mock_settings)

        self.assertEqual(result, {
            '4.18': '4.18.9',
            '4.19': '4.19.5',
            '5.0': '5.0.2',
            '5.1': '5.1.0',
        })

    @patch('gpu_operator_versions.openshift.Settings')
    @patch('gpu_operator_versions.openshift.requests.get')
    def test_fetch_ocp_versions_patch_selection_across_streams(self, mock_get, mock_settings):
        """Test that the highest patch is selected without collapsing majors."""
        mock_settings.allowed_ocp_versions = ""
        mock_settings.allowed_ocp_specifiers = SpecifierSet("", prereleases=True)
        mock_settings.request_timeout_sec = 30

        mock_response = MagicMock()
        mock_response.json.return_value = {
            '4-stable': ['4.19.1', '4.19.0', '4.19.2'],
            '5-stable': ['5.0.0', '5.0.2', '5.0.1', '5.1.0', '5.1.3', '5.1.2']
        }
        mock_response.raise_for_status = MagicMock()
        mock_get.return_value = mock_response

        result = fetch_ocp_versions(mock_settings)

        self.assertEqual(result, {
            '4.19': '4.19.2',
            '5.0': '5.0.2',
            '5.1': '5.1.3',
        })

    @patch('gpu_operator_versions.openshift.Settings')
    @patch('gpu_operator_versions.openshift.requests.get')
    def test_fetch_ocp_versions_rc_versions_included(self, mock_get, mock_settings):
        """Test that RC versions in release data are included, not silently dropped."""
        mock_settings.allowed_ocp_versions = ""
        mock_settings.allowed_ocp_specifiers = SpecifierSet("", prereleases=True)
        mock_settings.request_timeout_sec = 30

        mock_response = MagicMock()
        mock_response.json.return_value = {
            '4-stable': ['4.18.1', '4.18.2', '4.19.0-rc.0', '4.19.0-rc.1'],
            '5-stable': ['5.0.0-rc.0', '5.0.0-rc.1', '5.0.0']}
        mock_response.raise_for_status = MagicMock()
        mock_get.return_value = mock_response

        result = fetch_ocp_versions(mock_settings)

        # RC versions should be included; 5.0.0 (release) is higher than 5.0.0-rc.*
        expected = {
            '4.18': '4.18.2',
            '4.19': '4.19.0-rc.1',  # Only RCs exist for 4.19, highest RC kept
            '5.0': '5.0.0',         # Final release is higher than RCs
        }
        self.assertEqual(result, expected)

    @patch('gpu_operator_versions.openshift.Settings')
    @patch('gpu_operator_versions.openshift.requests.get')
    def test_fetch_ocp_versions_only_rc_for_minor(self, mock_get, mock_settings):
        """Test that a minor version with only RC releases is still tracked."""
        mock_settings.allowed_ocp_versions = ""
        mock_settings.allowed_ocp_specifiers = SpecifierSet("", prereleases=True)
        mock_settings.request_timeout_sec = 30

        mock_response = MagicMock()
        mock_response.json.return_value = {
            '4-stable': ['4.18.5'],
            '5-stable': ['5.0.0-rc.0', '5.0.0-rc.2', '5.0.0-rc.1']}
        mock_response.raise_for_status = MagicMock()
        mock_get.return_value = mock_response

        result = fetch_ocp_versions(mock_settings)

        # 5.0 should still appear even though only RCs exist
        expected = {
            '4.18': '4.18.5',
            '5.0': '5.0.0-rc.2',  # Highest RC
        }
        self.assertEqual(result, expected)

    @patch('gpu_operator_versions.openshift.Settings')
    @patch('gpu_operator_versions.openshift.requests.get')
    def test_fetch_ocp_versions_empty_response(self, mock_get, mock_settings):
        """Test behavior when API returns an empty list of versions."""
        # Mock settings
        mock_settings.allowed_ocp_versions = ""
        mock_settings.allowed_ocp_specifiers = SpecifierSet("", prereleases=True)
        mock_settings.request_timeout_sec = 30

        # Mock empty API response
        mock_response = MagicMock()
        mock_response.json.return_value = {'4-stable': [], '5-stable': []}
        mock_response.raise_for_status = MagicMock()
        mock_get.return_value = mock_response

        # Call the function
        result = fetch_ocp_versions(mock_settings)

        # Verify the result is an empty dictionary
        self.assertEqual(result, {})

    @patch('gpu_operator_versions.openshift.Settings')
    @patch('gpu_operator_versions.openshift.requests.get')
    def test_fetch_ocp_versions_api_error(self, mock_get, mock_settings):
        """Test error handling when API request fails."""
        # Mock settings
        mock_settings.allowed_ocp_versions = ""
        mock_settings.allowed_ocp_specifiers = SpecifierSet("", prereleases=True)
        mock_settings.request_timeout_sec = 30

        # Mock API error
        mock_response = MagicMock()
        mock_response.raise_for_status.side_effect = RequestException(
            "API error")
        mock_get.return_value = mock_response

        # Verify the exception is raised
        with self.assertRaises(RequestException):
            fetch_ocp_versions(mock_settings)

    @patch('gpu_operator_versions.openshift.Settings')
    @patch('gpu_operator_versions.openshift.requests.get')
    def test_fetch_ocp_versions_invalid_response(self, mock_get, mock_settings):
        """Test behavior when API returns an invalid response structure."""
        # Mock settings
        mock_settings.allowed_ocp_versions = ""
        mock_settings.allowed_ocp_specifiers = SpecifierSet("", prereleases=True)
        mock_settings.request_timeout_sec = 30

        # Mock invalid API response (missing stable stream keys)
        mock_response = MagicMock()
        mock_response.json.return_value = {'some-other-key': []}
        mock_response.raise_for_status = MagicMock()
        mock_get.return_value = mock_response

        # Verify the exception is raised
        with self.assertRaises(KeyError):
            fetch_ocp_versions(mock_settings)

    @patch('gpu_operator_versions.openshift.Settings')
    @patch('gpu_operator_versions.openshift.requests.get')
    def test_fetch_ocp_versions_skips_pre_rc_milestones(self, mock_get, mock_settings):
        """Test that fc/ec pre-RC milestones are silently filtered out."""
        mock_settings.allowed_ocp_versions = ""
        mock_settings.allowed_ocp_specifiers = SpecifierSet("", prereleases=True)
        mock_settings.request_timeout_sec = 30

        mock_response = MagicMock()
        mock_response.json.return_value = {
            '4-stable': [
                '4.11.0-fc.3', '4.11.0-ec.2', '4.11.0',
                '4.12.1', '4.12.0-fc.1'],
            '5-stable': ['5.0.0-ec.1', '5.0.0']}
        mock_response.raise_for_status = MagicMock()
        mock_get.return_value = mock_response

        result = fetch_ocp_versions(mock_settings)

        # Only GA versions should appear; fc/ec versions are filtered out
        expected = {
            '4.11': '4.11.0',
            '4.12': '4.12.1',
            '5.0': '5.0.0',
        }
        self.assertEqual(result, expected)

    @patch('gpu_operator_versions.openshift.Settings')
    @patch('gpu_operator_versions.openshift.requests.get')
    def test_fetch_ocp_versions_malformed_pre_rc_raises(self, mock_get, mock_settings):
        """Test that a malformed version ending in -fc.N is not silently filtered."""
        mock_settings.allowed_ocp_versions = ""
        mock_settings.allowed_ocp_specifiers = SpecifierSet("", prereleases=True)
        mock_settings.request_timeout_sec = 30

        mock_response = MagicMock()
        mock_response.json.return_value = {
            '4-stable': ['4.10.0-xyz-fc.1'],
            '5-stable': []}
        mock_response.raise_for_status = MagicMock()
        mock_get.return_value = mock_response

        from packaging.version import InvalidVersion
        with self.assertRaises(InvalidVersion):
            fetch_ocp_versions(mock_settings)

    @patch('gpu_operator_versions.openshift.Settings')
    @patch('gpu_operator_versions.openshift.requests.get')
    def test_fetch_ocp_versions_unknown_prerelease_raises(self, mock_get, mock_settings):
        """Test that unknown non-PEP 440 pre-release formats still raise InvalidVersion."""
        mock_settings.allowed_ocp_versions = ""
        mock_settings.allowed_ocp_specifiers = SpecifierSet("", prereleases=True)
        mock_settings.request_timeout_sec = 30

        mock_response = MagicMock()
        mock_response.json.return_value = {
            '4-stable': ['4.10.1', '4.10.0-xyz.1'],
            '5-stable': []}
        mock_response.raise_for_status = MagicMock()
        mock_get.return_value = mock_response

        from packaging.version import InvalidVersion
        with self.assertRaises(InvalidVersion):
            fetch_ocp_versions(mock_settings)


if __name__ == '__main__':
    unittest.main()
