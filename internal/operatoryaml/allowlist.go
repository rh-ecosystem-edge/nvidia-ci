package operatoryaml

type resourceProjection struct {
	kind    string
	allowed fields
}

var (
	identity  = scalars("name", "namespace", "generation", "resourceVersion", "creationTimestamp")
	condition = scalars("type", "status", "reason", "observedGeneration", "lastTransitionTime")
	component = scalars("enabled", "repository", "image", "version", "imagePullPolicy", "imagePullSecrets")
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
				"imagePullSecrets":   nil,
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
			"imagePullSecrets": nil,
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
				"imagePullSecrets":              nil,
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
		"spec":   scalars("name", "channel", "source", "sourceNamespace", "installPlanApproval"),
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

	runtime = scalars("name", "image", "imageID", "ready", "restartCount", "started")

	workload = fields{
		"nodeName":         nil,
		"runtimeClassName": nil,
		"hostNetwork":      nil,
		"imagePullSecrets": scalars("name"),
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
			"containerStatuses":     runtime,
			"initContainerStatuses": runtime,
		},
	}

	macvlanFields = fields{
		"spec":   scalars("master", "mode", "mtu", "networkNamespace", "resourceName"),
		"status": conditionStatus,
	}

	ipoibFields = fields{
		"spec":   scalars("master", "mtu", "networkNamespace"),
		"status": conditionStatus,
	}

	sriovFields = fields{
		"spec": scalars("resourceName", "networkNamespace", "vlan", "vlanQoS", "spoofChk", "trust", "linkState"),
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
					"results": scalars("request", "driver", "pool", "device"),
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

	resourceProjections = map[string]resourceProjection{
		"clusterpolicies":                {"ClusterPolicy", clusterPolicyFields},
		"nvidiadrivers":                  {"NVIDIADriver", nvidiaDriverFields},
		"gpuclusters":                    {"GPUCluster", gpuClusterFields},
		"nicclusterpolicies":             {"NicClusterPolicy", nicClusterPolicyFields},
		"subscriptions":                  {"Subscription", subscriptionFields},
		"clusterserviceversions":         {"ClusterServiceVersion", csvFields},
		"nodefeaturediscoveries":         {"NodeFeatureDiscovery", nfdFields},
		"daemonsets":                     {"DaemonSet", daemonSetFields},
		"pods":                           {"Pod", podFields},
		"macvlannetworks":                {"MacvlanNetwork", macvlanFields},
		"ipoibnetworks":                  {"IPoIBNetwork", ipoibFields},
		"sriovnetworks":                  {"SriovNetwork", sriovFields},
		"network-attachment-definitions": {"NetworkAttachmentDefinition", nil},
		"configmaps":                     {"ConfigMap", nil},
		"resourceclaimtemplates":         {"ResourceClaimTemplate", resourceClaimTemplateFields},
		"resourceclaims":                 {"ResourceClaim", resourceClaimFields},
		"computedomains":                 {"ComputeDomain", computeDomainFields},
	}

	ipamFields = scalars("type", "range", "subnet", "rangeStart", "rangeEnd", "gateway", "exclude", "poolName")

	rdmaFields = fields{
		"configList": {
			"resourceName": nil,
			"rdmaHcaMax":   nil,
			"selectors":    scalars("vendors", "deviceIDs", "drivers", "ifNames", "linkTypes", "pciAddresses"),
		},
	}
)
