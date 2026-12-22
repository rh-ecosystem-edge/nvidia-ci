package nvidianetwork

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	networkv1alpha1 "github.com/Mellanox/network-operator/api/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"
)

const gatherRedacted = "[redacted]"

func gatherNNOPolicy(policy *networkv1alpha1.NicClusterPolicy, interfaces ...string) error {
	artifacts := os.Getenv("ARTIFACT_DIR")
	if artifacts == "" || os.Getenv("OPENSHIFT_CI") != "true" {
		return nil
	}

	data, err := yaml.Marshal(map[string]any{
		"apiVersion": networkv1alpha1.GroupVersion.String(),
		"kind":       "NicClusterPolicy",
		"metadata":   map[string]string{"name": policy.Name},
		"spec":       gatheredNNOSpec(policy, interfaces),
	})
	if err != nil {
		return err
	}

	directory := filepath.Join(artifacts, "nno-operator-tests-must-gather")
	if err := os.MkdirAll(directory, 0755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(directory, "nic-cluster-policy.yaml"), data, 0644)
}

// Preserve the live spec and redact lab inputs supplied by this test.
func gatheredNNOSpec(policy *networkv1alpha1.NicClusterPolicy, interfaces []string) networkv1alpha1.NicClusterPolicySpec {
	spec := policy.Spec.DeepCopy()
	if driver := spec.OFEDDriver; driver != nil {
		for i := range driver.ImagePullSecrets {
			driver.ImagePullSecrets[i] = gatherRedacted
		}
		for i := range driver.Env {
			if driver.Env[i].Value != "" || driver.Env[i].ValueFrom != nil {
				driver.Env[i].Value, driver.Env[i].ValueFrom = gatherRedacted, nil
			}
		}
	}
	if plugin := spec.RdmaSharedDevicePlugin; plugin != nil && plugin.Config != nil {
		for _, name := range interfaces {
			if name != "" {
				*plugin.Config = strings.ReplaceAll(*plugin.Config, strconv.Quote(name), strconv.Quote(gatherRedacted))
			}
		}
	}
	return *spec
}

func TestGatheredNNOSpecRetainsConfiguration(t *testing.T) {
	var policy networkv1alpha1.NicClusterPolicy
	if err := yaml.Unmarshal([]byte(`
spec:
  ofedDriver:
    forcePrecompiled: true
    imagePullSecrets: [private-pull-secret]
    env: [{name: DRIVER_INPUT, value: private-env-value}]
    startupProbe: {periodSeconds: 20}
  rdmaSharedDevicePlugin:
    config: '{"configList":[{"resourceName":"rdma_shared_device_eth","rdmaHcaMax":63,"selectors":{"ifNames":["lab-interface"]}}]}'
`), &policy); err != nil {
		t.Fatal(err)
	}
	spec := gatheredNNOSpec(&policy, []string{"lab-interface"})
	data, err := yaml.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"private-pull-secret", "private-env-value", "lab-interface"} {
		if strings.Contains(string(data), value) {
			t.Fatal("gathered policy contains a private input")
		}
	}
	if !spec.OFEDDriver.ForcePrecompiled || spec.OFEDDriver.StartupProbe.PeriodSeconds != 20 ||
		!strings.Contains(*spec.RdmaSharedDevicePlugin.Config, `"rdmaHcaMax":63`) {
		t.Fatal("gathered policy lost operator configuration")
	}
	if policy.Spec.OFEDDriver.ImagePullSecrets[0] != "private-pull-secret" ||
		!strings.Contains(*policy.Spec.RdmaSharedDevicePlugin.Config, "lab-interface") {
		t.Fatal("gathering modified the live policy")
	}
}

func TestGatheredNNOSpecRedactsValueFrom(t *testing.T) {
	policy := networkv1alpha1.NicClusterPolicy{
		Spec: networkv1alpha1.NicClusterPolicySpec{
			OFEDDriver: &networkv1alpha1.OFEDDriverSpec{
				Env: []corev1.EnvVar{{
					Name: "DRIVER_INPUT",
					ValueFrom: &corev1.EnvVarSource{
						SecretKeyRef: &corev1.SecretKeySelector{
							LocalObjectReference: corev1.LocalObjectReference{Name: "private-secret"},
							Key:                  "private-key",
						},
					},
				}},
			},
		},
	}

	spec := gatheredNNOSpec(&policy, nil)
	if spec.OFEDDriver.Env[0].Value != gatherRedacted || spec.OFEDDriver.Env[0].ValueFrom != nil {
		t.Fatal("gathered policy retained a valueFrom environment source")
	}
	if policy.Spec.OFEDDriver.Env[0].Value != "" || policy.Spec.OFEDDriver.Env[0].ValueFrom == nil ||
		policy.Spec.OFEDDriver.Env[0].ValueFrom.SecretKeyRef.Name != "private-secret" {
		t.Fatal("gathering modified the live valueFrom environment source")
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
