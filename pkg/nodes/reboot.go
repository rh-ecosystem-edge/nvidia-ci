package nodes

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/golang/glog"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/clients"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	rebootPodNamespace = "default"
	rebootPodImage     = "registry.access.redhat.com/ubi9/ubi-minimal:latest"
	cleanupTimeout     = 10 * time.Second

	// NodeRebootTimeout is how long to wait for a node to come back Ready
	// after a reboot has been triggered.
	NodeRebootTimeout = 15 * time.Minute

	// PostRebootClusterPolicyTimeout is how long to wait for the
	// ClusterPolicy to become ready again after a node reboot.
	PostRebootClusterPolicyTimeout = 12 * time.Minute
)

// RebootNode triggers a reboot of the specified node by creating a privileged
// pod that runs "chroot /host systemctl reboot" (the same approach as
// "oc debug node/"). The pod is cleaned up after the reboot command is
// issued. The caller is responsible for waiting until the reboot completes
// (see WaitForNodeReboot).
func RebootNode(apiClient *clients.Settings, nodeName string) error {
	glog.V(100).Infof("Triggering reboot on node %s", nodeName)

	podName := fmt.Sprintf("reboot-%s", strings.ReplaceAll(nodeName, ".", "-"))
	isTrue := true

	rebootPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      podName,
			Namespace: rebootPodNamespace,
		},
		Spec: corev1.PodSpec{
			HostPID:       true,
			HostNetwork:   true,
			NodeName:      nodeName,
			RestartPolicy: corev1.RestartPolicyNever,
			Volumes: []corev1.Volume{
				{
					Name: "host-root",
					VolumeSource: corev1.VolumeSource{
						HostPath: &corev1.HostPathVolumeSource{
							Path: "/",
						},
					},
				},
			},
			Containers: []corev1.Container{
				{
					Name:    "reboot",
					Image:   rebootPodImage,
					Command: []string{"chroot", "/host", "systemctl", "reboot"},
					SecurityContext: &corev1.SecurityContext{
						Privileged: &isTrue,
					},
					VolumeMounts: []corev1.VolumeMount{
						{
							Name:      "host-root",
							MountPath: "/host",
						},
					},
				},
			},
			Tolerations: []corev1.Toleration{
				{
					Operator: corev1.TolerationOpExists,
				},
			},
		},
	}

	createCtx, createCancel := context.WithTimeout(context.Background(), cleanupTimeout)
	defer createCancel()

	_, err := apiClient.Pods(rebootPodNamespace).Create(createCtx, rebootPod, metav1.CreateOptions{})
	if err != nil {
		return fmt.Errorf("failed to create reboot pod on node %s: %w", nodeName, err)
	}

	defer func() {
		delCtx, delCancel := context.WithTimeout(context.Background(), cleanupTimeout)
		defer delCancel()

		_ = apiClient.Pods(rebootPodNamespace).Delete(delCtx, podName, metav1.DeleteOptions{})
	}()

	glog.V(100).Infof("Reboot pod %s created on node %s, waiting for command to execute", podName, nodeName)

	// Poll until the pod leaves Pending (container started, so the reboot
	// command was issued) or a timeout is reached. The pod will typically
	// transition to Running briefly before the host goes down, or straight
	// to Failed/Unknown once the node reboots underneath it.
	const (
		rebootPodTimeout  = 5 * time.Minute
		rebootPodInterval = 3 * time.Second
	)

	pollCtx, pollCancel := context.WithTimeout(context.Background(), rebootPodTimeout)
	defer pollCancel()

	var lastPhase corev1.PodPhase

	for {
		p, getErr := apiClient.Pods(rebootPodNamespace).Get(pollCtx, podName, metav1.GetOptions{})
		if getErr != nil {
			if pollCtx.Err() != nil {
				break
			}

			if k8serrors.IsNotFound(getErr) {
				glog.V(100).Infof("Reboot pod %s not found (node rebooted and pod was lost)", podName)

				return nil
			}

			glog.V(100).Infof("Transient error getting reboot pod %s, retrying: %v", podName, getErr)

			select {
			case <-pollCtx.Done():
			case <-time.After(rebootPodInterval):
			}

			continue
		}

		lastPhase = p.Status.Phase

		switch lastPhase {
		case corev1.PodRunning, corev1.PodSucceeded:
			glog.V(100).Infof("Reboot pod %s reached phase %s, reboot command was issued", podName, lastPhase)

			return nil
		case corev1.PodFailed, corev1.PodUnknown:
			if !containerStarted(p) {
				return fmt.Errorf("reboot pod %s on node %s failed before the container started (phase=%s)",
					podName, nodeName, lastPhase)
			}

			cs := p.Status.ContainerStatuses[0]

			if cs.State.Terminated != nil && cs.State.Terminated.Reason == "OOMKilled" {
				return fmt.Errorf("reboot pod %s on node %s was OOMKilled", podName, nodeName)
			}

			if cs.State.Terminated != nil &&
				cs.State.Terminated.ExitCode > 0 && cs.State.Terminated.ExitCode < 128 {
				return fmt.Errorf("reboot command failed on node %s (exit code %d)",
					nodeName, cs.State.Terminated.ExitCode)
			}

			// Graceful node shutdown (KEP-2000): kubelet sets the
			// pod-level reason to "Terminated" before terminating pods.
			if p.Status.Reason == "Terminated" {
				glog.V(100).Infof("Reboot pod %s terminated during graceful node shutdown", podName)

				return nil
			}

			// PodUnknown means the node is unreachable, which is
			// consistent with a reboot already in progress.
			if lastPhase == corev1.PodUnknown {
				glog.V(100).Infof("Reboot pod %s: node %s unreachable (phase=Unknown), "+
					"reboot likely in progress", podName, nodeName)

				return nil
			}

			var exitCode int32
			if cs.State.Terminated != nil {
				exitCode = cs.State.Terminated.ExitCode
			}

			return fmt.Errorf("reboot pod %s on node %s terminated unexpectedly (phase=%s, exitCode=%d)",
				podName, nodeName, lastPhase, exitCode)
		case corev1.PodPending:
			// continue polling
		}

		select {
		case <-pollCtx.Done():
		case <-time.After(rebootPodInterval):
		}

		if pollCtx.Err() != nil {
			break
		}
	}

	return fmt.Errorf("reboot pod %s on node %s did not start within %s",
		podName, nodeName, rebootPodTimeout)
}

// WaitForNodeReboot polls until the node's BootID differs from originalBootID
// and the node is Ready. This is the definitive way to confirm a reboot
// completed: BootID (from /proc/sys/kernel/random/boot_id) changes on every
// kernel boot.
func WaitForNodeReboot(apiClient *clients.Settings, nodeName, originalBootID string, timeout time.Duration) error {
	glog.V(100).Infof("Waiting for node %s to reboot (original BootID: %s)", nodeName, originalBootID)

	const pollInterval = 5 * time.Second

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	for {
		node, err := apiClient.CoreV1Interface.Nodes().Get(ctx, nodeName, metav1.GetOptions{})
		if err != nil {
			if ctx.Err() != nil {
				break
			}

			glog.V(100).Infof("Node %s not reachable (expected during reboot): %v", nodeName, err)

			select {
			case <-ctx.Done():
				break
			case <-time.After(pollInterval):
			}

			continue
		}

		currentBootID := node.Status.NodeInfo.BootID
		if currentBootID == originalBootID {
			glog.V(100).Infof("Node %s BootID unchanged, reboot not yet complete", nodeName)

			select {
			case <-ctx.Done():
			case <-time.After(pollInterval):
			}

			if ctx.Err() != nil {
				break
			}

			continue
		}

		glog.V(100).Infof("Node %s BootID changed: %s -> %s", nodeName, originalBootID, currentBootID)

		for _, condition := range node.Status.Conditions {
			if condition.Type == corev1.NodeReady && condition.Status == corev1.ConditionTrue {
				glog.V(100).Infof("Node %s is Ready after reboot", nodeName)

				return nil
			}
		}

		glog.V(100).Infof("Node %s has new BootID but is not yet Ready", nodeName)

		select {
		case <-ctx.Done():
		case <-time.After(pollInterval):
		}

		if ctx.Err() != nil {
			break
		}
	}

	return fmt.Errorf("node %s did not complete reboot within %s", nodeName, timeout)
}

// containerStarted returns true if the pod's first container ever started
// running (has a non-zero StartedAt in its terminated or running state).
func containerStarted(p *corev1.Pod) bool {
	if len(p.Status.ContainerStatuses) == 0 {
		return false
	}

	cs := p.Status.ContainerStatuses[0]

	if cs.State.Terminated != nil && !cs.State.Terminated.StartedAt.IsZero() {
		return true
	}

	if cs.State.Running != nil {
		return true
	}

	return false
}
