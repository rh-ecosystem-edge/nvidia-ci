package cnv

import (
	"context"
	"fmt"
	"time"

	"github.com/golang/glog"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/clients"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/namespace"
	apiwait "k8s.io/apimachinery/pkg/util/wait"
)

// testNamespaceDeleteTimeout bounds the wait for a scratch namespace left
// Terminating by a previous run to finish terminating before it is recreated.
const testNamespaceDeleteTimeout = 2 * time.Minute

// EnsureTestNamespace ensures the CNVTestNamespace scratch namespace exists and
// is active. A namespace left Terminating by a previous run is awaited first:
// creating content in a terminating namespace is forbidden by the API server,
// which would fail testcases that re-run back to back. The returned builder can
// be deleted by the caller when the testcase completes.
func EnsureTestNamespace(apiClient *clients.Settings) (*namespace.Builder, error) {
	nsBuilder := namespace.NewBuilder(apiClient, CNVTestNamespace)

	if nsBuilder.Exists() {
		if nsBuilder.Object.DeletionTimestamp == nil {
			glog.V(LogLevel).Infof("Test namespace %s already exists", CNVTestNamespace)

			return nsBuilder, nil
		}

		glog.V(LogLevel).Infof("Test namespace %s is Terminating from a previous run - waiting",
			CNVTestNamespace)

		err := apiwait.PollUntilContextTimeout(
			context.TODO(), 2*time.Second, testNamespaceDeleteTimeout, true,
			func(ctx context.Context) (bool, error) {
				return !nsBuilder.Exists() || nsBuilder.Object.DeletionTimestamp == nil, nil
			})
		if err != nil {
			return nil, fmt.Errorf("test namespace %s did not finish terminating within %s",
				CNVTestNamespace, testNamespaceDeleteTimeout)
		}

		if nsBuilder.Exists() {
			// The namespace flipped back to active (deletion timestamp cleared).
			return nsBuilder, nil
		}
	}

	createdNs, err := nsBuilder.Create()
	if err != nil {
		return nil, fmt.Errorf("failed to create test namespace %s: %w", CNVTestNamespace, err)
	}

	labeled, err := createdNs.WithMultipleLabels(map[string]string{
		"pod-security.kubernetes.io/enforce": "privileged",
	}).Update()
	if err != nil {
		return nil, fmt.Errorf("failed to label test namespace %s: %w", CNVTestNamespace, err)
	}

	// Wait for the namespace controller to populate the SCC UID-range
	// annotation: creating pods before that fails admission with
	// "unable to find annotation openshift.io/sa.scc.uid-range". This was
	// observed right after node reboots, when the controller lags behind the
	// API server coming back up.
	err = apiwait.PollUntilContextTimeout(
		context.TODO(), 2*time.Second, testNamespaceDeleteTimeout, true,
		func(ctx context.Context) (bool, error) {
			fresh := namespace.NewBuilder(apiClient, CNVTestNamespace)

			if !fresh.Exists() {
				return false, nil
			}

			return fresh.Object.Annotations != nil &&
				fresh.Object.Annotations["openshift.io/sa.scc.uid-range"] != "", nil
		})
	if err != nil {
		return nil, fmt.Errorf("test namespace %s did not receive its SCC uid-range "+
			"annotation within %s (namespace controller lag?)", CNVTestNamespace, testNamespaceDeleteTimeout)
	}

	glog.V(LogLevel).Infof("Created test namespace %s", CNVTestNamespace)

	return labeled, nil
}
