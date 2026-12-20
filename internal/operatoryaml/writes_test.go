package operatoryaml

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

func TestRecordWritesUsesAcceptedInputAndOmitsCredentials(t *testing.T) {
	root := t.TempDir()
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		data, err := io.ReadAll(request.Body)
		if err != nil || !strings.Contains(string(data), "synthetic-secret") {
			t.Errorf("API did not receive the original request")
		}
		if strings.HasSuffix(request.URL.Path, "/rejected") {
			writer.WriteHeader(http.StatusForbidden)
			return
		}
		writer.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(writer, `{"apiVersion":"v1","kind":"Pod","metadata":{"name":"server-response"}}`)
	}))
	defer server.Close()

	client := &http.Client{Transport: RecordWrites(root)(server.Client().Transport)}
	for _, path := range []string{
		"/api/v1/namespaces/ci/pods",
		"/api/v1/namespaces/ci/pods?dryRun=All",
		"/api/v1/namespaces/ci/secrets",
		"/api/v1/namespaces/ci/pods/rejected",
	} {
		payload := `{"metadata":{"name":"workload","annotations":{"example":"synthetic-secret"}},"spec":{"containers":[{"name":"test","image":"nvcr.io/nvidia/example:1","env":[{"name":"PASSWORD","value":"synthetic-secret"}]}]}}`
		request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+path, strings.NewReader(payload))
		if err != nil {
			t.Fatal(err)
		}
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
	}

	directory := filepath.Join(root, "applied", "000001")
	data, err := os.ReadFile(filepath.Join(directory, "pod.ci.workload.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, unexpected := range []string{"synthetic-secret", "server-response", "annotations", "env:"} {
		if strings.Contains(string(data), unexpected) {
			t.Errorf("public request contains %q", unexpected)
		}
	}
	result, err := os.ReadFile(filepath.Join(directory, "snapshot.json"))
	if err != nil {
		t.Fatal(err)
	}
	var recorded snapshot
	if err := json.Unmarshal(result, &recorded); err != nil {
		t.Fatal(err)
	}
	if recorded.Operation != "create" || len(recorded.Entries) != 1 ||
		strings.Join(recorded.Entries[0].Omitted, ",") != "metadata,spec" {
		t.Fatalf("unexpected record: %+v", recorded)
	}
	paths, err := os.ReadDir(filepath.Join(root, "applied"))
	if err != nil || len(paths) != 1 {
		t.Fatalf("expected only the accepted workload, got %v, %v", paths, err)
	}
}

func TestRecordWritesHandlesClientGoProtobuf(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if !strings.HasPrefix(request.Header.Get("Content-Type"), "application/vnd.kubernetes.protobuf") {
			t.Error("client did not send protobuf")
		}
		writer.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(writer, `{"apiVersion":"v1","kind":"Pod","metadata":{"name":"protobuf-pod","namespace":"ci"}}`)
	}))
	defer server.Close()

	root := t.TempDir()
	config := &rest.Config{Host: server.URL}
	config.Wrap(RecordWrites(root))
	client := kubernetes.NewForConfigOrDie(config)
	_, err := client.CoreV1().Pods("ci").Create(context.Background(), &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "protobuf-pod"},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "example", Image: "quay.io/openshift/example:1"}}},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(root, "applied", "000001", "pod.ci.protobuf-pod.yaml"))
	if err != nil || !strings.Contains(string(data), "quay.io/openshift/example:1") {
		t.Fatalf("typed pod manifest was not captured: %v", err)
	}
}

func TestArchiveContainsAcceptedNNOAndGPUPolicyInputs(t *testing.T) {
	artifacts := t.TempDir()
	root := filepath.Join(artifacts, "operator-yaml", "run-deploy")
	if err := os.MkdirAll(root, 0755); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusCreated)
	}))
	defer server.Close()
	client := &http.Client{Transport: RecordWrites(root)(server.Client().Transport)}
	for _, policy := range []struct {
		resource string
		input    string
	}{
		{"/apis/mellanox.com/v1alpha1/nicclusterpolicies",
			`{"metadata":{"name":"nic"},"spec":{"ofedDriver":{"image":"doca-driver","forcePrecompiled":true,"imagePullSecrets":["synthetic-secret"]}}}`},
		{"/apis/nvidia.com/v1/clusterpolicies",
			`{"metadata":{"name":"gpu"},"spec":{"driver":{"enabled":true,"usePrecompiled":true,"env":[{"name":"TOKEN","value":"synthetic-secret"}]}}}`},
	} {
		request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+policy.resource, strings.NewReader(policy.input))
		if err != nil {
			t.Fatal(err)
		}
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
	}
	path := packageSnapshots(t, artifacts)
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
	archive := tar.NewReader(compressed)
	policies := []string{}
	for {
		member, err := archive.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(archive)
		if err != nil || strings.Contains(string(data), "synthetic-secret") {
			t.Fatalf("unsafe or unreadable archive member %s: %v", member.Name, err)
		}
		if strings.HasSuffix(member.Name, ".yaml") {
			policies = append(policies, member.Name)
		}
	}
	want := []string{"nno-install/run-deploy/applied/000001/nicclusterpolicy.nic.yaml",
		"nno-install/run-deploy/applied/000002/clusterpolicy.gpu.yaml"}
	if strings.Join(policies, ",") != strings.Join(want, ",") {
		t.Fatalf("archived policy order = %v, want %v", policies, want)
	}
}
