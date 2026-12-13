package nvidianetwork

import (
	"runtime"
	"testing"

	"github.com/golang/glog"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/inittools"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/operatoryaml"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/reporter"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/tsparams"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/clients"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/nfd"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/nvidiagpu"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _, currentFile, _, _ = runtime.Caller(0)

func TestNNODeploy(t *testing.T) {
	_, reporterConfig := GinkgoConfiguration()
	reporterConfig.JUnitReport = inittools.GeneralConfig.GetJunitReportPath(currentFile)

	RegisterFailHandler(Fail)
	RunSpecs(t, "NNO", Label(tsparams.NetworkLabels...), reporterConfig)
}

var _ = JustAfterEach(func() {
	if err := writeNNOTestStepResult(); err != nil {
		glog.Errorf("failed to write NNO step result artifact: %v", err)
	}
	reporter.ReportIfFailed(
		CurrentSpecReport(), currentFile, tsparams.NetworkReporterNamespacesToDump, tsparams.NetworkReporterCRDsToDump,
		clients.SetScheme)
})

var nicPolicy = operatoryaml.Object("mellanox.com", "v1alpha1", "nicclusterpolicies", "", nnoNicClusterPolicyName)

func captureNNOOperator() {
	captureNNO(nnoDeployLabel, "operator",
		operatoryaml.Object("operators.coreos.com", "v1alpha1", "subscriptions", nnoNamespace, nnoSubscriptionName),
		operatoryaml.Matching("operators.coreos.com", "v1alpha1", "clusterserviceversions", nnoNamespace, nnoPackage+"."),
		operatoryaml.Object("nfd.openshift.io", "v1", "nodefeaturediscoveries", nfd.OperatorNamespace, nfd.CRName))
}

func captureNNOState(spec, phase string, extra ...operatoryaml.Target) {
	targets := []operatoryaml.Target{
		nicPolicy,
		operatoryaml.Matching("apps", "v1", "daemonsets", nnoNamespace, "mofed-", "doca-driver", "rdma-shared"),
		operatoryaml.Matching("", "v1", "pods", nnoNamespace, "mofed-", "doca-driver", "rdma-shared"),
	}
	if withCuda == "yes" && spec != nnoDeployLabel {
		targets = append(targets, operatoryaml.Object("nvidia.com", "v1", "clusterpolicies", "", nvidiagpu.ClusterPolicyName))
		targets = append(targets, operatoryaml.DriverTargets(nvidiagpu.NvidiaGPUNamespace, nvidiagpu.DriverComponentLabelSelector)...)
	}
	captureNNO(spec, phase, append(targets, extra...)...)
}

func captureNNO(spec, phase string, targets ...operatoryaml.Target) {
	operatoryaml.Capture(inittools.APIClient.Interface, "nno", spec, phase, targets...)
}

func nnoNetwork(resource, name, namespace string) []operatoryaml.Target {
	return []operatoryaml.Target{
		operatoryaml.Object("mellanox.com", "v1alpha1", resource, "", name),
		operatoryaml.Object("k8s.cni.cncf.io", "v1", "network-attachment-definitions", namespace, name),
	}
}

func captureNNOPods(spec, namespace, serverPod, clientPod string) {
	captureNNO(spec, "workload",
		operatoryaml.Object("", "v1", "pods", namespace, serverPod),
		operatoryaml.Object("", "v1", "pods", namespace, clientPod))
}
