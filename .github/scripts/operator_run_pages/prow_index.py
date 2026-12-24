"""Read public Prow indexes without walking artifact directories."""

import re

from common import gcs_utils


def list_page(params):
    return gcs_utils.http_get_json(gcs_utils.GCS_API_BASE_URL, params=params)


def pages(params, fetch_page=list_page):
    """Yield GCS API pages, following nextPageToken."""
    params = dict(params)
    while True:
        page = fetch_page(params)
        yield page
        token = page.get("nextPageToken")
        if not token:
            break
        params["pageToken"] = token


def list_periodic_builds(job, first_id=None, fetch_page=list_page):
    """Return recent build paths for one periodic Prow job."""
    if not re.fullmatch(r"periodic-[A-Za-z0-9_.-]+", job):
        raise ValueError(f"invalid periodic job name: {job}")
    prefix = f"logs/{job}/"
    params = {
        "prefix": prefix,
        "delimiter": "/",
        "fields": "prefixes,nextPageToken",
    }
    if first_id is not None:
        params["startOffset"] = f"{prefix}{first_id}"

    for page in pages(params, fetch_page):
        for path in page.get("prefixes", []):
            build_id = path.removeprefix(prefix).rstrip("/")
            if not re.fullmatch(r"[0-9]+", build_id):
                continue
            if first_id is None or int(build_id) >= first_id:
                yield path.rstrip("/")
