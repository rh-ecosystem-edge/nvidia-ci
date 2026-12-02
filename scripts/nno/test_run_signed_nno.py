"""Check only the signed NNO invocation and handoff; make is mocked."""

import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
from textwrap import dedent
import unittest
from unittest.mock import ANY, patch

from test_validate_signed_request import IMAGE, REQUEST, SCRIPT as VALIDATOR
from test_verify_signed_step_result import signed_result

SCRIPT = Path(__file__).with_name("run-signed-nno.sh")
REPO = SCRIPT.parents[2]
MOCK_MAKE = """import json, os, sys
from pathlib import Path
Path(os.environ['CAPTURE']).write_text(json.dumps({'args': sys.argv[1:], 'env': dict(os.environ)}))
if os.environ.get('MOCK_NO_REPORT'):
    sys.exit(0)
step, attempt = os.environ['NNO_STEP_NAME'], os.environ['NNO_STEP_ATTEMPT']
request = Path(os.environ['SHARED_DIR']) / 'nno-doca2-signed-request.json'
pair = json.loads(request.read_text())['pairs'][0] if request.exists() else {
    'openshift_version': '4.22.15', 'driver_requested': {'kernel': 'daily-kernel'}}
check = 'rdma_gpudirect' if step.endswith('gpudirect') else 'nic_cluster_policy_ready'
if os.environ.get('MOCK_HOST_RDMA'):
    check = 'rdma_shared_device'
result = {'step': step, 'attempt': attempt, 'status': 'passed', 'ocp_version': pair['openshift_version'],
          'nno_csv_version': os.environ.get('MOCK_NNO_CSV', '26.7.0-1'),
          'checks': dict.fromkeys(['requested_driver_policy', 'requested_driver_running', check], 'passed'),
          'precompiled_selection': {'pull_spec': os.environ['NVIDIANETWORK_OFED_DRIVER_PULLSPEC'],
              'kernel_version': pair['driver_requested']['kernel'], 'architecture': 'amd64'},
          'configured_ofed_driver': {'image_id': os.environ.get('MOCK_RUNTIME_IMAGE_ID', 'sha256:' + 'a' * 64)}}
artifacts = Path(os.environ['ARTIFACT_DIR'])
artifacts.mkdir(exist_ok=True)
(artifacts / 'nno-step-result-mock.json').write_text(json.dumps(result))
evidence = {'step': step, 'attempt': attempt, 'pull_spec': os.environ['NVIDIANETWORK_OFED_DRIVER_PULLSPEC'],
            'workers': {os.environ['NVIDIANETWORK_RDMA_CLIENT_HOSTNAME']: result['configured_ofed_driver']['image_id'],
                        os.environ['NVIDIANETWORK_RDMA_SERVER_HOSTNAME']: result['configured_ofed_driver']['image_id']}}
(artifacts / 'nno-signed-driver-images.json').write_text(json.dumps(evidence))
"""


class SignedInvocationTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.profile = self.root / "profile"
        self.profile.mkdir()
        (self.profile / "nno-e2e-env").write_text(
            'NVIDIANETWORK_OFED_DRIVER_VERSION=profile-version\n'
            'NVIDIANETWORK_OFED_REPOSITORY=profile-repository\n'
            'NVIDIANETWORK_OFED_DRIVER_PULLSPEC=profile-image\n'
            'NVIDIANETWORK_USE_PRECOMPILED_OFED=false\n'
            'NVIDIANETWORK_SUBSCRIPTION_CHANNEL=stable\n'
            'NVIDIANETWORK_DEPLOY_FROM_BUNDLE=true\n'
            'NVIDIANETWORK_RDMA_CLIENT_HOSTNAME=rdma-client\n'
            'NVIDIANETWORK_RDMA_SERVER_HOSTNAME=rdma-server\n')
        self.capture = self.root / "capture.json"
        binary = self.root / "bin"
        binary.mkdir()
        (binary / "make").write_text(f'#!{sys.executable}\n' + MOCK_MAKE)
        (binary / "make").chmod(0o755)
        self.env = {"PATH": str(binary) + os.pathsep + os.environ["PATH"], "HOME": os.environ["HOME"],
                    "CLUSTER_PROFILE_DIR": str(self.profile), "SHARED_DIR": str(self.root / "shared"),
                    "ARTIFACT_DIR": str(self.root / "artifacts"), "CAPTURE": str(self.capture)}
        self.publish_request(REQUEST)

    def publish_request(self, request):
        matrix = self.root / "request.json"
        matrix.write_text(json.dumps(request))
        subprocess.run([sys.executable, str(VALIDATOR), "--matrix", str(matrix),
                        "--shared-dir", self.env["SHARED_DIR"], "--artifact-dir", self.env["ARTIFACT_DIR"]],
                       check=True, capture_output=True)

    def invoke(self, stage, script=SCRIPT):
        return subprocess.run(["bash", str(script), stage], cwd=REPO, env=self.env,
                              capture_output=True, text=True, check=False)

    def test_signed_stages_override_profile_and_keep_existing_test_labels(self):
        for stage, label, gpudirect in [("deploy", "deploy", "false"), ("gpudirect", "rdma-shared-dev", "true")]:
            result = self.invoke(stage)
            self.assertEqual(result.returncode, 0, result.stderr)
            captured = json.loads(self.capture.read_text())
            env = captured["env"]
            self.assertEqual(captured["args"], ["run-tests"])
            self.assertEqual(env["NVIDIANETWORK_OFED_DRIVER_PULLSPEC"], IMAGE)
            self.assertNotIn("NVIDIANETWORK_OFED_DRIVER_VERSION", env)
            self.assertNotIn("NVIDIANETWORK_OFED_REPOSITORY", env)
            self.assertEqual(env["NNO_SIGNED_DRIVER_MANIFEST_DIGEST"], "")
            self.assertEqual(env["NVIDIANETWORK_USE_PRECOMPILED_OFED"], "true")
            self.assertEqual(env["NVIDIANETWORK_SUBSCRIPTION_CHANNEL"], "v26.7")
            self.assertEqual(env["NVIDIANETWORK_DEPLOY_FROM_BUNDLE"], "false")
            self.assertEqual(env["TEST_LABELS"], label)
            self.assertEqual(env["NVIDIANETWORK_RDMA_GPUDIRECT"], gpudirect)

    def test_missing_handoff_profile_or_bad_stage_fails_before_make(self):
        for name in ["dpf-openshift-version", "ofed-pullspec", "nno-doca2-signed-request.json"]:
            path = self.root / "shared" / name
            content = path.read_bytes()
            for invalid in [None, b""] + ([b"\n"] if name != "nno-doca2-signed-request.json" else []):
                if invalid is None:
                    path.unlink()
                else:
                    path.write_bytes(invalid)
                result = self.invoke("deploy")
                self.assertNotEqual(result.returncode, 0)
                self.assertFalse(self.capture.exists())
            path.write_bytes(content)
        for stage in ["day2", "install-driver signed", "regular", "unknown"]:
            self.assertNotEqual(self.invoke(stage).returncode, 0)
            self.assertFalse(self.capture.exists())
        (self.profile / "nno-e2e-env").unlink()
        self.assertNotEqual(self.invoke("deploy").returncode, 0)
        self.assertFalse(self.capture.exists())

    def test_prepared_stages_reuse_nno_and_require_gpudirect(self):
        shared = Path(self.env["SHARED_DIR"])
        for name in ("dpf-openshift-version", "ofed-pullspec", "nno-doca2-signed-request.json"):
            (shared / name).unlink()
        (shared / "nno-precompiled-pullspec").write_text(IMAGE + "\n")
        self.env["NNO_USE_PREPARED_OFED"] = "true"
        self.env["NNO_SUBSCRIPTION_CHANNEL"] = "v26.07"
        self.env["NVIDIANETWORK_NNO_FALLBACK_CATALOGSOURCE_INDEX_IMAGE"] = "fallback"

        self.assertNotEqual(self.invoke("deploy").returncode, 0)
        self.assertFalse(self.capture.exists())
        (shared / "nno-precompiled-attempt").write_text("daily-attempt\n")

        for stage in ("deploy", "gpudirect"):
            with self.subTest(stage=stage):
                result = self.invoke(stage)
                self.assertEqual(result.returncode, 0, result.stderr)
                env = json.loads(self.capture.read_text())["env"]
                self.assertEqual(env["NNO_STEP_NAME"], "network-operator-e2e-precompiled-" + stage)
                self.assertEqual(env["NNO_STEP_ATTEMPT"], "daily-attempt")
                self.assertEqual(env["NVIDIANETWORK_OFED_DRIVER_PULLSPEC"], IMAGE)
                self.assertEqual(env["NVIDIANETWORK_REUSE_NNO"], "true")
                self.assertEqual(env["NVIDIANETWORK_SUBSCRIPTION_CHANNEL"], "v26.07")
                self.assertEqual(env["NVIDIANETWORK_NNO_FALLBACK_CATALOGSOURCE_INDEX_IMAGE"], "fallback")

        self.env["MOCK_RUNTIME_IMAGE_ID"] = "sha256:" + "b" * 64
        result = self.invoke("gpudirect")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("did not use the OFED image ID verified at deployment", result.stderr)
        del self.env["MOCK_RUNTIME_IMAGE_ID"]

        (shared / "nno-precompiled-attempt").write_text("other-attempt\n")
        result = self.invoke("gpudirect")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("did not use the OFED image ID verified at deployment", result.stderr)
        (shared / "nno-precompiled-attempt").write_text("daily-attempt\n")

        self.env["MOCK_HOST_RDMA"] = "true"
        self.assertNotEqual(self.invoke("gpudirect").returncode, 0)
        (shared / "skip-nno-precompiled").touch()
        self.capture.unlink()
        for stage in ("deploy", "gpudirect"):
            self.assertEqual(self.invoke(stage).returncode, 0)
        self.assertFalse(self.capture.exists())

    def test_real_26_04_request_overrides_a_newer_profile_release(self):
        with (self.profile / "nno-e2e-env").open("a") as profile:
            profile.write("NVIDIANETWORK_SUBSCRIPTION_CHANNEL=v26.7\n")
        request = json.loads(json.dumps(REQUEST))
        request["pairs"][0]["driver_requested"]["image"] = IMAGE.replace("26.07-0.7.7.0", "26.04-1.1.0.0")
        self.publish_request(request)
        for stage in ["deploy", "gpudirect"]:
            self.env["MOCK_NNO_CSV"] = "26.4.1-1"
            result = self.invoke(stage)
            self.assertEqual(result.returncode, 0, result.stderr)
            env = json.loads(self.capture.read_text())["env"]
            self.assertEqual(env["NVIDIANETWORK_SUBSCRIPTION_CHANNEL"], "v26.4")
            self.env["MOCK_NNO_CSV"] = "26.7.0-1"
            result = self.invoke(stage)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("does not match requested channel v26.4", result.stderr)

    def test_compact_stages_reuse_the_same_manifest(self):
        compact = IMAGE.replace("26.07-0.7.7.0", "2610.0.60-1")
        request = json.loads(json.dumps(REQUEST))
        pair = request["pairs"][0]
        pair["driver_requested"]["image"] = compact
        self.publish_request(request)
        self.env.update(MOCK_NNO_CSV="26.10.0-1", MOCK_RUNTIME_IMAGE_ID="b" * 64)

        manifest_digest, config_digest = "sha256:" + "a" * 64, "sha256:" + "b" * 64
        shared = self.root / "shared"
        with patch.dict(os.environ, self.env, clear=True), patch.object(signed_result, "command"), \
                patch.object(signed_result, "image_info", return_value={"manifest_digest": manifest_digest}) as info, \
                patch.object(signed_result, "config_digest", return_value=config_digest) as config:
            signed_result.resolve_compact_driver(shared, pair)
            info.assert_called_once_with(compact, "amd64", ANY)
            config.assert_called_once_with(compact.rsplit(":", 1)[0] + "@" + manifest_digest, ANY)
        for stage in ("deploy", "gpudirect"):
            result = self.invoke(stage)
            self.assertEqual(result.returncode, 0, result.stderr)
            env = json.loads(self.capture.read_text())["env"]
            self.assertEqual(env["NNO_SIGNED_DRIVER_MANIFEST_DIGEST"], manifest_digest)
            self.assertEqual(env["NNO_SIGNED_DRIVER_CONFIG_DIGEST"], config_digest)

    def test_successful_make_without_test_evidence_fails(self):
        self.env["MOCK_NO_REPORT"] = "true"
        for stage in ["deploy", "gpudirect"]:
            result = self.invoke(stage)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("no result for signed step", result.stderr)

    @unittest.skipUnless(os.environ.get("DOCA2_RELEASE_DIR"), "set DOCA2_RELEASE_DIR to check release callers")
    def test_release_signed_callers(self):
        registry = Path(os.environ["DOCA2_RELEASE_DIR"]) / "ci-operator/step-registry/nno"
        for directory in ["install-signed-driver", "test-gpudirect"]:
            script = registry / directory / f"nno-{directory}-commands.sh"
            result = subprocess.run(["bash", str(script)], cwd=REPO, env=self.env, capture_output=True, text=True)
            self.assertEqual(result.returncode, 0, result.stderr)

    def test_generic_marker_skips_signed_stages_before_profile_or_tests(self):
        (self.root / "shared/skip-work-steps").touch()
        (self.profile / "nno-e2e-env").unlink()
        for stage in ["deploy", "gpudirect"]:
            result = self.invoke(stage)
            self.assertEqual(result.returncode, 0)
            self.assertIn("Skipping work step", result.stdout)
        self.assertFalse(self.capture.exists())

    def test_failed_discovery_cannot_run_signed_stages(self):
        (self.root / "shared/nno-discovery-result.json").write_text(json.dumps(
            {"outcome": "failed", "selected": None}))
        for stage in ["deploy", "gpudirect"]:
            self.assertNotEqual(self.invoke(stage).returncode, 0)
        self.assertFalse(self.capture.exists())

    def test_automatic_stages_verify_worker_mapping_without_registry_access(self):
        oc_called = self.root / "oc-called"
        self.env["OC_CALLED"] = str(oc_called)
        oc = self.root / "bin/oc"
        oc.write_text(dedent(f"""\
            #!{sys.executable}
            import os
            import sys
            from pathlib import Path

            Path(os.environ["OC_CALLED"]).touch()
            sys.exit(1)
        """))
        oc.chmod(0o755)
        selected = dict(REQUEST["pairs"][0]["driver_requested"], manifest_digest="sha256:" + "a" * 64,
                        config_digest="sha256:" + "b" * 64, release={"installer_version": "4.22.15"})
        path = self.root / "shared/nno-discovery-result.json"
        path.write_text(json.dumps(dict(outcome="selected", job_name="local", build_id="local", selected=selected)))

        # Matching worker evidence lets both signed stages pass.
        for stage in ["deploy", "gpudirect"]:
            result = self.invoke(stage)
            self.assertEqual(result.returncode, 0, result.stderr)

        # The real failed run reported config bytes without a sha256 prefix.
        raw_id = "e65fc701cc1488be5ad4b0e8c11a65af604b1cc016a8b92406641529072c23e1"
        selected["config_digest"] = "sha256:" + raw_id
        path.write_text(json.dumps(dict(outcome="selected", job_name="local", build_id="local", selected=selected)))
        self.env["MOCK_RUNTIME_IMAGE_ID"] = raw_id
        for stage in ["deploy", "gpudirect"]:
            result = self.invoke(stage)
            self.assertEqual(result.returncode, 0, result.stderr)
            evidence = json.loads((self.root / "artifacts/nno-signed-driver-images.json").read_text())
            self.assertEqual(set(evidence["workers"].values()), {raw_id})

        # Neither a wrong config nor a missing handoff can justify bare evidence.
        selected["config_digest"] = "sha256:" + "b" * 64
        path.write_text(json.dumps(dict(outcome="selected", job_name="local", build_id="local", selected=selected)))
        result = self.invoke("gpudirect")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("selected image config digest", result.stderr)
        handoff = path.read_text()
        path.unlink()
        result = self.invoke("gpudirect")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("requires trusted selected-image", result.stderr)
        path.write_text(handoff)
        del self.env["MOCK_RUNTIME_IMAGE_ID"]

        # A different selected digest must fail verification.
        selected["manifest_digest"] = "sha256:" + "c" * 64
        path.write_text(json.dumps(dict(outcome="selected", job_name="local", build_id="local", selected=selected)))
        for stage in ["deploy", "gpudirect"]:
            result = self.invoke(stage)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("worker runtime digest", result.stderr)
        self.assertFalse(oc_called.exists())

if __name__ == "__main__":
    unittest.main()
