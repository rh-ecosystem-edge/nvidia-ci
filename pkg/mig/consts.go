package mig

const (
	// MIGDeviceClassName is the DeviceClass for MIG-sliced devices published by
	// the NVIDIA DRA driver.
	MIGDeviceClassName = "mig.nvidia.com"

	// DynamicMIGFeatureGate enables on-demand MIG partition creation and teardown.
	DynamicMIGFeatureGate = "DynamicMIG"

	// MIGCapableLabel marks a node with at least one MIG-capable GPU.
	MIGCapableLabel = "nvidia.com/mig.capable"
)
