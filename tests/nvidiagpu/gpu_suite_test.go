package nvidiagpu

import (
	"os"
	"runtime"
	"testing"
	"time"

	"github.com/golang/glog"

	"github.com/rh-ecosystem-edge/nvidia-ci/internal/operatoryaml"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/reporter"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/clients"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/nfd"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/nvidiagpu"

	"github.com/rh-ecosystem-edge/nvidia-ci/internal/inittools"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/tsparams"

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

var _ = JustAfterEach(func() {
	specReport := CurrentSpecReport()
	reporter.ReportIfFailed(
		specReport, currentFile, tsparams.ReporterNamespacesToDump, tsparams.ReporterCRDsToDump, clients.SetScheme)
})

var gpuPolicy = operatoryaml.Object("nvidia.com", "v1", "clusterpolicies", "", nvidiagpu.ClusterPolicyName)

func captureGPUOperator(spec string) {
	targets := append(gpuOLMTargets(), operatoryaml.Object("nfd.openshift.io", "v1", "nodefeaturediscoveries", nfd.OperatorNamespace, nfd.CRName))
	captureGPU(spec, "operator", targets...)
}

func gpuOLMTargets() []operatoryaml.Target {
	return []operatoryaml.Target{
		operatoryaml.Object("operators.coreos.com", "v1alpha1", "subscriptions", nvidiagpu.SubscriptionNamespace, nvidiagpu.SubscriptionName),
		operatoryaml.Matching("operators.coreos.com", "v1alpha1", "clusterserviceversions", nvidiagpu.NvidiaGPUNamespace, nvidiagpu.Package+"."),
	}
}

func captureGPUState(spec, phase string, extra ...operatoryaml.Target) {
	targets := append([]operatoryaml.Target{gpuPolicy}, operatoryaml.DriverTargets(nvidiagpu.NvidiaGPUNamespace, nvidiagpu.DriverComponentLabelSelector)...)
	captureGPU(spec, phase, append(targets, extra...)...)
}

func captureGPU(spec, phase string, targets ...operatoryaml.Target) {
	operatoryaml.Capture(inittools.APIClient.Interface, "gpu", spec, phase, targets...)
}

var _ = AfterSuite(func() {
	scriptPath := os.Getenv("PATH_TO_MUST_GATHER_SCRIPT")
	if scriptPath != "" {
		artifactDir := inittools.GeneralConfig.GetReportPath("gpu-operator-tests-must-gather")
		if err := reporter.RunMustGather(artifactDir, scriptPath, 5*time.Minute); err != nil {
			glog.Errorf("Failed to collect must-gather: %v", err)
		}
	}
})
