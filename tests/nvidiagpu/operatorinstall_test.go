package nvidiagpu

import (
	"errors"
	"fmt"
	"strings"
	"time"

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

func installGPUOperator(cfg *nvidiagpuconfig.NvidiaGPUConfig, reuseInstalled bool) *deploy.OLMInstallResult {
	GinkgoHelper()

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
	if !reuseInstalled && !cfg.DeployFromBundle {
		By("Resolve GPU Operator installation source")
		glog.V(gpuparams.GpuLogLevel).Infof("Using GPU catalogsource '%s'", catalogSource)

		packageManifest, err := olm.PullPackageManifestByCatalog(
			inittools.APIClient,
			nvidiagpu.Package,
			nvidiagpu.CatalogSourceNamespace,
			catalogSource,
		)
		if err != nil {
			if !errors.Is(err, olm.ErrPackageManifestNotFound) {
				Expect(err).ToNot(HaveOccurred(), "Failed to pull GPU packagemanifest %q from catalog %q: %v",
					nvidiagpu.Package, catalogSource, err)
			}

			if cfg.GPUFallbackCatalogsourceIndexImage == "" {
				Fail(fmt.Sprintf("GPU packagemanifest %q was not found in catalog %q and "+
					"NVIDIAGPU_GPU_FALLBACK_CATALOGSOURCE_INDEX_IMAGE is not set",
					nvidiagpu.Package, catalogSource))
			}

			catalogSource = nvidiagpu.CatalogSourceDefault + "-custom"
			packageManifest = createGPUFallbackCatalogSource(
				catalogSource,
				cfg.GPUFallbackCatalogsourceIndexImage,
			)
		}

		Expect(packageManifest).ToNot(BeNil())
		channel = packageManifest.Object.Status.DefaultChannel
		if cfg.SubscriptionChannel != "" {
			channel = cfg.SubscriptionChannel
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
	var err error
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

func createGPUFallbackCatalogSource(name, indexImage string) *olm.PackageManifestBuilder {
	GinkgoHelper()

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

	By("Wait for the GPU fallback catalogsource to become ready")
	time.Sleep(nvidiagpu.CatalogSourceCreationDelay)
	Expect(createdCatalogSource.IsReady(nvidiagpu.CatalogSourceReadyTimeout)).To(BeTrue(),
		"Custom GPU catalogsource %q did not become ready", name)

	packageManifest, err := olm.PullPackageManifestByCatalogWithTimeout(
		inittools.APIClient,
		nvidiagpu.Package,
		nvidiagpu.CatalogSourceNamespace,
		name,
		nvidiagpu.PackageManifestCheckInterval,
		nvidiagpu.PackageManifestTimeout,
	)
	Expect(err).ToNot(HaveOccurred(), "Failed to pull GPU packagemanifest %q from custom catalog %q: %v",
		nvidiagpu.Package, name, err)
	Expect(packageManifest).ToNot(BeNil())

	return packageManifest
}

// gpuOperatorInstalled reports whether one GPU Operator CSV is already installed. The CSV must
// be in the namespace used by this suite; an operator installed elsewhere is an ambiguous setup
// and fails rather than causing a second installation.
func gpuOperatorInstalled() bool {
	GinkgoHelper()

	csvBuilders, err := olm.ListClusterServiceVersionInAllNamespaces(inittools.APIClient)
	Expect(err).ToNot(HaveOccurred(), "Failed to list installed GPU Operator CSVs: %v", err)

	var gpuOperatorCSVs []*olm.ClusterServiceVersionBuilder
	for _, csvBuilder := range csvBuilders {
		if strings.Contains(csvBuilder.Definition.Name, nvidiagpu.Package) {
			gpuOperatorCSVs = append(gpuOperatorCSVs, csvBuilder)
		}
	}

	switch len(gpuOperatorCSVs) {
	case 0:
		return false
	case 1:
		if gpuOperatorCSVs[0].Definition.Namespace != nvidiagpu.NvidiaGPUNamespace {
			Fail(fmt.Sprintf("A GPU Operator CSV is installed in unexpected namespace %q; this suite requires it in %q",
				gpuOperatorCSVs[0].Definition.Namespace, nvidiagpu.NvidiaGPUNamespace))
		}
		return true
	default:
		names := make([]string, 0, len(gpuOperatorCSVs))
		for _, csvBuilder := range gpuOperatorCSVs {
			names = append(names, fmt.Sprintf("%s/%s",
				csvBuilder.Definition.Namespace, csvBuilder.Definition.Name))
		}
		Fail(fmt.Sprintf("Expected at most one GPU Operator CSV, found %d: %v", len(gpuOperatorCSVs), names))
		return false
	}
}
