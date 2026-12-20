package cnv

import (
	"context"
	"fmt"
	"strings"
	"time"

	nvidiagpuv1 "github.com/NVIDIA/gpu-operator/api/nvidia/v1"
	"github.com/golang/glog"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/clients"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/nodes"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/nvidiagpu"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	apiwait "k8s.io/apimachinery/pkg/util/wait"
)

// VM passthrough mode switch: transitions the cluster from container GPU mode
// (ClusterPolicy with device plugin) to VM passthrough mode (sandboxWorkloads
// with vfio-pci binding), and back. This is the prerequisite for running
// virtual machines with GPU passthrough.

const (
	// VMPassthroughTimeout bounds the wait for the sandbox device plugin to
	// register GPU resources after the ClusterPolicy is patched.
	VMPassthroughTimeout = 10 * time.Minute

	// VMPassthroughInterval is the poll interval for mode-switch readiness.
	VMPassthroughInterval = 15 * time.Second
)

// GPUPCIInfo holds the PCI identity of a GPU on the node.
type GPUPCIInfo struct {
	// VendorDeviceID is the PCI vendor:device selector (e.g. "10DE:25B6").
	VendorDeviceID string
	// ResourceName is the device-plugin resource name (e.g. "nvidia.com/GA107GL_A2___A16").
	ResourceName string
}

// DetectGPUPCIInfo runs a privileged pod on a GPU node to discover the PCI
// vendor:device ID of the NVIDIA GPUs and returns it along with the expected
// sandbox device-plugin resource name.
func DetectGPUPCIInfo(apiClient *clients.Settings) (*GPUPCIInfo, error) {
	// Find a GPU node
	gpuNodes, err := nodes.List(apiClient, metav1.ListOptions{
		LabelSelector: nvidiagpu.NvidiaGPULabel,
	})
	if err != nil {
		return nil, fmt.Errorf("error listing GPU nodes: %w", err)
	}
	if len(gpuNodes) == 0 {
		return nil, fmt.Errorf("no GPU-labeled nodes found")
	}
	nodeName := gpuNodes[0].Object.Name

	// Run lspci on the node to find NVIDIA PCI device IDs
	testNs, err := EnsureTestNamespace(apiClient)
	if err != nil {
		return nil, fmt.Errorf("cannot ensure test namespace: %w", err)
	}
	defer func() { _ = testNs.Delete() }()

	hostInfo, err := CheckHostPassthroughSupport(apiClient, nodeName, CNVTestNamespace, HostCheckTimeout)
	if err != nil {
		return nil, fmt.Errorf("host check failed on %s: %w", nodeName, err)
	}

	// We need the PCI device ID, which isn't in the HostPassthroughInfo.
	// Run a separate check with lspci output.
	pciSelector, err := runLspciForNVIDIA(apiClient, nodeName, CNVTestNamespace)
	if err != nil {
		return nil, fmt.Errorf("failed to detect NVIDIA PCI ID: %w", err)
	}

	// Build the resource name from the GPU product string on the node
	resourceName := getGPUResourceNameFromNode(apiClient)
	if resourceName == "" {
		// The sandbox device plugin hasn't registered yet (expected before
		// the mode switch). Use the NFD GPU product label to predict it.
		resourceName = predictResourceNameFromNFD(apiClient, nodeName)
	}

	glog.V(LogLevel).Infof("Detected GPU PCI info: selector=%s, resource=%s (IOMMU groups: %d)",
		pciSelector, resourceName, hostInfo.IOMMUGroups)

	return &GPUPCIInfo{
		VendorDeviceID: pciSelector,
		ResourceName:   resourceName,
	}, nil
}

// EnableVMPassthrough switches the cluster to VM passthrough mode:
//  1. Patches ClusterPolicy with sandboxWorkloads (vm-passthrough, kubevirt)
//  2. Patches HCO permittedHostDevices with the GPU's PCI selector
//  3. Waits for the sandbox device plugin to register GPU resources
//
// The function is idempotent: if the cluster is already in vm-passthrough
// mode (sandbox device plugin resources are allocatable), it is a no-op.
func EnableVMPassthrough(apiClient *clients.Settings, logLevel glog.Level) (*GPUPCIInfo, error) {
	glog.V(logLevel).Info("Enabling VM passthrough mode")

	// Detect the GPU PCI info (needed for HCO permitted devices)
	pciInfo, err := DetectGPUPCIInfo(apiClient)
	if err != nil {
		return nil, fmt.Errorf("failed to detect GPU PCI info: %w", err)
	}

	// Check if already in vm-passthrough mode
	if isVMPassthroughActive(apiClient) {
		glog.V(logLevel).Info("VM passthrough mode is already active - nothing to do")
		return pciInfo, nil
	}

	// Step 1: Patch ClusterPolicy with sandboxWorkloads
	glog.V(logLevel).Infof("Patching ClusterPolicy with sandboxWorkloads (vm-passthrough)")

	if _, err := nvidiagpu.Pull(apiClient, nvidiagpu.ClusterPolicyName); err != nil {
		return nil, fmt.Errorf("ClusterPolicy not found - run the nvidiagpu suite first: %w", err)
	}

	// Set sandboxWorkloads via the typed ClusterPolicy builder
	clusterPolicy, err := nvidiagpu.Pull(apiClient, nvidiagpu.ClusterPolicyName)
	if err != nil {
		return nil, fmt.Errorf("ClusterPolicy not found: %w", err)
	}

	enabled := true
	clusterPolicy.Definition.Spec.SandboxWorkloads = nvidiagpuv1.SandboxWorkloadsSpec{
		Enabled:         &enabled,
		DefaultWorkload: "vm-passthrough",
	}

	_, err = clusterPolicy.Update(true)
	if err != nil {
		return nil, fmt.Errorf("failed to update ClusterPolicy with sandboxWorkloads: %w", err)
	}

	// Step 2: Patch HCO permittedHostDevices
	glog.V(logLevel).Infof("Patching HCO permittedHostDevices for %s", pciInfo.VendorDeviceID)

	err = patchHCOPermittedDevices(apiClient, pciInfo.VendorDeviceID, pciInfo.ResourceName)
	if err != nil {
		return nil, fmt.Errorf("failed to patch HCO permitted devices: %w", err)
	}

	// Step 3: Wait for the sandbox device plugin to register GPU resources
	glog.V(logLevel).Info("Waiting for sandbox device plugin to register GPU resources")

	err = apiwait.PollUntilContextTimeout(
		context.TODO(), VMPassthroughInterval, VMPassthroughTimeout, true,
		func(ctx context.Context) (bool, error) {
			resourceName := getGPUResourceNameFromNode(apiClient)
			if resourceName != "" && resourceName != "nvidia.com/gpu" {
				glog.V(logLevel).Infof("Sandbox device plugin registered: %s", resourceName)
				pciInfo.ResourceName = resourceName
				return true, nil
			}
			return false, nil
		})
	if err != nil {
		return nil, fmt.Errorf("sandbox device plugin did not register GPU resources within %s: %w",
			VMPassthroughTimeout, err)
	}

	glog.V(logLevel).Info("VM passthrough mode is active")
	return pciInfo, nil
}

// DisableVMPassthrough reverts the cluster to container GPU mode by removing
// the sandboxWorkloads from ClusterPolicy. The HCO permitted devices are left
// in place (they are harmless without the sandbox device plugin).
func DisableVMPassthrough(apiClient *clients.Settings, logLevel glog.Level) error {
	glog.V(logLevel).Info("Disabling VM passthrough mode")

	if _, err := nvidiagpu.Pull(apiClient, nvidiagpu.ClusterPolicyName); err != nil {
		return fmt.Errorf("ClusterPolicy not found: %w", err)
	}

	// Remove sandboxWorkloads
	clusterPolicy, err := nvidiagpu.Pull(apiClient, nvidiagpu.ClusterPolicyName)
	if err != nil {
		return fmt.Errorf("ClusterPolicy not found: %w", err)
	}

	clusterPolicy.Definition.Spec.SandboxWorkloads = nvidiagpuv1.SandboxWorkloadsSpec{}

	_, err = clusterPolicy.Update(true)
	if err != nil {
		return fmt.Errorf("failed to update ClusterPolicy: %w", err)
	}

	// Wait for the ClusterPolicy to reconcile
	return apiwait.PollUntilContextTimeout(
		context.TODO(), VMPassthroughInterval, VMPassthroughTimeout, true,
		func(ctx context.Context) (bool, error) {
			cp, err := nvidiagpu.Pull(apiClient, nvidiagpu.ClusterPolicyName)
			if err != nil {
				return false, nil
			}
			return cp.Object.Status.State == "ready", nil
		})
}

// isVMPassthroughActive returns true if the sandbox device plugin has
// registered GPU resources on any node (indicating vm-passthrough mode).
func isVMPassthroughActive(apiClient *clients.Settings) bool {
	return getGPUResourceNameFromNode(apiClient) != ""
}

// getGPUResourceNameFromNode scans all nodes' allocatable resources for an
// nvidia.com/ resource that is not "nvidia.com/gpu" (the legacy device-plugin
// resource). Returns the resource name or empty string.
func getGPUResourceNameFromNode(apiClient *clients.Settings) string {
	nodeList, err := nodes.List(apiClient, metav1.ListOptions{})
	if err != nil {
		return ""
	}

	for _, node := range nodeList {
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

// predictResourceNameFromNFD uses the NFD GPU product label to predict the
// sandbox device-plugin resource name. The label is the GPU product string
// (e.g. "NVIDIA-A2") and the resource name replaces dashes with underscores
// and prefixes with "nvidia.com/".
func predictResourceNameFromNFD(apiClient *clients.Settings, nodeName string) string {
	nodeList, err := nodes.List(apiClient, metav1.ListOptions{
		FieldSelector: "metadata.name=" + nodeName,
	})
	if err != nil || len(nodeList) == 0 {
		return ""
	}

	product, ok := nodeList[0].Object.Labels["nvidia.com/gpu.product"]
	if !ok || product == "" {
		return ""
	}

	// The resource name is nvidia.com/<PRODUCT> where PRODUCT has special
	// chars replaced by underscores. The exact mapping is determined by the
	// sandbox device plugin, but for common cases (A2, A16, H100) the
	// product string from NFD with dashes replaced by underscores is close.
	// This is a best-effort prediction for logging; the actual resource name
	// is confirmed after the device plugin registers.
	predicted := strings.ReplaceAll(product, "-", "_")
	return fmt.Sprintf("nvidia.com/%s", predicted)
}

// runLspciForNVIDIA runs a privileged pod on the node that executes lspci
// and returns the first NVIDIA PCI vendor:device selector (e.g. "10DE:25B6").
func runLspciForNVIDIA(apiClient *clients.Settings, nodeName, namespace string) (string, error) {
	checkPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			GenerateName: "cnv-pci-check-",
			Namespace:    namespace,
		},
		Spec: corev1.PodSpec{
			HostPID:       true,
			NodeName:      nodeName,
			RestartPolicy: corev1.RestartPolicyNever,
			Containers: []corev1.Container{
				{
					Name:  "pci-check",
					Image: "registry.access.redhat.com/ubi9/ubi:latest",
					Command: []string{"nsenter", "-t", "1", "-m", "--",
						"/bin/sh", "-c",
						"lspci -nn | grep -i nvidia | head -1 | grep -o '\\[10de:[0-9a-f]*\\]' | tr -d '[]' | tr 'a-f' 'A-F'"},
					SecurityContext: &corev1.SecurityContext{
						Privileged: func() *bool { b := true; return &b }(),
					},
				},
			},
		},
	}

	created, err := apiClient.Pods(namespace).Create(context.TODO(), checkPod, metav1.CreateOptions{})
	if err != nil {
		return "", fmt.Errorf("failed to create PCI check pod: %w", err)
	}

	defer func() {
		_ = apiClient.Pods(namespace).Delete(context.TODO(), created.Name, metav1.DeleteOptions{})
	}()

	// Wait for the pod to complete
	timeout := 60 * time.Second
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		pod, err := apiClient.Pods(namespace).Get(context.TODO(), created.Name, metav1.GetOptions{})
		if err != nil {
			return "", err
		}
		if pod.Status.Phase == corev1.PodSucceeded {
			logs, err := apiClient.Pods(namespace).GetLogs(created.Name, &corev1.PodLogOptions{
				Container: "pci-check",
			}).Do(context.TODO()).Raw()
			if err != nil {
				return "", fmt.Errorf("failed to get PCI check logs: %w", err)
			}
			result := strings.TrimSpace(string(logs))
			if result == "" {
				return "", fmt.Errorf("lspci found no NVIDIA devices")
			}
			return result, nil
		}
		if pod.Status.Phase == corev1.PodFailed {
			return "", fmt.Errorf("PCI check pod failed")
		}
		time.Sleep(5 * time.Second)
	}

	return "", fmt.Errorf("PCI check pod timed out")
}

// patchHCOPermittedDevices patches the HyperConverged CR with the given GPU
// PCI selector and resource name in spec.virtualization.permittedHostDevices.
func patchHCOPermittedDevices(apiClient *clients.Settings, pciSelector, resourceName string) error {
	// Get the current HCO CR
	hco, err := apiClient.Resource(hcoGVR).Namespace(OperatorNamespace).
		Get(context.TODO(), CRName, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("failed to get HyperConverged: %w", err)
	}

	// Build the new permittedHostDevices entry
	newDevice := map[string]interface{}{
		"pciDeviceSelector":        pciSelector,
		"resourceName":             resourceName,
		"externalResourceProvider": true,
	}

	// Get existing permittedHostDevices (if any)
	existingDevices, found, _ := unstructured.NestedSlice(hco.Object,
		"spec", "virtualization", "permittedHostDevices", "pciHostDevices")

	// Check if this device is already registered
	for _, d := range existingDevices {
		if dev, ok := d.(map[string]interface{}); ok {
			if selector, _ := dev["pciDeviceSelector"].(string); selector == pciSelector {
				// Already registered
				return nil
			}
		}
	}

	// Append the new device
	devices := append(existingDevices, newDevice)

	// Patch the HCO
	if !found {
		// Create the permittedHostDevices structure if it doesn't exist
		if err := unstructured.SetNestedField(hco.Object,
			map[string]interface{}{"pciHostDevices": devices},
			"spec", "virtualization", "permittedHostDevices"); err != nil {
			return fmt.Errorf("failed to set permittedHostDevices: %w", err)
		}
	} else {
		if err := unstructured.SetNestedSlice(hco.Object, devices,
			"spec", "virtualization", "permittedHostDevices", "pciHostDevices"); err != nil {
			return fmt.Errorf("failed to set pciHostDevices: %w", err)
		}
	}

	_, err = apiClient.Resource(hcoGVR).Namespace(OperatorNamespace).
		Update(context.TODO(), hco, metav1.UpdateOptions{})
	if err != nil {
		return fmt.Errorf("failed to update HyperConverged: %w", err)
	}

	return nil
}

// clusterPolicyGVR is removed - use the typed client via nvidiagpu.Pull instead
