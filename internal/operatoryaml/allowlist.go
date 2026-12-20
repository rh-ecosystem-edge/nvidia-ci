package operatoryaml

import (
	"slices"

	"k8s.io/apimachinery/pkg/runtime/schema"
)

type resourceProjection struct {
	kind      string
	allowed   fields
	labInputs []string
	config    *embeddedJSON
}

//nolint:goconst // Keep the Kubernetes field names and API identities explicit for review.
var (
	identity  = scalars("name", "namespace", "generation", "resourceVersion", "creationTimestamp")
	condition = scalars("type", "status", "reason", "observedGeneration", "lastTransitionTime")
	// Pull-secret references are unnecessary in public snapshots.
	component = scalars("enabled", "repository", "image", "version", "imagePullPolicy")
	rdma      = scalars("enabled", "useHostMofed")

	conditionStatus = fields{"conditions": condition}
	policyStatus    = fields{"state": nil, "conditions": condition}
	deviceConfig    = scalars("name", "default")

	clusterPolicyFields = fields{
		"spec": {
			"driver": {
				"enabled":            nil,
				"repository":         nil,
				"image":              nil,
				"version":            nil,
				"kernelModuleType":   nil,
				"usePrecompiled":     nil,
				"useNvidiaDriverCRD": nil,
				"rdma":               rdma,
				"upgradePolicy":      scalars("autoUpgrade"),
			},
			"daemonsets": {"rollingUpdate": scalars("maxUnavailable")},
			"mig":        scalars("strategy"),
			"migManager": {
				"enabled": nil,
				"config":  deviceConfig,
			},
			"devicePlugin": {
				"enabled": nil,
				"image":   nil,
				"config":  deviceConfig,
			},
			"toolkit":      component,
			"gfd":          component,
			"dcgm":         component,
			"dcgmExporter": component,
			"operator":     scalars("defaultRuntime", "runtimeClass"),
		},
		"status": policyStatus,
	}

	nvidiaDriverFields = fields{
		"spec": {
			"driverType":       nil,
			"repository":       nil,
			"image":            nil,
			"version":          nil,
			"kernelModuleType": nil,
			"usePrecompiled":   nil,
			"rdma":             rdma,
		},
		"status": policyStatus,
	}

	dynamicMIG = scalars("DynamicMIG")

	gpuClusterFields = fields{
		"spec": {
			"featureGates": dynamicMIG,
			"draDriver": {
				"enabled":       nil,
				"featureGates":  dynamicMIG,
				"kubeletPlugin": {"featureGates": dynamicMIG},
			},
		},
		"status": policyStatus,
	}

	nicClusterPolicyFields = fields{
		"spec": {
			"ofedDriver": {
				"repository":                    nil,
				"image":                         nil,
				"version":                       nil,
				"forcePrecompiled":              nil,
				"terminationGracePeriodSeconds": nil,
			},
			"rdmaSharedDevicePlugin": component,
			"sriovDevicePlugin":      component,
			"ibKubernetes":           component,
			"nicFeatureDiscovery":    component,
			"secondaryNetwork": {
				"multus":     component,
				"cniPlugins": component,
				"ipoib":      component,
			},
		},
		"status": {
			"state":         nil,
			"conditions":    condition,
			"appliedStates": scalars("name", "state"),
		},
	}

	subscriptionFields = fields{
		"spec":   scalars("name", "channel", "source", "sourceNamespace", "installPlanApproval", "startingCSV"),
		"status": scalars("installedCSV", "currentCSV", "state"),
	}

	csvFields = fields{
		"spec": scalars("version", "replaces"),
		"status": {
			"phase":      nil,
			"reason":     nil,
			"conditions": condition,
		},
	}

	nfdFields = fields{
		"spec":   scalars("operand", "instance"),
		"status": conditionStatus,
	}

	container = fields{
		"name":            nil,
		"image":           nil,
		"imagePullPolicy": nil,
		"resources":       {"claims": scalars("name", "request")},
	}

	containerStatus = scalars("name", "image", "imageID", "ready", "restartCount", "started")

	workload = fields{
		"runtimeClassName": nil,
		"hostNetwork":      nil,
		"resourceClaims":   scalars("name", "resourceClaimName", "resourceClaimTemplateName"),
	}

	daemonSetFields = fields{
		"spec":   {"template": {"spec": workload}},
		"status": scalars("desiredNumberScheduled", "numberReady", "numberAvailable", "observedGeneration"),
	}

	podFields = fields{
		"spec": workload,
		"status": {
			"phase":                 nil,
			"conditions":            condition,
			"containerStatuses":     containerStatus,
			"initContainerStatuses": containerStatus,
		},
	}

	macvlanFields = fields{
		"spec":   scalars("mode", "mtu", "resourceName"),
		"status": conditionStatus,
	}

	ipoibFields = fields{
		"spec":   scalars("mtu"),
		"status": conditionStatus,
	}

	sriovFields = fields{
		"spec": scalars("resourceName", "spoofChk", "trust", "linkState"),
	}

	claimRequests = fields{
		"devices": {
			"requests": {
				"name":           nil,
				"exactly":        scalars("deviceClassName", "count", "allocationMode"),
				"firstAvailable": scalars("name", "deviceClassName", "count", "allocationMode"),
			},
		},
	}

	resourceClaimTemplateFields = fields{"spec": {"spec": claimRequests}}

	resourceClaimFields = fields{
		"spec": claimRequests,
		"status": {
			"allocation": {
				"devices": {
					"results": scalars("request", "driver"),
				},
			},
		},
	}

	computeDomainFields = fields{
		"spec": {
			"numNodes": nil,
			"channel":  {"resourceClaimTemplate": scalars("name")},
		},
		"status": {
			"status":     nil,
			"conditions": condition,
		},
	}

	ipamFields = scalars("type")
	ipamInputs = []string{"range", "subnet", "rangeStart", "rangeEnd", "gateway", "exclude", "poolName", "ranges", "addresses", "routes"}
	cniInputs  = slices.Concat([]string{"master", "vlan"}, prefixedPaths("ipam", ipamInputs))
	ipamConfig = embeddedJSON{path: "spec.ipam", allowed: ipamFields, labInputs: ipamInputs}
	cniConfig  = embeddedJSON{
		path:      "spec.config",
		allowed:   cniConfigFields(),
		labInputs: slices.Concat(cniInputs, prefixedPaths("plugins[]", cniInputs)),
	}
	rdmaConfig = embeddedJSON{
		path: "spec.rdmaSharedDevicePlugin.config",
		allowed: fields{
			"configList": {
				"resourceName": nil,
				"rdmaHcaMax":   nil,
				"selectors":    scalars("vendors", "deviceIDs", "drivers", "linkTypes"),
			},
		},
		labInputs: []string{"configList[].selectors.ifNames", "configList[].selectors.pciAddresses"},
	}
	networkInputs = []string{"spec.master", "spec.networkNamespace"}

	resourceProjections = map[schema.GroupVersionResource]resourceProjection{
		{Group: "nvidia.com", Version: "v1", Resource: "clusterpolicies"}: {
			kind: "ClusterPolicy", allowed: clusterPolicyFields,
			labInputs: []string{
				"spec.driver.imagePullSecrets",
				"spec.toolkit.imagePullSecrets",
				"spec.gfd.imagePullSecrets",
				"spec.dcgm.imagePullSecrets",
				"spec.dcgmExporter.imagePullSecrets",
			},
		},
		{Group: "nvidia.com", Version: "v1alpha1", Resource: "nvidiadrivers"}: {
			kind: "NVIDIADriver", allowed: nvidiaDriverFields,
			labInputs: []string{"spec.imagePullSecrets"},
		},
		{Group: "nvidia.com", Version: "v1alpha1", Resource: "gpuclusters"}: {
			kind: "GPUCluster", allowed: gpuClusterFields,
		},
		{Group: "mellanox.com", Version: "v1alpha1", Resource: "nicclusterpolicies"}: {
			kind: "NicClusterPolicy", allowed: nicClusterPolicyFields, config: &rdmaConfig,
			labInputs: []string{
				"spec.ofedDriver.imagePullSecrets",
				"spec.rdmaSharedDevicePlugin.imagePullSecrets",
				"spec.sriovDevicePlugin.imagePullSecrets",
				"spec.ibKubernetes.imagePullSecrets",
				"spec.nicFeatureDiscovery.imagePullSecrets",
				"spec.secondaryNetwork.multus.imagePullSecrets",
				"spec.secondaryNetwork.cniPlugins.imagePullSecrets",
				"spec.secondaryNetwork.ipoib.imagePullSecrets",
			},
		},
		{Group: "operators.coreos.com", Version: "v1alpha1", Resource: "subscriptions"}: {
			kind: "Subscription", allowed: subscriptionFields,
		},
		{Group: "operators.coreos.com", Version: "v1alpha1", Resource: "catalogsources"}: {
			kind: "CatalogSource", allowed: fields{"spec": scalars("sourceType", "image")},
		},
		{Group: "operators.coreos.com", Version: "v1", Resource: "operatorgroups"}: {
			kind: "OperatorGroup", allowed: fields{"spec": scalars("targetNamespaces", "upgradeStrategy")},
		},
		{Group: "operators.coreos.com", Version: "v1alpha1", Resource: "clusterserviceversions"}: {
			kind: "ClusterServiceVersion", allowed: csvFields,
		},
		{Group: "nfd.openshift.io", Version: "v1", Resource: "nodefeaturediscoveries"}: {
			kind: "NodeFeatureDiscovery", allowed: nfdFields,
		},
		{Group: "apps", Version: "v1", Resource: "daemonsets"}: {
			kind: "DaemonSet", allowed: daemonSetFields,
			labInputs: []string{"spec.template.spec.imagePullSecrets"},
		},
		{Version: "v1", Resource: "pods"}: {
			kind: "Pod", allowed: podFields,
			labInputs: []string{"spec.imagePullSecrets"},
		},
		{Version: "v1", Resource: "namespaces"}: {kind: "Namespace"},
		{Group: "mellanox.com", Version: "v1alpha1", Resource: "macvlannetworks"}: {
			kind: "MacvlanNetwork", allowed: macvlanFields, config: &ipamConfig,
			labInputs: networkInputs,
		},
		{Group: "mellanox.com", Version: "v1alpha1", Resource: "ipoibnetworks"}: {
			kind: "IPoIBNetwork", allowed: ipoibFields, config: &ipamConfig,
			labInputs: networkInputs,
		},
		{Group: "sriovnetwork.openshift.io", Version: "v1", Resource: "sriovnetworks"}: {
			kind: "SriovNetwork", allowed: sriovFields, config: &ipamConfig,
			labInputs: []string{"spec.networkNamespace", "spec.vlan", "spec.vlanQoS"},
		},
		{Group: "k8s.cni.cncf.io", Version: "v1", Resource: "network-attachment-definitions"}: {
			kind: "NetworkAttachmentDefinition", config: &cniConfig,
		},
		{Version: "v1", Resource: "configmaps"}: {kind: "ConfigMap"},
		{Group: "resource.k8s.io", Version: "v1", Resource: "resourceclaimtemplates"}: {
			kind: "ResourceClaimTemplate", allowed: resourceClaimTemplateFields,
		},
		{Group: "resource.k8s.io", Version: "v1", Resource: "resourceclaims"}: {
			kind: "ResourceClaim", allowed: resourceClaimFields,
		},
		{Group: "resource.nvidia.com", Version: "v1beta1", Resource: "computedomains"}: {
			kind: "ComputeDomain", allowed: computeDomainFields,
		},
	}
)
