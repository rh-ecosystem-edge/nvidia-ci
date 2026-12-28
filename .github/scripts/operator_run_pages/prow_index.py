"""Read public Prow indexes without walking artifact directories."""

import re

from common import gcs_utils


def list_periodic_builds(job, first_id=None, fetch_page=gcs_utils.list_page):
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

    for page in gcs_utils.pages(params, fetch_page):
        for path in page.get("prefixes", []):
            build_id = path.removeprefix(prefix).rstrip("/")
            if not re.fullmatch(r"[0-9]+", build_id):
                continue
            if first_id is None or int(build_id) >= first_id:
                yield path.rstrip("/")
