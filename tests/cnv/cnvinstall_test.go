package cnv

import (
	"time"

	"github.com/golang/glog"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/cnvconfig"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/inittools"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/tsparams"
	_ "github.com/rh-ecosystem-edge/nvidia-ci/pkg/clients"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/cnv"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/deployment"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// cnvConfig provides access to CNV testcase configuration parameters.
var cnvConfig *cnvconfig.CNVConfig

var _ = Describe("CNV", Ordered, Label(tsparams.CNVLabelSuite), func() {

	Context("InstallOpenShiftVirtualization", Label("install-cnv"), func() {

		BeforeAll(func() {
			cnvConfig = cnvconfig.NewCNVConfig()
			Expect(cnvConfig).NotTo(BeNil(), "Failed to load CNVConfig from environment")

			glog.V(cnv.LogLevel).Infof("CNV test parameters: CleanupAfterTest=%v, SubscriptionChannel='%s'",
				cnvConfig.CleanupAfterTest, cnvConfig.SubscriptionChannel)
		})

		AfterAll(func() {
			if cnvConfig.CleanupAfterTest {
				By("Cleaning up CNV resources")
				err := cnv.CleanupCNVResources(inittools.APIClient)
				Expect(err).ToNot(HaveOccurred(), "Error cleaning up CNV resources: %v", err)
			}
		})

		// This It installs OpenShift Virtualization (CNV) on the cluster, or verifies an
		// existing installation, and reports the installation status. It covers
		// installation checks only: operator installed, CNV APIs served, HyperConverged
		// Available and component deployments ready. It deliberately does NOT claim the
		// cluster can run virtual machines - that requires workers with nested
		// virtualization or bare metal, and is validated by separate testcases.
		It("Install OpenShift Virtualization operator and report installation status", Label("nvidia-ci:cnv"), func() {

			By("Ensure the OpenShift Virtualization operator is installed")
			_, err := cnv.EnsureCNVIsInstalled(inittools.APIClient, glog.Level(cnv.LogLevel),
				cnvConfig.SubscriptionChannel)
			Expect(err).ToNot(HaveOccurred(), "Error installing OpenShift Virtualization: %v", err)

			By("Check that the CNV APIs are served")
			apisServed, err := cnv.IsCNVAPIServed(inittools.APIClient)
			Expect(err).ToNot(HaveOccurred(), "Error checking CNV API availability: %v", err)
			Expect(apisServed).To(BeTrue(), "CNV APIs (kubevirt.io/v1) are not served by the API server")

			By("Pull the HyperConverged resource and report its conditions")
			hco, err := cnv.PullHyperConverged(inittools.APIClient)
			Expect(err).ToNot(HaveOccurred(), "Error pulling HyperConverged resource: %v", err)

			conditions := hco.Conditions()
			for condType, condStatus := range conditions {
				glog.V(cnv.LogLevel).Infof("HyperConverged condition: %s=%s", condType, condStatus)
			}

			Expect(conditions).To(HaveKey("Available"), "HyperConverged has no Available condition")
			Expect(conditions["Available"]).To(Equal("True"),
				"HyperConverged Available condition is not True")
			Expect(conditions).To(HaveKey("Degraded"), "HyperConverged has no Degraded condition")
			Expect(conditions["Degraded"]).To(Equal("False"),
				"HyperConverged Degraded condition is not False")

			By("Report CNV component deployment status separately")
			for _, deploymentName := range cnv.ComponentDeployments {
				componentDeployment, err := deployment.Pull(inittools.APIClient, deploymentName,
					cnv.OperatorNamespace)
				Expect(err).ToNot(HaveOccurred(), "Error pulling CNV component deployment %s: %v",
					deploymentName, err)

				ready := componentDeployment.IsReady(2 * time.Minute)
				glog.V(cnv.LogLevel).Infof("CNV component deployment %s: ready=%v",
					deploymentName, ready)

				Expect(ready).To(BeTrue(), "CNV component deployment %s is not ready", deploymentName)
			}

			glog.V(cnv.LogLevel).Info("OpenShift Virtualization installation checks passed " +
				"(installation only - this does not validate VM execution on this cluster)")
		})
	})
})
