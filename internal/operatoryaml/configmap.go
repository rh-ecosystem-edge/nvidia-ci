package operatoryaml

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/yaml"
)

type gpuConfig struct {
	Version    string                 `json:"version"`
	MIGConfigs map[string][]migDevice `json:"mig-configs,omitempty"`
	Sharing    *struct {
		TimeSlicing *timeSlicing `json:"timeSlicing,omitempty"`
	} `json:"sharing,omitempty"`
}

type timeSlicing struct {
	RenameByDefault            *bool `json:"renameByDefault,omitempty"`
	FailRequestsGreaterThanOne *bool `json:"failRequestsGreaterThanOne,omitempty"`
	Resources                  []struct {
		Name     string `json:"name"`
		Replicas int    `json:"replicas"`
	} `json:"resources,omitempty"`
}

type migDevice struct {
	Devices    json.RawMessage `json:"devices,omitempty"`
	MIGEnabled *bool           `json:"mig-enabled,omitempty"`
	MIGDevices map[string]int  `json:"mig-devices,omitempty"`
}

var migDeviceName = regexp.MustCompile(`^([0-9]+c\.)?[0-9]+g\.[0-9]+gb(\+[a-z0-9]+)?$`)

func copyConfigMap(source, result map[string]any, key string) {
	if key == "" {
		return
	}
	raw, _, _ := unstructured.NestedString(source, "data", key)
	var config gpuConfig
	if yaml.Unmarshal([]byte(raw), &config) != nil || config.Version != "v1" {
		return
	}
	for profile, devices := range config.MIGConfigs {
		if profile == "" || len(validation.IsValidLabelValue(profile)) != 0 {
			delete(config.MIGConfigs, profile)
			continue
		}
		for i := range devices {
			devices[i].sanitize()
		}
	}
	if config.Sharing != nil && config.Sharing.TimeSlicing != nil {
		config.Sharing.TimeSlicing.keepGPUResources()
	}
	if encoded, err := yaml.Marshal(config); err == nil {
		_ = unstructured.SetNestedField(result, string(encoded), "data", key)
	}
}

func (config *timeSlicing) keepGPUResources() {
	resources := config.Resources[:0]
	for _, resource := range config.Resources {
		profile, isMIG := strings.CutPrefix(resource.Name, "nvidia.com/mig-")
		if resource.Replicas > 0 && (resource.Name == "nvidia.com/gpu" || isMIG && migDeviceName.MatchString(profile)) {
			resources = append(resources, resource)
		}
	}
	config.Resources = resources
}

func (device *migDevice) sanitize() {
	if string(device.Devices) != `"all"` {
		var indices []int
		if json.Unmarshal(device.Devices, &indices) != nil || indices == nil || slices.ContainsFunc(indices, func(index int) bool { return index < 0 }) {
			device.Devices = nil
		}
	}
	for name, count := range device.MIGDevices {
		if !migDeviceName.MatchString(name) || count < 0 {
			delete(device.MIGDevices, name)
		}
	}
}
