package vmgpuburn

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/golang/glog"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/cnv"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/gpuparams"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/inittools"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/tsparams"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/nodes"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/nvidiagpu"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/vm"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

const (
	// vmNamespace is the namespace where the test VM is created.
	vmNamespace = "vm-gpuburn-test"

	// sshNodePortServiceName is the name of the NodePort service for SSH.
	sshNodePortServiceName = "vm-gpuburn-ssh"

	// gpuBurnCommand is the command executed in the guest to run the burn.
	gpuBurnCommand = "/usr/local/bin/gpu_burn 60"

	// gpuBurnTimeout bounds the wait for the burn to complete in the guest.
	gpuBurnTimeout = 3 * time.Minute

	// sshConnectTimeout is per-connection timeout for SSH attempts.
	sshConnectTimeout = 10 * time.Second
)

var (
	// serviceGVR identifies the core/v1 services resource.
	serviceGVR = schema.GroupVersionResource{
		Group:    "",
		Version:  "v1",
		Resource: "services",
	}

	// nsGVR identifies the core/v1 namespaces resource.
	nsGVR = schema.GroupVersionResource{
		Group:    "",
		Version:  "v1",
		Resource: "namespaces",
	}
)

var _ = Describe("VM GPUBurn", Ordered, Label(tsparams.VMGPUBurnLabelSuite), func() {

	var vmBuilder *vm.Builder
	var sshPort int
	var nodeIP string

	BeforeAll(func() {
		By("Verifying CNV is installed")
		cnvServed, err := cnv.IsCNVAPIServed(inittools.APIClient)
		Expect(err).ToNot(HaveOccurred(), "error checking CNV API: %v", err)
		Expect(cnvServed).To(BeTrue(), "CNV must be installed for VM tests")

		By("Verifying at least one GPU node exists")
		gpuNodes, err := checkNodeWithGPULabel()
		Expect(err).ToNot(HaveOccurred(), "error listing GPU nodes: %v", err)
		Expect(gpuNodes).To(BeTrue(), "no GPU-labeled nodes found - run NFD installation first")

		By("Determining the GPU resource name from the node")
		gpuResourceName := getGPUResourceName()
		Expect(gpuResourceName).ToNot(BeEmpty(),
			"no nvidia.com GPU resource found on any node - sandbox device plugin may not be running")

		By("Determining the DataVolume for the guest image")
		dataVolumeName := os.Getenv("VMGPUBURN_DATAVOLUME")
		if dataVolumeName == "" {
			dataVolumeName = "a2-guest" // default from the PoC
		}
		glog.V(gpuparams.GpuLogLevel).Infof("Using DataVolume: %s", dataVolumeName)

		By("Determining the SSH public key")
		sshPublicKey := os.Getenv("VMGPUBURN_SSH_PUBLIC_KEY")
		if sshPublicKey == "" {
			// Read from the default key file
			keyData, err := os.ReadFile(os.Getenv("HOME") + "/.ssh/id_rsa.pub")
			if err != nil {
				Fail(fmt.Sprintf("cannot read SSH public key: %v (set VMGPUBURN_SSH_PUBLIC_KEY or create ~/.ssh/id_rsa.pub)", err))
			}
			sshPublicKey = strings.TrimSpace(string(keyData))
		}

		By("Creating the VM with GPU passthrough")
		vmBuilder = vm.NewBuilder(inittools.APIClient, "gpuburn-vm", vmNamespace).
			WithGPUs(vm.GPUSpec{
				DeviceName: gpuResourceName,
				Count:      1,
			}).
			WithSSHKey(sshPublicKey).
			WithRootDiskPVC(dataVolumeName).
			WithMemory("8Gi").
			WithCores(4)

		created, err := vmBuilder.Create()
		Expect(err).ToNot(HaveOccurred(), "error creating VM: %v", err)
		Expect(created.Object).ToNot(BeNil(), "created VM object is nil")

		By("Waiting for the VM to be Running and Ready")
		err = vm.WaitUntilVMIRunning(inittools.APIClient, "gpuburn-vm", vmNamespace,
			vm.VMIRunningInterval, vm.VMIRunningTimeout)
		Expect(err).ToNot(HaveOccurred(), "VM did not become Running: %v", err)

		By("Creating a NodePort service for SSH access")
		sshPort, err = createSSHNodePort()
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

		By("Cleaning up the SSH service")
		deleteSSHNodePort()

		By("Cleaning up the test namespace")
		deleteTestNamespace()
	})

	It("Should run gpu_burn inside the VM and verify GPUs are functional", Label("nvidia-ci:vm-gpuburn"), func() {
		By("Waiting for SSH to become available")
		sshReady := waitForSSH(nodeIP, sshPort)
		Expect(sshReady).To(BeTrue(), "SSH did not become available within timeout")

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

		glog.V(gpuparams.GpuLogLevel).Info("gpu_burn in-guest PASSED")
	})
})

// getGPUResourceName scans the GPU node's allocatable resources for an
// nvidia.com/ resource that is not "nvidia.com/gpu" (which is the legacy
// device-plugin resource). The sandbox device plugin registers the full PCI
// product string (e.g. "nvidia.com/GA107GL_A2___A16").
func getGPUResourceName() string {
	nodes, err := nodes.List(inittools.APIClient, metav1.ListOptions{})
	if err != nil {
		return ""
	}

	for _, node := range nodes {
		for resourceName, quantity := range node.Object.Status.Allocatable {
			name := string(resourceName)
			if strings.HasPrefix(name, "nvidia.com/") &&
				name != "nvidia.com/gpu" &&
				quantity.Value() > 0 {
				return name
			}
		}
	}

	return ""
}

// checkNodeWithGPULabel returns true if at least one node has the NFD
// GPU label.
func checkNodeWithGPULabel() (bool, error) {
	nodeList, err := nodes.List(inittools.APIClient, metav1.ListOptions{
		LabelSelector: nvidiagpu.NvidiaGPULabel,
	})
	if err != nil {
		return false, err
	}
	return len(nodeList) > 0, nil
}

// createSSHNodePort creates a NodePort service for SSH access to the test VM
// and returns the assigned NodePort.
func createSSHNodePort() (int, error) {
	svc := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": "v1",
			"kind":       "Service",
			"metadata": map[string]interface{}{
				"name":      sshNodePortServiceName,
				"namespace": vmNamespace,
			},
			"spec": map[string]interface{}{
				"type": "NodePort",
				"selector": map[string]interface{}{
					"kubevirt.io/domain": "gpuburn-vm",
				},
				"ports": []interface{}{
					map[string]interface{}{
						"port":       int64(22),
						"targetPort": int64(22),
						"protocol":   "TCP",
					},
				},
			},
		},
	}

	created, err := inittools.APIClient.Resource(serviceGVR).Namespace(vmNamespace).
		Create(context.TODO(), svc, metav1.CreateOptions{})
	if err != nil {
		return 0, fmt.Errorf("failed to create SSH NodePort service: %w", err)
	}

	// Extract the assigned NodePort
	ports, found, _ := unstructured.NestedSlice(created.Object, "spec", "ports")
	if !found || len(ports) == 0 {
		return 0, fmt.Errorf("SSH service has no ports")
	}

	port, ok := ports[0].(map[string]interface{})
	if !ok {
		return 0, fmt.Errorf("unexpected port structure")
	}

	nodePort, ok := port["nodePort"].(int64)
	if !ok {
		return 0, fmt.Errorf("no nodePort assigned")
	}

	return int(nodePort), nil
}

// deleteSSHNodePort removes the SSH NodePort service.
func deleteSSHNodePort() {
	_ = inittools.APIClient.Resource(serviceGVR).Namespace(vmNamespace).
		Delete(context.TODO(), sshNodePortServiceName, metav1.DeleteOptions{})
}

// deleteTestNamespace removes the test namespace.
func deleteTestNamespace() {
	_ = inittools.APIClient.Resource(nsGVR).
		Delete(context.TODO(), vmNamespace, metav1.DeleteOptions{})
}

// getNodeIP returns the internal IP of the first node.
func getNodeIP() string {
	nodeList, err := nodes.List(inittools.APIClient, metav1.ListOptions{})
	if err != nil || len(nodeList) == 0 {
		return ""
	}

	for _, addr := range nodeList[0].Object.Status.Addresses {
		if addr.Type == "InternalIP" {
			return addr.Address
		}
	}

	return ""
}

// waitForSSH polls until an SSH connection succeeds.
func waitForSSH(host string, port int) bool {
	for i := 0; i < 20; i++ {
		cmd := exec.Command("ssh",
			"-o", "StrictHostKeyChecking=no",
			"-o", "UserKnownHostsFile=/dev/null",
			"-o", "ConnectTimeout=5",
			"-o", "BatchMode=yes",
			"-p", fmt.Sprintf("%d", port),
			"cloud-user@"+host,
			"echo ok")

		if err := cmd.Run(); err == nil {
			return true
		}
		time.Sleep(10 * time.Second)
	}
	return false
}

// runInGuest executes a command in the guest VM via SSH and returns the output.
func runInGuest(host string, port int, command string, timeout time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, "ssh",
		"-o", "StrictHostKeyChecking=no",
		"-o", "UserKnownHostsFile=/dev/null",
		"-o", "ConnectTimeout=10",
		"-o", "BatchMode=yes",
		"-p", fmt.Sprintf("%d", port),
		"cloud-user@"+host,
		command)

	output, err := cmd.CombinedOutput()
	if err != nil {
		return string(output), fmt.Errorf("SSH command failed: %w (output: %s)", err, string(output))
	}

	return string(output), nil
}
