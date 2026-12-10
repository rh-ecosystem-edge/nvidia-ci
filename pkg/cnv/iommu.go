package cnv

import (
	"context"
	"fmt"
	"time"

	"github.com/golang/glog"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/clients"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/nodes"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	apiwait "k8s.io/apimachinery/pkg/util/wait"
)

// IOMMU enablement: GPU passthrough to virtual machines requires an active
// IOMMU (Intel VT-d / AMD-Vi) on the host. RHCOS does not enable it by default,
// so environments that validate passthrough need the intel_iommu=on (iommu=pt)
// kernel arguments applied via a MachineConfig - which restarts the node.
//
// The flow implemented here mirrors the manual procedure validated on a
// bare-metal SNO: detect inactive IOMMU on the GPU nodes, verify the platform
// exposes an ACPI DMAR table (i.e. VT-d is enabled in the BIOS - without it no
// kernel argument can help), apply a per-role MachineConfig, and wait through
// the resulting reboot until the IOMMU groups become active.

const (
	// iommuMachineConfigNamePrefix is prefixed with the machine config pool
	// role to name the per-role MachineConfig (e.g. 99-enable-iommu-master).
	iommuMachineConfigNamePrefix = "99-enable-iommu"

	// iommuKernelArgs are the kernel arguments that activate the Intel IOMMU
	// in passthrough-friendly mode. iommu=pt keeps devices not assigned to
	// VMs out of the remapping path, avoiding a performance penalty.
	iommuKernelArgIntel = "intel_iommu=on"

	// IOMMUNodeTimeout bounds the wait for a node to reboot with the IOMMU
	// kernel arguments applied and the IOMMU groups active. A single-node
	// cluster restarts its whole control plane, so this needs to be generous.
	IOMMUNodeTimeout = 25 * time.Minute

	// IOMMUNodeCheckInterval is the polling interval while waiting for a node
	// to come back from the IOMMU MachineConfig reboot.
	IOMMUNodeCheckInterval = 15 * time.Second
)

// machineConfigGVR identifies the machineconfiguration.openshift.io/v1
// machineconfigs resource, manipulated via the dynamic client (no typed
// MachineConfig API is vendored).
var machineConfigGVR = schema.GroupVersionResource{
	Group:    "machineconfiguration.openshift.io",
	Version:  "v1",
	Resource: "machineconfigs",
}

// EnsureIOMMUIsEnabled makes sure the IOMMU is active on the given nodes so
// that GPUs can be passed through to virtual machines. It is a no-op for nodes
// where the IOMMU is already active, fails fast when a node needs enablement
// but its platform exposes no ACPI DMAR table (VT-d disabled in the BIOS - a
// kernel argument cannot fix that), and otherwise applies the
// intel_iommu=on iommu=pt kernel arguments via a per-role MachineConfig and
// waits through the resulting node reboot.
//
// Note that a MachineConfig applies to every node of its machine config pool:
// nodes sharing a pool with a GPU node reboot as well, even without GPUs.
func EnsureIOMMUIsEnabled(apiClient *clients.Settings, nodeNames []string, logLevel glog.Level) error {
	testNs, err := EnsureTestNamespace(apiClient)
	if err != nil {
		return fmt.Errorf("cannot ensure test namespace: %w", err)
	}

	defer func() {
		_ = testNs.Delete()
	}()

	var needsEnable []string

	for _, nodeName := range nodeNames {
		hostInfo, err := CheckHostPassthroughSupport(apiClient, nodeName, CNVTestNamespace, HostCheckTimeout)
		if err != nil {
			return fmt.Errorf("host check failed on %s: %w", nodeName, err)
		}

		glog.V(logLevel).Infof("IOMMU state on %s: groups=%d, DMAR=%v",
			nodeName, hostInfo.IOMMUGroups, hostInfo.HasDMAR)

		if hostInfo.IOMMUGroups > 0 {
			continue
		}

		if !hostInfo.HasDMAR {
			return fmt.Errorf("node %s has no active IOMMU and its platform exposes no ACPI DMAR "+
				"table - enable VT-d/AMD-Vi in the BIOS first; kernel arguments alone cannot fix this",
				nodeName)
		}

		needsEnable = append(needsEnable, nodeName)
	}

	if len(needsEnable) == 0 {
		glog.V(logLevel).Info("IOMMU already active on all requested nodes - nothing to do")

		return nil
	}

	roles, err := nodeRoles(apiClient, needsEnable)
	if err != nil {
		return fmt.Errorf("cannot determine machine config pool roles of nodes %v: %w", needsEnable, err)
	}

	for _, role := range roles {
		if err := ensureIOMMUMachineConfig(apiClient, role, logLevel); err != nil {
			return fmt.Errorf("cannot ensure IOMMU MachineConfig for role %s: %w", role, err)
		}
	}

	for _, nodeName := range needsEnable {
		if err := waitForNodeIOMMU(apiClient, nodeName, logLevel); err != nil {
			return err
		}
	}

	return nil
}

// nodeRoles returns the distinct machine config pool roles (master, worker)
// needed to cover the given nodes - one role per node: a node carrying the
// master or control-plane role is configured through the master pool (the
// SNO case, where the node is master+worker labeled and belongs to the master
// pool), any other node through the worker pool. The control-plane label is
// the modern alias of master and maps to it, so exactly one MachineConfig is
// created per node instead of one per role label (which caused one reboot per
// redundant pool).
func nodeRoles(apiClient *clients.Settings, nodeNames []string) ([]string, error) {
	roleSet := map[string]struct{}{}

	for _, nodeName := range nodeNames {
		nodeList, err := nodes.List(apiClient, metav1.ListOptions{FieldSelector: "metadata.name=" + nodeName})
		if err != nil {
			return nil, fmt.Errorf("cannot list node %s: %w", nodeName, err)
		}

		if len(nodeList) != 1 {
			return nil, fmt.Errorf("expected exactly one node named %s, got %d", nodeName, len(nodeList))
		}

		labels := nodeList[0].Object.Labels

		if _, ok := labels["node-role.kubernetes.io/master"]; ok {
			roleSet["master"] = struct{}{}
		} else if _, ok := labels["node-role.kubernetes.io/control-plane"]; ok {
			roleSet["master"] = struct{}{}
		} else {
			roleSet["worker"] = struct{}{}
		}
	}

	roles := make([]string, 0, len(roleSet))
	for role := range roleSet {
		roles = append(roles, role)
	}

	return roles, nil
}

// ensureIOMMUMachineConfig creates (or verifies an existing) MachineConfig that
// applies the IOMMU kernel arguments to the given machine config pool role.
// Creating the MachineConfig is idempotent: an existing one is left untouched.
func ensureIOMMUMachineConfig(apiClient *clients.Settings, role string, logLevel glog.Level) error {
	name := fmt.Sprintf("%s-%s", iommuMachineConfigNamePrefix, role)

	existing, err := apiClient.Resource(machineConfigGVR).Get(context.TODO(), name, metav1.GetOptions{})
	if err == nil {
		glog.V(logLevel).Infof("MachineConfig %s already exists - leaving it untouched", name)

		_ = existing

		return nil
	}

	machineConfig := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": "machineconfiguration.openshift.io/v1",
			"kind":       "MachineConfig",
			"metadata": map[string]interface{}{
				"name": name,
				"labels": map[string]interface{}{
					"machineconfiguration.openshift.io/role": role,
				},
			},
			"spec": map[string]interface{}{
				"config": map[string]interface{}{
					"ignition": map[string]interface{}{
						"version": "3.2.0",
					},
				},
				"kernelArguments": []interface{}{
					iommuKernelArgIntel,
					"iommu=pt",
				},
			},
		},
	}

	_, err = apiClient.Resource(machineConfigGVR).Create(context.TODO(), machineConfig, metav1.CreateOptions{})
	if err != nil {
		return fmt.Errorf("failed to create MachineConfig %s: %w", name, err)
	}

	glog.V(logLevel).Infof("Created MachineConfig %s (kernel arguments: %s, %s) - node reboot follows",
		name, iommuKernelArgIntel, "iommu=pt")

	return nil
}

// waitForNodeIOMMU waits for a node to come back from the IOMMU MachineConfig
// reboot with active IOMMU groups. During a single-node reboot the API server
// is unreachable, so transient API errors are tolerated and retried for the
// whole timeout window instead of failing the wait.
func waitForNodeIOMMU(apiClient *clients.Settings, nodeName string, logLevel glog.Level) error {
	glog.V(logLevel).Infof("Waiting up to %s for node %s to reboot with IOMMU active "+
		"(the node reboots; on a single-node cluster the API is briefly unavailable)",
		IOMMUNodeTimeout, nodeName)

	var lastLog time.Time

	err := apiwait.PollUntilContextTimeout(
		context.TODO(), IOMMUNodeCheckInterval, IOMMUNodeTimeout, true,
		func(ctx context.Context) (bool, error) {
			// The node must be Ready before the host-check pod can run on it.
			nodeList, err := nodes.List(apiClient, metav1.ListOptions{FieldSelector: "metadata.name=" + nodeName})
			if err != nil {
				// API unreachable while the node reboots - keep polling.
				if time.Since(lastLog) > time.Minute {
					glog.V(logLevel).Infof("Node %s not reachable yet (API unavailable during reboot?): %v",
						nodeName, err)

					lastLog = time.Now()
				}

				return false, nil
			}

			if len(nodeList) != 1 {
				return false, nil
			}

			nodeReady := false

			for _, condition := range nodeList[0].Object.Status.Conditions {
				if condition.Type == "Ready" && condition.Status == "True" {
					nodeReady = true

					break
				}
			}

			if !nodeReady {
				return false, nil
			}

			hostInfo, err := CheckHostPassthroughSupport(apiClient, nodeName, CNVTestNamespace, HostCheckTimeout)
			if err != nil {
				// Scheduling/registration may still be settling after the
				// reboot - but surface the reason (rate-limited) so a
				// persistent failure is diagnosable instead of silently
				// burning the whole timeout window.
				if time.Since(lastLog) > time.Minute {
					glog.V(logLevel).Infof("Host check on %s not ready yet: %v", nodeName, err)

					lastLog = time.Now()
				}

				return false, nil
			}

			if hostInfo.IOMMUGroups > 0 {
				glog.V(logLevel).Infof("Node %s is back with %d IOMMU groups active",
					nodeName, hostInfo.IOMMUGroups)

				return true, nil
			}

			return false, nil
		})
	if err != nil {
		return fmt.Errorf("node %s did not come back with an active IOMMU within %s: %w",
			nodeName, IOMMUNodeTimeout, err)
	}

	return nil
}
