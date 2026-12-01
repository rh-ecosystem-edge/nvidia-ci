package preflight

import (
	"context"
	"strings"
	"time"

	"github.com/golang/glog"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/inittools"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/tsparams"
	_ "github.com/rh-ecosystem-edge/nvidia-ci/pkg/clients"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/cnv"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/namespace"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/nfd"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/nodes"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/nvidiagpu"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/olm"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	// NFD cpuid labels reporting hardware virtualization support (Intel VMX / AMD SVM).
	intelVirtLabel = "feature.node.kubernetes.io/cpu-cpuid.VMX"
	amdVirtLabel   = "feature.node.kubernetes.io/cpu-cpuid.SVM"
)

// cloudProviderPrefixes are providerID prefixes that identify non-bare-metal nodes:
// GPU passthrough requires a bare-metal worker.
var cloudProviderPrefixes = []string{"aws://", "gce://", "azure://", "vsphere://"}

var _ = Describe("Preflight", Ordered, Label(tsparams.PreflightLabelSuite), func() {

	Context("EnvironmentPrerequisites", func() {

		// This It verifies the environment assumptions of the CNV/GPU-passthrough
		// validation campaign: a ready cluster in a supported topology (single node
		// or 3 control-plane masters), at least one bare-metal GPU worker node that
		// supports passthrough (IOMMU active, /dev/kvm present, hardware
		// virtualization CPU flags), reachable operator catalogs and available
		// storage. Each check is reported separately, with the reason for failure,
		// so the environment gap is explicit instead of surfacing later as an
		// unrelated testcase failure.
		It("Verify environment prerequisites for CNV GPU-passthrough validation", Label("nvidia-ci:preflight"), func() {

			By("Cluster version reports Available")
			clusterVersion, err := inittools.APIClient.ClusterVersions().Get(
				context.TODO(), "version", metav1.GetOptions{})
			Expect(err).ToNot(HaveOccurred(), "cannot read clusterversion: %v", err)

			clusterAvailable := ""
			for _, condition := range clusterVersion.Status.Conditions {
				if condition.Type == "Available" {
					clusterAvailable = string(condition.Status)
				}
			}
			glog.V(cnv.LogLevel).Infof("clusterversion Available=%s, desired version %s",
				clusterAvailable, clusterVersion.Status.Desired.Version)
			Expect(clusterAvailable).To(Equal("True"),
				"clusterversion is not Available (status: %s) - cluster is not ready", clusterAvailable)

			By("Topology: single-node (SNO) or 3 control-plane masters")
			controlPlaneNodes, err := nodes.List(inittools.APIClient,
				metav1.ListOptions{LabelSelector: "node-role.kubernetes.io/control-plane="})
			Expect(err).ToNot(HaveOccurred(), "cannot list control-plane nodes: %v", err)

			glog.V(cnv.LogLevel).Infof("found %d control-plane node(s)", len(controlPlaneNodes))
			Expect(len(controlPlaneNodes)).To(BeElementOf(1, 3),
				"unsupported topology: %d control-plane nodes (expected 1 for single-node or 3 for HA)",
				len(controlPlaneNodes))
			if len(controlPlaneNodes) == 1 {
				glog.V(cnv.LogLevel).Info("topology: single-node (SNO)")
			} else {
				glog.V(cnv.LogLevel).Info("topology: 3 control-plane masters")
			}

			By("At least one node carries the worker role")
			workerNodes, err := nodes.List(inittools.APIClient,
				metav1.ListOptions{LabelSelector: "node-role.kubernetes.io/worker="})
			Expect(err).ToNot(HaveOccurred(), "cannot list worker nodes: %v", err)

			glog.V(cnv.LogLevel).Infof("found %d worker-role node(s)", len(workerNodes))
			Expect(len(workerNodes)).To(BeNumerically(">=", 1),
				"no node carries the worker role - GPU workloads cannot be scheduled")

			By("Wait for at least one GPU-enabled worker node (NFD pci-10de label)")
			gpuWorkerSelector := strings.Join([]string{
				"node-role.kubernetes.io/worker=",
				nvidiagpu.NvidiaGPULabel,
			}, ",")

			var gpuWorkerNodes []*nodes.Builder

			for elapsed := 0; elapsed <= int(cnv.GPUWorkerNodeTimeout); elapsed += int(cnv.GPUWorkerNodeCheckInterval) {
				gpuWorkerNodes, err = nodes.List(inittools.APIClient,
					metav1.ListOptions{LabelSelector: gpuWorkerSelector})
				Expect(err).ToNot(HaveOccurred(), "cannot list GPU worker nodes: %v", err)

				if len(gpuWorkerNodes) >= 1 {
					break
				}

				time.Sleep(cnv.GPUWorkerNodeCheckInterval)
			}

			glog.V(cnv.LogLevel).Infof("found %d GPU-enabled worker node(s)", len(gpuWorkerNodes))
			Expect(len(gpuWorkerNodes)).To(BeNumerically(">=", 1),
				"no worker node carries the NFD GPU label '%s' after waiting %s - "+
					"the cluster does not meet the readiness assumption of at least one GPU worker",
				nvidiagpu.NvidiaGPULabel, cnv.GPUWorkerNodeTimeout)

			By("GPU worker nodes are bare metal (no cloud providerID)")
			for _, gpuWorker := range gpuWorkerNodes {
				providerID := gpuWorker.Object.Spec.ProviderID
				isCloud := false

				for _, prefix := range cloudProviderPrefixes {
					if strings.HasPrefix(providerID, prefix) {
						isCloud = true
					}
				}

				glog.V(cnv.LogLevel).Infof("GPU worker %s providerID: '%s'",
					gpuWorker.Object.Name, providerID)
				Expect(isCloud).To(BeFalse(),
					"GPU worker %s has cloud providerID '%s' - GPU passthrough requires a bare-metal worker",
					gpuWorker.Object.Name, providerID)
			}

			By("GPU worker CPU supports hardware virtualization (NFD cpuid VMX/SVM)")
			for _, gpuWorker := range gpuWorkerNodes {
				nodeLabels := gpuWorker.Object.Labels
				hasVirtFlag := nodeLabels[intelVirtLabel] == "true" || nodeLabels[amdVirtLabel] == "true"

				glog.V(cnv.LogLevel).Infof("GPU worker %s: %s=%s, %s=%s",
					gpuWorker.Object.Name, intelVirtLabel, nodeLabels[intelVirtLabel],
					amdVirtLabel, nodeLabels[amdVirtLabel])
				Expect(hasVirtFlag).To(BeTrue(),
					"GPU worker %s reports no hardware virtualization CPU flag (%s or %s) - "+
						"virtual machines cannot run on it",
					gpuWorker.Object.Name, intelVirtLabel, amdVirtLabel)
			}

			By("GPU worker supports passthrough on the host (IOMMU active, /dev/kvm present)")
			preflightNs := namespace.NewBuilder(inittools.APIClient, cnv.PreflightNamespace)
			if !preflightNs.Exists() {
				createdNs, err := preflightNs.Create()
				Expect(err).ToNot(HaveOccurred(), "cannot create preflight namespace: %v", err)

				_, err = createdNs.WithMultipleLabels(map[string]string{
					"pod-security.kubernetes.io/enforce": "privileged",
				}).Update()
				Expect(err).ToNot(HaveOccurred(), "cannot label preflight namespace: %v", err)
			}

			defer func() {
				defer GinkgoRecover()
				err := preflightNs.Delete()
				Expect(err).ToNot(HaveOccurred(), "cannot delete preflight namespace: %v", err)
			}()

			for _, gpuWorker := range gpuWorkerNodes {
				hostInfo, err := cnv.CheckHostPassthroughSupport(inittools.APIClient,
					gpuWorker.Object.Name, cnv.PreflightNamespace, cnv.HostCheckTimeout)
				Expect(err).ToNot(HaveOccurred(), "host check failed on %s: %v",
					gpuWorker.Object.Name, err)

				glog.V(cnv.LogLevel).Infof("GPU worker %s host check: IOMMU groups=%d, /dev/kvm=%v, cmdline='%s'",
					hostInfo.NodeName, hostInfo.IOMMUGroups, hostInfo.HasKVM, hostInfo.KernelCmdline)

				Expect(hostInfo.IOMMUGroups).To(BeNumerically(">", 0),
					"GPU worker %s has no active IOMMU groups - enable VT-d/AMD-Vi "+
						"(e.g. intel_iommu=on kernel argument) for GPU passthrough",
					gpuWorker.Object.Name)
				Expect(hostInfo.HasKVM).To(BeTrue(),
					"GPU worker %s has no /dev/kvm - virtual machines cannot run on it",
					gpuWorker.Object.Name)
			}

			By("Operator catalogs are reachable (NFD, CNV, GPU Operator packages)")
			requiredPackages := []struct {
				name    string
				catalog string
			}{
				{nfd.Package, "redhat-operators"},
				{cnv.Package, "redhat-operators"},
				{nvidiagpu.Package, "certified-operators"},
			}

			for _, required := range requiredPackages {
				_, err := olm.PullPackageManifestByCatalog(inittools.APIClient, required.name,
					"openshift-marketplace", required.catalog)
				glog.V(cnv.LogLevel).Infof("package %s in catalog %s: found=%v",
					required.name, required.catalog, err == nil)
				Expect(err).ToNot(HaveOccurred(),
					"package %s not found in catalog %s - catalogs unreachable or package missing",
					required.name, required.catalog)
			}

			By("Storage is available for virtual machine disks")
			storageClasses, err := cnv.ListStorageClassNames(inittools.APIClient)
			Expect(err).ToNot(HaveOccurred(), "cannot list storageclasses: %v", err)

			glog.V(cnv.LogLevel).Infof("storageclasses on cluster: %v", storageClasses)
			Expect(len(storageClasses)).To(BeNumerically(">=", 1),
				"no storageclasses on the cluster - virtual machine disks cannot be provisioned")

			if !containsString(storageClasses, "hostpath-cnv") {
				glog.V(cnv.LogLevel).Info("note: 'hostpath-cnv' (HostPath Provisioner) storage class " +
					"not found - configure VM storage before the passthrough testcases (see generic plan phase 1.4)")
			}

			glog.V(cnv.LogLevel).Info("environment preflight checks passed")
		})
	})
})

// containsString reports whether the slice contains the given string.
func containsString(items []string, item string) bool {
	for _, candidate := range items {
		if candidate == item {
			return true
		}
	}

	return false
}
