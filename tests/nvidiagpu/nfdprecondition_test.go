package nvidiagpu

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/check"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/gpuparams"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/inittools"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/nfd"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/nfdcheck"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/nvidiagpu"
)

func verifyNFDOperatorInstallation() {

	nfdcheck.CheckNfdInstallation(inittools.APIClient, nfd.OSLabel, nfd.GetAllowedOSLabels(),
		inittools.GeneralConfig.WorkerLabelMap, gpuparams.GpuLogLevel)
}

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

func verifyNVIDIAPCIDevice() bool {

	By("Require an NVIDIA PCI device discovered by NFD")
	nvidiaPCIDeviceFound, err := check.NodeWithLabel(inittools.APIClient,
		nvidiagpu.NFDNvidiaPCIPresentLabel, inittools.GeneralConfig.WorkerLabelMap)
	Expect(err).ToNot(HaveOccurred(), "Failed to check for NFD NVIDIA PCI device labels: %v", err)
	Expect(nvidiaPCIDeviceFound).To(BeTrue(),
		"No worker has the NFD label %q. This suite requires a cluster with an NVIDIA PCI device",
		nvidiagpu.NFDNvidiaPCIPresentLabel)

	return nvidiaPCIDeviceFound
}
