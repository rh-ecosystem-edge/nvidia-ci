package tsparams

var (
	// EnvPrepLabelSuite represents the environment preparation label that can be
	// used for test cases selection.
	EnvPrepLabelSuite = "envprep"

	// EnvPrepLabels represents the range of labels that can be used for
	// environment preparation test cases selection.
	EnvPrepLabels = append([]string{"nvidia-ci"}, EnvPrepLabelSuite)

	// EnvPrepReporterNamespacesToDump tells to the reporter from where to collect
	// logs in case an environment preparation step fails.
	EnvPrepReporterNamespacesToDump = map[string]string{
		"openshift-nfd":       "nfd",
		"nvidia-gpu-operator": "gpu-operator",
		"openshift-cnv":       "cnv",
	}
)
