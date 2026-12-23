package nvidiagpu

import (
	"context"
	"encoding/json"
	"fmt"

	"strings"
	"time"

	nvidiagpuv1 "github.com/NVIDIA/gpu-operator/api/nvidia/v1"
	nvidiagpuv1alpha1 "github.com/NVIDIA/k8s-operator-libs/api/upgrade/v1alpha1"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/inittools"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/networkparams"

	internalNFD "github.com/rh-ecosystem-edge/nvidia-ci/internal/nfd"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/nvidiagpuconfig"
	_ "github.com/rh-ecosystem-edge/nvidia-ci/pkg/clients"
	. "github.com/rh-ecosystem-edge/nvidia-ci/pkg/global"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/machine"

	nfd "github.com/rh-ecosystem-edge/nvidia-ci/pkg/nfd"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/nfdcheck"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/nodes"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/nvidiagpu"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/operatorconfig"

	"github.com/golang/glog"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/configmap"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/namespace"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/olm"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/pod"

	"github.com/operator-framework/api/pkg/operators/v1alpha1"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/check"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/deploy"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/get"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/gpuburn"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/gpuparams"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/tsparams"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/wait"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/dcgm"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/mig"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

var (
	nfdInstance = operatorconfig.NewCustomConfig()
	burn        = nvidiagpu.NewDefaultGPUBurnConfig()

	InstallPlanApproval v1alpha1.Approval = "Automatic"

	WorkerNodeSelector = map[string]string{
		inittools.GeneralConfig.WorkerLabel: "",
		nvidiagpu.NvidiaGPULabel:            "true",
	}

	BurnImageName = map[string]string{
		"amd64": "quay.io/wabouham/gpu_burn_amd64:ubi9",
		"arm64": "quay.io/wabouham/gpu_burn_arm64:ubi9",
	}

	gpuCount int

	// commonNamespaceLabels are applied to every namespace this suite creates (GPU Operator,
	// gpu-burn), to enable cluster monitoring and satisfy the Pod Security admission level
	// required by privileged operand/workload pods.
	commonNamespaceLabels = map[string]string{
		"openshift.io/cluster-monitoring":    "true",
		"pod-security.kubernetes.io/enforce": "privileged",
	}

	machineSetNamespace         = "openshift-machine-api"
	replicas              int32 = 1
	workerMachineSetLabel       = "machine.openshift.io/cluster-api-machine-role"

	// NvidiaGPUConfig provides access to general configuration parameters.
	nvidiaGPUConfig *nvidiagpuconfig.NvidiaGPUConfig
	nfdConfig       *internalNFD.NFDConfig

	ScaleCluster  = false
	CatalogSource = UndefinedValue

	CustomCatalogSource = UndefinedValue

	createGPUCustomCatalogsource = false

	CustomCatalogsourceIndexImage = UndefinedValue

	SubscriptionChannel        = UndefinedValue
	DefaultSubscriptionChannel = UndefinedValue
	OperatorUpgradeToChannel   = UndefinedValue
	cleanupAfterTest           = true
	deployFromBundle           = false
	operatorBundleImage        = ""
	CurrentCSV                 = ""
	CurrentCSVVersion          = ""
	clusterArchitecture        = UndefinedValue
	labelsToCheck              = []string{}
	// scaledGPUMachineSet is set when Deploy creates a GPU MachineSet (ScaleCluster).
	// Deferred Deploy cleanup may keep it for Ordered siblings; BeforeAll DeferCleanup
	// (CleanupAfterAll) deletes it for the plain gpu / nvidia-ci:gpu path when
	// cleanupAfterTest is set.
	scaledGPUMachineSet *machine.SetBuilder
)

const (
	jsonPatchOpAdd    = "add"
	jsonPatchKeyPath  = "path"
	jsonPatchKeyValue = "value"
)

var _ = Describe("GPU", Ordered, Label(tsparams.LabelSuite), func() {

	nvidiaGPUConfig = nvidiagpuconfig.NewNvidiaGPUConfig()

	nfdConfig, _ = internalNFD.NewNFDConfig()

	Context("DeployGpu", Label("deploy-gpu-with-dtk"), func() {

		BeforeAll(func() {
			glog.V(0).Infof("Start of the test case, BeforeAll")
			if nvidiaGPUConfig.InstanceType == "" {
				glog.V(gpuparams.GpuLogLevel).Infof("env variable NVIDIAGPU_GPU_MACHINESET_INSTANCE_TYPE" +
					" is not set, skipping scaling cluster")
				ScaleCluster = false

			} else {
				glog.V(gpuparams.GpuLogLevel).Infof("env variable NVIDIAGPU_GPU_MACHINESET_INSTANCE_TYPE"+
					" is set to '%s', scaling cluster to add a GPU enabled machineset", nvidiaGPUConfig.InstanceType)
				ScaleCluster = true
			}

			if nvidiaGPUConfig.CatalogSource == "" {
				glog.V(gpuparams.GpuLogLevel).Infof("env variable NVIDIAGPU_CATALOGSOURCE"+
					" is not set, using default GPU catalogsource '%s'", nvidiagpu.CatalogSourceDefault)
				CatalogSource = nvidiagpu.CatalogSourceDefault
			} else {
				CatalogSource = nvidiaGPUConfig.CatalogSource
				glog.V(gpuparams.GpuLogLevel).Infof("GPU catalogsource now set to env variable "+
					"NVIDIAGPU_CATALOGSOURCE value '%s'", CatalogSource)
			}

			if nvidiaGPUConfig.SubscriptionChannel == "" {
				glog.V(gpuparams.GpuLogLevel).Infof("env variable NVIDIAGPU_SUBSCRIPTION_CHANNEL" +
					" is not set, will deploy latest channel")
				SubscriptionChannel = UndefinedValue
			} else {
				SubscriptionChannel = nvidiaGPUConfig.SubscriptionChannel
				glog.V(gpuparams.GpuLogLevel).Infof("GPU Subscription Channel now set to env variable "+
					"NVIDIAGPU_SUBSCRIPTION_CHANNEL value '%s'", SubscriptionChannel)
			}

			if nvidiaGPUConfig.ClusterPolicyPatch == "" {
				glog.V(gpuparams.GpuLogLevel).Infof("env variable NVIDIAGPU_GPU_CLUSTER_POLICY_PATCH" +
					" is not set, will deploy default ClusterPolicy")
			} else {
				glog.V(gpuparams.GpuLogLevel).Infof("ClusterPolicy patch env variable NVIDIAGPU_GPU_CLUSTER_POLICY_PATCH"+
					" is set to '%s'", nvidiaGPUConfig.ClusterPolicyPatch)
			}

			cleanupAfterTest = nvidiaGPUConfig.CleanupAfterTest
			glog.V(0).Infof("CleanupAfterTest: %v", cleanupAfterTest)

			// Register MachineSet + operator/OLM teardown as soon as cleanupAfterTest
			// is known (CleanupAfterAll), before EnsureNFDIsInstalled or later BeforeAll
			// steps can fail and skip registration. On Ginkgo v2.32.1, AfterAll runs
			// before the final It's DeferCleanup (onsi/ginkgo#1284); tearing down
			// ClusterPolicy or a ScaleCluster MachineSet in AfterAll would race DCGM's
			// metrics-config restore. CleanupAfterEach (DCGM restore) runs before
			// CleanupAfterAll; then LIFO: MachineSet, ClusterPolicy, operator/OLM.
			// Still runs for standalone dcgm-monitoring when cleanupAfterTest is set.
			if cleanupAfterTest {
				DeferCleanup(cleanupOLMResources)
				DeferCleanup(cleanupClusterPolicy)
				DeferCleanup(cleanupScaledGPUMachineSet)
			}

			// Chained follow-on labels: if any appear in the Ginkgo filter, Deploy
			// deferred cleanup keeps the GPU Operator. DCGM retention is handled in
			// ShouldKeepOperator via the DCGM monitoring spec's complete inherited
			// label set (gpu + deploy-gpu-with-dtk + nvidia-ci:gpu + dcgm-monitoring),
			// so DCGM can be excluded without a false keep from a bare "gpu"
			// substring, and filters like deploy-gpu-with-dtk still retain the
			// operator. Empty/unset TEST_LABELS still keeps the operator for the
			// full Ordered suite.
			labelsToCheck = []string{"operator-upgrade", "single-mig", "mixed-mig",
				"time-slicing", "reboot"}
			glog.V(0).Infof("LabelsToCheck: %v", labelsToCheck)

			if cleanupAfterTest && !mig.ShouldKeepOperator(labelsToCheck) {
				glog.V(gpuparams.GpuLogLevel).Info("NVIDIAGPU_CLEANUP is not set or is set to true; cleaning up resources after test case execution.")
			} else {
				glog.V(gpuparams.GpuLogLevel).Infof("NVIDIAGPU_CLEANUP is set to '%v'; skipping cleanup after test case execution.", cleanupAfterTest)
				glog.V(gpuparams.GpuLogLevel).Infof("... or labels prevent immediate cleanup")
			}

			if nvidiaGPUConfig.DeployFromBundle {
				deployFromBundle = true
				operatorBundleImage = nvidiaGPUConfig.BundleImage
				Expect(operatorBundleImage).ToNot(BeEmpty(),
					"NVIDIAGPU_BUNDLE_IMAGE must be set when NVIDIAGPU_DEPLOY_FROM_BUNDLE=true")
				glog.V(gpuparams.GpuLogLevel).Infof("Deploying GPU Operator from bundle image '%s'",
					operatorBundleImage)
			} else {
				glog.V(gpuparams.GpuLogLevel).Infof("env variable NVIDIAGPU_DEPLOY_FROM_BUNDLE" +
					" is set to false or is not set, will deploy GPU Operator from catalogsource")
				deployFromBundle = false
			}

			if nvidiaGPUConfig.OperatorUpgradeToChannel == "" {
				glog.V(gpuparams.GpuLogLevel).Infof("env variable NVIDIAGPU_SUBSCRIPTION_UPGRADE_TO_CHANNEL" +
					" is not set, will not run the Upgrade Testcase")
				OperatorUpgradeToChannel = UndefinedValue
			} else {
				OperatorUpgradeToChannel = nvidiaGPUConfig.OperatorUpgradeToChannel
				glog.V(gpuparams.GpuLogLevel).Infof("GPU Operator Upgrade to channel now set to env variable "+
					"NVIDIAGPU_SUBSCRIPTION_UPGRADE_TO_CHANNEL value '%s'", OperatorUpgradeToChannel)
			}

			if nvidiaGPUConfig.GPUFallbackCatalogsourceIndexImage != "" {
				glog.V(gpuparams.GpuLogLevel).Infof("env variable "+
					"NVIDIAGPU_GPU_FALLBACK_CATALOGSOURCE_INDEX_IMAGE is set, and has value: '%s'",
					nvidiaGPUConfig.GPUFallbackCatalogsourceIndexImage)

				CustomCatalogsourceIndexImage = nvidiaGPUConfig.GPUFallbackCatalogsourceIndexImage

				glog.V(gpuparams.GpuLogLevel).Infof("Setting flag to create custom GPU operator catalogsource" +
					" from fall back index image to True")

				createGPUCustomCatalogsource = true

				CustomCatalogSource = nvidiagpu.CatalogSourceDefault + "-custom"
				glog.V(gpuparams.GpuLogLevel).Infof("Setting custom GPU catalogsource name to '%s'",
					CustomCatalogSource)

			} else {
				glog.V(gpuparams.GpuLogLevel).Infof("Setting flag to create custom GPU operator catalogsource" +
					" from fall back index image to False")
				createGPUCustomCatalogsource = false
			}

			if nfdConfig.FallbackCatalogSourceIndexImage != "" {
				glog.V(gpuparams.GpuLogLevel).Infof("env variable "+
					"NFD_FALLBACK_CATALOGSOURCE_INDEX_IMAGE is set, and has value: '%s'",
					nfdConfig.FallbackCatalogSourceIndexImage)

				nfdInstance.CustomCatalogSourceIndexImage = nfdConfig.FallbackCatalogSourceIndexImage

				glog.V(gpuparams.GpuLogLevel).Infof("Setting flag to create custom NFD operator catalogsource" +
					" from fall back index image to True")

				nfdInstance.CreateCustomCatalogsource = true

				nfdInstance.CustomCatalogSource = nfd.CatalogSourceDefault + "-custom"
				glog.V(gpuparams.GpuLogLevel).Infof("Setting custom NFD catalogsource name to '%s'",
					nfdInstance.CustomCatalogSource)

			} else {
				glog.V(gpuparams.GpuLogLevel).Infof("Setting flag to create custom NFD operator catalogsource" +
					" from fall back index image to False")
				nfdInstance.CreateCustomCatalogsource = false
			}

			By("Report OpenShift version")
			ocpVersion, err := inittools.GetOpenShiftVersion()
			glog.V(gpuparams.GpuLogLevel).Infof("Current OpenShift cluster version is: '%s'", ocpVersion)

			if err != nil {
				glog.Error("Error getting OpenShift version: ", err)
			} else if err := inittools.GeneralConfig.WriteReport(OpenShiftVersionFile, []byte(ocpVersion)); err != nil {
				glog.Error("Error writing an OpenShift version file: ", err)
			}

			nfd.EnsureNFDIsInstalled(inittools.APIClient, nfdInstance, ocpVersion, gpuparams.GpuLogLevel)

			// Parsing and logging the parameters for MIG testcases and nvidia-ci parameters
			if mig.AnyLabelInFilter("single-mig", "mixed-mig", "time-slicing") || mig.IsFlagProvided("nvidia-ci.burntime") {
				mig.ParseCLIParameters()
				mig.LogCLIParameterValues()
			}
		})

		BeforeEach(func() {
			glog.V(0).Infof(
				"Verboselevel: %s GPUloglevel: %d",
				inittools.GeneralConfig.VerboseLevel, gpuparams.GpuLogLevel)
		})

		AfterEach(func() {

		})

		AfterAll(func() {
			glog.V(gpuparams.Gpu10LogLevel).Infof("cleanup in AfterAll")
			// Burn + NFD stay here (independent of MachineSet/operator CleanupAfterAll).
			// MachineSet is BeforeAll DeferCleanup so DCGM restore still has a GPU node
			// on ScaleCluster; retain labels remain inside cleanupScaledGPUMachineSet.
			if cleanupAfterTest {
				defer cleanupGPUBurnNamespace()
				defer cleanupGPUBurnConfigmap()
				defer cleanupGPUBurnPod()
			}
			if nfdInstance.CleanupAfterInstall && cleanupAfterTest {
				err := nfd.Cleanup(inittools.APIClient)
				Expect(err).ToNot(HaveOccurred(), "Error cleaning up NFD resources: %v", err)
			}
		})

		It("Deploy NVIDIA GPU Operator with DTK", Label("nvidia-ci:gpu"), func() {
			if nvidiaGPUConfig.UseGPUCluster {
				Skip("NVIDIAGPU_USE_GPU_CLUSTER is true; using the GPUCluster flow")
			}

			nfdcheck.CheckNfdInstallation(inittools.APIClient, nfd.OSLabel, nfd.GetAllowedOSLabels(), inittools.GeneralConfig.WorkerLabelMap, networkparams.LogLevel)

			By("Check if at least one worker node is GPU enabled")
			gpuNodeFound, _ := check.NodeWithLabel(inittools.APIClient, nvidiagpu.NvidiaGPULabel, inittools.GeneralConfig.WorkerLabelMap)

			glog.V(gpuparams.GpuLogLevel).Infof("The check for Nvidia GPU label returned: %v", gpuNodeFound)

			if !gpuNodeFound && !ScaleCluster {
				glog.V(gpuparams.GpuLogLevel).Infof("Skipping test:  No GPUs were found on any node and flag " +
					"to scale cluster and add a GPU machineset is set to false")
				Skip("No GPU labeled worker nodes were found and not scaling current cluster")

			} else if !gpuNodeFound && ScaleCluster {
				By("Expand the OCP cluster using machineset instanceType from the env variable " +
					"NVIDIAGPU_GPU_MACHINESET_INSTANCE_TYPE")

				var instanceType = nvidiaGPUConfig.InstanceType

				glog.V(gpuparams.GpuLogLevel).Infof(
					"Initializing new MachineSetBuilder structure with the following params: %s, %s, %v",
					machineSetNamespace, instanceType, replicas)

				gpuMsBuilder := machine.NewSetBuilderFromCopy(inittools.APIClient, machineSetNamespace, instanceType,
					workerMachineSetLabel, replicas)
				Expect(gpuMsBuilder).NotTo(BeNil(), "Failed to Initialize MachineSetBuilder"+
					" from copy")

				glog.V(gpuparams.GpuLogLevel).Infof(
					"Successfully Initialized new MachineSetBuilder from copy with name: %s",
					gpuMsBuilder.Definition.Name)

				glog.V(gpuparams.GpuLogLevel).Infof(
					"Creating MachineSet named: %s", gpuMsBuilder.Definition.Name)

				By("Create the new GPU enabled MachineSet")
				createdMsBuilder, err := gpuMsBuilder.Create()

				Expect(err).ToNot(HaveOccurred(), "error creating a GPU enabled machineset: %v",
					err)

				pulledMachineSetBuilder, err := machine.PullSet(inittools.APIClient,
					createdMsBuilder.Object.Name,
					machineSetNamespace)

				Expect(err).ToNot(HaveOccurred(), "error pulling GPU enabled machineset:"+
					"  %v", err)

				glog.V(gpuparams.GpuLogLevel).Infof("Successfully pulled GPU enabled machineset %s",
					pulledMachineSetBuilder.Object.Name)

				By("Wait on machineset to be ready")
				glog.V(gpuparams.GpuLogLevel).Infof("Just before waiting for GPU enabled machineset %s "+
					"to be in Ready state", createdMsBuilder.Definition.Name)

				err = machine.WaitForMachineSetReady(inittools.APIClient, machineSetNamespace,
					createdMsBuilder.Definition.Name, nvidiagpu.MachineReadyWaitDuration)

				Expect(err).ToNot(HaveOccurred(), "Failed to detect at least one replica"+
					" of MachineSet %s in Ready state during 15 min polling interval: %v",
					pulledMachineSetBuilder.Definition.Name, err)

				scaledGPUMachineSet = pulledMachineSetBuilder
				defer func() {
					defer GinkgoRecover()
					// Keep MachineSet for Ordered siblings (e.g. DCGM under gpu /
					// nvidia-ci:gpu). CleanupAfterAll deletes it for the plain path;
					// chained labels such as reboot continue to retain it.
					if cleanupAfterTest && !mig.ShouldKeepOperator(labelsToCheck) {
						err := pulledMachineSetBuilder.Delete()
						Expect(err).ToNot(HaveOccurred())
						scaledGPUMachineSet = nil
					}
				}()
			}

			// Here we don't need this step is we already have a GPU worker node on cluster
			if ScaleCluster {
				glog.V(gpuparams.GpuLogLevel).Infof("Sleeping for %s to allow the newly created GPU worker node to be labeled by NFD", nvidiagpu.NodeLabelingDelay.String())
				time.Sleep(nvidiagpu.NodeLabelingDelay)
			}

			By("Get Cluster Architecture from first GPU enabled worker node")
			glog.V(gpuparams.GpuLogLevel).Infof("Getting cluster architecture from nodes with "+
				"WorkerNodeSelector: %v", WorkerNodeSelector)
			clusterArch, err := get.GetClusterArchitecture(inittools.APIClient, WorkerNodeSelector)
			Expect(err).ToNot(HaveOccurred(), "error getting cluster architecture:  %v ", err)

			clusterArchitecture = clusterArch
			glog.V(gpuparams.GpuLogLevel).Infof("cluster architecture for GPU enabled worker node is: %s",
				clusterArchitecture)

			By("Resolve GPU Operator installation source")
			if deployFromBundle {
				Expect(operatorBundleImage).ToNot(BeEmpty(),
					"NVIDIAGPU_BUNDLE_IMAGE must be set when NVIDIAGPU_DEPLOY_FROM_BUNDLE=true")
			} else {
				glog.V(gpuparams.GpuLogLevel).Infof("Deploying GPU operator from catalogsource")

				By("Check if GPU packagemanifest exists in GPU catalog")
				glog.V(gpuparams.GpuLogLevel).Infof("Using GPU catalogsource '%s'", CatalogSource)

				gpuPkgManifestBuilderByCatalog, err := olm.PullPackageManifestByCatalog(
					inittools.APIClient,
					nvidiagpu.Package,
					nvidiagpu.CatalogSourceNamespace,
					CatalogSource,
				)
				if err != nil {
					glog.V(gpuparams.GpuLogLevel).Infof("Error trying to pull GPU packagemanifest '%s' from"+
						" catalog '%s': '%v'", nvidiagpu.Package, CatalogSource, err.Error())
				}

				if gpuPkgManifestBuilderByCatalog == nil {
					glog.V(gpuparams.GpuLogLevel).Infof("The GPU packagemanifest '%s' was not "+
						"found in catalog '%s'", nvidiagpu.Package, CatalogSource)

					if createGPUCustomCatalogsource {
						glog.V(gpuparams.GpuLogLevel).Infof("Creating custom catalogsource '%s' for GPU Operator, "+
							"with index image '%s'", CustomCatalogSource, CustomCatalogsourceIndexImage)

						glog.V(gpuparams.GpuLogLevel).Infof("Deploying a custom GPU catalogsource '%s' with '%s' "+
							"index image", CustomCatalogSource, CustomCatalogsourceIndexImage)

						gpuCustomCatalogSourceBuilder := olm.NewCatalogSourceBuilderWithIndexImage(inittools.APIClient,
							CustomCatalogSource, nvidiagpu.CatalogSourceNamespace, CustomCatalogsourceIndexImage,
							nvidiagpu.CustomCatalogSourceDisplayName, nvidiagpu.CustomCatalogSourcePublisherName)

						Expect(gpuCustomCatalogSourceBuilder).NotTo(BeNil(), "Failed to Initialize "+
							"CatalogSourceBuilder for custom GPU catalogsource '%s'", CustomCatalogSource)

						createdGPUCustomCatalogSourceBuilder, err := gpuCustomCatalogSourceBuilder.Create()
						glog.V(gpuparams.GpuLogLevel).Infof("Creating custom GPU Catalogsource builder object "+
							"'%s'", createdGPUCustomCatalogSourceBuilder.Definition.Name)
						Expect(err).ToNot(HaveOccurred(), "error creating custom GPU catalogsource "+
							"builder Object name %s:  %v", CustomCatalogSource, err)

						By(fmt.Sprintf("Sleep for %s to allow the GPU custom catalogsource to be created", nvidiagpu.CatalogSourceCreationDelay))
						time.Sleep(nvidiagpu.CatalogSourceCreationDelay)

						glog.V(gpuparams.GpuLogLevel).Infof("Wait up to %s for custom GPU catalogsource to be ready", nvidiagpu.CatalogSourceReadyTimeout)

						Expect(createdGPUCustomCatalogSourceBuilder.IsReady(nvidiagpu.CatalogSourceReadyTimeout)).NotTo(BeFalse())

						CatalogSource = createdGPUCustomCatalogSourceBuilder.Definition.Name

						glog.V(gpuparams.GpuLogLevel).Infof("Custom GPU catalogsource '%s' is now ready",
							createdGPUCustomCatalogSourceBuilder.Definition.Name)

						gpuPkgManifestBuilderByCustomCatalog, err := olm.PullPackageManifestByCatalogWithTimeout(inittools.APIClient,
							nvidiagpu.Package, nvidiagpu.CatalogSourceNamespace, CustomCatalogSource,
							nvidiagpu.PackageManifestCheckInterval, nvidiagpu.PackageManifestTimeout)

						Expect(err).ToNot(HaveOccurred(), "error getting GPU packagemanifest '%s' "+
							"from custom catalog '%s':  %v", nvidiagpu.Package, CustomCatalogSource, err)

						By("Get the GPU Default Channel from Packagemanifest")
						DefaultSubscriptionChannel = gpuPkgManifestBuilderByCustomCatalog.Object.Status.DefaultChannel
						glog.V(gpuparams.GpuLogLevel).Infof("GPU channel '%s' retrieved from packagemanifest "+
							"of custom catalogsource '%s'", DefaultSubscriptionChannel, CustomCatalogSource)

					} else {
						Skip("gpu-operator-certified packagemanifest not found in default 'certified-operators'" +
							"catalogsource, and flag to deploy custom GPU catalogsource is false")
					}

				} else {
					glog.V(gpuparams.GpuLogLevel).Infof("GPU packagemanifest '%s' was found in"+
						" catalog '%s'", gpuPkgManifestBuilderByCatalog.Object.Name, CatalogSource)

					By("Get the GPU Default Channel from Packagemanifest")
					DefaultSubscriptionChannel = gpuPkgManifestBuilderByCatalog.Object.Status.DefaultChannel
					glog.V(gpuparams.GpuLogLevel).Infof("GPU channel '%s' was retrieved from GPU packagemanifest",
						DefaultSubscriptionChannel)
				}

			}

			By("Install GPU Operator")
			subscriptionChannel := DefaultSubscriptionChannel
			if SubscriptionChannel != UndefinedValue {
				subscriptionChannel = SubscriptionChannel
			}
			installResult, err := deploy.InstallOperator(inittools.APIClient, gpuparams.GpuLogLevel, deploy.OLMInstallConfig{
				Namespace:                       nvidiagpu.NvidiaGPUNamespace,
				NamespaceLabels:                 commonNamespaceLabels,
				OperatorGroupName:               nvidiagpu.OperatorGroupName,
				SubscriptionName:                nvidiagpu.SubscriptionName,
				PackageName:                     nvidiagpu.Package,
				CatalogSource:                   CatalogSource,
				CatalogSourceNamespace:          nvidiagpu.CatalogSourceNamespace,
				Channel:                         subscriptionChannel,
				InstallPlanApproval:             InstallPlanApproval,
				DeploymentName:                  nvidiagpu.OperatorDeployment,
				DeployFromBundle:                deployFromBundle,
				BundleImage:                     operatorBundleImage,
				BundleDeploymentTimeout:         nvidiagpu.GpuBundleDeploymentTimeout,
				DeploymentCreationCheckInterval: nvidiagpu.DeploymentCreationCheckInterval,
				DeploymentCreationTimeout:       nvidiagpu.DeploymentCreationTimeout,
				DeploymentReadyTimeout:          nvidiagpu.OperatorDeploymentReadyTimeout,
				InstalledCSVCheckInterval:       nvidiagpu.PackageManifestCheckInterval,
				InstalledCSVTimeout:             nvidiagpu.PackageManifestTimeout,
				CSVSucceededCheckInterval:       nvidiagpu.CsvSucceededCheckInterval,
				CSVSucceededTimeout:             nvidiagpu.CsvSucceededTimeout,
			})
			Expect(err).ToNot(HaveOccurred(), "Failed to install GPU Operator: %v", err)
			Expect(installResult).ToNot(BeNil())
			Expect(installResult.CSVBuilder).ToNot(BeNil())

			CurrentCSV = installResult.CSVBuilder.Definition.Name
			CurrentCSVVersion = installResult.CSVBuilder.Definition.Spec.Version.String()
			csvVersionString := CurrentCSVVersion
			if deployFromBundle {
				csvVersionString = fmt.Sprintf("%s(bundle)", CurrentCSVVersion)
			}
			if err := inittools.GeneralConfig.WriteReport(OperatorVersionFile, []byte(csvVersionString)); err != nil {
				glog.Error("Error writing an operator version file: ", err)
			}

			namespaceBuilder := installResult.NamespaceBuilder
			operatorGroupBuilder := installResult.OperatorGroupBuilder
			subscriptionBuilder := installResult.SubscriptionBuilder
			clusterCSV := installResult.CSVBuilder
			defer func() {
				defer GinkgoRecover()
				if cleanupAfterTest && !mig.ShouldKeepOperator(labelsToCheck) && namespaceBuilder != nil {
					Expect(namespaceBuilder.Delete()).To(Succeed())
				}
			}()
			defer func() {
				defer GinkgoRecover()
				if cleanupAfterTest && !mig.ShouldKeepOperator(labelsToCheck) && operatorGroupBuilder != nil {
					Expect(operatorGroupBuilder.Delete()).To(Succeed())
				}
			}()
			defer func() {
				defer GinkgoRecover()
				if cleanupAfterTest && !mig.ShouldKeepOperator(labelsToCheck) && subscriptionBuilder != nil {
					Expect(subscriptionBuilder.Delete()).To(Succeed())
				}
			}()
			defer func() {
				defer GinkgoRecover()
				if cleanupAfterTest && !mig.ShouldKeepOperator(labelsToCheck) && clusterCSV != nil {
					Expect(clusterCSV.Delete()).To(Succeed())
				}
			}()

			almExamples := installResult.AlmExamples

			By("Deploy ClusterPolicy")

			clusterPolicyPatch := nvidiaGPUConfig.ClusterPolicyPatch

			var precompiledBranches []string

			if nvidiaGPUConfig.UsePrecompiledDriver {
				glog.V(gpuparams.GpuLogLevel).Infof("UsePrecompiledDriver is enabled, discovering driver version from registry")

				gpuNodeSelector := fmt.Sprintf("%s=,%s=true",
					inittools.GeneralConfig.WorkerLabel, nvidiagpu.NvidiaGPULabel)
				workerNodes, err := nodes.List(inittools.APIClient,
					metav1.ListOptions{LabelSelector: gpuNodeSelector})
				Expect(err).ToNot(HaveOccurred(), "Failed to list GPU worker nodes")
				Expect(workerNodes).ToNot(BeEmpty(), "No GPU worker nodes found")

				kernelVersion := workerNodes[0].Object.Status.NodeInfo.KernelVersion
				glog.V(gpuparams.GpuLogLevel).Infof("Worker node kernel version: %s", kernelVersion)

				discoveredVersions, err := nvidiagpu.DiscoverPrecompiledDriverVersion(inittools.APIClient, kernelVersion)
				Expect(err).ToNot(HaveOccurred(), "Failed to discover precompiled driver version: %v", err)
				glog.V(gpuparams.GpuLogLevel).Infof("Discovered precompiled driver versions: %v", discoveredVersions)

				branchSetting := nvidiaGPUConfig.PrecompiledDriverBranch
				switch {
				case branchSetting == "":
					precompiledBranches = discoveredVersions[:1]
				case strings.EqualFold(branchSetting, "all"):
					precompiledBranches = discoveredVersions
				default:
					for _, b := range strings.Split(branchSetting, ",") {
						if trimmed := strings.TrimSpace(b); trimmed != "" {
							precompiledBranches = append(precompiledBranches, trimmed)
						}
					}
					Expect(precompiledBranches).ToNot(BeEmpty(),
						"NVIDIAGPU_PRECOMPILED_DRIVER_BRANCH=%q produced no valid branches", branchSetting)
				}

				glog.V(gpuparams.GpuLogLevel).Infof("Precompiled driver branches to test: %v", precompiledBranches)

				driverVersion := precompiledBranches[0]

				if err := inittools.GeneralConfig.WriteReport(
					DriverBranchVersionsFile, []byte(strings.Join(precompiledBranches, "\n")+"\n")); err != nil {
					glog.Error("Error writing driver branch versions file: ", err)
				}

				precompiledImage, err := nvidiagpu.PrecompiledDriverImageForKernel(kernelVersion)
				Expect(err).ToNot(HaveOccurred(), "Failed to determine precompiled driver image for kernel %s", kernelVersion)

				precompiledOps := []map[string]interface{}{
					{"op": jsonPatchOpAdd, jsonPatchKeyPath: "/spec/driver/usePrecompiled", jsonPatchKeyValue: true},
					{"op": jsonPatchOpAdd, jsonPatchKeyPath: "/spec/driver/repository", jsonPatchKeyValue: nvidiagpu.PrecompiledDriverRepoField},
					{"op": jsonPatchOpAdd, jsonPatchKeyPath: "/spec/driver/image", jsonPatchKeyValue: precompiledImage},
					{"op": jsonPatchOpAdd, jsonPatchKeyPath: "/spec/driver/version", jsonPatchKeyValue: driverVersion},
				}

				var combinedOps []map[string]interface{}
				if clusterPolicyPatch != "" {
					err = json.Unmarshal([]byte(clusterPolicyPatch), &combinedOps)
					Expect(err).ToNot(HaveOccurred(), "Failed to parse existing ClusterPolicy patch")
				}
				combinedOps = append(combinedOps, precompiledOps...)

				patchBytes, err := json.Marshal(combinedOps)
				Expect(err).ToNot(HaveOccurred(), "Failed to marshal combined ClusterPolicy patch")
				clusterPolicyPatch = string(patchBytes)

				glog.V(gpuparams.GpuLogLevel).Infof("Combined ClusterPolicy patch: %s", clusterPolicyPatch)
			}

			var clusterPolicyBuilder *nvidiagpu.Builder
			if clusterPolicyPatch == "" {
				glog.V(gpuparams.GpuLogLevel).Infof("Creating default ClusterPolicy from CSV almExamples without modifications")
				clusterPolicyBuilder = nvidiagpu.NewBuilderFromObjectString(inittools.APIClient, almExamples)
			} else {
				glog.V(gpuparams.GpuLogLevel).Infof("Creating default ClusterPolicy from CSV almExamples and applying a patch")
				clusterPolicyBuilder = nvidiagpu.NewBuilderFromObjectStringAndPatch(inittools.APIClient, almExamples, clusterPolicyPatch)
			}

			createdClusterPolicyBuilder, err := clusterPolicyBuilder.Create()
			Expect(err).ToNot(HaveOccurred(), "Error Creating ClusterPolicy from csv "+
				"almExamples  %v ", err)
			glog.V(gpuparams.GpuLogLevel).Infof("ClusterPolicy '%s' is successfully created",
				createdClusterPolicyBuilder.Definition.Name)

			defer func() {
				defer GinkgoRecover()
				if cleanupAfterTest && !mig.ShouldKeepOperator(labelsToCheck) {
					_, err := createdClusterPolicyBuilder.Delete()
					Expect(err).ToNot(HaveOccurred())
				}
			}()

			By("Pull the ClusterPolicy just created from cluster, with updated fields")
			pulledClusterPolicy, err := nvidiagpu.Pull(inittools.APIClient, nvidiagpu.ClusterPolicyName)
			Expect(err).ToNot(HaveOccurred(), "error pulling ClusterPolicy %s from cluster: "+
				" %v ", nvidiagpu.ClusterPolicyName, err)

			cpJSON, err := json.MarshalIndent(pulledClusterPolicy, "", " ")

			if err == nil {
				glog.V(gpuparams.GpuLogLevel).Infof("The ClusterPolicy just created has name:  %v",
					pulledClusterPolicy.Definition.Name)
				glog.V(gpuparams.GpuLogLevel).Infof("The ClusterPolicy just created marshalled "+
					"in json: %v", string(cpJSON))
			} else {
				glog.V(gpuparams.GpuLogLevel).Infof("Error Marshalling ClusterPolicy into json:  %v",
					err)
			}

			By(fmt.Sprintf("Wait up to %s for ClusterPolicy to be ready", nvidiagpu.ClusterPolicyReadyTimeout))
			glog.V(gpuparams.GpuLogLevel).Infof("Waiting up to %s for ClusterPolicy to be ready", nvidiagpu.ClusterPolicyReadyTimeout)
			err = wait.ClusterPolicyReady(inittools.APIClient, nvidiagpu.ClusterPolicyName,
				nvidiagpu.ClusterPolicyReadyCheckInterval, nvidiagpu.ClusterPolicyReadyTimeout)

			glog.V(gpuparams.GpuLogLevel).Infof("error waiting for ClusterPolicy to be Ready:  %v ", err)
			Expect(err).ToNot(HaveOccurred(), "error waiting for ClusterPolicy to be Ready:  %v ",
				err)

			By("Pull the ready ClusterPolicy from cluster, with updated fields")
			pulledReadyClusterPolicy, err := nvidiagpu.Pull(inittools.APIClient, nvidiagpu.ClusterPolicyName)
			Expect(err).ToNot(HaveOccurred(), "error pulling ClusterPolicy %s from cluster: "+
				" %v ", nvidiagpu.ClusterPolicyName, err)

			cpReadyJSON, err := json.MarshalIndent(pulledReadyClusterPolicy, "", " ")

			if err == nil {
				glog.V(gpuparams.GpuLogLevel).Infof("The ready ClusterPolicy just has name:  %v",
					pulledReadyClusterPolicy.Definition.Name)
				glog.V(gpuparams.GpuLogLevel).Infof("The ready ClusterPolicy just marshalled "+
					"in json: %v", string(cpReadyJSON))
			} else {
				glog.V(gpuparams.GpuLogLevel).Infof("Error Marshalling the ready ClusterPolicy into json:  %v",
					err)
			}

			By("Disable MIG if configured on GPU nodes")
			migActive, err := mig.IsMig(WorkerNodeSelector)
			Expect(err).ToNot(HaveOccurred(), "error checking MIG status on GPU nodes: %v", err)
			if migActive {
				mig.DisableMig(WorkerNodeSelector)
			}

			By("Check GPU count on GPU nodes and apply --nvidia-ci.max-gpu")
			gpuCount = nvidiagpu.EffectiveGPUCount(WorkerNodeSelector)

			By("Create GPU Burn namespace 'test-gpu-burn'")
			gpuBurnNsBuilder := namespace.NewBuilder(inittools.APIClient, burn.Namespace)
			if gpuBurnNsBuilder.Exists() {
				glog.V(gpuparams.GpuLogLevel).Infof("The namespace '%s' already exists",
					gpuBurnNsBuilder.Object.Name)
			} else {
				glog.V(gpuparams.GpuLogLevel).Infof("Creating the gpu burn namespace '%s'",
					burn.Namespace)
				createdGPUBurnNsBuilder, err := gpuBurnNsBuilder.Create()
				Expect(err).ToNot(HaveOccurred(), "error creating gpu burn "+
					"namespace '%s' :  %v ", burn.Namespace, err)

				glog.V(gpuparams.GpuLogLevel).Infof("Successfully created namespace '%s'",
					createdGPUBurnNsBuilder.Object.Name)

				glog.V(gpuparams.GpuLogLevel).Infof("Labeling the newly created namespace '%s'",
					createdGPUBurnNsBuilder.Object.Name)

				labeledGPUBurnNsBuilder := createdGPUBurnNsBuilder.WithMultipleLabels(commonNamespaceLabels)

				newGPUBurnLabeledNsBuilder, err := labeledGPUBurnNsBuilder.Update()
				Expect(err).ToNot(HaveOccurred(), "error labeling namespace %v :  %v ",
					newGPUBurnLabeledNsBuilder.Definition.Name, err)

				glog.V(gpuparams.GpuLogLevel).Infof("The nvidia-gpu-operator labeled namespace has "+
					"labels:  %v", newGPUBurnLabeledNsBuilder.Object.Labels)
			}

			defer func() {
				defer GinkgoRecover()
				if cleanupAfterTest && !mig.ShouldKeepOperator(labelsToCheck) {
					err := gpuBurnNsBuilder.Delete()
					Expect(err).ToNot(HaveOccurred())
				}
			}()

			// If there is a previously deployed gpu-burn pod, delete it.
			// Any error is ignored, as the pod is expected to not be found.

			By("Pull the possibly existing gpu-burn pod object from the cluster")
			currentGpuBurnPodPulled, _ := pod.Pull(inittools.APIClient, burn.PodName, burn.Namespace)

			currentGpuBurnPodName, _ := get.GetFirstPodNameWithLabel(inittools.APIClient, burn.Namespace,
				burn.PodLabel)
			glog.V(gpuparams.GpuLogLevel).Infof("gpuPodName is %s ", currentGpuBurnPodName)

			// If pod name is not nil, delete it.
			if currentGpuBurnPodPulled != nil {
				glog.V(gpuparams.GpuLogLevel).Infof("Deleting gpu-burn pod")
				_, deleteErr := currentGpuBurnPodPulled.Delete()
				Expect(deleteErr).ToNot(HaveOccurred(), "Error deleting gpu-burn pod: %v", deleteErr)
			}

			By("Deploy GPU Burn configmap in test-gpu-burn namespace")
			gpuBurnConfigMap, err := gpuburn.CreateGPUBurnConfigMap(inittools.APIClient, burn.ConfigMapName,
				burn.Namespace, mig.ReadBurnTime())
			Expect(err).ToNot(HaveOccurred(), "Error Creating gpu burn configmap: %v", err)

			glog.V(gpuparams.GpuLogLevel).Infof("The created gpuBurnConfigMap has name: %s",
				gpuBurnConfigMap.Name)

			configmapBuilder, err := configmap.Pull(inittools.APIClient, burn.ConfigMapName, burn.Namespace)
			Expect(err).ToNot(HaveOccurred(), "Error pulling gpu-burn configmap '%s' from "+
				"namespace '%s': %v", burn.ConfigMapName, burn.Namespace, err)

			glog.V(gpuparams.GpuLogLevel).Infof("The pulled gpuBurnConfigMap has name: %s",
				configmapBuilder.Definition.Name)

			defer func() {
				defer GinkgoRecover()
				if cleanupAfterTest && !mig.ShouldKeepOperator(labelsToCheck) {
					err := configmapBuilder.Delete()
					Expect(err).ToNot(HaveOccurred())
				}
			}()

			By("Deploy gpu-burn pod in test-gpu-burn namespace")
			glog.V(gpuparams.GpuLogLevel).Infof("gpu-burn pod image name is: '%s', in namespace '%s', requesting %d GPUs",
				BurnImageName[clusterArchitecture], burn.Namespace, gpuCount)

			gpuBurnPod, err := gpuburn.CreateGPUBurnPodWithParam(inittools.APIClient, burn.PodName, burn.Namespace,
				BurnImageName[clusterArchitecture], "gpu", gpuCount, nvidiagpu.BurnPodCreationTimeout)
			Expect(err).ToNot(HaveOccurred(), "Error creating gpu burn pod: %v", err)

			glog.V(gpuparams.GpuLogLevel).Infof("Creating gpu-burn pod '%s' in namespace '%s'",
				burn.Namespace, burn.Namespace)

			_, err = inittools.APIClient.Pods(gpuBurnPod.Namespace).Create(context.TODO(), gpuBurnPod,
				metav1.CreateOptions{})
			Expect(err).ToNot(HaveOccurred(), "Error creating gpu-burn '%s' in "+
				"namespace '%s': %v", burn.Namespace, burn.Namespace, err)

			glog.V(gpuparams.GpuLogLevel).Infof("The created gpuBurnPod has name: %s has status: %v ",
				gpuBurnPod.Name, gpuBurnPod.Status)

			By("Get the gpu-burn pod with label \"app=gpu-burn-app\"")
			gpuPodName, err := get.GetFirstPodNameWithLabel(inittools.APIClient, burn.Namespace, burn.PodLabel)
			Expect(err).ToNot(HaveOccurred(), "error getting gpu-burn pod with label "+
				"'app=gpu-burn-app' from namespace '%s' :  %v ", burn.Namespace, err)
			glog.V(gpuparams.GpuLogLevel).Infof("gpuPodName is %s ", gpuPodName)

			By("Pull the gpu-burn pod object from the cluster")
			gpuPodPulled, err := pod.Pull(inittools.APIClient, gpuPodName, burn.Namespace)
			Expect(err).ToNot(HaveOccurred(), "error pulling gpu-burn pod from "+
				"namespace '%s' :  %v ", burn.Namespace, err)

			By("Cleanup gpu-burn pod only if cleanupAfterTest is true and OperatorUpgradeToChannel is undefined")
			defer func() {
				defer GinkgoRecover()
				if cleanupAfterTest && !mig.ShouldKeepOperator(labelsToCheck) && OperatorUpgradeToChannel == UndefinedValue {
					_, err := gpuPodPulled.Delete()
					Expect(err).ToNot(HaveOccurred())
				}
			}()

			By(fmt.Sprintf("Wait for up to %s for gpu-burn pod to be scheduled onto a GPU node (Phase 1)", nvidiagpu.BurnPodScheduledTimeout))
			err = gpuPodPulled.WaitUntilScheduled(nvidiagpu.BurnPodScheduledTimeout)
			Expect(err).ToNot(HaveOccurred(), "gpu-burn pod in namespace '%s' was not scheduled "+
				"(no GPU node available): %v", burn.Namespace, err)
			glog.V(gpuparams.GpuLogLevel).Infof("gpu-burn pod is scheduled onto a GPU node")

			By(fmt.Sprintf("Wait for up to %s for gpu-burn pod to be in Running or Succeeded phase (Phase 2)", nvidiagpu.BurnPodRunningTimeout))
			err = gpuPodPulled.WaitUntilRunningOrSucceeded(nvidiagpu.BurnPodRunningTimeout)
			Expect(err).ToNot(HaveOccurred(), "gpu-burn pod in namespace '%s' did not reach Running or "+
				"Succeeded phase (pod may have failed or image pull may have taken too long): %v", burn.Namespace, err)
			glog.V(gpuparams.GpuLogLevel).Infof("gpu-burn pod now in Running or Succeeded phase")

			By(fmt.Sprintf("Wait for up to %s for gpu-burn pod to run to completion and be in Succeeded phase/Completed status", nvidiagpu.BurnPodSuccessTimeout))
			err = gpuPodPulled.WaitUntilInStatus(corev1.PodSucceeded, nvidiagpu.BurnPodSuccessTimeout)

			Expect(err).ToNot(HaveOccurred(), "timeout waiting for gpu-burn pod '%s' in "+
				"namespace '%s'to go Succeeded phase/Completed status:  %v ", burn.Namespace, burn.Namespace, err)
			glog.V(gpuparams.GpuLogLevel).Infof("gpu-burn pod now in Succeeded Phase/Completed status")

			By("Get the gpu-burn pod logs")
			glog.V(gpuparams.GpuLogLevel).Infof("Get the gpu-burn pod logs")

			gpuBurnLogs, err := gpuPodPulled.GetLog(nvidiagpu.BurnLogCollectionPeriod, "gpu-burn-ctr")

			Expect(err).ToNot(HaveOccurred(), "error getting gpu-burn pod '%s' logs "+
				"from gpu burn namespace '%s' :  %v ", burn.Namespace, err)
			glog.V(gpuparams.GpuLogLevel).Infof("Gpu-burn pod '%s' logs:\n%s",
				gpuPodPulled.Definition.Name, gpuBurnLogs)

			By("Parse the gpu-burn pod logs and check for successful execution")
			mig.CheckGPUBurnPodLogs(gpuBurnLogs, gpuCount)

			var failedBranches []string
			failedBranchSet := make(map[string]bool)

			for i := 1; i < len(precompiledBranches); i++ {
				nextBranch := precompiledBranches[i]
				By(fmt.Sprintf("Testing additional precompiled driver branch: %s (%d/%d)",
					nextBranch, i+1, len(precompiledBranches)))

				branchErr := testPrecompiledBranch(nextBranch, i, burn, clusterArchitecture)
				if branchErr != nil {
					glog.V(gpuparams.GpuLogLevel).Infof("Branch %s FAILED: %v", nextBranch, branchErr)
					failedBranches = append(failedBranches, fmt.Sprintf("%s: %v", nextBranch, branchErr))
					failedBranchSet[nextBranch] = true
				} else {
					glog.V(gpuparams.GpuLogLevel).Infof("Branch %s PASSED", nextBranch)
				}
			}

			if len(failedBranches) > 0 {
				glog.V(gpuparams.GpuLogLevel).Infof(
					"WARNING: %d driver branch(es) failed (test passes because at least one branch succeeded):\n%s",
					len(failedBranches), strings.Join(failedBranches, "\n"))

				var branchLines []string
				for _, b := range precompiledBranches {
					if failedBranchSet[b] {
						branchLines = append(branchLines, b+":failed")
					} else {
						branchLines = append(branchLines, b)
					}
				}
				err := inittools.GeneralConfig.WriteReport(
					DriverBranchVersionsFile, []byte(strings.Join(branchLines, "\n")+"\n"))
				Expect(err).ToNot(HaveOccurred(),
					"failed to update driver branch versions file with failure markers")
			}

		})

		It("Validate GPU functionality after worker node reboot", Label("reboot"), func() {
			if !mig.IsLabelInFilter("reboot") {
				glog.V(gpuparams.GpuLogLevel).Infof("Skipping test: 'reboot' label not present in ginkgo label filter")
				Skip("Test skipped: 'reboot' label not present in ginkgo label filter")
			}

			By("Get GPU worker nodes")
			gpuNodeSelector := fmt.Sprintf("%s=,%s=true",
				inittools.GeneralConfig.WorkerLabel, nvidiagpu.NvidiaGPULabel)
			gpuWorkerNodes, err := nodes.List(inittools.APIClient,
				metav1.ListOptions{LabelSelector: gpuNodeSelector})
			Expect(err).ToNot(HaveOccurred(), "error listing GPU worker nodes: %v", err)
			Expect(gpuWorkerNodes).ToNot(BeEmpty(), "no GPU worker nodes found")

			targetNode := gpuWorkerNodes[0]
			targetNodeName := targetNode.Object.Name
			glog.V(gpuparams.GpuLogLevel).Infof("Selected GPU worker node for reboot test: %s", targetNodeName)

			By("Get cluster architecture")
			clusterArch, err := get.GetClusterArchitecture(inittools.APIClient, WorkerNodeSelector)
			Expect(err).ToNot(HaveOccurred(), "error getting cluster architecture: %v", err)

			By(fmt.Sprintf("Run pre-reboot gpu-burn on node %s", targetNodeName))
			runGPUBurnOnNode("gpu-burn-pre-reboot", targetNodeName, clusterArch)

			By("Capture BootID before reboot")
			bootIDCtx, bootIDCancel := context.WithTimeout(context.Background(), 10*time.Second)
			freshNode, err := inittools.APIClient.CoreV1Interface.Nodes().Get(
				bootIDCtx, targetNodeName, metav1.GetOptions{})
			bootIDCancel()
			Expect(err).ToNot(HaveOccurred(), "error refreshing node %s before capturing BootID: %v",
				targetNodeName, err)

			originalBootID := freshNode.Status.NodeInfo.BootID
			glog.V(gpuparams.GpuLogLevel).Infof("Node %s BootID before reboot: %s", targetNodeName, originalBootID)

			By(fmt.Sprintf("Trigger reboot on node %s", targetNodeName))
			err = nodes.RebootNode(inittools.APIClient, targetNodeName)
			Expect(err).ToNot(HaveOccurred(), "error triggering reboot on node %s: %v", targetNodeName, err)

			By(fmt.Sprintf("Wait for node %s to reboot (BootID change) and become Ready", targetNodeName))
			err = nodes.WaitForNodeReboot(inittools.APIClient, targetNodeName, originalBootID, nodes.NodeRebootTimeout)
			Expect(err).ToNot(HaveOccurred(), "node %s did not complete reboot: %v", targetNodeName, err)
			glog.V(gpuparams.GpuLogLevel).Infof("Node %s is Ready with new BootID after reboot", targetNodeName)

			By("Wait for ClusterPolicy to be ready after reboot")
			err = wait.ClusterPolicyReady(inittools.APIClient, nvidiagpu.ClusterPolicyName,
				nvidiagpu.ClusterPolicyReadyCheckInterval, nodes.PostRebootClusterPolicyTimeout)
			Expect(err).ToNot(HaveOccurred(), "ClusterPolicy did not become ready after reboot: %v", err)
			glog.V(gpuparams.GpuLogLevel).Infof("ClusterPolicy is ready after reboot")

			By(fmt.Sprintf("Run post-reboot gpu-burn on node %s", targetNodeName))
			runGPUBurnOnNode("gpu-burn-post-reboot", targetNodeName, clusterArch)

			glog.V(gpuparams.GpuLogLevel).Infof("Reboot test passed: GPU functionality validated on node %s after reboot",
				targetNodeName)
		})

		It("Upgrade NVIDIA GPU Operator", Label("operator-upgrade"), func() {

			if OperatorUpgradeToChannel == UndefinedValue {
				glog.V(gpuparams.GpuLogLevel).Infof("Operator Upgrade To Channel not set, skipping " +
					"Operator Upgrade Testcase")
				Skip("Operator Upgrade To Channel not set, skipping Operator Upgrade Testcase")
			}

			By("Starting GPU Operator Upgrade testcase")
			glog.V(gpuparams.GpuLogLevel).Infof("\"Starting GPU Operator Upgrade testcase")

			glog.V(100).Infof(
				"Pulling ClusterPolicy builder structure named '%s'", nvidiagpu.ClusterPolicyName)
			pulledClusterPolicyBuilder, err := nvidiagpu.Pull(inittools.APIClient, nvidiagpu.ClusterPolicyName)

			Expect(err).ToNot(HaveOccurred(), "error pulling ClusterPolicy builder object name '%s' "+
				"from cluster: %v", nvidiagpu.ClusterPolicyName, err)

			glog.V(100).Infof(
				"Pulled ClusterPolicy builder structure named '%s'", pulledClusterPolicyBuilder.Object.Name)

			By("Capturing current clusterPolicy ResourceVersion")
			initialClusterPolicyResourceVersion := pulledClusterPolicyBuilder.Object.ResourceVersion
			glog.V(100).Infof(
				"Pulled ClusterPolicy resourceVersion is '%s'", initialClusterPolicyResourceVersion)

			By("Updating ClusterPolicy rollingUpdate.MaxUnavailable and Driver.UpgradePolicy fields")
			var maxUnavailable = "1"
			glog.V(100).Infof(
				"Setting pulled ClusterPolicy builder daemonset rollingUpdate.MaxUnavailable value to '%s'",
				maxUnavailable)

			myRollingUpdate := nvidiagpuv1.RollingUpdateSpec{
				MaxUnavailable: maxUnavailable,
			}

			if pulledClusterPolicyBuilder.Definition.Spec.Daemonsets.RollingUpdate == nil {
				pulledClusterPolicyBuilder.Definition.Spec.Daemonsets.RollingUpdate = &myRollingUpdate
			}

			myDriverAutoUpgradeTrue := nvidiagpuv1alpha1.DriverUpgradePolicySpec{
				AutoUpgrade: true}

			if pulledClusterPolicyBuilder.Definition.Spec.Driver.UpgradePolicy == nil {
				pulledClusterPolicyBuilder.Definition.Spec.Driver.UpgradePolicy = &myDriverAutoUpgradeTrue
			}

			pulledClusterPolicyBuilder.Definition.Spec.Daemonsets.RollingUpdate.MaxUnavailable = maxUnavailable
			updatedPulledClusterPolicyBuilder, err := pulledClusterPolicyBuilder.Update(true)

			Expect(err).ToNot(HaveOccurred(), "error updating pulled ClusterPolicy builder"+
				" daemonset rollingUpdate.MaxUnavailable and Driver.UpgradePolicy fields:  %v", err)

			By("Capturing updated clusterPolicy ResourceVersion")
			updatedClusterPolicyResourceVersion := updatedPulledClusterPolicyBuilder.Object.ResourceVersion
			glog.V(100).Infof(
				"Pulled ClusterPolicy resourceVersion is '%s'", updatedClusterPolicyResourceVersion)

			glog.V(100).Infof(
				"After updating pulled ClusterPolicy builder, value of daemonset rollingUpdate.MaxUnavailable "+
					"value is now '%v'",
				updatedPulledClusterPolicyBuilder.Definition.Spec.Daemonsets.RollingUpdate.MaxUnavailable)

			glog.V(100).Infof(
				"Pulling SubscriptionBuilder structure with the following params: %s, %s", nvidiagpu.SubscriptionName,
				nvidiagpu.SubscriptionNamespace)

			pulledSubBuilder, err := olm.PullSubscription(inittools.APIClient, nvidiagpu.SubscriptionName,
				nvidiagpu.SubscriptionNamespace)

			Expect(err).ToNot(HaveOccurred(), "Error pulling subscription '%s' in "+
				"namespace '%s': %v", nvidiagpu.SubscriptionName, nvidiagpu.SubscriptionNamespace, err)

			glog.V(100).Infof(
				"Successfully Initialized pulledNodeBuilder with name: %s", pulledSubBuilder.Definition.Name)

			glog.V(100).Infof("Current Subscription Channel : %s", pulledSubBuilder.Definition.Spec.Channel)

			pulledSubBuilder.Definition.Spec.Channel = OperatorUpgradeToChannel
			glog.V(100).Infof("Updating Subscription Channel to upgrade to : %s",
				pulledSubBuilder.Definition.Spec.Channel)

			glog.V(100).Infof(
				"Before Subcsription Channel upgrade the StartingCSV is now '%s'",
				pulledSubBuilder.Object.Spec.StartingCSV)

			By("Update the Subscription builder object with new channel value")
			updatedPulledSubBuilder, err := pulledSubBuilder.Update()

			Expect(err).ToNot(HaveOccurred(), "Error updating pulled subscription '%s' in "+
				"namespace '%s': %v", nvidiagpu.SubscriptionName, nvidiagpu.SubscriptionNamespace, err)

			glog.V(100).Infof("Successfully updated Subscription Channel to upgrade to '%s'",
				updatedPulledSubBuilder.Definition.Spec.Channel)

			glog.V(100).Infof("Sleeping for %s to allow new CSV to be deployed", nvidiagpu.CsvDeploymentSleepInterval)
			time.Sleep(nvidiagpu.CsvDeploymentSleepInterval)

			glog.V(100).Infof("After Subscription Channel upgrade, the StartingCSV is now '%s'",
				updatedPulledSubBuilder.Object.Spec.StartingCSV)

			By("Wait for daemonsets to be redeployed up to 15 minutes and for ClusterPolicy to be ready again")
			glog.V(gpuparams.GpuLogLevel).Infof("Waiting up to 15 mins for ClusterPolicy to be ready again " +
				"after upgrade")
			err = wait.ClusterPolicyReady(inittools.APIClient, nvidiagpu.ClusterPolicyName, 60*time.Second, 15*time.Minute)

			glog.V(gpuparams.GpuLogLevel).Infof("error waiting for ClusterPolicy to be Ready:  %v ", err)
			Expect(err).ToNot(HaveOccurred(), "error waiting for ClusterPolicy to be Ready:  %v ",
				err)

			By("Pull the post-upgrade Ready ClusterPolicy from cluster, with updated fields")
			pulledUpdatedReadyClusterPolicy, err := nvidiagpu.Pull(inittools.APIClient, nvidiagpu.ClusterPolicyName)
			Expect(err).ToNot(HaveOccurred(), "error pulling ClusterPolicy %s from cluster: "+
				" %v ", nvidiagpu.ClusterPolicyName, err)

			By("Capturing Post-Upgrade clusterPolicy ResourceVersion")
			updatedReadyClusterPolicyResourceVersion := pulledUpdatedReadyClusterPolicy.Object.ResourceVersion
			glog.V(100).Infof("Pulled Post-Upgrade Ready ClusterPolicy resourceVersion is '%s'",
				updatedReadyClusterPolicyResourceVersion)

			By("Comparing previous and updated and ready clusterPolicy ResourceVersions")
			glog.V(100).Infof(
				"Previous ClusterPolicy resourceVersion is '%s', updated and Ready clusterPolicy resource "+
					"version is '%s'", updatedClusterPolicyResourceVersion, updatedReadyClusterPolicyResourceVersion)
			Expect(updatedClusterPolicyResourceVersion).To(Not(Equal(updatedReadyClusterPolicyResourceVersion)),
				"ClusterPolicy resourceVersion strings are equal")

			cpReadyAgainJSON, err := json.MarshalIndent(pulledUpdatedReadyClusterPolicy, "", " ")

			Expect(err).ToNot(HaveOccurred(), "Error marshalling the ready ClusterPolicy into json: "+
				" %v", err)

			glog.V(gpuparams.GpuLogLevel).Infof("The ready ClusterPolicy after upgrade has name:  %v",
				pulledUpdatedReadyClusterPolicy.Definition.Name)
			glog.V(gpuparams.GpuLogLevel).Infof("The ready ClusterPolicy just marshalled "+
				"in json: %v", string(cpReadyAgainJSON))

			By("Pull the previously deployed gpu-burn pod object from the cluster")
			currentGpuBurnPodPulled, err := pod.Pull(inittools.APIClient, burn.PodName, burn.Namespace)
			Expect(err).ToNot(HaveOccurred(), "error pulling previously deployed and completed "+
				"gpu-burn pod from namespace '%s' :  %v ", burn.Namespace, err)

			By("Get the gpu-burn pod with label \"app=gpu-burn-app\"")
			currentGpuBurnPodName, err := get.GetFirstPodNameWithLabel(inittools.APIClient, burn.Namespace,
				burn.PodLabel)
			Expect(err).ToNot(HaveOccurred(), "error getting previously deployed gpu-burn pod "+
				"with label 'app=gpu-burn-app' from namespace '%s' :  %v ", burn.Namespace, err)
			glog.V(gpuparams.GpuLogLevel).Infof("gpuPodName is %s ", currentGpuBurnPodName)

			By("Delete the previously deployed gpu-burn-pod")
			glog.V(gpuparams.GpuLogLevel).Infof("Deleting previously deployed and completed gpu-burn pod")

			_, err = currentGpuBurnPodPulled.Delete()
			Expect(err).ToNot(HaveOccurred(), "Error deleting gpu-burn pod")

			By("Re-deploy gpu-burn pod in test-gpu-burn namespace")
			glog.V(gpuparams.GpuLogLevel).Infof("Re-deployed gpu-burn pod image name is: '%s', in "+
				"namespace '%s'", BurnImageName[clusterArchitecture], burn.Namespace)

			By("Check GPU count on GPU nodes and apply --nvidia-ci.max-gpu")
			gpuCount = nvidiagpu.EffectiveGPUCount(WorkerNodeSelector)

			By("Get Cluster Architecture from first GPU enabled worker node")
			glog.V(gpuparams.GpuLogLevel).Infof("Getting cluster architecture from nodes with "+
				"WorkerNodeSelector: %v", WorkerNodeSelector)
			clusterArch, err := get.GetClusterArchitecture(inittools.APIClient, WorkerNodeSelector)
			Expect(err).ToNot(HaveOccurred(), "error getting cluster architecture:  %v ", err)

			glog.V(gpuparams.GpuLogLevel).Infof("cluster architecture for GPU enabled worker node is: %s",
				clusterArch)

			gpuBurnPod2, err := gpuburn.CreateGPUBurnPodWithParam(inittools.APIClient, burn.PodName, burn.Namespace,
				BurnImageName[clusterArch], "gpu", gpuCount, nvidiagpu.BurnPodPostUpgradeCreationTimeout)
			Expect(err).ToNot(HaveOccurred(), "Error re-building gpu burn pod object after "+
				"upgrade: %v", err)

			glog.V(gpuparams.GpuLogLevel).Infof("Re-deploying gpu-burn pod '%s' in namespace '%s'",
				burn.Namespace, burn.Namespace)

			_, err = inittools.APIClient.Pods(burn.Namespace).Create(context.TODO(), gpuBurnPod2,
				metav1.CreateOptions{})
			Expect(err).ToNot(HaveOccurred(), "Error re-deploying gpu-burn '%s' after operator"+
				" upgrade in namespace '%s': %v", burn.Namespace, burn.Namespace, err)

			glog.V(gpuparams.GpuLogLevel).Infof("The re-deployed post upgrade gpuBurnPod has name: %s has "+
				"status: %v ", gpuBurnPod2.Name, gpuBurnPod2.Status)

			By("Get the re-deployed gpu-burn pod with label \"app=gpu-burn-app\"")
			gpuBurnPod2Name, err := get.GetFirstPodNameWithLabel(inittools.APIClient, burn.Namespace, burn.PodLabel)
			Expect(err).ToNot(HaveOccurred(), "error getting re-deployed gpu-burn pod with label "+
				"'app=gpu-burn-app' from namespace '%s' :  %v ", burn.Namespace, err)
			glog.V(gpuparams.GpuLogLevel).Infof("gpuPodName is %s ", gpuBurnPod2Name)

			By("Pull the re-created gpu-burn pod object from the cluster")
			gpuBurnPod2Pulled, err := pod.Pull(inittools.APIClient, gpuBurnPod2.Name, burn.Namespace)
			Expect(err).ToNot(HaveOccurred(), "error pulling re-deployed gpu-burn pod from "+
				"namespace '%s' :  %v ", burn.Namespace, err)

			defer func() {
				defer GinkgoRecover()
				if cleanupAfterTest && !mig.ShouldKeepOperator(labelsToCheck) {
					_, err := gpuBurnPod2Pulled.Delete()
					Expect(err).ToNot(HaveOccurred())
				}
			}()

			By(fmt.Sprintf("Wait for up to %s for re-deployed burn pod to be scheduled onto a GPU node (Phase 1)", nvidiagpu.BurnPodScheduledTimeout))
			err = gpuBurnPod2Pulled.WaitUntilScheduled(nvidiagpu.BurnPodScheduledTimeout)
			Expect(err).ToNot(HaveOccurred(), "re-deployed gpu-burn pod in namespace '%s' was not scheduled "+
				"(no GPU node available after upgrade): %v", burn.Namespace, err)
			glog.V(gpuparams.GpuLogLevel).Infof("re-deployed gpu-burn pod is scheduled onto a GPU node")

			By(fmt.Sprintf("Wait for up to %s for re-deployed burn pod to be in Running or Succeeded phase (Phase 2)", nvidiagpu.RedeployedBurnPodRunningTimeout))
			err = gpuBurnPod2Pulled.WaitUntilRunningOrSucceeded(nvidiagpu.RedeployedBurnPodRunningTimeout)
			Expect(err).ToNot(HaveOccurred(), "re-deployed gpu-burn pod in namespace '%s' did not reach Running or "+
				"Succeeded phase (pod may have failed or image pull may have taken too long): %v", burn.Namespace, err)
			glog.V(gpuparams.GpuLogLevel).Infof("gpu-burn pod now in Running or Succeeded phase")

			By(fmt.Sprintf("Wait for up to %s for re-deployed burn pod to run to completion and be in Succeeded phase/Completed status", nvidiagpu.RedeployedBurnPodSuccessTimeout))
			err = gpuBurnPod2Pulled.WaitUntilInStatus(corev1.PodSucceeded, nvidiagpu.RedeployedBurnPodSuccessTimeout)
			Expect(err).ToNot(HaveOccurred(), "timeout waiting for gpu-burn pod '%s' in "+
				"namespace '%s'to go Succeeded phase/Completed status:  %v ", burn.Namespace, burn.Namespace, err)
			glog.V(gpuparams.GpuLogLevel).Infof("gpu-burn pod now in Succeeded Phase/Completed status")

			By("Get the gpu-burn pod logs")
			glog.V(gpuparams.GpuLogLevel).Infof("Get the re-created gpu-burn pod logs")

			gpuBurnPod2Logs, err := gpuBurnPod2Pulled.GetLog(nvidiagpu.RedeployedBurnLogCollectionPeriod, "gpu-burn-ctr")

			Expect(err).ToNot(HaveOccurred(), "error getting gpu-burn pod '%s' logs "+
				"from gpu burn namespace '%s' :  %v ", burn.Namespace, err)
			glog.V(gpuparams.GpuLogLevel).Infof("Gpu-burn pod '%s' logs:\n%s",
				gpuBurnPod2Pulled.Definition.Name, gpuBurnPod2Logs)

			By("Parse the re-created gpu-burn pod logs and check for successful execution")
			mig.CheckGPUBurnPodLogs(gpuBurnPod2Logs, gpuCount)

		})

		It("Test GPU Workload with single strategy MIG Configuration in mig package", Label("single-mig"), func() {
			// Skip if single-mig label is not in the ginkgo label filter
			if !mig.IsLabelInFilter("single-mig") {
				glog.V(gpuparams.GpuLogLevel).Infof("Skipping test: 'single-mig' label not present in ginkgo label filter")
				Skip("Test skipped: 'single-mig' label not present in ginkgo label filter")
			}
			cleanup := cleanupAfterTest && !mig.ShouldKeepOperator(labelsToCheck)
			mig.TestSingleMIGGPUWorkload(nvidiaGPUConfig, burn, BurnImageName, WorkerNodeSelector, cleanup)
		})

		It("Test GPU workload with mixed strategy MIG Configuration", Label("mixed-mig"), func() {
			// Skip if mixed-mig label is not in the ginkgo label filter
			if !mig.IsLabelInFilter("mixed-mig") {
				glog.V(gpuparams.GpuLogLevel).Infof("Skipping test: 'mixed-mig' label not present in ginkgo label filter")
				Skip("Test skipped: 'mixed-mig' label not present in ginkgo label filter")
			}
			mig.TestMixedMIGGPUWorkload(nvidiaGPUConfig, burn, BurnImageName, WorkerNodeSelector, cleanupAfterTest)
		})

		It("Test GPU workload with timeslicing", Label("time-slicing"), func() {
			// Skip if time-slicing label is not in the ginkgo label filter
			if !mig.IsLabelInFilter("time-slicing") {
				glog.V(gpuparams.GpuLogLevel).Infof("Skipping test: 'time-slicing' label not present in ginkgo label filter")
				Skip("Test skipped: 'time-slicing' label not present in ginkgo label filter")
			}
			cleanup := cleanupAfterTest && !mig.ShouldKeepOperator(labelsToCheck)
			mig.TestGPUWorkloadWithTimeslicing(nvidiaGPUConfig, burn, BurnImageName, WorkerNodeSelector, cleanup)
		})

		// Shares nvidia-ci:gpu with the Deploy DTK It so both run under the same
		// label filter; dcgm-monitoring remains available for standalone selection.
		// Two phases (default collectors, then custom ConfigMap) share this It today
		// and can be split into separate Its later via the exported helpers.
		It("Validate DCGM metrics via OpenShift Monitoring", Label("nvidia-ci:gpu", "dcgm-monitoring"), func() {
			burnTimeSec := mig.ReadBurnTime()
			DeferCleanup(stopDCGMGPUBurn)
			dcgm.RunDefaultThenCustomMetricsPhases(
				dcgmGPUBurnWorkloadStatus, burnTimeSec, startDCGMGPUBurn, stopDCGMGPUBurn)
		})
	})
})

// ensureDCGMGPUBurnNamespace creates the gpu-burn namespace (with monitoring/PSA
// labels) and entrypoint ConfigMap if they are not already present.
func ensureDCGMGPUBurnNamespace() {
	By("Ensure GPU Burn namespace and ConfigMap exist for DCGM metrics test")
	gpuBurnNsBuilder := namespace.NewBuilder(inittools.APIClient, burn.Namespace)
	if !gpuBurnNsBuilder.Exists() {
		createdNs, err := gpuBurnNsBuilder.Create()
		Expect(err).ToNot(HaveOccurred(), "error creating gpu-burn namespace %q: %v", burn.Namespace, err)
		labeledNs := createdNs.WithMultipleLabels(commonNamespaceLabels)
		_, err = labeledNs.Update()
		Expect(err).ToNot(HaveOccurred(), "error labeling gpu-burn namespace %q: %v", burn.Namespace, err)
	}

	_, err := gpuburn.CreateGPUBurnConfigMap(inittools.APIClient, burn.ConfigMapName,
		burn.Namespace, mig.ReadBurnTime())
	Expect(err).ToNot(HaveOccurred(), "error creating gpu-burn ConfigMap: %v", err)
}

// startDCGMGPUBurn creates a gpu-burn pod the same way as the nvidia-ci:gpu path
// and waits until it is Running.
func startDCGMGPUBurn() {
	By("Start gpu-burn for DCGM metrics test")
	ensureDCGMGPUBurnNamespace()
	stopDCGMGPUBurn()

	if clusterArchitecture == UndefinedValue || clusterArchitecture == "" {
		clusterArch, err := get.GetClusterArchitecture(inittools.APIClient, WorkerNodeSelector)
		Expect(err).ToNot(HaveOccurred(), "error getting cluster architecture: %v", err)
		clusterArchitecture = clusterArch
	}
	if gpuCount <= 0 {
		gpuCount = nvidiagpu.EffectiveGPUCount(WorkerNodeSelector)
	}
	Expect(gpuCount).To(BeNumerically(">", 0), "expected at least one GPU for gpu-burn")

	image := BurnImageName[clusterArchitecture]
	Expect(image).ToNot(BeEmpty(), "no gpu-burn image for architecture %q", clusterArchitecture)
	glog.V(gpuparams.GpuLogLevel).Infof(
		"DCGM gpu-burn image=%s namespace=%s gpus=%d duration=%ds",
		image, burn.Namespace, gpuCount, mig.ReadBurnTime())

	gpuBurnPod, err := gpuburn.CreateGPUBurnPodWithParam(inittools.APIClient, burn.PodName, burn.Namespace,
		image, "gpu", gpuCount, nvidiagpu.BurnPodCreationTimeout)
	Expect(err).ToNot(HaveOccurred(), "error building gpu-burn pod: %v", err)

	_, err = inittools.APIClient.Pods(gpuBurnPod.Namespace).Create(context.TODO(), gpuBurnPod, metav1.CreateOptions{})
	Expect(err).ToNot(HaveOccurred(), "error creating gpu-burn pod: %v", err)

	// Use the created pod name (burn.PodName), not a label listing that can pick up a
	// leftover sibling. dcgmGPUBurnWorkloadStatus monitors the same burn.PodName.
	gpuPodName := gpuBurnPod.Name
	Expect(gpuPodName).To(Equal(burn.PodName),
		"created gpu-burn pod name %q must match burn.PodName %q used by status callback",
		gpuPodName, burn.PodName)

	gpuPodPulled, err := pod.Pull(inittools.APIClient, gpuPodName, burn.Namespace)
	Expect(err).ToNot(HaveOccurred(), "error pulling gpu-burn pod: %v", err)

	err = gpuPodPulled.WaitUntilScheduled(nvidiagpu.BurnPodScheduledTimeout)
	Expect(err).ToNot(HaveOccurred(), "gpu-burn pod was not scheduled: %v", err)

	err = gpuPodPulled.WaitUntilRunningOrSucceeded(nvidiagpu.BurnPodRunningTimeout)
	Expect(err).ToNot(HaveOccurred(), "gpu-burn pod did not reach Running/Succeeded: %v", err)

	// DCGM monitoring needs concurrent load; an already-completed pod is not usable.
	gpuPodPulled, err = pod.Pull(inittools.APIClient, gpuPodName, burn.Namespace)
	Expect(err).ToNot(HaveOccurred(), "error re-pulling gpu-burn pod after start: %v", err)
	Expect(gpuPodPulled.Object).ToNot(BeNil(), "gpu-burn pod object is nil after start")
	Expect(gpuPodPulled.Object.Status.Phase).To(Equal(corev1.PodRunning),
		"gpu-burn pod %s is %s after start; need Running for concurrent DCGM load (not already completed)",
		gpuPodName, gpuPodPulled.Object.Status.Phase)
	glog.V(gpuparams.GpuLogLevel).Infof("gpu-burn pod %s is Running", gpuPodName)
}

// dcgmGPUBurnWorkloadStatus reports gpu-burn pod state for DCGM metrics polling.
// Lookup failures and Failed are returned distinctly from normal Succeeded completion.
func dcgmGPUBurnWorkloadStatus() (dcgm.WorkloadStatus, error) {
	existing, err := pod.Pull(inittools.APIClient, burn.PodName, burn.Namespace)
	if err != nil || existing == nil || existing.Object == nil {
		if err != nil {
			return 0, fmt.Errorf("gpu-burn pod lookup failed: %w", err)
		}
		return 0, fmt.Errorf("gpu-burn pod %q not found in namespace %q", burn.PodName, burn.Namespace)
	}
	phase := existing.Object.Status.Phase
	glog.V(gpuparams.Gpu100LogLevel).Infof("gpu-burn pod phase=%s", phase)
	switch phase {
	case corev1.PodRunning:
		return dcgm.WorkloadRunning, nil
	case corev1.PodSucceeded:
		return dcgm.WorkloadCompleted, nil
	case corev1.PodFailed:
		return dcgm.WorkloadFailed, nil
	case corev1.PodPending, corev1.PodUnknown:
		return 0, fmt.Errorf("gpu-burn pod %q in unexpected phase %s", existing.Definition.Name, phase)
	default:
		return 0, fmt.Errorf("gpu-burn pod %q in unexpected phase %s", existing.Definition.Name, phase)
	}
}

// stopDCGMGPUBurn deletes any existing gpu-burn pod used by the DCGM metrics test.
// Confirmed absence is a no-op; lookup API failures fail cleanup so a skipped
// AfterAll (cleanupAfterTest=false) cannot silently leave the workload behind.
func stopDCGMGPUBurn() {
	By("Stop/delete gpu-burn pod for DCGM metrics test")
	existing, err := pod.Pull(inittools.APIClient, burn.PodName, burn.Namespace)
	if err != nil && !isGPUBurnPodMissing(err) {
		Expect(err).ToNot(HaveOccurred(),
			"error looking up gpu-burn pod %q for cleanup: %v", burn.PodName, err)
	}
	if existing == nil {
		named, nameErr := get.GetFirstPodNameWithLabel(inittools.APIClient, burn.Namespace, burn.PodLabel)
		if nameErr != nil {
			if isGPUBurnPodMissing(nameErr) {
				glog.V(gpuparams.GpuLogLevel).Infof("No gpu-burn pod to delete")
				return
			}
			Expect(nameErr).ToNot(HaveOccurred(),
				"error listing gpu-burn pods for cleanup: %v", nameErr)
		}
		if named == "" {
			glog.V(gpuparams.GpuLogLevel).Infof("No gpu-burn pod to delete")
			return
		}
		existing, err = pod.Pull(inittools.APIClient, named, burn.Namespace)
		if err != nil && !isGPUBurnPodMissing(err) {
			Expect(err).ToNot(HaveOccurred(),
				"error looking up gpu-burn pod %q for cleanup: %v", named, err)
		}
		if existing == nil {
			glog.V(gpuparams.GpuLogLevel).Infof("No gpu-burn pod to delete")
			return
		}
	}

	_, err = existing.DeleteAndWait(2 * time.Minute)
	Expect(err).ToNot(HaveOccurred(), "error deleting gpu-burn pod: %v", err)
	glog.V(gpuparams.GpuLogLevel).Infof("Deleted gpu-burn pod %s", existing.Definition.Name)
}

// isGPUBurnPodMissing reports whether err indicates confirmed absence from
// pod.Pull ("doesn't exist") or get.GetFirstPodNameWithLabel ("no pods found").
func isGPUBurnPodMissing(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "doesn't exist") || strings.Contains(msg, "no pods found")
}

// machineSetRetainLabels keep a Deploy-created MachineSet across CleanupAfterAll
// when present in the Ginkgo filter (chained follow-on cases). Excludes suite
// label "gpu" / nvidia-ci:gpu so the plain path still deletes the MachineSet
// once DCGM and other same-suite siblings have finished.
var machineSetRetainLabels = []string{
	"operator-upgrade", "single-mig", "mixed-mig", "time-slicing", "reboot",
}

// cleanupScaledGPUMachineSet deletes the MachineSet created by Deploy when
// cleanupAfterTest is set and no retain/chain label is in the filter.
// Uses AnyLabelInFilter (not ShouldKeepOperator) so an empty/unset TEST_LABELS
// filter still deletes the MachineSet after the suite; only explicit chain
// labels retain it. Registered from BeforeAll via DeferCleanup (CleanupAfterAll)
// so it runs after the final It's DCGM restore on Ginkgo v2.32.1.
func cleanupScaledGPUMachineSet() {
	if scaledGPUMachineSet == nil {
		return
	}
	if mig.AnyLabelInFilter(machineSetRetainLabels...) {
		glog.V(gpuparams.GpuLogLevel).Infof(
			"Retaining GPU MachineSet %s for chained label filter", scaledGPUMachineSet.Definition.Name)
		return
	}
	By(fmt.Sprintf("Deleting GPU MachineSet %s", scaledGPUMachineSet.Definition.Name))
	err := scaledGPUMachineSet.Delete()
	Expect(err).ToNot(HaveOccurred(), "error deleting GPU MachineSet %s: %v",
		scaledGPUMachineSet.Definition.Name, err)
	scaledGPUMachineSet = nil
}

// cleanupOLMResources deletes the GPU Operator OLM resources after the Ordered suite.
func cleanupOLMResources() {
	cleanupCSV()
	cleanupSubscription()
	cleanupOperatorGroup()
	cleanupGPUOperatorNamespace()
}

// cleanupClusterPolicy deletes the ClusterPolicy resource
func cleanupClusterPolicy() {
	By("Deleting ClusterPolicy")
	clusterPolicyBuilder, err := nvidiagpu.Pull(inittools.APIClient, nvidiagpu.ClusterPolicyName)
	if err == nil && clusterPolicyBuilder.Exists() {
		_, err = clusterPolicyBuilder.Delete()
		Expect(err).ToNot(HaveOccurred(), "Error deleting ClusterPolicy: %v", err)
		glog.V(gpuparams.GpuLogLevel).Infof("ClusterPolicy deleted successfully")
	} else {
		glog.V(gpuparams.GpuLogLevel).Infof("ClusterPolicy not found or already deleted")
	}
}

// cleanupCSV deletes the ClusterServiceVersion resources
func cleanupCSV() {
	By("Deleting CSV")
	// Since this is out of defer functions, the CSV need to be listed before deleting gpu-operator CSV.
	csvList, err := olm.ListClusterServiceVersion(inittools.APIClient, nvidiagpu.SubscriptionNamespace)
	Expect(err).ToNot(HaveOccurred(), "Error listing CSV: %v", err)
	for _, csv := range csvList {
		if strings.Contains(csv.Definition.Name, "gpu-operator") {
			err := csv.Delete()
			Expect(err).ToNot(HaveOccurred(), "Error deleting CSV: %v", err)
			glog.V(gpuparams.GpuLogLevel).Infof("CSV %s deleted successfully", csv.Definition.Name)
		}
	}
}

// cleanupSubscription deletes the Subscription resource
func cleanupSubscription() {
	By("Deleting Subscription")
	subBuilder, err := olm.PullSubscription(inittools.APIClient, nvidiagpu.SubscriptionName, nvidiagpu.SubscriptionNamespace)
	if err == nil && subBuilder.Exists() {
		err = subBuilder.Delete()
		Expect(err).ToNot(HaveOccurred(), "Error deleting Subscription: %v", err)
		glog.V(gpuparams.GpuLogLevel).Infof("Subscription deleted successfully")
	} else {
		glog.V(gpuparams.GpuLogLevel).Infof("Subscription not found or already deleted")
	}
}

// cleanupOperatorGroup deletes the OperatorGroup resource
func cleanupOperatorGroup() {
	By("Deleting OperatorGroup")
	ogBuilder, err := olm.PullOperatorGroup(inittools.APIClient, nvidiagpu.OperatorGroupName, nvidiagpu.SubscriptionNamespace)
	if err == nil && ogBuilder.Exists() {
		err = ogBuilder.Delete()
		Expect(err).ToNot(HaveOccurred(), "Error deleting OperatorGroup: %v", err)
		glog.V(gpuparams.GpuLogLevel).Infof("OperatorGroup deleted successfully")
	} else {
		glog.V(gpuparams.GpuLogLevel).Infof("OperatorGroup not found or already deleted")
	}
}

// cleanupGPUOperatorNamespace deletes the GPU Operator namespace
func cleanupGPUOperatorNamespace() {
	By("Deleting GPU Operator Namespace")
	nsBuilder, err := namespace.Pull(inittools.APIClient, nvidiagpu.SubscriptionNamespace)
	if err == nil && nsBuilder.Exists() {
		err = nsBuilder.Delete()
		Expect(err).ToNot(HaveOccurred(), "Error deleting namespace: %v", err)
		glog.V(gpuparams.GpuLogLevel).Infof("Namespace %s deleted successfully", nvidiagpu.SubscriptionNamespace)
	} else {
		glog.V(gpuparams.GpuLogLevel).Infof("Namespace %s not found or already deleted", nvidiagpu.SubscriptionNamespace)
	}
}

// cleanupGPUBurnPod deletes the GPU Burn pod
func cleanupGPUBurnPod() {
	By("Deleting GPU Burn Pod")
	gpuBurnPodName, err := get.GetFirstPodNameWithLabel(inittools.APIClient, burn.Namespace, burn.PodLabel)
	if err == nil {
		glog.V(gpuparams.Gpu10LogLevel).Infof("Found existing gpu-burn pod '%s', deleting it", gpuBurnPodName)
		existingPodBuilder, err := pod.Pull(inittools.APIClient, gpuBurnPodName, burn.Namespace)
		Expect(err).ToNot(HaveOccurred(), "Error pulling gpu-burn pod: %v", err)
		_, err = existingPodBuilder.Delete()
		Expect(err).ToNot(HaveOccurred(), "Error deleting gpu-burn pod: %v", err)
		glog.V(gpuparams.GpuLogLevel).Infof("Successfully deleted gpu-burn pod '%s'", gpuBurnPodName)
	}
}

// cleanupGPUBurnConfigmap deletes the GPU Burn configmap
func cleanupGPUBurnConfigmap() {
	By("Deleting GPU Burn Configmap")
	existingConfigmapBuilder, err := configmap.Pull(inittools.APIClient, burn.ConfigMapName, burn.Namespace)
	if err == nil {
		glog.V(gpuparams.Gpu10LogLevel).Infof("Found existing gpu-burn configmap '%s', deleting it", burn.ConfigMapName)
		err = existingConfigmapBuilder.Delete()
		Expect(err).ToNot(HaveOccurred(), "Error deleting gpu-burn configmap: %v", err)
		glog.V(gpuparams.GpuLogLevel).Infof("Successfully deleted gpu-burn configmap '%s'", burn.ConfigMapName)
	}
}

//nolint:funlen,cyclop
func testPrecompiledBranch(nextBranch string, branchIndex int,
	burn *nvidiagpu.GPUBurnConfig, clusterArchitecture string) error {

	By("Delete ClusterPolicy to force full driver cleanup including host firmware state")

	pulledCP, err := nvidiagpu.Pull(inittools.APIClient, nvidiagpu.ClusterPolicyName)
	if err != nil {
		return fmt.Errorf("failed to pull ClusterPolicy: %w", err)
	}

	cpDefinition := pulledCP.Definition.DeepCopy()

	_, err = pulledCP.Delete()
	if err != nil {
		return fmt.Errorf("failed to delete ClusterPolicy: %w", err)
	}

	glog.V(gpuparams.GpuLogLevel).Infof("ClusterPolicy deleted, waiting for nvidia pods to terminate")

	By("Wait for all nvidia driver pods to terminate")

	terminated := false

	for elapsed := 0; elapsed < 300; elapsed += 10 {
		driverPods, listErr := pod.ListByNamePattern(
			inittools.APIClient, "nvidia-driver-daemonset", nvidiagpu.NvidiaGPUNamespace)
		if listErr == nil && len(driverPods) == 0 {
			terminated = true

			break
		}

		time.Sleep(10 * time.Second)
	}

	if !terminated {
		return fmt.Errorf("driver pods did not terminate after ClusterPolicy deletion")
	}

	glog.V(gpuparams.GpuLogLevel).Infof("All driver pods terminated")

	By("Clean host driver state on GPU worker nodes")

	gpuNodeSelector := fmt.Sprintf("%s=,%s=true",
		inittools.GeneralConfig.WorkerLabel, nvidiagpu.NvidiaGPULabel)

	gpuWorkerNodes, err := nodes.List(inittools.APIClient,
		metav1.ListOptions{LabelSelector: gpuNodeSelector})
	if err != nil {
		return fmt.Errorf("failed to list GPU worker nodes: %w", err)
	}

	for j, gpuNode := range gpuWorkerNodes {
		cleanupPodName := fmt.Sprintf("driver-cleanup-%d-%d", branchIndex, j)
		cleanupPodSpec := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:      cleanupPodName,
				Namespace: nvidiagpu.NvidiaGPUNamespace,
			},
			Spec: corev1.PodSpec{
				HostPID:       true,
				NodeName:      gpuNode.Object.Name,
				RestartPolicy: corev1.RestartPolicyNever,
				Containers: []corev1.Container{
					{
						Name:  "cleanup",
						Image: "registry.access.redhat.com/ubi9/ubi:latest",
						Command: []string{"nsenter", "-t", "1", "-m", "-u", "-i", "-n", "--", "sh", "-c",
							"findmnt -r -o TARGET | grep nvidia/driver | sort -r | " +
								"while read mnt; do umount \"$mnt\" 2>/dev/null || umount -l \"$mnt\" 2>/dev/null; done; " +
								"echo '' > /sys/module/firmware_class/parameters/path; " +
								"rm -rf /run/nvidia/driver; " +
								"echo cleanup-done"},
						SecurityContext: &corev1.SecurityContext{
							Privileged: func() *bool { b := true; return &b }(),
						},
					},
				},
			},
		}

		glog.V(gpuparams.GpuLogLevel).Infof(
			"Creating cleanup pod %s on node %s", cleanupPodName, gpuNode.Object.Name)

		_, err = inittools.APIClient.Pods(nvidiagpu.NvidiaGPUNamespace).Create(
			context.TODO(), cleanupPodSpec, metav1.CreateOptions{})
		if err != nil {
			return fmt.Errorf("failed to create cleanup pod on node %s: %w", gpuNode.Object.Name, err)
		}

		cleanupPodPulled, err := pod.Pull(
			inittools.APIClient, cleanupPodName, nvidiagpu.NvidiaGPUNamespace)
		if err != nil {
			return fmt.Errorf("failed to pull cleanup pod: %w", err)
		}

		err = cleanupPodPulled.WaitUntilInStatus(corev1.PodSucceeded, 2*time.Minute)
		if err != nil {
			return fmt.Errorf("cleanup pod did not succeed on node %s: %w", gpuNode.Object.Name, err)
		}

		cleanupLogs, _ := cleanupPodPulled.GetLog(30*time.Second, "cleanup")
		glog.V(gpuparams.GpuLogLevel).Infof(
			"Cleanup logs for node %s: %s", gpuNode.Object.Name, cleanupLogs)

		_, _ = cleanupPodPulled.Delete()
	}

	glog.V(gpuparams.GpuLogLevel).Infof("Host driver state cleaned on all GPU nodes")

	By(fmt.Sprintf("Recreate ClusterPolicy with driver branch %s", nextBranch))

	cpDefinition.Spec.Driver.Version = nextBranch
	cpDefinition.ResourceVersion = ""
	cpDefinition.UID = ""
	cpDefinition.Generation = 0
	cpDefinition.CreationTimestamp = metav1.Time{}

	newCP := nvidiagpu.NewBuilderFromDefinition(inittools.APIClient, cpDefinition)

	_, err = newCP.Create()
	if err != nil {
		return fmt.Errorf("failed to create ClusterPolicy with driver branch %s: %w", nextBranch, err)
	}

	glog.V(gpuparams.GpuLogLevel).Infof("ClusterPolicy created with driver branch %s", nextBranch)

	By(fmt.Sprintf("Wait for ClusterPolicy to be ready with driver branch %s", nextBranch))

	err = wait.ClusterPolicyReady(inittools.APIClient, nvidiagpu.ClusterPolicyName,
		nvidiagpu.ClusterPolicyReadyCheckInterval, nvidiagpu.ClusterPolicyReadyTimeout)
	if err != nil {
		return fmt.Errorf("ClusterPolicy not ready after switching to branch %s: %w", nextBranch, err)
	}

	By(fmt.Sprintf("Verify ClusterPolicy driver version is %s", nextBranch))

	verifyCP, err := nvidiagpu.Pull(inittools.APIClient, nvidiagpu.ClusterPolicyName)
	if err != nil {
		return fmt.Errorf("failed to pull ClusterPolicy for version verification: %w", err)
	}

	if verifyCP.Definition.Spec.Driver.Version != nextBranch {
		return fmt.Errorf("ClusterPolicy driver version mismatch: expected %s, got %s",
			nextBranch, verifyCP.Definition.Spec.Driver.Version)
	}

	glog.V(gpuparams.GpuLogLevel).Infof("ClusterPolicy ready with verified driver branch %s", nextBranch)

	By(fmt.Sprintf("Delete previous gpu-burn pod before testing branch %s", nextBranch))

	oldPod, _ := pod.Pull(inittools.APIClient, burn.PodName, burn.Namespace)
	if oldPod != nil {
		_, err = oldPod.Delete()
		if err != nil {
			return fmt.Errorf("failed to delete old gpu-burn pod: %w", err)
		}

		err = oldPod.WaitUntilDeleted(2 * time.Minute)
		if err != nil {
			return fmt.Errorf("gpu-burn pod not deleted in time: %w", err)
		}
	}

	By(fmt.Sprintf("Deploy gpu-burn pod for branch %s", nextBranch))

	newGpuBurnPod, err := gpuburn.CreateGPUBurnPodWithParam(inittools.APIClient, burn.PodName, burn.Namespace,
		BurnImageName[clusterArchitecture], "gpu", gpuCount, nvidiagpu.BurnPodCreationTimeout)
	if err != nil {
		return fmt.Errorf("error creating gpu burn pod for branch %s: %w", nextBranch, err)
	}

	_, err = inittools.APIClient.Pods(newGpuBurnPod.Namespace).Create(context.TODO(), newGpuBurnPod,
		metav1.CreateOptions{})
	if err != nil {
		return fmt.Errorf("error creating gpu-burn pod for branch %s: %w", nextBranch, err)
	}

	By(fmt.Sprintf("Wait for gpu-burn pod to complete for branch %s", nextBranch))

	newPodPulled, err := pod.Pull(inittools.APIClient, burn.PodName, burn.Namespace)
	if err != nil {
		return fmt.Errorf("failed to pull gpu-burn pod: %w", err)
	}

	err = newPodPulled.WaitUntilScheduled(nvidiagpu.BurnPodScheduledTimeout)
	if err != nil {
		return fmt.Errorf("gpu-burn pod not scheduled for branch %s: %w", nextBranch, err)
	}

	err = newPodPulled.WaitUntilRunningOrSucceeded(nvidiagpu.BurnPodRunningTimeout)
	if err != nil {
		return fmt.Errorf("gpu-burn pod not running for branch %s: %w", nextBranch, err)
	}

	err = newPodPulled.WaitUntilInStatus(corev1.PodSucceeded, nvidiagpu.BurnPodSuccessTimeout)
	if err != nil {
		return fmt.Errorf("gpu-burn pod not succeeded for branch %s: %w", nextBranch, err)
	}

	By(fmt.Sprintf("Verify gpu-burn logs for branch %s", nextBranch))

	branchLogs, err := newPodPulled.GetLog(nvidiagpu.BurnLogCollectionPeriod, "gpu-burn-ctr")
	if err != nil {
		return fmt.Errorf("failed to get gpu-burn logs for branch %s: %w", nextBranch, err)
	}

	glog.V(gpuparams.GpuLogLevel).Infof("Gpu-burn pod logs for branch %s:\n%s", nextBranch, branchLogs)

	status := mig.CheckGPUBurnPodLogsAndReturnStatus(branchLogs, gpuCount)
	if !status {
		return fmt.Errorf("gpu-burn execution FAILED for driver branch %s", nextBranch)
	}

	return nil
}

// cleanupGPUBurnNamespace deletes the GPU Burn namespace
func cleanupGPUBurnNamespace() {
	By("Deleting GPU Burn Namespace")
	burnNsBuilder, err := namespace.Pull(inittools.APIClient, burn.Namespace)
	if err == nil {
		err = burnNsBuilder.Delete()
		Expect(err).ToNot(HaveOccurred(), "Error deleting burn namespace: %v", err)
		glog.V(gpuparams.GpuLogLevel).Infof("Namespace %s deleted successfully", burn.Namespace)
	}
}

func runGPUBurnOnNode(podName, nodeName, clusterArch string) {
	burnPod, err := gpuburn.CreateGPUBurnPodWithParam(inittools.APIClient,
		podName, burn.Namespace, BurnImageName[clusterArch],
		"gpu", 1, nvidiagpu.BurnPodCreationTimeout)
	Expect(err).ToNot(HaveOccurred(), "error creating gpu-burn pod %s: %v", podName, err)

	burnPod.Spec.NodeSelector = nil
	burnPod.Spec.Affinity = &corev1.Affinity{
		NodeAffinity: &corev1.NodeAffinity{
			RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{
				NodeSelectorTerms: []corev1.NodeSelectorTerm{
					{
						MatchFields: []corev1.NodeSelectorRequirement{
							{
								Key:      "metadata.name",
								Operator: corev1.NodeSelectorOpIn,
								Values:   []string{nodeName},
							},
						},
					},
				},
			},
		},
	}

	_, err = inittools.APIClient.Pods(burn.Namespace).Create(context.TODO(),
		burnPod, metav1.CreateOptions{})
	Expect(err).ToNot(HaveOccurred(), "error deploying gpu-burn pod %s: %v", podName, err)

	defer func() {
		delCtx, delCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer delCancel()

		delErr := inittools.APIClient.Pods(burn.Namespace).Delete(delCtx, podName, metav1.DeleteOptions{})
		if delErr != nil && !k8serrors.IsNotFound(delErr) {
			glog.V(gpuparams.GpuLogLevel).Infof("Failed to delete gpu-burn pod %s: %v", podName, delErr)
		}
	}()

	burnPodPulled, err := pod.Pull(inittools.APIClient, podName, burn.Namespace)
	Expect(err).ToNot(HaveOccurred(), "error pulling gpu-burn pod %s: %v", podName, err)

	err = burnPodPulled.WaitUntilScheduled(nvidiagpu.BurnPodScheduledTimeout)
	Expect(err).ToNot(HaveOccurred(), "gpu-burn pod %s was not scheduled: %v", podName, err)

	err = burnPodPulled.WaitUntilRunningOrSucceeded(nvidiagpu.BurnPodRunningTimeout)
	Expect(err).ToNot(HaveOccurred(), "gpu-burn pod %s did not reach Running: %v", podName, err)

	err = burnPodPulled.WaitUntilInStatus(corev1.PodSucceeded, nvidiagpu.BurnPodSuccessTimeout)
	Expect(err).ToNot(HaveOccurred(), "gpu-burn pod %s did not succeed: %v", podName, err)

	burnLogs, err := burnPodPulled.GetLog(nvidiagpu.BurnLogCollectionPeriod, "gpu-burn-ctr")
	Expect(err).ToNot(HaveOccurred(), "error getting gpu-burn pod %s logs: %v", podName, err)
	glog.V(gpuparams.GpuLogLevel).Infof("gpu-burn %s logs:\n%s", podName, burnLogs)

	mig.CheckGPUBurnPodLogs(burnLogs, 1)
}
