package vmgpuburn

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/golang/glog"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/dra"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/draconsts"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/gpuparams"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/inittools"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/cnv"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/vm"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

const (
	// draVMLabelSuite labels the DRA variant of the in-guest gpuburn spec.
	// It is separate from VMGPUBurnLabelSuite so the two variants can be
	// selected individually: they are mutually exclusive cluster modes
	// (device-plugin/sandbox vs native DRA) and each deployment flips the
	// cluster between them.
	draVMLabelSuite = "vmgpuburn-dra"

	// draClaimTemplateName is the ResourceClaimTemplate requesting one GPU.
	draClaimTemplateName = "gpuburn-dra-gpu-claim"

	// draClaimRef is the local alias of the claim inside the VMI spec.
	draClaimRef = "gpuclaim"
)

// deviceClassGVR identifies the resource.k8s.io/v1 deviceclasses resource.
var deviceClassGVR = schema.GroupVersionResource{
	Group:    "resource.k8s.io",
	Version:  "v1",
	Resource: "deviceclasses",
}

// resourceSliceGVR identifies the resource.k8s.io/v1 resourceslices resource.
var resourceSliceGVR = schema.GroupVersionResource{
	Group:    "resource.k8s.io",
	Version:  "v1",
	Resource: "resourceslices",
}

// draVMParams are the resource names of the DRA gpuburn spec.
var draVMParams = vmTestParams{
	Namespace:   "vm-gpuburn-dra-test",
	VMName:      "gpuburn-dra-vm",
	ServiceName: "vm-gpuburn-dra-ssh",
	CloneDVName: "gpuburn-dra-vm-root",
}

// vmDeviceClassExists reports whether the given DRA DeviceClass (e.g.
// vfio.gpu.nvidia.com) is published on the cluster.
func vmDeviceClassExists(className string) bool {
	_, err := inittools.APIClient.Resource(deviceClassGVR).
		Get(context.Background(), className, metav1.GetOptions{})
	return err == nil
}

// countVfioDevices returns how many type=vfio devices the gpu.nvidia.com
// driver currently advertises across all ResourceSlices. Such devices only
// exist once the DRA driver runs with the PassthroughSupport feature gate.
func countVfioDevices() int {
	slices, err := inittools.APIClient.Resource(resourceSliceGVR).
		List(context.Background(), metav1.ListOptions{})
	if err != nil {
		return 0
	}

	count := 0
	for i := range slices.Items {
		devices, found, _ := unstructured.NestedSlice(slices.Items[i].Object,
			"spec", "devices")
		if !found {
			continue
		}
		for _, d := range devices {
			device, ok := d.(map[string]interface{})
			if !ok {
				continue
			}
			attributes, ok := device["attributes"].(map[string]interface{})
			if !ok {
				continue
			}
			for _, key := range []string{"type", "gpu.nvidia.com/type"} {
				if attr, ok := attributes[key].(map[string]interface{}); ok {
					if s, _ := attr["string"].(string); s == "vfio" {
						count++
						break
					}
				}
			}
		}
	}

	return count
}

var _ = Describe("VM GPUBurn via DRA", Ordered, Label(draVMLabelSuite), func() {

	var vmBuilder *vm.Builder
	var sshPort int
	var nodeIP string
	var dataVolumeName string

	BeforeAll(func() {
		By("Verifying CNV is installed")
		cnvServed, err := cnv.IsCNVAPIServed(inittools.APIClient)
		Expect(err).ToNot(HaveOccurred(), "error checking CNV API: %v", err)
		Expect(cnvServed).To(BeTrue(), "CNV must be installed for VM tests")

		By("Verifying at least one GPU node exists")
		gpuNodes, err := checkNodeWithGPULabel()
		Expect(err).ToNot(HaveOccurred(), "error listing GPU nodes: %v", err)
		Expect(gpuNodes).To(BeTrue(), "no GPU-labeled nodes found - run NFD installation first")

		By("Enabling the KubeVirt DRA feature gates (GPUsWithDRA, HostDevicesWithDRA)")
		err = cnv.EnsureKubevirtDRAFeatureGates(inittools.APIClient, glog.Level(gpuparams.GpuLogLevel))
		Expect(err).ToNot(HaveOccurred(), "error enabling KubeVirt DRA feature gates: %v", err)

		By("Deploying the native DRA driver (NVIDIADriver/GPUCluster) with VFIO passthrough support")
		nativeResult, err := dra.DeployNativeDRADriver(inittools.APIClient, glog.Level(gpuparams.GpuLogLevel),
			dra.WithPassthroughSupport())
		Expect(err).ToNot(HaveOccurred(), "failed to deploy native DRA driver: %v", err)

		DeferCleanup(func() error {
			By("Cleaning up the native DRA driver (restores the ClusterPolicy)")
			return dra.CleanupNativeDRADriver(inittools.APIClient, nativeResult, dra.NativeDRAReadinessTimeout)
		})

		By("Verifying the vfio GPU DeviceClass is published")
		Eventually(vmDeviceClassExists).
			WithArguments(draconsts.VFIODeviceClassName).
			WithTimeout(5*60*time.Second).WithPolling(15*time.Second).
			Should(BeTrue(), "vfio.gpu.nvidia.com DeviceClass was not published by the DRA driver")

		By("Verifying VFIO passthrough devices are advertised in the ResourceSlices")
		// With PassthroughSupport the driver only re-discovers devices when the
		// kubelet plugin restarts, which the operator performs after the
		// featureGates change - hence the generous timeout here.
		Eventually(countVfioDevices).
			WithTimeout(10*time.Minute).WithPolling(20*time.Second).
			Should(BeNumerically(">=", 1),
				"no type=vfio devices were advertised - claims on the "+
					draconsts.VFIODeviceClassName+" DeviceClass cannot allocate")

		By("Determining the DataVolume for the guest image")
		goldenDataVolumeName := os.Getenv("VMGPUBURN_DATAVOLUME")
		if goldenDataVolumeName == "" {
			goldenDataVolumeName = "a2-guest" // default from the PoC
		}
		sourceNamespace := os.Getenv("VMGPUBURN_SOURCE_NAMESPACE")
		if sourceNamespace == "" {
			sourceNamespace = "virtual-machines"
		}
		glog.V(gpuparams.GpuLogLevel).Infof("Using DataVolume: %s/%s", sourceNamespace, goldenDataVolumeName)

		By("Determining the SSH public key")
		sshPublicKey := os.Getenv("VMGPUBURN_SSH_PUBLIC_KEY")
		if sshPublicKey == "" {
			keyData, err := os.ReadFile(os.Getenv("HOME") + "/.ssh/id_rsa.pub")
			if err != nil {
				Fail(fmt.Sprintf("cannot read SSH public key: %v (set VMGPUBURN_SSH_PUBLIC_KEY or create ~/.ssh/id_rsa.pub)", err))
			}
			sshPublicKey = strings.TrimSpace(string(keyData))
		}

		By("Creating the test namespace")
		err = createTestNamespaceFor(draVMParams)
		Expect(err).ToNot(HaveOccurred(), "error creating test namespace: %v", err)

		By("Cloning the guest image DataVolume into the test namespace")
		dataVolumeName, err = cloneGuestDataVolumeFor(draVMParams, goldenDataVolumeName, sourceNamespace)
		Expect(err).ToNot(HaveOccurred(), "error cloning guest DataVolume: %v", err)

		By("Creating the ResourceClaimTemplate for one VFIO GPU")
		rct := vm.NewGPUDRAResourceClaimTemplate(inittools.APIClient,
			draClaimTemplateName, draVMParams.Namespace, draconsts.VFIODeviceClassName, 1).
			WithVfioAPIDevice()
		_, err = rct.Create()
		Expect(err).ToNot(HaveOccurred(), "error creating ResourceClaimTemplate: %v", err)

		By("Creating the VM with a DRA-allocated GPU and driver installation")
		vmBuilder = vm.NewBuilder(inittools.APIClient, draVMParams.VMName, draVMParams.Namespace).
			WithDRAGPU(draClaimRef, rct.RequestName(), draClaimTemplateName).
			WithSSHKey(sshPublicKey).
			WithRootDiskPVC(dataVolumeName).
			WithMemory("8Gi").
			WithCores(4).
			WithCloudInitRuncmd(buildDriverInstallScript())

		created, err := vmBuilder.Create()
		Expect(err).ToNot(HaveOccurred(), "error creating VM: %v", err)
		Expect(created.Object).ToNot(BeNil(), "created VM object is nil")

		By("Waiting for the VM to be Running and Ready (DRA allocation + clone population + boot)")
		err = vm.WaitUntilVMIRunning(inittools.APIClient, draVMParams.VMName, draVMParams.Namespace,
			vm.VMIRunningInterval, vmCloneRunningTimeout)
		Expect(err).ToNot(HaveOccurred(), "VM did not become Running: %v", err)

		By("Creating a NodePort service for SSH access")
		sshPort, err = createSSHNodePortFor(draVMParams)
		Expect(err).ToNot(HaveOccurred(), "error creating SSH NodePort: %v", err)

		By("Determining the node IP for SSH access")
		nodeIP = getNodeIP()
		Expect(nodeIP).ToNot(BeEmpty(), "could not determine node IP")

		glog.V(gpuparams.GpuLogLevel).Infof("VM is running. SSH: port %d on %s", sshPort, nodeIP)
	})

	AfterAll(func() {
		By("Cleaning up the VM")
		if vmBuilder != nil {
			err := vmBuilder.Delete()
			Expect(err).ToNot(HaveOccurred(), "error deleting VM: %v", err)
		}

		By("Cleaning up the ResourceClaimTemplate")
		rct := vm.NewGPUDRAResourceClaimTemplate(inittools.APIClient,
			draClaimTemplateName, draVMParams.Namespace, draconsts.VFIODeviceClassName, 1)
		_ = rct.Delete()

		By("Cleaning up the clone DataVolume")
		cleanupCloneDataVolumeFor(draVMParams)

		By("Cleaning up the SSH service")
		deleteSSHNodePortFor(draVMParams)

		By("Cleaning up the test namespace")
		deleteTestNamespaceFor(draVMParams)
	})

	It("Should run gpu_burn inside the VM against a DRA-allocated GPU", Label("nvidia-ci:vm-gpuburn-dra"), func() {
		By("Waiting for SSH to become available")
		sshReady := waitForSSH(nodeIP, sshPort)
		Expect(sshReady).To(BeTrue(), "SSH did not become available within timeout")

		By("Waiting for NVIDIA driver to be installed (cloud-init runcmd)")
		driverReady := waitForNvidiaSMI(nodeIP, sshPort)
		if !driverReady {
			gatherGuestDiagnostics(nodeIP, sshPort)
		}
		Expect(driverReady).To(BeTrue(), "NVIDIA driver did not become available within timeout - check cloud-init logs in the guest")

		By("Verifying the DRA-allocated GPU is visible inside the guest")
		lspci, err := runInGuest(nodeIP, sshPort, "lspci -nnk | grep -A2 -i nvidia | head -6", 30*time.Second)
		Expect(err).ToNot(HaveOccurred(), "failed to list PCI devices in guest: %v", err)
		Expect(lspci).To(ContainSubstring("NVIDIA"), "no NVIDIA PCI device visible in the guest:\n%s", lspci)

		By("Copying gpu_burn and compare.ptx into the guest")
		err = copyGPUBurnToGuest(nodeIP, sshPort)
		Expect(err).ToNot(HaveOccurred(), "failed to copy gpu_burn to guest: %v", err)

		By("Running gpu_burn inside the guest VM")
		output, err := runInGuest(nodeIP, sshPort, gpuBurnCommand, gpuBurnTimeout)
		Expect(err).ToNot(HaveOccurred(), "gpu_burn execution failed: %v", err)

		By("Verifying gpu_burn results")
		glog.V(gpuparams.GpuLogLevel).Infof("gpu_burn output:\n%s", output)

		Expect(strings.Contains(output, "OK")).To(BeTrue(),
			"gpu_burn did not report OK - output:\n%s", output)
		Expect(strings.Contains(output, "FAILED")).To(BeFalse(),
			"gpu_burn reported FAILED - output:\n%s", output)
		Expect(strings.Contains(output, "errors: 0")).To(BeTrue(),
			"gpu_burn reported non-zero errors - output:\n%s", output)
	})
})
