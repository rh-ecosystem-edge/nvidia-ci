package deploy

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/golang/glog"
	operatorsv1alpha1 "github.com/operator-framework/api/pkg/operators/v1alpha1"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/wait"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/clients"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/deployment"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/namespace"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/olm"
	apiwait "k8s.io/apimachinery/pkg/util/wait"
)

const (
	defaultDeploymentCreationCheckInterval = 30 * time.Second
	defaultDeploymentCreationTimeout       = 4 * time.Minute
	defaultDeploymentReadyTimeout          = 4 * time.Minute
	defaultInstalledCSVCheckInterval       = 10 * time.Second
	defaultInstalledCSVTimeout             = 5 * time.Minute
	defaultCSVSucceededCheckInterval       = 60 * time.Second
	defaultCSVSucceededTimeout             = 15 * time.Minute
	defaultBundleDeploymentTimeout         = 5 * time.Minute
)

// OLMInstallConfig describes the parameters needed to install an operator from
// either a catalog source or a bundle image, and to wait for its Deployment
// and ClusterServiceVersion to become ready.
type OLMInstallConfig struct {
	Namespace string
	// NamespaceLabels are labels applied to Namespace when it is created.
	NamespaceLabels        map[string]string
	OperatorGroupName      string
	SubscriptionName       string
	PackageName            string
	CatalogSource          string
	CatalogSourceNamespace string
	// Channel is the subscription channel. It is required for catalog installs.
	Channel             string
	InstallPlanApproval operatorsv1alpha1.Approval
	DeploymentName      string

	// DeployFromBundle selects the bundle-image installation path.
	DeployFromBundle bool
	// BundleImage is the exact operator bundle image to install.
	BundleImage string
	// BundleDeploymentTimeout overrides the default operator-sdk timeout.
	BundleDeploymentTimeout time.Duration

	DeploymentCreationCheckInterval time.Duration
	DeploymentCreationTimeout       time.Duration
	DeploymentReadyTimeout          time.Duration
	InstalledCSVCheckInterval       time.Duration
	InstalledCSVTimeout             time.Duration
	CSVSucceededCheckInterval       time.Duration
	CSVSucceededTimeout             time.Duration
}

// OLMInstallResult captures objects created or observed by the operator installation helpers.
type OLMInstallResult struct {
	NamespaceBuilder     *namespace.Builder
	OperatorGroupBuilder *olm.OperatorGroupBuilder
	SubscriptionBuilder  *olm.SubscriptionBuilder
	CSVBuilder           *olm.ClusterServiceVersionBuilder
	// AlmExamples is the raw alm-examples annotation from the installed CSV.
	AlmExamples string
}

// InstallOperator installs an operator from a catalog source or a bundle image.
// It returns the installed CSV and its alm-examples so callers can create the
// operator's custom resources.
func InstallOperator(apiClient *clients.Settings, logLevel glog.Level,
	cfg OLMInstallConfig) (*OLMInstallResult, error) {
	if cfg.DeployFromBundle && cfg.BundleImage == "" {
		return nil, fmt.Errorf("bundle image must be specified when installing from a bundle")
	}
	if !cfg.DeployFromBundle && cfg.Channel == "" {
		return nil, fmt.Errorf("subscription channel must be specified when installing from a catalog")
	}

	result := &OLMInstallResult{}

	glog.V(logLevel).Infof("Ensuring namespace %q exists", cfg.Namespace)
	nsBuilder := namespace.NewBuilder(apiClient, cfg.Namespace)
	if nsBuilder.Exists() {
		glog.V(logLevel).Infof("Namespace %q already exists", cfg.Namespace)
	} else {
		createdNsBuilder, err := nsBuilder.Create()
		if err != nil {
			return result, fmt.Errorf("failed to create namespace %q: %w", cfg.Namespace, err)
		}
		nsBuilder = createdNsBuilder
		if len(cfg.NamespaceLabels) > 0 {
			nsBuilder, err = nsBuilder.WithMultipleLabels(cfg.NamespaceLabels).Update()
			if err != nil {
				return result, fmt.Errorf("failed to label namespace %q: %w", cfg.Namespace, err)
			}
		}
	}
	result.NamespaceBuilder = nsBuilder

	if cfg.DeployFromBundle {
		bundleTimeout := durationOrDefault(cfg.BundleDeploymentTimeout, defaultBundleDeploymentTimeout)
		glog.V(logLevel).Infof("Installing operator bundle %q in namespace %q", cfg.BundleImage, cfg.Namespace)
		deployer := NewDeploy(apiClient)
		if err := deployer.DeployBundle(logLevel, &BundleConfig{BundleImage: cfg.BundleImage},
			cfg.Namespace, bundleTimeout); err != nil {
			return result, fmt.Errorf("failed to install operator bundle %q: %w", cfg.BundleImage, err)
		}
	} else {
		glog.V(logLevel).Infof("Ensuring OperatorGroup %q exists in namespace %q", cfg.OperatorGroupName, cfg.Namespace)
		ogBuilder := olm.NewOperatorGroupBuilder(apiClient, cfg.OperatorGroupName, cfg.Namespace)
		if ogBuilder.Exists() {
			glog.V(logLevel).Infof("OperatorGroup %q already exists", cfg.OperatorGroupName)
		} else {
			createdOgBuilder, err := ogBuilder.Create()
			if err != nil {
				return result, fmt.Errorf("failed to create OperatorGroup %q: %w", cfg.OperatorGroupName, err)
			}
			ogBuilder = createdOgBuilder
		}
		result.OperatorGroupBuilder = ogBuilder

		glog.V(logLevel).Infof("Ensuring Subscription %q exists in namespace %q", cfg.SubscriptionName, cfg.Namespace)
		subBuilder := olm.NewSubscriptionBuilder(apiClient, cfg.SubscriptionName, cfg.Namespace,
			cfg.CatalogSource, cfg.CatalogSourceNamespace, cfg.PackageName)
		subBuilder.WithChannel(cfg.Channel)
		subBuilder.WithInstallPlanApproval(cfg.InstallPlanApproval)
		if subBuilder.Exists() {
			glog.V(logLevel).Infof("Subscription %q already exists", cfg.SubscriptionName)
		} else {
			createdSubBuilder, err := subBuilder.Create()
			if err != nil {
				return result, fmt.Errorf("failed to create Subscription %q: %w", cfg.SubscriptionName, err)
			}
			subBuilder = createdSubBuilder
		}
		result.SubscriptionBuilder = subBuilder
	}

	deploymentCreationCheckInterval := durationOrDefault(cfg.DeploymentCreationCheckInterval, defaultDeploymentCreationCheckInterval)
	deploymentCreationTimeout := durationOrDefault(cfg.DeploymentCreationTimeout, defaultDeploymentCreationTimeout)
	deploymentReadyTimeout := durationOrDefault(cfg.DeploymentReadyTimeout, defaultDeploymentReadyTimeout)

	glog.V(logLevel).Infof("Waiting up to %s for Deployment %q to be created in namespace %q",
		deploymentCreationTimeout, cfg.DeploymentName, cfg.Namespace)
	if !wait.DeploymentCreated(apiClient, cfg.DeploymentName, cfg.Namespace,
		deploymentCreationCheckInterval, deploymentCreationTimeout) {
		return result, fmt.Errorf("timed out waiting for Deployment %q to be created in namespace %q",
			cfg.DeploymentName, cfg.Namespace)
	}

	operatorDeployment, err := deployment.Pull(apiClient, cfg.DeploymentName, cfg.Namespace)
	if err != nil {
		return result, fmt.Errorf("failed to pull Deployment %q in namespace %q: %w",
			cfg.DeploymentName, cfg.Namespace, err)
	}
	if !operatorDeployment.IsReady(deploymentReadyTimeout) {
		return result, fmt.Errorf("deployment %q in namespace %q did not become ready within %s",
			cfg.DeploymentName, cfg.Namespace, deploymentReadyTimeout)
	}

	installedCSVCheckInterval := durationOrDefault(cfg.InstalledCSVCheckInterval, defaultInstalledCSVCheckInterval)
	installedCSVTimeout := durationOrDefault(cfg.InstalledCSVTimeout, defaultInstalledCSVTimeout)
	csvCheckInterval := durationOrDefault(cfg.CSVSucceededCheckInterval, defaultCSVSucceededCheckInterval)
	csvTimeout := durationOrDefault(cfg.CSVSucceededTimeout, defaultCSVSucceededTimeout)

	var csvBuilder *olm.ClusterServiceVersionBuilder
	if cfg.DeployFromBundle {
		csvBuilder, err = waitForBundleCSV(apiClient, cfg.BundleImage, cfg.PackageName, cfg.Namespace,
			installedCSVCheckInterval, installedCSVTimeout)
		if err != nil {
			return result, err
		}
	} else {
		csvName, err := waitForCatalogCSV(apiClient, cfg.SubscriptionName, cfg.Namespace,
			installedCSVCheckInterval, installedCSVTimeout)
		if err != nil {
			return result, err
		}
		csvBuilder, err = uniquePackageCSV(apiClient, cfg.PackageName, cfg.Namespace)
		if err != nil {
			return result, err
		}
		if csvBuilder.Definition.Name != csvName {
			return result, fmt.Errorf("subscription %q reports CSV %q, but the unique %q CSV is %q",
				cfg.SubscriptionName, csvName, cfg.PackageName, csvBuilder.Definition.Name)
		}
	}

	glog.V(logLevel).Infof("Waiting up to %s for CSV %q to reach the Succeeded phase",
		csvTimeout, csvBuilder.Definition.Name)
	if err := wait.CSVSucceeded(apiClient, csvBuilder.Definition.Name, cfg.Namespace, csvCheckInterval, csvTimeout); err != nil {
		return result, fmt.Errorf("CSV %q in namespace %q did not succeed: %w",
			csvBuilder.Definition.Name, cfg.Namespace, err)
	}

	csvName := csvBuilder.Definition.Name
	csvBuilder, err = uniquePackageCSV(apiClient, cfg.PackageName, cfg.Namespace)
	if err != nil {
		return result, err
	}
	if csvBuilder.Definition.Name != csvName {
		return result, fmt.Errorf("expected the unique %q CSV to remain %q, but it is now %q",
			cfg.PackageName, csvName, csvBuilder.Definition.Name)
	}
	result.CSVBuilder = csvBuilder

	almExamples, err := csvBuilder.GetAlmExamples()
	if err != nil {
		return result, fmt.Errorf("failed to get alm-examples from CSV %q: %w", csvName, err)
	}
	result.AlmExamples = almExamples

	return result, nil
}

// ReuseInstalledOperator validates and returns an already installed operator. It does not
// create or mutate OLM resources, so callers can preserve a pre-installed operator at cleanup.
func ReuseInstalledOperator(apiClient *clients.Settings, logLevel glog.Level,
	cfg OLMInstallConfig) (*OLMInstallResult, error) {
	result := &OLMInstallResult{}

	csvBuilder, err := uniquePackageCSV(apiClient, cfg.PackageName, cfg.Namespace)
	if err != nil {
		return result, err
	}

	deploymentCreationCheckInterval := durationOrDefault(cfg.DeploymentCreationCheckInterval, defaultDeploymentCreationCheckInterval)
	deploymentCreationTimeout := durationOrDefault(cfg.DeploymentCreationTimeout, defaultDeploymentCreationTimeout)
	deploymentReadyTimeout := durationOrDefault(cfg.DeploymentReadyTimeout, defaultDeploymentReadyTimeout)
	csvCheckInterval := durationOrDefault(cfg.CSVSucceededCheckInterval, defaultCSVSucceededCheckInterval)
	csvTimeout := durationOrDefault(cfg.CSVSucceededTimeout, defaultCSVSucceededTimeout)

	glog.V(logLevel).Infof("Waiting up to %s for installed Deployment %q in namespace %q",
		deploymentCreationTimeout, cfg.DeploymentName, cfg.Namespace)
	if !wait.DeploymentCreated(apiClient, cfg.DeploymentName, cfg.Namespace,
		deploymentCreationCheckInterval, deploymentCreationTimeout) {
		return result, fmt.Errorf("timed out waiting for installed Deployment %q in namespace %q",
			cfg.DeploymentName, cfg.Namespace)
	}

	operatorDeployment, err := deployment.Pull(apiClient, cfg.DeploymentName, cfg.Namespace)
	if err != nil {
		return result, fmt.Errorf("failed to pull Deployment %q in namespace %q: %w",
			cfg.DeploymentName, cfg.Namespace, err)
	}
	if !operatorDeployment.IsReady(deploymentReadyTimeout) {
		return result, fmt.Errorf("installed deployment %q in namespace %q did not become ready within %s",
			cfg.DeploymentName, cfg.Namespace, deploymentReadyTimeout)
	}

	glog.V(logLevel).Infof("Waiting up to %s for installed CSV %q to reach the Succeeded phase",
		csvTimeout, csvBuilder.Definition.Name)
	if err := wait.CSVSucceeded(apiClient, csvBuilder.Definition.Name, cfg.Namespace, csvCheckInterval, csvTimeout); err != nil {
		return result, fmt.Errorf("installed CSV %q in namespace %q did not succeed: %w",
			csvBuilder.Definition.Name, cfg.Namespace, err)
	}

	csvBuilder, err = uniquePackageCSV(apiClient, cfg.PackageName, cfg.Namespace)
	if err != nil {
		return result, err
	}
	result.CSVBuilder = csvBuilder

	almExamples, err := csvBuilder.GetAlmExamples()
	if err != nil {
		return result, fmt.Errorf("failed to get alm-examples from installed CSV %q: %w",
			csvBuilder.Definition.Name, err)
	}
	result.AlmExamples = almExamples

	return result, nil
}

// uniquePackageCSV requires exactly one CSV matching packageName in namespace and returns it.
// Multiple matching CSVs make the installed state ambiguous and are reported as an error.
func uniquePackageCSV(apiClient *clients.Settings, packageName, namespace string) (*olm.ClusterServiceVersionBuilder, error) {
	csvBuilders, err := olm.ListClusterServiceVersionWithNamePattern(apiClient, packageName, namespace)
	if err != nil {
		return nil, fmt.Errorf("failed to list %q CSVs in namespace %q: %w", packageName, namespace, err)
	}
	if len(csvBuilders) != 1 {
		names := make([]string, 0, len(csvBuilders))
		for _, csvBuilder := range csvBuilders {
			names = append(names, csvBuilder.Definition.Name)
		}
		return nil, fmt.Errorf("expected exactly one %q CSV in namespace %q, found %d (%v)",
			packageName, namespace, len(csvBuilders), names)
	}

	return csvBuilders[0], nil
}

// waitForCatalogCSV polls the Subscription until OLM reports the CSV it installed.
// The Subscription is the authoritative source for catalog installs, and its status and
// conditions are included in timeout diagnostics.
func waitForCatalogCSV(apiClient *clients.Settings, subscriptionName, subscriptionNamespace string,
	pollInterval, timeout time.Duration) (string, error) {
	var (
		installedCSV        string
		lastSubscription    *operatorsv1alpha1.Subscription
		lastSubscriptionErr error
	)

	err := apiwait.PollUntilContextTimeout(
		context.TODO(), pollInterval, timeout, true, func(context.Context) (bool, error) {
			subscriptionBuilder, err := olm.PullSubscription(apiClient, subscriptionName, subscriptionNamespace)
			if err != nil {
				lastSubscriptionErr = err
				return false, nil
			}

			lastSubscriptionErr = nil
			lastSubscription = subscriptionBuilder.Object

			if subscriptionBuilder.Object.Status.InstalledCSV == "" {
				return false, nil
			}

			installedCSV = subscriptionBuilder.Object.Status.InstalledCSV
			return true, nil
		})
	if err != nil {
		lastErr := "none"
		if lastSubscriptionErr != nil {
			lastErr = lastSubscriptionErr.Error()
		}

		return "", fmt.Errorf("timed out waiting for Subscription %q in namespace %q to report InstalledCSV: %w; "+
			"last Subscription pull error: %s; Subscription status: %s",
			subscriptionName, subscriptionNamespace, err, lastErr, subscriptionDiagnostics(lastSubscription))
	}

	return installedCSV, nil
}

// waitForBundleCSV polls for the CSV created by operator-sdk run bundle. Bundle installs do
// not provide a Subscription owned by this suite, so direct CSV discovery is the available
// integration signal.
func waitForBundleCSV(apiClient *clients.Settings, bundleImage, packageName, namespace string,
	pollInterval, timeout time.Duration) (*olm.ClusterServiceVersionBuilder, error) {
	var (
		csvBuilder *olm.ClusterServiceVersionBuilder
		lastErr    error
	)

	err := apiwait.PollUntilContextTimeout(
		context.TODO(), pollInterval, timeout, true, func(context.Context) (bool, error) {
			csvBuilders, err := olm.ListClusterServiceVersionWithNamePattern(apiClient, packageName, namespace)
			if err != nil {
				lastErr = err
				return false, nil
			}

			lastErr = nil
			switch len(csvBuilders) {
			case 1:
				csvBuilder = csvBuilders[0]
				return true, nil
			case 0:
				return false, nil
			default:
				return false, fmt.Errorf("expected exactly one %q CSV in namespace %q, found %d",
					packageName, namespace, len(csvBuilders))
			}
		})
	if err != nil {
		if !errors.Is(err, context.DeadlineExceeded) {
			return nil, err
		}

		lastErrText := "none"
		if lastErr != nil {
			lastErrText = lastErr.Error()
		}

		return nil, fmt.Errorf("timed out waiting for a %q CSV in namespace %q after installing bundle %q: "+
			"last CSV list error: %s", packageName, namespace, bundleImage, lastErrText)
	}

	return csvBuilder, nil
}

func subscriptionDiagnostics(subscription *operatorsv1alpha1.Subscription) string {
	if subscription == nil {
		return "unavailable"
	}

	status := subscription.Status
	diagnostics := fmt.Sprintf(
		"currentCSV=%q, installedCSV=%q, state=%q, reason=%q, installPlanGeneration=%d",
		status.CurrentCSV, status.InstalledCSV, status.State, status.Reason, status.InstallPlanGeneration,
	)

	if status.InstallPlanRef != nil {
		diagnostics += fmt.Sprintf(", installPlanRef=%s/%s", status.InstallPlanRef.Namespace,
			status.InstallPlanRef.Name)
	}

	if len(status.Conditions) == 0 {
		diagnostics += ", conditions=none"
	} else {
		for i, condition := range status.Conditions {
			diagnostics += fmt.Sprintf(
				", condition[%d]=%s/%s reason=%q message=%q",
				i, condition.Type, condition.Status, condition.Reason, condition.Message,
			)
		}
	}

	return diagnostics
}

func durationOrDefault(d, def time.Duration) time.Duration {
	if d <= 0 {
		return def
	}
	return d
}
