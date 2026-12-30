package nfd

import (
	nfdv1 "github.com/openshift/cluster-nfd-operator/api/v1"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/deploy"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/clients"
)

// NoConfigurationExists reports whether no NFD NodeFeatureDiscovery CR exists. A missing NFD
// CRD also means that no configuration exists.
func NoConfigurationExists(apiClient *clients.Settings) (bool, error) {
	result, err := clients.ListResources(apiClient, &nfdv1.NodeFeatureDiscoveryList{},
		"NFD custom resources")
	if err != nil {
		return false, err
	}

	return result != clients.ResourceListHasObjects, nil
}

// CheckPreflight checks NFD custom resource instances and CSV presence before setup.
func CheckPreflight(apiClient *clients.Settings, installOperator bool) error {
	return deploy.CheckOperatorPreflight(apiClient, deploy.OperatorPreflightConfig{
		PackageName:     Package,
		CSVNamespace:    OperatorNamespace,
		InstallOperator: installOperator,
		CustomResources: []deploy.CustomResourceCheck{
			{
				List: &nfdv1.NodeFeatureDiscoveryList{},
				Name: "NodeFeatureDiscovery",
			},
		},
	})
}
