package nvidianetwork

import (
	"os"
	"path/filepath"

	networkv1alpha1 "github.com/Mellanox/network-operator/api/v1alpha1"
	"sigs.k8s.io/yaml"
)

func gatherNNOPolicy(policy *networkv1alpha1.NicClusterPolicy) error {
	artifacts := os.Getenv("ARTIFACT_DIR")
	if artifacts == "" || os.Getenv("OPENSHIFT_CI") != "true" {
		return nil
	}

	// Keep the OFED fields needed to identify the configured driver.
	spec := map[string]any{}
	if driver := policy.Spec.OFEDDriver; driver != nil {
		spec["ofedDriver"] = map[string]any{
			"repository":       driver.Repository,
			"image":            driver.Image,
			"version":          driver.Version,
			"forcePrecompiled": driver.ForcePrecompiled,
		}
	}
	data, err := yaml.Marshal(map[string]any{
		"apiVersion": networkv1alpha1.GroupVersion.String(),
		"kind":       "NicClusterPolicy",
		"metadata":   map[string]string{"name": policy.Name},
		"spec":       spec,
		"status":     map[string]any{"state": policy.Status.State},
	})
	if err != nil {
		return err
	}

	directory := filepath.Join(artifacts, "nno-operator-tests-must-gather")
	if err := os.MkdirAll(directory, 0755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(directory, "nic-cluster-policy.yaml"), data, 0644)
}
