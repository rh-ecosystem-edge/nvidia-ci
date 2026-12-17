package operatoryaml

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
)

const (
	privateMarker = "synthetic-private"
	nicPolicyFile = "nicclusterpolicy.nic-cluster-policy.yaml"
	gpuPolicyFile = "clusterpolicy.gpu-cluster-policy.yaml"
)

//nolint:goconst // Use the literal Kubernetes API keys in the fixture.
func TestCaptureLivePolicies(t *testing.T) {
	artifacts := t.TempDir()
	dir := filepath.Join(artifacts, "operator-yaml", "run-test")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPERATOR_YAML_CAPTURE_DIR", dir)
	const digest = "sha256:1b0161fbe4be17b1d0fbec66616489951e948a56acfcca5d90c95fef86a52dfb"
	nicPolicy := map[string]any{
		"apiVersion": "mellanox.com/v1alpha1", "kind": "NicClusterPolicy",
		"metadata": map[string]any{"name": "nic-cluster-policy", "annotations": map[string]any{"alm-examples": privateMarker}},
		"spec": map[string]any{
			"ofedDriver": map[string]any{
				"image": "doca-driver-rhel9", "repository": "registry.stage.redhat.io/nvidia", "version": digest,
				"imagePullSecrets": []any{"registry-pull-secret", privateMarker},
				"forcePrecompiled": true, "env": []any{map[string]any{"name": "PASSWORD", "value": privateMarker}},
			},
			"rdmaSharedDevicePlugin": map[string]any{
				"repository": "https://registry.example/" + privateMarker,
				"config":     `{"configList":[{"rdmaHcaMax":63,"selectors":{"ifNames":["` + privateMarker + `"],"pciAddresses":["0000:31:00.0"]}}]}`,
			},
		},
		"status": map[string]any{"state": "ready", "conditions": []any{map[string]any{
			"type": "Ready", "status": "True", "message": privateMarker,
		}}},
	}
	gpuPolicy := map[string]any{
		"apiVersion": "nvidia.com/v1", "kind": "ClusterPolicy",
		"metadata": map[string]any{"name": "gpu-cluster-policy"},
		"spec": map[string]any{"driver": map[string]any{
			"image": "driver", "version": "580.65.06",
			"imagePullSecrets": []any{privateMarker},
		}},
	}
	client := policyFixtureClient(t, map[string]any{"nic-cluster-policy": nicPolicy, "gpu-cluster-policy": gpuPolicy})
	target := Object("mellanox.com", "v1alpha1", "nicclusterpolicies", "", "nic-cluster-policy")
	gpu := ClusterPolicy("gpu-cluster-policy")
	missing := Object("mellanox.com", "v1alpha1", "nicclusterpolicies", "", "missing-policy")
	secret := Object("", "v1", "secrets", "test", "registry-pull-secret")
	Capture(client, "nno", "deploy", "ready", target, gpu, missing, secret)
	Capture(client, "nno", "deploy", "ready", target)

	base := filepath.Join(dir, "nno", "deploy")
	nicYAML := checkPolicyYAML(t, filepath.Join(base, "ready", nicPolicyFile),
		digest, "kind: NicClusterPolicy", "forcePrecompiled: true", "state: ready",
		"image: doca-driver-rhel9", "repository: registry.stage.redhat.io/nvidia", `"rdmaHcaMax":63`)
	gpuYAML := checkPolicyYAML(t, filepath.Join(base, "ready", gpuPolicyFile), "kind: ClusterPolicy", "version: 580.65.06")

	index, err := os.ReadFile(filepath.Join(base, "ready", "snapshot.json"))
	if err != nil || !strings.Contains(string(index), `"status": "NotFound"`) ||
		!strings.Contains(string(index), `"status": "UnsupportedKind"`) {
		t.Fatalf("snapshot index did not record missing and unsupported resources: %s (%v)", index, err)
	}
	checkPublicContents(t, index)
	var report snapshot
	if err := json.Unmarshal(index, &report); err != nil {
		t.Fatal(err)
	}
	wantInputs := map[string][]string{
		nicPolicyFile: {
			"spec.ofedDriver.imagePullSecrets",
			"spec.rdmaSharedDevicePlugin.config.configList[].selectors.ifNames",
			"spec.rdmaSharedDevicePlugin.config.configList[].selectors.pciAddresses",
		},
		gpuPolicyFile: {"spec.driver.imagePullSecrets"},
	}
	checkPolicyLabInputs(t, report, wantInputs)
	paths, err := filepath.Glob(filepath.Join(base, "ready-*", "snapshot.json"))
	if err != nil || len(paths) != 1 {
		t.Fatalf("second capture did not preserve the original checkpoint: %v (%v)", paths, err)
	}
	t.Run("archive", func(t *testing.T) {
		checkPublicArchive(t, packageSnapshots(t, artifacts), map[string]string{
			"nno-install/run-test/nno/deploy/ready/" + nicPolicyFile: nicYAML,
			"nno-install/run-test/nno/deploy/ready/" + gpuPolicyFile: gpuYAML,
		}, wantInputs)
	})
}

func checkPolicyYAML(t *testing.T, path string, want ...string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range want {
		if !strings.Contains(string(data), value) {
			t.Errorf("%s is missing %q", path, value)
		}
	}
	checkPublicContents(t, data)
	if strings.Contains(string(data), "imagePullSecrets") {
		t.Errorf("%s contains pull-secret references", path)
	}
	return string(data)
}

func checkPolicyLabInputs(t *testing.T, report snapshot, wantInputs map[string][]string) {
	t.Helper()
	for file, want := range wantInputs {
		index := slices.IndexFunc(report.Entries, func(item entry) bool { return item.File == file })
		if index < 0 {
			t.Errorf("snapshot index is missing %s", file)
			continue
		}
		if got := report.Entries[index].LabInputs; !slices.Equal(got, want) {
			t.Errorf("%s lab inputs = %v, want %v", file, got, want)
		}
	}
}

func policyFixtureClient(t *testing.T, policies map[string]any) dynamic.Interface {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "/secrets/") {
			t.Error("collector requested a Secret")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		name := path.Base(r.URL.Path)
		policy, found := policies[name]
		if !found {
			w.WriteHeader(http.StatusNotFound)
			notFound := apierrors.NewNotFound(schema.GroupResource{Group: "mellanox.com", Resource: "nicclusterpolicies"}, name)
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
	return client
}

func checkPublicContents(t *testing.T, data []byte) {
	t.Helper()
	for _, excluded := range []string{privateMarker, "registry-pull-secret", "0000:31:00.0"} {
		if strings.Contains(string(data), excluded) {
			t.Errorf("artifact contains excluded data %q", excluded)
		}
	}
}

func packageSnapshots(t *testing.T, artifacts string) string {
	t.Helper()
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is required for the archive check")
	}
	shared, output := t.TempDir(), t.TempDir()
	for _, path := range []string{filepath.Join(shared, "kubeconfig"), filepath.Join(artifacts, "nno-resolved-driver.json")} {
		if err := os.WriteFile(path, []byte(privateMarker), 0600); err != nil {
			t.Fatal(err)
		}
	}
	script := filepath.Join("..", "..", "scripts", "ci", "operator_yaml.py")
	for _, phase := range []struct{ action, dir string }{{"stage", artifacts}, {"gather", output}} {
		cmd := exec.CommandContext(t.Context(), python, script, phase.action)
		cmd.Env = append(os.Environ(), "ARTIFACT_DIR="+phase.dir, "SHARED_DIR="+shared,
			"OPERATOR_YAML_STEP=nno-install", "OPERATOR_YAML_STEPS=nno-install")
		if log, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("could not %s snapshots: %v (%s)", phase.action, err, log)
		}
	}
	return filepath.Join(output, "operator-yaml.tar.gz")
}

func checkPublicArchive(t *testing.T, path string, policies map[string]string, wantInputs map[string][]string) {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	compressed, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = compressed.Close() }()

	reader := tar.NewReader(compressed)
	foundIndex := false
	for {
		member, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(reader)
		if err != nil {
			t.Fatal(err)
		}
		checkPublicContents(t, []byte(member.Name))
		checkPublicContents(t, data)
		if policy, expected := policies[member.Name]; expected {
			if string(data) != policy {
				t.Errorf("archive member %s differs from the per-step YAML", member.Name)
			}
			delete(policies, member.Name)
		}
		if member.Name == "nno-install/index.json" {
			foundIndex = true
			var index struct{ Snapshots []snapshot }
			if err := json.Unmarshal(data, &index); err != nil || len(index.Snapshots) == 0 {
				t.Fatalf("missing archived snapshots: %v", err)
			}
			checkPolicyLabInputs(t, index.Snapshots[0], wantInputs)
		}
	}
	for name := range policies {
		t.Errorf("archive is missing %s", name)
	}
	if !foundIndex {
		t.Error("archive is missing the step index")
	}
}

func TestCaptureRejectsUnlistedGroupAndVersion(t *testing.T) {
	for _, target := range []Target{
		Object("example.com", "v1", "pods", "test", "workload"),
		Object("", "v2", "pods", "test", "workload"),
	} {
		// An unlisted API must be rejected before it reaches the client.
		entries := captureTarget(t.Context(), nil, "", target)
		if len(entries) != 1 || entries[0].Status != "UnsupportedKind" {
			t.Errorf("%s = %v, want UnsupportedKind", target.Resource, entries)
		}
	}
}

func TestPublicWorkloadDeviceRequests(t *testing.T) {
	const apiPod = `{
	  "kind":"Pod","apiVersion":"v1",
	  "spec":{"nodeName":"synthetic-private-node","imagePullSecrets":[{"name":"registry-pull-secret"}],"containers":[{"name":"workload","resources":{
	    "requests":{"nvidia.com/gpu":"1","rdma/rdma_shared_device_eth":"1","memory":"8Gi"},
	    "limits":{"nvidia.com/mig-1g.5gb":"2","openshift.io/sriovlegacy":"1","nvidia.com/mig-invalid":"not-a-quantity"},
	    "claims":[{"name":"device-claim"}]
	  }}]},
	  "status":{"containerStatuses":[{"name":"workload","imageID":"docker-pullable://registry.stage.redhat.io/nvidia/doca-driver@sha256:1b0161fbe4be17b1d0fbec66616489951e948a56acfcca5d90c95fef86a52dfb"}]}
	}`
	object := unstructured.Unstructured{}
	if err := object.UnmarshalJSON([]byte(apiPod)); err != nil {
		t.Fatal(err)
	}
	public, inputs := resourceProjections[schema.GroupVersionResource{Version: "v1", Resource: "pods"}].publicObject(object, "")
	if !slices.Equal(inputs, []string{"spec.imagePullSecrets"}) {
		t.Errorf("workload lab inputs = %v", inputs)
	}
	data, err := json.Marshal(public)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"nvidia.com/gpu":"1"`, `"rdma/rdma_shared_device_eth":"1"`,
		`"nvidia.com/mig-1g.5gb":"2"`, `"openshift.io/sriovlegacy":"1"`, `"name":"device-claim"`,
		`"imageID":"docker-pullable://registry.stage.redhat.io/nvidia/doca-driver@sha256:`} {
		if !strings.Contains(string(data), want) {
			t.Errorf("workload YAML is missing %s", want)
		}
	}
	checkPublicContents(t, data)
	for _, excluded := range []string{"8Gi", "not-a-quantity", "nodeName", "imagePullSecrets"} {
		if strings.Contains(string(data), excluded) {
			t.Errorf("workload artifact contains excluded data %q", excluded)
		}
	}
}

func TestPublicImageFieldsDropEmbeddedCredentials(t *testing.T) {
	allowed := scalars("repository", "image", "version", "imageID")
	input := map[string]any{
		"repository": "https://user:dummy-password@registry.example/nvidia",
		"image":      "registry.example/nvidia/doca-driver?token=dummy-token",
		"version":    "token=dummy-token",
		"imageID":    "docker-pullable://user:dummy-password@registry.example/nvidia/doca-driver",
	}
	if len(project(input, allowed)) != 0 {
		t.Fatal("projection retained a malformed image field containing dummy credentials")
	}
}

func TestPublicTopologyProjection(t *testing.T) {
	for _, tt := range []struct {
		resource schema.GroupVersionResource
		object   string
		keep     string
		omit     []string
		inputs   []string
	}{
		{
			resource: schema.GroupVersionResource{Group: "k8s.cni.cncf.io", Version: "v1", Resource: "network-attachment-definitions"},
			object: `{"spec":{"config":"{\"plugins\":[{\"type\":\"macvlan\",\"master\":\"synthetic-private-nic\",` +
				`\"vlan\":42,\"ipam\":{\"type\":\"whereabouts\",\"range\":\"192.0.2.0/24\"}}]}"}}`,
			keep:   "whereabouts",
			omit:   []string{"master", `\"vlan\"`, "192.0.2.0/24"},
			inputs: []string{"spec.config.plugins[].master", "spec.config.plugins[].vlan", "spec.config.plugins[].ipam.range"},
		},
		{
			resource: schema.GroupVersionResource{Group: "sriovnetwork.openshift.io", Version: "v1", Resource: "sriovnetworks"},
			object: `{"spec":{"resourceName":"sriovlegacy","networkNamespace":"synthetic-private-namespace","vlan":0,
				"ipam":"{\"type\":\"whereabouts\",\"range\":\"192.0.2.0/24\",\"gateway\":\"192.0.2.1\"}"}}`,
			keep:   "whereabouts",
			omit:   []string{`"vlan"`, "192.0.2."},
			inputs: []string{"spec.networkNamespace", "spec.vlan", "spec.ipam.range", "spec.ipam.gateway"},
		},
		{
			resource: schema.GroupVersionResource{Group: "mellanox.com", Version: "v1alpha1", Resource: "ipoibnetworks"},
			object:   `{"spec":{"mtu":1500,"ipam":"synthetic-private malformed config"}}`,
			keep:     `"mtu":1500`,
			omit:     []string{`"ipam"`},
			inputs:   []string{"spec.ipam"},
		},
		{
			resource: schema.GroupVersionResource{Group: "resource.k8s.io", Version: "v1", Resource: "resourceclaims"},
			object: `{"status":{"allocation":{"devices":{"results":[
				{"request":"gpu","driver":"gpu.nvidia.com","pool":"synthetic-private-node","device":"gpu-0"}
			]}}}}`,
			keep: "gpu.nvidia.com",
			omit: []string{`"pool"`, `"device"`, "gpu-0"},
		},
	} {
		t.Run(tt.resource.Resource, func(t *testing.T) {
			var object unstructured.Unstructured
			if err := json.Unmarshal([]byte(tt.object), &object.Object); err != nil {
				t.Fatal(err)
			}
			public, inputs := resourceProjections[tt.resource].publicObject(object, "")
			if !slices.Equal(inputs, tt.inputs) {
				t.Errorf("lab inputs = %v, want %v", inputs, tt.inputs)
			}
			data, err := json.Marshal(public)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(data), tt.keep) {
				t.Errorf("artifact is missing %q", tt.keep)
			}
			checkPublicContents(t, data)
			for _, excluded := range tt.omit {
				if strings.Contains(string(data), excluded) {
					t.Errorf("artifact contains topology data %q", excluded)
				}
			}
		})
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
	projection := resourceProjections[schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}]
	public, _ := projection.publicObject(object, "active-product")
	data, _, err := unstructured.NestedStringMap(public, "data")
	if err != nil || len(data) != 1 || !strings.Contains(data["active-product"], "replicas: 4") {
		t.Fatalf("expected only the active GPU configuration, got %v (%v)", data, err)
	}
	if strings.Contains(data["active-product"], "private-value") || !strings.Contains(data["active-product"], "1g.5gb+me: 2") {
		t.Fatalf("expected validated MIG device settings, got %s", data["active-product"])
	}
	object.Object["data"] = map[string]any{"active-product": strings.Replace(profile, "replicas: 4", "replicas: private-value", 1)}
	public, _ = projection.publicObject(object, "active-product")
	if _, found, _ := unstructured.NestedString(public, "data", "active-product"); found {
		t.Fatal("expected the configuration to be omitted when a replica count is malformed")
	}
}
