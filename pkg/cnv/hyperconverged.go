package cnv

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/golang/glog"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/clients"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/msg"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	apiwait "k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/dynamic"
)

// hcoGVR identifies the HyperConverged CRD (hco.kubevirt.io/v1beta1, resource
// "hyperconvergeds"). A generated Go type for HyperConverged is not available in this
// repository's vendored modules, so HyperConvergedBuilder interacts with it as a
// dynamic/unstructured resource instead of a typed struct.
var hcoGVR = schema.GroupVersionResource{
	Group:    HCOAPIGroup,
	Version:  HCOAPIVersion,
	Resource: HCOResource,
}

// HyperConvergedBuilder provides a struct for the (conventional singleton) HyperConverged
// object from the cluster and a HyperConverged definition. Creating this resource is what
// deploys the OpenShift Virtualization operands (virt-operator, CDI, network addons, SSP).
type HyperConvergedBuilder struct {
	// Definition used to create the object with the minimum set of required elements.
	Definition *unstructured.Unstructured
	// Object is the created object on the cluster.
	Object *unstructured.Unstructured
	// apiClient is used to interact with the cluster.
	apiClient *clients.Settings
	// errorMsg is processed before the object is created.
	errorMsg string
}

// NewHyperConvergedBuilder creates a minimal HyperConvergedBuilder object with an empty
// spec, named CRName in OperatorNamespace, ready to be created on the cluster.
func NewHyperConvergedBuilder(apiClient *clients.Settings) *HyperConvergedBuilder {
	glog.V(100).Infof("Initializing new HyperConvergedBuilder structure")

	hco := &unstructured.Unstructured{}
	hco.SetAPIVersion(fmt.Sprintf("%s/%s", HCOAPIGroup, HCOAPIVersion))
	hco.SetKind(HCOKind)
	hco.SetName(CRName)
	hco.SetNamespace(OperatorNamespace)

	return newHyperConvergedBuilder(apiClient, hco, nil)
}

func newHyperConvergedBuilder(
	apiClient *clients.Settings, hco *unstructured.Unstructured, err error) *HyperConvergedBuilder {
	builder := &HyperConvergedBuilder{
		apiClient:  apiClient,
		Definition: hco,
	}

	if err != nil {
		glog.V(100).Infof("Error initializing HyperConverged: %s", err.Error())

		builder.errorMsg = fmt.Sprintf("Error initializing HyperConverged: %s", err.Error())
	}

	if builder.Definition == nil {
		glog.V(100).Infof("The HyperConverged object definition is nil")

		builder.errorMsg = "HyperConverged 'Object.Definition' is nil"
	}

	return builder
}

// resourceClient returns the dynamic ResourceInterface used to CRUD HyperConverged objects.
// The HyperConverged resource is namespaced, scoped to OperatorNamespace.
func (builder *HyperConvergedBuilder) resourceClient() dynamic.ResourceInterface {
	return builder.apiClient.Resource(hcoGVR).Namespace(OperatorNamespace)
}

// Get returns the HyperConverged object if found.
func (builder *HyperConvergedBuilder) Get() (*unstructured.Unstructured, error) {
	if valid, err := builder.validate(); !valid {
		return nil, err
	}

	glog.V(100).Infof("Collecting HyperConverged object %s", builder.Definition.GetName())

	hco, err := builder.resourceClient().Get(context.TODO(), builder.Definition.GetName(), metav1.GetOptions{})
	if err != nil {
		glog.V(100).Infof("HyperConverged object %s doesn't exist", builder.Definition.GetName())

		return nil, err
	}

	return hco, nil
}

// PullHyperConverged loads the existing HyperConverged object (conventional singleton,
// fixed name and namespace) into a HyperConvergedBuilder struct.
func PullHyperConverged(apiClient *clients.Settings) (*HyperConvergedBuilder, error) {
	glog.V(100).Infof("Pulling existing HyperConverged %s/%s", OperatorNamespace, CRName)

	builder := NewHyperConvergedBuilder(apiClient)

	if !builder.Exists() {
		return nil, fmt.Errorf("HyperConverged object %s/%s doesn't exist", OperatorNamespace, CRName)
	}

	builder.Definition = builder.Object

	return builder, nil
}

// Exists checks whether the HyperConverged object exists.
func (builder *HyperConvergedBuilder) Exists() bool {
	if valid, _ := builder.validate(); !valid {
		return false
	}

	glog.V(100).Infof("Checking if HyperConverged %s exists", builder.Definition.GetName())

	var err error
	builder.Object, err = builder.Get()

	if err != nil {
		glog.V(100).Infof("Failed to collect HyperConverged object due to %s", err.Error())
	}

	return err == nil
}

// Create makes the HyperConverged object in the cluster and stores the created object in
// the struct. It is a no-op returning success if the object already exists.
func (builder *HyperConvergedBuilder) Create() (*HyperConvergedBuilder, error) {
	if valid, err := builder.validate(); !valid {
		return builder, err
	}

	glog.V(100).Infof("Creating the HyperConverged %s", builder.Definition.GetName())

	if builder.Exists() {
		return builder, nil
	}

	created, err := builder.resourceClient().Create(context.TODO(), builder.Definition, metav1.CreateOptions{})
	if err == nil {
		builder.Object = created
	}

	return builder, err
}

// Delete removes the HyperConverged object.
func (builder *HyperConvergedBuilder) Delete() (*HyperConvergedBuilder, error) {
	if valid, err := builder.validate(); !valid {
		return builder, err
	}

	glog.V(100).Infof("Deleting HyperConverged %s", builder.Definition.GetName())

	if !builder.Exists() {
		return builder, nil
	}

	err := builder.resourceClient().Delete(context.TODO(), builder.Definition.GetName(), metav1.DeleteOptions{})
	if err != nil && !k8serrors.IsNotFound(err) {
		return builder, fmt.Errorf("cannot delete HyperConverged: %w", err)
	}

	builder.Object = nil

	return builder, nil
}

// DeleteAndWait removes the HyperConverged object and waits for it to be fully gone
// before returning. This matters because the HyperConverged finalizer tears down all
// CNV operands: callers that tear down the operator's namespace/Subscription/CSV right
// after issuing the delete (without waiting) risk killing the operator before it clears
// the finalizer, leaving the object orphaned and the namespace stuck Terminating.
func (builder *HyperConvergedBuilder) DeleteAndWait(timeout time.Duration) error {
	if valid, err := builder.validate(); !valid {
		return err
	}

	glog.V(100).Infof("Deleting HyperConverged %s and waiting for the removal to complete",
		builder.Definition.GetName())

	if _, err := builder.Delete(); err != nil {
		return err
	}

	return apiwait.PollUntilContextTimeout(
		context.TODO(), 2*time.Second, timeout, true, func(ctx context.Context) (bool, error) {
			_, err := builder.Get()
			if err == nil {
				// Object still exists (finalizer-driven operand teardown in progress); keep polling.
				return false, nil
			}

			if k8serrors.IsNotFound(err) {
				return true, nil
			}

			// Any other error (transient API failure, RBAC, etc.) must not be mistaken for
			// successful deletion; propagate it so the caller sees the real problem.
			return false, err
		})
}

// Conditions returns the HyperConverged status conditions as a type->status map
// (e.g. "Available"->"True"). The map is empty if the object or its status is not
// present yet.
func (builder *HyperConvergedBuilder) Conditions() map[string]string {
	conditions := map[string]string{}

	if builder.Object == nil {
		return conditions
	}

	condList, found, _ := unstructured.NestedSlice(builder.Object.Object, "status", "conditions")
	if !found {
		return conditions
	}

	for _, rawCond := range condList {
		cond, ok := rawCond.(map[string]interface{})
		if !ok {
			continue
		}

		condType, _, _ := unstructured.NestedString(cond, "type")
		condStatus, _, _ := unstructured.NestedString(cond, "status")

		if condType != "" {
			conditions[condType] = condStatus
		}
	}

	return conditions
}

// IsAvailable returns true when the HyperConverged resource reports Available=True and
// Degraded=False.
func (builder *HyperConvergedBuilder) IsAvailable() bool {
	conditions := builder.Conditions()

	return conditions["Available"] == "True" && conditions["Degraded"] == "False"
}

// WaitUntilReady polls the HyperConverged resource until it reports Available=True and
// Degraded=False, or the timeout elapses.
func (builder *HyperConvergedBuilder) WaitUntilReady(pollInterval, timeout time.Duration) error {
	var lastConditions map[string]string

	err := apiwait.PollUntilContextTimeout(
		context.TODO(), pollInterval, timeout, true, func(ctx context.Context) (bool, error) {
			pulled, err := PullHyperConverged(builder.apiClient)
			if err != nil {
				glog.V(100).Infof("HyperConverged pull error: %s", err.Error())

				return false, nil
			}

			lastConditions = pulled.Conditions()

			if pulled.IsAvailable() {
				return true, nil
			}

			return false, nil
		})

	if err != nil {
		return fmt.Errorf("HyperConverged %s/%s did not become Available within %s; last conditions: %v",
			OperatorNamespace, CRName, timeout, lastConditions)
	}

	return nil
}

// validate checks that the builder and its definition are properly initialized before
// accessing any member fields.
func (builder *HyperConvergedBuilder) validate() (bool, error) {
	resourceCRD := "HyperConverged"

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
