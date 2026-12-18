package vmgpuburn

import (
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/golang/glog"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/gpuparams"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/inittools"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/tsparams"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/cnv"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/nodes"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/nvidiagpu"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/vm"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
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
	gpuBurnCommand = "cd /tmp && ./gpu_burn 60"

	// gpuBurnTimeout bounds the wait for the burn to complete in the guest.
	gpuBurnTimeout = 3 * time.Minute

	// sshConnectTimeout is per-connection timeout for SSH attempts.
	sshConnectTimeout = 10 * time.Second

	// vmCloneRunningTimeout bounds the wait for the VM to reach Running,
	// including the DataVolume clone population (WFSC) and first boot.
	vmCloneRunningTimeout = 10 * time.Minute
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

		By("Determining the GPU resource name from the node")
		gpuResourceName := getGPUResourceName()
		Expect(gpuResourceName).ToNot(BeEmpty(),
			"no nvidia.com GPU resource found on any node - sandbox device plugin may not be running")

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
			// Read from the default key file
			keyData, err := os.ReadFile(os.Getenv("HOME") + "/.ssh/id_rsa.pub")
			if err != nil {
				Fail(fmt.Sprintf("cannot read SSH public key: %v (set VMGPUBURN_SSH_PUBLIC_KEY or create ~/.ssh/id_rsa.pub)", err))
			}
			sshPublicKey = strings.TrimSpace(string(keyData))
		}

		By("Creating the test namespace")
		err = createTestNamespaceFor(legacyVMParams)
		Expect(err).ToNot(HaveOccurred(), "error creating test namespace: %v", err)

		By("Cloning the guest image DataVolume into the test namespace")
		dataVolumeName, err = cloneGuestDataVolumeFor(legacyVMParams, goldenDataVolumeName, sourceNamespace)
		Expect(err).ToNot(HaveOccurred(), "error cloning guest DataVolume: %v", err)

		By("Creating the VM with GPU passthrough and driver installation")
		vmBuilder = vm.NewBuilder(inittools.APIClient, "gpuburn-vm", vmNamespace).
			WithGPUs(vm.GPUSpec{
				DeviceName: gpuResourceName,
				Count:      1,
			}).
			WithSSHKey(sshPublicKey).
			WithRootDiskPVC(dataVolumeName).
			WithMemory("8Gi").
			WithCores(4)

		// Add driver installation via cloud-init runcmd (the base RHEL image
		// does not have the NVIDIA driver — this installs it at first boot)
		driverInstallScript := buildDriverInstallScript()
		vmBuilder.WithCloudInitRuncmd(driverInstallScript)

		created, err := vmBuilder.Create()
		Expect(err).ToNot(HaveOccurred(), "error creating VM: %v", err)
		Expect(created.Object).ToNot(BeNil(), "created VM object is nil")

		By("Waiting for the VM to be Running and Ready")
		err = vm.WaitUntilVMIRunning(inittools.APIClient, "gpuburn-vm", vmNamespace,
			vm.VMIRunningInterval, vmCloneRunningTimeout)
		Expect(err).ToNot(HaveOccurred(), "VM did not become Running: %v", err)

		By("Creating a NodePort service for SSH access")
		sshPort, err = createSSHNodePortFor(legacyVMParams)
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

		By("Cleaning up the clone DataVolume")
		cleanupCloneDataVolumeFor(legacyVMParams)

		By("Cleaning up the SSH service")
		deleteSSHNodePortFor(legacyVMParams)

		By("Cleaning up the test namespace")
		deleteTestNamespaceFor(legacyVMParams)
	})

	It("Should run gpu_burn inside the VM and verify GPUs are functional", Label("nvidia-ci:vm-gpuburn"), func() {
		By("Waiting for SSH to become available")
		sshReady := waitForSSH(nodeIP, sshPort)
		Expect(sshReady).To(BeTrue(), "SSH did not become available within timeout")

		By("Waiting for NVIDIA driver to be installed (cloud-init runcmd)")
		driverReady := waitForNvidiaSMI(nodeIP, sshPort)
		if !driverReady {
			gatherGuestDiagnostics(nodeIP, sshPort)
		}
		Expect(driverReady).To(BeTrue(), "NVIDIA driver did not become available within timeout - check cloud-init logs in the guest")

		By("Copying gpu_burn and compare.ptx into the guest")
		err := copyGPUBurnToGuest(nodeIP, sshPort)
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

// vmTestParams names the resources a single gpuburn VM spec uses, so the
// shared helpers can serve both the device-plugin and the DRA variants.
type vmTestParams struct {
	// Namespace hosts the test VM.
	Namespace string
	// VMName is the VM object name (also its pod selector value).
	VMName string
	// ServiceName is the SSH NodePort service name.
	ServiceName string
	// CloneDVName is the DataVolume cloned from the golden guest image.
	CloneDVName string
}

// legacyVMParams are the resource names of the device-plugin gpuburn spec.
var legacyVMParams = vmTestParams{
	Namespace:   vmNamespace,
	VMName:      "gpuburn-vm",
	ServiceName: sshNodePortServiceName,
	CloneDVName: "gpuburn-vm-root",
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

// createSSHNodePortFor creates a NodePort service for SSH access to the test
// VM and returns the assigned NodePort.
func createSSHNodePortFor(p vmTestParams) (int, error) {
	svc := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": "v1",
			"kind":       "Service",
			"metadata": map[string]interface{}{
				"name":      p.ServiceName,
				"namespace": p.Namespace,
			},
			"spec": map[string]interface{}{
				"type": "NodePort",
				"selector": map[string]interface{}{
					"kubevirt.io/domain": p.VMName,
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

	created, err := inittools.APIClient.Resource(serviceGVR).Namespace(p.Namespace).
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

// deleteSSHNodePortFor removes the SSH NodePort service.
func deleteSSHNodePortFor(p vmTestParams) {
	_ = inittools.APIClient.Resource(serviceGVR).Namespace(p.Namespace).
		Delete(context.TODO(), p.ServiceName, metav1.DeleteOptions{})
}

// cloneGuestDataVolumeFor clones the golden guest-image DataVolume from
// sourceNamespace into the test namespace and returns the clone's name.
// The clone inherits the golden DataVolume's storage class and size so it
// works on any cluster where the golden image was uploaded.
func cloneGuestDataVolumeFor(p vmTestParams, goldenName, sourceNamespace string) (string, error) {
	golden, err := vm.GetDataVolume(inittools.APIClient, goldenName, sourceNamespace)
	if err != nil {
		return "", fmt.Errorf("golden DataVolume %s/%s not found (upload it first): %w",
			sourceNamespace, goldenName, err)
	}

	storageClass, _, _ := unstructured.NestedString(golden.Object,
		"spec", "pvc", "storageClassName")
	size, _, _ := unstructured.NestedString(golden.Object,
		"spec", "pvc", "resources", "requests", "storage")

	builder := vm.NewDataVolumeFromClone(inittools.APIClient, p.CloneDVName, p.Namespace,
		size, storageClass, goldenName, sourceNamespace)

	if _, err := builder.Create(); err != nil {
		return "", fmt.Errorf("failed to create clone DataVolume: %w", err)
	}

	return p.CloneDVName, nil
}

// cleanupCloneDataVolumeFor removes the cloned guest-image DataVolume (if any).
func cleanupCloneDataVolumeFor(p vmTestParams) {
	builder := vm.NewDataVolumeFromClone(inittools.APIClient, p.CloneDVName, p.Namespace,
		"", "", "unused", "unused")
	_ = builder.Delete()
}

// createTestNamespaceFor creates the test namespace (idempotent) and labels it
// privileged so the VM pod can run.
func createTestNamespaceFor(p vmTestParams) error {
	ns := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": "v1",
			"kind":       "Namespace",
			"metadata": map[string]interface{}{
				"name": p.Namespace,
				"labels": map[string]interface{}{
					"pod-security.kubernetes.io/enforce": "privileged",
				},
			},
		},
	}

	_, err := inittools.APIClient.Resource(nsGVR).
		Create(context.TODO(), ns, metav1.CreateOptions{})
	if err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("failed to create namespace %s: %w", p.Namespace, err)
	}

	return nil
}

// deleteTestNamespaceFor removes the test namespace.
func deleteTestNamespaceFor(p vmTestParams) {
	_ = inittools.APIClient.Resource(nsGVR).
		Delete(context.TODO(), p.Namespace, metav1.DeleteOptions{})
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

// buildDriverInstallScript returns a single-line cloud-init runcmd entry that
// installs the NVIDIA driver in the guest VM. The shell script is base64-
// encoded so it embeds safely in the cloud-init YAML (multi-line plain
// scalars would produce invalid YAML). The script uses the repo-file approach
// with the 535 driver branch (compatible with the CS9 kernel; 620 fails to
// build there due to the dma_buf_invalidate_mappings API removal).
//
// NOTE on module_hotfixes: it must be set on the CS9 repos (so the CS9
// kernel/build packages bypass the NVIDIA module's filtering) but NOT on the
// NVIDIA repo — with hotfixes on the NVIDIA repo, dnf ignores the enabled
// nvidia-driver:535-dkms stream and installs the latest (620) open-dkms
// driver instead, which does not build on the CS9 kernel.
// It also blacklists nouveau and triggers a reboot.
func buildDriverInstallScript() string {
	script := `#!/bin/bash
# Repo files (module_hotfixes=1 is critical for modular filtering)
sudo tee /etc/yum.repos.d/cs9.repo >/dev/null <<REPOS
[cs9-base]
name=CentOS Stream 9 Base
baseurl=https://mirror.stream.centos.org/9-stream/BaseOS/x86_64/os/
enabled=1
gpgcheck=0
module_hotfixes=1

[cs9-app]
name=CentOS Stream 9 AppStream
baseurl=https://mirror.stream.centos.org/9-stream/AppStream/x86_64/os/
enabled=1
gpgcheck=0
module_hotfixes=1
REPOS

sudo tee /etc/yum.repos.d/nvidia.repo >/dev/null <<NVIDIA
[cuda-rhel9-x86_64]
name=NVIDIA CUDA RHEL9
baseurl=https://developer.download.nvidia.com/compute/cuda/repos/rhel9/x86_64/
enabled=1
gpgcheck=0
NVIDIA

# Install EPEL (for dkms)
sudo dnf install -y https://dl.fedoraproject.org/pub/epel/epel-release-latest-9.noarch.rpm >/dev/null 2>&1

# Install kernel + devel + build tools
sudo dnf install -y kernel kernel-devel gcc make dkms >/dev/null 2>&1

# Enable the 535 driver branch (compatible with the CS9 kernel)
sudo dnf module reset nvidia-driver -y >/dev/null 2>&1
sudo dnf module enable nvidia-driver:535-dkms -y >/dev/null 2>&1

# Install the driver; nvidia-driver-cuda provides nvidia-smi (the default
# module profile does NOT include it)
sudo dnf install -y nvidia-driver nvidia-driver-cuda >/dev/null 2>&1

# Install CUDA runtime libs
sudo dnf install -y cuda-libraries-12-2 cuda-cudart-12-2 libcublas-12-2 >/dev/null 2>&1

# Build the module for the newly installed kernel. dkms.service is disabled
# on this image, and the running kernel (RHEL 9.8) has no matching
# kernel-devel, so the RPM scriptlet cannot build it - build explicitly for
# the kernel that will boot after the reboot.
KVER=$(rpm -q --qf '%{EVR}.%{ARCH}\n' kernel | sort -V | tail -1)
sudo dkms autoinstall -k "$KVER" >/dev/null 2>&1

# Blacklist nouveau
echo "blacklist nouveau" | sudo tee /etc/modprobe.d/blacklist-nouveau.conf >/dev/null
echo "options nouveau modeset=0" | sudo tee -a /etc/modprobe.d/blacklist-nouveau.conf >/dev/null

# Rebuild initramfs and reboot
sudo dracut --force --kver "$KVER" >/dev/null 2>&1
sudo reboot
`
	encoded := base64.StdEncoding.EncodeToString([]byte(script))
	return fmt.Sprintf("echo %s | base64 -d | sudo bash", encoded)
}

// waitForNvidiaSMI polls until nvidia-smi is available in the guest.
// The driver installation via cloud-init takes 5-10 minutes including reboot.
func waitForNvidiaSMI(host string, port int) bool {
	// After the driver install + reboot, SSH will drop and come back.
	// Wait for SSH to be available again, then check for nvidia-smi.
	for i := 0; i < 120; i++ {
		output, err := runInGuest(host, port, "nvidia-smi", 10*time.Second)
		if err == nil && strings.Contains(output, "NVIDIA") {
			return true
		}
		time.Sleep(15 * time.Second)
	}
	return false
}

// gatherGuestDiagnostics collects cloud-init and driver state from the guest
// to diagnose driver-installation failures. Output goes to the GinkgoWriter
// so it appears in the failure report. Best-effort: failures to collect
// are ignored.
func gatherGuestDiagnostics(host string, port int) {
	commands := []string{
		"cloud-init status --long 2>&1 || true",
		"sudo tail -n 150 /var/log/cloud-init-output.log 2>&1 || true",
		"rpm -qa 2>/dev/null | grep -i nvidia | head -20 || true",
		"lsmod | grep -E 'nvidia|nouveau' || true",
		"uptime",
	}

	fmt.Fprintln(GinkgoWriter, "=== guest diagnostics after driver wait failure ===")
	for _, cmd := range commands {
		output, err := runInGuest(host, port, cmd, 30*time.Second)
		if err != nil {
			fmt.Fprintf(GinkgoWriter, "--- [%s] collection failed: %v\n", cmd, err)
			continue
		}
		fmt.Fprintf(GinkgoWriter, "--- [%s]:\n%s\n", cmd, output)
	}
	fmt.Fprintln(GinkgoWriter, "=== end guest diagnostics ===")
}

// copyGPUBurnToGuest copies the gpu_burn binary and compare.ptx from the
// test runner to the guest VM via SCP.
func copyGPUBurnToGuest(host string, port int) error {
	// Extract gpu_burn and compare.ptx from the container image
	gpuBurnPath, comparePtxPath, err := extractGPUBurnFiles()
	if err != nil {
		return fmt.Errorf("failed to extract gpu_burn files: %w", err)
	}

	// SCP both files to the guest
	scpArgs := []string{
		"-o", "StrictHostKeyChecking=no",
		"-o", "UserKnownHostsFile=/dev/null",
		"-i", os.Getenv("HOME") + "/.ssh/id_rsa",
		"-P", fmt.Sprintf("%d", port),
		gpuBurnPath, comparePtxPath,
		fmt.Sprintf("cloud-user@%s:/tmp/", host),
	}

	cmd := exec.Command("scp", scpArgs...)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("SCP failed: %w (output: %s)", err, string(output))
	}

	// Make gpu_burn executable
	_, err = runInGuest(host, port, "chmod +x /tmp/gpu_burn", 10*time.Second)
	if err != nil {
		return fmt.Errorf("failed to chmod gpu_burn: %w", err)
	}

	return nil
}

// extractGPUBurnFiles extracts the gpu_burn binary and compare.ptx from the
// container image into a temporary directory on the test runner.
func extractGPUBurnFiles() (gpuBurnPath, comparePtxPath string, err error) {
	tmpDir := "/tmp/nvidia-ci-gpuburn"
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		return "", "", fmt.Errorf("failed to create temp dir: %w", err)
	}

	gpuBurnPath = tmpDir + "/gpu_burn"
	comparePtxPath = tmpDir + "/compare.ptx"

	// Check if files already exist (from a previous run)
	if _, err := os.Stat(gpuBurnPath); err == nil {
		if _, err := os.Stat(comparePtxPath); err == nil {
			return gpuBurnPath, comparePtxPath, nil
		}
	}

	// Extract from the container image using podman
	cid, err := exec.Command("podman", "create", "--rm",
		"quay.io/wabouham/gpu_burn_amd64:ubi9").Output()
	if err != nil {
		return "", "", fmt.Errorf("failed to create container: %w", err)
	}
	containerID := strings.TrimSpace(string(cid))
	defer func() { _ = exec.Command("podman", "rm", containerID).Run() }()

	// Extract gpu_burn
	cmd := exec.Command("podman", "cp", containerID+":/app/gpu_burn", gpuBurnPath)
	if output, err := cmd.CombinedOutput(); err != nil {
		return "", "", fmt.Errorf("failed to extract gpu_burn: %w (output: %s)", err, string(output))
	}

	// Extract compare.ptx
	cmd = exec.Command("podman", "cp", containerID+":/app/compare.ptx", comparePtxPath)
	if output, err := cmd.CombinedOutput(); err != nil {
		return "", "", fmt.Errorf("failed to extract compare.ptx: %w (output: %s)", err, string(output))
	}

	return gpuBurnPath, comparePtxPath, nil
}
