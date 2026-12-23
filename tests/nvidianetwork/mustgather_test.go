package nvidianetwork

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	networkv1alpha1 "github.com/Mellanox/network-operator/api/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"
)

const (
	gatherRedacted               = "[redacted]"
	gatheredEnvUnloadStorage     = "UNLOAD_STORAGE_MODULES"
	gatheredEnvRestoreDriver     = "RESTORE_DRIVER_ON_POD_TERMINATION"
	gatheredEnvCreateIfnamesUdev = "CREATE_IFNAMES_UDEV"
	gatheredEnvEntrypointDebug   = "ENTRYPOINT_DEBUG"
	gatheredMetadataNameField    = "name"
	gatheredFalse                = "false"
)

func gatherNNOPolicy(policy *networkv1alpha1.NicClusterPolicy) error {
	artifacts := os.Getenv("ARTIFACT_DIR")
	if artifacts == "" || os.Getenv("OPENSHIFT_CI") != trueStr {
		return nil
	}

	spec, err := gatheredNNOSpec(policy)
	if err != nil {
		return err
	}
	document := map[string]any{
		"apiVersion": networkv1alpha1.GroupVersion.String(),
		"kind":       "NicClusterPolicy",
		"metadata":   map[string]string{gatheredMetadataNameField: policy.Name},
		"spec":       spec,
	}

	data, err := yaml.Marshal(document)
	if err != nil {
		return err
	}

	directory := filepath.Join(artifacts, "nno-operator-tests-must-gather")
	if err := os.MkdirAll(directory, 0755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(directory, "nic-cluster-policy.yaml"), data, 0644)
}

func gatheredNNOSpec(policy *networkv1alpha1.NicClusterPolicy) (map[string]any, error) {
	spec := map[string]any{}

	if driver := policy.Spec.OFEDDriver; driver != nil {
		gatheredDriver := map[string]any{
			"image":                         driver.Image,
			"repository":                    driver.Repository,
			"version":                       driver.Version,
			"forcePrecompiled":              driver.ForcePrecompiled,
			"terminationGracePeriodSeconds": driver.TerminationGracePeriodSeconds,
		}
		if len(driver.ImagePullSecrets) > 0 {
			gatheredDriver["imagePullSecrets"] = []string{gatherRedacted}
		}
		if environment := gatheredOFEDEnvironment(driver.Env); len(environment) > 0 {
			gatheredDriver["env"] = environment
		}
		if driver.CertConfig != nil {
			gatheredDriver["certConfig"] = map[string]string{gatheredMetadataNameField: gatherRedacted}
		}
		if driver.RepoConfig != nil {
			gatheredDriver["repoConfig"] = map[string]string{gatheredMetadataNameField: gatherRedacted}
		}
		if len(driver.ContainerResources) > 0 {
			gatheredDriver["containerResources"] = []string{gatherRedacted}
		}
		if driver.OfedUpgradePolicy != nil {
			gatheredDriver["upgradePolicy"] = gatherRedacted
		}
		for name, probe := range map[string]any{
			"startupProbe":   driver.StartupProbe,
			"livenessProbe":  driver.LivenessProbe,
			"readinessProbe": driver.ReadinessProbe,
		} {
			if probe != nil {
				gatheredDriver[name] = probe
			}
		}
		spec["ofedDriver"] = gatheredDriver
	}

	if plugin := policy.Spec.RdmaSharedDevicePlugin; plugin != nil {
		config, err := gatheredDevicePluginConfig(plugin.Config)
		if err != nil {
			return nil, err
		}
		gatheredPlugin := map[string]any{
			"image":      plugin.Image,
			"repository": plugin.Repository,
			"version":    plugin.Version,
		}
		if len(plugin.ImagePullSecrets) > 0 {
			gatheredPlugin["imagePullSecrets"] = []string{gatherRedacted}
		}
		if len(plugin.ContainerResources) > 0 {
			gatheredPlugin["containerResources"] = []string{gatherRedacted}
		}
		if plugin.UseCdi {
			gatheredPlugin["useCdi"] = true
		}
		if config != "" {
			gatheredPlugin["config"] = config
		}
		spec["rdmaSharedDevicePlugin"] = gatheredPlugin
	}

	for name, section := range map[string]any{
		"sriovDevicePlugin":        policy.Spec.SriovDevicePlugin,
		"ibKubernetes":             policy.Spec.IBKubernetes,
		"secondaryNetwork":         policy.Spec.SecondaryNetwork,
		"nvIpam":                   policy.Spec.NvIpam,
		"nicFeatureDiscovery":      policy.Spec.NicFeatureDiscovery,
		"docaTelemetryService":     policy.Spec.DOCATelemetryService,
		"nicConfigurationOperator": policy.Spec.NicConfigurationOperator,
		"spectrumXOperator":        policy.Spec.SpectrumXOperator,
		"nodeAffinity":             policy.Spec.NodeAffinity,
		"tolerations":              policy.Spec.Tolerations,
		"deploymentNodeAffinity":   policy.Spec.DeploymentNodeAffinity,
		"deploymentTolerations":    policy.Spec.DeploymentTolerations,
	} {
		if sectionValue := reflect.ValueOf(section); sectionValue.IsValid() && !sectionValue.IsNil() {
			spec[name] = gatherRedacted
		}
	}

	return spec, nil
}

func gatheredOFEDEnvironment(environment []corev1.EnvVar) []map[string]string {
	allowedNames := []string{
		gatheredEnvUnloadStorage,
		gatheredEnvRestoreDriver,
		gatheredEnvCreateIfnamesUdev,
		gatheredEnvEntrypointDebug,
	}
	gathered := make([]map[string]string, 0, len(allowedNames))
	for _, allowedName := range allowedNames {
		for _, item := range environment {
			if item.Name != allowedName || item.ValueFrom != nil ||
				(item.Value != trueStr && item.Value != gatheredFalse) {
				continue
			}
			gathered = append(gathered, map[string]string{
				gatheredMetadataNameField: item.Name, "value": item.Value,
			})
			break
		}
	}
	for _, item := range environment {
		if isAllowedOFEDEnvironmentName(item.Name) && item.ValueFrom == nil &&
			(item.Value == trueStr || item.Value == gatheredFalse) {
			continue
		}
		gathered = append(gathered, map[string]string{
			gatheredMetadataNameField: gatherRedacted, "value": gatherRedacted,
		})
	}
	return gathered
}

func isAllowedOFEDEnvironmentName(name string) bool {
	return name == gatheredEnvUnloadStorage || name == gatheredEnvRestoreDriver ||
		name == gatheredEnvCreateIfnamesUdev || name == gatheredEnvEntrypointDebug
}

func gatheredDevicePluginConfig(config *string) (string, error) {
	if config == nil || *config == "" {
		return "", nil
	}

	var parsed struct {
		ConfigList []struct {
			ResourceName string `json:"resourceName"`
			RdmaHcaMax   int    `json:"rdmaHcaMax"`
			Selectors    *struct {
				IfNames []string `json:"ifNames"`
			} `json:"selectors"`
		} `json:"configList"`
	}
	if err := json.Unmarshal([]byte(*config), &parsed); err != nil {
		return "", fmt.Errorf("invalid RDMA device plugin config: %w", err)
	}

	configList := make([]map[string]any, 0, len(parsed.ConfigList))
	for _, item := range parsed.ConfigList {
		gathered := map[string]any{
			"resourceName": item.ResourceName,
			"rdmaHcaMax":   item.RdmaHcaMax,
		}
		if item.Selectors != nil {
			ifNames := make([]string, len(item.Selectors.IfNames))
			for i := range item.Selectors.IfNames {
				ifNames[i] = gatherRedacted
			}
			gathered["selectors"] = map[string][]string{"ifNames": ifNames}
		}
		configList = append(configList, gathered)
	}

	data, err := json.Marshal(map[string]any{"configList": configList})
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func TestGatheredNNOSpecRetainsConfiguration(t *testing.T) {
	var policy networkv1alpha1.NicClusterPolicy
	if err := yaml.Unmarshal([]byte(`
spec:
  ofedDriver:
    forcePrecompiled: true
    terminationGracePeriodSeconds: 300
    imagePullSecrets: [private-pull-secret]
    env:
      - {name: ENTRYPOINT_DEBUG, value: "false"}
      - {name: DRIVER_INPUT, value: private-env-value}
    startupProbe: {periodSeconds: 20}
  rdmaSharedDevicePlugin:
    config: '{"configList":[{"resourceName":"rdma_shared_device_eth","rdmaHcaMax":63,"selectors":{"ifNames":["lab-interface"]}}]}'
`), &policy); err != nil {
		t.Fatal(err)
	}
	privatePullSecret := "private-pull-secret"
	spec, err := gatheredNNOSpec(&policy)
	if err != nil {
		t.Fatal(err)
	}
	data, err := yaml.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{privatePullSecret, "private-env-value", "lab-interface"} {
		if strings.Contains(string(data), value) {
			t.Fatal("gathered policy contains a private input")
		}
	}
	if !strings.Contains(string(data), "forcePrecompiled: true") ||
		!strings.Contains(string(data), "periodSeconds: 20") ||
		!strings.Contains(string(data), "terminationGracePeriodSeconds: 300") ||
		!strings.Contains(string(data), "name: ENTRYPOINT_DEBUG") ||
		!strings.Contains(string(data), "imagePullSecrets:") ||
		!strings.Contains(string(data), "'[redacted]'") ||
		!strings.Contains(string(data), `"rdmaHcaMax":63`) {
		t.Fatal("gathered policy lost operator configuration")
	}
	if policy.Spec.OFEDDriver.ImagePullSecrets[0] != privatePullSecret ||
		!strings.Contains(*policy.Spec.RdmaSharedDevicePlugin.Config, "lab-interface") {
		t.Fatal("gathering modified the live policy")
	}
}

func TestGatheredNNOSpecRedactsValueFrom(t *testing.T) {
	var policy networkv1alpha1.NicClusterPolicy
	if err := yaml.Unmarshal([]byte(`
spec:
  ofedDriver:
    env:
      - name: DRIVER_INPUT
        valueFrom:
          secretKeyRef:
            name: private-secret
            key: private-key
`), &policy); err != nil {
		t.Fatal(err)
	}
	spec, err := gatheredNNOSpec(&policy)
	if err != nil {
		t.Fatal(err)
	}
	data, err := yaml.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "private-secret") || strings.Contains(string(data), "DRIVER_INPUT") {
		t.Fatal("gathered policy retained an environment variable source")
	}
	if !strings.Contains(string(data), "name: '[redacted]'") ||
		!strings.Contains(string(data), "value: '[redacted]'") {
		t.Fatal("gathered policy did not mark an unknown environment variable as redacted")
	}
	if policy.Spec.OFEDDriver.Env[0].ValueFrom.SecretKeyRef.Name != "private-secret" {
		t.Fatal("gathering modified the live valueFrom environment source")
	}
}

func TestGatheredNNOSpecMarksUnreviewedFieldsRedacted(t *testing.T) {
	var policy networkv1alpha1.NicClusterPolicy
	if err := yaml.Unmarshal([]byte(`
spec:
  ofedDriver:
    image: driver-image
    imagePullSecrets: [private-pull-secret]
    env: [{name: PRIVATE_ENV, value: private-env-value}]
  rdmaSharedDevicePlugin:
    image: rdma-plugin-image
    config: '{"configList":[{"resourceName":"rdma_shared_device_eth","rdmaHcaMax":63,"selectors":{"ifNames":["lab-interface"],"unknown":"private-config"}}],"unknown":"private-top-level"}'
  sriovDevicePlugin:
    config: '{"configList":[{"unknown":"private-sriov-config"}]}'
  nicConfigurationOperator:
    operator: {image: private-nco-image}
    env: [{name: PRIVATE_NCO_ENV, value: private-nco-env}]
  secondaryNetwork:
    multus:
      config: private-multus-config
`), &policy); err != nil {
		t.Fatal(err)
	}
	privatePullSecret := "private-pull-secret"

	spec, err := gatheredNNOSpec(&policy)
	if err != nil {
		t.Fatal(err)
	}
	data, err := yaml.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{
		privatePullSecret, "private-env-value", "private-config", "private-top-level",
		"private-sriov-config", "private-nco-image", "private-nco-env", "private-multus-config",
		"lab-interface",
	} {
		if strings.Contains(string(data), value) {
			t.Fatalf("gathered policy contains unreviewed field %q", value)
		}
	}
	if !strings.Contains(string(data), "image: rdma-plugin-image") {
		t.Fatal("gathered policy lost reviewed device plugin image")
	}
	for _, field := range []string{"sriovDevicePlugin", "nicConfigurationOperator", "secondaryNetwork"} {
		if !strings.Contains(string(data), field+": '[redacted]'") {
			t.Fatalf("gathered policy did not mark %s as redacted", field)
		}
	}
}

func TestGatherNNOPolicyUsesCIGuardAndExpectedPath(t *testing.T) {
	policy := networkv1alpha1.NicClusterPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: "test-policy"},
		Spec: networkv1alpha1.NicClusterPolicySpec{
			OFEDDriver: &networkv1alpha1.OFEDDriverSpec{ForcePrecompiled: true},
		},
	}
	artifacts := t.TempDir()
	t.Setenv("ARTIFACT_DIR", artifacts)
	t.Setenv("OPENSHIFT_CI", "false")

	if err := gatherNNOPolicy(&policy); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(artifacts, "nno-operator-tests-must-gather", "nic-cluster-policy.yaml")); !os.IsNotExist(err) {
		t.Fatalf("non-CI environment wrote the policy: %v", err)
	}

	t.Setenv("OPENSHIFT_CI", "true")
	if err := gatherNNOPolicy(&policy); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(artifacts, "nno-operator-tests-must-gather", "nic-cluster-policy.yaml"))
	if err != nil {
		t.Fatal(err)
	}

	var gathered networkv1alpha1.NicClusterPolicy
	if err := yaml.Unmarshal(data, &gathered); err != nil {
		t.Fatal(err)
	}
	if gathered.Kind != "NicClusterPolicy" || gathered.Name != "test-policy" ||
		gathered.Spec.OFEDDriver == nil || !gathered.Spec.OFEDDriver.ForcePrecompiled {
		t.Fatal("gathered policy does not contain the expected metadata and configuration")
	}
}
