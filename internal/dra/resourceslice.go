package dra

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/golang/glog"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/gpuparams"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/clients"
	resourcev1 "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
)

// GPUResourceSliceUUIDsMatch waits until the gpu.nvidia.com ResourceSlice for the given
// node reports exactly the given set of GPU UUIDs. ResourceSlice publication lags
// DaemonSet readiness (NVML discovery + building attributes + the Create call all take
// non-zero time after the kubelet-plugin pod flips Ready), so this polls rather than
// doing a one-shot comparison.
func GPUResourceSliceUUIDsMatch(apiClient *clients.Settings, nodeName string, expectedUUIDs map[string]bool,
	pollInterval, timeout time.Duration) error {
	var lastErr error

	pollErr := wait.PollUntilContextTimeout(context.TODO(), pollInterval, timeout, true,
		func(ctx context.Context) (bool, error) {
			reported, err := gpuResourceSliceUUIDs(ctx, apiClient, nodeName)
			if err != nil {
				glog.V(gpuparams.GpuLogLevel).Infof("ResourceSlice not ready yet on node '%s': %v", nodeName, err)
				lastErr = err

				return false, nil
			}

			if !maps.Equal(reported, expectedUUIDs) {
				lastErr = fmt.Errorf("ResourceSlice UUIDs %v do not match expected UUIDs %v on node '%s'",
					slices.Sorted(maps.Keys(reported)), slices.Sorted(maps.Keys(expectedUUIDs)), nodeName)

				return false, nil
			}

			return true, nil
		})
	if pollErr != nil {
		return fmt.Errorf("ResourceSlice inventory for node '%s' never matched expected UUIDs: %w", nodeName, lastErr)
	}

	return nil
}

// gpuResourceSliceUUIDs lists ResourceSlices published by the gpu.nvidia.com driver for
// the given node and returns the set of UUIDs published in each Device's "uuid"
// attribute.
func gpuResourceSliceUUIDs(ctx context.Context, apiClient *clients.Settings, nodeName string) (map[string]bool, error) {
	fieldSelector := fmt.Sprintf("%s=%s,%s=%s",
		resourcev1.ResourceSliceSelectorNodeName, nodeName,
		resourcev1.ResourceSliceSelectorDriver, GPUDriverName)

	slicesList, err := apiClient.K8sClient.ResourceV1().ResourceSlices().List(ctx, metav1.ListOptions{
		FieldSelector: fieldSelector,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to list ResourceSlices for node '%s': %w", nodeName, err)
	}

	if len(slicesList.Items) == 0 {
		return nil, fmt.Errorf("no ResourceSlice found for driver '%s' on node '%s'", GPUDriverName, nodeName)
	}

	type poolSlices struct {
		generation int64
		count      int64
		slices     []resourcev1.ResourceSlice
	}

	currentPools := make(map[string]poolSlices)
	for _, slice := range slicesList.Items {
		poolName := slice.Spec.Pool.Name
		pool, ok := currentPools[poolName]
		generation := slice.Spec.Pool.Generation
		if !ok || generation > pool.generation {
			currentPools[poolName] = poolSlices{
				generation: generation,
				count:      slice.Spec.Pool.ResourceSliceCount,
				slices:     []resourcev1.ResourceSlice{slice},
			}
			continue
		}
		if generation == pool.generation {
			pool.slices = append(pool.slices, slice)
			currentPools[poolName] = pool
		}
	}

	uuids := make(map[string]bool)
	for poolName, pool := range currentPools {
		if int64(len(pool.slices)) != pool.count {
			return nil, fmt.Errorf("ResourceSlice pool '%s' generation %d is incomplete: found %d of %d slices",
				poolName, pool.generation, len(pool.slices), pool.count)
		}

		for _, slice := range pool.slices {
			for _, device := range slice.Spec.Devices {
				// Skip admin-access devices introduced by upstream
				// kubernetes-sigs/dra-driver-nvidia-gpu#1673. These advertise a
				// "type" attribute set to "admin" and intentionally carry no "uuid"
				// attribute, so they must be excluded from the UUID inventory check.
				if typeAttr, ok := device.Attributes[resourcev1.QualifiedName(TypeAttributeName)]; ok &&
					typeAttr.StringValue != nil && *typeAttr.StringValue == AdminDeviceType {
					continue
				}

				attr, ok := device.Attributes[resourcev1.QualifiedName(UUIDAttributeName)]
				if !ok || attr.StringValue == nil {
					return nil, fmt.Errorf("device '%s' in ResourceSlice '%s' has no '%s' string attribute",
						device.Name, slice.Name, UUIDAttributeName)
				}

				uuids[*attr.StringValue] = true
			}
		}
	}

	return uuids, nil
}
