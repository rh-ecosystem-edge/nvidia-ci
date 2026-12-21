package nvidiagpu

import (
	"context"
	"errors"
	"fmt"
	"time"

	nvidiagpuv1alpha1 "github.com/NVIDIA/gpu-operator/api/nvidia/v1alpha1"
	"github.com/golang/glog"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/clients"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/msg"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/olm"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sjson "k8s.io/apimachinery/pkg/util/json"
	apiwait "k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/discovery"
	goclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// IsGPUClusterCRDServed returns true if the GPUCluster CRD is being served by the API server.
// This is used to distinguish GPU Operator versions >= 26.7.0 (which introduce GPUCluster)
// from older versions where the "nvidia.com/v1alpha1" group only serves NVIDIADriver.
func IsGPUClusterCRDServed(apiClient *clients.Settings) (bool, error) {
	discoveryClient, err := discovery.NewDiscoveryClientForConfig(apiClient.Config)
	if err != nil {
		return false, fmt.Errorf("failed to create discovery client: %w", err)
	}

	groupVersion := fmt.Sprintf("%s/%s", GPUClusterAPIGroup, GPUClusterAPIVersion)

	resourceList, err := discoveryClient.ServerResourcesForGroupVersion(groupVersion)
	if err != nil {
		glog.V(100).Infof("API group/version %s not found: %s", groupVersion, err.Error())

		return false, nil
	}

	for _, resource := range resourceList.APIResources {
		if resource.Name == GPUClusterResource {
			return true, nil
		}
	}

	return false, nil
}

// GPUClusterBuilder provides a struct for the (singleton) GPUCluster object from the cluster
// and a GPUCluster definition. GPUCluster is one of the two CRs (alongside NVIDIADriver)
// introduced by GPU Operator 26.7.0 as part of its native/DRA-based software-enablement
// stack, replacing ClusterPolicy's driver/DRA-driver management for that mode.
type GPUClusterBuilder struct {
	// Definition used to create the object with the minimum set of required elements.
	Definition *nvidiagpuv1alpha1.GPUCluster
	// Object is the created object on the cluster.
	Object *nvidiagpuv1alpha1.GPUCluster
	// apiClient is used to interact with the cluster.
	apiClient *clients.Settings
	// errorMsg is processed before the object is created.
	errorMsg string
}

// NewGPUClusterBuilderFromObjectString creates a minimal GPUClusterBuilder object from the
// GPUCluster sample found in the GPU Operator CSV's alm-examples. The object's name is forced
// to GPUClusterName, since GPUCluster is a singleton and upstream enforces
// metadata.name == "gpu-cluster" via CRD validation.
func NewGPUClusterBuilderFromObjectString(apiClient *clients.Settings, almExample string) *GPUClusterBuilder {
	glog.V(100).Infof("Initializing new GPUClusterBuilder structure from almExample string")

	var gpuCluster nvidiagpuv1alpha1.GPUCluster

	gpuClusterExample, err := olm.GetALMExampleByKind(almExample, nvidiagpuv1alpha1.GPUClusterCRDName)
	if err != nil {
		return newGPUClusterBuilder(apiClient, &gpuCluster, err)
	}

	if err := k8sjson.Unmarshal(gpuClusterExample, &gpuCluster); err != nil {
		return newGPUClusterBuilder(apiClient, &gpuCluster, fmt.Errorf("failed to unmarshal GPUCluster alm-example: %w", err))
	}

	gpuCluster.Name = GPUClusterName
	gpuCluster.Namespace = ""

	return newGPUClusterBuilder(apiClient, &gpuCluster, nil)
}

func newGPUClusterBuilder(
	apiClient *clients.Settings, gpuCluster *nvidiagpuv1alpha1.GPUCluster, err error) *GPUClusterBuilder {
	builder := &GPUClusterBuilder{
		apiClient:  apiClient,
		Definition: gpuCluster,
	}

	if err != nil {
		glog.V(100).Infof("Error initializing GPUCluster from alm-examples: %s", err.Error())

		builder.errorMsg = fmt.Sprintf("Error initializing GPUCluster from alm-examples: %s", err.Error())
	}

	if builder.Definition == nil {
		glog.V(100).Infof("The GPUCluster object definition is nil")

		builder.errorMsg = "GPUCluster 'Object.Definition' is nil"
	}

	return builder
}

// Get returns the GPUCluster object if found.
func (builder *GPUClusterBuilder) Get() (*nvidiagpuv1alpha1.GPUCluster, error) {
	if valid, err := builder.validate(); !valid {
		return nil, err
	}

	glog.V(100).Infof("Collecting GPUCluster object %s", builder.Definition.Name)

	gpuCluster := &nvidiagpuv1alpha1.GPUCluster{}
	err := builder.apiClient.Get(context.TODO(), goclient.ObjectKey{Name: builder.Definition.Name}, gpuCluster)
	if err != nil {
		glog.V(100).Infof("GPUCluster object %s doesn't exist", builder.Definition.GetName())

		return nil, err
	}

	return gpuCluster, nil
}

// PullGPUCluster loads an existing GPUCluster into a GPUClusterBuilder struct.
func PullGPUCluster(apiClient *clients.Settings, name string) (*GPUClusterBuilder, error) {
	glog.V(100).Infof("Pulling existing GPUCluster name: %s", name)

	if name == "" {
		return nil, fmt.Errorf("GPUCluster 'name' cannot be empty")
	}

	builder := &GPUClusterBuilder{
		apiClient: apiClient,
		Definition: &nvidiagpuv1alpha1.GPUCluster{
			ObjectMeta: metav1.ObjectMeta{Name: name},
		},
	}

	if !builder.Exists() {
		return nil, fmt.Errorf("GPUCluster object %s doesn't exist", name)
	}

	builder.Definition = builder.Object

	return builder, nil
}

// Exists checks whether the given GPUCluster exists.
func (builder *GPUClusterBuilder) Exists() bool {
	if valid, _ := builder.validate(); !valid {
		return false
	}

	glog.V(100).Infof("Checking if GPUCluster %s exists", builder.Definition.GetName())

	var err error
	builder.Object, err = builder.Get()

	if err != nil {
		glog.V(100).Infof("Failed to collect GPUCluster object due to %s", err.Error())
	}

	return err == nil
}

// Delete removes a GPUCluster.
func (builder *GPUClusterBuilder) Delete() (*GPUClusterBuilder, error) {
	if valid, err := builder.validate(); !valid {
		return builder, err
	}

	glog.V(100).Infof("Deleting GPUCluster %s", builder.Definition.GetName())

	if !builder.Exists() {
		return builder, nil
	}

	err := builder.apiClient.Delete(context.TODO(), builder.Object)
	if err != nil && !k8serrors.IsNotFound(err) {
		return builder, fmt.Errorf("cannot delete GPUCluster: %w", err)
	}

	builder.Object = nil

	return builder, nil
}

// WaitUntilReady polls until the GPUCluster reaches the ready state.
func (builder *GPUClusterBuilder) WaitUntilReady(pollInterval, timeout time.Duration) error {
	if valid, err := builder.validate(); !valid {
		return err
	}

	return apiwait.PollUntilContextTimeout(
		context.TODO(), pollInterval, timeout, true, func(ctx context.Context) (bool, error) {
			gpuCluster, err := builder.Get()
			if err != nil {
				glog.V(100).Infof("GPUCluster pull from cluster error: %s\n", err)

				return false, err
			}

			builder.Object = gpuCluster

			if gpuCluster.Status.State == nvidiagpuv1alpha1.Ready {
				glog.V(100).Infof("GPUCluster %s is now in %s state",
					gpuCluster.Name, gpuCluster.Status.State)

				return true, nil
			}

			glog.V(100).Infof("GPUCluster %s is currently in %s state",
				gpuCluster.Name, gpuCluster.Status.State)

			return false, nil
		})
}

// DeleteAndWait removes a GPUCluster and waits for it to be fully gone (i.e. for the
// "gpucluster.nvidia.com/dra-resourceclaim" finalizer it carries to be cleared) before
// returning. This matters because that finalizer is processed by the GPU Operator's own
// controller: callers that tear down the operator's namespace/Subscription/CSV right after
// issuing the delete (without waiting) risk killing that controller before it clears the
// finalizer, permanently orphaning the object and leaving the namespace stuck Terminating.
func (builder *GPUClusterBuilder) DeleteAndWait(timeout time.Duration) error {
	if valid, err := builder.validate(); !valid {
		return err
	}

	glog.V(100).Infof("Deleting GPUCluster %s and waiting for the removal to complete", builder.Definition.GetName())

	if _, err := builder.Delete(); err != nil {
		return err
	}

	return apiwait.PollUntilContextTimeout(
		context.TODO(), 2*time.Second, timeout, true, func(ctx context.Context) (bool, error) {
			_, err := builder.Get()
			if err == nil {
				// Object still exists (e.g. a finalizer is still pending); keep polling.
				return false, nil
			}

			if k8serrors.IsNotFound(err) {
				return true, nil
			}

			// Any other error (transient API failure, RBAC, etc.) must not be mistaken for
			// successful deletion; propagate it so the caller can see the real problem
			// instead of proceeding as if the finalizer had already cleared.
			return false, err
		})
}

// Create makes a GPUCluster in the cluster and stores the created object in the struct.
func (builder *GPUClusterBuilder) Create() (*GPUClusterBuilder, error) {
	if valid, err := builder.validate(); !valid {
		return builder, err
	}

	glog.V(100).Infof("Creating the GPUCluster %s", builder.Definition.GetName())

	if builder.Exists() {
		return builder, nil
	}

	err := builder.apiClient.Create(context.TODO(), builder.Definition)
	if err == nil {
		builder.Object = builder.Definition
	}

	return builder, err
}

// Update applies builder.Definition to the cluster via a full Update call (not a patch),
// and stores the updated object in the struct. Callers that mutate an existing GPUCluster
// (e.g. via WithFeatureGate) must first Pull/Get it so that Definition carries the current
// resourceVersion, or the API server will reject the update as a conflict.
func (builder *GPUClusterBuilder) Update() (*GPUClusterBuilder, error) {
	if valid, err := builder.validate(); !valid {
		return builder, err
	}

	glog.V(100).Infof("Updating the GPUCluster %s", builder.Definition.GetName())

	if err := builder.apiClient.Update(context.TODO(), builder.Definition); err != nil {
		return builder, fmt.Errorf("cannot update GPUCluster: %w", err)
	}

	builder.Object = builder.Definition

	return builder, nil
}

// WithFeatureGate sets spec.draDriver.featureGates.<name> = enabled on the GPUCluster
// definition. It must be called before Create(), or on a builder that was just
// Pull-ed/Get-ed (so Definition carries the current resourceVersion) before Update().
// This is the native-DRA equivalent of the deprecated Helm chart's
// "--set featureGates.<name>=true": GPUClusterSpec.DRADriver.FeatureGates is a generic
// map[string]bool rendered as the FEATURE_GATES environment variable on the DRA driver
// containers (see github.com/NVIDIA/gpu-operator api/nvidia/v1alpha1/gpucluster_types.go,
// DRADriverSpec.FeatureGates), so this helper works for any driver feature gate (e.g.
// "DynamicMIG", "MPSSupport"), not just MIG-related ones.
func (builder *GPUClusterBuilder) WithFeatureGate(name string, enabled bool) *GPUClusterBuilder {
	if valid, _ := builder.validate(); !valid {
		return builder
	}

	glog.V(100).Infof("Setting GPUCluster %s feature gate '%s' to %v", builder.Definition.GetName(), name, enabled)

	if builder.Definition.Spec.DRADriver.FeatureGates == nil {
		builder.Definition.Spec.DRADriver.FeatureGates = map[string]bool{}
	}

	builder.Definition.Spec.DRADriver.FeatureGates[name] = enabled

	return builder
}

// validate checks that the builder and its definition are properly initialized before
// accessing any member fields.
func (builder *GPUClusterBuilder) validate() (bool, error) {
	resourceCRD := "GPUCluster"

	if builder == nil {
		return false, fmt.Errorf("error: received nil %s builder", resourceCRD)
	}

	if builder.Definition == nil {
		builder.errorMsg = msg.UndefinedCrdObjectErrString(resourceCRD)
	}

	if builder.apiClient == nil {
		builder.errorMsg = fmt.Sprintf("%s builder cannot have nil apiClient", resourceCRD)
	}

	if builder.errorMsg != "" {
		return false, errors.New(builder.errorMsg)
	}

	return true, nil
}
