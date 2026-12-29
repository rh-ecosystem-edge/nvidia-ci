package nvidiagpu

import (
	"context"
	"errors"
	"fmt"
	"time"

	nvidiagpuv1 "github.com/NVIDIA/gpu-operator/api/nvidia/v1"
	nvidiagpuv1alpha1 "github.com/NVIDIA/gpu-operator/api/nvidia/v1alpha1"
	"github.com/golang/glog"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/check"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/deploy"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/dra"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/gpuparams"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/inittools"
	internalNFD "github.com/rh-ecosystem-edge/nvidia-ci/internal/nfd"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/testworkloads"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/wait"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/namespace"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/nfd"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/nvidiagpu"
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
	gpuClusterMIGRequiredK8sMajor = 1
	gpuClusterMIGRequiredK8sMinor = 34

	gpuClusterGPUNamespace         = "gpu-cluster-gpu-test"
	gpuClusterGPUClaimTemplateName = "gpu-cluster-gpu-claim-tpl"
	gpuClusterGPUClaimName         = "gpu-cluster-gpu-claim"
	gpuClusterGPUPodName           = "gpu-cluster-gpu-vectoradd"
	gpuClusterGPUWorkloadTimeout   = 2 * time.Minute

	gpuClusterMIGNamespace         = "gpu-cluster-mig-test"
	gpuClusterMIGClaimTemplateName = "gpu-cluster-mig-claim-tpl"
	gpuClusterMIGClaimName         = "gpu-cluster-mig-claim"
	gpuClusterMIGPodName           = "gpu-cluster-mig-pod"
	gpuClusterMIGWorkloadTimeout   = 2 * time.Minute
)

var _ = Describe("GPU Cluster", Ordered, func() {
	nfdConfig, nfdConfigErr := internalNFD.NewNFDConfig()
	nfdInstance := operatorconfig.NewCustomConfig()

	var installResult *deploy.OLMInstallResult
	gpuClusterStateOwned := false
	operatorPreinstalled := false

	BeforeAll(func() {
		if nvidiaGPUConfig == nil {
			Skip("Failed to load NVIDIA GPU configuration")
		}
		if !nvidiaGPUConfig.UseGPUCluster {
			Skip("NVIDIAGPU_USE_GPU_CLUSTER is false; using the ClusterPolicy flow")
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
			if nfdInstance.CleanupAfterInstall && nvidiaGPUConfig.CleanupAfterTest {
				return nfd.Cleanup(inittools.APIClient)
			}
			return nil
		})

		DeferCleanup(func() error {
			if nvidiaGPUConfig.CleanupAfterTest && gpuClusterStateOwned {
				return cleanupGPUClusterFlow(!operatorPreinstalled)
			}
			return nil
		})

		By("Ensure NFD is installed")
		nfd.EnsureNFDIsInstalled(inittools.APIClient, nfdInstance, ocpVersion, gpuparams.GpuLogLevel)
		verifyNFDOperatorInstallation()
		verifyNVIDIAPCIDevice()
	})

	It("Deploy NVIDIA GPU Operator with GPUCluster", Label("nvidia-ci:gpu", "gpu-cluster"), func() {
		operatorPreinstalled = gpuOperatorInstalled()

		By("Require an unconfigured GPUCluster state")
		ensureNoGPUClusterConfiguration()
		gpuClusterStateOwned = true

		By("Install or reuse the GPU Operator")
		installResult = installGPUOperator(nvidiaGPUConfig, operatorPreinstalled)

		By("Verify the installed GPU Operator serves the GPUCluster CRD")
		gpuClusterCRDServed, err := nvidiagpu.IsGPUClusterCRDServed(inittools.APIClient)
		Expect(err).ToNot(HaveOccurred(), "Failed to check GPUCluster CRD availability: %v", err)
		Expect(gpuClusterCRDServed).To(BeTrue(),
			"The installed GPU Operator does not serve the GPUCluster CRD; GPU Operator 26.7 or newer is required")

		By("Deploy NVIDIADriver")
		nvidiaDriverBuilder := nvidiagpu.NewNVIDIADriverBuilderFromObjectString(inittools.APIClient,
			installResult.AlmExamples)
		Expect(nvidiaDriverBuilder.Definition).ToNot(BeNil())
		_, err = nvidiaDriverBuilder.Create()
		Expect(err).ToNot(HaveOccurred(), "Failed to create NVIDIADriver: %v", err)

		By("Wait for NVIDIADriver to become ready")
		_ = requireReadyNVIDIADriver()

		By("Deploy GPUCluster")
		gpuClusterBuilder := nvidiagpu.NewGPUClusterBuilderFromObjectString(inittools.APIClient,
			installResult.AlmExamples)
		Expect(gpuClusterBuilder.Definition).ToNot(BeNil())
		_, err = gpuClusterBuilder.Create()
		Expect(err).ToNot(HaveOccurred(), "Failed to create GPUCluster: %v", err)

		By("Wait for GPUCluster to become ready")
		_ = requireReadyGPUCluster()

		By("Verify the whole-GPU DRA DeviceClass is served")
		Eventually(func() (bool, error) {
			return check.DeviceClassServed(inittools.APIClient, dra.GPUDriverName)
		}, nvidiagpu.ClusterPolicyReadyTimeout, nvidiagpu.ClusterPolicyReadyCheckInterval).Should(BeTrue(),
			"%q DeviceClass is not served", dra.GPUDriverName)

		By("Allocate a whole GPU through DRA")
		testNamespace := namespace.NewBuilder(inittools.APIClient, gpuClusterGPUNamespace)
		testNamespace, err = testNamespace.Create()
		Expect(err).ToNot(HaveOccurred(), "Failed to create namespace %q: %v", gpuClusterGPUNamespace, err)
		DeferCleanup(func() error {
			return testNamespace.DeleteAndWait(2 * time.Minute)
		})

		err = createGPUClusterResourceClaimTemplate(gpuClusterGPUNamespace, gpuClusterGPUClaimTemplateName,
			"gpu", dra.GPUDriverName)
		Expect(err).ToNot(HaveOccurred(), "Failed to create whole-GPU ResourceClaimTemplate: %v", err)

		rctNamePtr := gpuClusterGPUClaimTemplateName
		resourceClaims := []corev1.PodResourceClaim{
			{
				Name:                      gpuClusterGPUClaimName,
				ResourceClaimTemplateName: &rctNamePtr,
			},
		}
		podResources := corev1.ResourceRequirements{
			Claims: []corev1.ResourceClaim{{Name: gpuClusterGPUClaimName}},
		}
		vectorAdd := testworkloads.NewVectorAdd(gpuClusterGPUPodName).
			WithResources(podResources).
			WithResourceClaims(resourceClaims)
		workloadBuilder := testworkloads.NewBuilder(inittools.APIClient, gpuClusterGPUNamespace, vectorAdd).Create()
		Expect(workloadBuilder.Error()).ToNot(HaveOccurred(), "Failed to create whole-GPU VectorAdd pod: %v",
			workloadBuilder.Error())

		workloadBuilder.WaitUntilSuccess(gpuClusterGPUWorkloadTimeout)
		Expect(workloadBuilder.Error()).ToNot(HaveOccurred(), "Whole-GPU VectorAdd did not succeed: %v",
			workloadBuilder.Error())
	})

	It("Allocate a dynamically-partitioned MIG device with GPUCluster", Label("gpu-cluster-mig"), func() {
		By("Require ready NVIDIADriver and GPUCluster resources")
		_ = requireReadyNVIDIADriver()
		gpuClusterBuilder := requireReadyGPUCluster()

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
		requireReadyGPUCluster()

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
		err = createGPUClusterResourceClaimTemplate(gpuClusterMIGNamespace, gpuClusterMIGClaimTemplateName,
			"mig", nvidiagpu.MIGDeviceClassName)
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

func ensureNoGPUClusterConfiguration() {
	GinkgoHelper()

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
}

// requireReadyNVIDIADriver requires exactly one NVIDIADriver, waits for it to become ready,
// and asserts the observed ready state.
func requireReadyNVIDIADriver() nvidiagpuv1alpha1.NVIDIADriver {
	GinkgoHelper()

	nvidiaDrivers, err := nvidiagpu.ListNVIDIADrivers(inittools.APIClient)
	Expect(err).ToNot(HaveOccurred(), "Failed to list NVIDIADriver objects: %v", err)
	Expect(nvidiaDrivers).To(HaveLen(1), "Expected exactly one NVIDIADriver after gpu-cluster setup")

	nvidiaDriver := nvidiaDrivers[0]
	err = wait.NVIDIADriverReady(inittools.APIClient, nvidiaDriver.Name,
		nvidiagpu.ClusterPolicyReadyCheckInterval, nvidiagpu.ClusterPolicyReadyTimeout)
	Expect(err).ToNot(HaveOccurred(), "Failed waiting for NVIDIADriver %q to become ready: %v",
		nvidiaDriver.Name, err)

	nvidiaDriverBuilder, err := nvidiagpu.PullNVIDIADriver(inittools.APIClient, nvidiaDriver.Name)
	Expect(err).ToNot(HaveOccurred(), "Failed to pull ready NVIDIADriver %q: %v", nvidiaDriver.Name, err)
	Expect(nvidiaDriverBuilder.Object.Status.State).To(Equal(nvidiagpuv1alpha1.Ready),
		"NVIDIADriver %q is not ready", nvidiaDriver.Name)

	return *nvidiaDriverBuilder.Object
}

// requireReadyGPUCluster waits for the GPUCluster singleton to become ready and asserts the
// observed ready state.
func requireReadyGPUCluster() *nvidiagpu.GPUClusterBuilder {
	GinkgoHelper()

	gpuClusterBuilder, err := nvidiagpu.PullGPUCluster(inittools.APIClient, nvidiagpu.GPUClusterName)
	Expect(err).ToNot(HaveOccurred(), "GPUCluster %q is not available; run the gpu-cluster setup first: %v",
		nvidiagpu.GPUClusterName, err)

	err = gpuClusterBuilder.WaitUntilReady(nvidiagpu.ClusterPolicyReadyCheckInterval,
		nvidiagpu.ClusterPolicyReadyTimeout)
	Expect(err).ToNot(HaveOccurred(), "Failed waiting for GPUCluster %q to become ready: %v",
		nvidiagpu.GPUClusterName, err)
	Expect(gpuClusterBuilder.Object.Status.State).To(Equal(nvidiagpuv1alpha1.Ready),
		"GPUCluster %q is not ready", nvidiagpu.GPUClusterName)

	return gpuClusterBuilder
}

// cleanupGPUClusterFlow removes CRs created by this run. It removes the operator only when this
// run installed it; a pre-installed operator is borrowed and remains in place. OLM teardown is
// reached only after CR cleanup succeeds so the operator can clear CR finalizers.
func cleanupGPUClusterFlow(operatorOwned bool) error {
	if err := cleanupGPUClusterResources(); err != nil {
		return fmt.Errorf("failed to clean up GPUCluster resources: %w", err)
	}

	if !operatorOwned {
		glog.V(gpuparams.GpuLogLevel).Info("GPU Operator was pre-installed; skipping operator cleanup")
		return nil
	}

	return cleanupOLMResources()
}

// cleanupGPUClusterResources attempts deletion of both required CRs and joins their errors.
func cleanupGPUClusterResources() error {
	const deleteTimeout = 3 * time.Minute
	var errs []error

	By("Delete GPUCluster")
	gpuCluster := &nvidiagpuv1alpha1.GPUCluster{}
	err := inittools.APIClient.Get(context.TODO(),
		types.NamespacedName{Name: nvidiagpu.GPUClusterName}, gpuCluster)
	if err != nil && !missingKind(err) {
		errs = append(errs, fmt.Errorf("failed to get GPUCluster %q during cleanup: %w",
			nvidiagpu.GPUClusterName, err))
	}
	if err == nil {
		gpuClusterBuilder, pullErr := nvidiagpu.PullGPUCluster(inittools.APIClient, nvidiagpu.GPUClusterName)
		if pullErr != nil {
			errs = append(errs, fmt.Errorf("failed to pull GPUCluster %q during cleanup: %w",
				nvidiagpu.GPUClusterName, pullErr))
		} else if deleteErr := gpuClusterBuilder.DeleteAndWait(deleteTimeout); deleteErr != nil {
			errs = append(errs, fmt.Errorf("failed to delete GPUCluster %q: %w",
				nvidiagpu.GPUClusterName, deleteErr))
		}
	}

	By("Delete NVIDIADriver")
	nvidiaDrivers, err := nvidiagpu.ListNVIDIADrivers(inittools.APIClient)
	if err != nil && !missingKind(err) {
		errs = append(errs, fmt.Errorf("failed to list NVIDIADriver objects during cleanup: %w", err))
	}
	if err == nil {
		for _, nvidiaDriver := range nvidiaDrivers {
			nvidiaDriverBuilder, pullErr := nvidiagpu.PullNVIDIADriver(inittools.APIClient, nvidiaDriver.Name)
			if apierrors.IsNotFound(pullErr) {
				continue
			}
			if pullErr != nil {
				errs = append(errs, fmt.Errorf("failed to pull NVIDIADriver %q during cleanup: %w",
					nvidiaDriver.Name, pullErr))
				continue
			}
			if deleteErr := nvidiaDriverBuilder.DeleteAndWait(deleteTimeout); deleteErr != nil {
				errs = append(errs, fmt.Errorf("failed to delete NVIDIADriver %q: %w",
					nvidiaDriver.Name, deleteErr))
			}
		}
	}

	return errors.Join(errs...)
}

func createGPUClusterResourceClaimTemplate(namespaceName, name, requestName, deviceClassName string) error {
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
							Name: requestName,
							Exactly: &resourcev1.ExactDeviceRequest{
								DeviceClassName: deviceClassName,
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
