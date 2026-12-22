package nvidianetwork

import (
	"os"
	"path/filepath"

	networkv1alpha1 "github.com/Mellanox/network-operator/api/v1alpha1"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/mustgather"
)

func gatherNNOPolicy(policy *networkv1alpha1.NicClusterPolicy) error {
	artifacts := os.Getenv("ARTIFACT_DIR")
	if artifacts == "" || !mustgather.Enabled() {
		return nil
	}

	return mustgather.WritePublicNicClusterPolicy(filepath.Join(artifacts, "nno-operator-tests-must-gather"), policy)
}
