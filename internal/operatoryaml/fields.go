package operatoryaml

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/validation"
)

// A nil leaf permits scalars and lists of scalars. Maps and lists of objects
// require a nested allowlist.
type fields map[string]fields

type embeddedJSON struct {
	path      string
	allowed   fields
	labInputs []string
}

const (
	registryHost = `(?:[a-zA-Z0-9-]+(?:\.[a-zA-Z0-9-]+)*|\[[a-fA-F0-9:]+\])(?::[0-9]{1,5})?`
	imagePart    = `[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*`
	imageName    = `(?:` + registryHost + `/)?` + imagePart + `(?:/` + imagePart + `)*`
	imageTag     = `[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,127}`
	imageDigest  = `(?:sha256:[a-f0-9]{64}|sha384:[a-f0-9]{96}|sha512:[a-f0-9]{128})`
	imageRef     = imageName + `(?::` + imageTag + `)?(?:@` + imageDigest + `)?`
)

// Validate image fields before writing them to public artifacts. Runtime
// prefixes are allowed only on image IDs. Version also covers OLM semver.
//
//nolint:goconst // Match the field names declared in the public projections.
var imageFields = map[string]*regexp.Regexp{
	"repository": regexp.MustCompile(`^(?:` + registryHost + `|` + imageName + `)$`),
	"image":      regexp.MustCompile(`^` + imageRef + `$`),
	"version":    regexp.MustCompile(`^(?:` + imageTag + `(?:\+[a-zA-Z0-9.-]+)?|` + imageDigest + `)$`),
	"imageID":    regexp.MustCompile(`^(?:(?:docker-pullable|docker|cri-o|containerd)://)?(?:` + imageRef + `|` + imageDigest + `)$`),
}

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
		value := object[name]
		if pattern := imageFields[name]; pattern != nil {
			ref, ok := value.(string)
			if !ok || !pattern.MatchString(ref) {
				continue
			}
		}
		if selected := projectValue(value, children); selected != nil {
			result[name] = selected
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
	plugin := scalars("cniVersion", "name", "type", "mode", "mtu", "link_state", "spoofchk", "trust")
	plugin["ipam"] = ipamFields
	chain := make(fields, len(plugin)+1)
	for key, value := range plugin {
		chain[key] = value
	}
	chain["plugins"] = plugin
	return chain
}

func (projection resourceProjection) publicObject(object unstructured.Unstructured, configKey string) (map[string]any, []string) {
	result := project(object.Object, projection.allowed)
	result["apiVersion"] = object.GetAPIVersion()
	result["kind"] = projection.kind
	meta, _, _ := unstructured.NestedMap(object.Object, "metadata")
	result["metadata"] = project(meta, identity)

	inputs := configuredLabInputs(object.Object, projection.labInputs)
	if projection.config != nil {
		inputs = append(inputs, projection.config.copy(object.Object, result)...)
	}
	switch projection.kind {
	case "ConfigMap":
		copyConfigMap(object.Object, result, configKey)
	case "Pod":
		copyContainerResources(object.Object, result, "spec")
	case "DaemonSet":
		copyContainerResources(object.Object, result, "spec", "template", "spec")
	}
	return result, inputs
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

func (config embeddedJSON) copy(source, result map[string]any) []string {
	path := strings.Split(config.path, ".")
	raw, _, err := unstructured.NestedString(source, path...)
	if raw == "" && err == nil {
		return nil
	}
	var parsed map[string]any
	if err != nil || json.Unmarshal([]byte(raw), &parsed) != nil || parsed == nil {
		// A lab must supply the whole field when we cannot project its contents.
		return []string{config.path}
	}
	data, err := json.Marshal(project(parsed, config.allowed))
	if err != nil || unstructured.SetNestedField(result, string(data), path...) != nil {
		return []string{config.path}
	}
	return prefixedPaths(config.path, configuredLabInputs(parsed, config.labInputs))
}

func prefixedPaths(prefix string, paths []string) []string {
	result := make([]string, 0, len(paths))
	for _, path := range paths {
		result = append(result, prefix+"."+path)
	}
	return result
}

// Lab input paths are declared alongside the allowlist. Only paths with a
// configured value are reported, and the index contains the path alone.
func configuredLabInputs(source map[string]any, paths []string) []string {
	var inputs []string
	for _, path := range paths {
		if hasConfiguredValue(source, strings.Split(path, ".")) {
			inputs = append(inputs, path)
		}
	}
	return inputs
}

func hasConfiguredValue(value any, path []string) bool {
	switch value := value.(type) {
	case map[string]any:
		if len(path) == 0 {
			return len(value) > 0
		}
		return hasConfiguredValue(value[strings.TrimSuffix(path[0], "[]")], path[1:])
	case []any:
		if len(path) == 0 {
			return len(value) > 0
		}
		return slices.ContainsFunc(value, func(item any) bool { return hasConfiguredValue(item, path) })
	case string:
		return len(path) == 0 && value != ""
	default:
		return len(path) == 0 && value != nil
	}
}
