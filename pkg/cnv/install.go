package cnv

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/golang/glog"
	operatorsv1alpha1 "github.com/operator-framework/api/pkg/operators/v1alpha1"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/deploy"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/clients"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/namespace"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/olm"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	apiwait "k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/discovery"
)

// operatorNamespaceLabels are applied to OperatorNamespace when it is created by
// EnsureCNVIsInstalled, to enable cluster monitoring of the CNV operators.
var operatorNamespaceLabels = map[string]string{
	"openshift.io/cluster-monitoring": "true",
}

var (
	// clusterRoleGVR identifies the rbac.authorization.k8s.io/v1 clusterroles.
	clusterRoleGVR = schema.GroupVersionResource{
		Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "clusterroles",
	}

	// clusterRoleBindingGVR identifies the rbac.authorization.k8s.io/v1
	// clusterrolebindings.
	clusterRoleBindingGVR = schema.GroupVersionResource{
		Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "clusterrolebindings",
	}
)

// migrationOperatorRBACSelector matches the cluster-scoped RBAC created by the
// kubevirt-migration-operator deployed by CNV 4.22+.
const migrationOperatorRBACSelector = "app.kubernetes.io/managed-by=kubevirt-migration-operator"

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

// cleanupStepTimeout bounds the retries of a single cleanup step whose API
// calls fail with transient errors (e.g. a short-lived network outage between
// the test runner and the API server). A cleanup interrupted by such an error
// used to abort the whole teardown, leaving a half-removed installation that
// needed a manual CNV_CLEANUP=false re-run to recover; retrying makes the
// cleanup resilient and its steps individually restartable.
const (
	cleanupStepTimeout  = 3 * time.Minute
	cleanupStepInterval = 10 * time.Second
)

// retryCleanupStep runs a cleanup step, retrying it on any error for up to
// cleanupStepTimeout. Resource-not-found outcomes are expressed by the step
// itself returning nil, so only genuinely transient conditions are retried.
func retryCleanupStep(what string, step func() error) error {
	var lastErr error

	err := apiwait.PollUntilContextTimeout(
		context.TODO(), cleanupStepInterval, cleanupStepTimeout, true,
		func(ctx context.Context) (bool, error) {
			if err := step(); err != nil {
				lastErr = err

				glog.V(LogLevel).Infof("cleanup step %q failed, will retry: %v", what, err)

				return false, nil
			}

			return true, nil
		})
	if err != nil {
		return fmt.Errorf("cleanup step %q still failing after %s: %w", what, cleanupStepTimeout, lastErr)
	}

	return nil
}

// CleanupCNVResources removes the resources created by EnsureCNVIsInstalled. The
// HyperConverged resource is deleted first and its removal is awaited: its finalizer
// tears down the CNV operands, and it must be processed by the still-running operator
// before the Subscription, ClusterServiceVersion, OperatorGroup and namespace are
// removed. A cluster where CNV was installed by something else than this suite is
// handled gracefully: missing resources are skipped. Each step retries transient
// errors, making an interrupted cleanup resumable by simply re-running it.
func CleanupCNVResources(apiClient *clients.Settings) error {
	// The HyperConverged deletion must complete before the operator is removed
	// (its finalizer is processed by the operator), so a persistent failure
	// here aborts the cleanup instead of risking a stuck namespace.
	err := retryCleanupStep("HyperConverged", func() error {
		hco, err := PullHyperConverged(apiClient)
		if err != nil {
			// PullHyperConverged fails when the object is absent: that is the
			// desired end state, nothing to do.
			return nil
		}

		return hco.DeleteAndWait(HCODeleteTimeout)
	})
	if err != nil {
		return fmt.Errorf("error deleting HyperConverged: %w", err)
	}

	err = retryCleanupStep("Subscription", func() error {
		sub, err := olm.PullSubscription(apiClient, SubscriptionName, OperatorNamespace)
		if err != nil {
			return nil
		}

		if !sub.Exists() {
			return nil
		}

		return sub.Delete()
	})
	if err != nil {
		return fmt.Errorf("error deleting Subscription: %w", err)
	}

	err = retryCleanupStep("ClusterServiceVersions", func() error {
		csvList, err := olm.ListClusterServiceVersion(apiClient, OperatorNamespace)
		if err != nil {
			return nil
		}

		for _, csv := range csvList {
			if strings.Contains(csv.Definition.Name, Package) {
				if err := csv.Delete(); err != nil {
					return err
				}
			}
		}

		return nil
	})
	if err != nil {
		return fmt.Errorf("error deleting ClusterServiceVersions: %w", err)
	}

	err = retryCleanupStep("OperatorGroup", func() error {
		og, err := olm.PullOperatorGroup(apiClient, OperatorGroupName, OperatorNamespace)
		if err != nil {
			return nil
		}

		if !og.Exists() {
			return nil
		}

		return og.Delete()
	})
	if err != nil {
		return fmt.Errorf("error deleting OperatorGroup: %w", err)
	}

	err = retryCleanupStep("namespace", func() error {
		ns, err := namespace.Pull(apiClient, OperatorNamespace)
		if err != nil {
			return nil
		}

		if !ns.Exists() {
			return nil
		}

		return ns.Delete()
	})
	if err != nil {
		return fmt.Errorf("error deleting namespace %s: %w", OperatorNamespace, err)
	}

	// CNV 4.22 deploys the kubevirt-migration-operator alongside HCO. Its
	// cluster-scoped RBAC (ClusterRoles and a ClusterRoleBinding) survives the
	// namespace deletion above, and on a re-install the fresh migration operator
	// treats the leftovers as orphan objects: it never reconciles its
	// MigController (no conditions), and HCO aggregates that as Available=False
	// forever. Deleting the stale RBAC here breaks that failure mode; the
	// freshly installed operator recreates what it needs.
	err = retryCleanupStep("migration-operator RBAC", func() error {
		return deleteMigrationOperatorRBAC(apiClient)
	})
	if err != nil {
		return fmt.Errorf("error deleting migration-operator RBAC: %w", err)
	}

	return nil
}

// deleteMigrationOperatorRBAC removes the cluster-scoped RBAC labeled as
// managed-by the kubevirt-migration-operator (see CleanupCNVResources for why
// this is required for re-installs). Deleting objects that no longer exist is
// not an error.
func deleteMigrationOperatorRBAC(apiClient *clients.Settings) error {
	for _, gvr := range []schema.GroupVersionResource{clusterRoleGVR, clusterRoleBindingGVR} {
		list, err := apiClient.Resource(gvr).List(context.TODO(),
			metav1.ListOptions{LabelSelector: migrationOperatorRBACSelector})
		if err != nil {
			return fmt.Errorf("failed to list %s: %w", gvr.Resource, err)
		}

		for i := range list.Items {
			name := list.Items[i].GetName()
			err := apiClient.Resource(gvr).Delete(context.TODO(), name, metav1.DeleteOptions{})
			if err != nil && !apierrors.IsNotFound(err) {
				return fmt.Errorf("failed to delete %s %s: %w", gvr.Resource, name, err)
			}
		}
	}

	return nil
}
