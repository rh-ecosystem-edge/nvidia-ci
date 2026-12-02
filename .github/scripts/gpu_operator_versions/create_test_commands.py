"""Apply standard version-selection rules to a raw or effective OCP map."""

from __future__ import annotations

import json
import os
from pathlib import Path
from typing import Any

from common.utils import logger
from gpu_operator_versions.settings import Settings, build_support_policies
from gpu_operator_versions.update_versions import (
    VERSION_GPU_MAIN_LATEST,
    VERSION_GPU_OPERATOR,
    VERSION_OCP,
    apply_diffs,
    calculate_diffs,
    collect_config_warnings,
    commands_from_tests,
    create_tests_matrix,
    get_active_ocp_versions,
    get_gpu_releases_for_tests,
    save_config_warnings,
    save_tests_commands,
)
from gpu_operator_versions.version_pipeline import VersionState, load_state


def build_version_update(
    state: VersionState, settings: Settings
) -> tuple[
    dict[str, Any],
    dict[str, Any],
    set[tuple],
    set[str],
    list[dict],
    list[str],
]:
    """Calculate diffs, final versions, tests, commands, and config warnings.

    This function has no signed-specific branching. The signed workflow supplies
    an effective OCP map; the standard workflow supplies the raw map. Both use
    the same version-change and test-selection rules.
    """
    ocp_versions = state.ocp_versions_for_commands()
    policies = build_support_policies(
        list(ocp_versions), settings.support_matrix, settings.support_policies
    )
    new_versions = {
        VERSION_GPU_MAIN_LATEST: state.gpu_main_latest,
        VERSION_GPU_OPERATOR: state.gpu_versions,
        VERSION_OCP: ocp_versions,
    }
    diffs, gpu_catalog_entries = calculate_diffs(
        state.old_versions,
        new_versions,
        ocp_versions=ocp_versions,
        support_matrix=settings.support_matrix,
        check_catalog=settings.check_catalog_availability,
    )

    # GPU Operator and development-bundle changes require an active OCP target.
    # If the effective signed map has none, do not advance those version keys.
    if not get_active_ocp_versions(list(ocp_versions), policies):
        diffs.pop(VERSION_GPU_OPERATOR, None)
        diffs.pop(VERSION_GPU_MAIN_LATEST, None)

    final_versions = apply_diffs(state.old_versions, diffs) if diffs else state.old_versions
    gpu_releases = get_gpu_releases_for_tests(
        final_versions, state.latest_gpu_channels
    )
    planned_tests = create_tests_matrix(
        diffs,
        list(ocp_versions),
        gpu_releases,
        policies,
        gpu_catalog_entries,
    )
    config_warnings = collect_config_warnings(
        list(ocp_versions), gpu_releases, policies
    )
    if settings.allowed_ocp_versions and not ocp_versions:
        config_warnings.append(
            f'No OpenShift versions match allowed_ocp_versions '
            f'"{settings.allowed_ocp_versions}"; update the allow-list'
        )
    commands = commands_from_tests(planned_tests, settings.test_command_suffix)
    return (
        diffs,
        final_versions,
        planned_tests,
        commands,
        gpu_catalog_entries,
        config_warnings,
    )


def log_exact_patch_constraint(state: VersionState) -> None:
    """Surface the external Prow requirement for exact effective patches."""
    if state.effective_ocp_versions is None:
        return
    for minor in sorted(state.raw_ocp_versions):
        raw_patch = state.raw_ocp_versions[minor]
        selected_patch = state.effective_ocp_versions.get(minor)
        if selected_patch == raw_patch:
            continue
        if selected_patch is None:
            logger.warning(
                "Signed OCP %s has no effective patch; raw newest patch %s was ignored",
                minor, raw_patch,
            )
        else:
            logger.warning(
                "Signed OCP %s selected patch %s; raw newest patch is %s. "
                "The command identifies only the minor, so Prow must honor the exact selected patch.",
                minor, selected_patch, raw_patch,
            )


def main() -> None:
    settings = Settings()
    state_path = Path(os.environ.get("VERSION_STATE_PATH", "version_state.json"))
    state = load_state(state_path)
    log_exact_patch_constraint(state)
    (
        diffs,
        final_versions,
        _,
        commands,
        _,
        config_warnings,
    ) = build_version_update(state, settings)

    save_config_warnings(config_warnings, settings.warnings_file_path)
    output = Path(settings.tests_to_trigger_file_path)
    output.parent.mkdir(parents=True, exist_ok=True)
    save_tests_commands(commands, str(output))

    if diffs:
        version_output = Path(settings.version_file_path)
        version_output.parent.mkdir(parents=True, exist_ok=True)
        with version_output.open("w", encoding="utf-8") as stream:
            json.dump(final_versions, stream, indent=4)
            stream.write("\n")

    logger.info(
        "Created %d test command(s) from %d version diff(s)",
        len(commands), len(diffs),
    )


if __name__ == "__main__":
    main()
