package tsparams

const (
	// LabelSuite represents gpu label that can be used for test cases selection.
	LabelSuite = "gpu"
	// GPUTestNamespace represents test case namespace name.
	GPUTestNamespace = "test-gpu-burn"
	// NetworkLabelSuite represents Netowrk Operator  label that can be used for test cases selection.
	NetworkLabelSuite = "nno"

	// NFDOperatorDumpLabel is the reporter label for the NFD operator namespace.
	NFDOperatorDumpLabel = "nfd-operator"
	// GPUOperatorDumpLabel is the reporter label for the GPU operator namespace.
	GPUOperatorDumpLabel = "gpu-operator"

	// NFDOperatorNamespace is the namespace where the NFD operator is installed.
	NFDOperatorNamespace = "openshift-nfd"
	// GPUOperatorNamespace is the namespace where the GPU operator is installed.
	GPUOperatorNamespace = "nvidia-gpu-operator"
)
