package testenv

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRecordsRuntimeInputsAndObservations(t *testing.T) {
	path := filepath.Join(t.TempDir(), "01-nvidianetwork.env")
	t.Setenv(artifactEnv, path)
	t.Setenv(replayEnv, "")
	initial := "TEST_ENV_VERSION=1\nTEST_FEATURES=nvidianetwork\nNVIDIANETWORK_SUBSCRIPTION_CHANNEL=\n"
	if err := os.WriteFile(path, []byte(initial), 0600); err != nil {
		t.Fatal(err)
	}

	Record(NNOChannel, "v26.3")
	Record(OCPVersion, "4.23.0")
	Record(NNOKernel, "5.14.0-1.x86_64,5.14.0-2.x86_64")
	digest := "sha256:" + strings.Repeat("a", 64)
	pullSpec := "registry.stage.redhat.io/nvidia/ofed:fixture"
	RecordOFED(pullSpec, digest)

	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := initial + NNOChannel + "=v26.3\n" + OCPVersion + "=4.23.0\n" +
		NNOKernel + "=5.14.0-1.x86_64,5.14.0-2.x86_64\n" + OFEDPullSpec + "=" + pullSpec + "\n" +
		OFEDDigest + "=" + digest + "\n"
	if string(contents) != want {
		t.Fatalf("artifact = %q, want %q", contents, want)
	}
}

func TestRecordsDiscoveredOFEDAsObservations(t *testing.T) {
	path := filepath.Join(t.TempDir(), "01-nvidianetwork.env")
	t.Setenv(artifactEnv, path)
	t.Setenv(replayEnv, "")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}

	const pullSpec = "registry.stage.redhat.io/nvidia/ofed:fixture"
	digest := "sha256:" + strings.Repeat("a", 64)
	Record(OFEDImage, pullSpec)
	Record(OFEDManifestDigest, digest)

	contents, err := os.ReadFile(path)
	want := "OBSERVED_OFED_IMAGE=" + pullSpec + "\nOBSERVED_OFED_MANIFEST_DIGEST=" + digest + "\n"
	if err != nil || string(contents) != want {
		t.Fatalf("artifact = %q, want %q, error = %v", contents, want, err)
	}
}

func TestInvalidRuntimeValueLeavesCaptureError(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "01-nvidiagpu.env")
	t.Setenv(artifactEnv, path)
	t.Setenv(replayEnv, "")
	initial := []byte("TEST_ENV_VERSION=1\n")
	if err := os.WriteFile(path, initial, 0600); err != nil {
		t.Fatal(err)
	}

	Record(GPUChannel, "v26.3\nSECRET=private")
	contents, err := os.ReadFile(path)
	if err != nil || string(contents) != string(initial) {
		t.Fatalf("artifact changed: %q, %v", contents, err)
	}
	diagnostic, err := os.ReadFile(filepath.Join(dir, "01-nvidiagpu.capture-error.txt"))
	if err != nil || strings.Contains(string(diagnostic), "private") {
		t.Fatalf("invalid diagnostic: %q, %v", diagnostic, err)
	}
}

func TestReplayDriftIsAWarning(t *testing.T) {
	t.Setenv(artifactEnv, "")
	t.Setenv(replayEnv, enabled)
	t.Setenv(GPUVersion, "26.3.0")
	Record(GPUVersion, "26.3.1")
	if _, ok := warned.Load(field{Name: GPUVersion, Value: "26.3.1"}); !ok {
		t.Fatal("expected a warning for changed GPU Operator version")
	}
}
