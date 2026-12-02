"""Typed state passed between version-update workflow phases."""

from __future__ import annotations

import json
import os
from dataclasses import asdict, dataclass, field
from pathlib import Path
from typing import Any

from common.utils import logger

STATE_SCHEMA_VERSION = 1


@dataclass(frozen=True, order=True)
class TestTarget:
    """One GPU Operator/OpenShift combination selected for testing."""

    ocp_version: str
    gpu_version: str
    comment: str | None = None

    @classmethod
    def from_tuple(cls, value: tuple[str, str, str | None]) -> "TestTarget":
        return cls(*value)

    def to_tuple(self) -> tuple[str, str, str | None]:
        return self.ocp_version, self.gpu_version, self.comment


@dataclass
class VersionState:
    """The complete, serializable input and output of the version pipeline."""

    schema_version: int
    source_commit: str
    ocp_versions: dict[str, str]
    gpu_versions: dict[str, str]
    latest_gpu_channels: list[str]
    diffs: dict[str, Any]
    gpu_catalog_entries: list[dict[str, Any]]
    final_versions: dict[str, Any]
    gpu_releases: list[str]
    planned_tests: list[TestTarget]
    update_version_file: bool
    filtered_ocp_versions: list[str] = field(default_factory=list)

    @classmethod
    def from_dict(cls, value: dict[str, Any]) -> "VersionState":
        _validate_schema(value)
        return cls(
            schema_version=value["schema_version"],
            source_commit=value["source_commit"],
            ocp_versions=value["ocp_versions"],
            gpu_versions=value["gpu_versions"],
            latest_gpu_channels=value["latest_gpu_channels"],
            diffs=value["diffs"],
            gpu_catalog_entries=value["gpu_catalog_entries"],
            final_versions=value["final_versions"],
            gpu_releases=value["gpu_releases"],
            planned_tests=[TestTarget(**item) for item in value["planned_tests"]],
            update_version_file=value["update_version_file"],
            filtered_ocp_versions=value.get("filtered_ocp_versions", []),
        )

    def to_dict(self) -> dict[str, Any]:
        value = asdict(self)
        value["planned_tests"] = [asdict(item) for item in self.planned_tests]
        return value


def _validate_schema(value: dict[str, Any]) -> None:
    required = {
        "schema_version", "source_commit", "ocp_versions", "gpu_versions",
        "latest_gpu_channels", "diffs", "gpu_catalog_entries", "final_versions",
        "gpu_releases", "planned_tests", "update_version_file",
    }
    missing = sorted(required - value.keys())
    if missing:
        raise ValueError(f"version state is missing required fields: {', '.join(missing)}")
    if value["schema_version"] != STATE_SCHEMA_VERSION:
        raise ValueError(
            f"unsupported version state schema {value['schema_version']}; expected {STATE_SCHEMA_VERSION}")
    if not isinstance(value["source_commit"], str) or not value["source_commit"]:
        raise ValueError("version state has no source commit")


def load_state(path: str | os.PathLike[str]) -> VersionState:
    with Path(path).open(encoding="utf-8") as stream:
        return VersionState.from_dict(json.load(stream))


def save_state(path: str | os.PathLike[str], state: VersionState) -> None:
    destination = Path(path)
    destination.parent.mkdir(parents=True, exist_ok=True)
    temporary = destination.with_suffix(destination.suffix + ".tmp")
    with temporary.open("w", encoding="utf-8") as stream:
        json.dump(state.to_dict(), stream, indent=2)
        stream.write("\n")
    temporary.replace(destination)


def required_ocp_versions(state: VersionState) -> list[str]:
    """Return every OCP version that appears in the planned test matrix."""
    return sorted({target.ocp_version for target in state.planned_tests})


def filter_ocp_versions(state: VersionState, unavailable: set[str]) -> None:
    """Remove unavailable OCP versions from tests and version tracking.

    Removing an already-tracked OCP version is intentional: the next run will
    see it as a new change and retry the missing combinations once images are
    published.
    """
    if not unavailable:
        return

    state.planned_tests = [
        target for target in state.planned_tests if target.ocp_version not in unavailable
    ]
    state.filtered_ocp_versions = sorted(unavailable)

    ocp_diffs = state.diffs.get("ocp")
    if isinstance(ocp_diffs, dict):
        state.diffs["ocp"] = {
            minor: patch for minor, patch in ocp_diffs.items() if minor not in unavailable
        }
        if not state.diffs["ocp"]:
            del state.diffs["ocp"]

    final_ocp = state.final_versions.get("ocp")
    if isinstance(final_ocp, dict):
        state.final_versions["ocp"] = {
            minor: patch for minor, patch in final_ocp.items() if minor not in unavailable
        }

    state.update_version_file = True
    logger.warning("Filtered OCP versions without precompiled drivers: %s", ", ".join(sorted(unavailable)))
