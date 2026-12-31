package nfd

import (
	"fmt"
	"time"

	"github.com/golang/glog"
	. "github.com/onsi/ginkgo/v2" //nolint:staticcheck
	. "github.com/onsi/gomega"    //nolint:staticcheck
	nfdv1 "github.com/openshift/cluster-nfd-operator/api/v1"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/deploy"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/inittools"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/clients"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/nvidiagpu"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/olm"
	. "github.com/rh-ecosystem-edge/nvidia-ci/pkg/operatorconfig" //nolint:staticcheck
	"gopkg.in/k8snetworkplumbingwg/multus-cni.v4/pkg/logging"
)

// EnsureNFDIsInstalled installs or reuses NFD according to installOperator. It rejects existing
// NodeFeatureDiscovery objects and uses a CSV as evidence of an operator installation.
func EnsureNFDIsInstalled(apiClient *clients.Settings, nfd *CustomConfig, ocpVersion string,
	level glog.Level, installOperator bool) {
	Expect(deploy.CheckOperatorState(apiClient, deploy.OperatorStateRequirements{
		PackageName:     Package,
		CSVNamespace:    OperatorNamespace,
		InstallOperator: installOperator,
		CustomResources: []deploy.CustomResourceCheck{
			{List: &nfdv1.NodeFeatureDiscoveryList{}, Name: "NodeFeatureDiscovery"},
		},
	})).To(Succeed(), "NFD operator state check failed")
	nfd.ConfigurationOwned = true

	if installOperator {
		nfd.CleanupAfterInstall = true
		resolveNFDInstallationSource(apiClient, nfd, level)
		DeployNFDOperatorWithRetries(apiClient, nfd, level, ocpVersion)
		return
	}

	installedOperator, err := deploy.ReuseInstalledOperator(apiClient, level, deploy.OLMInstallConfig{
		PackageName: Package,
		Namespace:   OperatorNamespace,
	})
	Expect(err).ToNot(HaveOccurred(), "Failed to load the installed NFD CSV: %v", err)
	nfd.CleanupAfterInstall = false
	Expect(DeployCRInstanceFromCSV(apiClient, installedOperator.CSVBuilder.Definition.Name)).To(Succeed(),
		"Failed to configure the existing NFD operator with a test-owned custom resource")
}

// resolveNFDInstallationSource resolves the built-in redhat-operators source first. It creates
// the configured fallback CatalogSource only when the NFD package or its stable channel cannot
// be resolved from that source.
func resolveNFDInstallationSource(apiClient *clients.Settings, nfd *CustomConfig, level glog.Level) {

	channel, err := olm.ResolvePackageChannel(
		apiClient,
		Package,
		CatalogSourceNamespace,
		CatalogSourceDefault,
		nfdChannel,
	)
	if err == nil {
		nfd.CatalogSource = CatalogSourceDefault
		glog.V(level).Infof("Resolved NFD package %q channel %q from catalog %q",
			Package, channel, CatalogSourceDefault)
		return
	}

	if !olm.IsPackageChannelNotFound(err) {
		Expect(err).ToNot(HaveOccurred(), "Failed to resolve NFD package %q in catalog %q: %v",
			Package, CatalogSourceDefault, err)
	}

	if !nfd.CreateCustomCatalogsource || nfd.CustomCatalogSource == "" ||
		nfd.CustomCatalogSourceIndexImage == "" {
		Expect(err).ToNot(HaveOccurred(), "Failed to resolve NFD package %q in catalog %q: %v",
			Package, CatalogSourceDefault, err)
	}

	createNFDCustomCatalogSource(nfd.CustomCatalogSource, nfd.CustomCatalogSourceIndexImage, level)

	channel, err = olm.ResolvePackageChannelWithTimeout(
		apiClient,
		Package,
		CatalogSourceNamespace,
		nfd.CustomCatalogSource,
		nfdChannel,
		30*time.Second,
		5*time.Minute,
	)
	Expect(err).ToNot(HaveOccurred(), "Failed to resolve NFD package %q in custom catalog %q: %v",
		Package, nfd.CustomCatalogSource, err)

	nfd.CatalogSource = nfd.CustomCatalogSource
	glog.V(level).Infof("Resolved NFD package %q channel %q from custom catalog %q",
		Package, channel, nfd.CustomCatalogSource)
}

// createNFDCustomCatalogSource creates and waits for the configured fallback NFD CatalogSource.
func createNFDCustomCatalogSource(name, indexImage string, level glog.Level) {
	glog.V(level).Infof("Creating custom catalogsource '%s' for NFD Operator with index image '%s'",
		name, indexImage)

	nfdCustomCatalogSourceBuilder := olm.NewCatalogSourceBuilderWithIndexImage(inittools.APIClient,
		name, CatalogSourceNamespace, indexImage,
		CustomCatalogSourceDisplayName, CustomNFDCatalogSourcePublisherName)

	Expect(nfdCustomCatalogSourceBuilder).ToNot(BeNil(), "Failed to initialize custom "+
		"NFD catalogsource %s", name)

	createdNFDCustomCatalogSource, err := nfdCustomCatalogSourceBuilder.Create()
	Expect(err).ToNot(HaveOccurred(), "Failed to create custom NFD catalogsource %q: %v", name, err)
	Expect(createdNFDCustomCatalogSource).ToNot(BeNil(),
		"Failed to create custom NFD catalogsource %q", name)

	By("Wait for the NFD fallback catalogsource to be created and become ready")

	glog.V(level).Infof("Wait up to %s for custom NFD catalogsource '%s' to be ready",
		nvidiagpu.WaitDuration.String(), createdNFDCustomCatalogSource.Definition.Name)
	Expect(createdNFDCustomCatalogSource.IsReady(nvidiagpu.WaitDuration)).To(BeTrue(),
		"Custom NFD catalogsource %q did not become ready", name)
}

func DeployNFDOperatorWithRetries(apiClient *clients.Settings, nfdInstance *CustomConfig, logLevel glog.Level, ocpVersion string) {
	By("Deploy NFD Operator in NFD namespace")
	err := CreateNFDNamespace(apiClient)
	Expect(err).ToNot(HaveOccurred(), "error creating NFD Namespace: %v", err)

	By("Deploy NFD OperatorGroup in NFD namespace")
	err = CreateNFDOperatorGroup(apiClient)
	Expect(err).ToNot(HaveOccurred(), "error creating NFD OperatorGroup: %v", err)

	nfdDeployed := CreateNFDDeployment(apiClient, nfdInstance.CatalogSource, logging.Level(logLevel))
	if !nfdDeployed {
		By(fmt.Sprintf("Applying workaround for NFD failing to deploy on OCP %s", ocpVersion))

		err = DeleteNFDSubscription(apiClient)
		Expect(err).ToNot(HaveOccurred(), "error deleting NFD subscription: %v", err)

		err = DeleteAnyNFDCSV(apiClient)
		Expect(err).ToNot(HaveOccurred(), "error deleting NFD CSV: %v", err)

		err = olm.DeleteOLMPods(apiClient, logging.Level(logLevel))
		Expect(err).ToNot(HaveOccurred(), "error deleting OLM pods for operator cache workaround: %v", err)

		glog.V(logLevel).Info("Re-trying NFD deployment")

		nfdDeployed = CreateNFDDeployment(apiClient, nfdInstance.CatalogSource, logging.Level(logLevel))
		Expect(nfdDeployed).ToNot(BeFalse(), "failed to deploy NFD operator")
	}

	By("Deploy NFD CR instance in NFD namespace")
	err = DeployCRInstance(apiClient)
	Expect(err).ToNot(HaveOccurred(), "error deploying NFD CR instance in NFD namespace: %v", err)
}
