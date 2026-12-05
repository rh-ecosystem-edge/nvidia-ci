"""Load shared modules when Prow runs these scripts by path."""

from pathlib import Path
import sys

sys.path.insert(0, str(Path(__file__).resolve().parents[2] / "python"))

from nvidia_ci import (
    container_images as container_images,
    openshift as openshift,
    test_artifacts as test_artifacts,
)
