"""Typed state passed between version-update workflow phases."""

from __future__ import annotations

import json
import os
from dataclasses import asdict, dataclass, field
from pathlib import Path
from typing import Any

STATE_SCHEMA_VERSION = 2


@dataclass(frozen=True)
class IgnoredOcpPatch:
    """An OCP patch that was not selected by the signed-driver projection."""

    ocp_minor: str
    ocp_patch: str
    reason: str
    kernel_version: str
    rhel_version: str
    gpu_repository: str
    selected_patch: str | None
    checked_at: str


@dataclass
class VersionState:
    """Raw and projected version data passed between workflow phases."""

    schema_version: int
    source_commit: str
    raw_ocp_versions: dict[str, str]
    raw_ocp_patch_candidates: dict[str, list[str]]
    gpu_versions: dict[str, str]
    gpu_main_latest: str
    old_versions: dict[str, Any]
    latest_gpu_channels: list[str]
    effective_ocp_versions: dict[str, str] | None = None
    ignored_ocp_patches: list[IgnoredOcpPatch] = field(default_factory=list)

    @classmethod
    def from_dict(cls, value: dict[str, Any]) -> "VersionState":
        _validate_schema(value)
        return cls(
            schema_version=value["schema_version"],
            source_commit=value["source_commit"],
            raw_ocp_versions=value["raw_ocp_versions"],
            raw_ocp_patch_candidates=value["raw_ocp_patch_candidates"],
            gpu_versions=value["gpu_versions"],
            gpu_main_latest=value["gpu_main_latest"],
            old_versions=value["old_versions"],
            latest_gpu_channels=value["latest_gpu_channels"],
            effective_ocp_versions=value.get("effective_ocp_versions"),
            ignored_ocp_patches=[
                IgnoredOcpPatch(**item) for item in value.get("ignored_ocp_patches", [])
            ],
        )

    def to_dict(self) -> dict[str, Any]:
        return asdict(self)

    def ocp_versions_for_commands(self) -> dict[str, str]:
        """Return the signed-effective map, or the raw map for standard flows."""
        if self.effective_ocp_versions is None:
            return self.raw_ocp_versions
        return self.effective_ocp_versions


def _validate_schema(value: dict[str, Any]) -> None:
    required = {
        "schema_version", "source_commit", "raw_ocp_versions",
        "raw_ocp_patch_candidates", "gpu_versions", "gpu_main_latest",
        "old_versions", "latest_gpu_channels",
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
