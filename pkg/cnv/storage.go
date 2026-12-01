package cnv

import (
	"context"
	"fmt"

	"github.com/golang/glog"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/clients"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
)

// hostPathProvisionerGVR identifies the HostPathProvisioner CRD. No generated Go
// type for it is vendored in this repository, so it is managed as an
// unstructured/dynamic resource.
var hostPathProvisionerGVR = schema.GroupVersionResource{
	Group:    HPPAPIGroup,
	Version:  HPPAPIVersion,
	Resource: HPPResource,
}

// IsHostPathProvisionerCRDServed returns true if the HostPathProvisioner CRD is
// being served by the API server. The CRD is installed by the OpenShift
// Virtualization (CNV) operator, so VM storage can only be configured once the
// cnv suite has installed CNV.
func IsHostPathProvisionerCRDServed(apiClient *clients.Settings) (bool, error) {
	discoveryClient, err := discovery.NewDiscoveryClientForConfig(apiClient.Config)
	if err != nil {
		return false, fmt.Errorf("failed to create discovery client: %w", err)
	}

	groupVersion := fmt.Sprintf("%s/%s", HPPAPIGroup, HPPAPIVersion)

	resourceList, err := discoveryClient.ServerResourcesForGroupVersion(groupVersion)
	if err != nil {
		glog.V(LogLevel).Infof("API group/version %s not found: %s", groupVersion, err.Error())

		return false, nil
	}

	for _, resource := range resourceList.APIResources {
		if resource.Name == HPPResource {
			return true, nil
		}
	}

	return false, nil
}

// EnsureHostPathProvisioner ensures the HostPathProvisioner resource exists with
// a storage pool named poolName backed by poolPath. The HostPathProvisioner
// resource is cluster-scoped (like GPUCluster, unlike HyperConverged). It is
// idempotent: an existing HostPathProvisioner resource is adopted as-is.
func EnsureHostPathProvisioner(apiClient *clients.Settings, poolName, poolPath string) error {
	hppClient := apiClient.Resource(hostPathProvisionerGVR)

	_, err := hppClient.Get(context.TODO(), HostPathProvisionerCRName, metav1.GetOptions{})
	if err == nil {
		glog.V(LogLevel).Infof("HostPathProvisioner %s already exists", HostPathProvisionerCRName)

		return nil
	}

	if !k8serrors.IsNotFound(err) {
		return fmt.Errorf("failed to get HostPathProvisioner: %w", err)
	}

	hpp := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": fmt.Sprintf("%s/%s", HPPAPIGroup, HPPAPIVersion),
		"kind":       HPPKind,
		"metadata": map[string]interface{}{
			"name": HostPathProvisionerCRName,
		},
		"spec": map[string]interface{}{
			"storagePools": []interface{}{
				map[string]interface{}{
					"name": poolName,
					"path": poolPath,
				},
			},
		},
	}}

	_, err = hppClient.Create(context.TODO(), hpp, metav1.CreateOptions{})
	if err != nil {
		return fmt.Errorf("failed to create HostPathProvisioner: %w", err)
	}

	glog.V(LogLevel).Infof("Created HostPathProvisioner %s with storage pool %s at %s",
		HostPathProvisionerCRName, poolName, poolPath)

	return nil
}

// EnsureHostPathStorageClass ensures a StorageClass named className backed by the
// HostPath Provisioner storage pool poolName exists. It uses the dots-form CSI
// driver name (HostPathProvisionerDriver) and WaitForFirstConsumer binding, so
// VM disk PVs are created on the node where the consuming VM is scheduled.
//
// If the StorageClass exists but references a different provisioner (e.g. the
// non-functional slash form "kubevirt.io/hostpath-provisioner"), it is deleted
// and recreated with the correct one: such a StorageClass can never have bound a
// volume, so replacing it is safe.
func EnsureHostPathStorageClass(apiClient *clients.Settings, className, poolName string) error {
	scClient := apiClient.Resource(storageClassGVR)

	existing, err := scClient.Get(context.TODO(), className, metav1.GetOptions{})
	if err == nil {
		if existing.Object["provisioner"] == HostPathProvisionerDriver {
			glog.V(LogLevel).Infof("StorageClass %s already exists with the correct provisioner", className)

			return nil
		}

		glog.V(LogLevel).Infof("StorageClass %s has provisioner %q (expected %q) - recreating it",
			className, existing.Object["provisioner"], HostPathProvisionerDriver)

		if err := scClient.Delete(context.TODO(), className, metav1.DeleteOptions{}); err != nil {
			return fmt.Errorf("failed to delete StorageClass %s with wrong provisioner: %w", className, err)
		}
	} else if !k8serrors.IsNotFound(err) {
		return fmt.Errorf("failed to get StorageClass %s: %w", className, err)
	}

	sc := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion":        "storage.k8s.io/v1",
		"kind":              "StorageClass",
		"metadata":          map[string]interface{}{"name": className},
		"provisioner":       HostPathProvisionerDriver,
		"reclaimPolicy":     "Delete",
		"volumeBindingMode": "WaitForFirstConsumer",
		"parameters": map[string]interface{}{
			"storagePool": poolName,
		},
	}}

	_, err = scClient.Create(context.TODO(), sc, metav1.CreateOptions{})
	if err != nil {
		return fmt.Errorf("failed to create StorageClass %s: %w", className, err)
	}

	glog.V(LogLevel).Infof("Created StorageClass %s (provisioner %s, storagePool %s)",
		className, HostPathProvisionerDriver, poolName)

	return nil
}
