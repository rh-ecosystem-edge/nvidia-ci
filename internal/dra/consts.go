package dra

import "github.com/rh-ecosystem-edge/nvidia-ci/internal/draconsts"

const (
	// Driver Helm chart constants
	DriverReleaseName = "nvidia-dra-driver-gpu"
	DriverNamespace   = "nvidia-dra-driver-gpu"
	DriverChartName   = "nvidia-dra-driver-gpu"

	// Driver Kubernetes resource constants
	KubeletPluginDaemonSetName = "nvidia-dra-driver-gpu-kubelet-plugin"
	ComponentLabelKey          = "nvidia-dra-driver-gpu-component"
	ComponentController        = "controller"
	ComponentKubeletPlugin     = "kubelet-plugin"

	// API constants
	APIGroup              = "resource.k8s.io"
	DeviceClassesResource = "deviceclasses"

	// DRA driver API naming constants are defined in internal/draconsts (leaf
	// package) and aliased here so existing references keep working while
	// internal/wait can use them without an import cycle with this package.
	GPUDriverName       = draconsts.GPUDriverName
	VFIODeviceClassName = draconsts.VFIODeviceClassName
	UUIDAttributeName   = draconsts.UUIDAttributeName
)
