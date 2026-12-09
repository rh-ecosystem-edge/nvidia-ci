#!/usr/bin/env python

import re

import requests

from packaging.version import Version

# Pre-RC milestones (fc = feature candidate, ec = engineering candidate) are
# internal development milestones we don't test. They use a non-PEP 440 suffix
# that packaging.version.Version cannot parse.  Filter them out before parsing.
# If testing these milestones becomes necessary in the future, consider using
# the ``semantic_version`` (python-semanticversion) library, which handles
# arbitrary semver pre-release tags.
_PRE_RC_VERSION_RE = re.compile(r'\d+\.\d+\.\d+-(?:fc|ec)\.\d+$')

from gpu_operator_versions.settings import Settings
from common.utils import logger

RELEASE_URL_API = 'https://amd64.ocp.releases.ci.openshift.org/api/v1/releasestreams/accepted'
OPENSHIFT_STREAMS = ('4-stable', '5-stable')

def fetch_ocp_versions(settings: Settings) -> dict[str, str]:
    """
    Fetches accepted OpenShift versions from the 4-stable and 5-stable release streams.

    The function keeps full release versions matching the PEP 440 allow-list in
    settings.allowed_ocp_versions. For each minor version (for example, 4.12 and
    5.0), only the highest matching patch version is retained.

    Returns:
        dict: A dictionary mapping minor versions (e.g., '4.12') to their highest patch version (e.g., '4.12.3').
    """

    logger.info(f'Allowed OCP versions: {settings.allowed_ocp_versions or "<all>"}')
    spec = settings.allowed_ocp_specifiers
    versions: dict = {}

    logger.info('Listing accepted OpenShift versions')
    response = requests.get(RELEASE_URL_API, timeout=settings.request_timeout_sec)
    response.raise_for_status()
    release_streams = response.json()
    accepted_versions = [
        version
        for stream in OPENSHIFT_STREAMS
        for version in release_streams[stream]
        if not _PRE_RC_VERSION_RE.fullmatch(version)
    ]
    logger.debug(f'Received OpenShift versions: {accepted_versions}')

    for ver in accepted_versions:
        version = Version(ver)
        if version not in spec:
            logger.debug(
                f'Version {ver} skipped: does not match allowed specifier '
                f'"{settings.allowed_ocp_versions}"'
            )
            continue

        minor = f'{version.major}.{version.minor}'
        current = versions.get(minor)
        if current is None or version > Version(current):
            versions[minor] = ver

    return versions
