package nfd

import (
	"time"

	"github.com/operator-framework/api/pkg/operators/v1alpha1"
)

func GetAllowedOSLabels() []string {
	return []string{"rhcos", "rhel"}
}

const (
	CustomNFDCatalogSourceDisplayName                   = "Redhat Operators Custom"
	OSLabel                                             = "feature.node.kubernetes.io/system-os_release.ID"
	OperatorNamespace                                   = "openshift-nfd"
	OperatorDumpLabel                                   = "nfd-operator"
	CatalogSourceDefault                                = "redhat-operators"
	OperatorDeploymentName                              = "nfd-controller-manager"
	CRDeploymentName                                    = "nfd-master"
	OperatorGroupName                                   = "nfd-og"
	SubscriptionName                                    = "nfd-subscription"
	Package                                             = "nfd"
	Channel                                             = "stable"
	CRName                                              = "nfd-instance"
	InstallPlanApproval               v1alpha1.Approval = "Automatic"

	NFDOperatorCheckInterval = 30 * time.Second
	NFDOperatorTimeout       = 5 * time.Minute
	resourceCRD              = "NodeFeatureDiscovery"
	LogLevel                 = 100

	DeletionPollInterval    = 30 * time.Second
	DeletionTimeoutDuration = 5 * time.Minute
)
