package inittools

import (
	"context"
	"flag"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/golang/glog"
	ginkgo "github.com/onsi/ginkgo/v2"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/config"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/testenv"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/clients"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	utilversion "k8s.io/apimachinery/pkg/util/version"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
)

var (
	// APIClient provides access to cluster.
	APIClient *clients.Settings
	// GeneralConfig provides access to general configuration parameters.
	GeneralConfig *config.GeneralConfig
)

// init loads all variables automatically when this package is imported. Once package is imported a user has full
// access to all vars within init function. It is recommended to import this package using dot import.
func init() {
	// Work around bug in glog lib
	logf.SetLogger(zap.New(zap.WriteTo(ginkgo.GinkgoWriter), zap.UseDevMode(true)))

	if GeneralConfig = config.NewConfig(); GeneralConfig == nil {
		glog.Fatalf("error to load general config")
	}

	_ = flag.Lookup("logtostderr").Value.Set("true")
	_ = flag.Lookup("v").Value.Set(GeneralConfig.VerboseLevel)

	if APIClient = clients.New(""); APIClient == nil {
		if GeneralConfig.DryRun {
			return
		}

		glog.Fatalf("can not load ApiClient. Please check your KUBECONFIG env var")
	}

	if testenv.Wanted(testenv.OCPVersion) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if version, err := getOpenShiftVersion(ctx); err == nil {
			testenv.Record(testenv.OCPVersion, version)
		}
	}
}

func GetOpenShiftVersion() (string, error) {
	return getOpenShiftVersion(context.Background())
}

func getOpenShiftVersion(ctx context.Context) (string, error) {
	clusterVersion, err := APIClient.ClusterVersions().Get(ctx, "version", metav1.GetOptions{})
	if err != nil {
		return "", err
	}

	for _, condition := range clusterVersion.Status.History {
		if condition.State != "Completed" {
			continue
		}

		// Parse as semantic version to preserve prerelease identifiers
		parsedVersion, err := utilversion.ParseSemantic(condition.Version)
		if err != nil {
			return "", fmt.Errorf("invalid semantic version format '%s': %w", condition.Version, err)
		}

		// Return the parsed version string which preserves prerelease identifiers like "-rc.0"
		return parsedVersion.String(), nil
	}

	return "", fmt.Errorf("no completed version found in cluster version history")
}

// ObserveWorkerKernels records the distinct kernels without recording node names.
func ObserveWorkerKernels(field string, selector map[string]string) {
	if !testenv.Wanted(field) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	workers, err := APIClient.K8sClient.CoreV1().Nodes().List(ctx, metav1.ListOptions{
		LabelSelector: labels.SelectorFromSet(selector).String(),
	})
	if err != nil {
		glog.Warning("test env: could not observe worker kernels")
		return
	}
	kernels := make([]string, 0, len(workers.Items))
	for _, node := range workers.Items {
		if kernel := node.Status.NodeInfo.KernelVersion; kernel != "" {
			kernels = append(kernels, kernel)
		}
	}
	slices.Sort(kernels)
	testenv.Record(field, strings.Join(slices.Compact(kernels), ","))
}
