"""Parse container image references and DOCA driver tags."""

import re
from typing import Optional

_SHA256_DIGEST = re.compile(r"sha256:[a-f0-9]{64}")
STAGING_DRIVER_TAG = re.compile(
    r"(?P<version>[A-Za-z0-9][A-Za-z0-9._-]*)-"
    r"(?P<kernel>[0-9]+\.[0-9]+\.[0-9]+-[A-Za-z0-9._+-]*\.el[0-9]+_[0-9]+\."
    r"(?:x86_64|aarch64(?:_64k)?|ppc64le|s390x))-"
    r"(?P<os>[A-Za-z0-9][A-Za-z0-9._-]*)-(?P<architecture>amd64|arm64|ppc64le|s390x)"
)


def is_sha256_digest(value: object) -> bool:
    return isinstance(value, str) and _SHA256_DIGEST.fullmatch(value) is not None


def qualified_sha256_digest(image_id: object) -> Optional[str]:
    """Read a prefixed digest from a runtime ID or image reference."""
    if isinstance(image_id, str):
        digest = image_id.rsplit("@", 1)[-1]
        if is_sha256_digest(digest):
            return digest
    return None
