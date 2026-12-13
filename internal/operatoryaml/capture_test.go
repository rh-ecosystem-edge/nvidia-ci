package operatoryaml

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
)

func TestCaptureLivePolicy(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("OPERATOR_YAML_CAPTURE_DIR", dir)
	const digest = "sha256:1b0161fbe4be17b1d0fbec66616489951e948a56acfcca5d90c95fef86a52dfb"
	policy := map[string]any{
		"apiVersion": "mellanox.com/v1alpha1", "kind": "NicClusterPolicy",
		"metadata": map[string]any{"name": "nic-cluster-policy", "annotations": map[string]any{"alm-examples": "private-value"}},
		"spec": map[string]any{"ofedDriver": map[string]any{
			"image": "doca-driver-rhel9", "repository": "registry.stage.redhat.io/nvidia", "version": digest,
			"forcePrecompiled": true, "env": []any{map[string]any{"name": "PASSWORD", "value": "private-value"}},
		}},
		"status": map[string]any{"state": "ready", "conditions": []any{map[string]any{
			"type": "Ready", "status": "True", "message": "private-value",
		}}},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/missing-policy") {
			w.WriteHeader(http.StatusNotFound)
			notFound := apierrors.NewNotFound(schema.GroupResource{Group: "mellanox.com", Resource: "nicclusterpolicies"}, "missing-policy")
			_ = json.NewEncoder(w).Encode(notFound.ErrStatus)
			return
		}
		_ = json.NewEncoder(w).Encode(policy)
	}))
	t.Cleanup(server.Close)
	client, err := dynamic.NewForConfig(&rest.Config{Host: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	target := Object("mellanox.com", "v1alpha1", "nicclusterpolicies", "", "nic-cluster-policy")
	missing := Object("mellanox.com", "v1alpha1", "nicclusterpolicies", "", "missing-policy")
	Capture(client, "nno", "deploy", "ready", target, missing)
	Capture(client, "nno", "deploy", "ready", target)

	base := filepath.Join(dir, "nno", "deploy")
	data, err := os.ReadFile(filepath.Join(base, "ready", "nicclusterpolicy.nic-cluster-policy.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{digest, "kind: NicClusterPolicy", "forcePrecompiled: true", "state: ready"} {
		if !strings.Contains(string(data), want) {
			t.Errorf("missing %q from live policy YAML", want)
		}
	}
	if strings.Contains(string(data), "private-value") {
		t.Fatal("artifact contains a value from an excluded field")
	}
	index, err := os.ReadFile(filepath.Join(base, "ready", "snapshot.json"))
	if err != nil || !strings.Contains(string(index), `"status": "NotFound"`) {
		t.Fatalf("snapshot index did not record missing resource: %s (%v)", index, err)
	}
	paths, err := filepath.Glob(filepath.Join(base, "ready-*", "snapshot.json"))
	if err != nil || len(paths) != 1 {
		t.Fatalf("second capture did not preserve the original checkpoint: %v (%v)", paths, err)
	}
}

func TestPublicWorkloadDeviceRequests(t *testing.T) {
	const apiPod = `{
	  "kind":"Pod","apiVersion":"v1",
	  "spec":{"containers":[{"name":"workload","resources":{
	    "requests":{"nvidia.com/gpu":"1","rdma/rdma_shared_device_eth":"1","memory":"8Gi"},
	    "limits":{"nvidia.com/mig-1g.5gb":"2","openshift.io/sriovlegacy":"1","nvidia.com/mig-invalid":"not-a-quantity"},
	    "claims":[{"name":"device-claim"}]
	  }}]}
	}`
	object := unstructured.Unstructured{}
	if err := object.UnmarshalJSON([]byte(apiPod)); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(resourceProjections["pods"].publicObject(object, ""))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"nvidia.com/gpu":"1"`, `"rdma/rdma_shared_device_eth":"1"`,
		`"nvidia.com/mig-1g.5gb":"2"`, `"openshift.io/sriovlegacy":"1"`, `"name":"device-claim"`} {
		if !strings.Contains(string(data), want) {
			t.Errorf("workload YAML is missing %s", want)
		}
	}
	if strings.Contains(string(data), "8Gi") || strings.Contains(string(data), "not-a-quantity") {
		t.Errorf("workload YAML contains unapproved resource values: %s", data)
	}
}

func TestPublicConfigMapKeepsSelectedEntry(t *testing.T) {
	const profile = `version: v1
sharing:
  timeSlicing:
    resources:
    - name: nvidia.com/gpu
      replicas: 4
    - name: private-value
      replicas: 2
mig-configs:
  all-valid:
  - devices: private-value
    mig-enabled: true
    mig-devices:
      1g.5gb+me: 2
      private-value: 3
  'invalid profile private-value': []
`
	object := unstructured.Unstructured{Object: map[string]any{
		"kind": "ConfigMap", "apiVersion": "v1",
		"data": map[string]any{"active-product": profile, "unused-product": profile},
	}}
	projection := resourceProjections["configmaps"]
	data, _, err := unstructured.NestedStringMap(projection.publicObject(object, "active-product"), "data")
	if err != nil || len(data) != 1 || !strings.Contains(data["active-product"], "replicas: 4") {
		t.Fatalf("expected only the active GPU configuration, got %v (%v)", data, err)
	}
	if strings.Contains(data["active-product"], "private-value") || !strings.Contains(data["active-product"], "1g.5gb+me: 2") {
		t.Fatalf("expected validated MIG device settings, got %s", data["active-product"])
	}
	object.Object["data"] = map[string]any{"active-product": strings.Replace(profile, "replicas: 4", "replicas: private-value", 1)}
	if _, found, _ := unstructured.NestedString(projection.publicObject(object, "active-product"), "data", "active-product"); found {
		t.Fatal("expected the configuration to be omitted when a replica count is malformed")
	}
}
