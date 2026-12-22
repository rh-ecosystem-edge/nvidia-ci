package tsparams

import (
	nvidiagpuv1 "github.com/NVIDIA/gpu-operator/api/nvidia/v1"
	"github.com/openshift-kni/k8sreporter"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/gpuparams"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/global"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/nfd"
)

var (
	// Labels represents the range of labels that can be used for test cases selection.
	MpsLabels = append(gpuparams.Labels, gpuparams.Label)

	// ReporterNamespacesToDump tells to the reporter from where to collect logs.
	MpsReporterNamespacesToDump = map[string]string{
		nfd.OperatorNamespace:       nfd.OperatorDumpLabel,
		global.GPUOperatorNamespace: global.GPUOperatorDumpLabel,
		"mps-testing":               "mps-testing",
	}

	// ReporterCRDsToDump tells to the reporter what CRs to dump.
	MpsReporterCRDsToDump = []k8sreporter.CRData{
		{Cr: &nvidiagpuv1.ClusterPolicyList{}},
	}
)
