// Package draconsts holds the DRA driver API naming constants. It is a leaf
// package so that both internal/dra (deployment) and internal/wait (polling)
// can reference the names without creating an import cycle.
package draconsts

const (
	// GPUDriverName is the DRA driver name for whole-GPU allocation, used both as
	// the DeviceClass name and as the ResourceSlice.Spec.Driver value.
	GPUDriverName = "gpu.nvidia.com"

	// VFIODeviceClassName selects the same underlying devices as GPUDriverName,
	// filtered to those tagged for VFIO passthrough.
	VFIODeviceClassName = "vfio.gpu.nvidia.com"

	// UUIDAttributeName is the per-device attribute key the driver publishes on
	// each ResourceSlice device, sourced from NVML.
	UUIDAttributeName = "uuid"
)
