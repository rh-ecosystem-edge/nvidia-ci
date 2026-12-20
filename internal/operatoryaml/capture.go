// Package operatoryaml collects selected operator configuration for public CI artifacts.
package operatoryaml

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/golang/glog"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/dynamic"
	"sigs.k8s.io/yaml"
)

// Target selects resources by name, name prefix, or label.
type Target struct {
	Resource      schema.GroupVersionResource
	Namespace     string
	Name          string
	Prefixes      []string
	LabelSelector string
	configKey     string
}

// Object selects a resource by its exact name.
func Object(group, version, resource, namespace, name string) Target {
	return Target{Resource: schema.GroupVersionResource{Group: group, Version: version, Resource: resource},
		Namespace: namespace, Name: name}
}

// Matching selects a component's objects by name within its operator namespace.
func Matching(group, version, resource, namespace string, prefixes ...string) Target {
	return Target{Resource: schema.GroupVersionResource{Group: group, Version: version, Resource: resource},
		Namespace: namespace, Prefixes: prefixes}
}

// ClusterPolicy selects the GPU Operator's cluster-scoped policy.
func ClusterPolicy(name string) Target {
	return Object("nvidia.com", "v1", "clusterpolicies", "", name)
}

// OLMTargets selects a subscription and the operator's CSVs, which may be in different namespaces.
func OLMTargets(subscriptionNamespace, subscriptionName, csvNamespace, packageName string) []Target {
	return []Target{
		Object("operators.coreos.com", "v1alpha1", "subscriptions", subscriptionNamespace, subscriptionName),
		Matching("operators.coreos.com", "v1alpha1", "clusterserviceversions", csvNamespace, packageName+"."),
	}
}

// NodeFeatureDiscovery selects the NFD instance used by the test.
func NodeFeatureDiscovery(namespace, name string) Target {
	return Object("nfd.openshift.io", "v1", "nodefeaturediscoveries", namespace, name)
}

// DriverTargets selects a driver DaemonSet and its pods by their shared label.
func DriverTargets(namespace, selector string) []Target {
	pods := Matching("", "v1", "pods", namespace)
	sets := Matching("apps", "v1", "daemonsets", namespace)
	pods.LabelSelector = selector
	sets.LabelSelector = selector
	return []Target{sets, pods}
}

// ConfigMap selects only the data entry used by the test.
func ConfigMap(namespace, name, key string) Target {
	target := Object("", "v1", "configmaps", namespace, name)
	target.configKey = key
	return target
}

// DRAWorkloadTargets selects a workload pod, its claim template, and generated claims.
func DRAWorkloadTargets(namespace, podName, templateName string) []Target {
	return []Target{
		Object("resource.k8s.io", "v1", "resourceclaimtemplates", namespace, templateName),
		Matching("resource.k8s.io", "v1", "resourceclaims", namespace, podName+"-"),
		Object("", "v1", "pods", namespace, podName),
	}
}

type entry struct {
	Resource  string   `json:"resource"`
	Namespace string   `json:"namespace,omitempty"`
	Name      string   `json:"name,omitempty"`
	File      string   `json:"file,omitempty"`
	Status    string   `json:"status"`
	LabInputs []string `json:"labInputs,omitempty"`
	Omitted   []string `json:"omittedSections,omitempty"`
}

type snapshot struct {
	Source     string     `json:"source"`
	Sanitized  bool       `json:"sanitized"`
	CapturedAt string     `json:"capturedAt"`
	Operation  string     `json:"operation,omitempty"`
	Chart      *HelmChart `json:"chart,omitempty"`
	Bundle     *Bundle    `json:"bundle,omitempty"`
	Entries    []entry    `json:"entries"`
}

// Capture writes a bounded snapshot. CI enables it with a directory unique to the runner invocation.
func Capture(client dynamic.Interface, suite, spec, phase string, targets ...Target) {
	root := os.Getenv("OPERATOR_YAML_CAPTURE_DIR")
	if root == "" {
		return
	}
	path := filepath.Join(root, suite, spec, phase)
	stage, err := os.MkdirTemp(root, ".capture-")
	if err != nil {
		glog.Warning("Could not create operator YAML staging directory")
		return
	}
	defer func() { _ = os.RemoveAll(stage) }()

	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	report := snapshot{Source: "live-api", Sanitized: true, CapturedAt: time.Now().UTC().Format(time.RFC3339),
		Entries: []entry{}}
	for _, target := range targets {
		report.Entries = append(report.Entries, captureTarget(ctx, client, stage, target)...)
	}
	if err := publishSnapshot(stage, path, report); err != nil {
		glog.Warningf("Could not publish operator YAML checkpoint %s/%s/%s", suite, spec, phase)
	}
}

func publishSnapshot(stage, path string, report snapshot) error {
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(stage, "snapshot.json"), append(data, '\n'), 0644); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	if err := os.Chmod(stage, 0755); err != nil {
		return err
	}
	if err := os.Rename(stage, path); err != nil {
		if _, statErr := os.Stat(path); statErr != nil {
			return err
		}
		// A Ginkgo retry can reach the same checkpoint in the same invocation.
		return os.Rename(stage, path+"-"+strings.TrimPrefix(filepath.Base(stage), ".capture-"))
	}
	return nil
}

func captureTarget(ctx context.Context, client dynamic.Interface, stage string, target Target) []entry {
	projection, allowed := resourceProjections[target.Resource]
	if !allowed {
		return []entry{{Resource: target.Resource.String(), Status: "UnsupportedKind"}}
	}

	item := entry{Resource: target.Resource.String(), Namespace: target.Namespace, Name: target.Name}
	objects, err := target.read(ctx, client)
	if err != nil {
		item.Status = string(apierrors.ReasonForError(err))
		if ctx.Err() != nil {
			item.Status = "Timeout"
		}
		return []entry{item}
	}
	if len(objects) == 0 {
		item.Status = "Absent"
		return []entry{item}
	}
	entries := make([]entry, 0, len(objects))
	for _, object := range objects {
		object.SetAPIVersion(target.Resource.GroupVersion().String())
		entries = append(entries, writeObject(stage, object, item, projection, target.configKey))
	}
	return entries
}

func (target Target) read(ctx context.Context, client dynamic.Interface) ([]unstructured.Unstructured, error) {
	var resource dynamic.ResourceInterface = client.Resource(target.Resource)
	if target.Namespace != "" {
		resource = client.Resource(target.Resource).Namespace(target.Namespace)
	}
	if target.Name != "" {
		object, err := resource.Get(ctx, target.Name, metav1.GetOptions{})
		if err != nil {
			return nil, err
		}
		return []unstructured.Unstructured{*object}, nil
	}
	if len(target.Prefixes) == 0 && target.LabelSelector == "" {
		return nil, nil
	}
	list, err := resource.List(ctx, metav1.ListOptions{LabelSelector: target.LabelSelector})
	if err != nil {
		return nil, err
	}
	if len(target.Prefixes) == 0 {
		return list.Items, nil
	}
	var matches []unstructured.Unstructured
	for _, object := range list.Items {
		for _, prefix := range target.Prefixes {
			if strings.HasPrefix(object.GetName(), prefix) {
				matches = append(matches, object)
				break
			}
		}
	}
	return matches, nil
}

func writeObject(stage string, object unstructured.Unstructured, item entry, projection resourceProjection, configKey string) entry {
	item.Name = object.GetName()
	public, inputs := projection.publicObject(object, configKey)
	item.LabInputs = inputs
	return writePublicObject(stage, public, item, projection.kind)
}

func writePublicObject(stage string, public map[string]any, item entry, kind string) entry {
	if len(validation.IsDNS1123Subdomain(item.Name)) != 0 {
		item.Status = "InvalidName"
		return item
	}
	file := strings.ToLower(kind) + "."
	if item.Namespace != "" {
		file += item.Namespace + "."
	}
	file += item.Name + ".yaml"
	data, err := yaml.Marshal(public)
	path := filepath.Join(stage, file)
	if err != nil || os.WriteFile(path, data, 0644) != nil {
		_ = os.Remove(path)
		item.Status = "WriteError"
		return item
	}
	item.File = file
	item.Status = "Captured"
	return item
}
