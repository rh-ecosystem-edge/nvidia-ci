package main

import (
	"errors"
	"flag"
	"io"
	"os"

	"github.com/rh-ecosystem-edge/nvidia-ci/internal/testconfig"
	"go.yaml.in/yaml/v3"
)

func materialize(args []string, stderr io.Writer) error {
	flags := flag.NewFlagSet("materialize", flag.ContinueOnError)
	flags.SetOutput(stderr)
	in := flags.String("input", "", "checked-in stage YAML")
	out := flags.String("output", "", "stage-local output YAML")
	channel := flags.String("nno-channel", "", "resolved NNO subscription channel")
	catalog := flags.String("nno-fallback-catalog", "", "fallback NNO catalog image")
	ofed := flags.String("ofed-pull-spec", "", "selected precompiled OFED image")
	chart := flags.String("dra-chart-version", "", "selected DRA chart version")
	gpuCatalog := flags.String("gpu-fallback-catalog", "", "fallback GPU Operator catalog image")
	nfdCatalog := flags.String("nfd-fallback-catalog", "", "fallback NFD catalog image")
	gpuPatch := flags.String("gpu-cluster-policy-patch", "", "replacement GPU ClusterPolicy patch as a JSON array")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *in == "" || *out == "" || flags.NArg() != 0 {
		return errors.New("materialize requires --input and --output")
	}
	cfg, err := testconfig.Load(*in)
	if err != nil {
		return err
	}
	requested := make(map[string]bool)
	flags.Visit(func(option *flag.Flag) { requested[option.Name] = true })
	if requested["gpu-fallback-catalog"] {
		if cfg.GPU == nil || !testconfig.RuntimeValue(*gpuCatalog) {
			return errors.New("GPU fallback catalog requires a GPU config and an image reference")
		}
		cfg.GPU.Install.FallbackCatalogImage = *gpuCatalog
	}
	if requested["nfd-fallback-catalog"] {
		if !testconfig.RuntimeValue(*nfdCatalog) {
			return errors.New("NFD fallback catalog requires an image reference")
		}
		cfg.NFD = &testconfig.NFD{FallbackCatalogImage: *nfdCatalog}
	}
	if requested["gpu-cluster-policy-patch"] {
		if cfg.GPU == nil {
			return errors.New("GPU ClusterPolicy patch requires a GPU config")
		}
		patch, err := testconfig.ParseClusterPolicyPatch(*gpuPatch)
		if err != nil {
			return err
		}
		cfg.GPU.ClusterPolicyPatch = patch
	}
	if requested["nno-channel"] || requested["nno-fallback-catalog"] || requested["ofed-pull-spec"] {
		if cfg.NNO == nil {
			return errors.New("NNO overrides require an NNO stage config")
		}
		for _, input := range []struct {
			name   string
			value  string
			target *string
		}{
			{"nno-channel", *channel, &cfg.NNO.Install.SubscriptionChannel},
			{"nno-fallback-catalog", *catalog, &cfg.NNO.Install.FallbackCatalogImage},
			{"ofed-pull-spec", *ofed, &cfg.NNO.OFED.PullSpec},
		} {
			if requested[input.name] {
				if !testconfig.RuntimeValue(input.value) {
					return errors.New("missing or invalid " + input.name)
				}
				*input.target = input.value
			}
		}
	}
	if requested["dra-chart-version"] {
		if cfg.DRA == nil || !testconfig.RuntimeValue(*chart) {
			return errors.New("DRA override requires a DRA config and a concrete chart version")
		}
		cfg.DRA.Chart.Version = *chart
	}
	if err := cfg.Validate(); err != nil {
		return err
	}
	data, err := yaml.Marshal(cfg)
	if err != nil {
		return err
	}
	file, err := os.OpenFile(*out, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = file.Write(data)
	closeErr := file.Close()
	if err != nil || closeErr != nil {
		_ = os.Remove(*out)
	}
	return errors.Join(err, closeErr)
}
