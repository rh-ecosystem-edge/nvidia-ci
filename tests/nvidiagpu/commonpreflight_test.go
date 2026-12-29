package nvidiagpu

import (
	"context"
	"fmt"
	"strings"

	nvidiagpuv1 "github.com/NVIDIA/gpu-operator/api/nvidia/v1"
	nvidiagpuv1alpha1 "github.com/NVIDIA/gpu-operator/api/nvidia/v1alpha1"
	"github.com/golang/glog"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/deploy"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/gpuparams"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/inittools"
	internalNFD "github.com/rh-ecosystem-edge/nvidia-ci/internal/nfd"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/tsparams"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/nfd"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/nvidiagpu"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/olm"
	corev1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	goclient "sigs.k8s.io/controller-runtime/pkg/client"
)

var (
	nfdConfigErr             error
	gpuOperatorInstallResult *deploy.OLMInstallResult
	gpuOperatorOwned         bool
)

var _ = Describe("GPU", Ordered, Label(tsparams.LabelSuite), func() {
	BeforeAll(func() {
		Expect(nvidiaGPUConfig).ToNot(BeNil(), "Failed to initialize NvidiaGPUConfig")

		var err error
		nfdConfig, nfdConfigErr = internalNFD.NewNFDConfig()
		Expect(nfdConfigErr).ToNot(HaveOccurred(), "Failed to load NFD configuration: %v", nfdConfigErr)

		cleanupAfterTest = nvidiaGPUConfig.CleanupAfterTest
		glog.V(0).Infof("CleanupAfterTest: %v", cleanupAfterTest)

		if nfdConfig.FallbackCatalogSourceIndexImage != "" {
			nfdInstance.CustomCatalogSourceIndexImage = nfdConfig.FallbackCatalogSourceIndexImage
			nfdInstance.CreateCustomCatalogsource = true
			nfdInstance.CustomCatalogSource = nfd.CatalogSourceDefault + "-custom"
		}

		By("Report OpenShift version")
		ocpVersion, err := inittools.GetOpenShiftVersion()
		Expect(err).ToNot(HaveOccurred(), "Failed to get OpenShift version: %v", err)

		prepareNFD(ocpVersion)
		prepareGPUOperator()

		verifyNFDOperatorInstallation()
		verifyNVIDIAPCIDevice()
	})

	clusterPolicyFlow()
	gpuClusterFlow()
})

// prepareNFD installs or validates NFD according to NFD_INSTALL_OPERATOR. It rejects an
// unclean or partial installation instead of attempting to repair it.
func prepareNFD(ocpVersion string) {
	GinkgoHelper()

	DeferCleanup(func() error {
		if cleanupAfterTest && nfdInstance.CleanupAfterInstall {
			return nfd.Cleanup(inittools.APIClient, nfdInstance.CleanupAfterInstall)
		}
		return nil
	})

	nfd.EnsureNFDIsInstalled(inittools.APIClient, nfdInstance, ocpVersion,
		gpuparams.GpuLogLevel, nfdConfig.InstallOperator)
}

// prepareGPUOperator installs or validates the GPU Operator according to
// NVIDIAGPU_INSTALL_OPERATOR. CR selection happens only after this common preflight.
func prepareGPUOperator() {
	GinkgoHelper()

	ensureNoGPUOperatorConfiguration()

	artifactsExist, err := gpuOperatorArtifactsExist()
	Expect(err).ToNot(HaveOccurred(), "Failed to inspect the GPU Operator installation: %v", err)

	if nvidiaGPUConfig.InstallOperator {
		Expect(artifactsExist).To(BeFalse(),
			"NVIDIAGPU_INSTALL_OPERATOR is true, but an existing GPU Operator installation was found; the setup is not clean")
		gpuOperatorOwned = true
		DeferCleanup(func() error {
			if cleanupAfterTest && gpuOperatorOwned {
				return cleanupOLMResources()
			}
			return nil
		})

		gpuOperatorInstallResult = installGPUOperator(nvidiaGPUConfig, false)
		return
	}

	Expect(artifactsExist).To(BeTrue(),
		"NVIDIAGPU_INSTALL_OPERATOR is false, but no existing GPU Operator installation was found")
	gpuOperatorOwned = false
	DeferCleanup(func() error {
		if cleanupAfterTest && gpuOperatorOwned {
			return cleanupOLMResources()
		}
		return nil
	})

	gpuOperatorInstallResult = installGPUOperator(nvidiaGPUConfig, true)
}

// ensureNoGPUOperatorConfiguration rejects any existing GPU Operator configuration CR,
// regardless of whether the selected flow uses ClusterPolicy or GPUCluster/NVIDIADriver.
func ensureNoGPUOperatorConfiguration() {
	GinkgoHelper()

	clusterPolicies := &nvidiagpuv1.ClusterPolicyList{}
	err := inittools.APIClient.List(context.TODO(), clusterPolicies)
	if err != nil && !missingKind(err) {
		Expect(err).ToNot(HaveOccurred(), "Failed to list ClusterPolicy objects: %v", err)
	}
	if err == nil {
		Expect(clusterPolicies.Items).To(BeEmpty(), "ClusterPolicy objects already exist")
	}

	gpuClusters := &nvidiagpuv1alpha1.GPUClusterList{}
	err = inittools.APIClient.List(context.TODO(), gpuClusters)
	if err != nil && !missingKind(err) {
		Expect(err).ToNot(HaveOccurred(), "Failed to list GPUCluster objects: %v", err)
	}
	if err == nil {
		Expect(gpuClusters.Items).To(BeEmpty(), "GPUCluster objects already exist")
	}

	nvidiaDrivers, err := nvidiagpu.ListNVIDIADrivers(inittools.APIClient)
	if err != nil && !missingKind(err) {
		Expect(err).ToNot(HaveOccurred(), "Failed to list NVIDIADriver objects: %v", err)
	}
	if err == nil {
		Expect(nvidiaDrivers).To(BeEmpty(), "NVIDIADriver objects already exist")
	}
}

// gpuOperatorArtifactsExist reports whether any GPU Operator installation artifact exists.
// A partial installation is still an existing installation and must not be repaired.
func gpuOperatorArtifactsExist() (bool, error) {
	checks := []func() (bool, error){
		gpuOperatorNamespaceExists,
		gpuOperatorGroupExists,
		gpuOperatorSubscriptionExists,
		gpuOperatorCSVsExist,
		gpuOperatorDeploymentExists,
	}

	for _, artifactExists := range checks {
		exists, err := artifactExists()
		if err != nil {
			return false, err
		}
		if exists {
			return true, nil
		}
	}

	return false, nil
}

func gpuOperatorNamespaceExists() (bool, error) {
	_, err := inittools.APIClient.Namespaces().Get(
		context.TODO(), nvidiagpu.NvidiaGPUNamespace, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("failed to inspect GPU Operator namespace %q: %w",
			nvidiagpu.NvidiaGPUNamespace, err)
	}
	return true, nil
}

func gpuOperatorGroupExists() (bool, error) {
	_, err := inittools.APIClient.OperatorGroups(nvidiagpu.SubscriptionNamespace).Get(
		context.TODO(), nvidiagpu.OperatorGroupName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("failed to inspect GPU Operator OperatorGroup %q: %w",
			nvidiagpu.OperatorGroupName, err)
	}
	return true, nil
}

func gpuOperatorSubscriptionExists() (bool, error) {
	_, err := inittools.APIClient.Subscriptions(nvidiagpu.SubscriptionNamespace).Get(
		context.TODO(), nvidiagpu.SubscriptionName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("failed to inspect GPU Operator Subscription %q: %w",
			nvidiagpu.SubscriptionName, err)
	}
	return true, nil
}

func gpuOperatorCSVsExist() (bool, error) {
	allCSVs, err := olm.ListClusterServiceVersionInAllNamespaces(inittools.APIClient)
	if err != nil {
		return false, fmt.Errorf("failed to list GPU Operator CSVs in all namespaces: %w", err)
	}
	for _, csv := range allCSVs {
		if strings.Contains(csv.Definition.Name, nvidiagpu.Package) {
			return true, nil
		}
	}
	return false, nil
}

func gpuOperatorDeploymentExists() (bool, error) {
	deployment := &corev1.Deployment{}
	err := inittools.APIClient.Get(context.TODO(), goclient.ObjectKey{
		Name:      nvidiagpu.OperatorDeployment,
		Namespace: nvidiagpu.NvidiaGPUNamespace,
	}, deployment)
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("failed to inspect GPU Operator Deployment %q: %w",
			nvidiagpu.OperatorDeployment, err)
	}
	return true, nil
}

func missingKind(err error) bool {
	return apierrors.IsNotFound(err) || meta.IsNoMatchError(err)
}
