package operatoryaml

import (
	"encoding/json"
	"strings"

	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/validation"
)

// Each leaf permits only scalars. Maps and arrays of objects require their own field list.
type fields map[string]fields

func scalars(names ...string) fields {
	result := make(fields, len(names))
	for _, name := range names {
		result[name] = nil
	}
	return result
}

var (
	identity  = scalars("name", "namespace", "generation", "resourceVersion", "creationTimestamp")
	condition = scalars("type", "status", "reason", "observedGeneration", "lastTransitionTime")
	component = scalars("enabled", "repository", "image", "version", "imagePullPolicy", "imagePullSecrets")
	container = fields{"name": nil, "image": nil, "imagePullPolicy": nil,
		"resources": {"claims": scalars("name", "request")}}
	runtime  = scalars("name", "image", "imageID", "ready", "restartCount", "started")
	workload = fields{"nodeName": nil, "runtimeClassName": nil, "hostNetwork": nil,
		"imagePullSecrets": scalars("name"), "resourceClaims": scalars("name", "resourceClaimName", "resourceClaimTemplateName")}
	claimRequests = fields{"devices": {"requests": {"name": nil, "exactly": scalars("deviceClassName", "count", "allocationMode"),
		"firstAvailable": scalars("name", "deviceClassName", "count", "allocationMode")}}}
	publicFields = map[string]fields{
		"ClusterPolicy": {"spec": {"driver": {"enabled": nil, "repository": nil, "image": nil, "version": nil,
			"imagePullSecrets": nil, "kernelModuleType": nil, "usePrecompiled": nil, "useNvidiaDriverCRD": nil,
			"rdma": scalars("enabled", "useHostMofed"), "upgradePolicy": scalars("autoUpgrade")},
			"daemonsets": {"rollingUpdate": scalars("maxUnavailable")}, "mig": scalars("strategy"), "migManager": {"enabled": nil,
				"config": scalars("name", "default")}, "devicePlugin": {"enabled": nil, "image": nil,
				"config": scalars("name", "default")}, "toolkit": component, "gfd": component,
			"dcgm": component, "dcgmExporter": component, "operator": scalars("defaultRuntime", "runtimeClass")},
			"status": {"state": nil, "conditions": condition}},
		"NVIDIADriver": {"spec": {"driverType": nil, "repository": nil, "image": nil, "version": nil, "imagePullSecrets": nil,
			"kernelModuleType": nil, "usePrecompiled": nil, "rdma": scalars("enabled", "useHostMofed")},
			"status": {"state": nil, "conditions": condition}},
		"GPUCluster": {"spec": {"featureGates": scalars("DynamicMIG"),
			"draDriver": {"enabled": nil, "featureGates": scalars("DynamicMIG"), "kubeletPlugin": {"featureGates": scalars("DynamicMIG")}}},
			"status": {"state": nil, "conditions": condition}},
		"NicClusterPolicy":            {"spec": nicPolicyFields(), "status": nicPolicyStatus()},
		"Subscription":                {"spec": scalars("name", "channel", "source", "sourceNamespace", "installPlanApproval"), "status": scalars("installedCSV", "currentCSV", "state")},
		"ClusterServiceVersion":       {"spec": scalars("version", "replaces"), "status": {"phase": nil, "reason": nil, "conditions": condition}},
		"NodeFeatureDiscovery":        {"spec": scalars("operand", "instance"), "status": {"conditions": condition}},
		"DaemonSet":                   {"spec": {"template": {"spec": workload}}, "status": scalars("desiredNumberScheduled", "numberReady", "numberAvailable", "observedGeneration")},
		"Pod":                         {"spec": workload, "status": {"phase": nil, "conditions": condition, "containerStatuses": runtime, "initContainerStatuses": runtime}},
		"MacvlanNetwork":              {"spec": scalars("master", "mode", "mtu", "networkNamespace", "resourceName"), "status": {"conditions": condition}},
		"IPoIBNetwork":                {"spec": scalars("master", "mtu", "networkNamespace"), "status": {"conditions": condition}},
		"SriovNetwork":                {"spec": scalars("resourceName", "networkNamespace", "vlan", "vlanQoS", "spoofChk", "trust", "linkState")},
		"NetworkAttachmentDefinition": {},
		"ConfigMap":                   {},
		"ResourceClaimTemplate":       {"spec": {"spec": claimRequests}},
		"ResourceClaim":               {"spec": claimRequests, "status": {"allocation": {"devices": {"results": scalars("request", "driver", "pool", "device")}}}},
		"ComputeDomain":               {"spec": {"numNodes": nil, "channel": {"resourceClaimTemplate": scalars("name")}}, "status": {"status": nil, "conditions": condition}},
	}
)

func nicPolicyFields() fields {
	return fields{"ofedDriver": {"repository": nil, "image": nil, "version": nil, "imagePullSecrets": nil,
		"forcePrecompiled": nil, "terminationGracePeriodSeconds": nil}, "rdmaSharedDevicePlugin": component,
		"sriovDevicePlugin": component, "ibKubernetes": component, "nicFeatureDiscovery": component,
		"secondaryNetwork": {"multus": component, "cniPlugins": component, "ipoib": component}}
}

func nicPolicyStatus() fields {
	return fields{"state": nil, "conditions": condition, "appliedStates": scalars("name", "state")}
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

var (
	ipamFields = scalars("type", "range", "subnet", "rangeStart", "rangeEnd", "gateway", "exclude", "poolName")
	rdmaFields = fields{"configList": {"resourceName": nil, "rdmaHcaMax": nil,
		"selectors": scalars("vendors", "deviceIDs", "drivers", "ifNames", "linkTypes", "pciAddresses")}}
)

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

func publicObject(object unstructured.Unstructured, configKey string) map[string]any {
	result := project(object.Object, publicFields[object.GetKind()])
	result["apiVersion"] = object.GetAPIVersion()
	result["kind"] = object.GetKind()
	meta, _, _ := unstructured.NestedMap(object.Object, "metadata")
	result["metadata"] = project(meta, identity)

	switch object.GetKind() {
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
