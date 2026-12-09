package vm

import "time"

const (
	// KubevirtAPIGroup is the API group for kubevirt.io resources.
	KubevirtAPIGroup = "kubevirt.io"

	// KubevirtAPIVersion is the API version for kubevirt VM/VMI resources.
	KubevirtAPIVersion = "v1"

	// CDIAPIGroup is the API group for CDI DataVolume resources.
	CDIAPIGroup = "cdi.kubevirt.io"

	// CDIAPIVersion is the API version for CDI DataVolume resources.
	CDIAPIVersion = "v1beta1"

	// VMKind is the Kind for VirtualMachine resources.
	VMKind = "VirtualMachine"

	// VMIKind is the Kind for VirtualMachineInstance resources.
	VMIKind = "VirtualMachineInstance"

	// DataVolumeKind is the Kind for DataVolume resources.
	DataVolumeKind = "DataVolume"

	// VMIRunningTimeout bounds the wait for a VMI to reach Running phase
	// with the Ready condition true.
	VMIRunningTimeout = 5 * time.Minute

	// VMIRunningInterval is the poll interval for VMI readiness.
	VMIRunningInterval = 15 * time.Second

	// DataVolumeReadyTimeout bounds the wait for a DataVolume to become Ready.
	DataVolumeReadyTimeout = 10 * time.Minute

	// DataVolumeReadyInterval is the poll interval for DataVolume readiness.
	DataVolumeReadyInterval = 15 * time.Second

	// DefaultVMCores is the default number of vCPUs per VM.
	DefaultVMCores = 4

	// DefaultVMMemory is the default memory per VM.
	DefaultVMMemory = "8Gi"

	// DefaultDiskSize is the default root disk size.
	DefaultDiskSize = "12Gi"

	// DefaultMachineType is the default QEMU machine type.
	DefaultMachineType = "q35"

	// CloudUser is the default user created by cloud-init in the guest.
	CloudUser = "cloud-user"

	// CloudInitUserDataLimit is the maximum size of inline cloud-init
	// userData accepted by the kubevirt.io admission webhook. Payloads
	// larger than this are offloaded to a Secret and referenced via
	// cloudInitNoCloud.userDataSecretRef.
	CloudInitUserDataLimit = 2048

	// CloudInitSecretKey is the key in the cloud-init Secret holding the
	// userData payload.
	CloudInitSecretKey = "userdata"
)
