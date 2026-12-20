import json
import tarfile

import pytest

import archive_must_gather as archive
from publish_operator_run import stage_run
from common import must_gather


BUILD = "pr-logs/pull/rh-ecosystem-edge_nvidia-ci/895/pull-ci-rh-ecosystem-edge-nvidia-ci-main-doca2-nno-signed/42"
ARTIFACTS = "artifacts/nno-signed/nno-install-signed-driver/artifacts/"
POLICY = ARTIFACTS + "nno-operator-tests-must-gather/nic-cluster-policy.yaml"
EVIDENCE = ARTIFACTS + "nno-signed-driver-images.json"


def test_archive_copies_only_reviewed_artifacts_for_the_exact_build(tmp_path, monkeypatch):
    def download(source, destination):
        destination.write_text('{"result":"FAILURE"}' if source.endswith("/finished.json") else source)

    monkeypatch.setattr(archive, "download_public", download)
    assert archive.assemble(must_gather.PROW_URL + BUILD, [POLICY, EVIDENCE], tmp_path) == "build-42"
    with tarfile.open(tmp_path / "must-gather.tar.gz") as result:
        assert set(result.getnames()) == {POLICY, EVIDENCE}
        assert result.extractfile(POLICY).read().decode() == f"{BUILD}/{POLICY}"
    assert json.loads((tmp_path / "index.json").read_text()) == {
        "prow_url": must_gather.PROW_URL + BUILD,
        "build_path": BUILD,
        "result": "FAILURE",
        "files": sorted([POLICY, EVIDENCE]),
    }


@pytest.mark.parametrize("paths", [
    [EVIDENCE],
    [ARTIFACTS + "kubeconfig"],
    [ARTIFACTS + "nno-operator-tests-must-gather/../kubeconfig"],
])
def test_reviewed_paths_require_a_file_from_a_gather(paths):
    with pytest.raises(ValueError):
        archive.reviewed_paths(paths)


def test_package_version_points_to_the_published_digest():
    digest = "sha256:" + "a" * 64
    url = "https://github.com/orgs/rh-ecosystem-edge/packages/container/nvidia-ci-must-gather/123"
    versions = [[{"name": digest, "html_url": url, "metadata": {"container": {"tags": ["build-42"]}}}]]
    assert must_gather.package_versions(versions) == {"build-42": {"url": url, "ref": f"{must_gather.PACKAGE_REF}@{digest}"}}


def test_run_pages_show_reviewed_gpu_nfd_and_nno_yaml(tmp_path, monkeypatch):
    gpu = "logs/periodic-ci-rh-ecosystem-edge-nvidia-ci-main-4.21-dra-nvidia-dra-gpu-e2e/43"
    gather = "artifacts/dra/gpu-test/artifacts/gpu-operator-tests-must-gather/"
    cluster = gather + "gpu-must-gather/cluster_policy.yaml"
    nfd = gather + "nfd-must-gather/nfd-resources/nodefeaturediscovery.yaml"
    diagnostic = gather + "nfd-must-gather/diagnostics.tar.gz"
    source_files = {
        f"{gpu}/{cluster}": "kind: ClusterPolicy\n",
        f"{gpu}/{nfd}": "kind: NodeFeatureDiscovery\nannotation: '<script>check()</script>'\n",
        f"{gpu}/{diagnostic}": "diagnostics stay in the archive\n",
        f"{BUILD}/{POLICY}": "kind: NicClusterPolicy\n",
    }

    def download(source, destination):
        destination.write_text('{"result":"SUCCESS"}' if source.endswith("/finished.json") else source_files[source])

    monkeypatch.setattr(archive, "download_public", download)
    pages = tmp_path / "pages"
    digest = "sha256:" + "a" * 64
    ref = f"{must_gather.PACKAGE_REF}@{digest}"
    package_url = "https://github.com/orgs/rh-ecosystem-edge/packages/container/nvidia-ci-must-gather/123"
    gpu_archive = tmp_path / "gpu"
    archive.assemble(gpu, [cluster, nfd, diagnostic], gpu_archive)

    gpu_path = stage_run(gpu_archive, pages, digest, {"build-43": {"ref": ref, "url": package_url}})
    assert gpu_path == "runs/gpu/43/"
    gpu_page = pages / gpu_path
    assert (gpu_page / "cluster_policy.yaml").read_text() == source_files[f"{gpu}/{cluster}"]
    assert (gpu_page / "nodefeaturediscovery.yaml").read_text() == source_files[f"{gpu}/{nfd}"]
    assert not list(pages.rglob("*.tar.gz"))
    html = (gpu_page / "index.html").read_text()
    assert "Node Feature Discovery" in html and "ClusterPolicy" in html
    assert 'href="../../../styles.css"' in html
    assert "GPU Operator configuration" in html and "OpenShift 4.21" in html
    assert '<details class="run-file">' in html and '<details open' not in html
    assert "&lt;script&gt;check()&lt;/script&gt;" in html
    assert "oras pull " + ref in html and package_url in html

    nno_archive = tmp_path / "nno"
    archive.assemble(BUILD, [POLICY], nno_archive)
    assert stage_run(nno_archive, pages, digest, {}) == "runs/nno/42/"
    nno_html = (pages / "runs/nno/42/index.html").read_text()
    assert "Network Operator configuration" in nno_html and "NicClusterPolicy" in nno_html
    assert 'href="../styles.css"' in (pages / "runs/index.html").read_text()

    # A retry can recover the same page even if the package metadata API is unavailable.
    assert stage_run(gpu_archive, pages, digest, None) == gpu_path
    index = json.loads((pages / "runs/index.json").read_text())
    assert set(index) == {"42", "43"}
    assert index["42"]["operator"] == "nno"
    assert index["43"]["package_url"] == package_url
    stage_run(gpu_archive, pages, digest, {})
    index = json.loads((pages / "runs/index.json").read_text())
    assert "package_url" not in index["43"]
    with pytest.raises(ValueError, match="different archive"):
        stage_run(gpu_archive, pages, "sha256:" + "b" * 64, {})
