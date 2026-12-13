package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rh-ecosystem-edge/nvidia-ci/internal/testconfig"
)

func TestDownloadedYAMLLaunchesTheSameStage(t *testing.T) {
	temp := t.TempDir()
	bin := filepath.Join(temp, "bin")
	if err := os.Mkdir(bin, 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	artifacts := filepath.Join(temp, "artifacts")
	t.Setenv("ARTIFACT_DIR", artifacts)
	t.Setenv("OPENSHIFT_CI", "true")
	t.Setenv("TEST_FEATURES", "dra")
	t.Setenv("TEST_LABELS", "dra-imex")
	t.Setenv("DRA_CHART_VERSION", "25.12.0-dev-chart")
	t.Setenv("DRA_CHART_SOURCE", "oci://registry.example/test/chart")
	t.Setenv("SECRET_ENV", "not-in-artifact")

	var captureLog, output bytes.Buffer
	if _, err := command([]string{"capture"}, &output, &captureLog); err != nil {
		t.Fatal(err)
	}
	dir := strings.TrimSpace(output.String())
	if err := testconfig.Finish(dir, 0); err != nil {
		t.Fatal(err)
	}
	downloaded := filepath.Join(dir, "02-dra-imex.yaml")
	data, err := os.ReadFile(downloaded)
	if err != nil || strings.Contains(string(data), "not-in-artifact") {
		t.Fatalf("invalid replay file, %v", err)
	}
	t.Setenv("TEST_CONFIG", downloaded)
	t.Setenv("TEST_FEATURES", "nvidiagpu")
	t.Setenv("TEST_LABELS", "ambient")
	t.Setenv("DRA_CHART_VERSION", "different")
	stub := "#!/bin/sh\nprintf '%s\\n' \"$DRA_CHART_VERSION\" \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "ginkgo"), []byte(stub), 0755); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code, err := command([]string{"run"}, &stdout, &stderr)
	if err != nil || code != 0 {
		t.Fatalf("replay failed (%d): %v", code, err)
	}
	want := "25.12.0-dev-chart\n-timeout=24h\n--keep-going\n--require-suite\n-r\n--label-filter=dra-imex\n./tests/dra\n"
	if stdout.String() != want {
		t.Fatalf("want %q, got %q", want, stdout.String())
	}
	files, err := filepath.Glob(filepath.Join(artifacts, "test-configs", "*", "launch.yaml"))
	if err != nil || len(files) != 2 {
		t.Fatalf("each invocation needs its own snapshot: %v, %v", files, err)
	}
}

func TestMakeRejectsARGSBeforeExpansion(t *testing.T) {
	cmd := exec.Command("make", "-n", "run-tests", "TEST_CONFIG=example.yaml", "ARGS=$(error ARGS was expanded)")
	cmd.Dir = "../.."
	output, err := cmd.CombinedOutput()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || !strings.Contains(string(output), "ARGS is incompatible") ||
		strings.Contains(string(output), "ARGS was expanded") {
		t.Fatalf("expected early ARGS rejection: %s (%v)", output, err)
	}
}

func TestCheckedInConfigsLoad(t *testing.T) {
	count := 0
	if err := filepath.WalkDir("../../configs", func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() || filepath.Ext(path) != ".yaml" {
			return err
		}
		cfg, err := testconfig.Load(path)
		if err != nil {
			t.Errorf("%s: %v", path, err)
		} else if err := cfg.CheckPublication(true); err != nil {
			t.Errorf("%s: %v", path, err)
		}
		count++
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if count == 0 {
		t.Fatal("no config examples were found")
	}
}

func TestMaterializeOnlyDeclaredHandoff(t *testing.T) {
	path := filepath.Join(t.TempDir(), "stage.yaml")
	var log bytes.Buffer
	args := []string{"--input", "../../configs/dra/imex.yaml", "--output", path, "--dra-chart-version"}
	if err := materialize(append(args, ""), &log); err == nil {
		t.Fatal("missing required chart handoff was accepted")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("a bad handoff must not leave a runnable file: %v", err)
	}
	if err := materialize(append(args, "25.12.0-dev-chart"), &log); err != nil {
		t.Fatal(err)
	}
	cfg, err := testconfig.Load(path)
	if err != nil || cfg.DRA.Chart.Version != "25.12.0-dev-chart" || cfg.Run.LabelFilter != "dra-imex" {
		t.Fatalf("unexpected materialized config: %+v (%v)", cfg, err)
	}
}

func TestMaterializeGPUOverrides(t *testing.T) {
	const baseFile = "../../configs/nno/gpu-rdma-install.yaml"
	const gpuCatalog = "registry.redhat.io/redhat/certified-operator-index:v4.22"
	const nfdCatalog = "registry.redhat.io/redhat/redhat-operator-index:v4.22"
	before, err := os.ReadFile(baseFile)
	if err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(t.TempDir(), "stage.yaml")
	var log bytes.Buffer
	args := []string{"--input", baseFile, "--output", output,
		"--gpu-fallback-catalog", gpuCatalog, "--nfd-fallback-catalog", nfdCatalog,
		"--gpu-cluster-policy-patch"}
	if err := materialize(append(args, `{"op":"add"}`), &log); err == nil {
		t.Fatal("accepted a patch that is not a JSON array")
	}
	patch := `[{"op":"add","path":"/spec/driver/version","value":"615.71.10"}]`
	if err := materialize(append(args, patch), &log); err != nil {
		t.Fatal(err)
	}
	cfg, err := testconfig.Load(output)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.GPU.Install.FallbackCatalogImage != gpuCatalog || cfg.NFD == nil || cfg.NFD.FallbackCatalogImage != nfdCatalog {
		t.Fatal("materialized config is missing one or both fallback catalogs")
	}
	if got := cfg.GPU.ClusterPolicyPatch; len(got) != 1 || got[0].Path != "/spec/driver/version" {
		t.Fatalf("job patch must replace the original operations: %+v", got)
	}
	after, err := os.ReadFile(baseFile)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("base config changed: %v", err)
	}
}
