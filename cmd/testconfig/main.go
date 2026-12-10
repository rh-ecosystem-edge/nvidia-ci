package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/rh-ecosystem-edge/nvidia-ci/internal/testconfig"
)

const enabled = "true"

func main() {
	code, err := command(os.Args[1:], os.Stdout, os.Stderr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "test config:", err)
		if code == 0 {
			code = 1
		}
	}
	os.Exit(code)
}

func command(args []string, stdout, stderr io.Writer) (int, error) {
	if len(args) == 0 {
		return 1, errors.New("expected run, capture, finish, or materialize")
	}
	switch args[0] {
	case "run":
		return run(os.Getenv("TEST_CONFIG"), stdout, stderr)
	case "materialize":
		return 0, materialize(args[1:], stderr)
	case "capture":
		return 0, capture(args[1:], stdout, stderr)
	case "finish":
		if len(args) != 3 {
			return 1, errors.New("finish needs an invocation directory and exit code")
		}
		code, err := strconv.Atoi(args[2])
		if err != nil {
			return 1, err
		}
		return 0, testconfig.Finish(args[1], code)
	default:
		return 1, errors.New("expected run, capture, finish, or materialize")
	}
}

func reportRoot() string {
	for _, name := range []string{"ARTIFACT_DIR", "REPORTS_DUMP_DIR"} {
		if value := os.Getenv(name); value != "" {
			return value
		}
	}
	return testconfig.DefaultReportsDir
}

func announce(stderr io.Writer, dir, name string) {
	_, _ = fmt.Fprintf(stderr, "Replay YAML: %s\n", filepath.Join(dir, name))
	_, _ = fmt.Fprintf(stderr, "Replay with: make run-tests TEST_CONFIG=%q\n", filepath.Join(dir, name))
}

func capture(args []string, stdout, stderr io.Writer) error {
	dir, err := testconfig.NewArtifactDir(reportRoot())
	if err != nil {
		return err
	}
	cfg, err := testconfig.FromLegacy(os.LookupEnv, args)
	if err == nil {
		cfg, err = cfg.WithoutProfileValues(os.Getenv("OPENSHIFT_CI") == enabled, testconfig.ProfileDirectory())
	}
	if err == nil {
		err = cfg.CheckPublication(os.Getenv("OPENSHIFT_CI") == enabled)
	}
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "Replay YAML unavailable:", err)
		if err := testconfig.MarkUnavailable(dir, "legacy input could not be represented safely"); err != nil {
			return err
		}
	} else {
		job, step := os.Getenv("JOB_NAME"), os.Getenv("NNO_STEP_NAME")
		signedGPU := os.Getenv("NVIDIA_CI_LEGACY_SIGNED_GPU") == enabled
		if signedGPU || strings.Contains(step, "-signed-") || step == "network-operator-e2e-precompiled" ||
			(cfg.GPU != nil && cfg.GPU.Driver.UsePrecompiled && strings.HasSuffix(job, "-signed")) {
			cfg.Replay = &testconfig.Replay{RequireSecureBoot: true}
		}
		name := cfg.ArtifactFilename("", job, step, signedGPU)
		if err := testconfig.Begin(dir, name, cfg); err != nil {
			return err
		}
		announce(stderr, dir, name)
	}
	_, err = fmt.Fprintln(stdout, dir)
	return err
}

func run(path string, stdout, stderr io.Writer) (int, error) {
	cfg, err := testconfig.Load(path)
	if err != nil {
		return 1, err
	}
	profileDir := testconfig.ProfileDirectory()
	if err := cfg.LoadProfile(profileDir); err != nil {
		return 1, err
	}
	if err := cfg.CheckStageInputs(); err != nil {
		return 1, err
	}
	public := os.Getenv("OPENSHIFT_CI") == enabled
	published, err := cfg.WithoutProfileValues(public, profileDir)
	if err != nil {
		return 1, err
	}
	if err := published.CheckPublication(public); err != nil {
		return 1, err
	}
	env, err := cfg.Environment(os.Environ())
	if err != nil {
		return 1, err
	}
	dir, err := testconfig.NewArtifactDir(reportRoot())
	if err != nil {
		return 1, err
	}
	name := cfg.ArtifactFilename(path, os.Getenv("JOB_NAME"), os.Getenv("NNO_STEP_NAME"), false)
	if err := testconfig.Begin(dir, name, published); err != nil {
		return 1, err
	}
	announce(stderr, dir, name)
	if err := checkSecureBoot(cfg); err != nil {
		return 1, errors.Join(err, testconfig.Finish(dir, 1))
	}
	cwd, err := os.Getwd()
	if err != nil {
		return 1, err
	}
	if os.Getenv("SHARED_DIR") == "" && cfg.NNO != nil && cfg.NNO.PreparePrecompiledOnly {
		scratch, err := os.MkdirTemp("", "nvidia-ci-handoff-")
		if err != nil {
			return 1, err
		}
		defer func() { _ = os.RemoveAll(scratch) }()
		env = append(env, "SHARED_DIR="+scratch)
	}
	ginkgo := exec.Command("ginkgo", cfg.Arguments()...)
	ginkgo.Env = append(env, testconfig.ObservationEnv+"="+dir,
		"REPORTS_DUMP_DIR="+reportRoot(), "PATH_TO_MUST_GATHER_SCRIPT="+filepath.Join(cwd, "scripts/gpu-operator-tests-must-gather.sh"))
	ginkgo.Stdin, ginkgo.Stdout, ginkgo.Stderr = os.Stdin, stdout, stderr
	err = ginkgo.Run()
	exit := 0
	if err != nil {
		exit = 1
		var exitError *exec.ExitError
		if errors.As(err, &exitError) && exitError.ExitCode() > 0 {
			exit = exitError.ExitCode()
		}
	}
	finalErr := testconfig.Finish(dir, exit)
	return exit, errors.Join(err, finalErr)
}
