package testconfig

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func configFile(t *testing.T, yaml string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(yaml), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestStrictLoading(t *testing.T) {
	for name, yaml := range map[string]string{
		"wrong version":   "version: 2\nrun: {suites: [nvidiagpu]}",
		"missing version": "run: {suites: [nvidiagpu]}",
		"unknown field":   "version: 1\nrun: {suites: [nvidiagpu]}\ngpu: {driver: {branches: all, surprise: true}}",
		"duplicate field": "version: 1\nrun:\n  suites: [nvidiagpu]\n  trace: true\n  trace: false",
		"coerced string":  "version: 1\nrun: {suites: [nvidiagpu]}\ngpu: {install: {subscriptionChannel: 26}}",
		"coerced boolean": "version: 1\nrun: {suites: [nvidiagpu], trace: yes}",
		"unknown suite":   "version: 1\nrun: {suites: [nvidiagpu, other]}",
		"malformed label": "version: 1\nrun: {suites: [nvidiagpu], labelFilter: 'gpu &&'}",
		"two documents":   "version: 1\nrun: {suites: [nvidiagpu]}\n---\nversion: 1",
		"unknown flag":    "version: 1\nrun: {suites: [nvidiagpu], suiteFlags: {bad: 20}}",
		"wrong flag type": "version: 1\nrun: {suites: [nvidiagpu], suiteFlags: {nvidia-ci.burntime: '60'}}",
		"invalid stage":   "version: 1\nrun: {suites: [nvidianetwork]}\nnno: {ofed: {pullSpec: example/image:tag}}",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Load(configFile(t, yaml)); err == nil {
				t.Fatal("expected the loader to reject this file")
			}
		})
	}
}

func TestDefaultsAndExplicitFlagPresence(t *testing.T) {
	defaults, err := Load(configFile(t, "version: 1\nrun: {suites: [nvidiagpu]}"))
	if err != nil {
		t.Fatal(err)
	}
	if !*defaults.GPU.CleanupAfterTest || defaults.GPU.Install.Source != catalogInstall ||
		defaults.Reports.DumpOnFailure || defaults.Nodes.WorkerLabel != "worker" {
		t.Fatalf("unexpected defaults: %+v", defaults)
	}
	if slices.Contains(defaults.Arguments(), "--nvidia-ci.burntime=60") {
		t.Fatal("a suite default must not become an explicit flag")
	}
	cfg, err := Load(configFile(t, `version: 1
run:
  suites: [nvidiagpu]
  labelFilter: "gpu || single-mig"
  suiteFlags: {nvidia-ci.burntime: 60}
gpu:
  cleanupAfterTest: false
  clusterPolicyPatch:
  - {op: add, path: /spec/driver/rdma, value: {enabled: false}}
`))
	if err != nil {
		t.Fatal(err)
	}
	env, err := cfg.Environment([]string{"NVIDIAGPU_CLEANUP=true", "NVIDIAGPU_SUBSCRIPTION_CHANNEL=v999", "KUBECONFIG=/cluster"})
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"NVIDIAGPU_CLEANUP=false", "NVIDIAGPU_SUBSCRIPTION_CHANNEL=", "KUBECONFIG=/cluster"} {
		if !slices.Contains(env, expected) {
			t.Errorf("missing %s", expected)
		}
	}
	if slices.Contains(env, "NVIDIAGPU_CLEANUP=true") || slices.Contains(env, "NVIDIAGPU_SUBSCRIPTION_CHANNEL=v999") {
		t.Fatal("inherited settings overrode file mode")
	}
	args := cfg.Arguments()
	if !slices.Contains(args, "--label-filter=gpu || single-mig") || !slices.Contains(args, "--nvidia-ci.burntime=60") {
		t.Fatalf("expected literal and explicit args, got %v", args)
	}
}

func TestLegacySnapshotAndReplay(t *testing.T) {
	env := map[string]string{
		"TEST_FEATURES": "nvidiagpu", "TEST_TRACE": "true", "NVIDIAGPU_CLEANUP": "false",
		"NVIDIAGPU_USE_PRECOMPILED_DRIVER":   "true",
		"NVIDIAGPU_GPU_CLUSTER_POLICY_PATCH": `[{"op":"add","path":"/spec/driver/rdma","value":{"enabled":false}}]`,
		"KUBECONFIG":                         "protected", "SECRET": "protected",
	}
	cfg, err := FromLegacy(func(key string) (string, bool) {
		value, ok := env[key]
		return value, ok
	}, []string{"--", "--nvidia-ci.burntime=60"})
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.CheckPublication(true); err != nil {
		t.Fatal(err)
	}
	dir, err := NewArtifactDir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const name = "01-gpu-operator-e2e.yaml"
	if err := Begin(dir, name, cfg); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(filepath.Join(dir, "launch.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(before), "protected") {
		t.Fatal("non-config environment made it to the artifact")
	}
	t.Setenv(ObservationEnv, dir)
	digest := strings.Repeat("a", 64)
	for label, observation := range map[string]Observation{
		"ocp": {OpenShiftPayload: "quay.io/ocp/release@sha256:" + digest},
		"gpu-install": {GPUCSV: "gpu-operator-certified.v26.7.3", GPUChannel: "v26.7",
			GPUCatalogImage: "registry.redhat.io/redhat/certified-operator-index@sha256:" + digest},
		"gpu-kernel": {GPUKernel: "5.14.0-687.el9.x86_64"},
		"gpu-driver": {GPUBranches: []string{"595.91.07", "580.178.04"}},
	} {
		if err := Record(label, observation); err != nil {
			t.Fatal(err)
		}
	}
	if err := Finish(dir, 1); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(filepath.Join(dir, "launch.yaml"))
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatal("the launch snapshot changed")
	}
	replay, err := Load(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	if replay.GPU.Driver.Branches != "595.91.07,580.178.04" || replay.GPU.Install.SubscriptionChannel != "v26.7" {
		t.Fatalf("selection did not reach the runnable replay: %+v", replay.GPU)
	}
	statusData, err := os.ReadFile(filepath.Join(dir, "status.json"))
	if err != nil {
		t.Fatal(err)
	}
	var status outcome
	if err := json.Unmarshal(statusData, &status); err != nil {
		t.Fatal(err)
	}
	if status.Result != "failed" || status.Replay != StatusPinned {
		t.Fatalf("result and replayability should be independent: %+v", status)
	}
}

func TestPublicProfileReference(t *testing.T) {
	dir := t.TempDir()
	const profile = "NVIDIANETWORK_RDMA_CLIENT_HOSTNAME=private-client\nNVIDIANETWORK_RDMA_SERVER_HOSTNAME='private-server'\nNVIDIANETWORK_IGNORED=opaque\n"
	if err := os.WriteFile(filepath.Join(dir, "nno-e2e-env"), []byte(profile), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(configFile(t, `version: 1
run: {suites: [nvidianetwork], labelFilter: rdma-shared-dev}
nno: {profile: nno-e2e-env}
`))
	if err != nil || cfg.LoadProfile(dir) != nil || cfg.CheckStageInputs() != nil {
		t.Fatalf("failed to load required profile settings: %v", err)
	}
	masked, err := cfg.WithoutProfileValues(true, dir)
	if err != nil || masked.NNO.Profile == "" || masked.NNO.RDMA.Client != "" || masked.NNO.RDMA.Server != "" {
		t.Fatalf("invalid published profile: %+v, %v", masked, err)
	}
	if cfg.NNO.RDMA.Client != "private-client" {
		t.Fatal("publication modified the launch settings")
	}
}
