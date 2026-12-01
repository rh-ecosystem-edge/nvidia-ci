package cnv

import "time"

const (
	// OperatorNamespace is the namespace where OpenShift Virtualization (CNV) and its
	// operands are installed.
	OperatorNamespace = "openshift-cnv"

	// OperatorGroupName is the name of the OperatorGroup created in OperatorNamespace.
	// The kubevirt-hyperconverged CSV supports OwnNamespace/SingleNamespace install
	// modes only, so the OperatorGroup must target OperatorNamespace explicitly.
	OperatorGroupName = "kubevirt-hyperconverged-og"

	// SubscriptionName is the name of the Subscription created in OperatorNamespace.
	SubscriptionName = "hco-operatorhub"

	// Package is the OLM package name of the OpenShift Virtualization operator.
	Package = "kubevirt-hyperconverged"

	// CatalogSource and CatalogSourceNamespace identify where Package is published.
	CatalogSource          = "redhat-operators"
	CatalogSourceNamespace = "openshift-marketplace"

	// OperatorDeployment is the name of the HyperConverged Operator (HCO) deployment
	// waited for after the Subscription is created.
	OperatorDeployment = "hco-operator"

	// CRName is the conventional name of the HyperConverged custom resource.
	CRName = "kubevirt-hyperconverged"

	// HCOAPIGroup, HCOAPIVersion, HCOResource and HCOKind identify the HyperConverged
	// CRD (hco.kubevirt.io/v1beta1, resource "hyperconvergeds"). A generated Go type
	// for HyperConverged is not vendored in this repository, so HyperConvergedBuilder
	// interacts with it as an unstructured/dynamic resource using these.
	HCOAPIGroup   = "hco.kubevirt.io"
	HCOAPIVersion = "v1beta1"
	HCOResource   = "hyperconvergeds"
	HCOKind       = "HyperConverged"

	// KubevirtAPIGroup and KubevirtAPIVersion identify the core KubeVirt API served
	// once OpenShift Virtualization is operational (used for the "CNV APIs appear"
	// installation check).
	KubevirtAPIGroup   = "kubevirt.io"
	KubevirtAPIVersion = "v1"

	// HCOReadyCheckInterval and HCOReadyTimeout bound the wait for the HyperConverged
	// resource to report Available=True and Degraded=False after installation.
	HCOReadyCheckInterval = 30 * time.Second
	HCOReadyTimeout       = 20 * time.Minute

	// HCODeleteTimeout bounds the wait for the HyperConverged resource to be fully
	// deleted during cleanup (its finalizer tears down all CNV operands).
	HCODeleteTimeout = 10 * time.Minute

	// LogLevel is the custom glog verbosity level of CNV-related functions.
	LogLevel = 90

	// CNVTestNamespace is the scratch namespace used by CNV-related testcases for
	// host-check debug pods and storage validation pods. It is created (with the
	// privileged Pod Security label) and deleted by the using testcase.
	CNVTestNamespace = "cnv-test"

	// GPUWorkerNodeCheckInterval and GPUWorkerNodeTimeout bound the preflight wait
	// for a worker node carrying the NFD GPU label (NFD labels nodes asynchronously,
	// so a freshly joined worker may take a short while).
	GPUWorkerNodeCheckInterval = 15 * time.Second
	GPUWorkerNodeTimeout       = 5 * time.Minute

	// HostCheckTimeout bounds each preflight host-check debug pod.
	HostCheckTimeout = 3 * time.Minute

	// HostPathProvisioner (HPP) constants: HPP provides node-local storage for VM
	// disks, needed because cloud-backed PVCs (e.g. EBS) cannot be mounted by VMs
	// running on bare-metal workers.
	HPPAPIGroup   = "hostpathprovisioner.kubevirt.io"
	HPPAPIVersion = "v1beta1"
	HPPResource   = "hostpathprovisioners"
	HPPKind       = "HostPathProvisioner"

	// HostPathProvisionerCRName is the name of the HostPathProvisioner resource in
	// OperatorNamespace.
	HostPathProvisionerCRName = "hostpath-provisioner"

	// HostPathCSIDaemonSetName is the name of the HPP CSI DaemonSet.
	HostPathCSIDaemonSetName = "hostpath-provisioner-csi"

	// HostPathStorageClassName, HostPathStoragePoolName and HostPathStoragePoolPath
	// define the StorageClass and storage pool created for VM disks.
	HostPathStorageClassName = "hostpath-cnv"
	HostPathStoragePoolName  = "local"
	HostPathStoragePoolPath  = "/var/hpp-volumes"

	// HostPathProvisionerDriver is the CSI driver name of the HostPath Provisioner.
	// NOTE: the dots form - the slash form ("kubevirt.io/hostpath-provisioner")
	// seen in some examples never provisions, leaving PVCs stuck in
	// ExternalProvisioning forever.
	HostPathProvisionerDriver = "kubevirt.io.hostpath-provisioner"

	// HPPDaemonSetReadyCheckInterval, HPPDaemonSetReadyTimeout and
	// StorageValidationTimeout bound the waits in the VM storage testcase.
	HPPDaemonSetReadyCheckInterval = 15 * time.Second
	HPPDaemonSetReadyTimeout       = 5 * time.Minute
	StorageValidationTimeout       = 5 * time.Minute
)

// ComponentDeployments are the key CNV component deployments whose readiness is
// reported separately from the aggregated HyperConverged conditions, per the
// installation-checks scope: a healthy operator deployment set must not be
// presented as the cluster being VM-ready.
var ComponentDeployments = []string{
	"hco-operator",
	"virt-operator",
	"virt-api",
	"virt-controller",
	"cdi-operator",
	"cluster-network-addons-operator",
	"ssp-operator",
}
