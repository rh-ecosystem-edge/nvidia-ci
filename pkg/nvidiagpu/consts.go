package nvidiagpu

import "time"

const (
	NvidiaGPUNamespace = "nvidia-gpu-operator"

	NvidiaGPULabel                   = "feature.node.kubernetes.io/pci-10de.present"
	GPUPresentLabel                  = "nvidia.com/gpu.present"
	GPUCapacityKey                   = "nvidia.com/gpu"
	DevicePluginLabel                = "app=nvidia-device-plugin-daemonset"
	DriverComponentLabelSelector     = "app.kubernetes.io/component=nvidia-driver"
	OperatorGroupName                = "gpu-og"
	OperatorDeployment               = "gpu-operator"
	SubscriptionName                 = "gpu-subscription"
	SubscriptionNamespace            = "nvidia-gpu-operator"
	CatalogSourceDefault             = "certified-operators"
	CatalogSourceNamespace           = "openshift-marketplace"
	Package                          = "gpu-operator-certified"
	ClusterPolicyName                = "gpu-cluster-policy"
	OperatorDefaultMasterBundleImage = "ghcr.io/nvidia/gpu-operator/gpu-operator-bundle:main-latest"

	// GPUClusterName is the required metadata.name of the singleton GPUCluster CR (the
	// GPU Operator's DRA-based software-enablement stack, introduced in GPU Operator
	// 26.7.0). Upstream enforces this exact name via CRD validation.
	GPUClusterName = "gpu-cluster"

	// GPUClusterAPIGroup, GPUClusterAPIVersion and GPUClusterResource identify the
	// GPUCluster CRD (nvidia.com/v1alpha1, resource "gpuclusters") for discovery.
	// GPUClusterBuilder uses the generated Go type from the vendored GPU Operator module.
	GPUClusterAPIGroup   = "nvidia.com"
	GPUClusterAPIVersion = "v1alpha1"
	GPUClusterResource   = "gpuclusters"

	// NativeDRAOwnerLabelKey/NativeDRAOwnerLabelValue mark an NVIDIADriver object as created
	// by this test suite's native-dra testcase. NVIDIADriver has no enforced/well-known name
	// (unlike GPUCluster), so cleanup code that needs to discover an instance by listing
	// (e.g. a standalone cleanup run in a separate process that doesn't have the exact name in
	// memory) must scope that list to this label, never list unfiltered: an unfiltered list
	// would also match - and risk deleting - a cluster's pre-existing native DRA installation
	// that this suite never created.
	NativeDRAOwnerLabelKey   = "nvidia-ci.rh-ecosystem-edge.io/created-by"
	NativeDRAOwnerLabelValue = "native-dra-test"

	// MIGDeviceClassName is the DeviceClass (resource.k8s.io) the NVIDIA DRA driver's GPU
	// kubelet-plugin publishes for MIG-sliced devices, whether the MIG partitions were
	// created statically (out of band, before the driver starts) or dynamically via the
	// DynamicMIGFeatureGate.
	MIGDeviceClassName = "mig.nvidia.com"

	// GPUDeviceClassName is the DeviceClass (resource.k8s.io) the NVIDIA DRA driver's
	// kubelet-plugin publishes for whole-GPU allocation. A ResourceClaimTemplate
	// requesting this class allocates an entire GPU through DRA, replacing the
	// device-plugin based nvidia.com/gpu resource which is not deployed by GPUCluster.
	GPUDeviceClassName = "gpu.nvidia.com"

	// ComputeDomainDaemonDeviceClassName is the DeviceClass the NVIDIA DRA driver's
	// compute-domain capability publishes for the per-node IMEX daemon that workloads
	// join by referencing a compute domain channel claim.
	ComputeDomainDaemonDeviceClassName = "compute-domain-daemon.nvidia.com"

	// ComputeDomainChannelDeviceClassName is the DeviceClass the NVIDIA DRA driver's
	// compute-domain capability publishes for the IMEX channel of a ComputeDomain.
	// The compute-domain controller renders a ResourceClaimTemplate for this class
	// per ComputeDomain.spec.channel.resourceClaimTemplate.name.
	ComputeDomainChannelDeviceClassName = "compute-domain-default-channel.nvidia.com"

	// ComputeDomainLabelKey labels the per-ComputeDomain daemon pods (and the DaemonSet
	// selecting them) with the UID of the ComputeDomain resource they belong to.
	ComputeDomainLabelKey = "resource.nvidia.com/computeDomain"

	// DynamicMIGFeatureGate is the DRA driver feature gate name (rendered into the
	// FEATURE_GATES environment variable via GPUCluster.spec.draDriver.featureGates) that
	// enables on-demand MIG partition creation/teardown per ResourceClaim, using the
	// Kubernetes Partitionable Devices feature (KEP-4815), instead of requiring MIG
	// partitions to already exist on the node. Verified Alpha and disabled by default as
	// of DRA driver v0.5.0 (the version bundled by GPU Operator v26.7.x); mutually
	// exclusive with the driver's MPSSupport, PassthroughSupport and
	// NVMLDeviceHealthCheck feature gates.
	DynamicMIGFeatureGate = "DynamicMIG"

	// MIGCapableLabel marks a node as having at least one MIG-capable GPU; set by NFD/GFD.
	MIGCapableLabel = "nvidia.com/mig.capable"

	CustomCatalogSourcePublisherName = "Red Hat"

	CustomCatalogSourceDisplayName = "Certified Operators Custom"

	SleepDuration = 30 * time.Second

	WaitDuration = 4 * time.Minute

	DeletionPollInterval     = 30 * time.Second
	DeletionTimeoutDuration  = 5 * time.Minute
	MachineReadyWaitDuration = 15 * time.Minute

	NodeLabelingDelay = 2 * time.Minute

	CatalogSourceCreationDelay   = 30 * time.Second
	CatalogSourceReadyTimeout    = 4 * time.Minute
	PackageManifestCheckInterval = 30 * time.Second
	PackageManifestTimeout       = 5 * time.Minute
	GpuBundleDeploymentTimeout   = 5 * time.Minute

	OperatorDeploymentCreationDelay = 2 * time.Minute
	DeploymentCreationCheckInterval = 30 * time.Second
	DeploymentCreationTimeout       = 4 * time.Minute

	OperatorDeploymentReadyTimeout = 4 * time.Minute

	CsvSucceededCheckInterval = 60 * time.Second
	CsvSucceededTimeout       = 15 * time.Minute

	ClusterPolicyReadyCheckInterval = 60 * time.Second
	ClusterPolicyReadyTimeout       = 12 * time.Minute

	BurnPodCreationTimeout = 5 * time.Minute

	// BurnPodScheduledTimeout is the Phase 1 timeout: how long to wait for scheduling
	// confirmation (PodScheduled=True). A phase-1 failure means the scheduler did not
	// place the pod within the window; it does not necessarily mean no GPU node exists.
	BurnPodScheduledTimeout = 1 * time.Minute

	// BurnPodRunningTimeout is the Phase 2 timeout: how long to wait for the pod to reach
	// Running or Succeeded phase after scheduling is confirmed. This covers slow image pulls
	// and pods that complete very quickly between poll cycles.
	BurnPodRunningTimeout = 8 * time.Minute
	BurnPodSuccessTimeout = 8 * time.Minute

	BurnLogCollectionPeriod = 500 * time.Second

	CsvDeploymentSleepInterval = 2 * time.Minute

	BurnPodPostUpgradeCreationTimeout = 5 * time.Minute

	RedeployedBurnPodRunningTimeout   = 3 * time.Minute
	RedeployedBurnPodSuccessTimeout   = 8 * time.Minute
	RedeployedBurnLogCollectionPeriod = 500 * time.Second

	ClusterPolicyNotReadyCheckInterval = 15 * time.Second
	ClusterPolicyNotReadyTimeout       = 3 * time.Minute

	LabelCheckInterval = 15 * time.Second
	LabelCheckTimeout  = 3 * time.Minute
)
