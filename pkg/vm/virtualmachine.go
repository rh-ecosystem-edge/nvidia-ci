package vm

import (
	"context"
	"fmt"
	"strings"

	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/clients"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// vmGVR identifies the kubevirt.io/v1 virtualmachines resource.
var vmGVR = schema.GroupVersionResource{
	Group:    KubevirtAPIGroup,
	Version:  KubevirtAPIVersion,
	Resource: "virtualmachines",
}

// secretGVR identifies the core/v1 secrets resource.
var secretGVR = schema.GroupVersionResource{
	Group:    "",
	Version:  "v1",
	Resource: "secrets",
}

// vmiGVR identifies the kubevirt.io/v1 virtualmachineinstances resource.
var vmiGVR = schema.GroupVersionResource{
	Group:    KubevirtAPIGroup,
	Version:  KubevirtAPIVersion,
	Resource: "virtualmachineinstances",
}

// Builder provides a struct for building VirtualMachine objects.
// It uses the unstructured/dynamic client (same pattern as GPUClusterBuilder)
// because the kubevirt.io/api Go types are not vendored in this repo.
type Builder struct {
	// Definition is the unstructured VirtualMachine object being built.
	Definition *unstructured.Unstructured
	// Object is the created object on the cluster (populated by Create).
	Object *unstructured.Unstructured
	// apiClient is used to interact with the cluster.
	apiClient *clients.Settings
	// errorMsg is set when the builder is in an invalid state.
	errorMsg string
}

// GPUSpec describes a GPU to attach to the VM via passthrough.
type GPUSpec struct {
	// DeviceName is the resource name exposed by the sandbox device plugin
	// (e.g. "nvidia.com/GA107GL_A2___A16"). The full PCI product string is
	// used, NOT the NFD short name.
	DeviceName string
	// Count is the number of GPUs of this type to attach.
	Count int
}

// NewBuilder creates a new VirtualMachine builder with the given name and
// namespace. The VM starts with sensible defaults (4 vCPU, 8Gi memory, q35
// machine type, cloud-init user "cloud-user"); use the With* methods to
// customize.
func NewBuilder(apiClient *clients.Settings, name, namespace string) *Builder {
	if apiClient == nil {
		return &Builder{errorMsg: "VirtualMachine builder cannot have nil apiClient"}
	}
	if name == "" {
		return &Builder{errorMsg: "VirtualMachine name cannot be empty"}
	}
	if namespace == "" {
		return &Builder{errorMsg: "VirtualMachine namespace cannot be empty"}
	}

	vm := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": fmt.Sprintf("%s/%s", KubevirtAPIGroup, KubevirtAPIVersion),
			"kind":       VMKind,
			"metadata": map[string]interface{}{
				"name":      name,
				"namespace": namespace,
				"labels": map[string]interface{}{
					"app": name,
				},
			},
			"spec": map[string]interface{}{
				"running": true,
				"template": map[string]interface{}{
					"metadata": map[string]interface{}{
						"labels": map[string]interface{}{
							"kubevirt.io/domain": name,
						},
					},
					"spec": map[string]interface{}{
						"architecture": "amd64",
						"domain": map[string]interface{}{
							"cpu": map[string]interface{}{
								"cores":   int64(DefaultVMCores),
								"sockets": int64(1),
								"threads": int64(1),
							},
							"machine": map[string]interface{}{
								"type": DefaultMachineType,
							},
							"resources": map[string]interface{}{
								"requests": map[string]interface{}{
									"memory": DefaultVMMemory,
								},
							},
							"devices": map[string]interface{}{
								"disks": []interface{}{
									map[string]interface{}{
										"name": "rootdisk",
										"disk": map[string]interface{}{
											"bus": "virtio",
										},
									},
									map[string]interface{}{
										"name": "cloudinitdisk",
										"disk": map[string]interface{}{
											"bus": "virtio",
										},
									},
								},
								"interfaces": []interface{}{
									map[string]interface{}{
										"name":       "default",
										"masquerade": map[string]interface{}{},
									},
								},
							},
						},
						"networks": []interface{}{
							map[string]interface{}{
								"name": "default",
								"pod":  map[string]interface{}{},
							},
						},
						"volumes": []interface{}{},
					},
				},
			},
		},
	}

	return &Builder{
		apiClient:  apiClient,
		Definition: vm,
	}
}

// WithCores sets the number of vCPU cores for the VM.
func (b *Builder) WithCores(cores int) *Builder {
	if b.errorMsg != "" {
		return b
	}
	if err := unstructured.SetNestedField(b.Definition.Object, int64(cores),
		"spec", "template", "spec", "domain", "cpu", "cores"); err != nil {
		b.errorMsg = fmt.Sprintf("failed to set cpu cores: %v", err)
	}
	return b
}

// WithMemory sets the memory request for the VM (e.g. "16Gi").
func (b *Builder) WithMemory(memory string) *Builder {
	if b.errorMsg != "" {
		return b
	}
	if err := unstructured.SetNestedField(b.Definition.Object, memory,
		"spec", "template", "spec", "domain", "resources", "requests", "memory"); err != nil {
		b.errorMsg = fmt.Sprintf("failed to set memory: %v", err)
	}
	return b
}

// WithArchitecture sets the VM architecture (amd64 or arm64).
func (b *Builder) WithArchitecture(arch string) *Builder {
	if b.errorMsg != "" {
		return b
	}
	if err := unstructured.SetNestedField(b.Definition.Object, arch,
		"spec", "template", "spec", "architecture"); err != nil {
		b.errorMsg = fmt.Sprintf("failed to set architecture: %v", err)
	}
	return b
}

// WithGPUs attaches GPUs to the VM via passthrough. The deviceName must be
// the resource name exposed by the sandbox device plugin (the full PCI
// product string, e.g. "nvidia.com/GA107GL_A2___A16"), and count is the
// number of GPUs to attach.
//
// This method also adds the corresponding resource request to the VM spec,
// which is required for the scheduler to place the VM on a node with the
// requested GPUs.
func (b *Builder) WithGPUs(gpus GPUSpec) *Builder {
	if b.errorMsg != "" {
		return b
	}
	if gpus.DeviceName == "" {
		b.errorMsg = "GPU device name cannot be empty"
		return b
	}
	if gpus.Count <= 0 {
		b.errorMsg = "GPU count must be positive"
		return b
	}

	// Build the devices.gpus list
	gpuEntries := make([]interface{}, 0, gpus.Count)
	for i := 0; i < gpus.Count; i++ {
		gpuEntries = append(gpuEntries, map[string]interface{}{
			"deviceName": gpus.DeviceName,
			"name":       fmt.Sprintf("gpu%d", i),
		})
	}

	// Add to domain.devices
	devicesPath := []string{"spec", "template", "spec", "domain", "devices"}
	devices, found, err := unstructured.NestedMap(b.Definition.Object, devicesPath...)
	if err != nil || !found {
		b.errorMsg = fmt.Sprintf("failed to get domain devices: %v", err)
		return b
	}
	devices["gpus"] = gpuEntries
	if err := unstructured.SetNestedMap(b.Definition.Object, devices, devicesPath...); err != nil {
		b.errorMsg = fmt.Sprintf("failed to set GPUs: %v", err)
		return b
	}

	// Add resource request
	requests, found, err := unstructured.NestedMap(b.Definition.Object,
		"spec", "template", "spec", "domain", "resources", "requests")
	if err != nil || !found {
		b.errorMsg = fmt.Sprintf("failed to get resource requests: %v", err)
		return b
	}
	requests[gpus.DeviceName] = fmt.Sprintf("%d", gpus.Count)
	if err := unstructured.SetNestedMap(b.Definition.Object, requests,
		"spec", "template", "spec", "domain", "resources", "requests"); err != nil {
		b.errorMsg = fmt.Sprintf("failed to set GPU resource request: %v", err)
		return b
	}

	return b
}

// WithSSHKey adds an SSH public key to the VM's cloud-init configuration,
// enabling key-based SSH access to the guest as the cloud-user user.
// The key should be a single-line public key (e.g. "ssh-rsa AAAA... user@host").
func (b *Builder) WithSSHKey(publicKey string) *Builder {
	if b.errorMsg != "" {
		return b
	}
	if publicKey == "" {
		b.errorMsg = "SSH public key cannot be empty"
		return b
	}

	// Build or update cloudInitNoCloud userData
	userData := b.buildCloudInitUserData()
	userData += fmt.Sprintf("ssh_authorized_keys:\n  - %s\n", publicKey)
	b.setCloudInitUserData(userData)

	return b
}

// WithCloudInitRuncmd adds a command to the VM's cloud-init runcmd list.
// The command runs at first boot, after cloud-init's config stage.
func (b *Builder) WithCloudInitRuncmd(command string) *Builder {
	if b.errorMsg != "" {
		return b
	}

	userData := b.buildCloudInitUserData()
	userData += fmt.Sprintf("runcmd:\n  - %s\n", command)
	b.setCloudInitUserData(userData)

	return b
}

// WithDRAGPU attaches a GPU to the VM through a DRA ResourceClaim instead of
// the sandbox device plugin. claimName is the local alias of the claim listed
// in spec.template.spec.resourceClaims, requestName is the device request name
// inside the ResourceClaim generated from templateName. Requires the
// GPUsWithDRA/HostDevicesWithDRA KubeVirt feature gates (see
// cnv.EnsureKubevirtDRAFeatureGates).
func (b *Builder) WithDRAGPU(claimName, requestName, templateName string) *Builder {
	if b.errorMsg != "" {
		return b
	}
	if claimName == "" || requestName == "" || templateName == "" {
		b.errorMsg = "DRA GPU requires claimName, requestName and templateName"
		return b
	}

	// spec.template.spec.resourceClaims
	claimRefs := map[string]interface{}{
		"name":                      claimName,
		"resourceClaimTemplateName": templateName,
	}
	existingClaims, found, err := unstructured.NestedSlice(b.Definition.Object,
		"spec", "template", "spec", "resourceClaims")
	if err != nil {
		b.errorMsg = fmt.Sprintf("failed to read resourceClaims: %v", err)
		return b
	}
	if !found {
		existingClaims = []interface{}{}
	}
	if err := unstructured.SetNestedSlice(b.Definition.Object,
		append(existingClaims, claimRefs), "spec", "template", "spec", "resourceClaims"); err != nil {
		b.errorMsg = fmt.Sprintf("failed to set resourceClaims: %v", err)
		return b
	}

	// spec.template.spec.domain.devices.gpus entry referencing the claim
	devicesPath := []string{"spec", "template", "spec", "domain", "devices"}
	devices, found, err := unstructured.NestedMap(b.Definition.Object, devicesPath...)
	if err != nil || !found {
		b.errorMsg = fmt.Sprintf("failed to get domain devices: %v", err)
		return b
	}

	gpus, found, err := unstructured.NestedSlice(b.Definition.Object,
		append(devicesPath, "gpus")...)
	if err != nil {
		b.errorMsg = fmt.Sprintf("failed to read domain devices gpus: %v", err)
		return b
	}
	if !found {
		gpus = []interface{}{}
	}

	gpus = append(gpus, map[string]interface{}{
		"name":        fmt.Sprintf("gpu%d", len(gpus)),
		"claimName":   claimName,
		"requestName": requestName,
	})
	devices["gpus"] = gpus

	if err := unstructured.SetNestedMap(b.Definition.Object, devices, devicesPath...); err != nil {
		b.errorMsg = fmt.Sprintf("failed to set domain devices: %v", err)
		return b
	}

	return b
}

// WithRootDiskPVC sets the PVC name for the VM's root disk.
func (b *Builder) WithRootDiskPVC(pvcName string) *Builder {
	if b.errorMsg != "" {
		return b
	}
	if pvcName == "" {
		b.errorMsg = "root disk PVC name cannot be empty"
		return b
	}

	volumes := []interface{}{
		map[string]interface{}{
			"name": "rootdisk",
			"persistentVolumeClaim": map[string]interface{}{
				"claimName": pvcName,
			},
		},
	}

	// Preserve cloudinitdisk volume if it exists
	existingVolumes, found, err := unstructured.NestedSlice(b.Definition.Object,
		"spec", "template", "spec", "volumes")
	if err == nil && found {
		for _, v := range existingVolumes {
			vol, ok := v.(map[string]interface{})
			if ok && vol["name"] == "cloudinitdisk" {
				volumes = append(volumes, vol)
				break
			}
		}
	}

	if err := unstructured.SetNestedSlice(b.Definition.Object, volumes,
		"spec", "template", "spec", "volumes"); err != nil {
		b.errorMsg = fmt.Sprintf("failed to set root disk volume: %v", err)
	}
	return b
}

// WithNodeSelector adds a node selector to the VM spec, constraining which
// node the VM's virt-launcher pod schedules on.
func (b *Builder) WithNodeSelector(selector map[string]string) *Builder {
	if b.errorMsg != "" {
		return b
	}
	if len(selector) == 0 {
		return b
	}

	selectorMap := make(map[string]interface{}, len(selector))
	for k, v := range selector {
		selectorMap[k] = v
	}

	if err := unstructured.SetNestedMap(b.Definition.Object, selectorMap,
		"spec", "template", "spec", "nodeSelector"); err != nil {
		b.errorMsg = fmt.Sprintf("failed to set node selector: %v", err)
	}
	return b
}

// Create creates the VirtualMachine on the cluster. If the inline cloud-init
// userData exceeds the admission webhook's size limit, it is offloaded to a
// Secret and referenced via cloudInitNoCloud.userDataSecretRef.
func (b *Builder) Create() (*Builder, error) {
	if valid, err := b.validate(); !valid {
		return b, err
	}

	if err := b.offloadLargeUserData(); err != nil {
		return b, err
	}

	created, err := b.apiClient.Resource(vmGVR).Namespace(b.Definition.GetNamespace()).
		Create(context.TODO(), b.Definition, metav1.CreateOptions{})
	if err != nil {
		return b, fmt.Errorf("failed to create VirtualMachine %s/%s: %w",
			b.Definition.GetNamespace(), b.Definition.GetName(), err)
	}

	b.Object = created
	return b, nil
}

// offloadLargeUserData moves the cloud-init userData into a Secret when it
// exceeds the inline size limit, replacing it with a userDataSecretRef.
func (b *Builder) offloadLargeUserData() error {
	volumes, found, _ := unstructured.NestedSlice(b.Definition.Object,
		"spec", "template", "spec", "volumes")
	if !found {
		return nil
	}

	for i, v := range volumes {
		vol, ok := v.(map[string]interface{})
		if !ok || vol["name"] != "cloudinitdisk" {
			continue
		}

		cloudInit, ok := vol["cloudInitNoCloud"].(map[string]interface{})
		if !ok {
			continue
		}

		userData, ok := cloudInit["userData"].(string)
		if !ok || len(userData) <= CloudInitUserDataLimit {
			continue
		}

		secretName := b.Definition.GetName() + "-cloudinit"
		secret := &unstructured.Unstructured{
			Object: map[string]interface{}{
				"apiVersion": "v1",
				"kind":       "Secret",
				"metadata": map[string]interface{}{
					"name":      secretName,
					"namespace": b.Definition.GetNamespace(),
				},
				"type": "Opaque",
				"stringData": map[string]interface{}{
					CloudInitSecretKey: userData,
				},
			},
		}

		_, err := b.apiClient.Resource(secretGVR).Namespace(b.Definition.GetNamespace()).
			Create(context.TODO(), secret, metav1.CreateOptions{})
		if err != nil {
			if !apierrors.IsAlreadyExists(err) {
				return fmt.Errorf("failed to create cloud-init Secret %s/%s: %w",
					b.Definition.GetNamespace(), secretName, err)
			}

			// Update the existing secret with the current userdata
			existing, err := b.apiClient.Resource(secretGVR).Namespace(b.Definition.GetNamespace()).
				Get(context.TODO(), secretName, metav1.GetOptions{})
			if err != nil {
				return fmt.Errorf("failed to get existing cloud-init Secret %s/%s: %w",
					b.Definition.GetNamespace(), secretName, err)
			}
			_ = unstructured.SetNestedField(existing.Object, userData, "stringData", CloudInitSecretKey)
			_, err = b.apiClient.Resource(secretGVR).Namespace(b.Definition.GetNamespace()).
				Update(context.TODO(), existing, metav1.UpdateOptions{})
			if err != nil {
				return fmt.Errorf("failed to update cloud-init Secret %s/%s: %w",
					b.Definition.GetNamespace(), secretName, err)
			}
		}

		// Replace inline userData with the secret reference. Newer KubeVirt
		// (CNV 4.22+) renamed userDataSecretRef to secretRef.
		delete(cloudInit, "userData")
		cloudInit["secretRef"] = map[string]interface{}{
			"name": secretName,
		}
		volumes[i] = vol
		_ = unstructured.SetNestedSlice(b.Definition.Object, volumes,
			"spec", "template", "spec", "volumes")

		break
	}

	return nil
}

// Delete removes the VirtualMachine from the cluster. It is idempotent:
// deleting a VM that does not exist is not an error.
func (b *Builder) Delete() error {
	if valid, err := b.validate(); !valid {
		return err
	}

	err := b.apiClient.Resource(vmGVR).Namespace(b.Definition.GetNamespace()).
		Delete(context.TODO(), b.Definition.GetName(), metav1.DeleteOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return err
	}

	// Clean up the offloaded cloud-init Secret (if any)
	secretErr := b.apiClient.Resource(secretGVR).Namespace(b.Definition.GetNamespace()).
		Delete(context.TODO(), b.Definition.GetName()+"-cloudinit", metav1.DeleteOptions{})
	if secretErr != nil && !apierrors.IsNotFound(secretErr) {
		return secretErr
	}

	return nil
}

// Exists checks whether the VirtualMachine exists on the cluster.
func (b *Builder) Exists() bool {
	if valid, _ := b.validate(); !valid {
		return false
	}

	_, err := b.apiClient.Resource(vmGVR).Namespace(b.Definition.GetNamespace()).
		Get(context.TODO(), b.Definition.GetName(), metav1.GetOptions{})
	return err == nil
}

// GetVMIName returns the name of the VirtualMachineInstance created by this
// VirtualMachine. For a simple (non-instancetype) VM, the VMI name matches
// the VM name.
func (b *Builder) GetVMIName() string {
	return b.Definition.GetName()
}

// buildCloudInitUserData extracts the existing cloud-init userData from the
// VM definition, or returns a minimal header if none exists.
func (b *Builder) buildCloudInitUserData() string {
	// Look for the cloudinitdisk volume and extract its userData
	volumes, found, _ := unstructured.NestedSlice(b.Definition.Object,
		"spec", "template", "spec", "volumes")
	if found {
		for _, v := range volumes {
			vol, ok := v.(map[string]interface{})
			if !ok || vol["name"] != "cloudinitdisk" {
				continue
			}
			cloudInit, ok := vol["cloudInitNoCloud"].(map[string]interface{})
			if !ok {
				continue
			}
			if data, ok := cloudInit["userData"].(string); ok {
				return data
			}
		}
	}

	// No existing userData — return a minimal header
	return fmt.Sprintf("#cloud-config\nuser: %s\n", CloudUser)
}

// setCloudInitUserData writes the cloud-init userData into the VM definition,
// creating or updating the cloudinitdisk volume as needed.
func (b *Builder) setCloudInitUserData(userData string) {
	if !strings.HasSuffix(userData, "\n") {
		userData += "\n"
	}

	cloudInitVolume := map[string]interface{}{
		"name": "cloudinitdisk",
		"cloudInitNoCloud": map[string]interface{}{
			"userData": userData,
		},
	}

	// Get existing volumes
	volumes, found, _ := unstructured.NestedSlice(b.Definition.Object,
		"spec", "template", "spec", "volumes")

	var updatedVolumes []interface{}
	if found {
		for _, v := range volumes {
			vol, ok := v.(map[string]interface{})
			if ok && vol["name"] == "cloudinitdisk" {
				continue // Replace existing cloudinitdisk
			}
			updatedVolumes = append(updatedVolumes, v)
		}
	}
	updatedVolumes = append(updatedVolumes, cloudInitVolume)

	_ = unstructured.SetNestedSlice(b.Definition.Object, updatedVolumes,
		"spec", "template", "spec", "volumes")
}

// validate checks that the builder is properly initialized.
func (b *Builder) validate() (bool, error) {
	if b == nil {
		return false, fmt.Errorf("error: received nil VirtualMachine builder")
	}
	if b.errorMsg != "" {
		return false, fmt.Errorf("%s", b.errorMsg)
	}
	if b.Definition == nil {
		return false, fmt.Errorf("VirtualMachine 'Definition' is nil")
	}
	if b.apiClient == nil {
		return false, fmt.Errorf("VirtualMachine builder cannot have nil apiClient")
	}
	return true, nil
}
