package nvidianetwork

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/rh-ecosystem-edge/nvidia-ci/internal/inittools"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/nvidianetwork"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const signedDriverManifestDigestEnv = "NNO_SIGNED_DRIVER_MANIFEST_DIGEST"

// verifyExplicitPrecompiledOFEDDriver proves that the requested NicClusterPolicy
// configuration rendered to ready driver pods on both RDMA workers.
func verifyExplicitPrecompiledOFEDDriver(selected *nvidianetwork.OFEDImage) error {
	if selected == nil {
		return fmt.Errorf("no explicit precompiled OFED image was resolved")
	}
	manifestDigest, err := explicitOFEDManifestDigest(selected)
	if err != nil {
		return err
	}
	expectedVersion, expectedImage, err := selected.ExplicitPolicyTarget(manifestDigest)
	if err != nil {
		return err
	}
	if err := verifyOFEDDriverPolicy(selected, expectedVersion); err != nil {
		return err
	}

	expectedPullSpec := strings.TrimSpace(nvidiaNetworkConfig.OfedDriverPullSpec)
	if selected.PullSpec() != expectedPullSpec {
		return fmt.Errorf("NicClusterPolicy image fields render %q, not the requested pull specification %q",
			selected.PullSpec(), expectedPullSpec)
	}
	imageIDs, err := waitForOFEDDriverPods(expectedImage)
	if err != nil {
		return err
	}
	if err := writeOFEDDriverEvidence(expectedPullSpec, imageIDs); err != nil {
		return err
	}

	nnoStepOFEDVersion = expectedVersion
	nnoStepOFEDRepo = selected.Repository
	nnoStepOFEDImage = selected.Image
	nnoStepOFEDImageID = imageIDs[rdmaClientHostname]
	nnoStepChecks["requested_driver_policy"] = nnoReportStatusPassed
	nnoStepChecks["requested_driver_running"] = nnoReportStatusPassed

	return nil
}

func verifyOFEDDriverPolicy(selected *nvidianetwork.OFEDImage, expectedVersion string) error {
	policy, err := nvidianetwork.PullNicClusterPolicy(inittools.APIClient, nnoNicClusterPolicyName)
	if err != nil {
		return fmt.Errorf("failed to read NicClusterPolicy %s: %w", nnoNicClusterPolicyName, err)
	}
	if policy.Definition.Spec.OFEDDriver == nil {
		return fmt.Errorf("NicClusterPolicy %s has no ofedDriver spec", nnoNicClusterPolicyName)
	}
	driver := policy.Definition.Spec.OFEDDriver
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
	return nil
}

func waitForOFEDDriverPods(expectedImage string) (map[string]string, error) {
	var imageIDs map[string]string
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	for {
		pods, err := inittools.APIClient.Pods(nnoNamespace).List(ctx, metav1.ListOptions{})
		if err == nil {
			imageIDs, err = nvidianetwork.VerifyOFEDDriverPods(pods.Items, expectedImage,
				[]string{rdmaClientHostname, rdmaServerHostname})
		}
		if err == nil {
			break
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("requested OFED driver image %q did not become running: %w", expectedImage, err)
		case <-time.After(15 * time.Second):
		}
	}

	// Some CRI versions report a bare config ID. Qualify it only after matching
	// the config digest fetched from the selected manifest.
	if configDigest := os.Getenv("NNO_SIGNED_DRIVER_CONFIG_DIGEST"); configDigest != "" {
		bareConfigID := strings.TrimPrefix(configDigest, "sha256:")
		for worker, imageID := range imageIDs {
			if imageID == bareConfigID {
				imageIDs[worker] = configDigest
			}
		}
	}
	return imageIDs, nil
}

func writeOFEDDriverEvidence(pullSpec string, imageIDs map[string]string) error {
	artifactDir := os.Getenv("ARTIFACT_DIR")
	if artifactDir == "" {
		return nil
	}
	evidence, err := json.MarshalIndent(map[string]interface{}{
		"step": os.Getenv("NNO_STEP_NAME"), "attempt": os.Getenv("NNO_STEP_ATTEMPT"),
		"pull_spec": pullSpec, "workers": imageIDs,
	}, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(artifactDir, 0755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(artifactDir, "nno-signed-driver-images.json"), append(evidence, '\n'), 0644)
}
