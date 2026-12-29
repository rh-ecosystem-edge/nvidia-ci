package nvidianetwork

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/nvidianetwork"
)

func TestReplayOFEDDigestWithoutCIHandoff(t *testing.T) {
	digest := "sha256:" + strings.Repeat("a", 64)
	t.Setenv(signedDriverManifestDigestEnv, digest)
	t.Setenv("NNO_STEP_NAME", "")
	t.Setenv("SHARED_DIR", "")
	t.Setenv("TEST_ENV_REPLAY", trueStr)
	selected := &nvidianetwork.OFEDImage{
		Repository: "registry.stage.redhat.io/nvidia", Image: "ofed", Version: "2510.1.2-3",
	}

	replayed, err := explicitOFEDManifestDigest(selected)
	if err != nil {
		t.Fatal(err)
	}
	_, image, err := selected.ExplicitPolicyTarget(replayed)
	if err != nil || image != "registry.stage.redhat.io/nvidia/ofed@"+digest {
		t.Fatalf("policy image = %q, %v", image, err)
	}

	local := t.TempDir()
	t.Setenv("SHARED_DIR", local)
	const pullSpec = "registry.stage.redhat.io/nvidia/ofed:fixture"
	prepared, err := resolveDailyOFEDDigest(pullSpec, "amd64", true)
	if err != nil || prepared != digest {
		t.Fatalf("prepared digest = %q, %v", prepared, err)
	}
	if err := writePreparedOFEDDigest(pullSpec, prepared); err != nil {
		t.Fatal(err)
	}
	handoff, err := os.ReadFile(filepath.Join(local, nnoPrecompiledDigestFile))
	if err != nil || string(handoff) != pullSpec+"@"+digest+"\n" {
		t.Fatalf("local handoff = %q, %v", handoff, err)
	}

	t.Setenv("PATH", t.TempDir())
	_, err = resolveDailyOFEDDigest(pullSpec, "amd64", false)
	if !errors.Is(err, exec.ErrNotFound) {
		t.Fatalf("automatic selection should look up the digest using oc, got %v", err)
	}
}
