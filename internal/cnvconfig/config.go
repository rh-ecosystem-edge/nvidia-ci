package cnvconfig

import (
	"github.com/golang/glog"
	"github.com/kelseyhightower/envconfig"
)

// CNVConfig contains environment information related to OpenShift Virtualization (CNV) tests.
type CNVConfig struct {
	// SubscriptionChannel overrides the kubevirt-hyperconverged subscription channel.
	// If not specified, the package manifest's default channel is used.
	SubscriptionChannel string `envconfig:"CNV_SUBSCRIPTION_CHANNEL"`
	// CleanupAfterTest controls whether resources created by the testcase are cleaned
	// up after testcase execution.
	CleanupAfterTest bool `envconfig:"CNV_CLEANUP" default:"true"`
}

// NewCNVConfig returns an instance of CNVConfig.
// Logs at V(100) and returns nil on failure.
func NewCNVConfig() *CNVConfig {
	glog.V(100).Info("Creating new CNVConfig")

	cfg := &CNVConfig{}
	if err := envconfig.Process("cnv_", cfg); err != nil {
		glog.V(100).Infof("Failed to instantiate CNVConfig: %v", err)
		return nil
	}

	glog.V(100).Info("CNVConfig created successfully")
	return cfg
}
