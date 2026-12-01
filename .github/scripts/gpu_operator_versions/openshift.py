#!/usr/bin/env python

import requests
import semver

from packaging.specifiers import SpecifierSet
from packaging.version import Version

from gpu_operator_versions.settings import Settings
from common.utils import logger
from gpu_operator_versions.version_utils import max_version

RELEASE_URL_API = 'https://amd64.ocp.releases.ci.openshift.org/api/v1/releasestreams/accepted'
OPENSHIFT_STREAMS = ('4-stable', '5-stable')

def fetch_ocp_versions(settings: Settings) -> dict[str, str]:
    """
    Fetches accepted OpenShift versions from the 4-stable and 5-stable release streams.

    The function filters out versions based on the PEP 440 specifier in settings.ignored_ocp_versions.
    For each minor version (e.g., 4.12 and 5.0), only the highest patch version is kept.

    Returns:
        dict: A dictionary mapping minor versions (e.g., '4.12') to their highest patch version (e.g., '4.12.3').
    """

    logger.info(f'Ignored OCP versions: {settings.ignored_ocp_versions}')
    spec = SpecifierSet(settings.ignored_ocp_versions, prereleases=True) if settings.ignored_ocp_versions else None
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
        sem_ver = semver.VersionInfo.parse(ver)
        minor = f'{sem_ver.major}.{sem_ver.minor}'
        if spec is not None and (Version(ver) in spec or Version(minor) in spec):
            logger.debug(
                f'Version {ver} is ignored because it or minor version {minor} '
                f'matches specifier "{settings.ignored_ocp_versions}"'
            )
            continue

        patches = versions.get(minor)
        versions[minor] = max_version(patches, ver) if patches else ver

    return versions
