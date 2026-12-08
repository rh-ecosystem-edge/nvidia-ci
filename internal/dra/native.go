package dra

import (
	"fmt"
	"time"

	"github.com/golang/glog"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/gpuparams"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/wait"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/clients"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/nvidiagpu"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/olm"
)

// NativeDRADriver deploys the DRA driver using the GPU Operator's native
// NVIDIADriver/GPUCluster workflow (GPU Operator >= 26.7.0), instead of the
// standalone Helm chart. This is the NVIDIA-1658 migration target.
//
// The native workflow replaces the standalone chart's Helm release with two
// cluster-scoped CRs that the GPU Operator reconciles:
//   - NVIDIADriver: manages the driver + DRA kubelet plugin DaemonSets
//   - GPUCluster: manages the DRA controller and resource advertisement
//
// Both CRs are built from the GPU Operator CSV's alm-examples, which carry the
// upstream-tested default spec. They are labeled with the nvidia-ci owner label
// so cleanup can distinguish suite-created objects from pre-existing ones.

const (
	// NativeDriverMode is the env var value that selects the native DRA path.
	NativeDriverMode = "native"

	// HelmDriverMode is the env var value that selects the legacy Helm chart path.
	HelmDriverMode = "helm"

	// DefaultDriverMode is the DRA driver mode used when DRA_DRIVER_MODE is unset.
	DefaultDriverMode = NativeDriverMode

	// NativeDRAReadinessTimeout bounds the wait for NVIDIADriver and GPUCluster
	// to reach the ready state after their CRs are created.
	NativeDRAReadinessTimeout = 12 * time.Minute

	// NativeDRAReadinessInterval is the poll interval for native DRA readiness.
	NativeDRAReadinessInterval = 30 * time.Second
)

// NativeDRAResult holds the objects created by DeployNativeDRADriver, so
// callers can inspect them and tear them down again.
type NativeDRAResult struct {
	NVIDIADriverName string
	GPUClusterName   string
	// NVIDIADriverCreated records whether this call actually created the
	// NVIDIADriver (vs. finding one that already existed). Cleanup should
	// only delete objects it created.
	NVIDIADriverCreated bool
	// GPUClusterCreated records whether this call actually created the GPUCluster.
	GPUClusterCreated bool
}

// DeployNativeDRADriver deploys the DRA driver using the GPU Operator's native
// NVIDIADriver/GPUCluster workflow. It pulls the alm-examples from the
// installed GPU Operator CSV, creates both CRs (labeled as owned by this suite),
// and waits for them to reach the ready state.
//
// Prerequisites:
//   - GPU Operator >= 26.7.0 installed (OLM, from the certified catalog)
//   - The GPUCluster CRD must be served (check with nvidiagpu.IsGPUClusterCRDServed)
//
// The function is idempotent: pre-existing NVIDIADriver/GPUCluster objects are
// adopted (not re-created, not deleted on cleanup), matching how the nvidiagpu
// suite's native-dra test handles them.
func DeployNativeDRADriver(apiClient *clients.Settings, logLevel glog.Level) (*NativeDRAResult, error) {
	result := &NativeDRAResult{
		NVIDIADriverName: "",
		GPUClusterName:   nvidiagpu.GPUClusterName,
	}

	// Check that the GPUCluster CRD is served (GPU Operator >= 26.7.0)
	glog.V(logLevel).Infof("Checking GPUCluster CRD is served (requires GPU Operator >= 26.7.0)")

	gpuClusterCRDServed, err := nvidiagpu.IsGPUClusterCRDServed(apiClient)
	if err != nil {
		return result, fmt.Errorf("error checking GPUCluster CRD availability: %w", err)
	}

	if !gpuClusterCRDServed {
		return result, fmt.Errorf("GPUCluster CRD is not served - the installed GPU Operator " +
			"version does not support the native DRA workflow (requires >= 26.7.0)")
	}

	// Get the alm-examples from the installed GPU Operator CSV
	glog.V(logLevel).Infof("Pulling alm-examples from installed GPU Operator CSV")

	csvList, err := olm.ListClusterServiceVersion(apiClient, nvidiagpu.NvidiaGPUNamespace)
	if err != nil {
		return result, fmt.Errorf("error listing CSVs in GPU Operator namespace: %w", err)
	}

	if len(csvList) == 0 {
		return result, fmt.Errorf("no CSVs found in namespace %s - GPU Operator not installed",
			nvidiagpu.NvidiaGPUNamespace)
	}

	csv := csvList[0]
	almExamples, err := csv.GetAlmExamples()
	if err != nil {
		return result, fmt.Errorf("error getting alm-examples from CSV %s: %w",
			csv.Definition.Name, err)
	}

	// Deploy NVIDIADriver
	glog.V(logLevel).Infof("Creating NVIDIADriver from alm-examples")

	nvidiaDriverBuilder := nvidiagpu.NewNVIDIADriverBuilderFromObjectString(apiClient, almExamples)
	if nvidiaDriverBuilder.Definition == nil {
		return result, fmt.Errorf("NVIDIADriver builder has nil definition - " +
			"alm-examples may not contain an NVIDIADriver example")
	}

	// Label as owned by this suite (same pattern as the nvidiagpu native-dra test)
	if nvidiaDriverBuilder.Definition.Labels == nil {
		nvidiaDriverBuilder.Definition.Labels = map[string]string{}
	}
	nvidiaDriverBuilder.Definition.Labels[nvidiagpu.NativeDRAOwnerLabelKey] = nvidiagpu.NativeDRAOwnerLabelValue

	nvidiaDriverPreExisted := nvidiaDriverBuilder.Exists()

	createdNVIDIADriver, err := nvidiaDriverBuilder.Create()
	if err != nil {
		return result, fmt.Errorf("error creating NVIDIADriver: %w", err)
	}

	result.NVIDIADriverName = createdNVIDIADriver.Definition.Name
	result.NVIDIADriverCreated = !nvidiaDriverPreExisted

	// Wait for NVIDIADriver to be ready
	glog.V(logLevel).Infof("Waiting for NVIDIADriver '%s' to be ready", result.NVIDIADriverName)

	err = wait.NVIDIADriverReady(apiClient, result.NVIDIADriverName,
		NativeDRAReadinessInterval, NativeDRAReadinessTimeout)
	if err != nil {
		return result, fmt.Errorf("error waiting for NVIDIADriver '%s' to be ready: %w",
			result.NVIDIADriverName, err)
	}

	glog.V(logLevel).Infof("NVIDIADriver '%s' is ready", result.NVIDIADriverName)

	// Deploy GPUCluster
	glog.V(logLevel).Infof("Creating GPUCluster from alm-examples")

	gpuClusterBuilder := nvidiagpu.NewGPUClusterBuilderFromObjectString(apiClient, almExamples)
	if gpuClusterBuilder.Definition == nil {
		return result, fmt.Errorf("GPUCluster builder has nil definition - " +
			"alm-examples may not contain a GPUCluster example")
	}

	// Label as owned by this suite
	gpuClusterLabels := gpuClusterBuilder.Definition.GetLabels()
	if gpuClusterLabels == nil {
		gpuClusterLabels = map[string]string{}
	}
	gpuClusterLabels[nvidiagpu.NativeDRAOwnerLabelKey] = nvidiagpu.NativeDRAOwnerLabelValue
	gpuClusterBuilder.Definition.SetLabels(gpuClusterLabels)

	gpuClusterPreExisted := gpuClusterBuilder.Exists()

	_, err = gpuClusterBuilder.Create()
	if err != nil {
		return result, fmt.Errorf("error creating GPUCluster: %w", err)
	}

	result.GPUClusterCreated = !gpuClusterPreExisted

	// Wait for GPUCluster to be ready
	glog.V(logLevel).Infof("Waiting for GPUCluster '%s' to be ready", result.GPUClusterName)

	err = wait.GPUClusterReady(apiClient, result.GPUClusterName,
		NativeDRAReadinessInterval, NativeDRAReadinessTimeout)
	if err != nil {
		return result, fmt.Errorf("error waiting for GPUCluster '%s' to be ready: %w",
			result.GPUClusterName, err)
	}

	glog.V(logLevel).Infof("GPUCluster '%s' is ready", result.GPUClusterName)

	return result, nil
}

// CleanupNativeDRADriver removes the NVIDIADriver and GPUCluster objects
// created by DeployNativeDRADriver. Only objects that DeployNativeDRADriver
// actually created are deleted (pre-existing ones are left alone). The
// GPUCluster is deleted first (and awaited) because its finalizer is processed
// by the still-running GPU Operator; deleting NVIDIADriver first would kill
// that controller and risk a stuck finalizer.
func CleanupNativeDRADriver(apiClient *clients.Settings, result *NativeDRAResult, timeout time.Duration) error {
	if result == nil {
		return nil
	}

	// Delete GPUCluster first (see function comment for ordering rationale)
	if result.GPUClusterCreated && result.GPUClusterName != "" {
		glog.V(gpuparams.GpuLogLevel).Infof("Deleting GPUCluster '%s'", result.GPUClusterName)

		gpuClusterBuilder, err := nvidiagpu.PullGPUCluster(apiClient, result.GPUClusterName)
		if err == nil {
			err = gpuClusterBuilder.DeleteAndWait(timeout)
			if err != nil {
				return fmt.Errorf("error deleting GPUCluster '%s': %w", result.GPUClusterName, err)
			}
		}
	}

	// Delete NVIDIADriver
	if result.NVIDIADriverCreated && result.NVIDIADriverName != "" {
		glog.V(gpuparams.GpuLogLevel).Infof("Deleting NVIDIADriver '%s'", result.NVIDIADriverName)

		nvidiaDriverBuilder, err := nvidiagpu.PullNVIDIADriver(apiClient, result.NVIDIADriverName)
		if err == nil {
			_, err = nvidiaDriverBuilder.Delete()
			if err != nil {
				return fmt.Errorf("error deleting NVIDIADriver '%s': %w", result.NVIDIADriverName, err)
			}
		}
	}

	return nil
}
