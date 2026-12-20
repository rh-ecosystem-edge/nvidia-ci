package operatoryaml

import (
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/golang/glog"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/yaml"
)

// HelmChart identifies the chart that Helm loaded and installed.
type HelmChart struct {
	Name      string `json:"name"`
	Version   string `json:"version"`
	Source    string `json:"source,omitempty"`
	Release   string `json:"release"`
	Namespace string `json:"namespace"`
}

// RecordHelmChart stores the pinned chart identity and approved values.
func RecordHelmChart(chart HelmChart, values map[string]any) {
	root := os.Getenv("OPERATOR_YAML_CAPTURE_DIR")
	if root == "" || !imageFields["version"].MatchString(chart.Version) {
		return
	}
	for _, name := range []string{chart.Name, chart.Release, chart.Namespace} {
		if len(validation.IsDNS1123Subdomain(name)) != 0 {
			return
		}
	}
	item := entry{Resource: "HelmChart", Name: chart.Release, Namespace: chart.Namespace, File: "values.yaml", Status: "Captured"}
	switch chart.Source {
	case "https://helm.ngc.nvidia.com/nvidia",
		"oci://us-central1-docker.pkg.dev/k8s-staging-images/dra-driver-nvidia/charts/dra-driver-nvidia-gpu":
	default:
		chart.Source = ""
		item.LabInputs = []string{"chart.source"}
	}
	public, omitted := helmValues(values)
	item.Omitted = omitted
	stage, err := os.MkdirTemp(root, ".capture-")
	if err != nil {
		glog.Warning("Could not stage Helm chart evidence")
		return
	}
	defer func() { _ = os.RemoveAll(stage) }()
	content, err := yaml.Marshal(public)
	if err != nil || os.WriteFile(filepath.Join(stage, item.File), content, 0644) != nil {
		glog.Warning("Could not write Helm chart values")
		return
	}
	publishInstall(root, stage, snapshot{Source: "helm-install", Chart: &chart, Entries: []entry{item}})
}

func helmValues(values map[string]any) (map[string]any, []string) {
	const imageKey = "image"
	public := project(values, fields{
		"resources":                   {"gpus": scalars("enabled")},
		"gpuResourcesEnabledOverride": nil,
		imageKey:                      scalars("repository", "tag"),
	})
	if image, ok := public[imageKey].(map[string]any); ok {
		if tag, ok := image["tag"].(string); !ok || !imageFields["version"].MatchString(tag) {
			delete(image, "tag")
		}
	}
	if root, _ := values["nvidiaDriverRoot"].(string); root == "/run/nvidia/driver" {
		public["nvidiaDriverRoot"] = root
	}
	if controller, ok := values["controller"].(map[string]any); ok {
		tolerations, _ := controller["tolerations"].([]map[string]any)
		var selected []map[string]any
		for _, item := range tolerations {
			key, _ := item["key"].(string)
			if slices.Contains([]string{"node-role.kubernetes.io/master", "node-role.kubernetes.io/control-plane"}, key) &&
				item["operator"] == "Exists" && item["effect"] == "NoSchedule" && len(item) == 3 {
				selected = append(selected, item)
			}
		}
		if len(selected) != 0 {
			public["controller"] = map[string]any{"tolerations": selected}
		}
	}
	return public, omittedSections(values, public, "resources", imageKey, "controller", "nvidiaDriverRoot")
}

// Bundle identifies an operator-sdk bundle installation.
type Bundle struct {
	Image     string `json:"image"`
	Namespace string `json:"namespace"`
}

// RecordBundle publishes the operator-sdk input without collecting its generated resources.
func RecordBundle(image, namespace string) {
	root := os.Getenv("OPERATOR_YAML_CAPTURE_DIR")
	if root == "" || !imageFields["image"].MatchString(image) || len(validation.IsDNS1123Subdomain(namespace)) != 0 {
		return
	}
	stage, err := os.MkdirTemp(root, ".capture-")
	if err != nil {
		glog.Warning("Could not stage operator bundle evidence")
		return
	}
	defer func() { _ = os.RemoveAll(stage) }()
	publishInstall(root, stage, snapshot{Source: "operator-sdk-bundle",
		Bundle: &Bundle{Image: image, Namespace: namespace}, Entries: []entry{}})
}

func publishInstall(root, stage string, report snapshot) {
	now := time.Now().UTC()
	report.CapturedAt = now.Format(time.RFC3339Nano)
	report.Sanitized = true
	path := filepath.Join(root, "installations", now.Format("20060102T150405.000000000"))
	if err := publishSnapshot(stage, path, report); err != nil {
		glog.Warning("Could not publish operator installation evidence")
	}
}
