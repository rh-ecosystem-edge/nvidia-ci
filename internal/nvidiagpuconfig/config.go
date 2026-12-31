package nvidiagpuconfig

import (
	"github.com/golang/glog"
	"github.com/kelseyhightower/envconfig"
)

// NvidiaGPUConfig contains environment information related to nvidiagpu tests.
type NvidiaGPUConfig struct {
	InstanceType                       string `envconfig:"NVIDIAGPU_GPU_MACHINESET_INSTANCE_TYPE"`
	CatalogSource                      string `envconfig:"NVIDIAGPU_CATALOGSOURCE"`
	SubscriptionChannel                string `envconfig:"NVIDIAGPU_SUBSCRIPTION_CHANNEL"`
	CleanupAfterTest                   bool   `envconfig:"NVIDIAGPU_CLEANUP" default:"true"`
	InstallOperator                    bool   `envconfig:"NVIDIAGPU_INSTALL_OPERATOR" default:"true"`
	UseGPUClusterCRD                   bool   `envconfig:"NVIDIAGPU_USE_GPUCLUSTER_CRD" default:"false"`
	DeployFromBundle                   bool   `envconfig:"NVIDIAGPU_DEPLOY_FROM_BUNDLE" default:"false"`
	BundleImage                        string `envconfig:"NVIDIAGPU_BUNDLE_IMAGE"`
	OperatorUpgradeToChannel           string `envconfig:"NVIDIAGPU_SUBSCRIPTION_UPGRADE_TO_CHANNEL"`
	GPUFallbackCatalogsourceIndexImage string `envconfig:"NVIDIAGPU_GPU_FALLBACK_CATALOGSOURCE_INDEX_IMAGE"`
	ClusterPolicyPatch                 string `envconfig:"NVIDIAGPU_GPU_CLUSTER_POLICY_PATCH"`
	UsePrecompiledDriver               bool   `envconfig:"NVIDIAGPU_USE_PRECOMPILED_DRIVER" default:"false"`
	PrecompiledDriverBranch            string `envconfig:"NVIDIAGPU_PRECOMPILED_DRIVER_BRANCH"`
}

// NewNvidiaGPUConfig returns an instance of NvidiaGPUConfig.
// Logs at V(100) and returns nil on failure.
func NewNvidiaGPUConfig() *NvidiaGPUConfig {
	log := glog.V(100)
	log.Info("Creating new NvidiaGPUConfig")

	cfg := &NvidiaGPUConfig{}
	// The struct tags contain the complete public environment variable names.
	// Passing a prefix here would produce names such as
	// NVIDIAGPU__NVIDIAGPU_USE_PRECOMPILED_DRIVER, causing the documented
	// NVIDIAGPU_* variables to be ignored.
	if err := envconfig.Process("", cfg); err != nil {
		glog.V(100).Infof("Failed to instantiate NvidiaGPUConfig: %v", err)
		return nil
	}

	log.Info("NvidiaGPUConfig created successfully")
	return cfg
}
