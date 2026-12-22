"""GCS helpers shared by the CI failure classifier and analyzer."""

import urllib.parse

import requests
from requests.adapters import HTTPAdapter
from urllib3.util.retry import Retry

_gcs_retry = Retry(
    total=3,
    backoff_factor=1.0,
    status_forcelist=[429, 500, 502, 503, 504],
    respect_retry_after_header=True,
)
_gcs_session = requests.Session()
_gcs_session.mount("https://", HTTPAdapter(max_retries=_gcs_retry))


def fetch_file_from_gcs(bucket: str, path: str) -> str:
    """Fetch a text file from GCS, raising on failure after retries."""
    url = f"https://storage.googleapis.com/storage/v1/b/{bucket}/o/{urllib.parse.quote(path, safe='')}"
    response = _gcs_session.get(url, params={"alt": "media"}, timeout=60)
    response.raise_for_status()
    return response.text
