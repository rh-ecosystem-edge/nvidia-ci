package nvidiagpu

import (
	"os"
	"runtime"
	"testing"
	"time"

	"github.com/golang/glog"

	"github.com/rh-ecosystem-edge/nvidia-ci/internal/reporter"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/clients"

	"github.com/rh-ecosystem-edge/nvidia-ci/internal/inittools"
	internalNFD "github.com/rh-ecosystem-edge/nvidia-ci/internal/nfd"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/tsparams"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/global"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/nfd"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _, currentFile, _, _ = runtime.Caller(0)

func TestGPUDeploy(t *testing.T) {
	_, reporterConfig := GinkgoConfiguration()
	reporterConfig.JUnitReport = inittools.GeneralConfig.GetJunitReportPath(currentFile)

	RegisterFailHandler(Fail)
	RunSpecs(t, "GPU", Label(tsparams.Labels...), reporterConfig)
}

var _ = Describe("GPU", Ordered, Label(tsparams.LabelSuite), func() {
	BeforeAll(func() {
		Expect(nvidiaGPUConfig).ToNot(BeNil(), "Failed to initialize NvidiaGPUConfig")

		var err error
		nfdConfig, err = internalNFD.NewNFDConfig()
		Expect(err).ToNot(HaveOccurred(), "Failed to load NFD configuration: %v", err)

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
		verifyNFDOperatorInstallation()
		verifyNVIDIAPCIDevice()
		prepareGPUOperator()
	})

	clusterPolicyFlow()
	gpuClusterFlow()
})

var _ = JustAfterEach(func() {
	specReport := CurrentSpecReport()
	reporter.ReportIfFailed(
		specReport, currentFile, tsparams.ReporterNamespacesToDump, tsparams.ReporterCRDsToDump, clients.SetScheme)
})

var _ = AfterSuite(func() {
	scriptPath := os.Getenv("PATH_TO_MUST_GATHER_SCRIPT")
	if scriptPath != "" {
		artifactDir := inittools.GeneralConfig.GetReportPath("gpu-operator-tests-must-gather")
		if err := reporter.RunMustGather(artifactDir, scriptPath, 5*time.Minute); err != nil {
			glog.Errorf("Failed to collect must-gather: %v", err)
		}
	}
})
