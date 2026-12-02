"""Create test commands and version updates from a version pipeline state."""

from __future__ import annotations

import json
import os
from pathlib import Path

from common.utils import logger
from gpu_operator_versions.settings import Settings, build_support_policies
from gpu_operator_versions.update_versions import (
    collect_config_warnings,
    commands_from_tests,
    save_config_warnings,
    save_tests_commands,
)
from gpu_operator_versions.version_pipeline import load_state


def main() -> None:
    settings = Settings()
    state_path = Path(os.environ.get("VERSION_STATE_PATH", "version_state.json"))
    state = load_state(state_path)

    commands = commands_from_tests(
        {target.to_tuple() for target in state.planned_tests},
        settings.test_command_suffix,
    )
    policies = build_support_policies(
        list(state.ocp_versions), settings.support_matrix, settings.support_policies
    )
    config_warnings = collect_config_warnings(
        list(state.ocp_versions), state.gpu_releases, policies
    )
    if settings.allowed_ocp_versions and not state.ocp_versions:
        config_warnings.append(
            f'No OpenShift versions match allowed_ocp_versions '
            f'"{settings.allowed_ocp_versions}"; update the allow-list'
        )
    save_config_warnings(config_warnings, settings.warnings_file_path)

    output = Path(settings.tests_to_trigger_file_path)
    output.parent.mkdir(parents=True, exist_ok=True)
    save_tests_commands(commands, str(output))

    if state.update_version_file:
        version_output = Path(settings.version_file_path)
        version_output.parent.mkdir(parents=True, exist_ok=True)
        with version_output.open("w", encoding="utf-8") as stream:
            json.dump(state.final_versions, stream, indent=4)
            stream.write("\n")

    logger.info(
        "Created %d test command(s); version update=%s",
        len(commands), state.update_version_file,
    )


if __name__ == "__main__":
    main()
