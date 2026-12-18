package dra

import (
	"encoding/json"
	"fmt"
	"time"

	nvidiagpuv1 "github.com/NVIDIA/gpu-operator/api/nvidia/v1"
	"github.com/golang/glog"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/gpuparams"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/wait"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/clients"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/nvidiagpu"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/olm"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// NativeDRAOption customizes a native DRA deployment.
type NativeDRAOption func(*nativeDRAOptions)

// nativeDRAOptions holds the configurable aspects of a native DRA deployment.
type nativeDRAOptions struct {
	// passthroughSupport configures the DRA driver for VFIO GPU passthrough.
	passthroughSupport bool
}

// WithPassthroughSupport configures the DRA driver for VFIO GPU passthrough
// to virtual machines (KubeVirt): it enables the driver's PassthroughSupport
// and DeviceMetadata feature gates - with which the driver advertises every
// eligible GPU as a "vfio" device in addition to its "gpu" device, so claims
// on the vfio.gpu.nvidia.com DeviceClass can allocate - and disables DCGM
// and DCGM-exporter, which keep open handles on the GPUs and would block the
// driver's rebind of an allocated GPU to vfio-pci during claim preparation.
//
// The KubeVirt GPUsWithDRA/HostDevicesWithDRA feature gates must also be
// enabled for VMs to consume such claims (see
// cnv.EnsureKubevirtDRAFeatureGates).
func WithPassthroughSupport() NativeDRAOption {
	return func(o *nativeDRAOptions) { o.passthroughSupport = true }
}

// NativeDRADriver deploys the DRA driver using the GPU Operator's native
// NVIDIADriver/GPUCluster workflow (GPU Operator >= 26.7.0), instead of the
// standalone Helm chart. This is the NVIDIA-1658 migration target.
//
// The native workflow replaces the standalone chart's Helm release with two
// cluster-scoped CRs that the GPU Operator reconciles:
//   - NVIDIADriver: manages the driver + DRA kubelet plugin DaemonSets
//   - GPUCluster: manages the DRA controller and resource advertisement
//
// Deployment sequence (discovered through live validation on a bare-metal SNO):
//  1. Patch ClusterPolicy with spec.driver.useNvidiaDriverCRD=true so the
//     operator will process the NVIDIADriver CR (without this flag, the
//     nvidia-driver-controller skips reconciliation with "useNvidiaDriverCRD
//     is not enabled in ClusterPolicy")
//  2. Create NVIDIADriver CR and wait for it to become ready
//  3. Delete the ClusterPolicy (NVIDIADriver/GPUCluster and ClusterPolicy are
//     mutually exclusive: the gpucluster-controller refuses to reconcile while
//     a ClusterPolicy exists)
//  4. Create GPUCluster CR and wait for it to become ready
//
// Cleanup reverses the sequence: delete GPUCluster, delete NVIDIADriver, then
// recreate the ClusterPolicy (restoring the pre-DRA state for other suites).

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

	// ClusterPolicyPatchTimeout bounds the wait for ClusterPolicy to reconcile
	// after the useNvidiaDriverCRD patch is applied.
	ClusterPolicyPatchTimeout = 6 * time.Minute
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
	// ClusterPolicyExisted records whether a ClusterPolicy existed before this
	// call. If true, the ClusterPolicy was deleted by this function and
	// CleanupNativeDRADriver should recreate it from the saved alm-examples.
	ClusterPolicyExisted bool
	// ClusterPolicyDefinition holds the original ClusterPolicy spec (before the
	// useNvidiaDriverCRD patch and deletion), so cleanup can restore it.
	ClusterPolicyDefinition string
}

// DeployNativeDRADriver deploys the DRA driver using the GPU Operator's native
// NVIDIADriver/GPUCluster workflow. It:
//  1. Patches ClusterPolicy with useNvidiaDriverCRD=true (prerequisite for
//     NVIDIADriver reconciliation)
//  2. Creates NVIDIADriver from the GPU Operator CSV's alm-examples
//  3. Waits for NVIDIADriver to become ready
//  4. Deletes the ClusterPolicy (mutually exclusive with GPUCluster)
//  5. Creates GPUCluster from the alm-examples
//  6. Waits for GPUCluster to become ready
//
// Prerequisites:
//   - GPU Operator >= 26.7.0 installed (OLM, from the certified catalog)
//   - The GPUCluster CRD must be served (check with nvidiagpu.IsGPUClusterCRDServed)
//
// The function records whether it deleted a pre-existing ClusterPolicy and
// saves its definition, so CleanupNativeDRADriver can restore it.
func DeployNativeDRADriver(apiClient *clients.Settings, logLevel glog.Level,
	opts ...NativeDRAOption) (*NativeDRAResult, error) {
	result := &NativeDRAResult{
		NVIDIADriverName: "",
		GPUClusterName:   nvidiagpu.GPUClusterName,
	}

	options := &nativeDRAOptions{}
	for _, opt := range opts {
		opt(options)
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

	// Step 1: Patch ClusterPolicy with useNvidiaDriverCRD=true so the
	// nvidia-driver-controller will process the NVIDIADriver CR.
	glog.V(logLevel).Infof("Ensuring ClusterPolicy has spec.driver.useNvidiaDriverCRD=true")

	clusterPolicyExisted, clusterPolicyJSON, err := ensureUseNvidiaDriverCRD(apiClient)
	if err != nil {
		return result, fmt.Errorf("error patching ClusterPolicy: %w", err)
	}

	result.ClusterPolicyExisted = clusterPolicyExisted
	result.ClusterPolicyDefinition = clusterPolicyJSON

	if clusterPolicyExisted {
		glog.V(logLevel).Infof("ClusterPolicy existed; patched useNvidiaDriverCRD=true and saved definition for restore")
	} else {
		glog.V(logLevel).Infof("No ClusterPolicy found (already removed or never created)")
	}

	// Step 2: Create NVIDIADriver from alm-examples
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

	// Step 3: Wait for NVIDIADriver to be ready
	glog.V(logLevel).Infof("Waiting for NVIDIADriver '%s' to be ready", result.NVIDIADriverName)

	err = wait.NVIDIADriverReady(apiClient, result.NVIDIADriverName,
		NativeDRAReadinessInterval, NativeDRAReadinessTimeout)
	if err != nil {
		return result, fmt.Errorf("error waiting for NVIDIADriver '%s' to be ready: %w",
			result.NVIDIADriverName, err)
	}

	glog.V(logLevel).Infof("NVIDIADriver '%s' is ready", result.NVIDIADriverName)

	// Step 4: Delete the ClusterPolicy (mutually exclusive with GPUCluster).
	// NVIDIADriver is already ready, so the driver is managed by the NVIDIADriver
	// CR now; the ClusterPolicy is redundant and blocks GPUCluster reconciliation.
	if clusterPolicyExisted {
		glog.V(logLevel).Infof("Deleting ClusterPolicy '%s' (mutually exclusive with GPUCluster)",
			nvidiagpu.ClusterPolicyName)

		clusterPolicyBuilder, err := nvidiagpu.Pull(apiClient, nvidiagpu.ClusterPolicyName)
		if err == nil {
			_, err = clusterPolicyBuilder.Delete()
			if err != nil {
				return result, fmt.Errorf("error deleting ClusterPolicy '%s': %w",
					nvidiagpu.ClusterPolicyName, err)
			}
		}

		glog.V(logLevel).Infof("ClusterPolicy deleted")
	}

	// Step 5: Create GPUCluster from alm-examples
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

	if options.passthroughSupport {
		glog.V(logLevel).Infof("Configuring GPUCluster for VFIO passthrough support")
		if err := applyPassthroughSupport(gpuClusterBuilder.Definition); err != nil {
			return result, fmt.Errorf("failed to configure passthrough support: %w", err)
		}
	}

	_, err = gpuClusterBuilder.Create()
	if err != nil {
		return result, fmt.Errorf("error creating GPUCluster: %w", err)
	}

	result.GPUClusterCreated = !gpuClusterPreExisted

	// Step 6: Wait for GPUCluster to be ready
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
// created by DeployNativeDRADriver, and restores the ClusterPolicy that was
// deleted during deployment. Only objects that DeployNativeDRADriver actually
// created are deleted (pre-existing installations are left alone). The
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

	// Restore ClusterPolicy if it was deleted during deployment
	if result.ClusterPolicyExisted && result.ClusterPolicyDefinition != "" {
		glog.V(gpuparams.GpuLogLevel).Infof("Restoring ClusterPolicy from saved definition")

		// Unmarshal the saved definition directly into a ClusterPolicy struct
		// (NewBuilderFromObjectString expects alm-examples array format,
		// which is incompatible with a single saved object)
		var clusterPolicy nvidiagpuv1.ClusterPolicy
		if err := json.Unmarshal([]byte(result.ClusterPolicyDefinition), &clusterPolicy); err != nil {
			return fmt.Errorf("failed to unmarshal saved ClusterPolicy definition: %w", err)
		}

		// Clear server-managed metadata fields that cannot be set on Create()
		clusterPolicy.ResourceVersion = ""
		clusterPolicy.UID = ""
		clusterPolicy.CreationTimestamp = metav1.Time{}
		clusterPolicy.ManagedFields = nil

		clusterPolicyBuilder := nvidiagpu.NewBuilderFromDefinition(apiClient, &clusterPolicy)

		if !clusterPolicyBuilder.Exists() {
			_, err := clusterPolicyBuilder.Create()
			if err != nil {
				return fmt.Errorf("error restoring ClusterPolicy: %w", err)
			}

			glog.V(gpuparams.GpuLogLevel).Infof("Waiting for restored ClusterPolicy to be ready")

			err = wait.ClusterPolicyReady(apiClient, nvidiagpu.ClusterPolicyName,
				nvidiagpu.ClusterPolicyReadyCheckInterval, nvidiagpu.ClusterPolicyReadyTimeout)
			if err != nil {
				return fmt.Errorf("restored ClusterPolicy did not become ready: %w", err)
			}

			glog.V(gpuparams.GpuLogLevel).Infof("ClusterPolicy restored and ready")
		} else {
			glog.V(gpuparams.GpuLogLevel).Infof("ClusterPolicy already exists - skipping restore")
		}
	}

	return nil
}

// ensureUseNvidiaDriverCRD patches the ClusterPolicy with
// spec.driver.useNvidiaDriverCRD=true so the nvidia-driver-controller will
// process NVIDIADriver CRs. It returns:
//   - existed: whether a ClusterPolicy was found (false = no ClusterPolicy)
//   - originalJSON: the full ClusterPolicy JSON before any modification, for
//     restore on cleanup
//   - err: any error that occurred
//
// If no ClusterPolicy exists, the function is a no-op (returns existed=false,
// empty JSON) — the NVIDIADriver can still be created, though the operator
// may skip reconciliation until a ClusterPolicy with the flag is present.
func ensureUseNvidiaDriverCRD(apiClient *clients.Settings) (existed bool, originalJSON string, err error) {
	clusterPolicyBuilder, err := nvidiagpu.Pull(apiClient, nvidiagpu.ClusterPolicyName)
	if err != nil {
		// ClusterPolicy doesn't exist — nothing to patch
		return false, "", nil
	}

	// Save the original definition for restore on cleanup
	originalBytes, err := json.Marshal(clusterPolicyBuilder.Definition)
	if err != nil {
		return true, "", fmt.Errorf("failed to marshal ClusterPolicy definition: %w", err)
	}
	originalJSON = string(originalBytes)

	// Check if useNvidiaDriverCRD is already true
	useCRD := clusterPolicyBuilder.Definition.Spec.Driver.UseNvidiaDriverCRD
	if useCRD != nil && *useCRD {
		return true, originalJSON, nil
	}

	// Patch spec.driver.useNvidiaDriverCRD = true
	glog.V(gpuparams.GpuLogLevel).Infof("Patching ClusterPolicy spec.driver.useNvidiaDriverCRD=true")

	enabled := true
	clusterPolicyBuilder.Definition.Spec.Driver.UseNvidiaDriverCRD = &enabled

	_, err = clusterPolicyBuilder.Update(true)
	if err != nil {
		return true, originalJSON, fmt.Errorf("failed to patch ClusterPolicy: %w", err)
	}

	// Wait for the ClusterPolicy to reconcile with the new flag
	err = wait.ClusterPolicyReady(apiClient, nvidiagpu.ClusterPolicyName,
		nvidiagpu.ClusterPolicyReadyCheckInterval, ClusterPolicyPatchTimeout)
	if err != nil {
		return true, originalJSON, fmt.Errorf("ClusterPolicy did not reconcile after useNvidiaDriverCRD patch: %w", err)
	}

	return true, originalJSON, nil
}

// applyPassthroughSupport configures a GPUCluster definition for VFIO GPU
// passthrough (see WithPassthroughSupport). It is applied before the
// GPUCluster is created; DCGM/DCGM-exporter are disabled and the driver's
// passthrough feature gates are merged into any existing featureGates map.
func applyPassthroughSupport(gpuCluster *unstructured.Unstructured) error {
	// DCGM and DCGM-exporter must not run on nodes serving VFIO claims: they
	// hold open handles on the GPUs, which blocks the rebind to vfio-pci
	// during claim preparation.
	if err := unstructured.SetNestedField(gpuCluster.Object, false, "spec", "dcgm", "enabled"); err != nil {
		return fmt.Errorf("failed to disable dcgm: %w", err)
	}
	if err := unstructured.SetNestedField(gpuCluster.Object, false, "spec", "dcgmExporter", "enabled"); err != nil {
		return fmt.Errorf("failed to disable dcgmExporter: %w", err)
	}

	// Merge the passthrough feature gates into the existing featureGates map
	// (rendered as the FEATURE_GATES environment variable on the DRA driver
	// containers by the GPU Operator):
	//   - PassthroughSupport: advertise every eligible GPU as a "vfio" device
	//     in the node ResourceSlice, in addition to its "gpu" device, making
	//     claims on the vfio.gpu.nvidia.com DeviceClass allocatable
	//   - DeviceMetadata: expose the VFIO API device and per-device PCI
	//     metadata required by KubeVirt's virt-launcher
	// The map values are booleans (map[string]bool in the CRD).
	featureGates, _, _ := unstructured.NestedMap(gpuCluster.Object,
		"spec", "draDriver", "featureGates")
	if featureGates == nil {
		featureGates = map[string]interface{}{}
	}
	featureGates["PassthroughSupport"] = true
	featureGates["DeviceMetadata"] = true

	if err := unstructured.SetNestedMap(gpuCluster.Object, featureGates,
		"spec", "draDriver", "featureGates"); err != nil {
		return fmt.Errorf("failed to set draDriver featureGates: %w", err)
	}

	return nil
}
