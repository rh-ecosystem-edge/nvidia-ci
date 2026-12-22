package tsparams

import (
	nvidiagpuv1 "github.com/NVIDIA/gpu-operator/api/nvidia/v1"
	nvidiagpuv1alpha1 "github.com/NVIDIA/gpu-operator/api/nvidia/v1alpha1"
	"github.com/openshift-kni/k8sreporter"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/gpuparams"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/global"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/nfd"
)

var (
	// Labels represents the range of labels that can be used for test cases selection.
	Labels = append(gpuparams.Labels, gpuparams.Label)

	// ReporterNamespacesToDump tells to the reporter from where to collect logs.
	ReporterNamespacesToDump = map[string]string{
		nfd.OperatorNamespace:       nfd.OperatorDumpLabel,
		global.GPUOperatorNamespace: global.GPUOperatorDumpLabel,
		gpuparams.GPUTestNamespace:  "test-gpu-burn",
	}

	// ReporterCRDsToDump tells to the reporter what CRs to dump.
	// GPUClusterList is temporary until GPU Operator 26.12 must-gather covers it (NVIDIA-1921).
	ReporterCRDsToDump = []k8sreporter.CRData{
		{Cr: &nvidiagpuv1.ClusterPolicyList{}},
		{Cr: &nvidiagpuv1alpha1.NVIDIADriverList{}},
		{Cr: &nvidiagpuv1alpha1.GPUClusterList{}},
	}
)
