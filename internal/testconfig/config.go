package testconfig

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/onsi/ginkgo/v2/types"
	"go.yaml.in/yaml/v3"
)

const (
	Version           = 1
	ObservationEnv    = "NVIDIA_CI_CONFIG_OBSERVATIONS"
	DefaultReportsDir = "/tmp/reports"
)

type Config struct {
	Dummy   *Dummy  `yaml:"dummy,omitempty"`
	Version int     `yaml:"version"`
	Run     Run     `yaml:"run"`
	GPU     *GPU    `yaml:"gpu,omitempty"`
	NNO     *NNO    `yaml:"nno,omitempty"`
	DRA     *DRA    `yaml:"dra,omitempty"`
	NFD     *NFD    `yaml:"nfd,omitempty"`
	Nodes   Nodes   `yaml:"nodes"`
	Logging Logging `yaml:"logging"`
	Reports Reports `yaml:"reports"`
	Replay  *Replay `yaml:"replay,omitempty"`
}

type Run struct {
	Suites      []string       `yaml:"suites"`
	LabelFilter string         `yaml:"labelFilter" env:"TEST_LABELS"`
	Trace       bool           `yaml:"trace" env:"TEST_TRACE"`
	Verbose     bool           `yaml:"verbose" env:"TEST_VERBOSE"`
	DryRun      bool           `yaml:"dryRun" env:"DRY_RUN"`
	Seed        *int64         `yaml:"seed,omitempty"`
	SuiteFlags  map[string]any `yaml:"suiteFlags,omitempty"`
}

type GPU struct {
	Install            GPUInstall `yaml:"install"`
	Driver             GPUDriver  `yaml:"driver"`
	InstanceType       string     `yaml:"instanceType,omitempty" env:"NVIDIAGPU_GPU_MACHINESET_INSTANCE_TYPE"`
	CleanupAfterTest   *bool      `yaml:"cleanupAfterTest,omitempty" env:"NVIDIAGPU_CLEANUP"`
	ClusterPolicyPatch Patch      `yaml:"clusterPolicyPatch,omitempty" env:"NVIDIAGPU_GPU_CLUSTER_POLICY_PATCH"`
}

type InstallSource string

const (
	catalogInstall InstallSource = "catalog"
	bundleInstall  InstallSource = "bundle"
)

type GPUInstall struct {
	Source               InstallSource `yaml:"source" env:"NVIDIAGPU_DEPLOY_FROM_BUNDLE"`
	CatalogSource        string        `yaml:"catalogSource,omitempty" env:"NVIDIAGPU_CATALOGSOURCE"`
	FallbackCatalogImage string        `yaml:"fallbackCatalogImage,omitempty" env:"NVIDIAGPU_GPU_FALLBACK_CATALOGSOURCE_INDEX_IMAGE"`
	SubscriptionChannel  string        `yaml:"subscriptionChannel,omitempty" env:"NVIDIAGPU_SUBSCRIPTION_CHANNEL"`
	UpgradeChannel       string        `yaml:"upgradeChannel,omitempty" env:"NVIDIAGPU_SUBSCRIPTION_UPGRADE_TO_CHANNEL"`
	BundleImage          string        `yaml:"bundleImage,omitempty" env:"NVIDIAGPU_BUNDLE_IMAGE"`
}

type GPUDriver struct {
	UsePrecompiled bool   `yaml:"usePrecompiled" env:"NVIDIAGPU_USE_PRECOMPILED_DRIVER"`
	Branches       string `yaml:"branches,omitempty" env:"NVIDIAGPU_PRECOMPILED_DRIVER_BRANCH"`
}

type NNO struct {
	Install                NNOInstall `yaml:"install"`
	OFED                   OFED       `yaml:"ofed"`
	RDMA                   RDMA       `yaml:"rdma"`
	Profile                string     `yaml:"profile,omitempty"`
	CleanupAfterTest       *bool      `yaml:"cleanupAfterTest,omitempty" env:"NVIDIANETWORK_CLEANUP"`
	ReuseNNO               bool       `yaml:"reuseNNO,omitempty" env:"NVIDIANETWORK_REUSE_NNO"`
	PreparePrecompiledOnly bool       `yaml:"preparePrecompiledOnly,omitempty" env:"NVIDIANETWORK_PREPARE_PRECOMPILED_ONLY"`
	CleanupDriversOnly     bool       `yaml:"cleanupDriversOnly,omitempty" env:"NVIDIANETWORK_CLEANUP_DRIVERS_ONLY"`
}

type NNOInstall struct {
	Source               InstallSource `yaml:"source" env:"NVIDIANETWORK_DEPLOY_FROM_BUNDLE"`
	CatalogSource        string        `yaml:"catalogSource,omitempty" env:"NVIDIANETWORK_CATALOGSOURCE"`
	FallbackCatalogImage string        `yaml:"fallbackCatalogImage,omitempty" env:"NVIDIANETWORK_NNO_FALLBACK_CATALOGSOURCE_INDEX_IMAGE"`
	SubscriptionChannel  string        `yaml:"subscriptionChannel,omitempty" env:"NVIDIANETWORK_SUBSCRIPTION_CHANNEL"`
	UpgradeChannel       string        `yaml:"upgradeChannel,omitempty" env:"NVIDIANETWORK_SUBSCRIPTION_UPGRADE_TO_CHANNEL"`
	BundleImage          string        `yaml:"bundleImage,omitempty" env:"NVIDIANETWORK_BUNDLE_IMAGE"`
}

type OFED struct {
	UsePrecompiled bool   `yaml:"usePrecompiled" env:"NVIDIANETWORK_USE_PRECOMPILED_OFED"`
	PullSpec       string `yaml:"pullSpec,omitempty" env:"NVIDIANETWORK_OFED_DRIVER_PULLSPEC"`
	Version        string `yaml:"version,omitempty" env:"NVIDIANETWORK_OFED_DRIVER_VERSION"`
	Repository     string `yaml:"repository,omitempty" env:"NVIDIANETWORK_OFED_REPOSITORY"`
}

type RDMA struct {
	Namespace           string `yaml:"namespace,omitempty" env:"NVIDIANETWORK_RDMA_WORKLOAD_NAMESPACE"`
	LinkType            string `yaml:"linkType,omitempty" env:"NVIDIANETWORK_RDMA_LINK_TYPE"`
	Client              string `yaml:"client,omitempty" env:"NVIDIANETWORK_RDMA_CLIENT_HOSTNAME" profile:"true"`
	Server              string `yaml:"server,omitempty" env:"NVIDIANETWORK_RDMA_SERVER_HOSTNAME" profile:"true"`
	TestImage           string `yaml:"testImage,omitempty" env:"NVIDIANETWORK_RDMA_TEST_IMAGE"`
	Device              string `yaml:"device,omitempty" env:"NVIDIANETWORK_RDMA_MLX_DEVICE" profile:"true"`
	NetworkType         string `yaml:"networkType,omitempty" env:"NVIDIANETWORK_RDMA_NETWORK_TYPE"`
	GPUDirect           bool   `yaml:"gpuDirect" env:"NVIDIANETWORK_RDMA_GPUDIRECT"`
	SRIOVNetworkName    string `yaml:"sriovNetworkName,omitempty" env:"NVIDIANETWORK_RDMA_SRIOV_NETWORK_NAME"`
	EthernetInterface   string `yaml:"ethernetInterface,omitempty" env:"NVIDIANETWORK_MELLANOX_ETH_INTERFACE_NAME" profile:"true"`
	InfinibandInterface string `yaml:"infinibandInterface,omitempty" env:"NVIDIANETWORK_MELLANOX_IB_INTERFACE_NAME" profile:"true"`
	MacvlanNetworkName  string `yaml:"macvlanNetworkName,omitempty" env:"NVIDIANETWORK_MACVLANNETWORK_NAME"`
	MacvlanRange        string `yaml:"macvlanRange,omitempty" env:"NVIDIANETWORK_MACVLANNETWORK_IPAM_RANGE" profile:"true"`
	MacvlanGateway      string `yaml:"macvlanGateway,omitempty" env:"NVIDIANETWORK_MACVLANNETWORK_IPAM_GATEWAY" profile:"true"`
	IPoIBNetworkName    string `yaml:"ipoibNetworkName,omitempty" env:"NVIDIANETWORK_IPOIBNETWORK_NAME"`
	IPoIBRange          string `yaml:"ipoibRange,omitempty" env:"NVIDIANETWORK_IPOIBNETWORK_IPAM_RANGE" profile:"true"`
	IPoIBExcludeIP1     string `yaml:"ipoibExcludeIP1,omitempty" env:"NVIDIANETWORK_IPOIBNETWORK_IPAM_EXCLUDEIP1" profile:"true"`
	IPoIBExcludeIP2     string `yaml:"ipoibExcludeIP2,omitempty" env:"NVIDIANETWORK_IPOIBNETWORK_IPAM_EXCLUDEIP2" profile:"true"`
}

type DRA struct {
	Chart         Chart  `yaml:"chart"`
	ImageRegistry string `yaml:"imageRegistry,omitempty" env:"DRA_IMAGE_REGISTRY"`
	ImageTag      string `yaml:"imageTag,omitempty" env:"DRA_IMAGE_TAG"`
}

type Chart struct {
	Source  string `yaml:"source" env:"DRA_CHART_SOURCE"`
	Version string `yaml:"version,omitempty" env:"DRA_CHART_VERSION"`
}

type NFD struct {
	FallbackCatalogImage string `yaml:"fallbackCatalogImage,omitempty" env:"NFD_FALLBACK_CATALOGSOURCE_INDEX_IMAGE"`
}

type Nodes struct {
	RolePrefix        string `yaml:"rolePrefix" env:"KUBERNETES_ROLE_PREFIX"`
	WorkerLabel       string `yaml:"workerLabel" env:"WORKER_LABEL"`
	ControlPlaneLabel string `yaml:"controlPlaneLabel" env:"CONTROL_PLANE_LABEL"`
}

type Logging struct {
	Verbosity int  `yaml:"verbosity" env:"VERBOSE_LEVEL"`
	NoColor   bool `yaml:"noColor,omitempty" env:"NO_COLOR"`
}

type Dummy struct {
	ReportSuccess *bool `yaml:"reportSuccess,omitempty" env:"DUMMY_REPORT_SUCCESS"`
}

type Reports struct {
	DumpOnFailure bool `yaml:"dumpOnFailure" env:"DUMP_FAILED_TESTS"`
}

type Patch []PatchOperation

type PatchOperation struct {
	Op    string    `yaml:"op" json:"op"`
	Path  string    `yaml:"path" json:"path"`
	From  *string   `yaml:"from,omitempty" json:"from,omitempty"`
	Value yaml.Node `yaml:"value,omitempty" json:"-"`
}

func (p PatchOperation) MarshalJSON() ([]byte, error) {
	data := map[string]any{"op": p.Op, "path": p.Path}
	if p.From != nil {
		data["from"] = *p.From
	}
	if p.Value.Kind != 0 {
		var value any
		if err := p.Value.Decode(&value); err != nil {
			return nil, err
		}
		data["value"] = value
	}
	return json.Marshal(data)
}

var suiteDirectories = map[string]string{
	"all": "./tests", "dummy": "./tests/dummy", "nvidiagpu": "./tests/nvidiagpu",
	"nvidianetwork": "./tests/nvidianetwork", "mig": "./tests/mig", "mps": "./tests/mps",
	"timeslicing": "./tests/timeslicing", "dra": "./tests/dra",
	"computedomain": "./tests/dra/computedomain", "gpuallocation": "./tests/dra/gpuallocation",
}

var suiteFlags = map[string]string{
	"nvidia-ci.burntime": "int", "nvidia-ci.max-gpu": "int", "single.mig.profile": "int",
	"mixed.mig.pod-delay": "int", "mixed.mig.instances": "csv", "time.slicing.instances": "csv",
	"time.slicing.mon-after-pod": "int", "time.slicing.max-running-slices": "int",
	"time.slicing.limit": "int", "no-color": "bool",
}

var (
	safeReference = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:/@+~-]*$`)
	flagCSV       = regexp.MustCompile(`^-?[0-9]+(\s*,\s*[0-9]+)*$`)
	gpuBranches   = regexp.MustCompile(`^[0-9]+(\.[0-9]+){0,2}(\s*,\s*[0-9]+(\.[0-9]+){0,2})*$`)
)

func defaults() Config {
	return Config{Nodes: Nodes{RolePrefix: "node-role.kubernetes.io", WorkerLabel: "worker", ControlPlaneLabel: "control-plane"}}
}

func Load(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, err
	}
	var tree yaml.Node
	cfg := defaults()
	if err := decode(data, &tree); err != nil || len(tree.Content) != 1 {
		return Config{}, errors.New("invalid test YAML: expected one document")
	}
	if err := yamlTypes(tree.Content[0], reflect.TypeFor[Config]()); err != nil {
		return Config{}, fmt.Errorf("invalid test YAML: %w", err)
	}
	if err := decode(data, &cfg); err != nil {
		// Decoder errors can contain arbitrary input values.
		return Config{}, errors.New("invalid test YAML: check keys, value types and duplicate fields")
	}
	cfg.defaultsForSuites()
	return cfg, cfg.Validate()
}

func decode(data []byte, value any) error {
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(value); err != nil {
		return err
	}
	var extra yaml.Node
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return errors.New("expected one YAML document")
	}
	return nil
}

func (c *Config) defaultsForSuites() {
	if c.Dummy == nil && c.hasSuite("dummy") {
		c.Dummy = &Dummy{}
	}
	if c.Dummy != nil && c.Dummy.ReportSuccess == nil {
		value := true
		c.Dummy.ReportSuccess = &value
	}
	if c.GPU == nil && c.hasSuite("nvidiagpu") {
		c.GPU = &GPU{}
	}
	if c.GPU != nil {
		if c.GPU.Install.Source == "" {
			c.GPU.Install.Source = catalogInstall
		}
		if c.GPU.CleanupAfterTest == nil {
			value := true
			c.GPU.CleanupAfterTest = &value
		}
	}
	if c.NNO == nil && c.hasSuite("nvidianetwork") {
		c.NNO = &NNO{}
	}
	if c.NNO != nil {
		if c.NNO.Install.Source == "" {
			c.NNO.Install.Source = catalogInstall
		}
		if c.NNO.CleanupAfterTest == nil {
			value := true
			c.NNO.CleanupAfterTest = &value
		}
	}
	if c.DRA == nil && (c.hasSuite("dra") || c.hasSuite("gpuallocation") || c.hasSuite("computedomain")) {
		c.DRA = &DRA{}
	}
	if c.DRA != nil && c.DRA.Chart.Source == "" {
		c.DRA.Chart.Source = "https://helm.ngc.nvidia.com/nvidia"
	}
}

func (c Config) hasSuite(suite string) bool {
	return slices.Contains(c.Run.Suites, "all") || slices.Contains(c.Run.Suites, suite)
}

func (c Config) Validate() error {
	if c.Version != Version {
		return fmt.Errorf("unsupported test config version %d (expected %d)", c.Version, Version)
	}
	if len(c.Run.Suites) == 0 || (len(c.Run.Suites) > 1 && slices.Contains(c.Run.Suites, "all")) {
		return errors.New("run.suites must select at least one suite, or all by itself")
	}
	seen := make(map[string]bool)
	for _, suite := range c.Run.Suites {
		if suiteDirectories[suite] == "" || seen[suite] {
			return fmt.Errorf("unknown or repeated suite %q", suite)
		}
		seen[suite] = true
	}
	if _, err := types.ParseLabelFilter(c.Run.LabelFilter); err != nil {
		return errors.New("invalid run.labelFilter")
	}
	for name, value := range c.Run.SuiteFlags {
		if !validFlag(name, value) {
			return fmt.Errorf("unknown suite flag or invalid value type: %q", name)
		}
	}
	if c.Logging.Verbosity < 0 {
		return errors.New("logging.verbosity must be nonnegative")
	}
	if c.GPU != nil {
		if err := validateInstall("gpu", c.GPU.Install.Source, c.GPU.Install.BundleImage); err != nil {
			return err
		}
		branches := c.GPU.Driver.Branches
		if branches != "" && !strings.EqualFold(branches, "all") && !gpuBranches.MatchString(branches) {
			return errors.New("invalid gpu.driver.branches")
		}
		if err := c.GPU.ClusterPolicyPatch.valid(); err != nil {
			return err
		}
	}
	if c.NNO != nil {
		return c.NNO.validate()
	}
	return nil
}

func validFlag(name string, value any) bool {
	switch suiteFlags[name] {
	case "int":
		_, ok := value.(int)
		return ok
	case "csv":
		s, ok := value.(string)
		return ok && flagCSV.MatchString(s)
	case "bool":
		_, ok := value.(bool)
		return ok
	}
	return false
}

func validateInstall(suite string, source InstallSource, bundle string) error {
	if source != catalogInstall && source != bundleInstall {
		return fmt.Errorf("%s.install.source must be catalog or bundle", suite)
	}
	if source == catalogInstall && bundle != "" {
		return fmt.Errorf("%s.install.bundleImage requires bundle install", suite)
	}
	return nil
}

func (n NNO) validate() error {
	if err := validateInstall("nno", n.Install.Source, n.Install.BundleImage); err != nil {
		return err
	}
	if n.Profile != "" && n.Profile != "nno-e2e-env" {
		return errors.New("unknown nno.profile")
	}
	if n.Install.SubscriptionChannel == "latest-ga" {
		return errors.New("resolve the NNO latest-ga channel before launching a file-mode stage")
	}
	if n.OFED.PullSpec != "" && (!n.OFED.UsePrecompiled || n.OFED.Version != "" || n.OFED.Repository != "") {
		return errors.New("nno.ofed.pullSpec requires precompiled mode and cannot be combined with version or repository")
	}
	if n.PreparePrecompiledOnly && (!n.OFED.UsePrecompiled || !n.ReuseNNO || n.CleanupDriversOnly ||
		n.OFED.PullSpec != "" || n.OFED.Version != "" || n.OFED.Repository != "") {
		return errors.New("NNO preparation requires reuse and precompiled mode without a driver override")
	}
	return nil
}

// ParseClusterPolicyPatch loads the JSON Patch used by Prow GPU jobs.
func ParseClusterPolicyPatch(raw string) (Patch, error) {
	if !strings.HasPrefix(strings.TrimSpace(raw), "[") || !json.Valid([]byte(raw)) {
		return nil, errors.New("GPU ClusterPolicy patch must be a JSON array")
	}
	var patch Patch
	if err := decode([]byte(raw), &patch); err != nil {
		return nil, errors.New("invalid GPU ClusterPolicy patch")
	}
	return patch, patch.valid()
}

func (p Patch) valid() error {
	for i, op := range p {
		if op.Path != "" && !strings.HasPrefix(op.Path, "/") {
			return fmt.Errorf("gpu.clusterPolicyPatch[%d] has an invalid path", i)
		}
		switch op.Op {
		case "add", "replace", "test":
			if op.Value.Kind == 0 {
				return fmt.Errorf("gpu.clusterPolicyPatch[%d] requires value", i)
			}
		case "move", "copy":
			if op.From == nil || (*op.From != "" && !strings.HasPrefix(*op.From, "/")) {
				return fmt.Errorf("gpu.clusterPolicyPatch[%d] requires a valid from pointer", i)
			}
		case "remove":
		default:
			return fmt.Errorf("gpu.clusterPolicyPatch[%d] has an invalid operation", i)
		}
	}
	return nil
}
