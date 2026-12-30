package nvidiagpu

import (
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
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/global"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/nfd"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/nvidiagpu"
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
		Expect(inittools.GeneralConfig.WriteReport(global.OpenShiftVersionFile, []byte(ocpVersion))).
			To(Succeed(), "Failed to write OpenShift version report")

		prepareNFD(ocpVersion)
		prepareGPUOperator()

		verifyNFDOperatorInstallation()
		verifyNVIDIAPCIDevice()
	})

	clusterPolicyFlow()
	gpuClusterFlow()
})

// prepareNFD installs or reuses NFD according to NFD_INSTALL_OPERATOR. NVIDIAGPU_CLEANUP gates
// suite-owned cleanup; CleanupAfterInstall narrows operator teardown to an operator this run owns.
func prepareNFD(ocpVersion string) {
	DeferCleanup(func() error {
		if cleanupAfterTest && nfdInstance.ConfigurationOwned {
			return nfd.Cleanup(inittools.APIClient, nfdInstance.CleanupAfterInstall)
		}
		return nil
	})

	nfd.EnsureNFDIsInstalled(inittools.APIClient, nfdInstance, ocpVersion,
		gpuparams.GpuLogLevel, nfdConfig.InstallOperator)
}

// prepareGPUOperator installs or validates the GPU Operator according to
// NVIDIAGPU_INSTALL_OPERATOR. NVIDIAGPU_CLEANUP gates suite-owned cleanup; gpuOperatorOwned
// narrows operator teardown to an operator this run owns. CR selection happens after preflight.
func prepareGPUOperator() {
	Expect(deploy.CheckOperatorPreflight(inittools.APIClient, deploy.OperatorPreflightConfig{
		PackageName:     nvidiagpu.Package,
		CSVNamespace:    "",
		InstallOperator: nvidiaGPUConfig.InstallOperator,
		CustomResources: []deploy.CustomResourceCheck{
			{List: &nvidiagpuv1.ClusterPolicyList{}, Name: "ClusterPolicy"},
			{List: &nvidiagpuv1alpha1.GPUClusterList{}, Name: "GPUCluster"},
			{List: &nvidiagpuv1alpha1.NVIDIADriverList{}, Name: "NVIDIADriver"},
		},
	})).To(Succeed(), "GPU Operator preflight failed")

	if nvidiaGPUConfig.InstallOperator {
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

	gpuOperatorOwned = false
	DeferCleanup(func() error {
		if cleanupAfterTest && gpuOperatorOwned {
			return cleanupOLMResources()
		}
		return nil
	})

	gpuOperatorInstallResult = installGPUOperator(nvidiaGPUConfig, true)
}
