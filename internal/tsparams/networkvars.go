package tsparams

import (
	nvidianetworkv1alpha1 "github.com/Mellanox/network-operator/api/v1alpha1"
	"github.com/openshift-kni/k8sreporter"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/networkparams"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/global"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/nvidianetwork"
)

var (
	// NetworkLabels represents the range of labels that can be used for test cases selection.
	NetworkLabels = append(networkparams.Labels, nvidianetwork.Label)

	// NetworkReporterNamespacesToDump tells to the reporter from where to collect logs.
	NetworkReporterNamespacesToDump = map[string]string{
		global.NFDOperatorNamespace: global.NFDOperatorDumpLabel,
		nvidianetwork.Namespace:     "network-operator",
	}

	// NetworkReporterCRDsToDump tells to the reporter what CRs to dump.
	NetworkReporterCRDsToDump = []k8sreporter.CRData{
		{Cr: &nvidianetworkv1alpha1.NicClusterPolicyList{}},
	}
)
