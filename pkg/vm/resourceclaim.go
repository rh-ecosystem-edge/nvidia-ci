package vm

import (
	"context"
	"fmt"

	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/clients"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// resourceClaimTemplateGVR identifies the resource.k8s.io/v1
// resourceclaimtemplates resource.
var resourceClaimTemplateGVR = schema.GroupVersionResource{
	Group:    "resource.k8s.io",
	Version:  "v1",
	Resource: "resourceclaimtemplates",
}

// ResourceClaimTemplateBuilder provides a struct for building DRA
// ResourceClaimTemplate objects used to request GPU devices for VMs.
type ResourceClaimTemplateBuilder struct {
	// Definition is the unstructured ResourceClaimTemplate object being built.
	Definition *unstructured.Unstructured
	// Object is the created object on the cluster (populated by Create).
	Object *unstructured.Unstructured
	// apiClient is used to interact with the cluster.
	apiClient *clients.Settings
	// errorMsg is set when the builder is in an invalid state.
	errorMsg string
}

// NewGPUDRAResourceClaimTemplate creates a ResourceClaimTemplate builder that
// requests count GPUs of the given DRA device class (e.g.
// "gpu.nvidia.com" for container-shared use or "vfio.gpu.nvidia.com" for
// VFIO passthrough to a VM). The single device request it creates is named
// "gpu"; the VM references it via hostDevices/gpus[].requestName.
func NewGPUDRAResourceClaimTemplate(apiClient *clients.Settings, name, namespace,
	deviceClassName string, count int64) *ResourceClaimTemplateBuilder {
	if apiClient == nil {
		return &ResourceClaimTemplateBuilder{errorMsg: "ResourceClaimTemplate builder cannot have nil apiClient"}
	}
	if name == "" {
		return &ResourceClaimTemplateBuilder{errorMsg: "ResourceClaimTemplate name cannot be empty"}
	}
	if namespace == "" {
		return &ResourceClaimTemplateBuilder{errorMsg: "ResourceClaimTemplate namespace cannot be empty"}
	}
	if deviceClassName == "" {
		return &ResourceClaimTemplateBuilder{errorMsg: "device class name cannot be empty"}
	}
	if count <= 0 {
		return &ResourceClaimTemplateBuilder{errorMsg: "device count must be positive"}
	}

	rct := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": "resource.k8s.io/v1",
			"kind":       "ResourceClaimTemplate",
			"metadata": map[string]interface{}{
				"name":      name,
				"namespace": namespace,
			},
			"spec": map[string]interface{}{
				"spec": map[string]interface{}{
					"devices": map[string]interface{}{
						"requests": []interface{}{
							map[string]interface{}{
								"name": "gpu",
								"exactly": map[string]interface{}{
									"deviceClassName": deviceClassName,
									"allocationMode":  "ExactCount",
									"count":           count,
								},
							},
						},
					},
				},
			},
		},
	}

	return &ResourceClaimTemplateBuilder{
		apiClient:  apiClient,
		Definition: rct,
	}
}

// RequestName returns the name of the device request created by this template
// ("gpu").
func (b *ResourceClaimTemplateBuilder) RequestName() string {
	return "gpu"
}

// WithVfioAPIDevice attaches an opaque VfioDeviceConfig to the claim, asking
// the DRA driver to mount the VFIO control device (/dev/vfio/vfio) into the
// consuming pod. KubeVirt's virt-launcher requires it: without it libvirt
// fails with "unsupported configuration: VFIO PCI device assignment is not
// supported by the host" because it cannot open the VFIO API control device.
//
// Required with the dra-driver-nvidia-gpu < v0.6.0 bundled by GPU Operator
// 26.7, where iommu.enableAPIDevice defaults to false; from v0.6.0 the driver
// defaults it to true for VfioDeviceConfig and this method becomes redundant
// but harmless.
func (b *ResourceClaimTemplateBuilder) WithVfioAPIDevice() *ResourceClaimTemplateBuilder {
	if b.errorMsg != "" {
		return b
	}

	configEntry := map[string]interface{}{
		"opaque": map[string]interface{}{
			"driver": "gpu.nvidia.com",
			"parameters": map[string]interface{}{
				"apiVersion": "resource.nvidia.com/v1beta1",
				"kind":       "VfioDeviceConfig",
				"iommu": map[string]interface{}{
					"backendPolicy":   "LegacyOnly",
					"enableAPIDevice": true,
				},
			},
		},
	}

	devices, found, err := unstructured.NestedMap(b.Definition.Object,
		"spec", "spec", "devices")
	if err != nil || !found {
		b.errorMsg = fmt.Sprintf("failed to read template devices: %v", err)
		return b
	}
	devices["config"] = []interface{}{configEntry}

	if err := unstructured.SetNestedMap(b.Definition.Object, devices,
		"spec", "spec", "devices"); err != nil {
		b.errorMsg = fmt.Sprintf("failed to set template devices config: %v", err)
		return b
	}

	return b
}

// Create creates the ResourceClaimTemplate on the cluster.
func (b *ResourceClaimTemplateBuilder) Create() (*ResourceClaimTemplateBuilder, error) {
	if valid, err := b.validate(); !valid {
		return b, err
	}

	created, err := b.apiClient.Resource(resourceClaimTemplateGVR).Namespace(b.Definition.GetNamespace()).
		Create(context.TODO(), b.Definition, metav1.CreateOptions{})
	if err != nil {
		return b, fmt.Errorf("failed to create ResourceClaimTemplate %s/%s: %w",
			b.Definition.GetNamespace(), b.Definition.GetName(), err)
	}

	b.Object = created
	return b, nil
}

// Delete removes the ResourceClaimTemplate from the cluster. It is idempotent.
func (b *ResourceClaimTemplateBuilder) Delete() error {
	if valid, err := b.validate(); !valid {
		return err
	}

	err := b.apiClient.Resource(resourceClaimTemplateGVR).Namespace(b.Definition.GetNamespace()).
		Delete(context.TODO(), b.Definition.GetName(), metav1.DeleteOptions{})
	if err != nil && apierrors.IsNotFound(err) {
		return nil
	}

	return err
}

// validate checks that the builder is properly initialized.
func (b *ResourceClaimTemplateBuilder) validate() (bool, error) {
	if b == nil {
		return false, fmt.Errorf("error: received nil ResourceClaimTemplate builder")
	}
	if b.errorMsg != "" {
		return false, fmt.Errorf("%s", b.errorMsg)
	}
	if b.Definition == nil {
		return false, fmt.Errorf("ResourceClaimTemplate 'Definition' is nil")
	}
	if b.apiClient == nil {
		return false, fmt.Errorf("ResourceClaimTemplate builder cannot have nil apiClient")
	}
	return true, nil
}
