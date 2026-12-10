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

// dataVolumeGVR identifies the cdi.kubevirt.io/v1beta1 datavolumes resource.
var dataVolumeGVR = schema.GroupVersionResource{
	Group:    CDIAPIGroup,
	Version:  CDIAPIVersion,
	Resource: "datavolumes",
}

// DataVolumeBuilder provides a struct for building CDI DataVolume objects.
// DataVolumes manage the provisioning of VM disk images (from upload,
// HTTP import, or cloning).
type DataVolumeBuilder struct {
	// Definition is the unstructured DataVolume object being built.
	Definition *unstructured.Unstructured
	// Object is the created object on the cluster (populated by Create).
	Object *unstructured.Unstructured
	// apiClient is used to interact with the cluster.
	apiClient *clients.Settings
	// errorMsg is set when the builder is in an invalid state.
	errorMsg string
}

// NewDataVolumeBuilder creates a new DataVolume builder for an upload-source
// DataVolume with the given name, namespace, size, and storage class.
func NewDataVolumeBuilder(apiClient *clients.Settings, name, namespace, size, storageClass string) *DataVolumeBuilder {
	if apiClient == nil {
		return &DataVolumeBuilder{errorMsg: "DataVolume builder cannot have nil apiClient"}
	}
	if name == "" {
		return &DataVolumeBuilder{errorMsg: "DataVolume name cannot be empty"}
	}
	if namespace == "" {
		return &DataVolumeBuilder{errorMsg: "DataVolume namespace cannot be empty"}
	}
	if size == "" {
		size = DefaultDiskSize
	}

	dv := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": fmt.Sprintf("%s/%s", CDIAPIGroup, CDIAPIVersion),
			"kind":       DataVolumeKind,
			"metadata": map[string]interface{}{
				"name":      name,
				"namespace": namespace,
			},
			"spec": map[string]interface{}{
				"source": map[string]interface{}{
					"upload": map[string]interface{}{},
				},
				"pvc": map[string]interface{}{
					"accessModes": []interface{}{"ReadWriteOnce"},
					"resources": map[string]interface{}{
						"requests": map[string]interface{}{
							"storage": size,
						},
					},
				},
			},
		},
	}

	if storageClass != "" {
		if err := unstructured.SetNestedField(dv.Object, storageClass,
			"spec", "pvc", "storageClassName"); err != nil {
			return &DataVolumeBuilder{errorMsg: fmt.Sprintf("failed to set storage class: %v", err)}
		}
	}

	return &DataVolumeBuilder{
		apiClient:  apiClient,
		Definition: dv,
	}
}

// NewDataVolumeFromHTTP creates a DataVolume builder for an HTTP-source
// DataVolume (imports a disk image from a URL).
func NewDataVolumeFromHTTP(apiClient *clients.Settings, name, namespace, size, storageClass, url string) *DataVolumeBuilder {
	builder := NewDataVolumeBuilder(apiClient, name, namespace, size, storageClass)
	if builder.errorMsg != "" {
		return builder
	}

	// Replace the upload source with an HTTP source
	if err := unstructured.SetNestedField(builder.Definition.Object,
		map[string]interface{}{"url": url}, "spec", "source", "http"); err != nil {
		builder.errorMsg = fmt.Sprintf("failed to set HTTP source: %v", err)
		return builder
	}
	// Remove the upload key
	unstructured.RemoveNestedField(builder.Definition.Object, "spec", "source", "upload")

	return builder
}

// NewDataVolumeFromClone creates a DataVolume builder that clones an existing
// PVC-backed DataVolume. The source may live in a different namespace; with
// WaitForFirstConsumer storage the clone populates once a VM consumes the
// new DataVolume.
func NewDataVolumeFromClone(apiClient *clients.Settings, name, namespace, size, storageClass,
	sourceName, sourceNamespace string) *DataVolumeBuilder {
	builder := NewDataVolumeBuilder(apiClient, name, namespace, size, storageClass)
	if builder.errorMsg != "" {
		return builder
	}

	// Replace the upload source with a PVC clone source
	if err := unstructured.SetNestedField(builder.Definition.Object,
		map[string]interface{}{
			"name":      sourceName,
			"namespace": sourceNamespace,
		}, "spec", "source", "pvc"); err != nil {
		builder.errorMsg = fmt.Sprintf("failed to set clone source: %v", err)
		return builder
	}
	unstructured.RemoveNestedField(builder.Definition.Object, "spec", "source", "upload")

	return builder
}

// GetDataVolume fetches an existing DataVolume.
func GetDataVolume(apiClient *clients.Settings, name, namespace string) (*unstructured.Unstructured, error) {
	return apiClient.Resource(dataVolumeGVR).Namespace(namespace).
		Get(context.TODO(), name, metav1.GetOptions{})
}

// Create creates the DataVolume on the cluster.
func (b *DataVolumeBuilder) Create() (*DataVolumeBuilder, error) {
	if valid, err := b.validate(); !valid {
		return b, err
	}

	created, err := b.apiClient.Resource(dataVolumeGVR).Namespace(b.Definition.GetNamespace()).
		Create(context.TODO(), b.Definition, metav1.CreateOptions{})
	if err != nil {
		return b, fmt.Errorf("failed to create DataVolume %s/%s: %w",
			b.Definition.GetNamespace(), b.Definition.GetName(), err)
	}

	b.Object = created
	return b, nil
}

// Delete removes the DataVolume from the cluster. It is idempotent:
// deleting a DataVolume that does not exist is not an error.
func (b *DataVolumeBuilder) Delete() error {
	if valid, err := b.validate(); !valid {
		return err
	}

	err := b.apiClient.Resource(dataVolumeGVR).Namespace(b.Definition.GetNamespace()).
		Delete(context.TODO(), b.Definition.GetName(), metav1.DeleteOptions{})
	if err != nil && apierrors.IsNotFound(err) {
		return nil
	}

	return err
}

// Exists checks whether the DataVolume exists on the cluster.
func (b *DataVolumeBuilder) Exists() bool {
	if valid, _ := b.validate(); !valid {
		return false
	}

	_, err := b.apiClient.Resource(dataVolumeGVR).Namespace(b.Definition.GetNamespace()).
		Get(context.TODO(), b.Definition.GetName(), metav1.GetOptions{})
	return err == nil
}

// validate checks that the builder is properly initialized.
func (b *DataVolumeBuilder) validate() (bool, error) {
	if b == nil {
		return false, fmt.Errorf("error: received nil DataVolume builder")
	}
	if b.errorMsg != "" {
		return false, fmt.Errorf("%s", b.errorMsg)
	}
	if b.Definition == nil {
		return false, fmt.Errorf("DataVolume 'Definition' is nil")
	}
	if b.apiClient == nil {
		return false, fmt.Errorf("DataVolume builder cannot have nil apiClient")
	}
	return true, nil
}
