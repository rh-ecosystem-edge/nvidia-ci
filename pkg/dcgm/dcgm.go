package dcgm

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/golang/glog"
	ginkgo "github.com/onsi/ginkgo/v2"
	gomega "github.com/onsi/gomega"
	authv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/rh-ecosystem-edge/nvidia-ci/internal/gpuparams"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/inittools"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/nvidiagpu"
)

const (
	thanosQuerierInClusterURL = "https://thanos-querier.openshift-monitoring.svc.cluster.local:9091"
	thanosQuerierRouteName    = "thanos-querier"
	monitoringNamespace       = "openshift-monitoring"
	saName                    = "dcgm-metrics-test-reader"
	crbName                   = "dcgm-metrics-test-monitoring-view"
	tokenExpirationSeconds    = int64(3600)
	tempExposureQuery         = `{__name__=~"DCGM_FI_DEV_GPU_TEMP.*"}`
	// timestamp() returns the scrape/sample time as the numeric value, which is
	// stable across instant-query evaluations; Value[0] alone is not.
	tempTimestampQuery = `timestamp({__name__=~"DCGM_FI_DEV_GPU_TEMP.*"})`
	// Allow enough rounds for Prometheus scrape (~30s) and Thanos freshness.
	maxMetricQueryRounds    = 15
	shortBurnTimeSeconds    = 120
	shortBurnPollSeconds    = 10
	pollIntervalStepSeconds = 5
)

// Key DCGM metric selectors. Match legacy names, unit-suffixed names
// (e.g. DCGM_FI_DEV_GPU_TEMP_CELSIUS), and DCGM 4.7 renames
// (DCGM_FI_DEV_POWER_USAGE -> DCGM_FI_DEV_BOARD_POWER_WATTS).
var dcgmMetrics = []string{
	`{__name__=~"DCGM_FI_DEV_GPU_UTIL.*"}`,
	tempExposureQuery,
	`{__name__=~"DCGM_FI_DEV_(POWER_USAGE.*|BOARD_POWER_WATTS)"}`,
	`{__name__=~"DCGM_FI_DEV_FB_USED.*"}`,
	`{__name__=~"DCGM_FI_DEV_FB_FREE.*"}`,
}

// ANSI color constants for console output highlighting
// colors are \033[31m - red through \033[37m - white
const (
	colorReset = "\033[0m"
	colorRed   = "\033[31m"
	colorCyan  = "\033[36m"
	colorGreen = "\033[32m"
	colorBold  = "\033[1m"
)

// colorLog returns the message with the color if coloring is enabled (currently checking both env and CLI parameters)
func colorLog(color, message string) string {
	return fmt.Sprintf("%s%s%s", color, message, colorReset)
}

type thanosResponse struct {
	Status string `json:"status"`
	Data   struct {
		ResultType string         `json:"resultType"`
		Result     []thanosResult `json:"result"`
	} `json:"data"`
}

type thanosResult struct {
	Metric map[string]string `json:"metric"`
	Value  []interface{}     `json:"value"`
}

// metricsPollInterval returns the DCGM metrics poll interval for a workload
// burn duration. Burn times under 120s use a fixed 10s interval; longer burns
// use burnTime/10 rounded up to the next multiple of 5 seconds.
func metricsPollInterval(burnTimeSec int) time.Duration {
	if burnTimeSec < shortBurnTimeSeconds {
		return time.Duration(shortBurnPollSeconds) * time.Second
	}

	raw := burnTimeSec / 10
	intervalSec := ((raw + pollIntervalStepSeconds - 1) / pollIntervalStepSeconds) * pollIntervalStepSeconds
	if intervalSec < pollIntervalStepSeconds {
		intervalSec = pollIntervalStepSeconds
	}
	return time.Duration(intervalSec) * time.Second
}

// WorkloadStatus is the gpu-burn (or similar) pod state observed between metric rounds.
type WorkloadStatus int

const (
	// WorkloadRunning means the workload is still generating load.
	WorkloadRunning WorkloadStatus = iota
	// WorkloadCompleted means the workload finished successfully (e.g. PodSucceeded).
	WorkloadCompleted
	// WorkloadFailed means the workload failed (e.g. PodFailed).
	WorkloadFailed
)

// TestDCGMMetrics probes DCGM exporter metrics via the OpenShift Thanos Querier.
// Basic ClusterPolicy/RBAC/exporter checks run once. When workloadStatus is set
// (e.g. gpu-burn), metric queries and printouts continue while the workload is
// Running (bounded by maxMetricQueryRounds). Succeeded ends monitoring normally;
// lookup errors and Failed fail the test. Success still requires every DCGM
// metric family to have a valid sample, an advancing GPU temperature timestamp,
// and at least one metrics round while the workload was Running. burnTimeSec
// selects the poll interval from the gpu-burn workload duration.
func TestDCGMMetrics(workloadStatus func() (WorkloadStatus, error), burnTimeSec int) {
	ginkgo.By("Checking ClusterPolicy dcgmExporter and serviceMonitor are enabled")
	requireDCGMExporterServiceMonitorEnabled()

	ginkgo.By("Setting up metrics RBAC and waiting for DCGM exporter")
	ginkgo.DeferCleanup(cleanupMetricsRBAC)

	gomega.Expect(createMetricsRBAC()).ToNot(gomega.HaveOccurred(),
		"failed to create DCGM metrics RBAC resources")
	bearerToken, err := createMetricsBearerToken()
	gomega.Expect(err).ToNot(gomega.HaveOccurred(),
		"failed to obtain bearer token for Thanos queries")
	gomega.Expect(bearerToken).ToNot(gomega.BeEmpty(),
		"TokenRequest returned an empty bearer token")
	waitForDCGMExporterReady()

	thanosURL := resolveThanosQuerierURL()
	glog.V(gpuparams.GpuLogLevel).Infof("Using Thanos Querier URL: %s", thanosURL)

	thanosClient, err := newThanosHTTPClient(thanosURL)
	gomega.Expect(err).ToNot(gomega.HaveOccurred(),
		"failed to build TLS-verifying HTTP client for Thanos Querier")

	pollInterval := metricsPollInterval(burnTimeSec)
	glog.V(gpuparams.Gpu10LogLevel).Infof(
		"DCGM metrics poll interval %s (burnTime=%ds)", pollInterval, burnTimeSec)

	observedMetrics := make(map[string]bool, len(dcgmMetrics))
	var prevTempTimestamp float64
	havePrevTemp := false
	stableTempSeriesKey := ""
	tempTimestampAdvanced := false
	roundsCompleted := 0
	roundsWhileRunning := 0

	for round := 1; round <= maxMetricQueryRounds; round++ {
		roundsCompleted = round
		ginkgo.By(fmt.Sprintf("DCGM metrics check round %d/%d", round, maxMetricQueryRounds))

		for _, metric := range dcgmMetrics {
			result, err := queryThanos(thanosClient, thanosURL, bearerToken, metric)
			if err != nil {
				glog.V(gpuparams.GpuLogLevel).Infof(
					"Thanos query for %s failed (missing observation): %v", metric, err)
				continue
			}
			if result == nil {
				glog.V(gpuparams.GpuLogLevel).Infof(
					"Thanos query for %s returned nil result (missing observation)", metric)
				continue
			}

			raw, _ := json.MarshalIndent(result, "", "  ")
			glog.V(gpuparams.Gpu100LogLevel).Infof("Thanos response for %s:\n%s", metric, string(raw))

			if len(result.Data.Result) == 0 {
				glog.V(gpuparams.GpuLogLevel).Infof(
					"metric %s returned no time series (missing observation)", metric)
				continue
			}

			validSample := false
			for i, ts := range result.Data.Result {
				if hasValidPromSample(ts) {
					validSample = true
				}
				logSeriesValue(metric, i, ts)
			}
			if !validSample {
				glog.V(gpuparams.GpuLogLevel).Infof(
					"metric %s returned no valid sample values (missing observation)", metric)
				continue
			}
			observedMetrics[metric] = true
		}

		if compareTempFreshness(
			thanosClient, thanosURL, bearerToken, &stableTempSeriesKey, &prevTempTimestamp, &havePrevTemp) {
			tempTimestampAdvanced = true
		}

		successMet := len(observedMetrics) == len(dcgmMetrics) && tempTimestampAdvanced
		workloadRunning := false
		stopAfterRound := false

		if workloadStatus != nil {
			status, statusErr := workloadStatus()
			gomega.Expect(statusErr).ToNot(gomega.HaveOccurred(),
				"failed to determine GPU workload status during DCGM metrics round %d", round)
			switch status {
			case WorkloadRunning:
				workloadRunning = true
				roundsWhileRunning++
			case WorkloadCompleted:
				glog.V(gpuparams.Gpu10LogLevel).Infof(
					"GPU workload Succeeded after %d metrics round(s) (%d while Running); successMet=%v",
					roundsCompleted, roundsWhileRunning, successMet)
				gomega.Expect(roundsWhileRunning).To(gomega.BeNumerically(">=", 1),
					"GPU workload completed without any metrics round while Running; "+
						"need concurrent load for DCGM monitoring")
				stopAfterRound = true
			case WorkloadFailed:
				ginkgo.Fail(fmt.Sprintf(
					"GPU workload Failed during DCGM metrics round %d (rounds while Running=%d)",
					round, roundsWhileRunning))
			default:
				ginkgo.Fail(fmt.Sprintf("unexpected GPU workload status %v during DCGM metrics round %d",
					status, round))
			}
		} else if successMet {
			stopAfterRound = true
		}

		if stopAfterRound || round == maxMetricQueryRounds {
			break
		}

		if workloadRunning {
			glog.V(gpuparams.Gpu10LogLevel).Infof(
				"GPU workload still running; next metrics round in %s", pollInterval)
		} else {
			glog.V(gpuparams.Gpu10LogLevel).Infof(
				"Waiting %s before metrics retry (%d/%d families observed, temp advanced=%v)",
				pollInterval, len(observedMetrics), len(dcgmMetrics), tempTimestampAdvanced)
		}
		time.Sleep(pollInterval)
	}

	missing := missingMetricObservations(observedMetrics)
	gomega.Expect(missing).To(gomega.BeEmpty(),
		"DCGM Thanos queries exhausted %d rounds without valid samples for all metric families; missing: %v",
		roundsCompleted, missing)
	gomega.Expect(tempTimestampAdvanced).To(gomega.BeTrue(),
		"DCGM Thanos queries exhausted %d rounds without an advancing GPU temperature timestamp",
		roundsCompleted)
	if workloadStatus != nil {
		gomega.Expect(roundsWhileRunning).To(gomega.BeNumerically(">=", 1),
			"DCGM metrics completed without observing the GPU workload in Running phase")
	}

	glog.V(gpuparams.Gpu10LogLevel).Infof("%s",
		colorLog(colorGreen+colorBold,
			fmt.Sprintf("GPU temperature exposure pipeline works: all %d metric families observed with advancing temp sample across %d round(s) (%d while Running)",
				len(dcgmMetrics), roundsCompleted, roundsWhileRunning)))
}

func missingMetricObservations(observed map[string]bool) []string {
	missing := make([]string, 0, len(dcgmMetrics))
	for _, metric := range dcgmMetrics {
		if !observed[metric] {
			missing = append(missing, metric)
		}
	}
	return missing
}

// compareTempFreshness queries timestamp(DCGM temp) and compares the numeric
// sample value for one stable GPU series across rounds. Instant-vector Value[0]
// is evaluation time and is intentionally not used for freshness.
func compareTempFreshness(
	client *http.Client,
	thanosURL, bearerToken string,
	stableSeriesKey *string,
	prevTimestamp *float64,
	havePrev *bool,
) bool {
	result, err := queryThanos(client, thanosURL, bearerToken, tempTimestampQuery)
	if err != nil {
		glog.V(gpuparams.GpuLogLevel).Infof(
			"Thanos timestamp() query failed (missing freshness observation): %v", err)
		return false
	}
	if result == nil || len(result.Data.Result) == 0 {
		glog.V(gpuparams.GpuLogLevel).Infof(
			"Thanos timestamp() query returned no time series (missing freshness observation)")
		return false
	}

	ts, key := pickStableTempSeries(result.Data.Result, *stableSeriesKey)
	if ts == nil {
		glog.V(gpuparams.Gpu10LogLevel).Infof(
			"stable GPU temp series %q not present in timestamp() result this round", *stableSeriesKey)
		return false
	}
	if *stableSeriesKey == "" {
		*stableSeriesKey = key
		glog.V(gpuparams.Gpu10LogLevel).Infof(
			"tracking GPU temp freshness on stable series %q", key)
	}

	if len(ts.Value) < 2 {
		glog.V(gpuparams.Gpu10LogLevel).Infof(
			"GPU temperature timestamp() series has unexpected value shape: %#v", ts.Value)
		return false
	}

	// timestamp() puts the scrape/sample time in Value[1].
	sampleTime, err := parsePromTimestamp(ts.Value[1])
	if err != nil {
		glog.V(gpuparams.Gpu10LogLevel).Infof(
			"GPU temperature timestamp() sample parse error: %v (raw=%#v)", err, ts.Value[1])
		return false
	}

	when := time.Unix(int64(sampleTime), 0).Format(time.RFC3339)
	age := time.Since(time.Unix(int64(sampleTime), 0))

	if !*havePrev {
		*havePrev = true
		*prevTimestamp = sampleTime
		glog.V(gpuparams.Gpu10LogLevel).Infof(
			"GPU temp baseline scrape time=%s age=%v series=%q (waiting for next round to compare)",
			when, age, *stableSeriesKey)
		return false
	}

	prevWhen := time.Unix(int64(*prevTimestamp), 0).Format(time.RFC3339)
	switch {
	case sampleTime > *prevTimestamp:
		*prevTimestamp = sampleTime
		glog.V(gpuparams.Gpu100LogLevel).Infof("%s",
			colorLog(colorGreen+colorBold,
				fmt.Sprintf("GPU temp scrape timestamp advanced: prev=%s current=%s age=%v series=%q",
					prevWhen, when, age, *stableSeriesKey)))
		return true
	case sampleTime == *prevTimestamp:
		glog.V(gpuparams.Gpu10LogLevel).Infof(
			"GPU temp scrape timestamp unchanged since previous round: time=%s age=%v series=%q "+
				"(Prometheus scrape may not have refreshed yet)",
			when, age, *stableSeriesKey)
	default:
		glog.V(gpuparams.Gpu10LogLevel).Infof(
			"GPU temp scrape timestamp went backwards: prev=%s current=%s series=%q",
			prevWhen, when, *stableSeriesKey)
	}
	return false
}

func pickStableTempSeries(results []thanosResult, preferredKey string) (*thanosResult, string) {
	if preferredKey != "" {
		for i := range results {
			if tempSeriesKey(results[i].Metric) == preferredKey {
				return &results[i], preferredKey
			}
		}
		return nil, preferredKey
	}
	if len(results) == 0 {
		return nil, ""
	}
	key := tempSeriesKey(results[0].Metric)
	return &results[0], key
}

func tempSeriesKey(labels map[string]string) string {
	if uuid := labels["UUID"]; uuid != "" {
		return "UUID=" + uuid
	}
	if gpu := labels["gpu"]; gpu != "" {
		return "gpu=" + gpu
	}
	if name := labels["__name__"]; name != "" {
		return "__name__=" + name
	}
	return fmt.Sprintf("%v", labels)
}

// requireDCGMExporterServiceMonitorEnabled fails the test unless ClusterPolicy has
// dcgmExporter enabled and dcgmExporter.serviceMonitor enabled.
func requireDCGMExporterServiceMonitorEnabled() {
	cp, err := nvidiagpu.Pull(inittools.APIClient, nvidiagpu.ClusterPolicyName)
	gomega.Expect(err).ToNot(gomega.HaveOccurred(),
		"failed to pull ClusterPolicy %q", nvidiagpu.ClusterPolicyName)
	gomega.Expect(cp.Object).ToNot(gomega.BeNil(), "ClusterPolicy %q object is nil", nvidiagpu.ClusterPolicyName)

	exporterEnabled := cp.Object.Spec.DCGMExporter.IsEnabled()
	glog.V(gpuparams.Gpu10LogLevel).Infof(
		"ClusterPolicy.spec.dcgmExporter.enabled=%v", exporterEnabled)
	gomega.Expect(exporterEnabled).To(gomega.BeTrue(),
		"ClusterPolicy.spec.dcgmExporter.enabled must be true to collect DCGM metrics; "+
			"enable it in the GPU Operator ClusterPolicy")

	serviceMonitor := cp.Object.Spec.DCGMExporter.ServiceMonitor
	gomega.Expect(serviceMonitor).ToNot(gomega.BeNil(),
		"ClusterPolicy.spec.dcgmExporter.serviceMonitor is not set; "+
			"set serviceMonitor.enabled=true so Prometheus scrapes nvidia-dcgm-exporter")
	smEnabled := serviceMonitor.IsEnabled()
	glog.V(gpuparams.Gpu10LogLevel).Infof(
		"ClusterPolicy.spec.dcgmExporter.serviceMonitor.enabled=%v", smEnabled)
	gomega.Expect(smEnabled).To(gomega.BeTrue(),
		"ClusterPolicy.spec.dcgmExporter.serviceMonitor.enabled must be true so OpenShift "+
			"Monitoring scrapes DCGM metrics; enable serviceMonitor in the ClusterPolicy")
}

// hasValidPromSample reports whether an instant-vector series has a parseable sample value.
func hasValidPromSample(ts thanosResult) bool {
	if len(ts.Value) < 2 {
		return false
	}
	_, err := parsePromTimestamp(ts.Value[1])
	return err == nil
}

// logSeriesValue prints value[0] as a human-readable time and value[1] as the sample.
func logSeriesValue(query string, index int, ts thanosResult) {
	if len(ts.Value) < 2 {
		glog.V(gpuparams.Gpu10LogLevel).Infof(
			"%s series[%d] unexpected value shape: %#v labels=%v", query, index, ts.Value, ts.Metric)
		return
	}

	name := ts.Metric["__name__"]
	if name == "" {
		name = query
	}

	timestamp, err := parsePromTimestamp(ts.Value[0])
	when := fmt.Sprintf("%v", ts.Value[0])
	if err == nil {
		when = time.Unix(int64(timestamp), 0).Format(time.RFC3339)
	} else {
		glog.V(gpuparams.Gpu10LogLevel).Infof(
			"%s series[%d] timestamp parse error: %v (raw=%#v)", name, index, err, ts.Value[0])
	}

	// := fmt.Sprintf("gpu=%s value=%v time=%s uuid=%s",
	//	ts.Metric["gpu"], ts.Value[1], when, ts.Metric["UUID"])
	header := fmt.Sprintf("%s series[%d]", name, index)
	// glog.V(gpuparams.Gpu10LogLevel).Infof("%s series[%d]\n%s",
	//		name, index, colorLog(colorCyan+colorBold, detail))
	glog.V(gpuparams.Gpu10LogLevel).Infof("\n%s \tgpu=%s value=%s \ttime=%s uuid=%s",
		colorLog(colorCyan+colorBold, header), ts.Metric["gpu"], colorLog(colorCyan+colorBold, fmt.Sprintf("%v", ts.Value[1])), when, ts.Metric["UUID"])
}

func createMetricsRBAC() error {
	ginkgo.By("Creating ServiceAccount for metrics access")
	sa := &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{
			Name:      saName,
			Namespace: nvidiagpu.NvidiaGPUNamespace,
		},
	}
	_, err := inittools.APIClient.ServiceAccounts(nvidiagpu.NvidiaGPUNamespace).
		Create(context.TODO(), sa, metav1.CreateOptions{})
	if err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("ServiceAccount create failed: %w", err)
	} else if apierrors.IsAlreadyExists(err) {
		glog.V(gpuparams.GpuLogLevel).Infof("ServiceAccount %s already exists", saName)
	} else {
		glog.V(gpuparams.GpuLogLevel).Infof("Created ServiceAccount %s", saName)
	}

	ginkgo.By("Creating ClusterRoleBinding for cluster-monitoring-view")
	crb := &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: crbName},
		RoleRef: rbacv1.RoleRef{
			APIGroup: "rbac.authorization.k8s.io",
			Kind:     "ClusterRole",
			Name:     "cluster-monitoring-view",
		},
		Subjects: []rbacv1.Subject{{
			Kind:      "ServiceAccount",
			Name:      saName,
			Namespace: nvidiagpu.NvidiaGPUNamespace,
		}},
	}
	_, err = inittools.APIClient.K8sClient.RbacV1().ClusterRoleBindings().
		Create(context.TODO(), crb, metav1.CreateOptions{})
	if err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("ClusterRoleBinding create failed: %w", err)
	} else if apierrors.IsAlreadyExists(err) {
		glog.V(gpuparams.GpuLogLevel).Infof("ClusterRoleBinding %s already exists", crbName)
	} else {
		glog.V(gpuparams.GpuLogLevel).Infof("Created ClusterRoleBinding %s", crbName)
	}
	return nil
}

func createMetricsBearerToken() (string, error) {
	ginkgo.By("Obtaining bearer token via TokenRequest API")
	expiration := tokenExpirationSeconds
	treq, err := inittools.APIClient.ServiceAccounts(nvidiagpu.NvidiaGPUNamespace).
		CreateToken(context.TODO(), saName,
			&authv1.TokenRequest{
				Spec: authv1.TokenRequestSpec{
					ExpirationSeconds: &expiration,
				},
			}, metav1.CreateOptions{})
	if err != nil {
		return "", fmt.Errorf("TokenRequest failed: %w", err)
	}
	if treq.Status.Token == "" {
		return "", fmt.Errorf("TokenRequest returned empty token")
	}
	glog.V(gpuparams.GpuLogLevel).Infof("Obtained bearer token (len=%d)", len(treq.Status.Token))
	return treq.Status.Token, nil
}

func cleanupMetricsRBAC() {
	ginkgo.By("Cleaning up DCGM metrics RBAC resources")
	if err := inittools.APIClient.K8sClient.RbacV1().ClusterRoleBindings().
		Delete(context.TODO(), crbName, metav1.DeleteOptions{}); err != nil {
		glog.V(gpuparams.GpuLogLevel).Infof("ClusterRoleBinding delete: %v", err)
	}
	if err := inittools.APIClient.ServiceAccounts(nvidiagpu.NvidiaGPUNamespace).
		Delete(context.TODO(), saName, metav1.DeleteOptions{}); err != nil {
		glog.V(gpuparams.GpuLogLevel).Infof("ServiceAccount delete: %v", err)
	}
}

func waitForDCGMExporterReady() {
	ginkgo.By("Checking DCGM exporter pods")
	pods, err := inittools.APIClient.Pods(nvidiagpu.NvidiaGPUNamespace).
		List(context.TODO(), metav1.ListOptions{
			LabelSelector: "app=nvidia-dcgm-exporter",
		})
	if err != nil {
		glog.V(gpuparams.GpuLogLevel).Infof("List DCGM exporter pods failed: %v", err)
		return
	}
	if len(pods.Items) == 0 {
		glog.V(gpuparams.GpuLogLevel).Infof("No pods with label app=nvidia-dcgm-exporter")
		return
	}
	for _, p := range pods.Items {
		glog.V(gpuparams.GpuLogLevel).Infof(
			"DCGM exporter pod %s phase=%s", p.Name, p.Status.Phase)
	}
}

// resolveThanosQuerierURL prefers the OpenShift Route (external runners with
// KUBECONFIG) and falls back to the in-cluster Service DNS name.
func resolveThanosQuerierURL() string {
	gvr := schema.GroupVersionResource{
		Group:    "route.openshift.io",
		Version:  "v1",
		Resource: "routes",
	}
	route, err := inittools.APIClient.Resource(gvr).Namespace(monitoringNamespace).
		Get(context.TODO(), thanosQuerierRouteName, metav1.GetOptions{})
	if err != nil {
		glog.V(gpuparams.GpuLogLevel).Infof(
			"thanos-querier Route not available (%v); using in-cluster URL", err)
		return thanosQuerierInClusterURL
	}

	host, found, err := unstructured.NestedString(route.Object, "spec", "host")
	if err != nil || !found || host == "" {
		glog.V(gpuparams.GpuLogLevel).Infof(
			"thanos-querier Route has no host; using in-cluster URL")
		return thanosQuerierInClusterURL
	}
	return "https://" + host
}

func newThanosHTTPClient(serverURL string) (*http.Client, error) {
	tlsConfig, err := newThanosTLSConfig(serverURL)
	if err != nil {
		return nil, err
	}
	return &http.Client{
		Timeout: 30 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: tlsConfig,
		},
	}, nil
}

// newThanosTLSConfig trusts OpenShift monitoring/service and ingress CA bundles
// and keeps certificate-chain and hostname verification enabled.
func newThanosTLSConfig(serverURL string) (*tls.Config, error) {
	rootCAs, err := x509.SystemCertPool()
	if err != nil || rootCAs == nil {
		rootCAs = x509.NewCertPool()
	}

	var loadErrs []string
	loaded := 0
	for _, bundle := range []struct {
		namespace string
		name      string
	}{
		// In-cluster thanos-querier / kube-rbac-proxy serving certs.
		{monitoringNamespace, "serving-certs-ca-bundle"},
		// Route hostname certs presented by the OpenShift ingress router.
		{"openshift-config-managed", "default-ingress-cert"},
		{monitoringNamespace, "openshift-service-ca.crt"},
	} {
		if err := appendConfigMapCABundle(rootCAs, bundle.namespace, bundle.name); err != nil {
			loadErrs = append(loadErrs, fmt.Sprintf("%s/%s: %v", bundle.namespace, bundle.name, err))
			continue
		}
		loaded++
	}
	if loaded == 0 {
		return nil, fmt.Errorf("failed to load any OpenShift CA bundle for Thanos TLS: %v", loadErrs)
	}
	if len(loadErrs) > 0 {
		glog.V(gpuparams.GpuLogLevel).Infof(
			"some OpenShift CA bundles were unavailable (continuing with %d loaded): %v",
			loaded, loadErrs)
	}

	parsed, err := url.Parse(serverURL)
	if err != nil {
		return nil, fmt.Errorf("invalid Thanos URL %q: %w", serverURL, err)
	}
	serverName := parsed.Hostname()
	if serverName == "" {
		return nil, fmt.Errorf("thanos URL %q has no hostname for TLS verification", serverURL)
	}

	return &tls.Config{
		RootCAs:    rootCAs,
		ServerName: serverName,
		MinVersion: tls.VersionTLS12,
	}, nil
}

func appendConfigMapCABundle(pool *x509.CertPool, namespace, name string) error {
	cm, err := inittools.APIClient.ConfigMaps(namespace).
		Get(context.TODO(), name, metav1.GetOptions{})
	if err != nil {
		return err
	}

	added := false
	for key, pemData := range cm.Data {
		if pool.AppendCertsFromPEM([]byte(pemData)) {
			added = true
			glog.V(gpuparams.GpuLogLevel).Infof(
				"Loaded CA PEM from ConfigMap %s/%s key %q", namespace, name, key)
		}
	}
	if !added {
		return fmt.Errorf("ConfigMap %s/%s contained no usable PEM certificates", namespace, name)
	}
	return nil
}

func queryThanos(client *http.Client, baseURL, token, metricName string) (*thanosResponse, error) {
	if client == nil {
		return nil, fmt.Errorf("thanos HTTP client is nil")
	}

	query := url.Values{"query": {metricName}}
	reqURL := fmt.Sprintf("%s/api/v1/query?%s", baseURL, query.Encode())
	glog.V(gpuparams.GpuLogLevel).Infof("GET %s", reqURL)

	req, err := http.NewRequest(http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("thanos query failed: %w", err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			glog.V(gpuparams.GpuLogLevel).Infof("Thanos response body close failed: %v", closeErr)
		}
	}()

	body, readErr := io.ReadAll(resp.Body)
	if readErr != nil {
		return nil, fmt.Errorf("failed to read response body: %w", readErr)
	}
	glog.V(gpuparams.Gpu100LogLevel).Infof(
		"Thanos HTTP status=%d body:\n%s", resp.StatusCode, string(body))

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("thanos returned %d: %s", resp.StatusCode, string(body))
	}

	var result thanosResponse
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}
	if result.Status != "success" {
		return nil, fmt.Errorf("thanos query status: %s", result.Status)
	}
	return &result, nil
}

func parsePromTimestamp(v interface{}) (float64, error) {
	switch t := v.(type) {
	case float64:
		return t, nil
	case json.Number:
		return t.Float64()
	case string:
		return strconv.ParseFloat(t, 64)
	default:
		return 0, fmt.Errorf("unexpected timestamp type %T", v)
	}
}
