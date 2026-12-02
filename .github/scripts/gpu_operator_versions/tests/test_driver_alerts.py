import json
import subprocess
import unittest
from unittest.mock import call, patch

from gpu_operator_versions import driver_alerts


def completed(stdout="", returncode=0):
    return subprocess.CompletedProcess([], returncode, stdout, "")


class DriverAlertTests(unittest.TestCase):
    def test_alert_ignored_driver_creates_issue(self):
        responses = [
            completed(returncode=1),  # label view: missing
            completed(),               # label create
            completed('{"items": []}'), # issue search
            completed("https://example/issue/1"),
        ]
        with patch("subprocess.run", side_effect=responses) as run:
            driver_alerts.alert_ignored_driver(
                "token", "owner/repo", "4.22.2", "amd64",
                {"kernel_version": "kernel", "gpu_repository": "repo"},
                "4.22.1", "now",
            )
        create = run.call_args_list[-1]
        self.assertIn("gh", create.args[0])
        self.assertIn("issue", create.args[0])
        self.assertIn("create", create.args[0])
        self.assertIn("Missing precompiled GPU driver for signed tests: OCP 4.22.2 (amd64)", create.args[0])

    def test_alert_failure_propagates(self):
        failure = subprocess.CompletedProcess([], 1, "", "GitHub unavailable")
        with patch("subprocess.run", return_value=failure):
            with self.assertRaisesRegex(RuntimeError, "GitHub unavailable"):
                driver_alerts.alert_driver_found(
                    "token", "owner/repo", "4.22.2", "amd64",
                    {"driver_versions": ["550"]}, "now",
                )


if __name__ == "__main__":
    unittest.main()
