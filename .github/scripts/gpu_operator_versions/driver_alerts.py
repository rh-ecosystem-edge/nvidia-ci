"""GitHub issue alerts for ignored precompiled GPU driver images."""

from __future__ import annotations

import json
import os
import subprocess
from typing import Any

ALERT_LABEL = "missing-precompiled-driver"


def _run(arguments: list[str], token: str) -> str:
    result = subprocess.run(
        arguments,
        text=True,
        capture_output=True,
        timeout=60,
        check=False,
        env={**os.environ, "GH_TOKEN": token},
    )
    if result.returncode:
        raise RuntimeError(
            f"GitHub command failed with exit code {result.returncode}: {' '.join(arguments)}\n"
            f"stderr: {result.stderr.strip() or '<empty>'}"
        )
    return result.stdout


def _ensure_label(token: str, repository: str) -> None:
    try:
        _run(["gh", "label", "view", ALERT_LABEL, "--repo", repository], token)
    except RuntimeError:
        _run([
            "gh", "label", "create", ALERT_LABEL,
            "--repo", repository,
            "--description", "A required precompiled GPU driver image is missing",
            "--color", "D93F0B",
        ], token)


def _issue_title(ocp_patch: str, architecture: str) -> str:
    return f"Missing precompiled GPU driver for signed tests: OCP {ocp_patch} ({architecture})"


def _find_issue(token: str, repository: str, title: str) -> dict[str, Any] | None:
    query = f'repo:{repository} is:issue is:open label:{ALERT_LABEL} "{title}" in:title'
    output = _run([
        "gh", "api", "-X", "GET", "search/issues",
        "-f", f"q={query}", "-f", "per_page=5",
    ], token)
    for issue in json.loads(output).get("items", []):
        if issue.get("title") == title:
            return issue
    return None


def alert_ignored_driver(
    token: str,
    repository: str,
    ocp_patch: str,
    architecture: str,
    result: dict[str, Any],
    selected_patch: str | None,
    timestamp: str,
) -> None:
    _ensure_label(token, repository)
    title = _issue_title(ocp_patch, architecture)
    existing = _find_issue(token, repository, title)
    effective = selected_patch or "none"
    body = (
        "The signed-driver workflow ignored this raw OCP patch because no matching "
        "precompiled GPU driver image was found.\n\n"
        f"- **Raw OCP patch:** `{ocp_patch}`\n"
        f"- **Effective OCP patch:** `{effective}`\n"
        f"- **Architecture:** `{architecture}`\n"
        f"- **Kernel:** `{result['kernel_version']}`\n"
        f"- **Driver repository:** `registry.redhat.io/{result['gpu_repository']}`\n"
        f"- **Checked at:** `{timestamp}`\n\n"
        "The workflow will reconsider this patch on the next run."
    )
    if existing:
        _run([
            "gh", "issue", "comment", str(existing["number"]),
            "--repo", repository, "--body", body,
        ], token)
        return

    _run([
        "gh", "issue", "create", "--repo", repository,
        "--title", title, "--body", body, "--label", ALERT_LABEL,
    ], token)


def alert_driver_found(
    token: str,
    repository: str,
    ocp_patch: str,
    architecture: str,
    result: dict[str, Any],
    timestamp: str,
) -> None:
    title = _issue_title(ocp_patch, architecture)
    existing = _find_issue(token, repository, title)
    if not existing:
        return
    body = (
        "A matching precompiled GPU driver image is now available.\n\n"
        f"- **OCP patch:** `{ocp_patch}`\n"
        f"- **Architecture:** `{architecture}`\n"
        f"- **Driver versions:** `{', '.join(result['driver_versions'])}`\n"
        f"- **Resolved at:** `{timestamp}`\n"
    )
    _run([
        "gh", "issue", "close", str(existing["number"]), "--repo", repository,
        "--comment", body,
    ], token)
