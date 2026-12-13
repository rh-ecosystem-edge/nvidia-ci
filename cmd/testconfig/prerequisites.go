package main

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/rh-ecosystem-edge/nvidia-ci/internal/testconfig"
)

func checkSecureBoot(cfg testconfig.Config) error {
	if cfg.Replay == nil || !cfg.Replay.RequireSecureBoot {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()

	var workers []string
	if cfg.NNO != nil && cfg.NNO.RDMA.Client != "" && cfg.NNO.RDMA.Server != "" {
		workers = []string{"node/" + cfg.NNO.RDMA.Client, "node/" + cfg.NNO.RDMA.Server}
	} else {
		label := cfg.Nodes.RolePrefix + "/" + cfg.Nodes.WorkerLabel
		output, err := exec.CommandContext(ctx, "oc", "get", "nodes", "-l", label, "-o", "name").Output()
		if err != nil {
			return errors.New("cannot list workers for the Secure Boot prerequisite check")
		}
		workers = strings.Fields(string(output))
	}
	if len(workers) == 0 {
		return errors.New("no workers found for the Secure Boot prerequisite check")
	}
	for i, worker := range workers {
		if !strings.HasPrefix(worker, "node/") || strings.ContainsAny(worker, " \t\n") {
			return errors.New("invalid worker reference for the Secure Boot prerequisite check")
		}
		output, err := exec.CommandContext(ctx, "oc", "debug", worker, "--", "chroot", "/host", "mokutil", "--sb-state").CombinedOutput()
		if err != nil || !strings.Contains(strings.ToLower(string(output)), "secureboot enabled") {
			return fmt.Errorf("could not verify Secure Boot on replay worker %d", i+1)
		}
	}
	return nil
}
