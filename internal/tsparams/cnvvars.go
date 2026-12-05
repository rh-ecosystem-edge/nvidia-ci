package tsparams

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
