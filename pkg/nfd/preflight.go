package nfd

import (
	"fmt"

	nfdv1 "github.com/openshift/cluster-nfd-operator/api/v1"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/deploy"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/clients"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/olm"
)

// ConfigurationExists reports whether an NFD NodeFeatureDiscovery CR already exists. A missing
// NFD CRD is an error because a pre-installed operator must serve it.
func ConfigurationExists(apiClient *clients.Settings) (bool, error) {
	result, err := clients.ListResources(apiClient, &nfdv1.NodeFeatureDiscoveryList{},
		"NFD custom resources")
	if err != nil {
		return false, err
	}
	if result == clients.ResourceListMissing {
		return false, fmt.Errorf("NFD CRD is not served")
	}

	return result == clients.ResourceListHasObjects, nil
}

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

// InstallationArtifactsExist reports whether an NFD CSV exists in the NFD namespace. The CSV is
// the quick taint signal for OLM and bundle installs. It intentionally does not detect a
// Subscription-only failed catalog install.
func InstallationArtifactsExist(apiClient *clients.Settings) (bool, error) {
	return olm.PackageCSVsExist(apiClient, Package, OperatorNamespace)
}

// CheckPreflight checks NFD custom resource instances and CSV presence before setup.
func CheckPreflight(apiClient *clients.Settings, installOperator bool) error {
	return deploy.CheckOperatorPreflight(apiClient, deploy.OperatorPreflightConfig{
		PackageName:     Package,
		CSVNamespace:    OperatorNamespace,
		InstallOperator: installOperator,
		CustomResources: []deploy.CustomResourceCheck{
			{
				List:               &nfdv1.NodeFeatureDiscoveryList{},
				Name:               "NodeFeatureDiscovery",
				RequireKindOnReuse: true,
			},
		},
	})
}
