package mustgather

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"

	networkv1alpha1 "github.com/Mellanox/network-operator/api/v1alpha1"
	gpov1 "github.com/NVIDIA/gpu-operator/api/nvidia/v1"
	nfdv1 "github.com/openshift/cluster-nfd-operator/api/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/yaml"
)

const (
	publicConfigurationDirectory = "public-configuration"
	redacted                     = "[redacted]"
)

var (
	publicRegistries = []string{"nvcr.io", "registry.redhat.io", "registry.access.redhat.com", "registry.stage.redhat.io", "quay.io", "docker.io"}
	publicImage      = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*(/[a-z0-9][a-z0-9._-]*)*(@sha256:[a-f0-9]{64})?$`)
	publicVersion    = regexp.MustCompile(`^((v|doca)?[0-9]{1,4}(\.[0-9]{1,6}){1,2}([-+][a-zA-Z0-9._-]+)?|latest|master|sha256:[a-f0-9]{64})$`)
	publicPercent    = regexp.MustCompile(`^(100|[0-9]{1,2})%$`)
	publicLiterals   = []string{"Always", "IfNotPresent", "Never", "OnDelete", "RollingUpdate", "auto", "mixed", "none", "open", "proprietary", "single"}
)

type operatorConfiguration struct {
	APIVersion string         `json:"apiVersion"`
	Kind       string         `json:"kind"`
	Metadata   resourceName   `json:"metadata"`
	Spec       map[string]any `json:"spec"`
}

type resourceName struct {
	Name      string `json:"name"`
	Namespace string `json:"namespace,omitempty"`
}

// Enabled reports whether this run should gather public configuration in Prow.
func Enabled() bool {
	return os.Getenv("OPENSHIFT_CI") == "true"
}

func publicResource(resource operatorConfiguration, schema reflect.Type) operatorConfiguration {
	name := resource.Metadata.Name
	if !slices.Contains([]string{"gpu-cluster-policy", "nic-cluster-policy", "nfd-instance"}, name) {
		resource.Metadata.Name = redacted
	}
	namespace := resource.Metadata.Namespace
	if namespace != "" && !slices.Contains([]string{"openshift-nfd", "nvidia-gpu-operator", "nvidia-network-operator"}, namespace) {
		resource.Metadata.Namespace = redacted
	}
	resource.Spec = publicFields(schema, resource.Spec)
	return resource
}

// WritePublicNicClusterPolicy saves the public copy in the NNO must-gather.
func WritePublicNicClusterPolicy(directory string, policy *networkv1alpha1.NicClusterPolicy) error {
	resource := operatorConfiguration{
		APIVersion: networkv1alpha1.GroupVersion.String(), Kind: "NicClusterPolicy", Metadata: resourceName{Name: policy.Name},
	}
	data, err := json.Marshal(policy.Spec)
	if err != nil {
		return errors.New("cannot serialize NicClusterPolicy")
	}
	if err := yaml.Unmarshal(data, &resource.Spec, useJSONNumbers); err != nil {
		return errors.New("cannot read NicClusterPolicy spec")
	}
	resource = publicResource(resource, reflect.TypeFor[networkv1alpha1.NicClusterPolicySpec]())
	if driver := policy.Spec.OFEDDriver; driver != nil {
		resource.Spec["ofedDriver"].(map[string]any)["forcePrecompiled"] = driver.ForcePrecompiled
	}
	if plugin := policy.Spec.RdmaSharedDevicePlugin; plugin != nil && plugin.Config != nil {
		resource.Spec["rdmaSharedDevicePlugin"].(map[string]any)["config"] = publicRDMAConfig(*plugin.Config)
	}
	return writePublicConfiguration(directory, "nic-cluster-policy.yaml", resource)
}

// WritePublicGPUConfiguration reads the resources collected by the GPU and NFD gathers.
func WritePublicGPUConfiguration(directory string) error {
	return errors.Join(writePublicGPUPolicy(directory), writePublicNFD(directory))
}

func writePublicGPUPolicy(directory string) error {
	var policy operatorConfiguration
	if exists, err := readGatherResource(directory, "gpu-must-gather/cluster_policy.yaml", &policy); err != nil || !exists {
		return err
	}
	if policy.Kind != "ClusterPolicy" || policy.APIVersion != gpov1.SchemeGroupVersion.String() {
		return errors.New("unexpected GPU ClusterPolicy type in must-gather")
	}
	return writePublicConfiguration(directory, "cluster_policy.yaml", publicResource(policy, reflect.TypeFor[gpov1.ClusterPolicySpec]()))
}

func writePublicNFD(directory string) error {
	var list struct {
		Items []operatorConfiguration `json:"items"`
	}
	if exists, err := readGatherResource(directory, "nfd-must-gather/nfd-resources/nodefeaturediscovery.yaml", &list); err != nil || !exists {
		return err
	}
	for i, item := range list.Items {
		if item.Kind != "NodeFeatureDiscovery" || item.APIVersion != nfdv1.GroupVersion.String() {
			return errors.New("unexpected NodeFeatureDiscovery type in must-gather")
		}
		list.Items[i] = publicResource(item, reflect.TypeFor[nfdv1.NodeFeatureDiscoverySpec]())
	}
	if len(list.Items) == 0 {
		return nil
	}
	return writePublicConfiguration(directory, "nodefeaturediscovery.yaml",
		map[string]any{"apiVersion": "v1", "kind": "List", "items": list.Items})
}

func readGatherResource(directory, name string, target any) (bool, error) {
	data, err := os.ReadFile(filepath.Join(directory, name))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return false, nil
	}
	if err := yaml.Unmarshal(data, target, useJSONNumbers); err != nil {
		return false, fmt.Errorf("invalid configuration in %s", name)
	}
	return true, nil
}

func useJSONNumbers(decoder *json.Decoder) *json.Decoder {
	decoder.UseNumber()
	return decoder
}

func writePublicConfiguration(directory, name string, resource any) error {
	data, err := yaml.Marshal(resource)
	if err != nil {
		return fmt.Errorf("cannot serialize %s", name)
	}
	directory = filepath.Join(directory, publicConfigurationDirectory)
	if err := os.MkdirAll(directory, 0755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(directory, name), data, 0644)
}

// Take field names from the typed APIs. Free-form maps and strings are private by default.
func publicFields(schema reflect.Type, values map[string]any) map[string]any {
	fields := make(map[string]any)
	for i := 0; i < schema.NumField(); i++ {
		field := schema.Field(i)
		if !field.IsExported() {
			continue
		}
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		fieldType := field.Type
		if fieldType.Kind() == reflect.Pointer {
			fieldType = fieldType.Elem()
		}
		if name == "" && field.Anonymous {
			if fieldType.Kind() == reflect.Struct {
				maps.Copy(fields, publicFields(fieldType, values))
			}
			continue
		}
		if value, exists := values[name]; name != "" && name != "-" && exists {
			fields[name] = publicValue(name, fieldType, value)
		}
	}
	return fields
}

func publicValue(name string, schema reflect.Type, value any) any {
	if value == nil {
		return nil
	}
	if schema.Kind() == reflect.Pointer {
		schema = schema.Elem()
	}
	if schema == reflect.TypeFor[intstr.IntOrString]() {
		if text, ok := value.(string); ok && publicPercent.MatchString(text) {
			return text
		}
		if number, ok := value.(json.Number); ok {
			return number
		}
	}
	//nolint:exhaustive // Kinds outside the public data types below are redacted.
	switch schema.Kind() {
	case reflect.Struct:
		if object, ok := value.(map[string]any); ok {
			return publicFields(schema, object)
		}
	case reflect.Slice, reflect.Array:
		if items, ok := value.([]any); ok {
			result := make([]any, len(items))
			for i, item := range items {
				result[i] = publicValue(name, schema.Elem(), item)
			}
			return result
		}
	case reflect.Bool:
		if flag, ok := value.(bool); ok {
			return flag
		}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Float32, reflect.Float64:
		if number, ok := value.(json.Number); ok {
			return number
		}
	case reflect.String:
		if text, ok := value.(string); ok {
			return publicString(name, text)
		}
	}
	return redacted
}

func publicString(name, value string) string {
	if value == "" || slices.Contains(publicLiterals, value) {
		return value
	}
	if len(value) > 200 {
		return redacted
	}
	host, _, _ := strings.Cut(value, "/")
	switch name {
	case "repository":
		if slices.Contains(publicRegistries, host) && publicImage.MatchString(value) {
			return value
		}
	case "image":
		if publicImage.MatchString(value) && (!strings.Contains(host, ".") || slices.Contains(publicRegistries, host)) {
			return value
		}
	case "version":
		if publicVersion.MatchString(value) {
			return value
		}
	case "maxUnavailable", "maxSurge":
		if publicPercent.MatchString(value) {
			return value
		}
	}
	return redacted
}

func publicRDMAConfig(config string) string {
	var input struct {
		ConfigList []struct {
			ResourceName string          `json:"resourceName"`
			RdmaHcaMax   int             `json:"rdmaHcaMax"`
			Selectors    json.RawMessage `json:"selectors"`
		} `json:"configList"`
	}
	if err := json.Unmarshal([]byte(config), &input); err != nil || input.ConfigList == nil {
		return redacted
	}
	resources := make([]map[string]any, 0, len(input.ConfigList))
	for _, resource := range input.ConfigList {
		name := resource.ResourceName
		if !slices.Contains([]string{"rdma_shared_device_eth", "rdma_shared_device_ib"}, name) {
			name = redacted
		}
		entry := map[string]any{"resourceName": name, "rdmaHcaMax": resource.RdmaHcaMax}
		if len(resource.Selectors) != 0 {
			entry["selectors"] = redacted
		}
		resources = append(resources, entry)
	}
	data, err := json.Marshal(map[string]any{"configList": resources})
	if err != nil {
		return redacted
	}
	return string(data)
}
