package nvidiagpu

import (
	"context"
	"fmt"
	"strings"
	"time"

	nvidiagpuv1 "github.com/NVIDIA/gpu-operator/api/nvidia/v1"
	nvidiagpuv1alpha1 "github.com/NVIDIA/gpu-operator/api/nvidia/v1alpha1"
	"github.com/golang/glog"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/check"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/deploy"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/gpuparams"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/inittools"
	internalNFD "github.com/rh-ecosystem-edge/nvidia-ci/internal/nfd"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/nvidiagpuconfig"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/testworkloads"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/wait"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/mig"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/namespace"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/nfd"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/nfdcheck"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/nvidiagpu"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/olm"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/operatorconfig"
	corev1 "k8s.io/api/core/v1"
	resourcev1 "k8s.io/api/resource/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
)

const (
	gpuClusterSmiExecTimeout = 1 * time.Minute

	gpuClusterMIGRequiredK8sMajor = 1
	gpuClusterMIGRequiredK8sMinor = 34

	gpuClusterMIGNamespace         = "gpu-cluster-mig-test"
	gpuClusterMIGClaimTemplateName = "gpu-cluster-mig-claim-tpl"
	gpuClusterMIGClaimName         = "gpu-cluster-mig-claim"
	gpuClusterMIGPodName           = "gpu-cluster-mig-pod"
	gpuClusterMIGWorkloadTimeout   = 2 * time.Minute
)

var _ = Describe("GPU Cluster", Ordered, func() {
	gpuClusterConfig := nvidiagpuconfig.NewNvidiaGPUConfig()
	nfdConfig, nfdConfigErr := internalNFD.NewNFDConfig()
	nfdInstance := operatorconfig.NewCustomConfig()

	var installResult *deploy.OLMInstallResult

	BeforeAll(func() {
		if gpuClusterConfig == nil {
			Skip("Failed to load NVIDIA GPU configuration")
		}
		if !gpuClusterConfig.UseGPUCluster {
			Skip("NVIDIAGPU_USE_GPU_CLUSTER is false; using the ClusterPolicy flow")
		}
		if gpuClusterConfig.DeployFromBundle {
			Expect(gpuClusterConfig.BundleImage).ToNot(BeEmpty(),
				"NVIDIAGPU_BUNDLE_IMAGE must be set when NVIDIAGPU_DEPLOY_FROM_BUNDLE=true")
		}
		Expect(nfdConfigErr).ToNot(HaveOccurred(), "Failed to load NFD configuration: %v", nfdConfigErr)

		if nfdConfig.FallbackCatalogSourceIndexImage != "" {
			nfdInstance.CustomCatalogSourceIndexImage = nfdConfig.FallbackCatalogSourceIndexImage
			nfdInstance.CreateCustomCatalogsource = true
			nfdInstance.CustomCatalogSource = nfd.CatalogSourceDefault + "-custom"
		}

		By("Report OpenShift version")
		ocpVersion, err := inittools.GetOpenShiftVersion()
		Expect(err).ToNot(HaveOccurred(), "Failed to get OpenShift version: %v", err)

		DeferCleanup(func() error {
			if nfdInstance.CleanupAfterInstall && gpuClusterConfig.CleanupAfterTest {
				return nfd.Cleanup(inittools.APIClient)
			}
			return nil
		})

		By("Ensure NFD is installed")
		nfd.EnsureNFDIsInstalled(inittools.APIClient, nfdInstance, ocpVersion, gpuparams.GpuLogLevel)
		nfdcheck.CheckNfdInstallation(inittools.APIClient, nfd.OSLabel, nfd.GetAllowedOSLabels(),
			inittools.GeneralConfig.WorkerLabelMap, gpuparams.GpuLogLevel)
	})

	It("Deploy NVIDIA GPU Operator with GPUCluster", Label("gpu-cluster"), func() {
		if !gpuClusterConfig.UseGPUCluster {
			Skip("NVIDIAGPU_USE_GPU_CLUSTER is false; using the ClusterPolicy flow")
		}

		By("Check if at least one worker node is GPU enabled")
		gpuNodeFound, err := check.NodeWithLabel(inittools.APIClient, nvidiagpu.NvidiaGPULabel,
			inittools.GeneralConfig.WorkerLabelMap)
		Expect(err).ToNot(HaveOccurred(), "Failed to check for GPU labeled worker nodes: %v", err)
		if !gpuNodeFound {
			Skip("No GPU labeled worker nodes were found")
		}

		By("Require a clean GPU Operator state")
		ensureCleanGPUClusterState()

		DeferCleanup(func() {
			if gpuClusterConfig.CleanupAfterTest {
				cleanupGPUClusterFlow()
			}
		})

		catalogSource := nvidiagpu.CatalogSourceDefault
		if gpuClusterConfig.CatalogSource != "" {
			catalogSource = gpuClusterConfig.CatalogSource
		}

		channel := gpuClusterConfig.SubscriptionChannel
		if !gpuClusterConfig.DeployFromBundle && channel == "" {
			By("Resolve GPU Operator subscription channel")
			pkgManifest, err := olm.PullPackageManifestByCatalog(inittools.APIClient, nvidiagpu.Package,
				nvidiagpu.CatalogSourceNamespace, catalogSource)
			Expect(err).ToNot(HaveOccurred(), "Failed to pull GPU packagemanifest %q from catalog %q: %v",
				nvidiagpu.Package, catalogSource, err)
			channel = pkgManifest.Object.Status.DefaultChannel
		}

		By("Install GPU Operator")
		installResult, err = deploy.InstallOperator(inittools.APIClient, gpuparams.GpuLogLevel, deploy.OLMInstallConfig{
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
			DeployFromBundle:                gpuClusterConfig.DeployFromBundle,
			BundleImage:                     gpuClusterConfig.BundleImage,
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

		By("Verify the installed GPU Operator serves the GPUCluster CRD")
		gpuClusterCRDServed, err := nvidiagpu.IsGPUClusterCRDServed(inittools.APIClient)
		Expect(err).ToNot(HaveOccurred(), "Failed to check GPUCluster CRD availability: %v", err)
		Expect(gpuClusterCRDServed).To(BeTrue(),
			"The installed GPU Operator does not serve the GPUCluster CRD; GPU Operator 26.7 or newer is required")

		By("Deploy NVIDIADriver")
		nvidiaDriverBuilder := nvidiagpu.NewNVIDIADriverBuilderFromObjectString(inittools.APIClient,
			installResult.AlmExamples)
		Expect(nvidiaDriverBuilder.Definition).ToNot(BeNil())
		createdNVIDIADriverBuilder, err := nvidiaDriverBuilder.Create()
		Expect(err).ToNot(HaveOccurred(), "Failed to create NVIDIADriver: %v", err)
		nvidiaDriverName := createdNVIDIADriverBuilder.Definition.Name

		By("Wait for NVIDIADriver to become ready")
		err = wait.NVIDIADriverReady(inittools.APIClient, nvidiaDriverName,
			nvidiagpu.ClusterPolicyReadyCheckInterval, nvidiagpu.ClusterPolicyReadyTimeout)
		Expect(err).ToNot(HaveOccurred(), "Failed waiting for NVIDIADriver %q to become ready: %v",
			nvidiaDriverName, err)

		By("Deploy GPUCluster")
		gpuClusterBuilder := nvidiagpu.NewGPUClusterBuilderFromObjectString(inittools.APIClient,
			installResult.AlmExamples)
		Expect(gpuClusterBuilder.Definition).ToNot(BeNil())
		_, err = gpuClusterBuilder.Create()
		Expect(err).ToNot(HaveOccurred(), "Failed to create GPUCluster: %v", err)

		By("Wait for GPUCluster to become ready")
		err = gpuClusterBuilder.WaitUntilReady(nvidiagpu.ClusterPolicyReadyCheckInterval,
			nvidiagpu.ClusterPolicyReadyTimeout)
		Expect(err).ToNot(HaveOccurred(), "Failed waiting for GPUCluster to become ready: %v", err)

		By("Verify GPU functionality in driver pods")
		driverPods, err := inittools.APIClient.Pods(nvidiagpu.NvidiaGPUNamespace).List(context.TODO(), metav1.ListOptions{
			LabelSelector: nvidiagpu.DriverComponentLabelSelector,
		})
		Expect(err).ToNot(HaveOccurred(), "Failed to list NVIDIA driver pods: %v", err)
		Expect(driverPods.Items).ToNot(BeEmpty(), "No NVIDIA driver pods found in namespace %s",
			nvidiagpu.NvidiaGPUNamespace)

		for _, driverPod := range driverPods.Items {
			output, err := mig.ExecCmdInPod(inittools.APIClient, driverPod.Name, nvidiagpu.NvidiaGPUNamespace,
				[]string{"nvidia-smi"}, gpuClusterSmiExecTimeout)
			Expect(err).ToNot(HaveOccurred(), "Failed to run nvidia-smi in pod %s: %v", driverPod.Name, err)
			Expect(output).ToNot(BeEmpty(), "nvidia-smi output is empty from pod %s", driverPod.Name)
			glog.V(gpuparams.GpuLogLevel).Infof("nvidia-smi output from pod %s:\n%s", driverPod.Name, output)
		}
	})

	It("Allocate a dynamically-partitioned MIG device with GPUCluster", Label("gpu-cluster-mig"), func() {
		if !gpuClusterConfig.UseGPUCluster {
			Skip("NVIDIAGPU_USE_GPU_CLUSTER is false; using the ClusterPolicy flow")
		}

		By("Require ready NVIDIADriver and GPUCluster resources")
		nvidiaDrivers, err := nvidiagpu.ListNVIDIADrivers(inittools.APIClient)
		Expect(err).ToNot(HaveOccurred(), "Failed to list NVIDIADriver objects: %v", err)
		Expect(nvidiaDrivers).To(HaveLen(1), "Expected exactly one NVIDIADriver after gpu-cluster setup")
		Expect(string(nvidiaDrivers[0].Status.State)).To(Equal("ready"),
			"NVIDIADriver %q is not ready", nvidiaDrivers[0].Name)

		gpuClusterBuilder, err := nvidiagpu.PullGPUCluster(inittools.APIClient, nvidiagpu.GPUClusterName)
		Expect(err).ToNot(HaveOccurred(), "GPUCluster %q is not available; run the gpu-cluster setup first: %v",
			nvidiagpu.GPUClusterName, err)
		Expect(string(gpuClusterBuilder.Object.Status.State)).To(Equal("ready"),
			"GPUCluster %q is not ready", nvidiagpu.GPUClusterName)

		By("Verify the Kubernetes version supports DynamicMIG")
		versionOK, serverVersion, err := check.KubernetesVersionAtLeast(inittools.APIClient,
			gpuClusterMIGRequiredK8sMajor, gpuClusterMIGRequiredK8sMinor)
		Expect(err).ToNot(HaveOccurred(), "Failed to get Kubernetes server version: %v", err)
		if !versionOK {
			Skip(fmt.Sprintf("Kubernetes version %s is older than %d.%d; DynamicMIG requires Partitionable Devices",
				serverVersion, gpuClusterMIGRequiredK8sMajor, gpuClusterMIGRequiredK8sMinor))
		}

		By("Verify at least one MIG-capable GPU node is present")
		err = wait.NodeLabelExists(inittools.APIClient, nvidiagpu.MIGCapableLabel, "true",
			labels.Set(WorkerNodeSelector), nvidiagpu.LabelCheckInterval, nvidiagpu.LabelCheckTimeout)
		if err != nil {
			Skip(fmt.Sprintf("No MIG-capable GPU worker node found: %v", err))
		}

		By("Enable DynamicMIG on GPUCluster")
		_, err = gpuClusterBuilder.WithFeatureGate(nvidiagpu.DynamicMIGFeatureGate, true).Update()
		Expect(err).ToNot(HaveOccurred(), "Failed to enable %q on GPUCluster: %v",
			nvidiagpu.DynamicMIGFeatureGate, err)

		DeferCleanup(func() error {
			By("Disable DynamicMIG on GPUCluster")
			pulledBuilder, err := nvidiagpu.PullGPUCluster(inittools.APIClient, nvidiagpu.GPUClusterName)
			if err != nil {
				return fmt.Errorf("failed to pull GPUCluster during DynamicMIG cleanup: %w", err)
			}
			_, err = pulledBuilder.WithFeatureGate(nvidiagpu.DynamicMIGFeatureGate, false).Update()
			return err
		})

		By("Wait for GPUCluster to become ready after DynamicMIG is enabled")
		err = gpuClusterBuilder.WaitUntilReady(nvidiagpu.ClusterPolicyReadyCheckInterval,
			nvidiagpu.ClusterPolicyReadyTimeout)
		Expect(err).ToNot(HaveOccurred(), "Failed waiting for GPUCluster after enabling DynamicMIG: %v", err)

		By("Verify the mig.nvidia.com DeviceClass is served")
		migDeviceClassServed, err := check.DeviceClassServed(inittools.APIClient, nvidiagpu.MIGDeviceClassName)
		Expect(err).ToNot(HaveOccurred(), "Failed to check %q DeviceClass availability: %v",
			nvidiagpu.MIGDeviceClassName, err)
		if !migDeviceClassServed {
			Skip(fmt.Sprintf("DeviceClass %q is not served", nvidiagpu.MIGDeviceClassName))
		}

		By("Create the DynamicMIG test namespace")
		testNamespace := namespace.NewBuilder(inittools.APIClient, gpuClusterMIGNamespace)
		testNamespace, err = testNamespace.Create()
		Expect(err).ToNot(HaveOccurred(), "Failed to create namespace %q: %v", gpuClusterMIGNamespace, err)
		DeferCleanup(func() error {
			return testNamespace.DeleteAndWait(2 * time.Minute)
		})

		By("Create a ResourceClaimTemplate for a MIG device")
		err = createGPUClusterMIGResourceClaimTemplate(gpuClusterMIGNamespace, gpuClusterMIGClaimTemplateName)
		Expect(err).ToNot(HaveOccurred(), "Failed to create MIG ResourceClaimTemplate: %v", err)

		By("Create VectorAdd with a MIG ResourceClaim")
		rctNamePtr := gpuClusterMIGClaimTemplateName
		resourceClaims := []corev1.PodResourceClaim{
			{
				Name:                      gpuClusterMIGClaimName,
				ResourceClaimTemplateName: &rctNamePtr,
			},
		}
		podResources := corev1.ResourceRequirements{
			Claims: []corev1.ResourceClaim{{Name: gpuClusterMIGClaimName}},
		}
		vectorAdd := testworkloads.NewVectorAdd(gpuClusterMIGPodName).
			WithResources(podResources).
			WithResourceClaims(resourceClaims)
		workloadBuilder := testworkloads.NewBuilder(inittools.APIClient, gpuClusterMIGNamespace, vectorAdd).Create()
		Expect(workloadBuilder.Error()).ToNot(HaveOccurred(), "Failed to create VectorAdd pod: %v", workloadBuilder.Error())

		By("Wait for VectorAdd to succeed")
		workloadBuilder.WaitUntilSuccess(gpuClusterMIGWorkloadTimeout)
		Expect(workloadBuilder.Error()).ToNot(HaveOccurred(), "VectorAdd did not succeed: %v", workloadBuilder.Error())
	})
})

func ensureCleanGPUClusterState() {
	clusterPolicies := &nvidiagpuv1.ClusterPolicyList{}
	err := inittools.APIClient.List(context.TODO(), clusterPolicies)
	if err != nil && !missingKind(err) {
		Expect(err).ToNot(HaveOccurred(), "Failed to list ClusterPolicy objects: %v", err)
	}
	if err == nil {
		Expect(clusterPolicies.Items).To(BeEmpty(), "ClusterPolicy objects already exist")
	}

	gpuClusters := &nvidiagpuv1alpha1.GPUClusterList{}
	err = inittools.APIClient.List(context.TODO(), gpuClusters)
	if err != nil && !missingKind(err) {
		Expect(err).ToNot(HaveOccurred(), "Failed to list GPUCluster objects: %v", err)
	}
	if err == nil {
		Expect(gpuClusters.Items).To(BeEmpty(), "GPUCluster objects already exist")
	}

	nvidiaDrivers, err := nvidiagpu.ListNVIDIADrivers(inittools.APIClient)
	if err != nil && !missingKind(err) {
		Expect(err).ToNot(HaveOccurred(), "Failed to list NVIDIADriver objects: %v", err)
	}
	if err == nil {
		Expect(nvidiaDrivers).To(BeEmpty(), "NVIDIADriver objects already exist")
	}

	nsBuilder := namespace.NewBuilder(inittools.APIClient, nvidiagpu.NvidiaGPUNamespace)
	Expect(nsBuilder.Exists()).To(BeFalse(), "GPU Operator namespace %q already exists", nvidiagpu.NvidiaGPUNamespace)

	csvBuilders, err := olm.ListClusterServiceVersionInAllNamespaces(inittools.APIClient)
	Expect(err).ToNot(HaveOccurred(), "Failed to list ClusterServiceVersions: %v", err)
	var gpuOperatorCSVs []string
	for _, csvBuilder := range csvBuilders {
		if strings.Contains(csvBuilder.Definition.Name, nvidiagpu.Package) {
			gpuOperatorCSVs = append(gpuOperatorCSVs, csvBuilder.Definition.Name)
		}
	}
	Expect(gpuOperatorCSVs).To(BeEmpty(), "GPU Operator ClusterServiceVersions already exist: %v", gpuOperatorCSVs)
}

func cleanupGPUClusterFlow() {
	const deleteTimeout = 3 * time.Minute

	By("Delete GPUCluster")
	gpuCluster := &nvidiagpuv1alpha1.GPUCluster{}
	err := inittools.APIClient.Get(context.TODO(),
		types.NamespacedName{Name: nvidiagpu.GPUClusterName}, gpuCluster)
	if err != nil && !missingKind(err) {
		Expect(err).ToNot(HaveOccurred(), "Failed to get GPUCluster %q during cleanup: %v",
			nvidiagpu.GPUClusterName, err)
	}
	if err == nil {
		gpuClusterBuilder, err := nvidiagpu.PullGPUCluster(inittools.APIClient, nvidiagpu.GPUClusterName)
		Expect(err).ToNot(HaveOccurred(), "Failed to pull GPUCluster %q during cleanup: %v",
			nvidiagpu.GPUClusterName, err)
		Expect(gpuClusterBuilder.DeleteAndWait(deleteTimeout)).To(Succeed(),
			"Failed to delete GPUCluster %q", nvidiagpu.GPUClusterName)
	}

	By("Delete NVIDIADriver")
	nvidiaDrivers, err := nvidiagpu.ListNVIDIADrivers(inittools.APIClient)
	if err != nil && !missingKind(err) {
		Expect(err).ToNot(HaveOccurred(), "Failed to list NVIDIADriver objects during cleanup: %v", err)
	}
	for _, nvidiaDriver := range nvidiaDrivers {
		nvidiaDriverBuilder, err := nvidiagpu.PullNVIDIADriver(inittools.APIClient, nvidiaDriver.Name)
		if err != nil {
			continue
		}
		Expect(nvidiaDriverBuilder.DeleteAndWait(deleteTimeout)).To(Succeed(),
			"Failed to delete NVIDIADriver %q", nvidiaDriver.Name)
	}
	cleanupCSV()
	cleanupSubscription()
	cleanupOperatorGroup()
	cleanupGPUOperatorNamespace()
}

func createGPUClusterMIGResourceClaimTemplate(namespaceName, name string) error {
	rct := &resourcev1.ResourceClaimTemplate{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespaceName,
		},
		Spec: resourcev1.ResourceClaimTemplateSpec{
			Spec: resourcev1.ResourceClaimSpec{
				Devices: resourcev1.DeviceClaim{
					Requests: []resourcev1.DeviceRequest{
						{
							Name: "mig",
							Exactly: &resourcev1.ExactDeviceRequest{
								DeviceClassName: nvidiagpu.MIGDeviceClassName,
							},
						},
					},
				},
			},
		},
	}

	_, err := inittools.APIClient.K8sClient.ResourceV1().
		ResourceClaimTemplates(namespaceName).
		Create(context.TODO(), rct, metav1.CreateOptions{})

	return err
}

func missingKind(err error) bool {
	return apierrors.IsNotFound(err) || meta.IsNoMatchError(err)
}
