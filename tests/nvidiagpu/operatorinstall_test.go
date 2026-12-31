package nvidiagpu

import (
	"fmt"

	nvidiagpuv1 "github.com/NVIDIA/gpu-operator/api/nvidia/v1"
	nvidiagpuv1alpha1 "github.com/NVIDIA/gpu-operator/api/nvidia/v1alpha1"
	"github.com/golang/glog"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/deploy"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/gpuparams"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/inittools"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/nvidiagpuconfig"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/nvidiagpu"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/olm"
)

var (
	gpuOperatorInstallResult *deploy.OLMInstallResult
	gpuOperatorOwned         bool
)

// prepareGPUOperator installs or validates the GPU Operator according to
// NVIDIAGPU_INSTALL_OPERATOR. NVIDIAGPU_CLEANUP gates suite-owned cleanup; gpuOperatorOwned
// narrows operator teardown to an operator this run owns. CR selection happens after the state check.
func prepareGPUOperator() {
	Expect(deploy.CheckOperatorState(inittools.APIClient, deploy.OperatorStateRequirements{
		PackageName:     nvidiagpu.Package,
		CSVNamespace:    "",
		InstallOperator: nvidiaGPUConfig.InstallOperator,
		CustomResources: []deploy.CustomResourceCheck{
			{List: &nvidiagpuv1.ClusterPolicyList{}, Name: "ClusterPolicy"},
			{List: &nvidiagpuv1alpha1.GPUClusterList{}, Name: "GPUCluster"},
			{List: &nvidiagpuv1alpha1.NVIDIADriverList{}, Name: "NVIDIADriver"},
		},
	})).To(Succeed(), "GPU Operator state check failed")

	if nvidiaGPUConfig.InstallOperator {
		gpuOperatorOwned = true
		DeferCleanup(func() error {
			if cleanupAfterTest && gpuOperatorOwned {
				return cleanupOLMResources()
			}
			return nil
		})

		gpuOperatorInstallResult = installGPUOperator(nvidiaGPUConfig, false)
		return
	}

	gpuOperatorOwned = false
	DeferCleanup(func() error {
		if cleanupAfterTest && gpuOperatorOwned {
			return cleanupOLMResources()
		}
		return nil
	})

	gpuOperatorInstallResult = installGPUOperator(nvidiaGPUConfig, true)
}

func installGPUOperator(cfg *nvidiagpuconfig.NvidiaGPUConfig, reuseInstalled bool) *deploy.OLMInstallResult {

	Expect(cfg).ToNot(BeNil(), "NVIDIA GPU configuration is required")

	catalogSource := nvidiagpu.CatalogSourceDefault
	if cfg.CatalogSource != "" {
		catalogSource = cfg.CatalogSource
	}

	bundleImage := cfg.BundleImage
	if cfg.DeployFromBundle && bundleImage == "" {
		bundleImage = nvidiagpu.OperatorDefaultMasterBundleImage
	}

	channel := ""
	var err error
	if !reuseInstalled && !cfg.DeployFromBundle {
		By("Resolve GPU Operator installation source")
		glog.V(gpuparams.GpuLogLevel).Infof("Using GPU catalogsource '%s'", catalogSource)

		channel, err = olm.ResolvePackageChannel(
			inittools.APIClient,
			nvidiagpu.Package,
			nvidiagpu.CatalogSourceNamespace,
			catalogSource,
			cfg.SubscriptionChannel,
		)
		if err != nil {
			if !olm.IsPackageChannelNotFound(err) {
				Expect(err).ToNot(HaveOccurred(), "Failed to resolve GPU Operator package %q in catalog %q: %v",
					nvidiagpu.Package, catalogSource, err)
			}

			if cfg.GPUFallbackCatalogsourceIndexImage == "" {
				Fail(fmt.Sprintf("Failed to resolve GPU Operator package %q in catalog %q: %v",
					nvidiagpu.Package, catalogSource, err))
			}

			catalogSource = nvidiagpu.CatalogSourceDefault + "-custom"
			channel = resolveGPUFallbackCatalogSource(
				catalogSource,
				cfg.GPUFallbackCatalogsourceIndexImage,
				cfg.SubscriptionChannel,
			)
		}
	}

	installConfig := deploy.OLMInstallConfig{
		Namespace:                       nvidiagpu.NvidiaGPUNamespace,
		NamespaceLabels:                 commonNamespaceLabels,
		OperatorGroupName:               nvidiagpu.OperatorGroupName,
		SubscriptionName:                nvidiagpu.SubscriptionName,
		PackageName:                     nvidiagpu.Package,
		CatalogSource:                   catalogSource,
		CatalogSourceNamespace:          nvidiagpu.CatalogSourceNamespace,
		Channel:                         channel,
		InstallPlanApproval:             InstallPlanApproval,
		DeploymentName:                  nvidiagpu.OperatorDeployment,
		DeployFromBundle:                cfg.DeployFromBundle,
		BundleImage:                     bundleImage,
		BundleDeploymentTimeout:         nvidiagpu.GpuBundleDeploymentTimeout,
		DeploymentCreationCheckInterval: nvidiagpu.DeploymentCreationCheckInterval,
		DeploymentCreationTimeout:       nvidiagpu.DeploymentCreationTimeout,
		DeploymentReadyTimeout:          nvidiagpu.OperatorDeploymentReadyTimeout,
		InstalledCSVCheckInterval:       nvidiagpu.PackageManifestCheckInterval,
		InstalledCSVTimeout:             nvidiagpu.PackageManifestTimeout,
		CSVSucceededCheckInterval:       nvidiagpu.CsvSucceededCheckInterval,
		CSVSucceededTimeout:             nvidiagpu.CsvSucceededTimeout,
	}

	var installResult *deploy.OLMInstallResult
	if reuseInstalled {
		By("Reuse the installed GPU Operator")
		installResult, err = deploy.ReuseInstalledOperator(inittools.APIClient, gpuparams.GpuLogLevel, installConfig)
	} else {
		installResult, err = deploy.InstallOperator(inittools.APIClient, gpuparams.GpuLogLevel, installConfig)
	}
	Expect(err).ToNot(HaveOccurred(), "Failed to install or reuse GPU Operator: %v", err)
	Expect(installResult).ToNot(BeNil())
	Expect(installResult.CSVBuilder).ToNot(BeNil())

	return installResult
}

func resolveGPUFallbackCatalogSource(name, indexImage, requestedChannel string) string {

	By("Create the GPU fallback catalogsource")
	glog.V(gpuparams.GpuLogLevel).Infof("Creating custom GPU catalogsource '%s' with index image '%s'",
		name, indexImage)

	catalogSourceBuilder := olm.NewCatalogSourceBuilderWithIndexImage(
		inittools.APIClient,
		name,
		nvidiagpu.CatalogSourceNamespace,
		indexImage,
		nvidiagpu.CustomCatalogSourceDisplayName,
		nvidiagpu.CustomCatalogSourcePublisherName,
	)
	Expect(catalogSourceBuilder).ToNot(BeNil(), "Failed to initialize CatalogSourceBuilder for %q", name)

	createdCatalogSource, err := catalogSourceBuilder.Create()
	Expect(err).ToNot(HaveOccurred(), "Failed to create custom GPU catalogsource %q: %v", name, err)
	Expect(createdCatalogSource).ToNot(BeNil())

	By("Wait for the GPU fallback catalogsource to be created and become ready")
	Expect(createdCatalogSource.IsReady(nvidiagpu.CatalogSourceReadyTimeout)).To(BeTrue(),
		"Custom GPU catalogsource %q did not become ready", name)

	channel, err := olm.ResolvePackageChannelWithTimeout(
		inittools.APIClient,
		nvidiagpu.Package,
		nvidiagpu.CatalogSourceNamespace,
		name,
		requestedChannel,
		nvidiagpu.PackageManifestCheckInterval,
		nvidiagpu.PackageManifestTimeout,
	)
	Expect(err).ToNot(HaveOccurred(), "Failed to resolve GPU Operator package %q in custom catalog %q: %v",
		nvidiagpu.Package, name, err)

	return channel
}
