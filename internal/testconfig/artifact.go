package testconfig

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

const (
	ExpectedGPUCatalogEnv = "NVIDIA_CI_REPLAY_GPU_CATALOG"
	ExpectedNNOCatalogEnv = "NVIDIA_CI_REPLAY_NNO_CATALOG"
	ExpectedPayloadEnv    = "NVIDIA_CI_REPLAY_OCP_PAYLOAD"
	ExpectedGPUCSVEnv     = "NVIDIA_CI_REPLAY_GPU_CSV"
	ExpectedNNOCSVEnv     = "NVIDIA_CI_REPLAY_NNO_CSV"
	ExpectedKernelEnv     = "NVIDIA_CI_REPLAY_GPU_KERNEL"
	StatusPinned          = "pinned"
	StatusDiscovery       = "discovery-required"
	StatusUnavailable     = "not-replayable"
)

type Replay struct {
	RequireSecureBoot bool   `yaml:"requireSecureBoot,omitempty"`
	RunnerCommit      string `yaml:"runnerCommit,omitempty"`
	TestImage         string `yaml:"testImage,omitempty"`
	OpenShiftVersion  string `yaml:"openShiftVersion,omitempty"`
	OpenShiftPayload  string `yaml:"openShiftPayload,omitempty"`
	GPUCSV            string `yaml:"gpuCSV,omitempty"`
	GPUCatalogImage   string `yaml:"gpuCatalogImage,omitempty"`
	GPUKernel         string `yaml:"gpuKernel,omitempty"`
	NNOCSV            string `yaml:"nnoCSV,omitempty"`
	NNOCatalogImage   string `yaml:"nnoCatalogImage,omitempty"`
}

type Observation struct {
	Selection        string   `json:"selection,omitempty"`
	OpenShiftVersion string   `json:"openShiftVersion,omitempty"`
	OpenShiftPayload string   `json:"openShiftPayload,omitempty"`
	GPUCSV           string   `json:"gpuCSV,omitempty"`
	GPUCatalogImage  string   `json:"gpuCatalogImage,omitempty"`
	GPUKernel        string   `json:"gpuKernel,omitempty"`
	GPUChannel       string   `json:"gpuChannel,omitempty"`
	GPUBundle        string   `json:"gpuBundle,omitempty"`
	GPUBranches      []string `json:"gpuBranches,omitempty"`
	NNOCSV           string   `json:"nnoCSV,omitempty"`
	NNOCatalogImage  string   `json:"nnoCatalogImage,omitempty"`
	NNOChannel       string   `json:"nnoChannel,omitempty"`
	NNOBundle        string   `json:"nnoBundle,omitempty"`
	OFEDPullSpec     string   `json:"ofedPullSpec,omitempty"`
	DRAChartVersion  string   `json:"draChartVersion,omitempty"`
}

type outcome struct {
	Replay string `json:"replay"`
	Result string `json:"result"`
	File   string `json:"file,omitempty"`
	Reason string `json:"reason,omitempty"`
}

var stageName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*\.yaml$`)
var digestRef = regexp.MustCompile(`@sha256:[a-f0-9]{64}$`)

func NewArtifactDir(root string) (string, error) {
	root, err := filepath.Abs(filepath.Join(root, "test-configs"))
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(root, 0755); err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp(root, "run-")
	if err != nil {
		return "", err
	}
	// The Prow sidecar can run under a different user.
	return dir, os.Chmod(dir, 0755)
}

func Begin(dir, name string, cfg Config) error {
	if !stageName.MatchString(name) || name == "launch.yaml" {
		return errors.New("invalid replay artifact filename")
	}
	if cfg.Replay == nil {
		cfg.Replay = &Replay{}
	}
	cfg.Replay.RunnerCommit = runnerCommit()
	cfg.Replay.TestImage = ""
	if image := os.Getenv("TEST_CONFIG_IMAGE"); ImmutableRef(image) {
		cfg.Replay.TestImage = image
	}
	data, err := yaml.Marshal(cfg)
	if err != nil {
		return err
	}
	if err := writeAtomic(dir, "launch.yaml", data); err != nil {
		return err
	}
	if err := writeAtomic(dir, name, data); err != nil {
		return err
	}
	return writeOutcome(dir, outcome{Replay: cfg.Fidelity(), Result: "started", File: name})
}

func MarkUnavailable(dir, reason string) error {
	return writeOutcome(dir, outcome{Replay: StatusUnavailable, Result: "unknown", Reason: reason})
}

func Finish(dir string, exitCode int) error {
	data, err := os.ReadFile(filepath.Join(dir, "status.json"))
	if err != nil {
		return err
	}
	var status outcome
	if err := json.Unmarshal(data, &status); err != nil {
		return err
	}
	status.Result = "passed"
	if exitCode != 0 {
		status.Result = "failed"
	}
	if status.File == "" {
		return writeOutcome(dir, status)
	}
	cfg, err := Load(filepath.Join(dir, "launch.yaml"))
	if err != nil {
		return err
	}
	entries, err := filepath.Glob(filepath.Join(dir, "observation-*.json"))
	if err != nil {
		return err
	}
	for _, path := range entries {
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		var obs Observation
		if err := json.Unmarshal(data, &obs); err != nil {
			return err
		}
		cfg.apply(obs)
	}
	status.Replay = cfg.Fidelity()
	if err := cfg.Validate(); err != nil {
		return err
	}
	replay, err := yaml.Marshal(cfg)
	if err != nil {
		return err
	}
	if err := writeAtomic(dir, status.File, replay); err != nil {
		return err
	}
	return writeOutcome(dir, status)
}

func (c *Config) apply(o Observation) {
	if c.Replay == nil {
		c.Replay = &Replay{}
	}
	assign(&c.Replay.OpenShiftVersion, o.OpenShiftVersion)
	assign(&c.Replay.OpenShiftPayload, o.OpenShiftPayload)
	if c.GPU != nil {
		assign(&c.Replay.GPUCSV, o.GPUCSV)
		assign(&c.Replay.GPUCatalogImage, o.GPUCatalogImage)
		assign(&c.Replay.GPUKernel, o.GPUKernel)
		assign(&c.GPU.Install.SubscriptionChannel, o.GPUChannel)
		assign(&c.GPU.Install.BundleImage, o.GPUBundle)
		if len(o.GPUBranches) > 0 {
			c.GPU.Driver.Branches = strings.Join(o.GPUBranches, ",")
		}
	}
	if c.NNO != nil {
		assign(&c.Replay.NNOCSV, o.NNOCSV)
		assign(&c.Replay.NNOCatalogImage, o.NNOCatalogImage)
		assign(&c.NNO.Install.SubscriptionChannel, o.NNOChannel)
		assign(&c.NNO.Install.BundleImage, o.NNOBundle)
		if o.OFEDPullSpec != "" && !c.NNO.PreparePrecompiledOnly {
			c.NNO.OFED.PullSpec = o.OFEDPullSpec
		}
	}
	if c.DRA != nil {
		assign(&c.DRA.Chart.Version, o.DRAChartVersion)
	}
}

func assign(field *string, value string) {
	if value != "" {
		*field = value
	}
}

func (c Config) Fidelity() string {
	if c.GPU == nil && c.NNO == nil && c.DRA == nil {
		return StatusPinned
	}
	if c.Replay == nil || !ImmutableRef(c.Replay.OpenShiftPayload) {
		return StatusDiscovery
	}
	if c.GPU != nil {
		if !installPinned(c.GPU.Install.Source, c.GPU.Install.BundleImage, c.Replay.GPUCatalogImage, c.Replay.GPUCSV) {
			return StatusDiscovery
		}
		if c.GPU.Driver.UsePrecompiled && (c.GPU.Driver.Branches == "" ||
			strings.EqualFold(c.GPU.Driver.Branches, "all") || c.Replay.GPUKernel == "") {
			return StatusDiscovery
		}
	}
	if c.NNO != nil && !c.NNO.CleanupDriversOnly {
		if !installPinned(c.NNO.Install.Source, c.NNO.Install.BundleImage,
			c.Replay.NNOCatalogImage, c.Replay.NNOCSV) {
			return StatusDiscovery
		}
		if c.NNO.OFED.UsePrecompiled && c.NNO.OFED.PullSpec == "" {
			return StatusDiscovery
		}
	}
	if c.DRA != nil && c.DRA.Chart.Version == "" {
		return StatusDiscovery
	}
	return StatusPinned
}

func installPinned(source InstallSource, bundle, catalog, csv string) bool {
	if source == bundleInstall {
		return ImmutableRef(bundle)
	}
	return csv != "" && ImmutableRef(catalog)
}

// SameImage allows mirror references with the same immutable digest.
func SameImage(expected, actual string) bool {
	if expected == actual {
		return true
	}
	return ImmutableRef(expected) && ImmutableRef(actual) &&
		expected[strings.LastIndexByte(expected, '@'):] == actual[strings.LastIndexByte(actual, '@'):]
}

func ImmutableRef(value string) bool {
	return safeReference.MatchString(value) && digestRef.MatchString(value)
}

var revisionPattern = regexp.MustCompile(`^[a-f0-9]{7,64}$`)

func runnerCommit() string {
	for _, key := range []string{"TEST_CONFIG_REVISION", "OPENSHIFT_BUILD_COMMIT", "SOURCE_GIT_COMMIT"} {
		if value := os.Getenv(key); revisionPattern.MatchString(value) {
			return value
		}
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range info.Settings {
			if setting.Key == "vcs.revision" {
				return setting.Value
			}
		}
	}
	return ""
}

const (
	SelectionError    = "error"
	SelectionNoMatch  = "no-match"
	SelectionSelected = "selected"
)

func Record(name string, value Observation) error {
	dir := os.Getenv(ObservationEnv)
	if dir == "" {
		return nil
	}
	if !slices.Contains([]string{"ocp", "gpu-install", "gpu-kernel", "gpu-driver", "nno-install", "nno-existing", "nno-driver", "dra"}, name) {
		return errors.New("unknown test config observation")
	}
	if value.Selection != "" && !slices.Contains([]string{SelectionError, SelectionNoMatch, SelectionSelected}, value.Selection) {
		return errors.New("invalid replay selection outcome")
	}
	for _, field := range []string{value.OpenShiftVersion, value.OpenShiftPayload, value.GPUCSV,
		value.GPUCatalogImage, value.GPUKernel, value.GPUChannel, value.GPUBundle, value.NNOCSV,
		value.NNOCatalogImage, value.NNOChannel, value.NNOBundle, value.OFEDPullSpec, value.DRAChartVersion} {
		if field != "" && !safeReference.MatchString(field) {
			return errors.New("invalid replay observation")
		}
	}
	for _, branch := range value.GPUBranches {
		if !gpuBranches.MatchString(branch) {
			return errors.New("invalid GPU branch observation")
		}
	}
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return writeAtomic(dir, "observation-"+name+".json", data)
}

func writeOutcome(dir string, value outcome) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(dir, "status.json", append(data, '\n'))
}

func writeAtomic(dir, name string, data []byte) error {
	file, err := os.CreateTemp(dir, ".test-config-")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(file.Name()) }()
	if err := file.Chmod(0644); err != nil {
		_ = file.Close()
		return err
	}
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := os.Rename(file.Name(), filepath.Join(dir, name)); err != nil {
		return fmt.Errorf("write %s: %w", name, err)
	}
	return nil
}
