import json
import tarfile

import pytest

import archive_must_gather as archive
from discover_operator_runs import prepare_build
from publish_operator_run import pending_archives, stage_run
from common import must_gather


BUILD = "logs/periodic-ci-rh-ecosystem-edge-nvidia-ci-main-doca2-nno-signed-auto/42"
ARTIFACTS = "artifacts/nno-signed/nno-install-signed-driver/artifacts/"
POLICY = ARTIFACTS + "nno-operator-tests-must-gather/nic-cluster-policy.yaml"
EVIDENCE = ARTIFACTS + "nno-signed-driver-images.json"


@pytest.mark.parametrize("build", [
    "pr-logs/pull/rh-ecosystem-edge_nvidia-ci/895/pull-ci-rh-ecosystem-edge-nvidia-ci-main-doca2-nno-signed/42",
    "pr-logs/pull/openshift_release/895/rehearse-895-" + BUILD.removeprefix("logs/"),
    BUILD.replace("doca2", "doca3"),
])
def test_only_allowlisted_periodic_builds_reach_publication(build, tmp_path):
    match = "allowlisted periodic Prow job"
    archives = tmp_path / "archives"
    prepared = archives / "build-42"
    pages = tmp_path / "pages"
    with pytest.raises(ValueError, match=match):
        prepare_build(build, {}, prepared)
    with pytest.raises(ValueError, match=match):
        archive.assemble(build, [POLICY], prepared, result="SUCCESS")
    assert not prepared.exists()

    prepared.mkdir(parents=True)
    (prepared / "index.json").write_text(json.dumps({"build_path": build, "files": [POLICY]}))
    with pytest.raises(ValueError, match=match):
        list(pending_archives(archives, pages))
    with pytest.raises(ValueError, match=match):
        stage_run(prepared, pages, "sha256:" + "a" * 64, {})
    assert not pages.exists()


def test_archive_keeps_the_must_gather_yaml_for_the_exact_build(tmp_path, monkeypatch):
    content = ("apiVersion: mellanox.com/v1alpha1\nkind: NicClusterPolicy\n"
               "spec: {ofedDriver: {forcePrecompiled: true}, rdmaSharedDevicePlugin: {useCdi: true}}\n")

    def download(source, destination):
        assert source == f"{BUILD}/{POLICY}"
        destination.write_text(content)

    monkeypatch.setattr(archive, "download_public", download)
    assert archive.assemble(must_gather.PROW_URL + BUILD, [POLICY], tmp_path, result="FAILURE")
    with tarfile.open(tmp_path / "must-gather.tar.gz") as result:
        assert result.getnames() == [POLICY]
        assert result.extractfile(POLICY).read() == content.encode()
    assert json.loads((tmp_path / "index.json").read_text()) == {
        "prow_url": must_gather.PROW_URL + BUILD,
        "build_path": BUILD,
        "result": "FAILURE",
        "files": [POLICY],
    }


@pytest.mark.parametrize("paths", [
    [EVIDENCE],
    [ARTIFACTS + "kubeconfig"],
    [ARTIFACTS + "nno-operator-tests-must-gather/../kubeconfig"],
    [POLICY.replace("/nno-install-signed-driver/", "/../")],
])
def test_only_approved_configuration_paths_are_accepted(paths):
    with pytest.raises(ValueError):
        archive.configuration_paths(paths)


def test_package_version_points_to_the_published_digest():
    digest = "sha256:" + "a" * 64
    url = "https://github.com/orgs/rh-ecosystem-edge/packages/container/nvidia-ci-must-gather/123"
    versions = [[{"name": digest, "html_url": url, "metadata": {"container": {"tags": ["build-42"]}}}]]
    assert must_gather.package_versions(versions) == {"build-42": {"url": url, "ref": f"{must_gather.PACKAGE_REF}@{digest}"}}


def test_run_pages_show_must_gather_gpu_nfd_and_nno_yaml(tmp_path, monkeypatch):
    gpu = "logs/periodic-ci-rh-ecosystem-edge-nvidia-ci-main-4.21-dra-nvidia-dra-gpu-e2e/43"
    gather = "artifacts/dra/gpu-test/artifacts/gpu-operator-tests-must-gather/"
    cluster = gather + "gpu-must-gather/cluster_policy.yaml"
    nfd = gather + "nfd-must-gather/nfd-resources/nodefeaturediscovery.yaml"
    source_files = {
        f"{gpu}/{cluster}": "apiVersion: nvidia.com/v1\nkind: ClusterPolicy\nspec: {mig: {strategy: single}}\n",
        f"{gpu}/{nfd}": "apiVersion: nfd.openshift.io/v1\nkind: NodeFeatureDiscovery\n"
                         "annotation: '<script>check()</script>'\n",
        f"{BUILD}/{POLICY}": "apiVersion: mellanox.com/v1alpha1\nkind: NicClusterPolicy\n",
    }

    def download(source, destination):
        destination.write_text(source_files[source])

    monkeypatch.setattr(archive, "download_public", download)
    pages = tmp_path / "pages"
    digest = "sha256:" + "a" * 64
    ref = f"{must_gather.PACKAGE_REF}@{digest}"
    package_url = "https://github.com/orgs/rh-ecosystem-edge/packages/container/nvidia-ci-must-gather/123"
    gpu_archive = tmp_path / "gpu"
    archive.assemble(gpu, [cluster, nfd], gpu_archive, result="SUCCESS")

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
    archive.assemble(BUILD, [POLICY], nno_archive, result="SUCCESS")
    assert stage_run(nno_archive, pages, digest, {}) == "runs/nno/42/"
    nno_html = (pages / "runs/nno/42/index.html").read_text()
    assert "Network Operator configuration" in nno_html and "NicClusterPolicy" in nno_html
    assert 'href="../styles.css"' in (pages / "runs/index.html").read_text()

    assert "oras pull" not in nno_html
    assert "YAML files available at first archive publication" in nno_html
    assert f'href="{must_gather.PROW_URL}{BUILD}"' in nno_html

    index = json.loads((pages / "runs/index.json").read_text())
    assert set(index) == {"42", "43"}
    assert index["42"]["operator"] == "nno"
    assert index["43"]["package_url"] == package_url
    # Restaging without current package metadata still serves the YAML and archive identity.
    assert stage_run(gpu_archive, pages, digest, None) == gpu_path
    index = json.loads((pages / "runs/index.json").read_text())
    assert "package_url" not in index["43"]
    assert index["43"]["package_ref"] == ref
    assert "oras pull" not in (gpu_page / "index.html").read_text()
    assert (gpu_page / "cluster_policy.yaml").exists()
    with pytest.raises(ValueError, match="different archive"):
        stage_run(gpu_archive, pages, "sha256:" + "b" * 64, {})
