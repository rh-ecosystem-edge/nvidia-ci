package operatoryaml

import (
	"encoding/json"
	"strings"

	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/validation"
)

// A nil leaf permits scalars and lists of scalars. Maps and lists of objects
// require a nested allowlist.
type fields map[string]fields

func scalars(names ...string) fields {
	result := make(fields, len(names))
	for _, name := range names {
		result[name] = nil
	}
	return result
}

func project(object map[string]any, allowed fields) map[string]any {
	result := make(map[string]any)
	for name, children := range allowed {
		if value := projectValue(object[name], children); value != nil {
			result[name] = value
		}
	}
	return result
}

func projectValue(value any, allowed fields) any {
	switch value := value.(type) {
	case string, bool, int64, float64, json.Number:
		if allowed == nil {
			return value
		}
	case map[string]any:
		if len(allowed) != 0 {
			return project(value, allowed)
		}
	case []any:
		result := make([]any, 0, len(value))
		for _, element := range value {
			if selected := projectValue(element, allowed); selected != nil {
				result = append(result, selected)
			}
		}
		return result
	}
	return nil
}

func cniConfigFields() fields {
	plugin := scalars("cniVersion", "name", "type", "master", "mode", "mtu", "vlan", "link_state", "spoofchk", "trust")
	plugin["ipam"] = ipamFields
	chain := make(fields, len(plugin)+1)
	for key, value := range plugin {
		chain[key] = value
	}
	chain["plugins"] = plugin
	return chain
}

func (projection resourceProjection) publicObject(object unstructured.Unstructured, configKey string) map[string]any {
	result := project(object.Object, projection.allowed)
	result["apiVersion"] = object.GetAPIVersion()
	result["kind"] = projection.kind
	meta, _, _ := unstructured.NestedMap(object.Object, "metadata")
	result["metadata"] = project(meta, identity)

	switch projection.kind {
	case "NicClusterPolicy":
		copyConfig(object.Object, result, rdmaFields, "spec", "rdmaSharedDevicePlugin", "config")
	case "NetworkAttachmentDefinition":
		copyConfig(object.Object, result, cniConfigFields(), "spec", "config")
	case "MacvlanNetwork", "IPoIBNetwork", "SriovNetwork":
		copyConfig(object.Object, result, ipamFields, "spec", "ipam")
	case "ConfigMap":
		copyConfigMap(object.Object, result, configKey)
	case "Pod":
		copyContainerResources(object.Object, result, "spec")
	case "DaemonSet":
		copyContainerResources(object.Object, result, "spec", "template", "spec")
	}
	return result
}

func copyContainerResources(source, result map[string]any, spec ...string) {
	for _, key := range []string{"containers", "initContainers"} {
		path := append(spec, key)
		containers, _, _ := unstructured.NestedSlice(source, path...)
		if containers == nil {
			continue
		}
		projected := make([]any, 0, len(containers))
		for _, item := range containers {
			raw, ok := item.(map[string]any)
			if !ok {
				continue
			}
			clean := project(raw, container)
			for _, field := range []string{"requests", "limits"} {
				values, _, _ := unstructured.NestedStringMap(raw, "resources", field)
				if selected := deviceQuantities(values); len(selected) != 0 {
					_ = unstructured.SetNestedStringMap(clean, selected, "resources", field)
				}
			}
			projected = append(projected, clean)
		}
		_ = unstructured.SetNestedSlice(result, projected, path...)
	}
}

func deviceQuantities(values map[string]string) map[string]string {
	selected := make(map[string]string)
	for name, value := range values {
		if name != "nvidia.com/gpu" && !strings.HasPrefix(name, "nvidia.com/mig-") &&
			!strings.HasPrefix(name, "rdma/rdma_shared_device_") && name != "openshift.io/sriovlegacy" {
			continue
		}
		if _, err := resource.ParseQuantity(value); err == nil && len(validation.IsQualifiedName(name)) == 0 {
			selected[name] = value
		}
	}
	return selected
}

func copyConfig(source, result map[string]any, allowed fields, path ...string) {
	raw, _, _ := unstructured.NestedString(source, path...)
	var parsed map[string]any
	if json.Unmarshal([]byte(raw), &parsed) != nil {
		return
	}
	data, err := json.Marshal(project(parsed, allowed))
	if err == nil {
		_ = unstructured.SetNestedField(result, string(data), path...)
	}
}
