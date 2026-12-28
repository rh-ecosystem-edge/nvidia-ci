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
	GinkgoHelper()

	nfdcheck.CheckNfdInstallation(inittools.APIClient, nfd.OSLabel, nfd.GetAllowedOSLabels(),
		inittools.GeneralConfig.WorkerLabelMap, gpuparams.GpuLogLevel)
}

func verifyNVIDIAPCIDevice() bool {
	GinkgoHelper()

	By("Require an NVIDIA PCI device discovered by NFD")
	nvidiaPCIDeviceFound, err := check.NodeWithLabel(inittools.APIClient,
		nvidiagpu.NFDNvidiaPCIPresentLabel, inittools.GeneralConfig.WorkerLabelMap)
	Expect(err).ToNot(HaveOccurred(), "Failed to check for NFD NVIDIA PCI device labels: %v", err)
	Expect(nvidiaPCIDeviceFound).To(BeTrue(),
		"No worker has the NFD label %q. This suite requires a cluster with an NVIDIA PCI device",
		nvidiagpu.NFDNvidiaPCIPresentLabel)

	return nvidiaPCIDeviceFound
}
