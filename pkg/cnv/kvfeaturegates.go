package cnv

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/golang/glog"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/clients"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	apiwait "k8s.io/apimachinery/pkg/util/wait"
)

const (
	// kvJSONPatchAnnotation is the HCO CR annotation holding jsonpatch content
	// that HCO applies to the KubeVirt CR and deliberately does NOT reconcile
	// back. It is the supported mechanism for KubeVirt feature gates that the
	// HyperConverged API does not expose.
	kvJSONPatchAnnotation = "kubevirt.kubevirt.io/jsonpatch"

	// kubevirtCRName is the name of the KubeVirt CR managed by HCO.
	kubevirtCRName = "kubevirt-" + CRName

	// draFeatureGateWait bounds the wait for the feature gates to appear in
	// the KubeVirt CR (HCO reconciliation + operand rollout).
	draFeatureGateWait = 10 * time.Minute

	// draFeatureGatePoll is the poll interval for the feature gate wait.
	draFeatureGatePoll = 15 * time.Second
)

// draKubevirtFeatureGates are the KubeVirt feature gates required for VMs to
// consume DRA ResourceClaims (vmi.spec.resourceClaims + devices.hostDevices/
// gpus[].claimName+requestName). Without them the VMI admission webhook
// rejects claim-based devices. They are alpha gates not (yet) exposed through
// the HyperConverged API.
var draKubevirtFeatureGates = []string{"GPUsWithDRA", "HostDevicesWithDRA"}

var kubevirtGVR = schema.GroupVersionResource{
	Group:    "kubevirt.io",
	Version:  "v1",
	Resource: "kubevirts",
}

// EnsureKubevirtDRAFeatureGates enables the KubeVirt DRA feature gates
// (GPUsWithDRA, HostDevicesWithDRA) via the HCO jsonpatch annotation and waits
// until they are present in the KubeVirt CR. It is idempotent: existing
// jsonpatch content targeting other fields is preserved, and gates already
// present are not added twice.
func EnsureKubevirtDRAFeatureGates(apiClient *clients.Settings, logLevel glog.Level) error {
	changed, err := annotateHCOWithDRAFeatureGates(apiClient, logLevel)
	if err != nil {
		return err
	}
	if changed {
		glog.V(logLevel).Infof("HCO annotated with DRA feature gates %v; waiting for propagation to the KubeVirt CR", draKubevirtFeatureGates)
	}

	return apiwait.PollUntilContextTimeout(
		context.TODO(), draFeatureGatePoll, draFeatureGateWait, true,
		func(ctx context.Context) (bool, error) {
			kv, err := apiClient.Resource(kubevirtGVR).Namespace(OperatorNamespace).
				Get(ctx, kubevirtCRName, metav1.GetOptions{})
			if err != nil {
				glog.V(logLevel).Infof("cannot read KubeVirt CR: %v", err)
				return false, nil
			}

			for _, gate := range draKubevirtFeatureGates {
				if !containsFeatureGate(kv, gate) {
					return false, nil
				}
			}

			return true, nil
		})
}

// annotateHCOWithDRAFeatureGates merges add-operations for the missing DRA
// feature gates into the HCO jsonpatch annotation. It returns true when the
// annotation was modified. Existing operations that add one of the DRA gates
// are recognized and not duplicated; operations targeting other fields are
// preserved untouched.
func annotateHCOWithDRAFeatureGates(apiClient *clients.Settings, logLevel glog.Level) (bool, error) {
	hco, err := apiClient.Resource(hcoGVR).Namespace(OperatorNamespace).
		Get(context.TODO(), CRName, metav1.GetOptions{})
	if err != nil {
		return false, fmt.Errorf("failed to get HyperConverged: %w", err)
	}

	// Parse the existing annotation content (empty when absent).
	var ops []map[string]interface{}
	if raw, ok := hco.GetAnnotations()[kvJSONPatchAnnotation]; ok && raw != "" {
		if err := json.Unmarshal([]byte(raw), &ops); err != nil {
			return false, fmt.Errorf("cannot parse existing %s annotation: %w", kvJSONPatchAnnotation, err)
		}
	}

	// Determine which gates still need an add-operation.
	present := map[string]bool{}
	for _, op := range ops {
		value, _ := op["value"].(string)
		present[value] = true
	}

	changed := false
	for _, gate := range draKubevirtFeatureGates {
		if present[gate] {
			continue
		}
		ops = append(ops, map[string]interface{}{
			"op":    "add",
			"path":  "/spec/configuration/developerConfiguration/featureGates/-",
			"value": gate,
		})
		changed = true
	}

	if !changed {
		return false, nil
	}

	encoded, err := json.Marshal(ops)
	if err != nil {
		return false, fmt.Errorf("cannot encode %s annotation: %w", kvJSONPatchAnnotation, err)
	}

	if hco.Object["metadata"] == nil {
		return false, fmt.Errorf("HyperConverged metadata is missing")
	}
	if err := unstructured.SetNestedField(hco.Object, string(encoded),
		"metadata", "annotations", kvJSONPatchAnnotation); err != nil {
		return false, fmt.Errorf("failed to set %s annotation: %w", kvJSONPatchAnnotation, err)
	}

	_, err = apiClient.Resource(hcoGVR).Namespace(OperatorNamespace).
		Update(context.TODO(), hco, metav1.UpdateOptions{})
	if err != nil {
		return false, fmt.Errorf("failed to update HyperConverged: %w", err)
	}

	return true, nil
}

// containsFeatureGate reports whether the gate is enabled in the KubeVirt CR's
// developerConfiguration.featureGates list.
func containsFeatureGate(kv *unstructured.Unstructured, gate string) bool {
	gates, found, _ := unstructured.NestedStringSlice(kv.Object,
		"spec", "configuration", "developerConfiguration", "featureGates")
	if !found {
		return false
	}

	for _, g := range gates {
		if g == gate {
			return true
		}
	}

	return false
}
