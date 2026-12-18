package tsparams

var (
	// PreflightLabelSuite represents the environment prerequisites label that can be
	// used for test cases selection.
	PreflightLabelSuite = "preflight"

	// PreflightLabels represents the range of labels that can be used for preflight
	// test cases selection.
	PreflightLabels = append([]string{"nvidia-ci"}, PreflightLabelSuite)

	// PreflightReporterNamespacesToDump tells to the reporter from where to collect
	// logs in case a preflight check fails.
	PreflightReporterNamespacesToDump = map[string]string{
		"openshift-cnv":       "cnv",
		"openshift-nfd":       "nfd",
		"nvidia-gpu-operator": "gpu-operator",
	}
)
