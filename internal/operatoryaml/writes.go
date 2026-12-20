package operatoryaml

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/golang/glog"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/transport"
	kjson "sigs.k8s.io/json"
	"sigs.k8s.io/yaml"
)

const maxWriteSize = 1024 * 1024

type writeRecorder struct {
	next http.RoundTripper
	root string
}

func (recorder writeRecorder) WrappedRoundTripper() http.RoundTripper {
	return recorder.next
}

// RecordWrites records an allowlisted projection of requests accepted by the API.
// The request body, response and errors returned to the test remain unchanged.
func RecordWrites(root string) transport.WrapperFunc {
	return func(next http.RoundTripper) http.RoundTripper {
		return writeRecorder{next: next, root: root}
	}
}

func (recorder writeRecorder) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.Method != http.MethodPost && request.Method != http.MethodPut && request.Method != http.MethodPatch {
		return recorder.next.RoundTrip(request)
	}
	target, allowed := writeTarget(request.URL.Path)
	if !allowed || request.URL.Query().Has("dryRun") {
		return recorder.next.RoundTrip(request)
	}

	operation := writeOperation(request)
	object := writeObjectInput(request, operation)
	response, err := recorder.next.RoundTrip(request)
	if err == nil && response.StatusCode >= 200 && response.StatusCode < 300 {
		recorder.record(target, operation, object)
	}
	return response, err
}

func writeOperation(request *http.Request) string {
	switch request.Method {
	case http.MethodPost:
		return "create"
	case http.MethodPut:
		return "update"
	}
	switch strings.Split(request.Header.Get("Content-Type"), ";")[0] {
	case "application/apply-patch+yaml":
		return "apply"
	case "application/merge-patch+json":
		return "merge-patch"
	case "application/strategic-merge-patch+json":
		return "strategic-merge-patch"
	default:
		return "unsupported-patch"
	}
}

func writeTarget(path string) (Target, bool) {
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	var group, version, namespace, name string
	switch {
	case len(parts) >= 4 && parts[0] == "apis":
		group, version, parts = parts[1], parts[2], parts[3:]
	case len(parts) >= 3 && parts[0] == "api":
		version, parts = parts[1], parts[2:]
	default:
		return Target{}, false
	}
	if len(parts) >= 3 && parts[0] == "namespaces" {
		namespace, parts = parts[1], parts[2:]
	}
	if len(parts) > 2 || len(validation.IsDNS1123Subdomain(namespace)) != 0 && namespace != "" {
		return Target{}, false
	}
	if len(parts) == 2 {
		name = parts[1]
	}
	target := Object(group, version, parts[0], namespace, name)
	_, allowed := resourceProjections[target.Resource]
	// ConfigMaps are projected only with a key explicitly chosen by the test.
	return target, allowed && target.Resource.Resource != "configmaps"
}

func writeObjectInput(request *http.Request, operation string) map[string]any {
	if request.GetBody == nil || request.ContentLength > maxWriteSize || operation == "unsupported-patch" {
		return nil
	}
	body, err := request.GetBody()
	if err != nil {
		return nil
	}
	defer func() { _ = body.Close() }()
	data, err := io.ReadAll(io.LimitReader(body, maxWriteSize+1))
	if err != nil || len(data) > maxWriteSize {
		return nil
	}
	var object map[string]any
	if strings.HasPrefix(request.Header.Get("Content-Type"), runtime.ContentTypeProtobuf) {
		typed, _, err := scheme.Codecs.UniversalDeserializer().Decode(data, nil, nil)
		if err != nil {
			return nil
		}
		object, err = runtime.DefaultUnstructuredConverter.ToUnstructured(typed)
		if err != nil {
			return nil
		}
	} else {
		data, err = yaml.YAMLToJSON(data)
		if err != nil || kjson.UnmarshalCaseSensitivePreserveInts(data, &object) != nil {
			return nil
		}
	}
	return object
}

func (recorder writeRecorder) record(target Target, operation string, object map[string]any) {
	now := time.Now().UTC()
	stage, err := os.MkdirTemp(recorder.root, ".capture-")
	if err != nil {
		glog.Warning("Could not stage operator YAML request")
		return
	}
	defer func() { _ = os.RemoveAll(stage) }()

	report := snapshot{Source: "apply-request", Sanitized: true, CapturedAt: now.Format(time.RFC3339Nano),
		Operation: operation, Entries: []entry{recordRequestObject(stage, target, object)}}
	path, err := reserveWritePath(recorder.root)
	if err != nil {
		glog.Warning("Could not reserve operator YAML request path")
		return
	}
	defer func() { _ = os.Remove(path + ".pending") }()
	if err := publishSnapshot(stage, path, report); err != nil {
		glog.Warning("Could not publish operator YAML request")
	}
}

func recordRequestObject(stage string, target Target, object map[string]any) entry {
	item := entry{Resource: target.Resource.String(), Namespace: target.Namespace, Name: target.Name, Status: "UnsupportedPayload"}
	if object == nil {
		return item
	}
	projection := resourceProjections[target.Resource]
	resource := unstructured.Unstructured{Object: object}
	resource.SetGroupVersionKind(target.Resource.GroupVersion().WithKind(projection.kind))
	if target.Namespace != "" {
		resource.SetNamespace(target.Namespace)
	}
	if target.Name != "" {
		resource.SetName(target.Name)
	}
	item.Name = resource.GetName()
	for _, field := range []string{"generation", "creationTimestamp", "resourceVersion", "uid", "managedFields"} {
		unstructured.RemoveNestedField(object, "metadata", field)
	}
	unstructured.RemoveNestedField(object, "status")
	public, inputs := projection.publicObject(resource, "")
	item.LabInputs = inputs
	item.Omitted = omittedSections(object, public, "metadata", "spec", "data", "binaryData", "rules", "secrets", "imagePullSecrets")
	return writePublicObject(stage, public, item, projection.kind)
}

func omittedSections(source, output map[string]any, names ...string) []string {
	var omitted []string
	for _, name := range names {
		if !reflect.DeepEqual(source[name], output[name]) {
			omitted = append(omitted, name)
		}
	}
	return omitted
}

func reserveWritePath(root string) (string, error) {
	parent := filepath.Join(root, "applied")
	if err := os.MkdirAll(parent, 0755); err != nil {
		return "", err
	}
	existing, err := os.ReadDir(parent)
	if err != nil {
		return "", err
	}
	for order := len(existing) + 1; ; order++ {
		path := filepath.Join(parent, fmt.Sprintf("%06d", order))
		reservation, err := os.OpenFile(path+".pending", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err == nil {
			_ = reservation.Close()
			_, err := os.Stat(path)
			if errors.Is(err, fs.ErrNotExist) {
				return path, nil
			}
			_ = os.Remove(path + ".pending")
			if err != nil {
				return "", err
			}
			continue
		}
		if !errors.Is(err, fs.ErrExist) {
			return "", err
		}
	}
}
