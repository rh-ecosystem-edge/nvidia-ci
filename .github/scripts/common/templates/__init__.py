"""Shared HTML template loading and rendering helpers."""

from __future__ import annotations

from html import escape
import os
from pathlib import Path
import re
from typing import Mapping, Optional


_PLACEHOLDER = re.compile(r"__[A-Z0-9_]+__")
_SHARED_TEMPLATES_DIR = Path(__file__).parent


def load_template(filename: str, templates_dir: Optional[str] = None) -> str:
    """Load a template relative to the caller's package or an explicit directory."""
    if templates_dir is None:
        import inspect

        caller_path = inspect.stack()[1].filename
        caller_dir = os.path.dirname(os.path.abspath(caller_path))
        templates_dir = os.path.join(caller_dir, "templates")

    file_path = os.path.join(templates_dir, filename)
    if not os.path.isfile(file_path):
        raise FileNotFoundError(f"Template not found: {file_path}")

    with open(file_path, "r", encoding="utf-8") as template_file:
        return template_file.read()


def render_template(
    filename: str,
    replacements: Mapping[str, str],
    templates_dir: Optional[str] = None,
) -> str:
    """Replace every placeholder in a template with the supplied values."""
    if templates_dir is None:
        import inspect

        caller_path = inspect.stack()[1].filename
        caller_dir = os.path.dirname(os.path.abspath(caller_path))
        templates_dir = os.path.join(caller_dir, "templates")

    template = load_template(filename, templates_dir)
    placeholders = set(_PLACEHOLDER.findall(template))
    missing = placeholders.difference(replacements)
    if missing:
        raise ValueError(f"Missing template replacements: {', '.join(sorted(missing))}")

    rendered = template
    for placeholder, value in replacements.items():
        rendered = rendered.replace(placeholder, value)
    return rendered


def render_page(title: str, content: str, site_root: str, styles: str = "") -> str:
    """Render the shared HTML page shell around report-specific content."""
    return render_template(
        "page.html",
        {
            "__TITLE__": escape(title),
            "__SITE_ROOT__": escape(site_root, quote=True),
            "__STYLES__": styles,
            "__CONTENT__": content,
        },
        templates_dir=str(_SHARED_TEMPLATES_DIR),
    )
