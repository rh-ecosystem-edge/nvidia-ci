package envprep

import (
	"context"
	"strings"
	"time"

	"github.com/golang/glog"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/deploy"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/inittools"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/tsparams"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/wait"
	_ "github.com/rh-ecosystem-edge/nvidia-ci/pkg/clients"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/cnv"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/nfd"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/nodes"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/nvidiagpu"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/olm"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/operatorconfig"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/pod"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	operatorsv1alpha1 "github.com/operator-framework/api/pkg/operators/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// gpuOperatorNamespaceLabels are applied to the GPU Operator namespace when it is
// created here, matching the labels the nvidiagpu suite applies (cluster
// monitoring, and the privileged Pod Security level required by the operator's
// operand pods).
var gpuOperatorNamespaceLabels = map[string]string{
	"openshift.io/cluster-monitoring":    "true",
	"pod-security.kubernetes.io/enforce": "privileged",
}

var _ = Describe("EnvPrep", Label(tsparams.EnvPrepLabelSuite), func() {

	Context("EnvironmentPreparation", func() {

		// This It stages the Node Feature Discovery operator, which the GPU test
		// suites rely on: it deploys NFD (or adopts an existing installation) and
		// verifies that nodes are being labeled in the vendor-only PCI format the
		// suites check for (e.g. "pci-10de.present" for an NVIDIA GPU). Installing
		// NFD ahead of the GPU worker join means the worker is labeled within
		// about a minute of becoming Ready.
		It("Install Node Feature Discovery operator", Label("nfd-install"), func() {

			By("Ensure the NFD operator and CR instance are installed")
			ocpVersion, err := inittools.GetOpenShiftVersion()
			Expect(err).ToNot(HaveOccurred(), "cannot determine OpenShift version: %v", err)

			nfdInstance := operatorconfig.NewCustomConfig()
			Expect(nfdInstance).NotTo(BeNil(), "failed to create NFD operator config")

			nfd.EnsureNFDIsInstalled(inittools.APIClient, nfdInstance, ocpVersion, glog.Level(cnv.LogLevel))

			By("Verify NFD is labeling nodes")
			nodeList, err := nodes.List(inittools.APIClient, metav1.ListOptions{})
			Expect(err).ToNot(HaveOccurred(), "cannot list nodes: %v", err)

			nfdLabelFound := false
			pciVendorLabelFound := false

			for _, node := range nodeList {
				for label := range node.Object.Labels {
					if strings.HasPrefix(label, "feature.node.kubernetes.io/") {
						nfdLabelFound = true
					}

					// Vendor-only PCI labels look like
					// "feature.node.kubernetes.io/pci-10de.present"; the
					// class_vendor form ("pci-0302_10de.present") contains an
					// underscore and does not match the GPU suites' checks.
					if strings.HasPrefix(label, "feature.node.kubernetes.io/pci-") &&
						strings.HasSuffix(label, ".present") &&
						!strings.Contains(label, "_") {
						pciVendorLabelFound = true
					}
				}
			}

			Expect(nfdLabelFound).To(BeTrue(),
				"NFD is not applying feature labels to nodes - check the nfd-worker DaemonSet")

			Expect(pciVendorLabelFound).To(BeTrue(),
				"NFD PCI labels are not in vendor-only format (expected e.g. "+
					"'feature.node.kubernetes.io/pci-10de.present', found only class_vendor labels) - "+
					"apply the NodeFeatureDiscovery CR from the CSV alm-examples "+
					"(it sets deviceLabelFields: [vendor])")
		})

		// This It stages the NVIDIA GPU Operator as an installation check only:
		// the Subscription is created (or adopted) and the CSV verified
		// Succeeded, with no ClusterPolicy - the driver DaemonSets have no GPU
		// node to schedule on until one joins the cluster. The nvidiagpu suite
		// creates the ClusterPolicy when a GPU node is present, and finds the
		// pre-installed operator ready to use.
		It("Install NVIDIA GPU Operator (installation check only)", Label("gpu-operator-install"), func() {

			By("Resolve the GPU Operator subscription channel")
			pkgManifest, err := olm.PullPackageManifestByCatalog(inittools.APIClient, nvidiagpu.Package,
				nvidiagpu.CatalogSourceNamespace, nvidiagpu.CatalogSourceDefault)
			Expect(err).ToNot(HaveOccurred(), "failed to pull GPU Operator packagemanifest: %v", err)

			channel := pkgManifest.Object.Status.DefaultChannel
			glog.V(cnv.LogLevel).Infof("GPU Operator channel resolved from packagemanifest: %s", channel)

			By("Install the GPU Operator via OLM (no ClusterPolicy)")
			result, err := deploy.InstallOperatorFromCatalog(inittools.APIClient, glog.Level(cnv.LogLevel),
				deploy.OLMInstallConfig{
					Namespace:              nvidiagpu.NvidiaGPUNamespace,
					NamespaceLabels:        gpuOperatorNamespaceLabels,
					OperatorGroupName:      nvidiagpu.OperatorGroupName,
					SubscriptionName:       nvidiagpu.SubscriptionName,
					PackageName:            nvidiagpu.Package,
					CatalogSource:          nvidiagpu.CatalogSourceDefault,
					CatalogSourceNamespace: nvidiagpu.CatalogSourceNamespace,
					Channel:                channel,
					InstallPlanApproval:    operatorsv1alpha1.Approval("Automatic"),
					DeploymentName:         nvidiagpu.OperatorDeployment,
				})
			Expect(err).ToNot(HaveOccurred(), "failed to install the GPU Operator: %v", err)

			By("Verify the CSV alm-examples are available (ClusterPolicy foundation)")
			Expect(result.AlmExamples).NotTo(BeEmpty(),
				"the installed GPU Operator CSV has no alm-examples - the nvidiagpu suite cannot "+
					"build the default ClusterPolicy from them")

			glog.V(cnv.LogLevel).Info("GPU Operator installed (installation check only - the " +
				"ClusterPolicy is created by the nvidiagpu suite once a GPU node is labeled)")
		})

		// This It enables host IOMMU (Intel VT-d / AMD-Vi) on the GPU nodes, which
		// GPU passthrough to virtual machines requires. RHCOS does not enable it by
		// default, so the step applies the intel_iommu=on iommu=pt kernel arguments
		// via a MachineConfig - which reboots the nodes of the affected machine
		// config pools. The step is safe to include in every envprep run: it is a
		// no-op when the IOMMU is already active, fails fast when a node needs it
		// but the platform exposes no ACPI DMAR table (VT-d disabled in the BIOS -
		// a kernel argument cannot fix that, and the message says so), and is
		// skipped when no GPU-labeled node exists (e.g. a cluster without GPUs,
		// where passthrough is not a concern). It relies on the NFD labels, so it
		// runs after the NFD installation step in the default chain.
		It("Enable host IOMMU for GPU passthrough", Label("iommu-enable"), func() {

			By("List GPU-enabled nodes")
			gpuNodes, err := nodes.List(inittools.APIClient, metav1.ListOptions{
				LabelSelector: nvidiagpu.NvidiaGPULabel,
			})
			Expect(err).ToNot(HaveOccurred(), "cannot list GPU-enabled nodes: %v", err)

			if len(gpuNodes) == 0 {
				Skip("no GPU-labeled nodes found - nothing to enable IOMMU on " +
					"(run the NFD installation step first; clusters without GPUs skip this)")
			}

			nodeNames := make([]string, 0, len(gpuNodes))
			for _, gpuNode := range gpuNodes {
				nodeNames = append(nodeNames, gpuNode.Object.Name)
			}

			glog.V(cnv.LogLevel).Infof("Enabling host IOMMU on GPU nodes: %v", nodeNames)

			By("Ensure the IOMMU is active on the GPU nodes (reboots them if needed)")
			err = cnv.EnsureIOMMUIsEnabled(inittools.APIClient, nodeNames, glog.Level(cnv.LogLevel))
			Expect(err).ToNot(HaveOccurred(), "failed to ensure IOMMU is active on GPU nodes %v: %v",
				nodeNames, err)
		})

		// This It switches the cluster to VM passthrough mode: the GPU
		// operator's sandboxWorkloads is enabled (binding GPUs to vfio-pci)
		// and the CNV HyperConverged CR is patched with permittedHostDevices
		// so kubevirt can consume the sandbox device-plugin resources.
		// After this step, GPUs are NOT available to container workloads —
		// they are reserved for virtual machines.
		It("Enable VM passthrough mode (GPUs reserved for VMs)", Label("vm-passthrough"), func() {

			By("Switch to VM passthrough mode (ClusterPolicy + HCO)")
			pciInfo, err := cnv.EnableVMPassthrough(inittools.APIClient, glog.Level(cnv.LogLevel))
			Expect(err).ToNot(HaveOccurred(), "failed to enable VM passthrough: %v", err)

			glog.V(cnv.LogLevel).Infof("VM passthrough active: PCI selector=%s, resource=%s",
				pciInfo.VendorDeviceID, pciInfo.ResourceName)
		})

		// This It configures node-local VM disk storage via the HostPath
		// Provisioner (cloud-backed PVCs cannot be mounted by VMs running on
		// bare-metal workers), and validates the full provisioning path with a
		// test PVC: bound, written to and read back through the volume.
		It("Configure and validate VM storage (HostPath Provisioner)", Label("vm-storage"), func() {

			By("Check that the HostPath Provisioner CRD is served")
			hppCRDServed, err := cnv.IsHostPathProvisionerCRDServed(inittools.APIClient)
			Expect(err).ToNot(HaveOccurred(), "error checking the HostPathProvisioner CRD: %v", err)

			if !hppCRDServed {
				Skip("the HostPathProvisioner CRD is not served - OpenShift Virtualization (CNV) " +
					"is not installed (the CRD comes with the CNV operator). Run the cnv suite " +
					"first, then re-run this testcase to configure and validate VM storage")
			}

			By("Ensure the HostPathProvisioner resource")
			err = cnv.EnsureHostPathProvisioner(inittools.APIClient,
				cnv.HostPathStoragePoolName, cnv.HostPathStoragePoolPath)
			Expect(err).ToNot(HaveOccurred(), "failed to ensure HostPathProvisioner: %v", err)

			By("Wait for the HostPath Provisioner CSI DaemonSet")
			err = wait.DaemonSetReady(inittools.APIClient, cnv.HostPathCSIDaemonSetName,
				cnv.OperatorNamespace, cnv.HPPDaemonSetReadyCheckInterval, cnv.HPPDaemonSetReadyTimeout)
			Expect(err).ToNot(HaveOccurred(), "HostPath Provisioner CSI DaemonSet not ready: %v", err)

			By("Ensure the hostpath-cnv StorageClass")
			err = cnv.EnsureHostPathStorageClass(inittools.APIClient,
				cnv.HostPathStorageClassName, cnv.HostPathStoragePoolName)
			Expect(err).ToNot(HaveOccurred(), "failed to ensure StorageClass %s: %v",
				cnv.HostPathStorageClassName, err)

			By("Validate PVC provisioning and the data path end to end")
			testNs, err := cnv.EnsureTestNamespace(inittools.APIClient)
			Expect(err).ToNot(HaveOccurred(), "cannot ensure test namespace: %v", err)

			defer func() {
				defer GinkgoRecover()
				err := testNs.Delete()
				Expect(err).ToNot(HaveOccurred(), "cannot delete test namespace: %v", err)
			}()

			testNamespace := testNs.Definition.Name

			storageClassName := cnv.HostPathStorageClassName

			validationPvc := &corev1.PersistentVolumeClaim{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "envprep-storage-validation",
					Namespace: testNamespace,
				},
				Spec: corev1.PersistentVolumeClaimSpec{
					AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
					StorageClassName: &storageClassName,
					Resources: corev1.VolumeResourceRequirements{
						Requests: corev1.ResourceList{
							corev1.ResourceStorage: resource.MustParse("1Gi"),
						},
					},
				},
			}

			_, err = inittools.APIClient.PersistentVolumeClaims(testNamespace).Create(
				context.TODO(), validationPvc, metav1.CreateOptions{})
			Expect(err).ToNot(HaveOccurred(), "cannot create validation PVC: %v", err)

			validationPod := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "envprep-storage-validation",
					Namespace: testNamespace,
				},
				Spec: corev1.PodSpec{
					RestartPolicy: corev1.RestartPolicyNever,
					Containers: []corev1.Container{
						{
							Name:    "storage-validation",
							Image:   "registry.access.redhat.com/ubi9/ubi:latest",
							Command: []string{"/bin/bash", "-c", "echo hpp-ok > /data/test && cat /data/test"},
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "data",
									MountPath: "/data",
								},
							},
						},
					},
					Volumes: []corev1.Volume{
						{
							Name: "data",
							VolumeSource: corev1.VolumeSource{
								PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
									ClaimName: validationPvc.Name,
								},
							},
						},
					},
				},
			}

			_, err = inittools.APIClient.Pods(testNamespace).Create(
				context.TODO(), validationPod, metav1.CreateOptions{})
			Expect(err).ToNot(HaveOccurred(), "cannot create validation pod: %v", err)

			validationPodPulled, err := pod.Pull(inittools.APIClient, validationPod.Name, testNamespace)
			Expect(err).ToNot(HaveOccurred(), "cannot pull validation pod: %v", err)

			err = validationPodPulled.WaitUntilInStatus(corev1.PodSucceeded, cnv.StorageValidationTimeout)
			Expect(err).ToNot(HaveOccurred(),
				"storage validation pod did not succeed: %v", err)

			validationLogs, err := validationPodPulled.GetLog(30*time.Second, "storage-validation")
			Expect(err).ToNot(HaveOccurred(), "cannot get validation pod logs: %v", err)

			glog.V(cnv.LogLevel).Infof("storage validation output: %s", validationLogs)
			Expect(validationLogs).To(ContainSubstring("hpp-ok"),
				"data written to the hostPath volume was not read back correctly")
		})
	})
})
