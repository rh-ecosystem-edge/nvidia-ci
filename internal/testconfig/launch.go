package testconfig

import (
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

func (c Config) Arguments() []string {
	args := []string{"-timeout=24h", "--keep-going", "--require-suite", "-r"}
	if c.Run.Verbose {
		args = append(args, "-vv")
	}
	if c.Run.Trace {
		args = append(args, "--trace")
	}
	if c.Run.LabelFilter != "" {
		args = append(args, "--label-filter="+c.Run.LabelFilter)
	}
	if c.Run.Seed != nil {
		args = append(args, "--seed="+strconv.FormatInt(*c.Run.Seed, 10))
	}
	for _, suite := range c.Run.Suites {
		args = append(args, suiteDirectories[suite])
	}
	if len(c.Run.SuiteFlags) > 0 {
		args = append(args, "--")
		names := make([]string, 0, len(c.Run.SuiteFlags))
		for name := range c.Run.SuiteFlags {
			names = append(names, name)
		}
		slices.Sort(names)
		for _, name := range names {
			args = append(args, fmt.Sprintf("--%s=%v", name, c.Run.SuiteFlags[name]))
		}
	}
	return args
}

// ArtifactFilename identifies stages in workflows which already run several
// suites in one Prow job. The directory still distinguishes separate attempts.
func (c Config) ArtifactFilename(path, job, step string, signed bool) string {
	switch step {
	case "network-operator-e2e-signed-deploy":
		return "01-nno-signed-deploy.yaml"
	case "network-operator-e2e-signed-gpudirect":
		return "03-nno-signed-gpudirect.yaml"
	}
	if len(c.Run.Suites) == 1 {
		switch c.Run.Suites[0] {
		case "nvidiagpu":
			switch {
			case signed || filepath.Base(path) == "gpu-dma-buf-install.yaml":
				return "02-gpu-dma-buf-install.yaml"
			case strings.Contains(job, "-4.21-dra-") || filepath.Base(path) == "gpu-setup.yaml":
				return "01-gpu-setup.yaml"
			case c.Run.LabelFilter == "nvidia-ci,gpu":
				return "02-gpu-rdma-install.yaml"
			default:
				return "01-gpu-operator-e2e.yaml"
			}
		case "dra":
			switch c.Run.LabelFilter {
			case "dra-imex":
				return "02-dra-imex.yaml"
			case "dra-gpu":
				return "03-dra-gpu.yaml"
			}
		case "nvidianetwork":
			switch {
			case filepath.Base(path) == "signed-deploy.yaml":
				return "01-nno-signed-deploy.yaml"
			case filepath.Base(path) == "signed-gpudirect.yaml":
				return "03-nno-signed-gpudirect.yaml"
			case c.NNO.PreparePrecompiledOnly:
				return "04-nno-prepare-precompiled.yaml"
			case c.NNO.CleanupDriversOnly:
				return "05-nno-cleanup-drivers.yaml"
			case c.NNO.OFED.UsePrecompiled && !c.NNO.RDMA.GPUDirect && step == "network-operator-e2e-precompiled":
				return "06-nno-precompiled-shared-device.yaml"
			case c.NNO.RDMA.GPUDirect:
				return "03-nno-gpudirect.yaml"
			case c.Run.LabelFilter == "deploy":
				return "01-nno-shared-device-deploy.yaml"
			}
		}
	}
	return "01-test.yaml"
}
