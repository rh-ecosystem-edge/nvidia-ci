package nvidianetwork

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/rh-ecosystem-edge/nvidia-ci/internal/get"

	"github.com/rh-ecosystem-edge/nvidia-ci/internal/inittools"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/nvidianetworkconfig"
	rdmatest "github.com/rh-ecosystem-edge/nvidia-ci/internal/rdma"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/testenv"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/deployment"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/nfdcheck"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/operatorconfig"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"

	"github.com/golang/glog"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	. "github.com/rh-ecosystem-edge/nvidia-ci/pkg/global"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/namespace"

	"github.com/operator-framework/api/pkg/operators/v1alpha1"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/check"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/deploy"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/networkparams"
	internalNFD "github.com/rh-ecosystem-edge/nvidia-ci/internal/nfd"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/tsparams"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/wait"
	nfd "github.com/rh-ecosystem-edge/nvidia-ci/pkg/nfd"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/nodes"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/nvidianetwork"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/olm"
)

var (
	ofedDigestPattern = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)

	nfdInstance = operatorconfig.NewCustomConfig()

	WorkerNodeSelector = map[string]string{
		inittools.GeneralConfig.WorkerLabel: "",
		nvidiaNetworkLabel:                  trueStr,
	}

	// NvidiaNetworkConfig provides access to general configuration parameters.
	nvidiaNetworkConfig *nvidianetworkconfig.NvidiaNetworkConfig
	nfdConfig           *internalNFD.NFDConfig
	CatalogSource                         = UndefinedValue
	SubscriptionChannel                   = UndefinedValue
	InstallPlanApproval v1alpha1.Approval = "Automatic"

	networkOperatorUpgradeToChannel      = UndefinedValue
	cleanupAfterTest                bool = true
	deployFromBundle                bool = false
	networkOperatorBundleImage           = ""
	clusterArchitecture                  = UndefinedValue

	CustomCatalogSource = UndefinedValue

	createNNOCustomCatalogsource  bool = false
	CustomCatalogsourceIndexImage      = UndefinedValue

	rdmaWorkloadNamespace = UndefinedValue
	rdmaLinkType          = UndefinedValue
	rdmaMlxDevice         = UndefinedValue
	rdmaClientHostname    = UndefinedValue
	rdmaServerHostname    = UndefinedValue
	// rdmaTestImage              = UndefinedValue
	rdmaNetworkType      = "shared-device"
	rdmaGPUDirect   bool = false

	mellanoxEthernetInterfaceName   = UndefinedValue
	mellanoxInfinibandInterfaceName = UndefinedValue

	macvlanNetworkName        = UndefinedValue
	macvlanNetworkIPAMRange   = UndefinedValue
	macvlanNetworkIPAMGateway = UndefinedValue

	ipoibNetworkName           = UndefinedValue
	ipoibNetworkIPAMRange      = UndefinedValue
	ipoibNetworkIPAMExcludeIP1 = UndefinedValue
	ipoibNetworkIPAMExcludeIP2 = UndefinedValue

	ofedDriverVersion    = UndefinedValue
	ofedDriverRepository = UndefinedValue
	ofedDriverImage      = UndefinedValue

	nnoDeploymentSkipReason   string
	precompiledOFEDSkipped    bool
	precompiledOFEDSkipReason string

	currentOCPVersion    string
	currentNNOCSVVersion string
	nnoStepChecks        = map[string]string{}
	nnoStepMetrics       = map[string]float64{}
	nnoStepOFEDVersion   string
	nnoStepDefaultOFED   string
	nnoStepOFEDRepo      string
	nnoStepOFEDImage     string
	nnoStepOFEDImageID   string

	precompiledSelectionOutcome      = nnoReportStatusNotRun
	precompiledSelectionError        string
	precompiledSelectionKernel       string
	precompiledSelectionArchitecture string
	precompiledSelectionVersion      string
	precompiledSelectionPullSpec     string

	sriovNetworkName = UndefinedValue

	rdmaTestImage = UndefinedValue

	// Default image based on cluster architecture
	rdmaTestImageDefault = map[string]string{
		"amd64": "quay.io/wabouham/ecosys-nvidia/rdma-tools:0.0.3",
		"arm64": "quay.io/wabouham/ecosys-nvidia/rdma-tools-aarch64:0.0.3",
	}

	withCuda = "no"
)

const (
	nvidiaNetworkLabel                      = "feature.node.kubernetes.io/pci-15b3.present"
	networkOperatorDefaultMasterBundleImage = "registry.gitlab.com/nvidia/kubernetes/network-operator/staging/network-operator-bundle:main-latest"

	nnoNamespace                        = "nvidia-network-operator"
	nnoOperatorGroupName                = "nno-og"
	nnoDeployment                       = "nvidia-network-operator-controller-manager"
	nnoSubscriptionName                 = "nno-subscription"
	nnoSubscriptionNamespace            = "nvidia-network-operator"
	nnoCatalogSourceDefault             = "certified-operators"
	nnoCatalogSourceNamespace           = nfd.CatalogSourceNamespace
	nnoPackage                          = "nvidia-network-operator"
	nnoNicClusterPolicyName             = "nic-cluster-policy"
	nnoMacvlanNetworkNameDefault        = "rdmashared-net"
	nnoIPoIBNetworkNameDefault          = "example-ipoibnetwork"
	nnoCustomCatalogSourcePublisherName = "Red Hat"
	nnoCustomCatalogSourceDisplayName   = "Certified Operators Custom"

	mellanoxEthernetInterfaceNameDefault   = "ens1f0np0"
	mellanoxInfinibandInterfaceNameDefault = "ibs1f1"

	trueStr                  = "true"
	nnoPrecompiledDigestFile = "nno-precompiled-digest"
)

var _ = Describe("NNO", Ordered, Label(tsparams.LabelSuite), func() {

	var (
		deployBundle       deploy.Deploy
		deployBundleConfig deploy.BundleConfig
	)

	if mellanoxEthernetInterfaceName == "" {
		mellanoxEthernetInterfaceName = mellanoxEthernetInterfaceNameDefault
	}

	if mellanoxInfinibandInterfaceName == "" {
		mellanoxInfinibandInterfaceName = mellanoxEthernetInterfaceNameDefault
	}

	nvidiaNetworkConfig = nvidianetworkconfig.NewNvidiaNetworkConfig()
	nfdConfig, _ = internalNFD.NewNFDConfig()

	Context("DeployNNO", Label("deploy-nno-with-dtk"), func() {

		BeforeAll(func() {
			if nvidiaNetworkConfig.CleanupDriversOnly {
				Skip("driver cleanup does not run deployment or RDMA workload specs")
			}

			if nvidiaNetworkConfig.CatalogSource == "" {
				glog.V(networkparams.LogLevel).Infof("env variable NVIDIANETWORK_CATALOGSOURCE"+
					" is not set, using default NNO catalogsource '%s'", nnoCatalogSourceDefault)
				CatalogSource = nnoCatalogSourceDefault
			} else {
				CatalogSource = nvidiaNetworkConfig.CatalogSource
				glog.V(networkparams.LogLevel).Infof("NNO catalogsource now set to env variable "+
					"NVIDIANETWORK_CATALOGSOURCE value '%s'", CatalogSource)
			}

			if nvidiaNetworkConfig.SubscriptionChannel == "" {
				glog.V(networkparams.LogLevel).Infof("env variable NVIDIANETWORK_SUBSCRIPTION_CHANNEL" +
					" is not set, will deploy latest channel")
				SubscriptionChannel = UndefinedValue
			} else {
				SubscriptionChannel = nvidiaNetworkConfig.SubscriptionChannel
				glog.V(networkparams.LogLevel).Infof("NNO Subscription Channel now set to env variable "+
					"NVIDIANETWORK_SUBSCRIPTION_CHANNEL value '%s'", SubscriptionChannel)
			}

			// Preparation needs only the existing NNO, worker inventory and staging
			// credentials. It must not configure networks or install/clean up NFD.
			if nvidiaNetworkConfig.PreparePrecompiledOnly {
				inittools.ObserveWorkerKernels(testenv.NNOKernel, WorkerNodeSelector)
				sharedDir := os.Getenv("SHARED_DIR")
				Expect(sharedDir).NotTo(BeEmpty(), "preparation requires SHARED_DIR")
				for _, name := range []string{"nno-precompiled-pullspec", "skip-nno-precompiled", nnoPrecompiledDigestFile} {
					err := os.Remove(filepath.Join(sharedDir, name))
					if !errors.Is(err, os.ErrNotExist) {
						Expect(err).NotTo(HaveOccurred(), "cannot clear stale precompiled result %s", name)
					}
				}
				Expect(nvidiaNetworkConfig.UsePrecompiledOFED && nvidiaNetworkConfig.ReuseNNO).To(BeTrue(),
					"preparation requires precompiled selection and the existing NNO installation")
				Expect(nvidiaNetworkConfig.OfedDriverVersion).To(BeEmpty(), "preparation cannot use an OFED version override")
				Expect(nvidiaNetworkConfig.OfedDriverRepository).To(BeEmpty(), "preparation cannot use an OFED repository override")
				rdmaClientHostname = nvidiaNetworkConfig.RdmaClientHostname
				rdmaServerHostname = nvidiaNetworkConfig.RdmaServerHostname
				Expect(rdmaClientHostname).NotTo(BeEmpty(), "preparation requires the RDMA client hostname")
				Expect(rdmaServerHostname).NotTo(BeEmpty(), "preparation requires the RDMA server hostname")
				Expect(rdmaClientHostname).NotTo(Equal(rdmaServerHostname), "preparation requires two distinct RDMA workers")
				return
			}

			if nvidiaNetworkConfig.CleanupAfterTest {
				glog.V(networkparams.LogLevel).Infof("env variable NVIDIANETWORK_CLEANUP" +
					" is not set or is set to True, will cleanup resources after test case execution")
				cleanupAfterTest = true
			} else {
				cleanupAfterTest = nvidiaNetworkConfig.CleanupAfterTest
				glog.V(networkparams.LogLevel).Infof("Flag to cleanup after test is set to env variable "+
					"NVIDIANETWORK_CLEANUP value '%v'", cleanupAfterTest)
			}

			if nvidiaNetworkConfig.OfedDriverVersion == "" {
				glog.V(networkparams.LogLevel).Infof("env variable NVIDIANETWORK_OFED_DRIVER_VERSION" +
					" is not set, will use default ofed driver version from CSV alm-examples section")
				ofedDriverVersion = UndefinedValue
			} else {
				ofedDriverVersion = nvidiaNetworkConfig.OfedDriverVersion
				glog.V(networkparams.LogLevel).Infof("ofedDriverVersion is set to env variable "+
					"NVIDIANETWORK_OFED_DRIVER_VERSION value '%s'", ofedDriverVersion)
			}

			if nvidiaNetworkConfig.OfedDriverRepository == "" {
				glog.V(networkparams.LogLevel).Infof("env variable NVIDIANETWORK_OFED_REPOSITORY" +
					" is not set, will use default ofed driver repository from CSV alm-examples section")
				ofedDriverRepository = UndefinedValue
			} else {
				ofedDriverRepository = nvidiaNetworkConfig.OfedDriverRepository
				glog.V(networkparams.LogLevel).Infof("ofedDriverRepository is set to env variable "+
					"NVIDIANETWORK_OFED_REPOSITORY value '%s'", ofedDriverRepository)
			}

			if nvidiaNetworkConfig.OfedDriverPullSpec != "" {
				if !nvidiaNetworkConfig.UsePrecompiledOFED {
					Fail("NVIDIANETWORK_OFED_DRIVER_PULLSPEC requires NVIDIANETWORK_USE_PRECOMPILED_OFED=true")
				}
				if nvidiaNetworkConfig.OfedDriverVersion != "" || nvidiaNetworkConfig.OfedDriverRepository != "" {
					Fail("NVIDIANETWORK_OFED_DRIVER_PULLSPEC cannot be combined with NVIDIANETWORK_OFED_DRIVER_VERSION or NVIDIANETWORK_OFED_REPOSITORY")
				}
				glog.V(networkparams.LogLevel).Infof(
					"Using explicit precompiled DOCA/OFED request %s; catalog selection is bypassed",
					nvidiaNetworkConfig.OfedDriverPullSpec)
			} else if nvidiaNetworkConfig.UsePrecompiledOFED {
				glog.V(networkparams.LogLevel).Infof("env variable NVIDIANETWORK_USE_PRECOMPILED_OFED" +
					" is true, will select a kernel-matched precompiled DOCA/OFED image when OFED env vars are unset")
			}

			if nvidiaNetworkConfig.MacvlanNetworkName == "" {
				glog.V(networkparams.LogLevel).Infof("env variable NVIDIANETWORK_MACVLANNETWORK_NAME"+
					" is not set, will use default name '%s'", nnoMacvlanNetworkNameDefault)
				macvlanNetworkName = nnoMacvlanNetworkNameDefault
			} else {
				macvlanNetworkName = nvidiaNetworkConfig.MacvlanNetworkName
				glog.V(networkparams.LogLevel).Infof("macvlanNetworkName is set to env variable "+
					"NVIDIANETWORK_MACVLANNETWORK_NAME value '%s'", macvlanNetworkName)
			}

			if nvidiaNetworkConfig.MacvlanNetworkIPAMRange == "" {
				glog.V(networkparams.LogLevel).Infof("env variable NVIDIANETWORK_MACVLANNETWORK_IPAM_RANGE" +
					" is not set, skipping test case execution")
				glog.V(networkparams.LogLevel).Infof("Skipping testcase:  env variable " +
					"NVIDIANETWORK_MACVLANNETWORK_IPAM_RANGE is not set")
				Skip("env variable NVIDIANETWORK_MACVLANNETWORK_IPAM_RANGE is not set")
			} else {
				macvlanNetworkIPAMRange = nvidiaNetworkConfig.MacvlanNetworkIPAMRange
				glog.V(networkparams.LogLevel).Infof("macvlanNetworkIPAMRange is set to env variable "+
					"NVIDIANETWORK_MACVLANNETWORK_IPAM_RANGE value '%s'", macvlanNetworkIPAMRange)
			}

			if nvidiaNetworkConfig.MacvlanNetworkIPAMGateway == "" {
				glog.V(networkparams.LogLevel).Infof("env variable NVIDIANETWORK_MACVLANNETWORK_IPAM_GATEWAY" +
					" is not set, skipping test case execution")
				glog.V(networkparams.LogLevel).Infof("Skipping testcase:  env variable " +
					"NVIDIANETWORK_MACVLANNETWORK_IPAM_GATEWAY is not set")
				Skip("env variable NVIDIANETWORK_MACVLANNETWORK_IPAM_GATEWAY is not set")
			} else {
				macvlanNetworkIPAMGateway = nvidiaNetworkConfig.MacvlanNetworkIPAMGateway
				glog.V(networkparams.LogLevel).Infof("macvlanNetworkIPAMGatway is set to env variable "+
					"NVIDIANETWORK_MACVLANNETWORK_IPAM_GATEWAY value '%s'", macvlanNetworkIPAMGateway)
			}

			if nvidiaNetworkConfig.IPoIBNetworkName == "" {
				glog.V(networkparams.LogLevel).Infof("env variable NVIDIANETWORK_IPOIBNETWORK_NAME"+
					" is not set, will use default name '%s'", nnoIPoIBNetworkNameDefault)
				ipoibNetworkName = nnoIPoIBNetworkNameDefault
			} else {
				ipoibNetworkName = nvidiaNetworkConfig.IPoIBNetworkName
				glog.V(networkparams.LogLevel).Infof("ipoibNetworkName is set to env variable "+
					"NVIDIANETWORK_IPOIBNETWORK_NAME value '%s'", ipoibNetworkName)
			}

			if nvidiaNetworkConfig.IPoIBNetworkIPAMRange == "" {
				glog.V(networkparams.LogLevel).Infof("env variable NVIDIANETWORK_IPOIBNETWORK_IPAM_RANGE" +
					" is not set, skipping test case execution")
				glog.V(networkparams.LogLevel).Infof("Skipping testcase:  env variable " +
					"NVIDIANETWORK_IPOIBNETWORK_IPAM_RANGE is not set")
				Skip("env variable NVIDIANETWORK_IPOIBNETWORK_IPAM_RANGE is not set")
			} else {
				ipoibNetworkIPAMRange = nvidiaNetworkConfig.IPoIBNetworkIPAMRange
				glog.V(networkparams.LogLevel).Infof("ipoibNetworkIPAMRange is set to env variable "+
					"NVIDIANETWORK_IPOIBNETWORK_IPAM_RANGE value '%s'", ipoibNetworkIPAMRange)
			}

			if nvidiaNetworkConfig.IPoIBNetworkIPAMExcludeIP1 == "" {
				glog.V(networkparams.LogLevel).Infof("env variable NVIDIANETWORK_IPOIBNETWORK_IPAM_EXCLUDEIP1" +
					" is not set, skipping test case execution")
				glog.V(networkparams.LogLevel).Infof("Skipping testcase:  env variable " +
					"NVIDIANETWORK_IPOIBNETWORK_IPAM_EXCLUDEIP1 is not set")
				Skip("env variable NVIDIANETWORK_IPOIBNETWORK_IPAM_EXCLUDEIP1 is not set")
			} else {
				ipoibNetworkIPAMExcludeIP1 = nvidiaNetworkConfig.IPoIBNetworkIPAMExcludeIP1
				glog.V(networkparams.LogLevel).Infof("ipoibNetworkIPAMExcludeIP1 is set to env variable "+
					"NVIDIANETWORK_IPOIBNETWORK_IPAM_EXCLUDEIP1 value '%s'", ipoibNetworkIPAMExcludeIP1)
			}

			if nvidiaNetworkConfig.IPoIBNetworkIPAMExcludeIP2 == "" {
				glog.V(networkparams.LogLevel).Infof("env variable NVIDIANETWORK_IPOIBNETWORK_IPAM_EXCLUDEIP2" +
					" is not set, skipping test case execution")
				glog.V(networkparams.LogLevel).Infof("Skipping testcase:  env variable " +
					"NVIDIANETWORK_IPOIBNETWORK_IPAM_EXCLUDEIP2 is not set")
				Skip("env variable NVIDIANETWORK_IPOIBNETWORK_IPAM_EXCLUDEIP2 is not set")
			} else {
				ipoibNetworkIPAMExcludeIP2 = nvidiaNetworkConfig.IPoIBNetworkIPAMExcludeIP2
				glog.V(networkparams.LogLevel).Infof("ipoibNetworkIPAMExcludeIP2 is set to env variable "+
					"NVIDIANETWORK_IPOIBNETWORK_IPAM_EXCLUDEIP2 value '%s'", ipoibNetworkIPAMExcludeIP2)
			}

			if nvidiaNetworkConfig.SriovNetworkName == "" {
				glog.V(networkparams.LogLevel).Infof("env variable NVIDIANETWORK_RDMA_SRIOV_NETWORK_NAME" +
					" is not set, skipping test case execution")
				glog.V(networkparams.LogLevel).Infof("Skipping testcase:  env variable " +
					"NVIDIANETWORK_RDMA_SRIOV_NETWORK_NAME is not set")
				Skip("env variable NVIDIANETWORK_RDMA_SRIOV_NETWORK_NAME is not set")
			} else {
				sriovNetworkName = nvidiaNetworkConfig.SriovNetworkName
				glog.V(networkparams.LogLevel).Infof("SRIOV Network Name is set to env variable "+
					"NVIDIANETWORK_RDMA_SRIOV_NETWORK_NAME value '%s'", sriovNetworkName)
			}

			if nvidiaNetworkConfig.RdmaClientHostname == "" {
				glog.V(networkparams.LogLevel).Infof("env variable NVIDIANETWORK_RDMA_CLIENT_HOSTNAME" +
					" is not set skipping test case execution")
				glog.V(networkparams.LogLevel).Infof("Skipping testcase:  env variable " +
					"NVIDIANETWORK_RDMA_CLIENT_HOSTNAME is not set")
				Skip("env variable NVIDIANETWORK_RDMA_CLIENT_HOSTNAME is not set")
			} else {
				rdmaClientHostname = nvidiaNetworkConfig.RdmaClientHostname
				glog.V(networkparams.LogLevel).Infof("rdmaClientHostname is set to env variable "+
					"NVIDIANETWORK_RDMA_CLIENT_HOSTNAME value '%v'", rdmaClientHostname)
			}

			if nvidiaNetworkConfig.RdmaServerHostname == "" {
				glog.V(networkparams.LogLevel).Infof("env variable NVIDIANETWORK_RDMA_SERVER_HOSTNAME" +
					" is not set skipping test case execution")
				glog.V(networkparams.LogLevel).Infof("Skipping testcase:  env variable " +
					"NVIDIANETWORK_RDMA_SERVER_HOSTNAME is not set")
				Skip("env variable NVIDIANETWORK_RDMA_SERVER_HOSTNAME is not set")
			} else {
				rdmaServerHostname = nvidiaNetworkConfig.RdmaServerHostname
				glog.V(networkparams.LogLevel).Infof("rdmaServerHostname is set to env variable "+
					"NVIDIANETWORK_RDMA_SERVER_HOSTNAME value '%v'", rdmaServerHostname)
			}

			if nvidiaNetworkConfig.RdmaWorkloadNamespace == "" {
				glog.V(networkparams.LogLevel).Infof("env variable NVIDIANETWORK_RDMA_WORKLOAD_NAMESPACE" +
					" is not set skipping test case execution")
				glog.V(networkparams.LogLevel).Infof("Skipping testcase:  env variable " +
					"NVIDIANETWORK_RDMA_WORKLOAD_NAMESPACE is not set")
				Skip("env variable NVIDIANETWORK_RDMA_WORKLOAD_NAMESPACE is not set")
			} else {
				rdmaWorkloadNamespace = nvidiaNetworkConfig.RdmaWorkloadNamespace
				glog.V(networkparams.LogLevel).Infof("rdmaLinkType is set to env variable "+
					"NVIDIANETWORK_RDMA_WORKLOAD_NAMESPACE value '%v'", rdmaWorkloadNamespace)
			}

			if nvidiaNetworkConfig.RdmaLinkType == "" {
				glog.V(networkparams.LogLevel).Infof("env variable NVIDIANETWORK_RDMA_LINK_TYPE" +
					" is not set skipping test case execution")
				glog.V(networkparams.LogLevel).Infof("Skipping testcase:  env variable " +
					"NVIDIANETWORK_RDMA_LINK_TYPE is not set")
				Skip("env variable NVIDIANETWORK_RDMA_LINK_TYPE is not set")
			} else {
				rdmaLinkType = nvidiaNetworkConfig.RdmaLinkType
				glog.V(networkparams.LogLevel).Infof("rdmaLinkType is set to env variable "+
					"NVIDIANETWORK_RDMA_LINK_TYPE value '%v'", rdmaLinkType)
			}

			if nvidiaNetworkConfig.RdmaMlxDevice == "" {
				glog.V(networkparams.LogLevel).Infof("env variable NVIDIANETWORK_RDMA_MLX_DEVICE" +
					" is not set skipping test case execution")
				glog.V(networkparams.LogLevel).Infof("Skipping testcase:  env variable " +
					"NVIDIANETWORK_RDMA_MLX_DEVICE is not set")
				Skip("env variable NVIDIANETWORK_RDMA_MLX_DEVICE is not set")
			} else {
				rdmaMlxDevice = nvidiaNetworkConfig.RdmaMlxDevice
				glog.V(networkparams.LogLevel).Infof("rdmaMlxDevice is set to env variable "+
					"NVIDIANETWORK_RDMA_MLX_DEVICE value '%v'", rdmaMlxDevice)
			}

			if nvidiaNetworkConfig.RdmaGPUDirect {
				glog.V(networkparams.LogLevel).Infof("env variable NVIDIANETWORK_RDMA_GPUDIRECT" +
					" is set to 'True', will add the cuda switch in RDMA tests")
				rdmaGPUDirect = nvidiaNetworkConfig.RdmaGPUDirect
			} else {
				rdmaGPUDirect = false
				glog.V(networkparams.LogLevel).Infof("env variable NVIDIANETWORK_RDMA_GPUDIRECT is " +
					"not set or set to False, will execute RDMA tests without cuda switch")
			}

			switch nvidiaNetworkConfig.RdmaNetworkType {
			case "sriov":
				glog.V(networkparams.LogLevel).Infof("env variable NVIDIANETWORK_RDMA_NETWORK_TYPE" +
					" is set to 'sriov', will remove the RDMASaredDevicePlugin element form the NicClusterPolicy")
				rdmaNetworkType = nvidiaNetworkConfig.RdmaNetworkType
			case "shared-device":
				glog.V(networkparams.LogLevel).Infof("env variable NVIDIANETWORK_RDMA_NETWORK_TYPE" +
					" is set to 'shared-device', proceeding with setting up default NicCLusterPolicy for Shared Device")
				rdmaNetworkType = nvidiaNetworkConfig.RdmaNetworkType
			default:
				rdmaNetworkType = "shared-device"
				glog.V(networkparams.LogLevel).Infof("env variable NVIDIANETWORK_RDMA_NETWORK_TYPE is " +
					"not set, proceeding with setting up default NicCLusterPolicy for Shared Device")
			}

			if nvidiaNetworkConfig.MellanoxEthernetInterfaceName == "" {
				glog.V(networkparams.LogLevel).Infof("env variable NVIDIANETWORK_MELLANOX_ETH_INTERFACE_NAME"+
					" is not set, will use default ethernet interface name '%s'", mellanoxEthernetInterfaceNameDefault)
				mellanoxEthernetInterfaceName = mellanoxEthernetInterfaceNameDefault
			} else {
				mellanoxEthernetInterfaceName = nvidiaNetworkConfig.MellanoxEthernetInterfaceName
				glog.V(networkparams.LogLevel).Infof("mellanoxEthernetInterfaceName is set to env variable "+
					"NVIDIANETWORK_MELLANOX_ETH_INTERFACE_NAME value '%v'", mellanoxEthernetInterfaceName)
			}

			if nvidiaNetworkConfig.MellanoxInfinibandInterfaceName == "" {
				glog.V(networkparams.LogLevel).Infof("env variable NVIDIANETWORK_MELLANOX_IB_INTERFACE_NAME"+
					" is not set, will use default infiniband interface name '%s'", mellanoxInfinibandInterfaceNameDefault)
				mellanoxInfinibandInterfaceName = mellanoxEthernetInterfaceNameDefault
			} else {
				mellanoxInfinibandInterfaceName = nvidiaNetworkConfig.MellanoxInfinibandInterfaceName
				glog.V(networkparams.LogLevel).Infof("mellanoxInfinibandInterfaceName is set to env variable "+
					"NVIDIANETWORK_MELLANOX_IB_INTERFACE_NAME value '%v'", mellanoxInfinibandInterfaceName)
			}

			if nvidiaNetworkConfig.DeployFromBundle {
				deployFromBundle = nvidiaNetworkConfig.DeployFromBundle
				glog.V(networkparams.LogLevel).Infof("Flag deploy Network operator from bundle is set "+
					"to env variable NVIDIANETWORK_DEPLOY_FROM_BUNDLE value '%v'", deployFromBundle)
				if nvidiaNetworkConfig.BundleImage == "" {
					glog.V(networkparams.LogLevel).Infof("env variable NVIDIANETWORK_BUNDLE_IMAGE"+
						" is not set, will use the default bundle image '%s'", networkOperatorDefaultMasterBundleImage)
					networkOperatorBundleImage = networkOperatorDefaultMasterBundleImage
				} else {
					networkOperatorBundleImage = nvidiaNetworkConfig.BundleImage
					glog.V(networkparams.LogLevel).Infof("env variable NVIDIANETWORK_BUNDLE_IMAGE"+
						" is set, will use the specified bundle image '%s'", networkOperatorBundleImage)
				}
			} else {
				glog.V(networkparams.LogLevel).Infof("env variable NVIDIANETWORK_DEPLOY_FROM_BUNDLE" +
					" is set to false or is not set, will deploy Network Operator from catalogsource")
				deployFromBundle = false
			}

			if nvidiaNetworkConfig.OperatorUpgradeToChannel == "" {
				glog.V(networkparams.LogLevel).Infof("env variable " +
					"NVIDIANETWORK_SUBSCRIPTION_UPGRADE_TO_CHANNEL is not set, will not run the Upgrade Testcase")
				networkOperatorUpgradeToChannel = UndefinedValue
			} else {
				networkOperatorUpgradeToChannel = nvidiaNetworkConfig.OperatorUpgradeToChannel
				glog.V(networkparams.LogLevel).Infof("Network Operator Upgrade to channel now set to env"+
					" variable NVIDIANETWORK_SUBSCRIPTION_UPGRADE_TO_CHANNEL value '%s'", networkOperatorUpgradeToChannel)
			}

			if nvidiaNetworkConfig.NNOFallbackCatalogsourceIndexImage != "" {
				glog.V(networkparams.LogLevel).Infof("env variable "+
					"NVIDIANETWORK_NNO_FALLBACK_CATALOGSOURCE_INDEX_IMAGE is set, and has value: '%s'",
					nvidiaNetworkConfig.NNOFallbackCatalogsourceIndexImage)

				CustomCatalogsourceIndexImage = nvidiaNetworkConfig.NNOFallbackCatalogsourceIndexImage

				glog.V(networkparams.LogLevel).Infof("Setting flag to create custom Network Operator " +
					"catalogsource from fall back index image to True")

				createNNOCustomCatalogsource = true

				CustomCatalogSource = nnoCatalogSourceDefault + "-custom"
				glog.V(networkparams.LogLevel).Infof("Setting custom NNO catalogsource name to '%s'",
					CustomCatalogSource)

			} else {
				glog.V(networkparams.LogLevel).Infof("Setting flag to create custom Network Operator " +
					"catalogsource from fall back index image to False")
				createNNOCustomCatalogsource = false
			}

			if nfdConfig.FallbackCatalogSourceIndexImage != "" {
				glog.V(networkparams.LogLevel).Infof("env variable "+
					"NFD_FALLBACK_CATALOGSOURCE_INDEX_IMAGE is set, and has value: '%s'",
					nfdConfig.FallbackCatalogSourceIndexImage)

				nfdInstance.CustomCatalogSourceIndexImage = nfdConfig.FallbackCatalogSourceIndexImage

				glog.V(networkparams.LogLevel).Infof("Setting flag to create custom NFD operator " +
					"catalogsource from fall back index image to True")

				nfdInstance.CreateCustomCatalogsource = true

				nfdInstance.CustomCatalogSource = nfd.CatalogSourceDefault + "-custom"
				glog.V(networkparams.LogLevel).Infof("Setting custom NFD catalogsource name to '%s'",
					nfdInstance.CustomCatalogSource)

			} else {
				glog.V(networkparams.LogLevel).Infof("Setting flag to create custom NFD operator " +
					"catalogsource from fall back index image to False")
				nfdInstance.CreateCustomCatalogsource = false
			}

			// Set the withCuda switch based on env var value
			if rdmaGPUDirect {
				withCuda = "yes"
			} else {
				withCuda = "no"
			}

			glog.V(networkparams.LogLevel).Infof("Setting the withCuda switch for RDMA workload to '%s'",
				withCuda)

			By("Report OpenShift version")
			ocpVersion, err := inittools.GetOpenShiftVersion()
			currentOCPVersion = ocpVersion
			glog.V(networkparams.LogLevel).Infof("Current OpenShift cluster version is: '%s'", ocpVersion)

			if err != nil {
				glog.Error("Error getting OpenShift version: ", err)
			} else {
				if writeErr := inittools.GeneralConfig.WriteReport(OpenShiftVersionFile,
					[]byte(ocpVersion)); writeErr != nil {
					glog.Error("Error writing OpenShift version file: ", writeErr)
				}
			}

			nfd.EnsureNFDIsInstalled(inittools.APIClient, nfdInstance, ocpVersion, networkparams.LogLevel)

			// After NFD is installed, we can network operator enabled worker node architecture
			By("Get Cluster Architecture from first NVIDIA Network enabled worker node")
			glog.V(networkparams.LogLevel).Infof("Getting cluster architecture from nodes with "+
				"networkWorkerNodeSelector: %v", WorkerNodeSelector)
			clusterArch, err := get.GetClusterArchitecture(inittools.APIClient, WorkerNodeSelector)
			Expect(err).ToNot(HaveOccurred(), "error getting cluster architecture:  %v ", err)

			clusterArchitecture = clusterArch
			inittools.ObserveWorkerKernels(testenv.NNOKernel, WorkerNodeSelector)
			glog.V(networkparams.LogLevel).Infof("cluster architecture for NVIDIA Network enabled worker node "+
				"is: %s", clusterArchitecture)

			if nvidiaNetworkConfig.RdmaTestImage == "" {
				glog.V(networkparams.LogLevel).Infof("env variable NVIDIANETWORK_RDMA_TEST_IMAGE"+
					" is not set, will use default container image '%s'", rdmaTestImageDefault[clusterArchitecture])
				rdmaTestImage = rdmaTestImageDefault[clusterArchitecture]
			} else {
				rdmaTestImage = nvidiaNetworkConfig.RdmaTestImage
				glog.V(networkparams.LogLevel).Infof("rdmaTestImage is set to env variable "+
					"NVIDIANETWORK_RDMA_TEST_IMAGE value '%v'", rdmaTestImage)
			}

		})

		BeforeEach(func() {
			nnoStepChecks = map[string]string{}
			nnoStepMetrics = map[string]float64{}
			nnoStepOFEDVersion = ""
			nnoStepDefaultOFED = ""
			nnoStepOFEDRepo = ""
			nnoStepOFEDImage = ""
			nnoStepOFEDImageID = ""
			if !precompiledOFEDSkipped {
				precompiledSelectionOutcome = nnoReportStatusNotRun
				precompiledSelectionError = ""
				precompiledSelectionKernel = ""
				precompiledSelectionArchitecture = ""
				precompiledSelectionVersion = ""
				precompiledSelectionPullSpec = ""
			}
			if nvidiaNetworkConfig.PreparePrecompiledOnly && !slices.Contains(CurrentSpecReport().LeafNodeLabels, "deploy") {
				Skip("preparation-only mode does not run deployment or RDMA workload specs")
			}
			if precompiledOFEDSkipped {
				Skip(precompiledOFEDSkipReason)
			}
			for _, label := range CurrentSpecReport().LeafNodeLabels {
				if label != "rdma-shared-dev" && label != "rdma-legacy-sriov" {
					continue
				}
				if nnoDeploymentSkipReason != "" {
					Skip(nnoDeploymentSkipReason)
				}
				found, err := check.NodeWithLabel(inittools.APIClient, nvidiaNetworkLabel, inittools.GeneralConfig.WorkerLabelMap)
				Expect(err).ToNot(HaveOccurred(), "cannot inspect Mellanox worker labels")
				if !found {
					Skip("No Nvidia Network labeled worker nodes in this cluster")
				}
				Eventually(func() error {
					csv, err := nnoCSV(true)
					if err != nil {
						return err
					}
					if csv == nil {
						return fmt.Errorf("NNO is not installed")
					}
					if !deployFromBundle {
						if err := verifyNNOFamily(SubscriptionChannel, csv.Spec.Version.String()); err != nil {
							return err
						}
					}
					currentNNOCSVVersion = csv.Spec.Version.String()
					return nil
				}, time.Minute, 5*time.Second).Should(Succeed(), "cannot verify installed NNO before RDMA")
				testenv.Record(testenv.NNOVersion, currentNNOCSVVersion)
				break
			}
		})

		AfterEach(func() {
			report := CurrentSpecReport()
			if report.State.String() == nnoReportStatusSkipped {
				for _, label := range report.LeafNodeLabels {
					if label == "deploy" {
						nnoDeploymentSkipReason = report.Failure.Message
					}
				}
			}
		})

		AfterAll(func() {

			if !nvidiaNetworkConfig.PreparePrecompiledOnly && !nvidiaNetworkConfig.CleanupDriversOnly &&
				nfdInstance.CleanupAfterInstall && cleanupAfterTest {
				err := nfd.Cleanup(inittools.APIClient)
				Expect(err).ToNot(HaveOccurred(), "Error cleaning up NFD resources: %v", err)
			}

		})

		It("Deploy NVIDIA Network Operator with DTK", Label("deploy"), func() {
			// Select against the installed NNO before any catalog or driver mutations.
			if nvidiaNetworkConfig.PreparePrecompiledOnly {
				csv, err := nnoCSV(true)
				Expect(err).NotTo(HaveOccurred())
				Expect(csv).NotTo(BeNil())
				Expect(verifyNNOFamily(SubscriptionChannel, csv.Spec.Version.String())).To(Succeed())
				testenv.Record(testenv.NNOVersion, csv.Spec.Version.String())
				selected := resolveRequestedPrecompiledDriver(csv.Spec.Version.String())
				err = os.WriteFile(filepath.Join(os.Getenv("SHARED_DIR"), "nno-precompiled-pullspec"),
					[]byte(selected.PullSpec()+"\n"), 0644)
				Expect(err).NotTo(HaveOccurred(), "cannot publish selected precompiled image")
				nnoStepChecks["nno_deployment"] = nnoReportStatusNotRun
				return
			}
			var selectedPrecompiledOFED *nvidianetwork.OFEDImage
			var bundleCSV *v1alpha1.ClusterServiceVersion
			requestedNNOVersion := ""
			discoverPrecompiled := nvidiaNetworkConfig.UsePrecompiledOFED &&
				(nvidiaNetworkConfig.OfedDriverPullSpec != "" ||
					nvidiaNetworkConfig.OfedDriverVersion == "" && nvidiaNetworkConfig.OfedDriverRepository == "")
			nnoStepChecks["nno_deployment"] = nnoReportStatusRunning
			nnoStepChecks["nic_cluster_policy_ready"] = nnoReportStatusNotRun
			if nvidiaNetworkConfig.UsePrecompiledOFED {
				nnoStepChecks["precompiled_selection"] = nnoReportStatusNotRun
			}
			if nvidiaNetworkConfig.OfedDriverPullSpec != "" {
				nnoStepChecks["requested_driver_tag"] = nnoReportStatusNotRun
				nnoStepChecks["requested_driver_policy"] = nnoReportStatusNotRun
				nnoStepChecks["requested_driver_running"] = nnoReportStatusNotRun
			}

			nfdcheck.CheckNfdInstallation(inittools.APIClient, nfd.OSLabel, nfd.GetAllowedOSLabels(),
				inittools.GeneralConfig.WorkerLabelMap, networkparams.LogLevel)

			By("Check if at least one worker node is has label for Mellanox cards enabled")
			networkNodeFound, _ := check.NodeWithLabel(inittools.APIClient, nvidiaNetworkLabel,
				inittools.GeneralConfig.WorkerLabelMap)

			glog.V(networkparams.LogLevel).Infof("The check for Nvidia Network label returned: %v",
				networkNodeFound)

			if !networkNodeFound {
				glog.V(networkparams.LogLevel).Infof("Skipping test:  No Nvidia Network Cards were " +
					"found on any node and flag")
				Skip("No Nvidia Network labeled worker nodes in this cluster")

			}

			By("Check if Network Operator Deployment is from Bundle")
			if deployFromBundle {
				glog.V(networkparams.LogLevel).Infof("Deploying Network operator from bundle image '%s'",
					networkOperatorBundleImage)
				deployBundle = deploy.NewDeploy(inittools.APIClient)
				deployBundleConfig.BundleImage = networkOperatorBundleImage
				var err error
				bundleCSV, err = readBundleCSV(networkOperatorBundleImage)
				Expect(err).ToNot(HaveOccurred(), "cannot read bundle NNO version before deployment")
				requestedNNOVersion = bundleCSV.Spec.Version.String()
			} else {
				By("Read the NVIDIA Network Operator package from the selected catalog")
				glog.V(networkparams.LogLevel).Infof("Using NNO catalogsource '%s'", CatalogSource)
				manifest, err := olm.PullPackageManifestByCatalog(inittools.APIClient,
					nnoPackage, nnoCatalogSourceNamespace, CatalogSource)
				if nvidiaNetworkConfig.CatalogSource != "" ||
					(err != nil && !errors.Is(err, olm.ErrPackageManifestNotFound)) {
					Expect(err).ToNot(HaveOccurred(), "cannot read NNO package from catalog %s", CatalogSource)
				}
				if manifest == nil {
					if !createNNOCustomCatalogsource {
						Skip(fmt.Sprintf("NNO package not found in catalog %s and no fallback index is configured: %v",
							CatalogSource, err))
					}
					By("Create the fallback NVIDIA Network Operator catalogsource")
					nnoCustomCatalogSourceBuilder := olm.NewCatalogSourceBuilderWithIndexImage(inittools.APIClient,
						CustomCatalogSource, nnoCatalogSourceNamespace, CustomCatalogsourceIndexImage,
						nnoCustomCatalogSourceDisplayName, nnoCustomCatalogSourcePublisherName)
					Expect(nnoCustomCatalogSourceBuilder).NotTo(BeNil(), "cannot initialize fallback NNO catalogsource")
					createdCatalog, createErr := nnoCustomCatalogSourceBuilder.Create()
					Expect(createErr).ToNot(HaveOccurred(), "cannot create fallback NNO catalogsource")
					time.Sleep(60 * time.Second)
					Expect(createdCatalog.IsReady(4*time.Minute)).To(BeTrue(), "fallback NNO catalogsource is not ready")
					CatalogSource = createdCatalog.Definition.Name
					manifest, err = olm.PullPackageManifestByCatalog(inittools.APIClient,
						nnoPackage, nnoCatalogSourceNamespace, CatalogSource)
				}
				Expect(err).ToNot(HaveOccurred(), "cannot read NNO catalog before driver discovery")
				Expect(manifest).NotTo(BeNil())
				if SubscriptionChannel == UndefinedValue {
					SubscriptionChannel = manifest.Object.Status.DefaultChannel
				}
				testenv.Record(testenv.NNOChannel, SubscriptionChannel)
				for _, channel := range manifest.Object.Status.Channels {
					if channel.Name == SubscriptionChannel {
						requestedNNOVersion = channel.CurrentCSVDesc.Version.String()
					}
				}
				Expect(requestedNNOVersion).ToNot(BeEmpty(), "requested NNO channel is absent from catalog")
			}
			if discoverPrecompiled {
				selectedPrecompiledOFED = resolveRequestedPrecompiledDriver(requestedNNOVersion)
			} else if nvidiaNetworkConfig.UsePrecompiledOFED && ofedDriverVersion != UndefinedValue {
				Expect(nvidianetwork.VerifyOFEDReleaseFamily(requestedNNOVersion, ofedDriverVersion)).To(Succeed())
			}
			if nvidiaNetworkConfig.ReuseNNO {
				csv, err := nnoCSV(true)
				Expect(err).ToNot(HaveOccurred(), "cannot inspect NNO for reuse")
				Expect(csv).NotTo(BeNil(), "NNO is missing; reuse requires the earlier successful deployment")
			}

			subscriptionCreated := false
			bundleCSVCreated := false
			if !nvidiaNetworkConfig.ReuseNNO {
				By("Check if NVIDIA Network Operator namespace exists, otherwise created it and label it")
				nsBuilder := namespace.NewBuilder(inittools.APIClient, nnoNamespace)
				_, namespaceErr := inittools.APIClient.Namespaces().Get(context.Background(), nnoNamespace, metav1.GetOptions{})
				namespaceCreated := k8serrors.IsNotFound(namespaceErr)
				if !namespaceCreated {
					Expect(namespaceErr).ToNot(HaveOccurred(), "cannot inspect NNO namespace")
				} else {
					glog.V(networkparams.LogLevel).Infof("Creating the namespace:  %v", nnoNamespace)
					createdNsBuilder, err := nsBuilder.Create()
					Expect(err).ToNot(HaveOccurred(), "error creating namespace '%s' :  %v ",
						nsBuilder.Definition.Name, err)

					glog.V(networkparams.LogLevel).Infof("Successfully created namespace '%s'",
						createdNsBuilder.Object.Name)

					glog.V(networkparams.LogLevel).Infof("Labeling the newly created namespace '%s'",
						nsBuilder.Object.Name)

					labeledNsBuilder := createdNsBuilder.WithMultipleLabels(map[string]string{
						"openshift.io/cluster-monitoring":    trueStr,
						"pod-security.kubernetes.io/enforce": "privileged",
					})

					newLabeledNsBuilder, err := labeledNsBuilder.Update()
					Expect(err).ToNot(HaveOccurred(), "error labeling namespace %v :  %v ",
						newLabeledNsBuilder.Definition.Name, err)

					glog.V(networkparams.LogLevel).Infof("The nvidia-network-operator labeled namespace has "+
						"labels:  %v", newLabeledNsBuilder.Object.Labels)
				}

				defer func() {
					if cleanupAfterTest && namespaceCreated {
						err := nsBuilder.Delete()
						Expect(err).ToNot(HaveOccurred())
					}
				}()

				// NNO Namespace should be created at this point
				if deployFromBundle {
					glog.V(networkparams.LogLevel).Infof("Initializing the kube API Client before deploying bundle")
					deployBundle = deploy.NewDeploy(inittools.APIClient)

					deployBundleConfig.BundleImage = networkOperatorBundleImage

					glog.V(networkparams.LogLevel).Infof("Deploy the Network Operator bundle image '%s'",
						deployBundleConfig.BundleImage)

					_, existingErr := inittools.APIClient.ClusterServiceVersions(nnoNamespace).Get(context.Background(), bundleCSV.Name, metav1.GetOptions{})
					bundleCSVCreated = k8serrors.IsNotFound(existingErr)
					if !bundleCSVCreated {
						Expect(existingErr).ToNot(HaveOccurred())
					}
					err := deployBundle.DeployBundle(networkparams.LogLevel, &deployBundleConfig, nnoNamespace,
						5*time.Minute)
					Expect(err).ToNot(HaveOccurred(), "error from deploy.DeployBundle():  '%v' ", err)

					glog.V(networkparams.LogLevel).Infof("Network Operator bundle image '%s' deployed successfully "+
						"in namespace '%s", deployBundleConfig.BundleImage, nnoNamespace)

				} else {
					By("Create OperatorGroup in NVIDIA Network Operator Namespace")
					groups, err := inittools.APIClient.OperatorGroups(nnoNamespace).List(context.Background(), metav1.ListOptions{})
					Expect(err).ToNot(HaveOccurred(), "cannot inspect NNO OperatorGroups")
					Expect(len(groups.Items)).To(BeNumerically("<=", 1), "multiple NNO OperatorGroups exist")
					if len(groups.Items) == 0 {
						ogBuilder := olm.NewOperatorGroupBuilder(inittools.APIClient, nnoOperatorGroupName, nnoNamespace)
						_, err := ogBuilder.Create()
						Expect(err).ToNot(HaveOccurred(), "cannot create NNO OperatorGroup")
						defer func() {
							if cleanupAfterTest {
								Expect(ogBuilder.Delete()).To(Succeed())
							}
						}()
					}

					By("Create Subscription in NVIDIA Network Operator Namespace")
					subBuilder := olm.NewSubscriptionBuilder(inittools.APIClient, nnoSubscriptionName,
						nnoSubscriptionNamespace, CatalogSource, nnoCatalogSourceNamespace, nnoPackage)

					subBuilder.WithChannel(SubscriptionChannel)

					subBuilder.WithInstallPlanApproval(InstallPlanApproval)

					ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
					createdSub, created, err := nvidianetwork.EnsureNNOSubscription(ctx,
						inittools.APIClient.OperatorsV1alpha1Interface, subBuilder.Definition, SubscriptionChannel != UndefinedValue)
					cancel()
					subscriptionCreated = created
					Expect(err).ToNot(HaveOccurred(), "cannot create or reconcile NNO subscription")
					Expect(createdSub).ToNot(BeNil())
					testenv.Record(testenv.NNOChannel, createdSub.Spec.Channel)
					glog.V(networkparams.LogLevel).Infof("Using NNO subscription %s on channel %s", createdSub.Name, createdSub.Spec.Channel)
					defer func() {
						if cleanupAfterTest && subscriptionCreated {
							err := inittools.APIClient.Subscriptions(createdSub.Namespace).Delete(context.Background(), createdSub.Name, metav1.DeleteOptions{})
							Expect(err).ToNot(HaveOccurred())
						}
					}()

				}

				By("Sleep for 2 minutes to allow the Network Operator deployment to be created")
				glog.V(networkparams.LogLevel).Infof("Sleep for 2 minutes to allow the Network Operator deployment" +
					" to be created")
				time.Sleep(2 * time.Minute)

				By("Wait for up to 4 minutes for Network Operator deployment to be created")
				nnoDeploymentCreated := wait.DeploymentCreated(inittools.APIClient, nnoDeployment, nnoNamespace,
					30*time.Second, 4*time.Minute)
				Expect(nnoDeploymentCreated).ToNot(BeFalse(), "timed out waiting to deploy "+
					"Network operator")

				By("Check if the Network operator deployment is ready")
				nnoOperatorDeployment, err := deployment.Pull(inittools.APIClient, nnoDeployment, nnoNamespace)

				Expect(err).ToNot(HaveOccurred(), "Error trying to pull Network operator "+
					"deployment is: %v", err)

				glog.V(networkparams.LogLevel).Infof("Pulled Network operator deployment is:  %v ",
					nnoOperatorDeployment.Definition.Name)

				if nnoOperatorDeployment.IsReady(4 * time.Minute) {
					glog.V(networkparams.LogLevel).Infof("Pulled Network operator deployment '%s' is Ready",
						nnoOperatorDeployment.Definition.Name)
				}

			}

			By("Get the CSV deployed in NVIDIA Network Operator namespace")
			var installedCSV *v1alpha1.ClusterServiceVersion
			Eventually(func() error {
				csv, err := nnoCSV(true)
				if err != nil {
					return err
				}
				if csv == nil {
					return fmt.Errorf("NNO is not installed")
				}
				if err := verifyNNOFamily(requestedNNOVersion, csv.Spec.Version.String()); err != nil {
					return err
				}
				installedCSV = csv
				return nil
			}, 5*time.Minute, 10*time.Second).Should(Succeed(), "requested NNO family is not ready")
			nnoCurrentCSV := installedCSV.Name

			glog.V(networkparams.LogLevel).Infof("Deployed ClusterServiceVersion is: '%s'", nnoCurrentCSV)

			nnoCurrentCSVVersion := installedCSV.Spec.Version.String()
			testenv.Record(testenv.NNOVersion, nnoCurrentCSVVersion)
			csvVersionString := nnoCurrentCSVVersion
			currentNNOCSVVersion = csvVersionString

			glog.V(networkparams.LogLevel).Infof("ClusterServiceVersion version to be written in the operator "+
				"version file is: '%s'", csvVersionString)

			if err := inittools.GeneralConfig.WriteReport(OperatorVersionFile, []byte(csvVersionString)); err != nil {
				glog.Error("Error writing an operator version file: ", err)
			}

			By("Wait for deployed ClusterServiceVersion to be in Succeeded phase")
			glog.V(networkparams.LogLevel).Infof("Waiting for ClusterServiceVersion '%s' to be in Succeeded phase",
				nnoCurrentCSV)
			err := wait.CSVSucceeded(inittools.APIClient, nnoCurrentCSV, nnoNamespace, 60*time.Second,
				5*time.Minute)
			if err != nil {
				glog.V(networkparams.LogLevel).Infof("error waiting for ClusterServiceVersion '%s' to be "+
					"in Succeeded phase:  %v ", nnoCurrentCSV, err)
			}
			Expect(err).ToNot(HaveOccurred(), "error waiting for ClusterServiceVersion to be "+
				"in Succeeded phase: ", err)

			By("Pull existing CSV in NVIDIA Network Operator Namespace")
			clusterCSV, err := olm.PullClusterServiceVersion(inittools.APIClient, nnoCurrentCSV, nnoNamespace)
			Expect(err).ToNot(HaveOccurred(), "error pulling CSV from cluster:  %v", err)

			glog.V(networkparams.LogLevel).Infof("clusterCSV from cluster lastUpdatedTime is : %v ",
				clusterCSV.Definition.Status.LastUpdateTime)

			glog.V(networkparams.LogLevel).Infof("clusterCSV from cluster Phase is : \"%v\"",
				clusterCSV.Definition.Status.Phase)

			succeeded := v1alpha1.ClusterServiceVersionPhase("Succeeded")
			Expect(clusterCSV.Definition.Status.Phase).To(Equal(succeeded), "CSV Phase is not "+
				"succeeded")
			nnoStepChecks["nno_deployment"] = nnoReportStatusPassed

			defer func() {
				if cleanupAfterTest && (subscriptionCreated || bundleCSVCreated) {
					err := clusterCSV.Delete()
					Expect(err).ToNot(HaveOccurred())
				}
			}()

			By("Get ALM examples block form CSV")
			almExamples, err := clusterCSV.GetAlmExamples()
			Expect(err).ToNot(HaveOccurred(), "Error from pulling almExamples from csv "+
				"from cluster:  %v ", err)
			glog.V(networkparams.LogLevel).Infof("almExamples block from clusterCSV  is : %v ", almExamples)

			By("Deploy NicClusterPolicy")
			glog.V(networkparams.LogLevel).Infof("Creating NicClusterPolicy from CSV almExamples")
			nicClusterPolicyBuilder := nvidianetwork.NewNicClusterPolicyBuilderFromObjectString(inittools.APIClient,
				almExamples)
			if nvidiaNetworkConfig.UsePrecompiledOFED && nicClusterPolicyBuilder.Definition != nil {
				if driver := nicClusterPolicyBuilder.Definition.Spec.OFEDDriver; driver != nil {
					nnoStepDefaultOFED = driver.Version
				}
			}

			// 03-27-2025:  Need to only update if these values are provided to override versions from CSV alm-examples
			By("Check if NicClusterPolicy ofed driver version and repository need to be updated from values in env vars")
			glog.V(networkparams.LogLevel).Infof("Check if NicClusterPolicy ofed driver version and repository " +
				"need to be updated from values in env vars")
			if ofedDriverRepository != UndefinedValue {
				glog.V(networkparams.LogLevel).Infof("Updating NicClusterPolicyBuilder object driver "+
					"repository with value from env variables '%s'", ofedDriverRepository)
				nicClusterPolicyBuilder.Definition.Spec.OFEDDriver.Repository = ofedDriverRepository
			}
			if ofedDriverImage != UndefinedValue {
				glog.V(networkparams.LogLevel).Infof("Updating NicClusterPolicyBuilder object driver "+
					"image with selected precompiled image '%s'", ofedDriverImage)
				nicClusterPolicyBuilder.Definition.Spec.OFEDDriver.Image = ofedDriverImage
			}
			if ofedDriverVersion != UndefinedValue {
				glog.V(networkparams.LogLevel).Infof("Updating NicClusterPolicyBuilder object driver "+
					"version with value from env variables '%s'", ofedDriverVersion)
				nicClusterPolicyBuilder.Definition.Spec.OFEDDriver.Version = ofedDriverVersion
			}
			if nvidiaNetworkConfig.UsePrecompiledOFED && ofedDriverImage != UndefinedValue {
				glog.V(networkparams.LogLevel).Infof(
					"Setting NicClusterPolicy ofedDriver.forcePrecompiled=true and imagePullSecrets=[%s]",
					nvidianetwork.StagingPullSecretName)
				nicClusterPolicyBuilder.Definition.Spec.OFEDDriver.ForcePrecompiled = true
				err := nvidianetwork.EnsureClusterPullSecret(
					context.Background(), inittools.APIClient, nnoNamespace)
				Expect(err).ToNot(HaveOccurred(),
					"error copying scoped staging pull-secret into %s: %v", nnoNamespace, err)
				nicClusterPolicyBuilder.Definition.Spec.OFEDDriver.ImagePullSecrets =
					[]string{nvidianetwork.StagingPullSecretName}
				if nvidiaNetworkConfig.OfedDriverPullSpec != "" {
					nnoStepChecks["requested_driver_policy"] = nnoReportStatusRunning
					if ofedDriverVersion == selectedPrecompiledOFED.Version {
						nnoStepChecks["requested_driver_tag"] = nnoReportStatusRunning
						By("Confirm the exact requested tag is visible with cluster staging credentials")
						ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
						err = nvidianetwork.CheckPrecompiledOFEDTag(ctx,
							nvidianetwork.NewStagingCatalogClient(inittools.APIClient), selectedPrecompiledOFED)
						cancel()
						if err != nil {
							nnoStepChecks["requested_driver_tag"] = nnoReportStatusFailed
							Expect(err).ToNot(HaveOccurred(), "requested staging image preflight failed")
							return
						}
					}
					nnoStepChecks["requested_driver_tag"] = nnoReportStatusPassed
				}
			}

			By("Add extra env variables to the ofedDriver in NicClusterPolicy only for amd64 clusters")
			glog.V(networkparams.LogLevel).Infof("Add extra env variables to the ofedDriver in " +
				"NicClusterPolicy for amd64 clusters")

			glog.V(networkparams.LogLevel).Infof("Adding 4 extra env variables to the ofedDriver spec in " +
				"NicClusterPolicy")

			var updatedOfedDriverEnvVars []corev1.EnvVar

			newEnvVars := map[string]string{
				gatheredEnvUnloadStorage:     trueStr,
				gatheredEnvRestoreDriver:     trueStr,
				gatheredEnvCreateIfnamesUdev: trueStr,
				gatheredEnvEntrypointDebug:   trueStr,
			}

			if strings.HasPrefix(nicClusterPolicyBuilder.Definition.Spec.OFEDDriver.Version, "doca3.4.1-") {
				// Debug output contaminates the captured RHEL version in DOCA 3.4.1's Bash DTK setup.
				// https://github.com/Mellanox/doca-driver-build/blob/7fa75defaf4487f80a0252a781b201093298cdaf/entrypoint.sh#L370-L402
				newEnvVars[gatheredEnvEntrypointDebug] = gatheredFalse
				glog.V(networkparams.LogLevel).Info("Disabling ENTRYPOINT_DEBUG for DOCA 3.4.1 DTK builds")
			}

			for key, value := range newEnvVars {
				updatedOfedDriverEnvVars = append(updatedOfedDriverEnvVars, corev1.EnvVar{
					Name: key, Value: value})
			}

			nicClusterPolicyBuilder.Definition.Spec.OFEDDriver.Env = updatedOfedDriverEnvVars

			// } else {
			//	glog.V(networkparams.LogLevel).Infof("Cluster architecture is not 'amd64', skipping adding" +
			//		"extra env variables to the ofedDriver env spec in NicClusterPolicy ")
			//}
			By("Check if RDMA Test type is 'sriov'")
			if rdmaNetworkType == "sriov" {
				// Remove the RDMA Shared Device Plugin configuration
				if nicClusterPolicyBuilder.Definition.Spec.RdmaSharedDevicePlugin != nil {
					nicClusterPolicyBuilder.Definition.Spec.RdmaSharedDevicePlugin = nil
					glog.V(networkparams.LogLevel).Infof("Removed RdmaSharedDevicePlugin spec from " +
						"NicClusterPolicy to support RDMA Legacy SRIOV configuration")
				} else {
					glog.V(networkparams.LogLevel).Infof("RdmaSharedDevicePlugin spec in " +
						"NicClusterPolicy was not found")
				}

				// Will need an else if statement here for Host Device Network

				// default case is Shared Device
			} else {

				By("Updating default configuration for RdmaSharedDevicePlugin in NiCClusterPolicy")
				// Avoid a panic later if the RdmaSharedDevicePlugin is nil
				Expect(nicClusterPolicyBuilder.Definition.Spec.RdmaSharedDevicePlugin).ToNot(BeNil(),
					"NicClusterPolicy RdmaSharedDevicePlugin is nil")

				glog.V(networkparams.LogLevel).Infof("Building the new config data structure for NicClusterPolicy " +
					"rdmaSharedDevicePlugin to use Eth and IB interface names passed in env vars")

				// Need to update the rdmaSharedDevicePlugin config element to look like this:
				/*
					rdmaSharedDevicePlugin:
					      config: |
					        {
					          "configList": [
					            {
					              "resourceName": "rdma_shared_device_ib",
					              "rdmaHcaMax": 63,
					              "selectors": {
					                "ifNames": ["ibs2f0"]
					              }
					            },
					            {
					              "resourceName": "rdma_shared_device_eth",
					              "rdmaHcaMax": 63,
					              "selectors": {
					                "ifNames": ["ens8f0np0"]
					              }
					            }
					          ]
					        }



				*/

				// Define the JSON structure in Go structs
				type Selector struct {
					IfNames []string `json:"ifNames"`
				}

				type ConfigItem struct {
					ResourceName string   `json:"resourceName"`
					RdmaHcaMax   int      `json:"rdmaHcaMax"`
					Selectors    Selector `json:"selectors"`
				}

				type Config struct {
					ConfigList []ConfigItem `json:"configList"`
				}

				config := Config{
					ConfigList: []ConfigItem{
						{
							ResourceName: "rdma_shared_device_ib",
							RdmaHcaMax:   63,
							Selectors:    Selector{IfNames: []string{mellanoxInfinibandInterfaceName}},
						},
						{
							ResourceName: "rdma_shared_device_eth",
							RdmaHcaMax:   63,
							Selectors:    Selector{IfNames: []string{mellanoxEthernetInterfaceName}},
						},
					},
				}

				// Convert to JSON
				jsonData, err := json.MarshalIndent(config, "", "  ")
				if err != nil {
					fmt.Println("Error marshalling JSON:", err)
					return
				}

				// Assign the generated JSON string
				newRDMASharedDevicePluginConfig := string(jsonData)

				glog.V(networkparams.LogLevel).Infof("New config data structure for NicClusterPolicy "+
					"rdmaSharedDevicePlugin for Ethernet '%s' and IB '%s' interfaces from env vars:",
					mellanoxEthernetInterfaceName, mellanoxInfinibandInterfaceName)
				fmt.Println(newRDMASharedDevicePluginConfig)

				nicClusterPolicyBuilder.Definition.Spec.RdmaSharedDevicePlugin.Config = &newRDMASharedDevicePluginConfig
			}

			if nvidiaNetworkConfig.UsePrecompiledOFED && ofedDriverImage != UndefinedValue {
				By("Delete RDMA test pods left over from previous runs")
				deleteRdmaTestPods(context.Background(), rdmaWorkloadNamespace)
				By("Replace existing NicClusterPolicy if present")
				deleteNicClusterPolicyIfExists(context.Background(), nicClusterPolicyBuilder.Definition.Name,
					nnoNamespace, 5*time.Minute)
			}

			_, policyErr := nicClusterPolicyBuilder.Get()
			policyCreated := k8serrors.IsNotFound(policyErr)
			if !policyCreated {
				Expect(policyErr).ToNot(HaveOccurred(), "cannot inspect existing NicClusterPolicy")
			}
			if policyCreated {
				By("Delete /opt/mofed-container/inventory RPMs directory on worker nodes")
				// Delete the "/opt/mofed-container/inventory" dir on each worker node
				rdmaWorkerNodes := []string{rdmaClientHostname, rdmaServerHostname}

				for i, workerNode := range rdmaWorkerNodes {
					glog.V(networkparams.LogLevel).Infof("Deleting MOFED RPMS dir on worker node '%d' named '%s'",
						i, workerNode)
					debugPodName := fmt.Sprintf("delete-rpm-pod-%d", i) // ensure unique name
					deleteMofedRPMDirOutput, err := rdmatest.DeleteMofedRpmDir(inittools.APIClient, debugPodName,
						"default", clusterArchitecture, workerNode)
					Expect(err).ToNot(HaveOccurred(), "Error deleting MOFED RPMs dir on worker node"+
						" '%s':   %v", workerNode, err)
					glog.V(networkparams.LogLevel).Infof("Output from deleting MOFED RPMS dir on worker node '%s'"+
						" : \n%s", workerNode, deleteMofedRPMDirOutput)
				}
			}

			By("Deploy NicClusterPolicy")
			createdNicClusterPolicyBuilder, err := nicClusterPolicyBuilder.Create()
			Expect(err).ToNot(HaveOccurred(), "Error Creating NicClusterPolicy from csv "+
				"almExamples  %v ", err)
			glog.V(networkparams.LogLevel).Infof("NicClusterPolicy '%s' is successfully created",
				createdNicClusterPolicyBuilder.Definition.Name)

			defer func() {
				if cleanupAfterTest && policyCreated {
					_, err := createdNicClusterPolicyBuilder.Delete()
					Expect(err).ToNot(HaveOccurred())
				}
			}()

			By("Pull the NicClusterPolicy just created from cluster, with updated fields")
			pulledNicClusterPolicy, err := nvidianetwork.PullNicClusterPolicy(inittools.APIClient,
				nnoNicClusterPolicyName)
			Expect(err).ToNot(HaveOccurred(), "error pulling NicClusterPolicy %s from cluster: "+
				" %v ", nnoNicClusterPolicyName, err)

			// Save the last live read before the cleanup defer can delete the policy.
			policyForGather := pulledNicClusterPolicy.Definition
			defer func() {
				if err := gatherNNOPolicy(policyForGather); err != nil {
					glog.Warningf("NNO policy gather failed: %v", err)
				}
			}()

			cpJSON, err := json.MarshalIndent(pulledNicClusterPolicy, "", " ")

			if err == nil {
				glog.V(networkparams.LogLevel).Infof("The NicClusterPolicy just created has name:  %v",
					pulledNicClusterPolicy.Definition.Name)
				glog.V(networkparams.LogLevel).Infof("The NicClusterPolicy just created marshalled "+
					"in json: %v", string(cpJSON))
			} else {
				glog.V(networkparams.LogLevel).Infof("Error Marshalling NicClusterPolicy into json:  %v",
					err)
			}

			nnoStepChecks["nic_cluster_policy_ready"] = nnoReportStatusRunning
			By("Wait up to 24 minutes for NicClusterPolicy to be ready")
			glog.V(networkparams.LogLevel).Infof("Waiting for NicClusterPolicy to be ready")
			err = wait.NicClusterPolicyReady(inittools.APIClient, nnoNicClusterPolicyName, 60*time.Second,
				24*time.Minute)

			glog.V(networkparams.LogLevel).Infof("error waiting for NicClusterPolicy to be Ready:  %v ", err)
			Expect(err).ToNot(HaveOccurred(), "error waiting for NicClusterPolicy to be Ready: "+
				" %v ", err)
			nnoStepChecks["nic_cluster_policy_ready"] = nnoReportStatusPassed

			By("Pull the ready NicClusterPolicy from cluster, with updated fields")
			pulledReadyNicClusterPolicy, err := nvidianetwork.PullNicClusterPolicy(inittools.APIClient,
				nnoNicClusterPolicyName)
			Expect(err).ToNot(HaveOccurred(), "error pulling NicClusterPolicy %s from cluster: "+
				" %v ", nnoNicClusterPolicyName, err)
			policyForGather = pulledReadyNicClusterPolicy.Definition
			readyOFED := pulledReadyNicClusterPolicy.Definition.Spec.OFEDDriver
			nnoStepOFEDVersion = readyOFED.Version
			nnoStepOFEDRepo = readyOFED.Repository
			nnoStepOFEDImage = readyOFED.Image
			nnoStepOFEDImageID = observedOFEDImageID(readyOFED.Image, precompiledSelectionPullSpec)
			if nvidiaNetworkConfig.OfedDriverPullSpec != "" {
				By("Verify the requested precompiled driver is configured and running")
				err = verifyExplicitPrecompiledOFEDDriver(selectedPrecompiledOFED)
				if err != nil {
					nnoStepChecks["requested_driver_policy"] = nnoReportStatusFailed
					nnoStepChecks["requested_driver_running"] = nnoReportStatusFailed
					Expect(err).ToNot(HaveOccurred(), "requested DOCA/OFED driver verification failed")
					return
				}
			}

			ncpReadyJSON, err := json.MarshalIndent(pulledReadyNicClusterPolicy, "", " ")

			if err == nil {
				glog.V(networkparams.LogLevel).Infof("The ready NicClusterPolicy just has name:  %v",
					pulledReadyNicClusterPolicy.Definition.Name)
				glog.V(networkparams.LogLevel).Infof("The ready NicClusterPolicy just marshalled "+
					"in json: %v", string(ncpReadyJSON))
			} else {
				glog.V(networkparams.LogLevel).Infof("Error Marshalling the ready NicClusterPolicy into "+
					"json:  %v", err)
			}

			By("Deploy MacvlanNetwork")
			glog.V(networkparams.LogLevel).Infof("Creating MacvlanNetwork from CSV almExamples")
			macvlanNetworkBuilder := nvidianetwork.NewMacvlanNetworkBuilderFromObjectString(inittools.APIClient,
				almExamples)

			By("Updating MacvlanNetworkBuilder object name from value in env vars")
			glog.V(networkparams.LogLevel).Infof("Updating MacvlanNetworkBuilder object value passed in "+
				"env variable '%s'", macvlanNetworkName)
			macvlanNetworkBuilder.Definition.Name = macvlanNetworkName

			By("Updating MacvlanNetworkBuilder object ipam and master from values in env vars")
			glog.V(networkparams.LogLevel).Infof("Updating MacvlanNetworkBuilder object ipam and " +
				"master with values passed in env variables")

			ipamConfig := fmt.Sprintf(
				`{"type": "whereabouts", "range": "%s", "gateway": "%s"}`,
				macvlanNetworkIPAMRange, macvlanNetworkIPAMGateway,
			)

			fmt.Println(ipamConfig)
			macvlanNetworkBuilder.Definition.Spec.IPAM = ipamConfig

			macvlanNetworkBuilder.Definition.Spec.Master = mellanoxEthernetInterfaceName

			By("Deploy MacvlanNetwork")
			createdMacvlanNetworkBuilder, err := macvlanNetworkBuilder.Create()
			Expect(err).ToNot(HaveOccurred(), "Error Creating MacvlanNetwork from csv "+
				"almExamples  %v ", err)
			glog.V(networkparams.LogLevel).Infof("MacvlanNetwork '%s' is successfully created",
				createdMacvlanNetworkBuilder.Definition.Name)

			defer func() {
				if cleanupAfterTest {
					_, err := createdMacvlanNetworkBuilder.Delete()
					Expect(err).ToNot(HaveOccurred())
				}
			}()

			By("Pull the MacvlanNetwork just created from cluster, with updated fields")
			pulledMacvlanNetwork, err := nvidianetwork.PullMacvlanNetwork(inittools.APIClient, macvlanNetworkName)
			Expect(err).ToNot(HaveOccurred(), "error pulling MacvlanNetwork %s from cluster: "+
				" %v ", macvlanNetworkName, err)

			mvnJSON, err := json.MarshalIndent(pulledMacvlanNetwork, "", " ")

			if err == nil {
				glog.V(networkparams.LogLevel).Infof("The MacvlanNetwork just created has name:  %v",
					pulledMacvlanNetwork.Definition.Name)
				glog.V(networkparams.LogLevel).Infof("The MacvlanNetwork just created marshalled "+
					"in json: %v", string(mvnJSON))
			} else {
				glog.V(networkparams.LogLevel).Infof("Error Marshalling MacvlanNetwork into json:  %v",
					err)
			}

			By("Wait up to 5 minutes for MacvlanNetwork to be ready")
			glog.V(networkparams.LogLevel).Infof("Waiting for MacvlanNetwork to be ready")
			err = wait.MacvlanNetworkReady(inittools.APIClient, macvlanNetworkName, 60*time.Second,
				5*time.Minute)

			glog.V(networkparams.LogLevel).Infof("error waiting for MacvlanNetwork to be Ready:  %v ", err)
			Expect(err).ToNot(HaveOccurred(), "error waiting for MacvlanNetwork to be Ready: "+
				" %v ", err)

			By("Pull the ready MacvlanNetwork from cluster, with updated fields")
			pulledReadyMacvlanNetwork, err := nvidianetwork.PullMacvlanNetwork(inittools.APIClient, macvlanNetworkName)
			Expect(err).ToNot(HaveOccurred(), "error pulling MacvlanNetwork %s from cluster: "+
				" %v ", macvlanNetworkName, err)

			mvnReadyJSON, err := json.MarshalIndent(pulledReadyMacvlanNetwork, "", " ")

			if err == nil {
				glog.V(networkparams.LogLevel).Infof("The ready MacvlanNetwork just has name:  %v",
					pulledReadyMacvlanNetwork.Definition.Name)
				glog.V(networkparams.LogLevel).Infof("The ready MacvlanNetwork just marshalled "+
					"in json: %v", string(mvnReadyJSON))
			} else {
				glog.V(networkparams.LogLevel).Infof("Error Marshalling the ready MacvlanNetwork into "+
					"json:  %v", err)
			}

			By("Deploy IPoIBNetwork")
			glog.V(networkparams.LogLevel).Infof("Creating IPoIBNetwork from CSV almExamples")
			ipoibNetworkBuilder := nvidianetwork.NewIPoIBNetworkBuilderFromObjectString(inittools.APIClient,
				almExamples)

			By("Updating IPoIBNetworkBuilder object name from value in env vars")
			glog.V(networkparams.LogLevel).Infof("Updating IPoIBNetworkBuilder object value passed in "+
				"env variable '%s'", ipoibNetworkName)
			ipoibNetworkBuilder.Definition.Name = ipoibNetworkName

			By("Updating IPoIBNetworkBuilder object ipam and master from values in env vars")
			glog.V(networkparams.LogLevel).Infof("Updating IPoIBNetworkBuilder object ipam and " +
				"master with values passed in env variables")
			/*
			   ipam: |
			     {
			       "type": "whereabouts",
			       "range": "192.168.6.225/28",
			       "exclude": [
			        "192.168.6.229/30",
			        "192.168.6.236/32"
			       ]
			     }
			   master: ibs1f1
			*/

			ipoibIpamConfig := fmt.Sprintf(
				`{"type": "whereabouts", "range": "%s", "exclude": ["%s", "%s"]}`,
				ipoibNetworkIPAMRange, ipoibNetworkIPAMExcludeIP1, ipoibNetworkIPAMExcludeIP2,
			)

			fmt.Println(ipoibIpamConfig)
			ipoibNetworkBuilder.Definition.Spec.IPAM = ipoibIpamConfig

			ipoibNetworkBuilder.Definition.Spec.Master = mellanoxInfinibandInterfaceName

			By("Deploy IPoIBNetwork")
			createdIPoIBNetworkBuilder, err := ipoibNetworkBuilder.Create()
			Expect(err).ToNot(HaveOccurred(), "Error Creating IPoIBNetwork from csv "+
				"almExamples  %v ", err)
			glog.V(networkparams.LogLevel).Infof("IPoIBNetwork '%s' is successfully created",
				createdIPoIBNetworkBuilder.Definition.Name)

			defer func() {
				if cleanupAfterTest {
					_, err := createdIPoIBNetworkBuilder.Delete()
					Expect(err).ToNot(HaveOccurred())
				}
			}()

			By("Pull the IPoIBNetwork just created from cluster, with updated fields")
			pulledIPoIBNetwork, err := nvidianetwork.PullIPoIBNetwork(inittools.APIClient, ipoibNetworkName)
			Expect(err).ToNot(HaveOccurred(), "error pulling IPoIBNetwork %s from cluster: "+
				" %v ", ipoibNetworkName, err)

			ipoibJSON, err := json.MarshalIndent(pulledIPoIBNetwork, "", " ")

			if err == nil {
				glog.V(networkparams.LogLevel).Infof("The IPoIBNetwork just created has name:  %v",
					pulledIPoIBNetwork.Definition.Name)
				glog.V(networkparams.LogLevel).Infof("The IPoIBNetwork just created marshalled "+
					"in json: %v", string(ipoibJSON))
			} else {
				glog.V(networkparams.LogLevel).Infof("Error Marshalling IPoIBNetwork into json:  %v",
					err)
			}

			By("Wait up to 5 minutes for IPoIBNetwork to be ready")
			glog.V(networkparams.LogLevel).Infof("Waiting for IPoIBNetwork to be ready")
			err = wait.IPoIBNetworkReady(inittools.APIClient, ipoibNetworkName, 60*time.Second,
				5*time.Minute)

			glog.V(networkparams.LogLevel).Infof("error waiting for IPoIBNetwork to be Ready:  %v ", err)
			Expect(err).ToNot(HaveOccurred(), "error waiting for IPoIBNetwork to be Ready: "+
				" %v ", err)

			By("Pull the ready IPoIBNetwork from cluster, with updated fields")
			pulledReadyIPoIBNetwork, err := nvidianetwork.PullIPoIBNetwork(inittools.APIClient, ipoibNetworkName)
			Expect(err).ToNot(HaveOccurred(), "error pulling IPoIBNetwork %s from cluster: "+
				" %v ", ipoibNetworkName, err)

			ipoibReadyJSON, err := json.MarshalIndent(pulledReadyIPoIBNetwork, "", " ")

			if err == nil {
				glog.V(networkparams.LogLevel).Infof("The ready IPoIBNetwork just has name:  %v",
					pulledReadyIPoIBNetwork.Definition.Name)
				glog.V(networkparams.LogLevel).Infof("The ready IPoIBNetwork just marshalled "+
					"in json: %v", string(ipoibReadyJSON))
			} else {
				glog.V(networkparams.LogLevel).Infof("Error Marshalling the ready IPoIBNetwork into "+
					"json:  %v", err)
			}

		})

		It("Run RDMA connectivity test with ib_write_bw", Label("rdma-shared-dev"), func() {
			nnoStepChecks["rdma_shared_device"] = nnoReportStatusRunning
			if nvidiaNetworkConfig.OfedDriverPullSpec != "" {
				nnoStepChecks["precompiled_selection"] = nnoReportStatusRunning
				By("Verify the requested driver remained active after GPU Operator installation")
				selected, err := selectPrecompiledOFEDDriver(nvidiaNetworkConfig.OfedDriverPullSpec, currentNNOCSVVersion)
				Expect(err).ToNot(HaveOccurred(), "requested DOCA/OFED image no longer matches this cluster")
				Expect(selected).ToNot(BeNil(), "requested DOCA/OFED image was not resolved")
				err = verifyExplicitPrecompiledOFEDDriver(selected)
				if err != nil {
					nnoStepChecks["requested_driver_running"] = nnoReportStatusFailed
					Expect(err).ToNot(HaveOccurred(), "requested DOCA/OFED driver is not running for GPUDirect")
					return
				}
			}

			var (
				rdmaServerPodNamePrefix = "rdma-shared-dev-server-ci"
				rdmaClientPodNamePrefix = "rdma-shared-dev-client-ci"
			)

			rdmaServerPodName := rdmaServerPodNamePrefix + "-" + rdmaLinkType
			rdmaClientPodName := rdmaClientPodNamePrefix + "-" + rdmaLinkType

			By("Starting RDMA connectivity test with ib_write_bw testcase")
			glog.V(networkparams.LogLevel).Infof("\nStarting RDMA connectivity test with ib_write_bw testcase")

			By("Create ib_write_bw server workload pod")
			glog.V(networkparams.LogLevel).Infof("Create ib_write_bw server workload pod '%s'", rdmaServerPodName)

			// need to set the network name ipoibNetworkName or  macvlanNetworkName
			workloadPodNetworkName := UndefinedValue

			switch rdmaLinkType {
			case "infiniband":
				glog.V(networkparams.LogLevel).Infof("rdmaLinkType is set to infiniband, setting workload "+
					"pod network name to ipoibnetwork cr name: '%s'", ipoibNetworkName)
				workloadPodNetworkName = ipoibNetworkName
			case "ethernet":
				glog.V(networkparams.LogLevel).Infof("rdmaLinkType is set to 'ethernet', setting workload "+
					"pod network name to macvlanNetworkName cr name: '%s'", macvlanNetworkName)
				workloadPodNetworkName = macvlanNetworkName
			}

			rdmaServerPod := rdmatest.CreateRdmaWorkloadPod(rdmaServerPodName,
				rdmaWorkloadNamespace, withCuda, "server", rdmaServerHostname, rdmaMlxDevice,
				workloadPodNetworkName, rdmaTestImage, rdmaLinkType, "none", rdmaNetworkType)

			createdRdmaServerPod, err := inittools.APIClient.Pods(rdmaServerPod.Namespace).Create(context.TODO(),
				rdmaServerPod, metav1.CreateOptions{})

			// DEBUG:
			glog.V(networkparams.LogLevel).Infof("####### Server side - Debug:  err '%v'", err)

			Expect(err).ToNot(HaveOccurred(), "error creating RDMA Server '%s' in cluster: %v",
				rdmaServerPodName, err)

			glog.V(networkparams.LogLevel).Infof("Successfully created RDMA ib_write_bw server workload pod '%s'",
				createdRdmaServerPod.Name)

			By("Wait 4 minutes for RDMA server pod to be running")
			glog.V(networkparams.LogLevel).Infof("Waiting for 4 minutes for the RDMA server to be running")
			time.Sleep(4 * time.Minute)

			By("Get the interface net1 IP address in the ib_write_bw server workload pod")
			glog.V(networkparams.LogLevel).Infof("Get the interface net1 interface Ip address in the "+
				"ib_write_bw server workload pod '%s'", rdmaServerPodName)

			net1IntIpAddrServer, err := rdmatest.GetMyServerIP(inittools.APIClient, rdmaServerPodName,
				rdmaWorkloadNamespace, "net1")

			Expect(err).ToNot(HaveOccurred(), "error getting RDMA Server '%s' net1 interface ip "+
				"address: %v", rdmaServerPodName, err)

			glog.V(networkparams.LogLevel).Infof("RDMA Server interface net1 IP address captured: '%s'",
				net1IntIpAddrServer)
			Expect(net1IntIpAddrServer).ToNot(BeNil(), fmt.Sprintf("error RDMA Server '%s' net1 interface "+
				"IP address: '%s' is null", rdmaServerPodName, net1IntIpAddrServer))

			By("Create ib_write_bw client workload pod")
			glog.V(networkparams.LogLevel).Infof("Create ib_write_bw Client workload pod '%s' and "+
				"passing server ip address '%s'", rdmaClientPodName, net1IntIpAddrServer)

			rdmaClientPod := rdmatest.CreateRdmaWorkloadPod(rdmaClientPodName, rdmaWorkloadNamespace, withCuda,
				"client", rdmaClientHostname, rdmaMlxDevice, workloadPodNetworkName, rdmaTestImage,
				rdmaLinkType, net1IntIpAddrServer, rdmaNetworkType)

			createdRdmaClientPod, err := inittools.APIClient.Pods(rdmaClientPod.Namespace).Create(context.TODO(),
				rdmaClientPod, metav1.CreateOptions{})

			// DEBUG:
			glog.V(networkparams.LogLevel).Infof("####### Client side - Debug:  err '%v'", err)

			Expect(err).ToNot(HaveOccurred(), "error creating RDMA Client '%s' in cluster: %v",
				rdmaClientPodName, err)

			glog.V(networkparams.LogLevel).Infof("RDMA Client workload pod '%s' was successfully created in "+
				"namespace '%s' and passed server IP Address '%s'", createdRdmaClientPod.Name,
				createdRdmaClientPod.Namespace, net1IntIpAddrServer)

			// Later remove sleep time and detect when RDMA test has completed
			By("Wait 7 minutes for RDMA ib_write_bw tests to complete")
			glog.V(networkparams.LogLevel).Infof("Waiting for 7 minutes for the RDMA ib_write_bw tests to " +
				"complete")
			time.Sleep(7 * time.Minute)

			By("Collect logs from RDMA ib_write_bw tests from server workload pod")
			glog.V(networkparams.LogLevel).Infof("Collect logs from RDMA ib_write_bw tests from server " +
				"workload pod")

			serverLogs, err := rdmatest.GetPodLogs(inittools.APIClient, rdmaWorkloadNamespace, rdmaServerPodName)

			Expect(err).ToNot(HaveOccurred(), "error collecting RDMA server '%s' pod logs: %v",
				rdmaServerPodName, err)

			glog.V(networkparams.LogLevel).Infof("RDMA server logs collected: \n'%s'", serverLogs)

			By("Parse logs from RDMA ib_write_bw tests from server workload pod")
			parseLogsMap, err := rdmatest.ParseRdmaOutput(serverLogs)
			Expect(err).ToNot(HaveOccurred(), "error parsing RDMA server '%s' pod logs: %v",
				rdmaServerPodName, err)

			// Pretty print JSON output
			jsonParseLogsMap, err := json.MarshalIndent(parseLogsMap, "", "  ")
			Expect(err).ToNot(HaveOccurred(), "error formatting parsed RDMA server pod logs: %v", err)

			glog.V(networkparams.LogLevel).Infof("Parsed and formatted RDMA server logs: \n'%s'",
				string(jsonParseLogsMap))

			By("Validate logs from RDMA ib_write_bw tests from server workload pod")
			rdmaTestPassFail, err := rdmatest.ValidateRDMAResults(parseLogsMap)
			for metricName, outputName := range map[string]string{
				"bandwidth_gbps":    "BW_Avg_Gbps",
				"message_rate_mpps": "MsgRate_Mpps",
			} {
				if value, ok := parseLogsMap[outputName]; ok {
					if parsed, parseErr := strconv.ParseFloat(value, 64); parseErr == nil {
						nnoStepMetrics[metricName] = parsed
					}
				}
			}

			Expect(rdmaTestPassFail).ToNot(BeFalse(), "RDMA test workload execution was FAILED, "+
				"errors encountered: %v", err)
			nnoStepChecks["rdma_shared_device"] = nnoReportStatusPassed
			glog.V(networkparams.LogLevel).Infof("RDMA test validation has PASSED.  Successful test !")
		})

		// RDMA Legacy SRIOV testcase
		It("Run RDMA connectivity test with ib_write_bw", Label("rdma-legacy-sriov"), func() {

			By("Starting RDMA Legacy SRIOV connectivity test with ib_write_bw testcase")

			var (
				rdmaServerPodNamePrefix = "rdma-legacy-sriov-server-ci"
				rdmaClientPodNamePrefix = "rdma-legacy-sriov-client-ci"
			)

			rdmaServerPodName := rdmaServerPodNamePrefix + "-" + rdmaLinkType

			rdmaClientPodName := rdmaClientPodNamePrefix + "-" + rdmaLinkType

			By("Starting RDMA connectivity test with ib_write_bw testcase")
			glog.V(networkparams.LogLevel).Infof("\nStarting RDMA Legacy SRIOV connectivity test " +
				"with ib_write_bw testcase")

			By("Create ib_write_bw server workload pod")
			glog.V(networkparams.LogLevel).Infof("Create ib_write_bw server workload pod '%s'",
				rdmaServerPodName)

			// For SRIOV we need to find the RDMA device ids for both server and client
			// One way to do that is run `rdma link show` inside oc debug pod, but the workload
			// rdma-tools container will dynamically find it at runtime

			var rdmaCmd = []string{
				"sh",
				"-c",
				"rdma link show"}

			// For arm64 architecture image: quay.io/wabouham/ecosys-nvidia/ubi9-tools-arm64:0.0.1

			rdmaLinkShowCmdLogClientHostOutput, err := rdmatest.RunCommandsOnSpecificNode(inittools.APIClient,
				"oc-debug-busy-pod-client", rdmaWorkloadNamespace, clusterArchitecture, rdmaClientHostname,
				rdmaCmd)

			if err != nil {
				glog.V(networkparams.LogLevel).Infof("Failed to run RDMA cmd '%s' in debug node pod : %s",
					rdmaCmd, err.Error())
			}

			glog.V(networkparams.LogLevel).Infof("Log returned from RunCommandsOnSpecificNode(): \n'%s'",
				rdmaLinkShowCmdLogClientHostOutput)

			rdmaLinkShowCmdLogServerHostOutput, err := rdmatest.RunCommandsOnSpecificNode(inittools.APIClient,
				"oc-debug-busy-pod-server", rdmaWorkloadNamespace, clusterArchitecture, rdmaServerHostname,
				rdmaCmd)

			if err != nil {
				glog.V(networkparams.LogLevel).Infof("Failed to run RDMA cmd '%s' in debug node pod : %s",
					rdmaCmd, err.Error())
			}

			glog.V(networkparams.LogLevel).Infof("Log returned from RunCommandsOnSpecificNode: \n'%s'",
				rdmaLinkShowCmdLogServerHostOutput)

			// NO Need to parse the mlx5_x device id from the logs

			rdmaServerPod := rdmatest.CreateRdmaWorkloadPod(rdmaServerPodName, rdmaWorkloadNamespace, withCuda,
				"server", rdmaServerHostname, "sriov", sriovNetworkName, rdmaTestImage, rdmaLinkType,
				"none", rdmaNetworkType)

			createdRdmaServerPod, err := inittools.APIClient.Pods(rdmaServerPod.Namespace).Create(context.TODO(),
				rdmaServerPod, metav1.CreateOptions{})

			// DEBUG:
			glog.V(networkparams.LogLevel).Infof("####### Server side - Debug:  err '%v'", err)

			Expect(err).ToNot(HaveOccurred(), "error creating RDMA Server '%s' in cluster: %v",
				rdmaServerPodName, err)

			glog.V(networkparams.LogLevel).Infof("Successfully created RDMA ib_write_bw server workload pod '%s'",
				createdRdmaServerPod.Name)

			By("Wait 4 minutes for RDMA server pod to be running")
			glog.V(networkparams.LogLevel).Infof("Waiting for 4 minutes for the RDMA server to be running")
			time.Sleep(4 * time.Minute)

			By("Get the interface net1 IP address in the ib_write_bw server workload pod")
			glog.V(networkparams.LogLevel).Infof("Get the interface net1 interface Ip address in the "+
				"ib_write_bw server workload pod '%s'", rdmaServerPodName)

			net1IntIpAddrServer, err := rdmatest.GetMyServerIP(inittools.APIClient, rdmaServerPodName,
				rdmaWorkloadNamespace, "net1")

			Expect(err).ToNot(HaveOccurred(), "error getting RDMA Server '%s' net1 interface ip "+
				"address: %v", rdmaServerPodName, err)

			glog.V(networkparams.LogLevel).Infof("RDMA Server interface net1 IP address captured: '%s'",
				net1IntIpAddrServer)
			Expect(net1IntIpAddrServer).ToNot(BeNil(), fmt.Sprintf("error RDMA Server '%s' net1 interface "+
				"IP address: '%s' is null", rdmaServerPodName, net1IntIpAddrServer))

			By("Create ib_write_bw client workload pod")
			glog.V(networkparams.LogLevel).Infof("Create ib_write_bw Client workload pod '%s' and "+
				"passing server ip address '%s'", rdmaClientPodName, net1IntIpAddrServer)

			// Debug:
			glog.V(networkparams.LogLevel).Infof("withCuda switch for RDMA workload is set to '%s'",
				withCuda)

			rdmaClientPod := rdmatest.CreateRdmaWorkloadPod(rdmaClientPodName, rdmaWorkloadNamespace, withCuda,
				"client", rdmaClientHostname, "sriov", sriovNetworkName, rdmaTestImage,
				rdmaLinkType, net1IntIpAddrServer, rdmaNetworkType)

			createdRdmaClientPod, err := inittools.APIClient.Pods(rdmaClientPod.Namespace).Create(context.TODO(),
				rdmaClientPod, metav1.CreateOptions{})

			// DEBUG:
			glog.V(networkparams.LogLevel).Infof("####### Client side - Debug:  err '%v'", err)

			Expect(err).ToNot(HaveOccurred(), "error creating RDMA Client '%s' in cluster: %v",
				rdmaClientPodName, err)

			glog.V(networkparams.LogLevel).Infof("RDMA Client workload pod '%s' was successfully created in "+
				"namespace '%s' and passed server IP Address '%s'", createdRdmaClientPod.Name,
				createdRdmaClientPod.Namespace, net1IntIpAddrServer)

			// Later remove sleep time and detect when RDMA test has completed
			By("Wait 7 minutes for RDMA ib_write_bw tests to complete")
			glog.V(networkparams.LogLevel).Infof("Waiting for 7 minutes for the RDMA ib_write_bw tests to " +
				"complete")
			time.Sleep(7 * time.Minute)

			By("Collect logs from RDMA ib_write_bw tests from server workload pod")
			glog.V(networkparams.LogLevel).Infof("Collect logs from RDMA ib_write_bw tests from server " +
				"workload pod")

			serverLogs, err := rdmatest.GetPodLogs(inittools.APIClient, rdmaWorkloadNamespace, rdmaServerPodName)

			Expect(err).ToNot(HaveOccurred(), "error collecting RDMA server '%s' pod logs: %v",
				rdmaServerPodName, err)

			glog.V(networkparams.LogLevel).Infof("RDMA server logs collected: \n'%s'", serverLogs)

			By("Parse logs from RDMA ib_write_bw tests from server workload pod")
			parseLogsMap, err := rdmatest.ParseRdmaOutput(serverLogs)
			Expect(err).ToNot(HaveOccurred(), "error parsing RDMA server '%s' pod logs: %v",
				rdmaServerPodName, err)

			// Pretty print JSON output
			jsonParseLogsMap, err := json.MarshalIndent(parseLogsMap, "", "  ")
			Expect(err).ToNot(HaveOccurred(), "error formatting parsed RDMA server pod logs: %v", err)

			glog.V(networkparams.LogLevel).Infof("Parsed and formatted RDMA server logs: \n'%s'",
				string(jsonParseLogsMap))

			By("Validate logs from RDMA ib_write_bw tests from server workload pod")
			rdmaTestPassFail, err := rdmatest.ValidateRDMAResults(parseLogsMap)

			Expect(rdmaTestPassFail).ToNot(BeFalse(), "RDMA test workload execution was FAILED, "+
				"errors encountered: %v", err)
			glog.V(networkparams.LogLevel).Infof("RDMA test validation has PASSED.  Successful test !")

			////// debug end

		})

	})
})

func nnoCSV(ready bool) (*v1alpha1.ClusterServiceVersion, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if ready && !deployFromBundle {
		subs, err := inittools.APIClient.Subscriptions(nnoNamespace).List(ctx, metav1.ListOptions{})
		if err != nil {
			return nil, err
		}
		for _, sub := range subs.Items {
			if sub.Spec == nil || sub.Spec.Package != nnoPackage {
				continue
			}
			if sub.Name != nnoSubscriptionName {
				return nil, fmt.Errorf("NNO belongs to subscription %s; refusing to adopt it", sub.Name)
			}
			if SubscriptionChannel != UndefinedValue && sub.Spec.Channel != SubscriptionChannel {
				return nil, fmt.Errorf("NNO subscription is on %s, requested %s", sub.Spec.Channel, SubscriptionChannel)
			}
		}
	}
	csvs, err := inittools.APIClient.ClusterServiceVersions(nnoNamespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	return nvidianetwork.FindNNOCSV(csvs.Items, ready)
}

func verifyNNOFamily(requested, installed string) error {
	expected, err := nvidianetwork.NNOReleaseFamily(requested)
	if err != nil {
		return nil
	} // Preserve legacy/custom unversioned requests.
	actual, err := nvidianetwork.NNOReleaseFamily(installed)
	if err != nil {
		return err
	}
	if expected != actual {
		return fmt.Errorf("installed NNO %s does not match requested %s", installed, requested)
	}
	return nil
}

func readBundleCSV(image string) (*v1alpha1.ClusterServiceVersion, error) {
	directory, err := os.MkdirTemp("", "nno-bundle-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(directory) }()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	secret, err := inittools.APIClient.Secrets("openshift-config").Get(ctx, "pull-secret", metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	auth := filepath.Join(directory, "auth.json")
	if err := os.WriteFile(auth, secret.Data[corev1.DockerConfigJsonKey], 0600); err != nil {
		return nil, err
	}
	manifests := filepath.Join(directory, "manifests")
	if err := os.Mkdir(manifests, 0700); err != nil {
		return nil, err
	}
	if output, err := exec.CommandContext(ctx, "oc", "image", "extract", image,
		"--path=/manifests/:"+manifests, "--only-files", "--registry-config="+auth).CombinedOutput(); err != nil {
		return nil, fmt.Errorf("read bundle manifests: %w: %s", err, output)
	}
	entries, err := os.ReadDir(manifests)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(manifests, entry.Name()))
		if err != nil {
			return nil, err
		}
		var csv v1alpha1.ClusterServiceVersion
		if err := yaml.Unmarshal(data, &csv); err != nil {
			return nil, err
		}
		if csv.Kind == "ClusterServiceVersion" && strings.HasPrefix(csv.Name, nnoPackage+".") {
			return &csv, nil
		}
	}
	return nil, fmt.Errorf("bundle has no NVIDIA Network Operator CSV")
}

// resolveRequestedPrecompiledDriver reuses image matching and publishes the
// preparation skip result when no compatible image exists for both workers.
func resolveRequestedPrecompiledDriver(nnoVersion string) *nvidianetwork.OFEDImage {
	By("Resolve the precompiled driver for the requested NNO family and both RDMA workers")
	selected, err := selectPrecompiledOFEDDriver(nvidiaNetworkConfig.OfedDriverPullSpec, nnoVersion)
	Expect(err).ToNot(HaveOccurred(), "precompiled DOCA/OFED image resolution failed")
	if selected == nil {
		if nvidiaNetworkConfig.PreparePrecompiledOnly {
			err := os.WriteFile(filepath.Join(os.Getenv("SHARED_DIR"), "skip-nno-precompiled"),
				[]byte(precompiledOFEDSkipReason+"\n"), 0644)
			Expect(err).NotTo(HaveOccurred(), "cannot publish precompiled skip reason")
		}
		precompiledOFEDSkipped = true
		Skip(precompiledOFEDSkipReason)
	}
	By(fmt.Sprintf("Using precompiled DOCA/OFED image %s", selected.PullSpec()))
	return selected
}

func selectPrecompiledOFEDDriver(requestedPullSpec, nnoVersion string) (selected *nvidianetwork.OFEDImage, selectionErr error) {
	precompiledSelectionOutcome = "selection_error"
	precompiledSelectionError = ""
	nnoStepChecks["precompiled_selection"] = nnoReportStatusRunning
	defer func() {
		switch {
		case selectionErr != nil:
			precompiledSelectionError = selectionErr.Error()
			nnoStepChecks["precompiled_selection"] = nnoReportStatusFailed
		case selected == nil:
			nnoStepChecks["precompiled_selection"] = nnoReportStatusNotFound
		default:
			nnoStepChecks["precompiled_selection"] = nnoReportStatusPassed
		}
	}()
	precompiledSelectionKernel = ""
	precompiledSelectionArchitecture = ""
	precompiledSelectionVersion = ""
	precompiledSelectionPullSpec = ""
	networkNodeSelector := fmt.Sprintf("%s=,%s=true",
		inittools.GeneralConfig.WorkerLabel, nvidiaNetworkLabel)
	workerNodes, err := nodes.List(inittools.APIClient,
		metav1.ListOptions{LabelSelector: networkNodeSelector})
	if err != nil {
		return nil, fmt.Errorf("failed to list Mellanox worker nodes for precompiled OFED selection: %w", err)
	}
	if len(workerNodes) == 0 {
		return nil, fmt.Errorf("no Mellanox worker nodes found for precompiled OFED selection")
	}

	rdmaWorkers := make([]*corev1.Node, 0, 2)
	for _, workerName := range []string{rdmaClientHostname, rdmaServerHostname} {
		var workerNode *corev1.Node
		for _, worker := range workerNodes {
			if worker.Object.Name == workerName {
				workerNode = worker.Object
				break
			}
		}
		if workerNode == nil {
			return nil, fmt.Errorf("RDMA worker %s is not a Mellanox worker", workerName)
		}
		rdmaWorkers = append(rdmaWorkers, workerNode)
	}
	node := rdmaWorkers[0]
	kernelVersion := node.Status.NodeInfo.KernelVersion
	architecture := node.Status.NodeInfo.Architecture
	precompiledSelectionKernel = kernelVersion
	precompiledSelectionArchitecture = architecture
	if kernelVersion == "" {
		return nil, fmt.Errorf("worker node %s has an empty kernel version", node.Name)
	}
	if architecture == "" {
		return nil, fmt.Errorf("worker node %s has an empty architecture", node.Name)
	}

	ocpVersion, err := inittools.GetOpenShiftVersion()
	if err != nil {
		return nil, fmt.Errorf("failed to read OpenShift version for precompiled OFED matching: %w", err)
	}

	workers := make([]nvidianetwork.OFEDWorker, 0, len(rdmaWorkers))
	for _, node := range rdmaWorkers {
		osTag, err := nvidianetwork.NodeOSTag(node.Labels, ocpVersion)
		if err != nil {
			return nil, fmt.Errorf("OS tag for worker %s: %w", node.Name, err)
		}
		worker := nvidianetwork.OFEDWorker{KernelVersion: node.Status.NodeInfo.KernelVersion,
			OSTag: osTag, Architecture: node.Status.NodeInfo.Architecture}
		if nvidiaNetworkConfig.PreparePrecompiledOnly && len(workers) > 0 && worker != workers[0] {
			return nil, fmt.Errorf("preparation requires identical kernel, OS tag and architecture on both RDMA workers; worker %s differs", node.Name)
		}
		workers = append(workers, worker)
		if requestedPullSpec != "" {
			selected, err = nvidianetwork.ParseExplicitPrecompiledOFEDPullSpec(requestedPullSpec,
				worker.KernelVersion, worker.OSTag, worker.Architecture)
			if err != nil {
				return nil, fmt.Errorf("requested driver does not match worker %s: %w", node.Name, err)
			}
		}
	}
	osTag := workers[0].OSTag
	if requestedPullSpec == "" {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		selectDriver := nvidianetwork.SelectPrecompiledOFEDForNNO
		if nvidiaNetworkConfig.PreparePrecompiledOnly {
			selectDriver = nvidianetwork.SelectDailyPrecompiledOFED
		}
		selected, err = selectDriver(ctx, nvidianetwork.NewStagingCatalogClient(inittools.APIClient), workers, nnoVersion)
	}
	if err != nil {
		return nil, fmt.Errorf("precompiled OFED image resolution failed for kernel %s and OS tag %s: %w",
			kernelVersion, osTag, err)
	}
	if selected == nil {
		precompiledSelectionOutcome = "no_match"
		precompiledOFEDSkipReason = fmt.Sprintf(
			"no compatible precompiled DOCA/OFED pair for NNO %s, kernel %s / OS tag %s / %s on both RDMA workers; skipping precompiled run",
			nnoVersion, kernelVersion, osTag, architecture)

		return nil, nil
	}

	pullSpec := selected.PullSpec()
	explicit := requestedPullSpec != ""
	if !explicit {
		testenv.Record(testenv.OFEDImage, pullSpec)
	}

	policyVersion := selected.Version
	var manifestDigest string
	prepareDigest := nvidiaNetworkConfig.PreparePrecompiledOnly && selected.RequiresManifestDigest()
	if prepareDigest {
		manifestDigest, err = resolveDailyOFEDDigest(pullSpec, architecture, explicit)
		if err != nil {
			return nil, err
		}
	}
	if explicit {
		if err := nvidianetwork.VerifyOFEDReleaseFamily(nnoVersion, selected.Version); err != nil {
			return nil, err
		}
		if !nvidiaNetworkConfig.PreparePrecompiledOnly {
			manifestDigest, err = explicitOFEDManifestDigest(selected)
			if err != nil {
				return nil, err
			}
			policyVersion, _, err = selected.ExplicitPolicyTarget(manifestDigest)
			if err != nil {
				return nil, err
			}
		}
		testenv.RecordOFED(pullSpec, manifestDigest)
	} else {
		testenv.Record(testenv.OFEDManifestDigest, manifestDigest)
	}
	if prepareDigest {
		if err := writePreparedOFEDDigest(pullSpec, manifestDigest); err != nil {
			return nil, err
		}
	}

	precompiledSelectionOutcome = "selected"
	precompiledSelectionVersion = selected.Version
	precompiledSelectionPullSpec = pullSpec
	ofedDriverRepository = selected.Repository
	ofedDriverImage = selected.Image
	ofedDriverVersion = policyVersion
	glog.V(networkparams.LogLevel).Infof(
		"Selected precompiled DOCA/OFED image %s (NicClusterPolicy version=%s)",
		pullSpec, ofedDriverVersion)

	return selected, nil
}

func resolveDailyOFEDDigest(image, architecture string, explicit bool) (string, error) {
	if explicit && testenv.IsReplay() {
		if pinned := os.Getenv(signedDriverManifestDigestEnv); ofedDigestPattern.MatchString(pinned) {
			return pinned, nil
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	authDir, err := os.MkdirTemp("", "nno-precompiled-auth-")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(authDir) }()
	if output, err := exec.CommandContext(ctx, "oc", "extract", "secret/pull-secret", "-n", "openshift-config",
		"--keys=.dockerconfigjson", "--to="+authDir).CombinedOutput(); err != nil {
		return "", fmt.Errorf("extract staging credentials: %w: %s", err, output)
	}

	command := exec.CommandContext(ctx, "oc", "image", "info", image, "-o", "json",
		"--filter-by-os=linux/"+architecture, "--registry-config="+filepath.Join(authDir, ".dockerconfigjson"))
	var stderr strings.Builder
	command.Stderr = &stderr
	output, err := command.Output()
	if err != nil {
		return "", fmt.Errorf("resolve precompiled image %q: %w: %s", image, err, stderr.String())
	}
	var info struct {
		Digest string `json:"digest"`
		Config struct {
			OS           string `json:"os"`
			Architecture string `json:"architecture"`
		} `json:"config"`
	}
	if err := json.Unmarshal(output, &info); err != nil {
		return "", fmt.Errorf("decode image info for %q: %w", image, err)
	}
	if info.Config.OS != "linux" || info.Config.Architecture != architecture || !ofedDigestPattern.MatchString(info.Digest) {
		return "", fmt.Errorf("registry returned no valid manifest digest for %s on linux/%s", image, architecture)
	}

	return info.Digest, nil
}

func writePreparedOFEDDigest(image, digest string) error {
	return os.WriteFile(filepath.Join(os.Getenv("SHARED_DIR"), nnoPrecompiledDigestFile),
		[]byte(image+"@"+digest+"\n"), 0644)
}

func explicitOFEDManifestDigest(selected *nvidianetwork.OFEDImage) (string, error) {
	if os.Getenv("NNO_STEP_NAME") != nnoStepPrecompiled || !selected.RequiresManifestDigest() {
		return os.Getenv(signedDriverManifestDigestEnv), nil
	}

	data, err := os.ReadFile(filepath.Join(os.Getenv("SHARED_DIR"), nnoPrecompiledDigestFile))
	if err != nil {
		return "", fmt.Errorf("read prepared manifest digest: %w", err)
	}
	image, digest, _ := strings.Cut(strings.TrimSpace(string(data)), "@")
	if image != selected.PullSpec() || !ofedDigestPattern.MatchString(digest) {
		return "", fmt.Errorf("prepared manifest digest does not match %q", selected.PullSpec())
	}
	return digest, nil
}
