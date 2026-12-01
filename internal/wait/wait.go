package wait

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/golang/glog"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/dra"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/gpuparams"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/clients"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/deployment"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/nodes"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/nvidiagpu"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/olm"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/pod"
	corev1 "k8s.io/api/core/v1"
	resourcev1 "k8s.io/api/resource/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/wait"
)

// stateReady and stateNotReady are the common "ready"/"notReady" values used by the
// .status.state field of ClusterPolicy, NVIDIADriver and GPUCluster.
const (
	stateReady    = "ready"
	stateNotReady = "notReady"

	// confirmationDuration is the period the ClusterPolicy must stay "ready" before
	// ClusterPolicyReady returns success. This catches transient ready states where the
	// ClusterPolicy briefly reports "ready" (e.g. when the driver finishes DTK build)
	// but the device plugin hasn't started yet.
	confirmationDuration = 30 * time.Second

	// confirmationPollInterval is how frequently we re-check the ClusterPolicy during
	// the confirmation period.
	confirmationPollInterval = 10 * time.Second

	// diagnosticTimeout is the maximum time allowed for a single diagnostic
	// API call. This prevents diagnostic helpers from blocking the poll loop
	// if the API server becomes unresponsive.
	diagnosticTimeout = 30 * time.Second

	// confirmationDiagnosticTimeout is the maximum time for diagnostic API calls
	// during the confirmation period. Shorter than diagnosticTimeout to fit within
	// the confirmationPollInterval.
	confirmationDiagnosticTimeout = 10 * time.Second
)

// ClusterPolicyReady waits until the ClusterPolicy reaches and sustains the "ready" state.
//
// When the ClusterPolicy first reports state == "ready", the function enters a confirmation
// period (30s) during which it re-checks every 10s. Only if the ClusterPolicy remains
// "ready" throughout the confirmation period does the function return nil. If the state
// flips back to "notReady" during confirmation, the function logs the regression and
// resumes the main poll loop.
//
// On each poll iteration where the ClusterPolicy is not ready, diagnostic information
// about GPU operator pods is logged (pod name, phase, container status summary).
func ClusterPolicyReady(apiClient *clients.Settings, clusterPolicyName string, pollInterval, timeout time.Duration) error {
	return wait.PollUntilContextTimeout(
		context.TODO(), pollInterval, timeout, true, func(ctx context.Context) (bool, error) {
			clusterPolicy, err := nvidiagpu.Pull(apiClient, clusterPolicyName)

			if err != nil {
				glog.V(gpuparams.GpuLogLevel).Infof("ClusterPolicy pull from cluster error: %s", err)

				return false, err
			}

			if clusterPolicy.Object == nil {
				glog.V(gpuparams.GpuLogLevel).Info("ClusterPolicy object is nil")

				return false, nil
			}

			currentState := clusterPolicy.Object.Status.State

			if currentState != stateReady {
				glog.V(gpuparams.GpuLogLevel).Infof("ClusterPolicy %s is currently in %q state",
					clusterPolicy.Object.Name, currentState)
				logGPUOperatorPodDiagnostics(ctx, apiClient)
				logGPUNodeLabels(ctx, apiClient)

				return false, nil
			}

			// First observation of "ready" — enter confirmation period.
			glog.V(gpuparams.GpuLogLevel).Infof(
				"ClusterPolicy %s reached %q state, starting %s confirmation period",
				clusterPolicy.Object.Name, stateReady, confirmationDuration)

			// Log full diagnostics at the exact moment "ready" is first observed.
			// This captures which operands are running/pending when ClusterPolicy says "ready".
			logClusterPolicyConditions(clusterPolicy.Object.Status.Conditions, "initial-ready")
			logGPUOperatorPodDiagnostics(ctx, apiClient)
			logGPUNodeLabels(ctx, apiClient)

			confirmed, err := confirmClusterPolicyReady(ctx, apiClient, clusterPolicyName)
			if err != nil {
				return false, err
			}

			if !confirmed {
				glog.V(gpuparams.GpuLogLevel).Infof(
					"ClusterPolicy %s reverted from %q during confirmation, resuming main poll loop",
					clusterPolicyName, stateReady)
				logGPUOperatorPodDiagnostics(ctx, apiClient)
				logGPUNodeLabels(ctx, apiClient)

				return false, nil
			}

			glog.V(gpuparams.GpuLogLevel).Infof(
				"ClusterPolicy %s confirmed %q for %s — readiness sustained",
				clusterPolicyName, stateReady, confirmationDuration)

			return true, nil
		})
}

// confirmClusterPolicyReady re-checks the ClusterPolicy over the confirmation period.
// It returns true only if every check during the period reports "ready".
//
// At each check, diagnostics (ClusterPolicy conditions, operand pod states, GPU node
// labels) are logged to capture the progression during the confirmation window. If
// the state reverts, conditions are logged at the moment of reversion.
func confirmClusterPolicyReady(ctx context.Context, apiClient *clients.Settings,
	clusterPolicyName string) (bool, error) {
	deadline := time.Now().Add(confirmationDuration)
	checkCount := 0

	for time.Now().Before(deadline) {
		time.Sleep(confirmationPollInterval)
		checkCount++

		clusterPolicy, err := nvidiagpu.Pull(apiClient, clusterPolicyName)
		if err != nil {
			glog.V(gpuparams.GpuLogLevel).Infof(
				"ClusterPolicy pull error during confirmation check %d: %s", checkCount, err)

			return false, err
		}

		if clusterPolicy.Object == nil {
			glog.V(gpuparams.GpuLogLevel).Infof(
				"ClusterPolicy object is nil during confirmation check %d", checkCount)

			return false, nil
		}

		currentState := clusterPolicy.Object.Status.State
		phase := fmt.Sprintf("confirmation-check-%d", checkCount)

		if currentState != stateReady {
			glog.V(gpuparams.GpuLogLevel).Infof(
				"ClusterPolicy %s flipped to %q during confirmation check %d (after %s)",
				clusterPolicyName, currentState, checkCount, time.Since(deadline.Add(-confirmationDuration)))

			logClusterPolicyConditions(clusterPolicy.Object.Status.Conditions, "confirmation-reversion")
			logConfirmationDiagnostics(ctx, apiClient, "confirmation-reversion")

			return false, nil
		}

		glog.V(gpuparams.GpuLogLevel).Infof(
			"ClusterPolicy %s still %q at confirmation check %d",
			clusterPolicyName, stateReady, checkCount)

		logClusterPolicyConditions(clusterPolicy.Object.Status.Conditions, phase)
		logConfirmationDiagnostics(ctx, apiClient, phase)
	}

	return true, nil
}

// listPodsWithContext wraps pod.List with context cancellation support. Because
// pod.List uses context.TODO() internally and cannot be cancelled, this function
// runs the list in a goroutine and returns early if the context expires.
func listPodsWithContext(ctx context.Context, apiClient *clients.Settings, namespace string) ([]*pod.Builder, error) {
	type result struct {
		pods []*pod.Builder
		err  error
	}

	ch := make(chan result, 1)

	go func() {
		pods, err := pod.List(apiClient, namespace)
		ch <- result{pods, err}
	}()

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case r := <-ch:
		return r.pods, r.err
	}
}

// listNodesWithContext wraps nodes.List with context cancellation support. Because
// nodes.List uses context.TODO() internally and cannot be cancelled, this function
// runs the list in a goroutine and returns early if the context expires.
func listNodesWithContext(ctx context.Context, apiClient *clients.Settings,
	options metav1.ListOptions) ([]*nodes.Builder, error) {
	type result struct {
		nodes []*nodes.Builder
		err   error
	}

	ch := make(chan result, 1)

	go func() {
		n, err := nodes.List(apiClient, options)
		ch <- result{n, err}
	}()

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case r := <-ch:
		return r.nodes, r.err
	}
}

// logGPUOperatorPodDiagnostics logs a one-line summary per pod in the nvidia-gpu-operator
// namespace, including pod phase and container status. This aids debugging when the
// ClusterPolicy is not yet ready.
//
// The ctx parameter bounds how long the diagnostic API call may take. If the context
// expires before the list completes, the function logs the timeout and returns without
// affecting the caller's readiness decision.
func logGPUOperatorPodDiagnostics(ctx context.Context, apiClient *clients.Settings) {
	diagCtx, diagCancel := context.WithTimeout(ctx, diagnosticTimeout)
	defer diagCancel()

	pods, err := listPodsWithContext(diagCtx, apiClient, nvidiagpu.NvidiaGPUNamespace)
	if err != nil {
		glog.V(gpuparams.GpuLogLevel).Infof(
			"[diagnostics] failed to list pods in %s: %v", nvidiagpu.NvidiaGPUNamespace, err)

		return
	}

	if len(pods) == 0 {
		glog.V(gpuparams.GpuLogLevel).Infof(
			"[diagnostics] no pods found in %s", nvidiagpu.NvidiaGPUNamespace)

		return
	}

	glog.V(gpuparams.GpuLogLevel).Infof(
		"[diagnostics] GPU operator pod status in %s (%d pods):", nvidiagpu.NvidiaGPUNamespace, len(pods))

	for _, p := range pods {
		if p.Object == nil {
			continue
		}

		summary := formatPodStatusSummary(p.Object)
		glog.V(gpuparams.GpuLogLevel).Infof("  [diagnostics] %s", summary)
	}
}

// formatPodStatusSummary returns a concise one-line summary of a pod's status including
// phase and container states for both init and regular containers.
func formatPodStatusSummary(p *corev1.Pod) string {
	var parts []string
	parts = append(parts, fmt.Sprintf("pod=%s phase=%s", p.Name, p.Status.Phase))

	initSummary := formatContainerStatuses("init", p.Status.InitContainerStatuses)
	if initSummary != "" {
		parts = append(parts, initSummary)
	}

	containerSummary := formatContainerStatuses("container", p.Status.ContainerStatuses)
	if containerSummary != "" {
		parts = append(parts, containerSummary)
	}

	return strings.Join(parts, " ")
}

// formatContainerStatuses returns a compact summary of container states grouped by kind
// (init or container). Example: "init:[build-dtk:running driver-validation:waiting(PodInitializing)]".
func formatContainerStatuses(kind string, statuses []corev1.ContainerStatus) string {
	if len(statuses) == 0 {
		return ""
	}

	var entries []string

	for _, cs := range statuses {
		state := "unknown"

		switch {
		case cs.State.Running != nil:
			state = "running"
		case cs.State.Waiting != nil:
			reason := cs.State.Waiting.Reason
			if reason != "" {
				state = fmt.Sprintf("waiting(%s)", reason)
			} else {
				state = "waiting"
			}
		case cs.State.Terminated != nil:
			reason := cs.State.Terminated.Reason
			if reason != "" {
				state = fmt.Sprintf("terminated(%s)", reason)
			} else {
				state = fmt.Sprintf("terminated(exit:%d)", cs.State.Terminated.ExitCode)
			}
		}

		entries = append(entries, fmt.Sprintf("%s:%s", cs.Name, state))
	}

	return fmt.Sprintf("%s:[%s]", kind, strings.Join(entries, " "))
}

// logGPUNodeLabels logs GPU-related labels (nvidia.com/gpu.count, nvidia.com/gpu.product)
// on nodes that have the nvidia.com/gpu.present label.
//
// The ctx parameter bounds how long the diagnostic API call may take. If the context
// expires before the list completes, the function logs the timeout and returns without
// affecting the caller's readiness decision.
func logGPUNodeLabels(ctx context.Context, apiClient *clients.Settings) {
	diagCtx, diagCancel := context.WithTimeout(ctx, diagnosticTimeout)
	defer diagCancel()

	gpuNodes, err := listNodesWithContext(diagCtx, apiClient, metav1.ListOptions{
		LabelSelector: nvidiagpu.GPUPresentLabel,
	})
	if err != nil {
		glog.V(gpuparams.GpuLogLevel).Infof(
			"[diagnostics] failed to list GPU nodes: %v", err)

		return
	}

	if len(gpuNodes) == 0 {
		glog.V(gpuparams.GpuLogLevel).Info(
			"[diagnostics] no nodes with nvidia.com/gpu.present label found")

		return
	}

	for _, n := range gpuNodes {
		if n.Object == nil {
			continue
		}

		gpuCount := n.Object.Labels[nvidiagpu.GPUCountLabelKey]
		gpuProduct := n.Object.Labels[nvidiagpu.GPUProductLabelKey]

		glog.V(gpuparams.GpuLogLevel).Infof(
			"[diagnostics] node=%s gpu.count=%s gpu.product=%s",
			n.Object.Name, valueOrNA(gpuCount), valueOrNA(gpuProduct))
	}
}

// logClusterPolicyConditions logs each condition from the ClusterPolicy status conditions
// array. Each condition is formatted as type=X status=Y reason=Z message="..." to give
// NVIDIA the reconciler's exact reason and message at the time of observation.
// The phase parameter identifies when in the readiness flow the conditions were captured
// (e.g. "initial-ready", "confirmation-check-1", "confirmation-reversion").
func logClusterPolicyConditions(conditions []metav1.Condition, phase string) {
	if len(conditions) == 0 {
		glog.V(gpuparams.GpuLogLevel).Infof(
			"[diagnostics] [%s] ClusterPolicy has no status conditions", phase)

		return
	}

	glog.V(gpuparams.GpuLogLevel).Infof(
		"[diagnostics] [%s] ClusterPolicy status conditions (%d):", phase, len(conditions))

	for _, c := range conditions {
		glog.V(gpuparams.GpuLogLevel).Infof(
			"  [diagnostics] [%s] type=%s status=%s reason=%s message=%q",
			phase, c.Type, c.Status, c.Reason, c.Message)
	}
}

// logConfirmationDiagnostics logs GPU operator pod and node diagnostics during the
// confirmation period, using the shorter confirmationDiagnosticTimeout to fit within
// the confirmationPollInterval. The phase parameter labels the log lines for correlation.
func logConfirmationDiagnostics(ctx context.Context, apiClient *clients.Settings, phase string) {
	diagCtx, diagCancel := context.WithTimeout(ctx, confirmationDiagnosticTimeout)
	defer diagCancel()

	pods, err := listPodsWithContext(diagCtx, apiClient, nvidiagpu.NvidiaGPUNamespace)
	if err != nil {
		glog.V(gpuparams.GpuLogLevel).Infof(
			"[diagnostics] [%s] failed to list pods in %s: %v", phase, nvidiagpu.NvidiaGPUNamespace, err)
	} else if len(pods) == 0 {
		glog.V(gpuparams.GpuLogLevel).Infof(
			"[diagnostics] [%s] no pods found in %s", phase, nvidiagpu.NvidiaGPUNamespace)
	} else {
		glog.V(gpuparams.GpuLogLevel).Infof(
			"[diagnostics] [%s] GPU operator pod status in %s (%d pods):",
			phase, nvidiagpu.NvidiaGPUNamespace, len(pods))

		for _, p := range pods {
			if p.Object == nil {
				continue
			}

			summary := formatPodStatusSummary(p.Object)
			glog.V(gpuparams.GpuLogLevel).Infof("  [diagnostics] [%s] %s", phase, summary)
		}
	}

	gpuNodes, err := listNodesWithContext(diagCtx, apiClient, metav1.ListOptions{
		LabelSelector: nvidiagpu.GPUPresentLabel,
	})
	if err != nil {
		glog.V(gpuparams.GpuLogLevel).Infof(
			"[diagnostics] [%s] failed to list GPU nodes: %v", phase, err)

		return
	}

	if len(gpuNodes) == 0 {
		glog.V(gpuparams.GpuLogLevel).Infof(
			"[diagnostics] [%s] no nodes with nvidia.com/gpu.present label found", phase)

		return
	}

	for _, n := range gpuNodes {
		if n.Object == nil {
			continue
		}

		gpuCount := n.Object.Labels[nvidiagpu.GPUCountLabelKey]
		gpuProduct := n.Object.Labels[nvidiagpu.GPUProductLabelKey]

		glog.V(gpuparams.GpuLogLevel).Infof(
			"[diagnostics] [%s] node=%s gpu.count=%s gpu.product=%s",
			phase, n.Object.Name, valueOrNA(gpuCount), valueOrNA(gpuProduct))
	}
}

// valueOrNA returns the value if non-empty, or "n/a" otherwise.
func valueOrNA(s string) string {
	if s == "" {
		return "n/a"
	}

	return s
}

// ClusterPolicyNotReady Waits until clusterPolicy is NotReady.
func ClusterPolicyNotReady(apiClient *clients.Settings, clusterPolicyName string, pollInterval,
	timeout time.Duration) error {
	glog.V(gpuparams.Gpu10LogLevel).Infof("wait.ClusterPolicyNotReady: %s", clusterPolicyName)
	return wait.PollUntilContextTimeout(
		context.TODO(), pollInterval, timeout, true, func(ctx context.Context) (bool, error) {
			clusterPolicy, err := nvidiagpu.Pull(apiClient, clusterPolicyName)

			if err != nil {
				glog.V(gpuparams.GpuLogLevel).Infof("ClusterPolicy pull from cluster error: %s\n", err)

				return false, err
			}

			if clusterPolicy.Object != nil && clusterPolicy.Object.Status.State == stateNotReady {
				glog.V(gpuparams.GpuLogLevel).Infof("ClusterPolicy %s is now in %s state",
					clusterPolicy.Object.Name, clusterPolicy.Object.Status.State)

				// this exits out of the PollUntilContextTimeout()
				return true, nil
			}
			if clusterPolicy.Object == nil {
				glog.V(gpuparams.GpuLogLevel).Info("ClusterPolicy object is nil")
				return false, nil
			}

			glog.V(gpuparams.GpuLogLevel).Infof("ClusterPolicy %s is currently in %s state",
				clusterPolicy.Object.Name, clusterPolicy.Object.Status.State)

			return false, nil
		})
}

// NVIDIADriverReady waits until the named NVIDIADriver reaches the "ready" state.
func NVIDIADriverReady(apiClient *clients.Settings, nvidiaDriverName string, pollInterval, timeout time.Duration) error {
	return wait.PollUntilContextTimeout(
		context.TODO(), pollInterval, timeout, true, func(ctx context.Context) (bool, error) {
			nvidiaDriverBuilder, err := nvidiagpu.PullNVIDIADriver(apiClient, nvidiaDriverName)

			if err != nil {
				glog.V(gpuparams.GpuLogLevel).Infof("NVIDIADriver pull from cluster error: %s\n", err)

				return false, err
			}

			if nvidiaDriverBuilder.Object != nil && nvidiaDriverBuilder.Object.Status.State == stateReady {
				glog.V(gpuparams.GpuLogLevel).Infof("NVIDIADriver %s is now in %s state",
					nvidiaDriverBuilder.Object.Name, nvidiaDriverBuilder.Object.Status.State)

				return true, nil
			}

			if nvidiaDriverBuilder.Object == nil {
				glog.V(gpuparams.GpuLogLevel).Info("NVIDIADriver object is nil")

				return false, nil
			}

			glog.V(gpuparams.GpuLogLevel).Infof("NVIDIADriver %s is currently in %s state",
				nvidiaDriverBuilder.Object.Name, nvidiaDriverBuilder.Object.Status.State)

			return false, nil
		})
}

// GPUClusterReady waits until the named GPUCluster reaches the "ready" state.
func GPUClusterReady(apiClient *clients.Settings, gpuClusterName string, pollInterval, timeout time.Duration) error {
	return wait.PollUntilContextTimeout(
		context.TODO(), pollInterval, timeout, true, func(ctx context.Context) (bool, error) {
			gpuClusterBuilder, err := nvidiagpu.PullGPUCluster(apiClient, gpuClusterName)

			if err != nil {
				glog.V(gpuparams.GpuLogLevel).Infof("GPUCluster pull from cluster error: %s\n", err)

				return false, err
			}

			state := gpuClusterBuilder.State()
			if state == stateReady {
				glog.V(gpuparams.GpuLogLevel).Infof("GPUCluster %s is now in %s state", gpuClusterName, state)

				return true, nil
			}

			glog.V(gpuparams.GpuLogLevel).Infof("GPUCluster %s is currently in %q state", gpuClusterName, state)

			return false, nil
		})
}

// CSVSucceeded waits for a defined period of time for CSV to be in Succeeded state.
func CSVSucceeded(apiClient *clients.Settings, csvName, csvNamespace string, pollInterval,
	timeout time.Duration) error {
	return wait.PollUntilContextTimeout(
		context.TODO(), pollInterval, timeout, true, func(ctx context.Context) (bool, error) {
			csvPulled, err := olm.PullClusterServiceVersion(apiClient, csvName, csvNamespace)

			if err != nil {
				glog.V(gpuparams.GpuLogLevel).Infof("ClusterServiceVersion pull from cluster error: %s\n", err)

				return false, err
			}

			if csvPulled.Object.Status.Phase == "Succeeded" {
				glog.V(gpuparams.GpuLogLevel).Infof("ClusterServiceVersion %s in now in %s state",
					csvPulled.Object.Name, csvPulled.Object.Status.Phase)

				// this exists out of the wait.PollImmediate().
				return true, nil
			}

			glog.V(gpuparams.GpuLogLevel).Infof("clusterPolicy %s in now in %s state",
				csvPulled.Object.Name, csvPulled.Object.Status.Phase)

			return false, err
		})
}

// DeploymentCreated waits for a defined period of time for deployment to be created.
func DeploymentCreated(apiClient *clients.Settings, deploymentName, deploymentNamespace string, pollInterval,
	timeout time.Duration) bool {
	err := wait.PollUntilContextTimeout(
		context.TODO(), pollInterval, timeout, true, func(ctx context.Context) (bool, error) {
			deploymentPulled, err := deployment.Pull(apiClient, deploymentName, deploymentNamespace)
			if err != nil {
				// Missing Deployment is expected until OLM creates it; keep polling only for NotFound.
				if apierrors.IsNotFound(err) {
					glog.V(gpuparams.GpuLogLevel).Infof(
						"Deployment '%s' not yet present in namespace '%s': %v",
						deploymentName, deploymentNamespace, err)
					return false, nil
				}
				glog.V(gpuparams.GpuLogLevel).Infof(
					"Deployment '%s' pull from cluster namespace '%s' error: %v",
					deploymentName, deploymentNamespace, err)
				return false, err
			}

			if deploymentPulled.Exists() {
				glog.V(gpuparams.GpuLogLevel).Infof("Deployment '%s' in namespace '%s' has been created",
					deploymentPulled.Object.Name, deploymentNamespace)
				return true, nil
			}

			return false, nil
		})

	return err == nil
}

// NodeLabelExists waits for at least one node matching the nodeSelector to also have a label with the given key and value.
func NodeLabelExists(apiClient *clients.Settings, labelKey, labelValue string, nodeSelector labels.Set, pollInterval,
	timeout time.Duration) error {
	glog.V(gpuparams.Gpu10LogLevel).Infof("Waiting for node label '%s'='%s' on nodes with selector: %v", labelKey, labelValue, nodeSelector)
	// Merge nodeSelector with the target label so the API returns only nodes that match both.
	// Reject an impossible conjunction instead of overwriting a caller-provided constraint.
	if existingValue, ok := nodeSelector[labelKey]; ok && existingValue != labelValue {
		return fmt.Errorf("node selector for label %q has value %q, conflicts with required value %q", labelKey, existingValue, labelValue)
	}
	mergedSelector := make(labels.Set, len(nodeSelector)+1)
	for k, v := range nodeSelector {
		mergedSelector[k] = v
	}
	mergedSelector[labelKey] = labelValue

	return wait.PollUntilContextTimeout(
		context.TODO(), pollInterval, timeout, true, func(ctx context.Context) (bool, error) {
			nodeBuilders, err := nodes.List(apiClient, metav1.ListOptions{LabelSelector: mergedSelector.String()})
			if err != nil {
				glog.V(gpuparams.GpuLogLevel).Infof("Error listing nodes: %v", err)
				return false, err
			}
			return len(nodeBuilders) > 0, nil
		})
}

// WaitForNodes waits for nodes matching the selector to satisfy the condition function.
func WaitForNodes(apiClient *clients.Settings, nodeSelector labels.Set, condition func(*corev1.Node) (bool, error), pollInterval, timeout time.Duration) error {
	glog.V(gpuparams.Gpu10LogLevel).Infof("Waiting for nodes with selector: %v", nodeSelector)

	return wait.PollUntilContextTimeout(
		context.TODO(), pollInterval, timeout, true, func(ctx context.Context) (bool, error) {
			nodeBuilders, err := nodes.List(apiClient, metav1.ListOptions{
				LabelSelector: nodeSelector.String(),
			})

			if err != nil {
				return false, fmt.Errorf("error listing nodes: %w", err)
			}

			if len(nodeBuilders) == 0 {
				return false, fmt.Errorf("no nodes found matching selector %v", nodeSelector)
			}

			for _, nodeBuilder := range nodeBuilders {
				satisfied, err := condition(nodeBuilder.Object)
				if err != nil {
					return false, fmt.Errorf("failed to check node %s: %w", nodeBuilder.Object.Name, err)
				}

				if !satisfied {
					return false, nil
				}
				glog.V(gpuparams.GpuLogLevel).Infof("Node %s satisfies the required condition", nodeBuilder.Object.Name)
			}

			glog.V(gpuparams.GpuLogLevel).Info("All nodes satisfy the required condition")
			return true, nil
		})
}

// DaemonSetReady waits for a specific DaemonSet to have all pods ready.
func DaemonSetReady(apiClient *clients.Settings, daemonSetName, namespace string, pollInterval, timeout time.Duration) error {
	glog.V(gpuparams.Gpu10LogLevel).Infof("Waiting for DaemonSet '%s' in namespace '%s' to be ready", daemonSetName, namespace)
	return wait.PollUntilContextTimeout(
		context.TODO(), pollInterval, timeout, true, func(ctx context.Context) (bool, error) {
			ds, err := apiClient.DaemonSets(namespace).Get(ctx, daemonSetName, metav1.GetOptions{})

			if err != nil {
				return false, fmt.Errorf("error getting DaemonSet '%s' in namespace '%s': %w", daemonSetName, namespace, err)
			}

			// Verify the generation observed by the DaemonSet controller matches the spec generation
			if ds.Status.ObservedGeneration != ds.Generation {
				glog.V(gpuparams.GpuLogLevel).Infof("DaemonSet '%s' in namespace '%s': ObservedGeneration %d != Generation %d",
					daemonSetName, namespace, ds.Status.ObservedGeneration, ds.Generation)
				return false, nil
			}

			// Make sure all the updated pods have been scheduled
			if ds.Status.UpdatedNumberScheduled != ds.Status.DesiredNumberScheduled {
				glog.V(gpuparams.GpuLogLevel).Infof("DaemonSet '%s' in namespace '%s': %d/%d pods updated",
					daemonSetName, namespace, ds.Status.UpdatedNumberScheduled, ds.Status.DesiredNumberScheduled)
				return false, nil
			}

			// Verify all nodes have available pods (ready for at least minReadySeconds)
			// NumberAvailable only counts nodes with the current revision's pods that are available,
			// unlike NumberReady which can include old revision pods during rolling updates
			available := ds.Status.NumberAvailable
			desired := ds.Status.DesiredNumberScheduled

			glog.V(gpuparams.GpuLogLevel).Infof("DaemonSet '%s' in namespace '%s': %d/%d pods available",
				daemonSetName, namespace, available, desired)

			if desired > 0 && available == desired {
				glog.V(gpuparams.GpuLogLevel).Infof("DaemonSet '%s' in namespace '%s' is now ready",
					daemonSetName, namespace)
				return true, nil
			}

			return false, nil
		})
}

// GPUResourceSliceUUIDsMatch waits until the gpu.nvidia.com ResourceSlice for the given
// node reports exactly the given set of GPU UUIDs. ResourceSlice publication lags
// DaemonSet readiness (NVML discovery + building attributes + the Create call all take
// non-zero time after the kubelet-plugin pod flips Ready), so this polls rather than
// doing a one-shot comparison.
func GPUResourceSliceUUIDsMatch(apiClient *clients.Settings, nodeName string, expectedUUIDs map[string]bool,
	pollInterval, timeout time.Duration) error {
	var lastErr error

	pollErr := wait.PollUntilContextTimeout(context.TODO(), pollInterval, timeout, true,
		func(ctx context.Context) (bool, error) {
			reported, err := gpuResourceSliceUUIDs(ctx, apiClient, nodeName)
			if err != nil {
				glog.V(gpuparams.GpuLogLevel).Infof("ResourceSlice not ready yet on node '%s': %v", nodeName, err)
				lastErr = err

				return false, nil
			}

			if !maps.Equal(reported, expectedUUIDs) {
				lastErr = fmt.Errorf("ResourceSlice UUIDs %v do not match expected UUIDs %v on node '%s'",
					slices.Sorted(maps.Keys(reported)), slices.Sorted(maps.Keys(expectedUUIDs)), nodeName)

				return false, nil
			}

			return true, nil
		})
	if pollErr != nil {
		return fmt.Errorf("ResourceSlice inventory for node '%s' never matched expected UUIDs: %w", nodeName, lastErr)
	}

	return nil
}

// gpuResourceSliceUUIDs lists ResourceSlices published by the gpu.nvidia.com driver for
// the given node and returns the set of UUIDs published in each Device's "uuid"
// attribute.
func gpuResourceSliceUUIDs(ctx context.Context, apiClient *clients.Settings, nodeName string) (map[string]bool, error) {
	fieldSelector := fmt.Sprintf("%s=%s,%s=%s",
		resourcev1.ResourceSliceSelectorNodeName, nodeName,
		resourcev1.ResourceSliceSelectorDriver, dra.GPUDriverName)

	slicesList, err := apiClient.K8sClient.ResourceV1().ResourceSlices().List(ctx, metav1.ListOptions{
		FieldSelector: fieldSelector,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to list ResourceSlices for node '%s': %w", nodeName, err)
	}

	if len(slicesList.Items) == 0 {
		return nil, fmt.Errorf("no ResourceSlice found for driver '%s' on node '%s'", dra.GPUDriverName, nodeName)
	}

	type poolSlices struct {
		generation int64
		count      int64
		slices     []resourcev1.ResourceSlice
	}

	currentPools := make(map[string]poolSlices)
	for _, slice := range slicesList.Items {
		poolName := slice.Spec.Pool.Name
		pool, ok := currentPools[poolName]
		generation := slice.Spec.Pool.Generation
		if !ok || generation > pool.generation {
			currentPools[poolName] = poolSlices{
				generation: generation,
				count:      slice.Spec.Pool.ResourceSliceCount,
				slices:     []resourcev1.ResourceSlice{slice},
			}
			continue
		}
		if generation == pool.generation {
			pool.slices = append(pool.slices, slice)
			currentPools[poolName] = pool
		}
	}

	uuids := make(map[string]bool)
	for poolName, pool := range currentPools {
		if int64(len(pool.slices)) != pool.count {
			return nil, fmt.Errorf("ResourceSlice pool '%s' generation %d is incomplete: found %d of %d slices",
				poolName, pool.generation, len(pool.slices), pool.count)
		}

		for _, slice := range pool.slices {
			for _, device := range slice.Spec.Devices {
				attr, ok := device.Attributes[resourcev1.QualifiedName(dra.UUIDAttributeName)]
				if !ok || attr.StringValue == nil {
					return nil, fmt.Errorf("device '%s' in ResourceSlice '%s' has no '%s' string attribute",
						device.Name, slice.Name, dra.UUIDAttributeName)
				}

				uuids[*attr.StringValue] = true
			}
		}
	}

	return uuids, nil
}
