package cnv

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/clients"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/pod"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	apiwait "k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// HostPassthroughInfo holds the findings of the host-level passthrough checks
// executed on a node, for the caller to report and assert on.
type HostPassthroughInfo struct {
	// NodeName is the node the checks ran on.
	NodeName string
	// IOMMUGroups is the number of IOMMU groups visible on the host. Non-zero
	// means IOMMU (Intel VT-d / AMD-Vi) is active, which GPU passthrough requires.
	IOMMUGroups int
	// HasKVM reports whether /dev/kvm exists on the host, which running
	// virtual machines requires.
	HasKVM bool
	// HasDMAR reports whether the platform exposes an ACPI DMAR table. Its
	// presence means VT-d is enabled in the BIOS, i.e. IOMMU can be activated
	// from the OS via kernel arguments. An absent DMAR table means the BIOS
	// setting must be changed first - no kernel argument can fix that.
	HasDMAR bool
	// KernelCmdline is the host kernel command line, reported for diagnostics.
	KernelCmdline string
}

// storageClassGVR identifies the storage.k8s.io/v1 storageclasses resource, listed
// via the dynamic client (no typed storage client is exposed by pkg/clients).
var storageClassGVR = schema.GroupVersionResource{
	Group:    "storage.k8s.io",
	Version:  "v1",
	Resource: "storageclasses",
}

// CheckHostPassthroughSupport runs a privileged debug pod on the given node that
// inspects the host for the prerequisites of GPU passthrough and virtualization:
// the number of IOMMU groups (non-zero means VT-d/AMD-Vi is active) and the
// presence of /dev/kvm. The pod runs in the given namespace, which must allow
// privileged pods (e.g. labeled pod-security.kubernetes.io/enforce=privileged).
func CheckHostPassthroughSupport(apiClient *clients.Settings, nodeName, namespace string,
	timeout time.Duration) (*HostPassthroughInfo, error) {
	checkPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      fmt.Sprintf("cnv-preflight-host-check-%s", nodeName),
			Namespace: namespace,
		},
		Spec: corev1.PodSpec{
			HostPID:       true,
			NodeName:      nodeName,
			RestartPolicy: corev1.RestartPolicyNever,
			Containers: []corev1.Container{
				{
					Name:  "host-check",
					Image: "registry.access.redhat.com/ubi9/ubi:latest",
					Command: []string{"nsenter", "-t", "1", "-m", "--", "/bin/sh", "-c",
						"ls /sys/kernel/iommu_groups 2>/dev/null | grep -c .; " +
							"if [ -e /dev/kvm ]; then echo KVM=present; else echo KVM=absent; fi; " +
							"if [ -e /sys/firmware/acpi/tables/DMAR ]; then echo DMAR=present; else echo DMAR=absent; fi; " +
							"cat /proc/cmdline"},
					SecurityContext: &corev1.SecurityContext{
						Privileged: func() *bool { b := true; return &b }(),
					},
				},
			},
		},
	}

	created, err := apiClient.Pods(namespace).Create(context.TODO(), checkPod, metav1.CreateOptions{})
	if err != nil {
		if !k8serrors.IsAlreadyExists(err) {
			return nil, fmt.Errorf("failed to create host-check pod on node %s: %w", nodeName, err)
		}

		// A pod with this deterministic name may be left over from an
		// interrupted previous call (e.g. the API became unreachable before
		// the deferred cleanup could run - observed during node reboots):
		// every subsequent create would then fail with AlreadyExists. Remove
		// the stale instance and retry once.
		stale := apiClient.Pods(namespace).Delete(context.TODO(), checkPod.Name, metav1.DeleteOptions{})
		if stale != nil && !k8serrors.IsNotFound(stale) {
			return nil, fmt.Errorf("failed to remove stale host-check pod on node %s: %w", nodeName, stale)
		}

		err = apiwait.PollUntilContextTimeout(
			context.TODO(), 2*time.Second, 30*time.Second, true,
			func(ctx context.Context) (bool, error) {
				_, err := apiClient.Pods(namespace).Get(context.TODO(), checkPod.Name, metav1.GetOptions{})

				return k8serrors.IsNotFound(err), nil
			})
		if err != nil {
			return nil, fmt.Errorf("stale host-check pod on node %s did not disappear: %w", nodeName, err)
		}

		created, err = apiClient.Pods(namespace).Create(context.TODO(), checkPod, metav1.CreateOptions{})
		if err != nil {
			return nil, fmt.Errorf("failed to create host-check pod on node %s: %w", nodeName, err)
		}
	}

	pulled, err := pod.Pull(apiClient, created.Name, namespace)
	if err != nil {
		return nil, fmt.Errorf("failed to pull host-check pod on node %s: %w", nodeName, err)
	}

	defer func() {
		_, _ = pulled.Delete()
	}()

	if err := pulled.WaitUntilInStatus(corev1.PodSucceeded, timeout); err != nil {
		logs, _ := pulled.GetLog(30*time.Second, "host-check")
		return nil, fmt.Errorf("host-check pod on node %s did not succeed: %w; logs: %s",
			nodeName, err, logs)
	}

	output, err := pulled.GetLog(30*time.Second, "host-check")
	if err != nil {
		return nil, fmt.Errorf("failed to get host-check logs from node %s: %w", nodeName, err)
	}

	return parseHostCheckOutput(nodeName, output), nil
}

// parseHostCheckOutput extracts the host findings from the host-check command
// output: first line is the IOMMU group count, then the KVM=present/absent and
// DMAR=present/absent markers, then the kernel command line.
func parseHostCheckOutput(nodeName, output string) *HostPassthroughInfo {
	info := &HostPassthroughInfo{
		NodeName: nodeName,
		HasKVM:   strings.Contains(output, "KVM=present"),
		HasDMAR:  strings.Contains(output, "DMAR=present"),
	}

	lines := strings.Split(strings.TrimSpace(output), "\n")
	if len(lines) > 0 {
		if groups, err := strconv.Atoi(strings.TrimSpace(lines[0])); err == nil {
			info.IOMMUGroups = groups
		}
	}

	if len(lines) > 3 {
		info.KernelCmdline = strings.TrimSpace(lines[3])
	}

	return info
}

// ListStorageClassNames returns the names of the StorageClasses present on the
// cluster, so preflight reporting can show what VM storage is available.
func ListStorageClassNames(apiClient *clients.Settings) ([]string, error) {
	list, err := apiClient.Resource(storageClassGVR).List(context.TODO(), metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("failed to list storageclasses: %w", err)
	}

	names := make([]string, 0, len(list.Items))
	for _, item := range list.Items {
		names = append(names, item.GetName())
	}

	return names, nil
}
