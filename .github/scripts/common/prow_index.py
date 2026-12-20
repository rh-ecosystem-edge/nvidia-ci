"""Read the public Prow job indexes without walking artifact directories."""

import re

from common.gcs_utils import GCS_API_BASE_URL, GCS_BUCKET, http_get_json


def list_page(params):
    return http_get_json(GCS_API_BASE_URL, params=params)


def pages(params, fetch_page=list_page):
    params = dict(params)
    while True:
        page = fetch_page(params)
        yield page
        if not (token := page.get("nextPageToken")):
            break
        params["pageToken"] = token


def list_presubmit_builds(job, max_builds=None, *, first_id=None, fetch_page=list_page):
    if not re.fullmatch(r"pull-[A-Za-z0-9_.-]+", job):
        raise ValueError(f"invalid presubmit job name: {job}")
    prefix = f"pr-logs/directory/{job}/"
    params = {"prefix": prefix, "matchGlob": prefix + "*.txt", "maxResults": "1000",
              "fields": "items(name,metadata),nextPageToken"}
    if first_id is not None:
        params["startOffset"] = prefix + str(first_id)
    builds = set()
    for page in pages(params, fetch_page):
        for item in page.get("items", []):
            filename = item["name"].removeprefix(prefix)
            if not re.fullmatch(r"\d+\.txt", filename):
                continue
            link = item.get("metadata", {}).get("x-goog-meta-link", "")
            match = re.fullmatch(
                rf"gs://{re.escape(GCS_BUCKET)}/(pr-logs/pull/rh-ecosystem-edge_nvidia-ci/\d+/"
                + re.escape(job) + "/" + re.escape(filename[:-4]) + ")", link,
            )
            if not match:
                raise ValueError(f"invalid Prow job index link: {item['name']}")
            builds.add(match[1])
    return sorted(builds, key=lambda path: int(path.rsplit("/", 1)[-1]), reverse=True)[:max_builds]
