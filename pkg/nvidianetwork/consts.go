package nvidianetwork

const (
	// Label is the Ginkgo label for NVIDIA Network Operator tests.
	Label = "nno"

	// LogLevel is the custom log level for Network Operator helpers.
	LogLevel = 90

	NetworkLabel                           = "feature.node.kubernetes.io/pci-15b3.present"
	Namespace                              = "nvidia-network-operator"
	OperatorGroupName                      = "nno-og"
	DeploymentName                         = "nvidia-network-operator-controller-manager"
	SubscriptionName                       = "nno-subscription"
	Package                                = "nvidia-network-operator"
	CatalogSourceDefault                   = "certified-operators"
	NicClusterPolicyName                   = "nic-cluster-policy"
	MacvlanNetworkNameDefault              = "rdmashared-net"
	IPoIBNetworkNameDefault                = "example-ipoibnetwork"
	DefaultMasterBundleImage               = "registry.gitlab.com/nvidia/kubernetes/network-operator/staging/network-operator-bundle:main-latest"
	MellanoxEthernetInterfaceNameDefault   = "ens1f0np0"
	MellanoxInfinibandInterfaceNameDefault = "ibs1f1"
)
