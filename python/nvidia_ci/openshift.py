"""Validate OpenShift release versions and normalize installer tags."""

import re

OPENSHIFT_VERSION = re.compile(r"[0-9]+\.[0-9]+\.[0-9]+(?:-[A-Za-z0-9][A-Za-z0-9._-]*)?")
_INSTALLER_SUFFIX = re.compile(r"-(?:x86_64|aarch64|amd64|arm64|ppc64le|s390x|multi)$")


def strip_installer_suffix(version: str) -> str:
    return _INSTALLER_SUFFIX.sub("", version)
