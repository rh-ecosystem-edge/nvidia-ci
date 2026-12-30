package nfd

import (
	"context"
	"fmt"

	nfdv1 "github.com/openshift/cluster-nfd-operator/api/v1"
	operatorsv1alpha1 "github.com/operator-framework/api/pkg/operators/v1alpha1"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/clients"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/deployment"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/olm"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
)

// ConfigurationExists reports whether an NFD NodeFeatureDiscovery CR already exists. When
// missingCRDMeansNoConfiguration is true, a missing CRD is treated as no configuration. A
// pre-installed operator must provide the CRD, so its caller must pass false.
func ConfigurationExists(
	apiClient *clients.Settings, missingCRDMeansNoConfiguration bool) (bool, error) {
	configurations := &nfdv1.NodeFeatureDiscoveryList{}
	if err := apiClient.List(context.TODO(), configurations); err != nil {
		if missingCRDMeansNoConfiguration &&
			(apierrors.IsNotFound(err) || meta.IsNoMatchError(err)) {
			return false, nil
		}
		return false, fmt.Errorf("failed to list NFD custom resources: %w", err)
	}
	return len(configurations.Items) > 0, nil
}

// InstallationArtifactsExist reports whether an NFD CSV exists in the NFD namespace. The CSV is
// the quick taint signal for OLM and bundle installs. It intentionally does not detect a
// Subscription-only failed catalog install.
func InstallationArtifactsExist(apiClient *clients.Settings) (bool, error) {
	csvs, err := olm.ListClusterServiceVersionWithNamePattern(
		apiClient, Package, OperatorNamespace)
	if err != nil {
		return false, fmt.Errorf("failed to list NFD CSVs in namespace %q: %w",
			OperatorNamespace, err)
	}
	return len(csvs) > 0, nil
}

// InstalledOperatorCSV validates an existing NFD operator installation and returns its unique
// CSV. It does not require the NFD CR deployment because configuration is test-owned.
func InstalledOperatorCSV(apiClient *clients.Settings) (*olm.ClusterServiceVersionBuilder, error) {
	csvs, err := olm.ListClusterServiceVersionWithNamePattern(
		apiClient, Package, OperatorNamespace)
	if err != nil {
		return nil, fmt.Errorf("failed to list NFD CSVs in namespace %q: %w", OperatorNamespace, err)
	}
	if len(csvs) != 1 {
		return nil, fmt.Errorf("expected exactly one NFD CSV in namespace %q, found %d",
			OperatorNamespace, len(csvs))
	}
	if csvs[0].Definition.Status.Phase != operatorsv1alpha1.CSVPhaseSucceeded {
		return nil, fmt.Errorf("NFD CSV %q in namespace %q has phase %q, want %q",
			csvs[0].Definition.Name, OperatorNamespace,
			csvs[0].Definition.Status.Phase, operatorsv1alpha1.CSVPhaseSucceeded)
	}

	operatorDeployment, err := deployment.Pull(apiClient, nfdOperatorDeploymentName, OperatorNamespace)
	if err != nil {
		return nil, fmt.Errorf("failed to pull NFD operator Deployment %q: %w",
			nfdOperatorDeploymentName, err)
	}
	if !operatorDeployment.IsReady(NFDOperatorTimeout) {
		return nil, fmt.Errorf("NFD operator Deployment %q is not ready", nfdOperatorDeploymentName)
	}

	return csvs[0], nil
}
