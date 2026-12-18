package vm

import (
	"context"
	"time"

	"github.com/golang/glog"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/clients"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	apiwait "k8s.io/apimachinery/pkg/util/wait"
)

// WaitUntilVMIRunning polls the VMI until it reaches Running phase with
// Ready=True. Returns an error if the timeout is exceeded.
func WaitUntilVMIRunning(apiClient *clients.Settings, name, namespace string,
	interval, timeout time.Duration) error {
	glog.V(100).Infof("Waiting up to %s for VMI %s/%s to be Running and Ready",
		timeout, namespace, name)

	return apiwait.PollUntilContextTimeout(
		context.TODO(), interval, timeout, true,
		func(ctx context.Context) (bool, error) {
			vmi, err := apiClient.Resource(vmiGVR).Namespace(namespace).
				Get(ctx, name, metav1.GetOptions{})
			if err != nil {
				// VMI may not exist yet (VM just created)
				return false, nil
			}

			phase, found, _ := unstructured.NestedString(vmi.Object, "status", "phase")
			if !found || phase != "Running" {
				return false, nil
			}

			// Check Ready condition
			conditions, found, _ := unstructured.NestedSlice(vmi.Object, "status", "conditions")
			if !found {
				return false, nil
			}

			for _, c := range conditions {
				cond, ok := c.(map[string]interface{})
				if !ok {
					continue
				}
				if condType, _ := cond["type"].(string); condType == "Ready" {
					if status, _ := cond["status"].(string); status == "True" {
						glog.V(100).Infof("VMI %s/%s is Running and Ready", namespace, name)
						return true, nil
					}
				}
			}

			return false, nil
		})
}

// WaitUntilDataVolumeReady polls the DataVolume until it has the Ready
// condition set to true. Returns an error if the timeout is exceeded.
func WaitUntilDataVolumeReady(apiClient *clients.Settings, name, namespace string,
	interval, timeout time.Duration) error {
	glog.V(100).Infof("Waiting up to %s for DataVolume %s/%s to be Ready",
		timeout, namespace, name)

	return apiwait.PollUntilContextTimeout(
		context.TODO(), interval, timeout, true,
		func(ctx context.Context) (bool, error) {
			dv, err := apiClient.Resource(dataVolumeGVR).Namespace(namespace).
				Get(ctx, name, metav1.GetOptions{})
			if err != nil {
				return false, nil
			}

			// Check the Ready condition
			conditions, found, _ := unstructured.NestedSlice(dv.Object, "status", "conditions")
			if !found {
				return false, nil
			}

			for _, c := range conditions {
				cond, ok := c.(map[string]interface{})
				if !ok {
					continue
				}
				if condType, _ := cond["type"].(string); condType == "Ready" {
					if status, _ := cond["status"].(string); status == "True" {
						glog.V(100).Infof("DataVolume %s/%s is Ready", namespace, name)
						return true, nil
					}
				}
			}

			return false, nil
		})
}
