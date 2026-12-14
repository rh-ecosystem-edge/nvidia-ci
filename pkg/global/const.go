package global

import "time"

const (
	UndefinedValue           = "undefined"
	OperatorVersionFile      = "operator.version"
	OpenShiftVersionFile     = "ocp.version"
	DriverBranchVersionsFile = "driver.branches"

	GPUOperatorNamespace      = "nvidia-gpu-operator"
	NFDOperatorNamespace      = "openshift-nfd"
	NFDOperatorDeploymentName = "nfd-controller-manager"
	NFDOperandDeploymentName  = "nfd-master"

	GPUOperatorDumpLabel = "gpu-operator"
	NFDOperatorDumpLabel = "nfd-operator"

	GPUCapacityKey     = "nvidia.com/gpu"
	GPUPresentLabel    = "nvidia.com/gpu.present"
	GPUCountLabelKey   = "nvidia.com/gpu.count"
	GPUProductLabelKey = "nvidia.com/gpu.product"

	CatalogSourceNamespace           = "openshift-marketplace"
	CustomCatalogSourcePublisherName = "Red Hat"
	CustomCatalogSourceDisplayName   = "Certified Operators Custom"

	SleepDuration = 30 * time.Second
	WaitDuration  = 4 * time.Minute
)
