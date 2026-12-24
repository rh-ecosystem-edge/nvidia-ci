import pytest

from common.templates import render_page, render_template


def test_render_template_replaces_all_placeholders(tmp_path):
    template = tmp_path / "template.html"
    template.write_text("<title>__TITLE__</title><main>__CONTENT__</main>", encoding="utf-8")

    rendered = render_template(
        "template.html",
        {"__TITLE__": "Report", "__CONTENT__": "<p>Ready</p>"},
        templates_dir=str(tmp_path),
    )

    assert rendered == "<title>Report</title><main><p>Ready</p></main>"


def test_render_template_preserves_placeholders_in_replacement_values(tmp_path):
    template = tmp_path / "template.html"
    template.write_text("<title>__TITLE__</title><main>__CONTENT__</main>", encoding="utf-8")

    rendered = render_template(
        "template.html",
        {"__TITLE__": "__CONTENT__", "__CONTENT__": "<p>Ready</p>"},
        templates_dir=str(tmp_path),
    )

    assert rendered == "<title>__CONTENT__</title><main><p>Ready</p></main>"


def test_render_template_rejects_missing_placeholders(tmp_path):
    template = tmp_path / "template.html"
    template.write_text("<title>__TITLE__</title><main>__CONTENT__</main>", encoding="utf-8")

    with pytest.raises(ValueError, match="Missing template replacements: __CONTENT__"):
        render_template("template.html", {"__TITLE__": "Report"}, templates_dir=str(tmp_path))


def test_render_page_uses_shared_shell_and_escapes_metadata():
    rendered = render_page(
        "Report & status",
        "<p>Report content</p>",
        "../",
        "body{color:red}",
    )

    assert "<title>Report &amp; status</title>" in rendered
    assert '<link rel="stylesheet" href="../styles.css">' in rendered
    assert "<style>\nbody{color:red}\n</style>" in rendered
    assert '<main class="report-page"><p>Report content</p></main>' in rendered
    assert "__" not in rendered
