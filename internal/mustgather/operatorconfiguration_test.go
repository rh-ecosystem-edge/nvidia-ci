package mustgather

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	networkv1alpha1 "github.com/Mellanox/network-operator/api/v1alpha1"
	"sigs.k8s.io/yaml"
)

func TestPublicNicClusterPolicy(t *testing.T) {
	var policy networkv1alpha1.NicClusterPolicy
	if err := yaml.Unmarshal([]byte(`
metadata:
  name: nic-cluster-policy
  annotations: {private.example/owner: should-not-publish}
spec:
  ofedDriver:
    repository: registry.stage.redhat.io/nvidia
    image: doca-driver-rhel9
    version: 26.07-0.7.7.0
    imagePullSecrets: [should-not-publish]
    env: [{name: LAB_SETTING, value: should-not-publish}]
  rdmaSharedDevicePlugin:
    useCdi: true
    config: '{"configList":[{"resourceName":"rdma_shared_device_eth","rdmaHcaMax":63,"selectors":{"ifNames":["should-not-publish"]}}]}'
  secondaryNetwork:
    cniPlugins: {repository: nvcr.io/nvidia, image: plugins, version: v1.2.3}
`), &policy); err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	if err := WritePublicNicClusterPolicy(directory, &policy); err != nil {
		t.Fatal(err)
	}
	assertPublicFile(t, directory, "nic-cluster-policy.yaml",
		"forcePrecompiled: false", "useCdi: true", `"rdmaHcaMax":63`, "rdma_shared_device_eth", "secondaryNetwork:")
}

func TestPublicGPUGatherConfiguration(t *testing.T) {
	directory := t.TempDir()
	inputs := map[string]string{
		"gpu-must-gather/cluster_policy.yaml": `
apiVersion: nvidia.com/v1
kind: ClusterPolicy
metadata: {name: gpu-cluster-policy}
spec:
  driver:
    kernelModuleType: open
    rdma: {enabled: false}
    env: [{name: LAB_SETTING, value: should-not-publish}]
  daemonsets: {rollingUpdate: {maxUnavailable: 25%}}
  nodeSelector: {should-not-publish: should-not-publish}
status: {message: should-not-publish}
`,
		"nfd-must-gather/nfd-resources/nodefeaturediscovery.yaml": `
apiVersion: v1
kind: List
items:
- apiVersion: nfd.openshift.io/v1
  kind: NodeFeatureDiscovery
  metadata: {name: nfd-instance, namespace: openshift-nfd}
  spec:
    enableTaints: false
    workerConfig: {configData: should-not-publish}
    operand:
      servicePort: 12000
      workerNodeSelector: {should-not-publish: should-not-publish}
`,
	}
	for name, content := range inputs {
		path := filepath.Join(directory, name)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if err := WritePublicGPUConfiguration(directory); err != nil {
		t.Fatal(err)
	}
	assertPublicFile(t, directory, "cluster_policy.yaml", "kernelModuleType: open", "rdma:", "enabled: false", "maxUnavailable: 25%")
	assertPublicFile(t, directory, "nodefeaturediscovery.yaml", "namespace: openshift-nfd", "enableTaints: false", "servicePort: 12000")
}

func assertPublicFile(t *testing.T, directory, filename string, expected ...string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(directory, publicConfigurationDirectory, filename))
	if err != nil {
		t.Fatal(err)
	}
	content := string(data)
	if strings.Contains(content, "should-not-publish") || !strings.Contains(content, redacted) {
		t.Fatalf("%s did not redact the private test inputs", filename)
	}
	for _, setting := range expected {
		if !strings.Contains(content, setting) {
			t.Errorf("%s is missing %q", filename, setting)
		}
	}
}
