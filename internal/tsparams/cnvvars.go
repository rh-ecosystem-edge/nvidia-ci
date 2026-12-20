package tsparams

var (
	// VMGPUBurnLabelSuite represents the VM gpuburn label that can be
	// used for test cases selection.
	VMGPUBurnLabelSuite = "vmgpuburn"

	// VMGPUBurnLabels represents the range of labels that can be used for
	// VM gpuburn test cases selection.
	VMGPUBurnLabels = append([]string{"nvidia-ci"}, VMGPUBurnLabelSuite)

	// VMGPUBurnReporterNamespacesToDump tells the reporter from where to collect
	// logs in case a VM gpuburn test fails.
	VMGPUBurnReporterNamespacesToDump = map[string]string{
		"nvidia-gpu-operator": "gpu-operator",
		"openshift-cnv":       "cnv",
		"vm-gpuburn-test":     "vm-gpuburn",
	}
)

var (
	// CNVLabelSuite represents the OpenShift Virtualization (CNV) label that can be
	// used for test cases selection.
	CNVLabelSuite = "cnv"

	// CNVLabels represents the range of labels that can be used for CNV test cases
	// selection.
	CNVLabels = append([]string{"nvidia-ci"}, CNVLabelSuite)

	// CNVReporterNamespacesToDump tells to the reporter from where to collect logs.
	CNVReporterNamespacesToDump = map[string]string{
		"openshift-cnv": "cnv",
	}
)
