#!/usr/bin/env python

import requests

from packaging.version import InvalidVersion, Version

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
    ]
    logger.debug(f'Received OpenShift versions: {accepted_versions}')

    for ver in accepted_versions:
        try:
            version = Version(ver)
        except InvalidVersion:
            logger.debug(f'Skipping version {ver}: not a valid PEP 440 version')
            continue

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
