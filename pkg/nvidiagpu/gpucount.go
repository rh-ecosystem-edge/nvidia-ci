package nvidiagpu

import (
	"flag"
	"fmt"
	"strconv"
	"time"

	"github.com/golang/glog"
	. "github.com/onsi/gomega" //nolint:staticcheck
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/gpuparams"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/inittools"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/clients"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/global"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/nodes"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
)

// global.GPUCountLabelKey is the GFD node label that holds the physical GPU count.
// global.GPUProductLabelKey is the GFD node label for the GPU product name.
// MaxGPUParam is the raw --nvidia-ci.max-gpu CLI parameter value, before clamping.
var MaxGPUParam int

const defaultMaxGPU int = -1 // parameter not provided; defaults to 1 at runtime

func init() {
	flag.IntVar(&MaxGPUParam, "nvidia-ci.max-gpu", defaultMaxGPU,
		"max nvidia.com/gpu to request per gpu-burn pod (1..node GPU count); defaults to 1")
}

// GPUCountFromNode returns the number of GPUs on the first node matching nodeSelector.
// It reads the GFD label nvidia.com/gpu.count from the node description, then falls
// back to status.capacity nvidia.com/gpu.
func GPUCountFromNode(apiClient *clients.Settings, nodeSelector map[string]string) (int, error) {
	glog.V(gpuparams.Gpu10LogLevel).Infof("GPUCountFromNode")

	if apiClient == nil {
		return 0, fmt.Errorf("apiClient is nil")
	}

	if len(nodeSelector) == 0 {
		return 0, fmt.Errorf("nodeSelector is empty")
	}

	nodeBuilders, err := nodes.List(apiClient, metav1.ListOptions{LabelSelector: labels.Set(nodeSelector).String()})
	if err != nil {
		return 0, fmt.Errorf("list nodes matching %v: %w", nodeSelector, err)
	}

	if len(nodeBuilders) == 0 {
		return 0, fmt.Errorf("no nodes found matching selector %v", nodeSelector)
	}

	for _, nb := range nodeBuilders {
		count, source, err := gpuCountFromNodeObject(nb.Object)
		if err != nil {
			glog.V(gpuparams.GpuLogLevel).Infof("Node %s: %v", nb.Object.Name, err)

			continue
		}

		glog.V(gpuparams.GpuLogLevel).Infof("Node %s GPU count=%d (%s)", nb.Object.Name, count, source)

		return count, nil
	}

	return 0, fmt.Errorf("no GPU count found on nodes matching %v (looked at %s and capacity %s)",
		nodeSelector, global.GPUCountLabelKey, global.GPUCapacityKey)
}

// EffectiveGPUCount reads the physical GPU count from a worker node, clamps it
// via ClampMaxGPU, and returns the effective count for gpu-burn workloads.
func EffectiveGPUCount(workerNodeSelector map[string]string) int {
	nodeGPUCount, err := GPUCountFromNode(inittools.APIClient, workerNodeSelector)
	Expect(err).ToNot(HaveOccurred(), "error getting GPU count from GPU nodes: %v", err)

	gpuCount := ClampMaxGPU(nodeGPUCount)
	glog.V(gpuparams.GpuLogLevel).Infof("GPU count: node=%d, effective=%d", nodeGPUCount, gpuCount)

	return gpuCount
}

// ClampMaxGPU returns the effective GPU count for gpu-burn pods based on
// the --nvidia-ci.max-gpu CLI parameter and the physical GPU count on the node.
// If the parameter was not given (defaultMaxGPU), returns 1.
// Otherwise clamps the value to [1, nodeGPUCount].
func ClampMaxGPU(nodeGPUCount int) int {
	if MaxGPUParam == defaultMaxGPU {
		glog.V(gpuparams.GpuLogLevel).Infof("--nvidia-ci.max-gpu not set, defaulting to 1")

		return 1
	}

	result := MaxGPUParam
	if result < 1 {
		glog.V(gpuparams.GpuLogLevel).Infof("--nvidia-ci.max-gpu=%d below minimum, clamping to 1", result)

		result = 1
	}

	if result > nodeGPUCount {
		glog.V(gpuparams.GpuLogLevel).Infof("--nvidia-ci.max-gpu=%d exceeds node GPU count %d, clamping to %d",
			result, nodeGPUCount, nodeGPUCount)

		result = nodeGPUCount
	}

	glog.V(gpuparams.GpuLogLevel).Infof("Effective max GPU count for gpu-burn: %d (param=%d, node=%d)",
		result, MaxGPUParam, nodeGPUCount)

	return result
}

// gpuCountFromNodeObject extracts the GPU count from a single Kubernetes Node object.
// It first checks the GFD label nvidia.com/gpu.count, then falls back to status.capacity.
func gpuCountFromNodeObject(node *corev1.Node) (int, string, error) {
	if node == nil {
		return 0, "", fmt.Errorf("node is nil")
	}

	if node.Labels != nil {
		if s := node.Labels[global.GPUCountLabelKey]; s != "" {
			n, err := strconv.Atoi(s)
			if err != nil {
				return 0, "", fmt.Errorf("label %s=%q is not an integer: %w", global.GPUCountLabelKey, s, err)
			}

			if n <= 0 {
				return 0, "", fmt.Errorf("label %s=%d, expected > 0", global.GPUCountLabelKey, n)
			}

			return n, global.GPUCountLabelKey, nil
		}
	}

	qty, ok := node.Status.Capacity[corev1.ResourceName(global.GPUCapacityKey)]
	if !ok {
		return 0, "", fmt.Errorf("missing %s label and %s capacity", global.GPUCountLabelKey, global.GPUCapacityKey)
	}

	n := int(qty.Value())
	if n <= 0 {
		return 0, "", fmt.Errorf("capacity %s=%d, expected > 0", global.GPUCapacityKey, n)
	}

	return n, "status.capacity " + global.GPUCapacityKey, nil
}

// FirstGPUProductFromNodes returns the GPU product name from the first matching node
// that has the nvidia.com/gpu.product label.
func FirstGPUProductFromNodes(apiClient *clients.Settings, nodeSelector map[string]string) string {
	glog.V(gpuparams.Gpu10LogLevel).Infof("FirstGPUProductFromNodes")

	nodeBuilders, err := nodes.List(apiClient, metav1.ListOptions{LabelSelector: labels.Set(nodeSelector).String()})
	if err != nil || len(nodeBuilders) == 0 {
		return ""
	}

	for _, nb := range nodeBuilders {
		if nb.Definition.Labels == nil {
			continue
		}

		if v := nb.Definition.Labels[global.GPUProductLabelKey]; v != "" {
			return v
		}
	}

	return ""
}

// WaitForGPUProductLabel polls for the nvidia.com/gpu.product label to appear on
// nodes matching nodeSelector and returns its value. Returns an error on timeout.
func WaitForGPUProductLabel(apiClient *clients.Settings, nodeSelector map[string]string,
	poll, timeout time.Duration) (string, error) {
	glog.V(gpuparams.Gpu10LogLevel).Infof("WaitForGPUProductLabel")

	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if p := FirstGPUProductFromNodes(apiClient, nodeSelector); p != "" {
			return p, nil
		}

		time.Sleep(poll)
	}

	return "", fmt.Errorf("timeout after %v waiting for label %s on nodes matching %v",
		timeout, global.GPUProductLabelKey, nodeSelector)
}
