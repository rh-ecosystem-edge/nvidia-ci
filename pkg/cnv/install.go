package cnv

import (
	"fmt"
	"strings"

	"github.com/golang/glog"
	operatorsv1alpha1 "github.com/operator-framework/api/pkg/operators/v1alpha1"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/deploy"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/clients"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/namespace"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/olm"
	"k8s.io/client-go/discovery"
)

// operatorNamespaceLabels are applied to OperatorNamespace when it is created by
// EnsureCNVIsInstalled, to enable cluster monitoring of the CNV operators.
var operatorNamespaceLabels = map[string]string{
	"openshift.io/cluster-monitoring": "true",
}

// EnsureCNVIsInstalled ensures that OpenShift Virtualization (CNV) is installed on the
// cluster: it installs the kubevirt-hyperconverged operator via OLM (creating the
// namespace, OperatorGroup and Subscription if needed), creates the HyperConverged
// custom resource that deploys the operands, and waits for the HyperConverged resource
// to report Available=True and Degraded=False.
//
// If the HyperConverged resource already exists and is Available, the cluster is
// considered already installed and no changes are made (the function returns
// (nil, nil)), so it is safe to re-run against a cluster where CNV was installed
// beforehand.
//
// subscriptionChannel optionally overrides the subscription channel; when empty, the
// package manifest's default channel is used.
//
// This covers installation checks only: it must not be treated as evidence that the
// cluster can run virtual machines (that depends on worker nodes with nested
// virtualization or bare metal, which the caller has to verify separately).
func EnsureCNVIsInstalled(apiClient *clients.Settings, logLevel glog.Level,
	subscriptionChannel string) (*deploy.OLMInstallResult, error) {
	if hco, err := PullHyperConverged(apiClient); err == nil && hco.IsAvailable() {
		glog.V(logLevel).Info("OpenShift Virtualization is already installed and Available")

		return nil, nil
	}

	channel := subscriptionChannel
	if channel == "" {
		pkgManifest, err := olm.PullPackageManifestByCatalog(apiClient, Package,
			CatalogSourceNamespace, CatalogSource)
		if err != nil {
			return nil, fmt.Errorf("failed to pull packagemanifest %s from catalog %s: %w",
				Package, CatalogSource, err)
		}

		channel = pkgManifest.Object.Status.DefaultChannel
	}

	glog.V(logLevel).Infof("Installing OpenShift Virtualization operator %s from catalog %s, channel %s",
		Package, CatalogSource, channel)

	result, err := deploy.InstallOperatorFromCatalog(apiClient, logLevel, deploy.OLMInstallConfig{
		Namespace:              OperatorNamespace,
		NamespaceLabels:        operatorNamespaceLabels,
		OperatorGroupName:      OperatorGroupName,
		SubscriptionName:       SubscriptionName,
		PackageName:            Package,
		CatalogSource:          CatalogSource,
		CatalogSourceNamespace: CatalogSourceNamespace,
		Channel:                channel,
		InstallPlanApproval:    operatorsv1alpha1.Approval("Automatic"),
		DeploymentName:         OperatorDeployment,
	})
	if err != nil {
		return result, fmt.Errorf("failed to install OpenShift Virtualization operator: %w", err)
	}

	glog.V(logLevel).Infof("Creating HyperConverged resource %s/%s", OperatorNamespace, CRName)

	hcoBuilder, err := NewHyperConvergedBuilder(apiClient).Create()
	if err != nil {
		return result, fmt.Errorf("failed to create HyperConverged resource: %w", err)
	}

	glog.V(logLevel).Infof("Waiting up to %s for HyperConverged to become Available", HCOReadyTimeout)

	if err := hcoBuilder.WaitUntilReady(HCOReadyCheckInterval, HCOReadyTimeout); err != nil {
		return result, err
	}

	glog.V(logLevel).Infof("OpenShift Virtualization installed: HyperConverged %s/%s is Available",
		OperatorNamespace, CRName)

	return result, nil
}

// IsCNVAPIServed returns true if the core KubeVirt API (kubevirt.io/v1,
// resource "virtualmachines") is being served by the API server, i.e. the CNV APIs
// have appeared after the operator installation.
func IsCNVAPIServed(apiClient *clients.Settings) (bool, error) {
	discoveryClient, err := discovery.NewDiscoveryClientForConfig(apiClient.Config)
	if err != nil {
		return false, fmt.Errorf("failed to create discovery client: %w", err)
	}

	groupVersion := fmt.Sprintf("%s/%s", KubevirtAPIGroup, KubevirtAPIVersion)

	resourceList, err := discoveryClient.ServerResourcesForGroupVersion(groupVersion)
	if err != nil {
		glog.V(LogLevel).Infof("API group/version %s not found: %s", groupVersion, err.Error())

		return false, nil
	}

	for _, resource := range resourceList.APIResources {
		if resource.Name == "virtualmachines" {
			return true, nil
		}
	}

	return false, nil
}

// CleanupCNVResources removes the resources created by EnsureCNVIsInstalled. The
// HyperConverged resource is deleted first and its removal is awaited: its finalizer
// tears down the CNV operands, and it must be processed by the still-running operator
// before the Subscription, ClusterServiceVersion, OperatorGroup and namespace are
// removed. A cluster where CNV was installed by something else than this suite is
// handled gracefully: missing resources are skipped.
func CleanupCNVResources(apiClient *clients.Settings) error {
	if hco, err := PullHyperConverged(apiClient); err == nil {
		if err := hco.DeleteAndWait(HCODeleteTimeout); err != nil {
			return fmt.Errorf("error deleting HyperConverged: %w", err)
		}
	}

	sub, err := olm.PullSubscription(apiClient, SubscriptionName, OperatorNamespace)
	if err == nil && sub.Exists() {
		if err := sub.Delete(); err != nil {
			return fmt.Errorf("error deleting Subscription: %w", err)
		}
	}

	csvList, err := olm.ListClusterServiceVersion(apiClient, OperatorNamespace)
	if err == nil {
		for _, csv := range csvList {
			if strings.Contains(csv.Definition.Name, Package) {
				if err := csv.Delete(); err != nil {
					return fmt.Errorf("error deleting CSV %s: %w", csv.Definition.Name, err)
				}
			}
		}
	}

	og, err := olm.PullOperatorGroup(apiClient, OperatorGroupName, OperatorNamespace)
	if err == nil && og.Exists() {
		if err := og.Delete(); err != nil {
			return fmt.Errorf("error deleting OperatorGroup: %w", err)
		}
	}

	ns, err := namespace.Pull(apiClient, OperatorNamespace)
	if err == nil && ns.Exists() {
		if err := ns.Delete(); err != nil {
			return fmt.Errorf("error deleting namespace %s: %w", OperatorNamespace, err)
		}
	}

	return nil
}
