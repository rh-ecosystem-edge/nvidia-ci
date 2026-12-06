package nvidianetwork

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rh-ecosystem-edge/nvidia-ci/internal/inittools"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/nvidianetwork"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func signedOFEDTarget(selected *nvidianetwork.OFEDImage) (version, pullSpec string) {
	if manifestDigest := os.Getenv("NNO_SIGNED_DRIVER_MANIFEST_DIGEST"); manifestDigest != "" {
		return manifestDigest, selected.Repository + "/" + selected.Image + "@" + manifestDigest
	}
	return selected.Version, selected.PullSpec()
}

func TestSignedOFEDTarget(t *testing.T) {
	selected := &nvidianetwork.OFEDImage{
		Repository: "registry.stage.redhat.io/nvidia", Image: "doca-driver-rhel9",
		Version: "26.07-0.7.7.0", Tag: "26.07-0.7.7.0-kernel-rhel9.8-amd64",
	}
	t.Setenv("NNO_SIGNED_DRIVER_MANIFEST_DIGEST", "")
	if version, pullSpec := signedOFEDTarget(selected); version != selected.Version || pullSpec != selected.PullSpec() {
		t.Fatalf("tagged target got %s %s, want %s %s", version, pullSpec, selected.Version, selected.PullSpec())
	}

	selected.Version = "2610.0.60-1"
	manifestDigest := "sha256:" + strings.Repeat("a", 64)
	t.Setenv("NNO_SIGNED_DRIVER_MANIFEST_DIGEST", manifestDigest)
	want := selected.Repository + "/" + selected.Image + "@" + manifestDigest
	if version, pullSpec := signedOFEDTarget(selected); version != manifestDigest || pullSpec != want {
		t.Fatalf("digest target got %s %s, want %s %s", version, pullSpec, manifestDigest, want)
	}
}

// verifyExplicitPrecompiledOFEDDriver proves that the requested NicClusterPolicy
// configuration rendered to ready driver pods on both RDMA workers.
func verifyExplicitPrecompiledOFEDDriver(selected *nvidianetwork.OFEDImage) error {
	if selected == nil {
		return fmt.Errorf("no explicit precompiled OFED image was resolved")
	}

	policy, err := nvidianetwork.PullNicClusterPolicy(inittools.APIClient, nnoNicClusterPolicyName)
	if err != nil {
		return fmt.Errorf("failed to read NicClusterPolicy %s: %w", nnoNicClusterPolicyName, err)
	}
	if policy.Definition.Spec.OFEDDriver == nil {
		return fmt.Errorf("NicClusterPolicy %s has no ofedDriver spec", nnoNicClusterPolicyName)
	}
	driver := policy.Definition.Spec.OFEDDriver
	expectedVersion, expectedImage := signedOFEDTarget(selected)
	if driver.Repository != selected.Repository || driver.Image != selected.Image || driver.Version != expectedVersion {
		return fmt.Errorf(
			"NicClusterPolicy ofedDriver rendered repository=%q image=%q version=%q, requested repository=%q image=%q version=%q",
			driver.Repository, driver.Image, driver.Version,
			selected.Repository, selected.Image, expectedVersion,
		)
	}
	if !driver.ForcePrecompiled {
		return fmt.Errorf("NicClusterPolicy ofedDriver.forcePrecompiled is not true")
	}
	if !slices.Contains(driver.ImagePullSecrets, nvidianetwork.StagingPullSecretName) {
		return fmt.Errorf("NicClusterPolicy ofedDriver.imagePullSecrets does not include %q",
			nvidianetwork.StagingPullSecretName)
	}

	expectedPullSpec := strings.TrimSpace(nvidiaNetworkConfig.OfedDriverPullSpec)
	if selected.PullSpec() != expectedPullSpec {
		return fmt.Errorf("NicClusterPolicy image fields render %q, not the requested pull specification %q",
			selected.PullSpec(), expectedPullSpec)
	}

	var imageIDs map[string]string
	var lastErr error
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	for {
		pods, err := inittools.APIClient.Pods(nnoNamespace).List(ctx, metav1.ListOptions{})
		lastErr = err
		if err == nil {
			imageIDs, lastErr = nvidianetwork.VerifyOFEDDriverPods(pods.Items, expectedImage,
				[]string{rdmaClientHostname, rdmaServerHostname})
		}
		if lastErr == nil {
			break
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("requested OFED driver image %q did not become running: %w", expectedImage, lastErr)
		case <-time.After(15 * time.Second):
		}
	}

	// Some CRI versions report a bare config ID. Qualify it only after matching
	// the config digest fetched from the selected manifest.
	if configDigest := os.Getenv("NNO_SIGNED_DRIVER_CONFIG_DIGEST"); configDigest != "" {
		for worker, imageID := range imageIDs {
			if imageID == strings.TrimPrefix(configDigest, "sha256:") {
				imageIDs[worker] = configDigest
			}
		}
	}

	if artifactDir := os.Getenv("ARTIFACT_DIR"); artifactDir != "" {
		// Keep both workers' evidence separate from the unchanged report schema.
		evidence, err := json.MarshalIndent(map[string]interface{}{
			"step": os.Getenv("NNO_STEP_NAME"), "attempt": os.Getenv("NNO_STEP_ATTEMPT"),
			"pull_spec": expectedPullSpec, "workers": imageIDs,
		}, "", "  ")
		if err != nil {
			return err
		}
		if err := os.MkdirAll(artifactDir, 0755); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(artifactDir, "nno-signed-driver-images.json"), append(evidence, '\n'), 0644); err != nil {
			return err
		}
	}

	nnoStepOFEDVersion = driver.Version
	nnoStepOFEDRepo = driver.Repository
	nnoStepOFEDImage = driver.Image
	nnoStepOFEDImageID = imageIDs[rdmaClientHostname]
	nnoStepChecks["requested_driver_policy"] = nnoReportStatusPassed
	nnoStepChecks["requested_driver_running"] = nnoReportStatusPassed

	return nil
}
