package mig

import (
	"context"
	"fmt"
	"sort"
	"sync"

	"github.com/golang/glog"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/gpuparams"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/inittools"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/operatoryaml"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/nodes"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/nvidiagpu"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"sigs.k8s.io/yaml"
)

const (
	defaultMigPartedConfigMapName = "default-mig-parted-config"
	migPartedConfigDataKey        = "config.yaml"
)

// SupportedMigProfiles is the cached list of nvidia.com/mig.config values from
// the active mig-parted ConfigMap. Populated once by ReadSupportedMigProfiles.
var SupportedMigProfiles []string

var (
	supportedMigProfilesOnce sync.Once
	supportedMigProfilesErr  error
)

// migPartedConfigFile is the subset of mig-parted config.yaml needed to list profiles.
type migPartedConfigFile struct {
	MigConfigs map[string]interface{} `json:"mig-configs"`
}

// ReadSupportedMigProfiles loads supported mig.config profile names from the
// GPU Operator mig-parted ConfigMap at most once per process, stores them in
// SupportedMigProfiles, and returns the cached list on later calls. Prefer a
// per-node generated ConfigMap (<node>-mig-config) when present; otherwise use
// ClusterPolicy.spec.migManager.config.name or default-mig-parted-config.
// Call from shared MIG workload entrypoints after the ConfigMap exists —
// not from a shared BeforeAll that also covers time-slicing, and not from
// deploygpu BeforeAll before operator install.
func ReadSupportedMigProfiles(workerNodeSelector map[string]string) ([]string, error) {
	supportedMigProfilesOnce.Do(func() {
		glog.V(gpuparams.Gpu10LogLevel).Infof("%s", colorLog(colorCyan+colorBold, "ReadSupportedMigProfiles"))

		cmName, err := resolveMigPartedConfigMapName(workerNodeSelector)
		if err != nil {
			supportedMigProfilesErr = err
			return
		}
		glog.V(gpuparams.Gpu10LogLevel).Infof("Reading MIG profiles from ConfigMap %s/%s",
			nvidiagpu.NvidiaGPUNamespace, cmName)

		operatoryaml.Capture(inittools.APIClient.Interface, "gpu", "mig-profiles", "selected",
			operatoryaml.ConfigMap(nvidiagpu.NvidiaGPUNamespace, cmName, migPartedConfigDataKey))

		profiles, err := parseMigProfilesFromConfigMap(cmName)
		if err != nil {
			supportedMigProfilesErr = err
			return
		}

		SupportedMigProfiles = append([]string(nil), profiles...)
		glog.V(gpuparams.Gpu10LogLevel).Infof("Supported mig.config profiles (%d): %v",
			len(SupportedMigProfiles), SupportedMigProfiles)
	})
	return SupportedMigProfiles, supportedMigProfilesErr
}

// IsMigProfileSupported reports whether profile is in SupportedMigProfiles.
// Call ReadSupportedMigProfiles first; returns false if the cache is empty.
func IsMigProfileSupported(profile string) bool {
	if profile == "" || len(SupportedMigProfiles) == 0 {
		return false
	}
	for _, p := range SupportedMigProfiles {
		if p == profile {
			return true
		}
	}
	return false
}

func resolveMigPartedConfigMapName(workerNodeSelector map[string]string) (string, error) {
	if len(workerNodeSelector) > 0 {
		nodeNames, err := gpuNodeNames(workerNodeSelector)
		if err != nil {
			glog.V(gpuparams.GpuLogLevel).Infof(
				"Could not list nodes for per-node mig-config ConfigMap: %v", err)
		} else {
			for _, name := range nodeNames {
				cmName := name + "-mig-config"
				_, getErr := inittools.APIClient.ConfigMaps(nvidiagpu.NvidiaGPUNamespace).
					Get(context.TODO(), cmName, metav1.GetOptions{})
				if getErr == nil {
					glog.V(gpuparams.Gpu10LogLevel).Infof(
						"Using per-node mig-parted ConfigMap %s", cmName)
					return cmName, nil
				}
				if !apierrors.IsNotFound(getErr) {
					return "", fmt.Errorf("get ConfigMap %s/%s: %w",
						nvidiagpu.NvidiaGPUNamespace, cmName, getErr)
				}
			}
		}
	}

	cp, err := nvidiagpu.Pull(inittools.APIClient, nvidiagpu.ClusterPolicyName)
	if err != nil {
		glog.V(gpuparams.GpuLogLevel).Infof(
			"Could not pull ClusterPolicy for migManager.config.name (%v); using %s",
			err, defaultMigPartedConfigMapName)
		return defaultMigPartedConfigMapName, nil
	}
	if cp.Object != nil && cp.Object.Spec.MIGManager.Config != nil {
		if name := cp.Object.Spec.MIGManager.Config.Name; name != "" {
			glog.V(gpuparams.Gpu10LogLevel).Infof(
				"Using ClusterPolicy migManager.config.name=%s", name)
			return name, nil
		}
	}
	return defaultMigPartedConfigMapName, nil
}

func gpuNodeNames(workerNodeSelector map[string]string) ([]string, error) {
	nodeBuilders, err := nodes.List(inittools.APIClient, metav1.ListOptions{
		LabelSelector: labels.Set(workerNodeSelector).String(),
	})
	if err != nil {
		return nil, fmt.Errorf("list nodes matching %v: %w", workerNodeSelector, err)
	}
	names := make([]string, 0, len(nodeBuilders))
	for _, nb := range nodeBuilders {
		if nb.Definition != nil && nb.Definition.Name != "" {
			names = append(names, nb.Definition.Name)
			continue
		}
		if nb.Object != nil && nb.Object.Name != "" {
			names = append(names, nb.Object.Name)
		}
	}
	return names, nil
}

func parseMigProfilesFromConfigMap(cmName string) ([]string, error) {
	cm, err := inittools.APIClient.ConfigMaps(nvidiagpu.NvidiaGPUNamespace).
		Get(context.TODO(), cmName, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("get ConfigMap %s/%s: %w", nvidiagpu.NvidiaGPUNamespace, cmName, err)
	}
	raw, ok := cm.Data[migPartedConfigDataKey]
	if !ok || raw == "" {
		return nil, fmt.Errorf("ConfigMap %s/%s missing data key %q",
			nvidiagpu.NvidiaGPUNamespace, cmName, migPartedConfigDataKey)
	}

	var parsed migPartedConfigFile
	if err := yaml.Unmarshal([]byte(raw), &parsed); err != nil {
		return nil, fmt.Errorf("parse %s from ConfigMap %s/%s: %w",
			migPartedConfigDataKey, nvidiagpu.NvidiaGPUNamespace, cmName, err)
	}
	if len(parsed.MigConfigs) == 0 {
		return nil, fmt.Errorf("ConfigMap %s/%s has no mig-configs entries",
			nvidiagpu.NvidiaGPUNamespace, cmName)
	}

	profiles := make([]string, 0, len(parsed.MigConfigs))
	for name := range parsed.MigConfigs {
		profiles = append(profiles, name)
	}
	sort.Strings(profiles)
	return profiles, nil
}
