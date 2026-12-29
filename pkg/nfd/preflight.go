package nfd

import (
	"context"
	"fmt"
	"strings"

	nfdv1 "github.com/openshift/cluster-nfd-operator/api/v1"
	operatorsv1alpha1 "github.com/operator-framework/api/pkg/operators/v1alpha1"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/clients"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/deployment"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/olm"
	corev1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	goclient "sigs.k8s.io/controller-runtime/pkg/client"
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

// InstallationArtifactsExist reports whether any NFD operator installation artifact exists. This
// includes a partial installation; callers must not repair such a setup.
func InstallationArtifactsExist(apiClient *clients.Settings) (bool, error) {
	checks := []func() (bool, error){
		func() (bool, error) { return namespaceExists(apiClient) },
		func() (bool, error) { return operatorGroupExists(apiClient) },
		func() (bool, error) { return subscriptionExists(apiClient) },
		func() (bool, error) { return csvsExist(apiClient) },
		func() (bool, error) { return deploymentExists(apiClient, nfdOperatorDeploymentName) },
		func() (bool, error) { return deploymentExists(apiClient, nfdCRDeploymentName) },
	}

	for _, exists := range checks {
		found, err := exists()
		if err != nil {
			return false, err
		}
		if found {
			return true, nil
		}
	}

	return false, nil
}

func namespaceExists(apiClient *clients.Settings) (bool, error) {
	_, err := apiClient.Namespaces().Get(context.TODO(), OperatorNamespace, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("failed to inspect NFD namespace %q: %w", OperatorNamespace, err)
	}
	return true, nil
}

func operatorGroupExists(apiClient *clients.Settings) (bool, error) {
	_, err := apiClient.OperatorGroups(OperatorNamespace).Get(
		context.TODO(), nfdOperatorGroupName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("failed to inspect NFD OperatorGroup %q: %w", nfdOperatorGroupName, err)
	}
	return true, nil
}

func subscriptionExists(apiClient *clients.Settings) (bool, error) {
	_, err := apiClient.Subscriptions(OperatorNamespace).Get(
		context.TODO(), nfdSubscriptionName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("failed to inspect NFD Subscription %q: %w", nfdSubscriptionName, err)
	}
	return true, nil
}

func csvsExist(apiClient *clients.Settings) (bool, error) {
	allCSVs, err := olm.ListClusterServiceVersionInAllNamespaces(apiClient)
	if err != nil {
		return false, fmt.Errorf("failed to list NFD CSVs in all namespaces: %w", err)
	}
	for _, csv := range allCSVs {
		if strings.Contains(csv.Definition.Name, Package) {
			return true, nil
		}
	}
	return false, nil
}

func deploymentExists(apiClient *clients.Settings, name string) (bool, error) {
	deployment := &corev1.Deployment{}
	err := apiClient.Get(context.TODO(), goclient.ObjectKey{
		Name:      name,
		Namespace: OperatorNamespace,
	}, deployment)
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("failed to inspect NFD Deployment %q: %w", name, err)
	}
	return true, nil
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
