package deploy

import (
	"fmt"
	"time"

	"github.com/golang/glog"
	operatorsv1alpha1 "github.com/operator-framework/api/pkg/operators/v1alpha1"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/wait"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/clients"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/deployment"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/namespace"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/olm"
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

// OLMInstallResult captures the objects created or observed by InstallOperator.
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
		return nil, fmt.Errorf("OLMInstallConfig.BundleImage must not be empty")
	}
	if !cfg.DeployFromBundle && cfg.Channel == "" {
		return nil, fmt.Errorf("OLMInstallConfig.Channel must not be empty")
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
		return result, fmt.Errorf("Deployment %q in namespace %q did not become ready within %s",
			cfg.DeploymentName, cfg.Namespace, deploymentReadyTimeout)
	}

	installedCSVCheckInterval := durationOrDefault(cfg.InstalledCSVCheckInterval, defaultInstalledCSVCheckInterval)
	installedCSVTimeout := durationOrDefault(cfg.InstalledCSVTimeout, defaultInstalledCSVTimeout)
	csvCheckInterval := durationOrDefault(cfg.CSVSucceededCheckInterval, defaultCSVSucceededCheckInterval)
	csvTimeout := durationOrDefault(cfg.CSVSucceededTimeout, defaultCSVSucceededTimeout)

	var csvBuilder *olm.ClusterServiceVersionBuilder
	deadline := time.Now().Add(installedCSVTimeout)
	for {
		csvBuilders, err := olm.ListClusterServiceVersionWithNamePattern(apiClient, cfg.PackageName, cfg.Namespace)
		if err != nil {
			return result, fmt.Errorf("failed to list CSVs in namespace %q: %w", cfg.Namespace, err)
		}
		if len(csvBuilders) == 1 {
			csvBuilder = csvBuilders[0]
			break
		}
		if len(csvBuilders) > 1 {
			return result, fmt.Errorf("expected exactly one %q CSV in namespace %q, found %d",
				cfg.PackageName, cfg.Namespace, len(csvBuilders))
		}
		if time.Now().After(deadline) {
			return result, fmt.Errorf("timed out waiting for a %q CSV in namespace %q", cfg.PackageName, cfg.Namespace)
		}
		time.Sleep(installedCSVCheckInterval)
	}

	glog.V(logLevel).Infof("Waiting up to %s for CSV %q to reach the Succeeded phase",
		csvTimeout, csvBuilder.Definition.Name)
	if err := wait.CSVSucceeded(apiClient, csvBuilder.Definition.Name, cfg.Namespace, csvCheckInterval, csvTimeout); err != nil {
		return result, fmt.Errorf("CSV %q in namespace %q did not succeed: %w",
			csvBuilder.Definition.Name, cfg.Namespace, err)
	}

	csvName := csvBuilder.Definition.Name
	csvBuilder, err = olm.PullClusterServiceVersion(apiClient, csvName, cfg.Namespace)
	if err != nil {
		return result, fmt.Errorf("failed to pull CSV %q in namespace %q: %w", csvName, cfg.Namespace, err)
	}
	result.CSVBuilder = csvBuilder

	almExamples, err := csvBuilder.GetAlmExamples()
	if err != nil {
		return result, fmt.Errorf("failed to get alm-examples from CSV %q: %w", csvBuilder.Definition.Name, err)
	}
	result.AlmExamples = almExamples

	return result, nil
}

func durationOrDefault(d, def time.Duration) time.Duration {
	if d <= 0 {
		return def
	}
	return d
}
