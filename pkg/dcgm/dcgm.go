package dcgm

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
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
	"k8s.io/apimachinery/pkg/types"
	apiwait "k8s.io/apimachinery/pkg/util/wait"

	nvidiagpuv1 "github.com/NVIDIA/gpu-operator/api/nvidia/v1"

	"github.com/rh-ecosystem-edge/nvidia-ci/internal/gpuparams"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/inittools"
	"github.com/rh-ecosystem-edge/nvidia-ci/internal/wait"
	"github.com/rh-ecosystem-edge/nvidia-ci/pkg/nvidiagpu"
)

const (
	thanosQuerierInClusterURL  = "https://thanos-querier.openshift-monitoring.svc.cluster.local:9091"
	thanosQuerierRouteName     = "thanos-querier"
	monitoringNamespace        = "openshift-monitoring"
	dashboardConfigNamespace   = "openshift-config-managed"
	dcgmDashboardConfigMap     = "nvidia-dcgm-exporter-dashboard"
	dcgmDashboardDataKey       = "dcgm-exporter-dashboard.json"
	consoleDashboardLabelKey   = "console.openshift.io/dashboard"
	consoleDashboardLabelValue = "true"
	consoleDashboardLabel      = consoleDashboardLabelKey + "=" + consoleDashboardLabelValue
	// Official Grafana dashboard JSON used by NVIDIA OpenShift docs.
	dcgmDashboardJSONURL   = "https://raw.githubusercontent.com/NVIDIA/dcgm-exporter/main/grafana/dcgm-exporter-dashboard.json"
	saNamePrefix           = "dcgm-metrics-test-reader"
	crbNamePrefix          = "dcgm-metrics-test-monitoring-view"
	tokenExpirationSeconds = int64(3600)
	tempExposureQuery      = `{__name__=~"DCGM_FI_DEV_GPU_TEMP.*"}`
	// timestamp() returns the scrape/sample time as the numeric value, which is
	// stable across instant-query evaluations; Value[0] alone is not.
	tempTimestampQuery = `timestamp({__name__=~"DCGM_FI_DEV_GPU_TEMP.*"})`
	// Allow enough rounds for Prometheus scrape (~30s) and Thanos freshness.
	maxMetricQueryRounds    = 15
	shortBurnTimeSeconds    = 120
	shortBurnPollSeconds    = 10
	pollIntervalStepSeconds = 5

	dcgmExporterDaemonSet       = "nvidia-dcgm-exporter"
	dcgmExporterDSReadyInterval = 10 * time.Second
	dcgmExporterDSReadyTimeout  = 5 * time.Minute
	// Volume name used by GPU Operator TransformDCGMExporter for custom metrics.
	dcgmMetricsConfigVolumeName  = "metrics-config"
	dcgmSanityCheckConfigMapName = "dcgm-sanity-check"
	dcgmMetricsCSVKey            = "dcgm-metrics.csv"
	dcgmSanityCheckMetricsCSV    = "" +
		"DCGM_FI_DEV_GPU_TEMP, gauge, GPU temperature (in C).\n" +
		"DCGM_FI_DEV_GPU_UTIL, gauge, GPU utilization (in %).\n"
	// Exact names from the custom ConfigMap (avoid UTIL.* / TEMP.* matching
	// leftover default-suffixed series still present in Prometheus after phase 1).
	dcgmSanityUtilMetric         = "DCGM_FI_DEV_GPU_UTIL"
	dcgmSanityTempMetric         = "DCGM_FI_DEV_GPU_TEMP"
	dcgmSanityTempTimestampQuery = "timestamp(" + dcgmSanityTempMetric + ")"
	// Bound wait for custom collectors to show up in Thanos after exporter rollout.
	dcgmCustomMetricsAppearTimeout = 2 * time.Minute

	// Prometheus/Thanos HTTP API protocol values.
	thanosStatusSuccess    = "success"
	thanosStatusError      = "error"
	thanosResultTypeVector = "vector"
	thanosResultTypeMatrix = "matrix"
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

// dcgmSanityMetrics are exact Thanos selectors for the custom dcgm-sanity-check ConfigMap.
var dcgmSanityMetrics = []string{
	dcgmSanityUtilMetric,
	dcgmSanityTempMetric,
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
	Status   string   `json:"status"`
	Warnings []string `json:"warnings,omitempty"`
	Data     struct {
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

// EnsureDCGMMetricsPrerequisites checks ClusterPolicy DCGM settings and ensures
// the NVIDIA DCGM console dashboard ConfigMap exists. Call before starting a
// workload so setup failures do not leave gpu-burn running.
func EnsureDCGMMetricsPrerequisites() {
	ginkgo.By("Checking ClusterPolicy dcgmExporter and serviceMonitor are enabled")
	requireDCGMExporterServiceMonitorEnabled()

	ginkgo.By("Checking NVIDIA DCGM console dashboard ConfigMap is present")
	requireNVIDIADCGMDashboard()
}

// DefaultMetricSelectors returns the full default Thanos metric family selectors.
func DefaultMetricSelectors() []string {
	return append([]string(nil), dcgmMetrics...)
}

// SanityCheckMetricSelectors returns selectors for the custom dcgm-sanity-check ConfigMap.
func SanityCheckMetricSelectors() []string {
	return append([]string(nil), dcgmSanityMetrics...)
}

// RunDefaultThenCustomMetricsPhases runs two separable phases in one testcase:
//  1. default exporter collectors + one gpu-burn instance + Thanos polling
//  2. custom dcgm-sanity-check ConfigMap + second gpu-burn + Thanos polling
//
// startBurn/stopBurn manage distinct gpu-burn instances per phase. The pre-test
// dcgmExporter.config.name is captured and restored via DeferCleanup. The sanity
// ConfigMap is deleted only if this test created it; a pre-existing ConfigMap's
// original data is restored instead. Phases can later be split into separate Its.
func RunDefaultThenCustomMetricsPhases(
	workloadStatus func() (WorkloadStatus, error),
	burnTimeSec int,
	startBurn, stopBurn func(),
) {
	EnsureDCGMMetricsPrerequisites()

	ginkgo.By("Setting up metrics RBAC and waiting for DCGM exporter")
	var metricsRBAC *metricsRBACCleanup
	ginkgo.DeferCleanup(func() { cleanupMetricsRBAC(metricsRBAC) })
	var err error
	metricsRBAC, err = createMetricsRBAC()
	gomega.Expect(err).ToNot(gomega.HaveOccurred(),
		"failed to create DCGM metrics RBAC resources")
	bearerToken, err := createMetricsBearerToken(metricsRBAC.saName)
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

	ginkgo.By("Phase 1: default DCGM exporter metrics with gpu-burn")
	// Capture the pre-test exporter metrics ConfigMap name and restore it after
	// both phases (success or failure) instead of always clearing to default.
	sanityCleanup := &sanityCheckMetricsCleanup{
		restoreConfigName: currentDCGMExporterMetricsConfigName(),
	}
	ginkgo.DeferCleanup(func() {
		CleanupSanityCheckMetricsConfig(sanityCleanup)
	})
	EnsureDefaultDCGMExporterMetricsConfig()
	startBurn()
	phase1Observed := pollDCGMMetrics(workloadStatus, thanosClient, thanosURL, bearerToken, pollInterval,
		DefaultMetricSelectors(), tempTimestampQuery, "default")
	stopBurn()

	excludedSelector := pickExcludedDefaultSelector(phase1Observed)
	gomega.Expect(excludedSelector).ToNot(gomega.BeEmpty(),
		"phase 1 observed only TEMP/UTIL-overlapping families; need a default-only metric "+
			"(power/FB) to prove the custom ConfigMap excludes other collectors")

	ginkgo.By("Phase 2: custom dcgm-sanity-check ConfigMap with gpu-burn")
	ApplySanityCheckMetricsConfig(sanityCleanup)
	customAppliedAt := time.Now()
	// Prefer waiting for exact custom series over a fixed sleep: regex selectors
	// would otherwise also match leftover default-suffixed series from phase 1.
	waitForMetricsPresent(thanosClient, thanosURL, bearerToken, pollInterval,
		SanityCheckMetricSelectors(), "custom-config")
	waitForMetricNotFreshlyScraped(thanosClient, thanosURL, bearerToken, excludedSelector,
		customAppliedAt, pollInterval, "custom-config-exclusion")
	startBurn()
	pollDCGMMetrics(workloadStatus, thanosClient, thanosURL, bearerToken, pollInterval,
		SanityCheckMetricSelectors(), dcgmSanityTempTimestampQuery, "custom-config")
	stopBurn()
}

// TestDCGMMetrics runs only the default-metrics phase (prereqs + RBAC + poll).
// Prefer RunDefaultThenCustomMetricsPhases when both default and custom ConfigMap
// coverage are required in one Ordered testcase.
func TestDCGMMetrics(workloadStatus func() (WorkloadStatus, error), burnTimeSec int) {
	EnsureDCGMMetricsPrerequisites()

	ginkgo.By("Setting up metrics RBAC and waiting for DCGM exporter")
	var metricsRBAC *metricsRBACCleanup
	ginkgo.DeferCleanup(func() { cleanupMetricsRBAC(metricsRBAC) })
	var err error
	metricsRBAC, err = createMetricsRBAC()
	gomega.Expect(err).ToNot(gomega.HaveOccurred(),
		"failed to create DCGM metrics RBAC resources")
	bearerToken, err := createMetricsBearerToken(metricsRBAC.saName)
	gomega.Expect(err).ToNot(gomega.HaveOccurred(),
		"failed to obtain bearer token for Thanos queries")
	gomega.Expect(bearerToken).ToNot(gomega.BeEmpty(),
		"TokenRequest returned an empty bearer token")
	waitForDCGMExporterReady()

	thanosURL := resolveThanosQuerierURL()
	thanosClient, err := newThanosHTTPClient(thanosURL)
	gomega.Expect(err).ToNot(gomega.HaveOccurred(),
		"failed to build TLS-verifying HTTP client for Thanos Querier")
	pollDCGMMetrics(workloadStatus, thanosClient, thanosURL, bearerToken,
		metricsPollInterval(burnTimeSec), DefaultMetricSelectors(), tempTimestampQuery, "default")
}

func pollDCGMMetrics(
	workloadStatus func() (WorkloadStatus, error),
	thanosClient *http.Client,
	thanosURL, bearerToken string,
	pollInterval time.Duration,
	metricSelectors []string,
	tempFreshnessQuery string,
	phase string,
) map[string]bool {
	glog.V(gpuparams.Gpu10LogLevel).Infof(
		"DCGM metrics phase=%s poll interval %s (%d selectors)",
		phase, pollInterval, len(metricSelectors))

	observedMetrics := make(map[string]bool, len(metricSelectors))
	var prevTempTimestamp float64
	havePrevTemp := false
	stableTempSeriesKey := ""
	tempTimestampAdvanced := false
	roundsCompleted := 0
	roundsWhileRunning := 0

	for round := 1; round <= maxMetricQueryRounds; round++ {
		roundsCompleted = round
		ginkgo.By(fmt.Sprintf("DCGM metrics phase=%s round %d/%d", phase, round, maxMetricQueryRounds))

		for _, metric := range metricSelectors {
			result, err := queryThanos(thanosClient, thanosURL, bearerToken, metric)
			if err != nil {
				glog.V(gpuparams.GpuLogLevel).Infof(
					"Thanos phase=%s metric=%s query failed (missing observation): %v",
					phase, metric, err)
				continue
			}
			if result == nil {
				glog.V(gpuparams.GpuLogLevel).Infof(
					"Thanos phase=%s metric=%s returned nil result (missing observation)",
					phase, metric)
				continue
			}

			sampleCount := len(result.Data.Result)
			glog.V(gpuparams.GpuLogLevel).Infof(
				"Thanos phase=%s metric=%s status=%s samples=%d",
				phase, metric, result.Status, sampleCount)

			if sampleCount == 0 {
				glog.V(gpuparams.GpuLogLevel).Infof(
					"Thanos phase=%s metric=%s returned no time series (missing observation)",
					phase, metric)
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
					"Thanos phase=%s metric=%s returned no valid sample values (missing observation)",
					phase, metric)
				continue
			}
			observedMetrics[metric] = true
		}

		if compareTempFreshness(
			thanosClient, thanosURL, bearerToken, tempFreshnessQuery,
			&stableTempSeriesKey, &prevTempTimestamp, &havePrevTemp) {
			tempTimestampAdvanced = true
		}

		successMet := len(observedMetrics) == len(metricSelectors) && tempTimestampAdvanced
		workloadRunning := false
		stopAfterRound := false

		if workloadStatus != nil {
			status, statusErr := workloadStatus()
			gomega.Expect(statusErr).ToNot(gomega.HaveOccurred(),
				"failed to determine GPU workload status during DCGM metrics phase=%s round %d",
				phase, round)
			switch status {
			case WorkloadRunning:
				workloadRunning = true
				roundsWhileRunning++
			case WorkloadCompleted:
				glog.V(gpuparams.Gpu10LogLevel).Infof(
					"GPU workload Succeeded after %d metrics round(s) (%d while Running); phase=%s successMet=%v",
					roundsCompleted, roundsWhileRunning, phase, successMet)
				gomega.Expect(roundsWhileRunning).To(gomega.BeNumerically(">=", 1),
					"GPU workload completed without any metrics round while Running; "+
						"need concurrent load for DCGM monitoring (phase=%s)", phase)
				stopAfterRound = true
			case WorkloadFailed:
				ginkgo.Fail(fmt.Sprintf(
					"GPU workload Failed during DCGM metrics phase=%s round %d (rounds while Running=%d)",
					phase, round, roundsWhileRunning))
			default:
				ginkgo.Fail(fmt.Sprintf(
					"unexpected GPU workload status %v during DCGM metrics phase=%s round %d",
					status, phase, round))
			}
		} else if successMet {
			stopAfterRound = true
		}

		if stopAfterRound || round == maxMetricQueryRounds {
			break
		}

		if workloadRunning {
			glog.V(gpuparams.Gpu10LogLevel).Infof(
				"GPU workload still running; next metrics round in %s (phase=%s)", pollInterval, phase)
		} else {
			glog.V(gpuparams.Gpu10LogLevel).Infof(
				"Waiting %s before metrics retry (phase=%s, %d/%d families observed, temp advanced=%v)",
				pollInterval, phase, len(observedMetrics), len(metricSelectors), tempTimestampAdvanced)
		}
		time.Sleep(pollInterval)
	}

	missing := missingMetricObservations(observedMetrics, metricSelectors)
	gomega.Expect(missing).To(gomega.BeEmpty(),
		"DCGM Thanos queries phase=%s exhausted %d rounds without valid samples for all metric families; missing: %v",
		phase, roundsCompleted, missing)
	gomega.Expect(tempTimestampAdvanced).To(gomega.BeTrue(),
		"DCGM Thanos queries phase=%s exhausted %d rounds without an advancing GPU temperature timestamp",
		phase, roundsCompleted)
	if workloadStatus != nil {
		gomega.Expect(roundsWhileRunning).To(gomega.BeNumerically(">=", 1),
			"DCGM metrics phase=%s completed without observing the GPU workload in Running phase", phase)
	}

	glog.V(gpuparams.Gpu10LogLevel).Infof("%s",
		colorLog(colorGreen+colorBold,
			fmt.Sprintf("DCGM metrics phase=%s OK: all %d metric families observed with advancing temp sample across %d round(s) (%d while Running)",
				phase, len(metricSelectors), roundsCompleted, roundsWhileRunning)))
	return observedMetrics
}

func missingMetricObservations(observed map[string]bool, metricSelectors []string) []string {
	missing := make([]string, 0, len(metricSelectors))
	for _, metric := range metricSelectors {
		if !observed[metric] {
			missing = append(missing, metric)
		}
	}
	return missing
}

// pickExcludedDefaultSelector returns a phase-1 default selector that was
// observed and is not covered by the custom sanity TEMP/UTIL list, so phase 2
// can prove those collectors stopped being freshly scraped.
func pickExcludedDefaultSelector(phase1Observed map[string]bool) string {
	for _, selector := range DefaultMetricSelectors() {
		if selector == tempExposureQuery || strings.Contains(selector, "GPU_UTIL") {
			continue
		}
		if phase1Observed[selector] {
			return selector
		}
	}
	return ""
}

// waitForMetricNotFreshlyScraped polls timestamp(selector) until no series has a
// scrape time at/after notBefore (custom-config apply time), or fails on timeout.
// Stale Prometheus series from phase 1 are allowed; a fresh scrape would mean the
// custom collector list did not take effect.
//
// Missing/invalid query results and any unreadable series timestamp trigger a
// retry. Success requires a valid empty vector, or a valid vector whose scrape
// timestamps all predate notBefore.
func waitForMetricNotFreshlyScraped(
	thanosClient *http.Client,
	thanosURL, bearerToken, selector string,
	notBefore time.Time,
	pollInterval time.Duration,
	phase string,
) {
	ginkgo.By(fmt.Sprintf(
		"Waiting for excluded metric %s to stop receiving fresh scrapes after %s (phase=%s)",
		selector, notBefore.Format(time.RFC3339), phase))

	tsQuery := "timestamp(" + selector + ")"
	deadline := time.Now().Add(dcgmCustomMetricsAppearTimeout)
	for {
		result, err := queryThanos(thanosClient, thanosURL, bearerToken, tsQuery)
		obs := classifyExcludedMetricFreshness(result, err, notBefore)
		glog.V(gpuparams.GpuLogLevel).Infof(
			"Thanos phase=%s metric=%s status=%s samples=%d fresh_since_custom=%d unreadable=%d retry=%v (%s)",
			phase, selector, obs.status, obs.sampleCount, obs.freshCount, obs.unreadable, obs.retry, obs.reason)

		if !obs.retry {
			glog.V(gpuparams.GpuLogLevel).Infof(
				"Excluded metric %s has no fresh scrapes after custom config (phase=%s, samples=%d)",
				selector, phase, obs.sampleCount)
			return
		}
		if time.Now().After(deadline) {
			ginkgo.Fail(fmt.Sprintf(
				"timed out after %s waiting for excluded metric %s to stop fresh scrapes "+
					"(phase=%s, fresh_since_custom=%d, unreadable=%d, reason=%s); "+
					"custom ConfigMap may not have taken effect",
				dcgmCustomMetricsAppearTimeout, selector, phase, obs.freshCount, obs.unreadable, obs.reason))
		}
		glog.V(gpuparams.GpuLogLevel).Infof(
			"Waiting %s for excluded metric %s to go stale (phase=%s, fresh=%d, unreadable=%d)",
			pollInterval, selector, phase, obs.freshCount, obs.unreadable)
		time.Sleep(pollInterval)
	}
}

// excludedMetricFreshness is the outcome of one exclusion scrape observation.
type excludedMetricFreshness struct {
	status      string
	sampleCount int
	freshCount  int
	unreadable  int
	retry       bool
	reason      string
}

// classifyExcludedMetricFreshness decides whether an exclusion poll may succeed.
// Query failures, nil/invalid responses, and any unreadable series timestamp
// require a retry. A valid empty vector, or a valid vector with every scrape
// timestamp before notBefore, is success.
func classifyExcludedMetricFreshness(
	result *thanosResponse,
	err error,
	notBefore time.Time,
) excludedMetricFreshness {
	if err != nil {
		return excludedMetricFreshness{
			status: thanosStatusError,
			retry:  true,
			reason: err.Error(),
		}
	}
	if result == nil {
		return excludedMetricFreshness{
			status: thanosStatusError,
			retry:  true,
			reason: "nil Thanos response",
		}
	}
	obs := excludedMetricFreshness{
		status:      result.Status,
		sampleCount: len(result.Data.Result),
	}
	if result.Status != thanosStatusSuccess {
		obs.retry = true
		obs.reason = fmt.Sprintf("query status=%s", result.Status)
		return obs
	}
	if obs.sampleCount == 0 {
		obs.reason = "valid empty vector"
		return obs
	}

	for _, ts := range result.Data.Result {
		if len(ts.Value) < 2 {
			obs.unreadable++
			continue
		}
		scrapeUnix, parseErr := parsePromTimestamp(ts.Value[1])
		if parseErr != nil {
			obs.unreadable++
			continue
		}
		// Keep fractional seconds from timestamp(); truncating to int64
		// would treat N+0.3s as equal to N and mis-label relative to notBefore.
		if !timeFromUnixFloat(scrapeUnix).Before(notBefore) {
			obs.freshCount++
		}
	}
	if obs.unreadable > 0 {
		obs.retry = true
		obs.reason = fmt.Sprintf("%d series with missing/unreadable scrape timestamps", obs.unreadable)
		return obs
	}
	if obs.freshCount > 0 {
		obs.retry = true
		obs.reason = fmt.Sprintf("%d series still scraped at/after cutoff", obs.freshCount)
		return obs
	}
	obs.reason = "all series scrape timestamps predate cutoff"
	return obs
}

// waitForMetricsPresent polls Thanos until every selector returns at least one
// valid sample, or fails after dcgmCustomMetricsAppearTimeout. Used between
// phases so custom collectors are visible before starting the next gpu-burn.
func waitForMetricsPresent(
	thanosClient *http.Client,
	thanosURL, bearerToken string,
	pollInterval time.Duration,
	metricSelectors []string,
	phase string,
) {
	ginkgo.By(fmt.Sprintf("Waiting for DCGM metrics to appear in Thanos (phase=%s)", phase))
	deadline := time.Now().Add(dcgmCustomMetricsAppearTimeout)
	for {
		missing := make([]string, 0, len(metricSelectors))
		for _, metric := range metricSelectors {
			result, err := queryThanos(thanosClient, thanosURL, bearerToken, metric)
			sampleCount := 0
			if err == nil && result != nil {
				sampleCount = len(result.Data.Result)
			}
			status := thanosStatusError
			if err == nil && result != nil {
				status = result.Status
			}
			glog.V(gpuparams.GpuLogLevel).Infof(
				"Thanos phase=%s metric=%s status=%s samples=%d",
				phase, metric, status, sampleCount)

			if err != nil || result == nil || sampleCount == 0 {
				missing = append(missing, metric)
				continue
			}
			valid := false
			for _, ts := range result.Data.Result {
				if hasValidPromSample(ts) {
					valid = true
					break
				}
			}
			if !valid {
				missing = append(missing, metric)
			}
		}
		if len(missing) == 0 {
			glog.V(gpuparams.Gpu10LogLevel).Infof(
				"All %d metric selectors present in Thanos for phase=%s", len(metricSelectors), phase)
			return
		}
		if time.Now().After(deadline) {
			ginkgo.Fail(fmt.Sprintf(
				"timed out after %s waiting for DCGM metrics phase=%s; still missing: %v",
				dcgmCustomMetricsAppearTimeout, phase, missing))
		}
		glog.V(gpuparams.GpuLogLevel).Infof(
			"Waiting %s for DCGM metrics phase=%s; still missing: %v",
			pollInterval, phase, missing)
		time.Sleep(pollInterval)
	}
}

// EnsureDefaultDCGMExporterMetricsConfig clears ClusterPolicy dcgmExporter.config.name
// so the exporter uses its image-bundled default collectors, then waits for rollout.
func EnsureDefaultDCGMExporterMetricsConfig() {
	ginkgo.By("Ensuring ClusterPolicy dcgmExporter uses default metrics (no custom ConfigMap)")
	gomega.Expect(setDCGMExporterMetricsConfigName("")).To(gomega.Succeed(),
		"failed to clear ClusterPolicy dcgmExporter.config.name")
	waitForDCGMExporterDaemonSetMetricsConfig("")
	waitForDCGMExporterDaemonSetReady()
	waitForDCGMExporterReady()
}

// sanityCheckMetricsCleanup tracks ClusterPolicy restore and whether this test
// created or only modified the dcgm-sanity-check ConfigMap. For a pre-existing
// ConfigMap, only the dcgm-metrics.csv key is recorded so restore cannot wipe
// unrelated keys added or changed while the test ran.
type sanityCheckMetricsCleanup struct {
	restoreConfigName  string
	configMapTouched   bool
	configMapCreated   bool
	hadMetricsCSVKey   bool
	originalMetricsCSV string
}

// ApplySanityCheckMetricsConfig creates or updates dcgm-sanity-check, points
// ClusterPolicy at it, and waits for the exporter DaemonSet to roll out.
// cleanup records ConfigMap ownership for later restore/delete.
func ApplySanityCheckMetricsConfig(cleanup *sanityCheckMetricsCleanup) {
	ginkgo.By(fmt.Sprintf("Creating ConfigMap %s/%s",
		nvidiagpu.NvidiaGPUNamespace, dcgmSanityCheckConfigMapName))
	created, hadCSVKey, originalCSV := ensureSanityCheckMetricsConfigMap()
	if cleanup != nil {
		cleanup.configMapTouched = true
		cleanup.configMapCreated = created
		cleanup.hadMetricsCSVKey = hadCSVKey
		cleanup.originalMetricsCSV = originalCSV
	}

	ginkgo.By(fmt.Sprintf("Patching ClusterPolicy dcgmExporter.config.name=%s",
		dcgmSanityCheckConfigMapName))
	gomega.Expect(setDCGMExporterMetricsConfigName(dcgmSanityCheckConfigMapName)).To(gomega.Succeed(),
		"failed to set ClusterPolicy dcgmExporter.config.name=%s", dcgmSanityCheckConfigMapName)
	waitForDCGMExporterDaemonSetMetricsConfig(dcgmSanityCheckConfigMapName)
	waitForDCGMExporterDaemonSetReady()
	waitForDCGMExporterReady()
}

// CleanupSanityCheckMetricsConfig restores ClusterPolicy dcgmExporter.config.name
// and undoes ConfigMap changes from this test: delete only if created here;
// otherwise restore the saved dcgm-metrics.csv key. If phase 2 never ran, the
// ConfigMap is left untouched.
//
// CSV restore (pre-existing ConfigMap) and ClusterPolicy name restore run
// independently: CSV is attempted first, then the policy update always runs,
// and both errors are reported together. That preserves pre-existing
// configuration on standalone runs even when one step fails. Deletion of a
// test-created ConfigMap still waits for DaemonSet reference/Ready checks.
func CleanupSanityCheckMetricsConfig(cleanup *sanityCheckMetricsCleanup) {
	if cleanup == nil {
		return
	}

	restoringSanityName := cleanup.restoreConfigName == dcgmSanityCheckConfigMapName
	modifiedExisting := cleanup.configMapTouched && !cleanup.configMapCreated
	createdTemporary := cleanup.configMapTouched && cleanup.configMapCreated

	ginkgo.By(fmt.Sprintf(
		"Restoring ClusterPolicy dcgmExporter.config.name=%q and cleaning up custom metrics ConfigMap",
		cleanup.restoreConfigName))

	var restoreErrs []error
	// Report CSV/policy restore errors after both attempts (and after the rest
	// of cleanup below), so a CSV failure cannot skip the policy update or the
	// reference-guarded delete of a test-created ConfigMap.
	defer func() {
		gomega.Expect(errors.Join(restoreErrs...)).ToNot(gomega.HaveOccurred(),
			"DCGM metrics cleanup failed while restoring pre-test configuration")
	}()

	// Attempt CSV restore first, but never skip the policy update if it fails.
	if modifiedExisting {
		if err := restoreSanityCheckMetricsCSVKey(
			cleanup.hadMetricsCSVKey, cleanup.originalMetricsCSV); err != nil {
			restoreErrs = append(restoreErrs, fmt.Errorf(
				"restore dcgm-metrics.csv on ConfigMap %s/%s: %w",
				nvidiagpu.NvidiaGPUNamespace, dcgmSanityCheckConfigMapName, err))
		}
	}
	if err := setDCGMExporterMetricsConfigName(cleanup.restoreConfigName); err != nil {
		restoreErrs = append(restoreErrs, fmt.Errorf(
			"restore ClusterPolicy dcgmExporter.config.name to %q: %w",
			cleanup.restoreConfigName, err))
	}

	if restoringSanityName {
		// ClusterPolicy still points at dcgm-sanity-check: remount restored CSV
		// (or leave a test-created CM in place when that is the restore target).
		if createdTemporary {
			glog.V(gpuparams.GpuLogLevel).Infof(
				"Leaving ConfigMap %s/%s in place; ClusterPolicy restores to that name",
				nvidiagpu.NvidiaGPUNamespace, dcgmSanityCheckConfigMapName)
		}
		waitForDCGMExporterDaemonSetMetricsConfig(cleanup.restoreConfigName)
		if modifiedExisting {
			restartDCGMExporterDaemonSet()
		}
		waitForDCGMExporterDaemonSetReady()
	} else {
		// Different original name: wait for the exporter to drop the sanity
		// ConfigMap reference (and become Ready) before deleting a temporary CM.
		waitForDCGMExporterDaemonSetMetricsConfig(cleanup.restoreConfigName)
		waitForDCGMExporterDaemonSetReady()
		if createdTemporary {
			if err := deleteSanityCheckMetricsConfigMapIfUnreferenced(); err != nil {
				restoreErrs = append(restoreErrs, err)
			}
		}
	}

	waitForDCGMExporterReady()
}

// deleteSanityCheckMetricsConfigMapIfUnreferenced deletes the sanity ConfigMap
// only when neither ClusterPolicy nor the exporter DaemonSet template still
// mounts that name. Returns an error when the DaemonSet reference check cannot
// be confirmed; the ConfigMap is left in place in that case.
func deleteSanityCheckMetricsConfigMapIfUnreferenced() error {
	if currentDCGMExporterMetricsConfigName() == dcgmSanityCheckConfigMapName {
		glog.V(gpuparams.GpuLogLevel).Infof(
			"Skipping delete of ConfigMap %s/%s; ClusterPolicy still references it",
			nvidiagpu.NvidiaGPUNamespace, dcgmSanityCheckConfigMapName)
		return nil
	}

	ds, err := inittools.APIClient.DaemonSets(nvidiagpu.NvidiaGPUNamespace).
		Get(context.TODO(), dcgmExporterDaemonSet, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf(
			"get DaemonSet %s/%s to confirm ConfigMap %s is unreferenced before delete: %w",
			nvidiagpu.NvidiaGPUNamespace, dcgmExporterDaemonSet, dcgmSanityCheckConfigMapName, err)
	}
	if daemonSetReflectsMetricsConfigName(ds.Spec.Template.Spec.Volumes, dcgmSanityCheckConfigMapName) {
		glog.V(gpuparams.GpuLogLevel).Infof(
			"Skipping delete of ConfigMap %s/%s; DaemonSet template still references it",
			nvidiagpu.NvidiaGPUNamespace, dcgmSanityCheckConfigMapName)
		return nil
	}

	delErr := inittools.APIClient.K8sClient.CoreV1().ConfigMaps(nvidiagpu.NvidiaGPUNamespace).
		Delete(context.TODO(), dcgmSanityCheckConfigMapName, metav1.DeleteOptions{})
	if delErr != nil && !apierrors.IsNotFound(delErr) {
		return fmt.Errorf("delete ConfigMap %s/%s: %w",
			nvidiagpu.NvidiaGPUNamespace, dcgmSanityCheckConfigMapName, delErr)
	}
	return nil
}

// restartDCGMExporterDaemonSet triggers a rollout restart so pods remount ConfigMap data.
func restartDCGMExporterDaemonSet() {
	ginkgo.By(fmt.Sprintf("Restarting DaemonSet %s/%s to remount restored metrics ConfigMap",
		nvidiagpu.NvidiaGPUNamespace, dcgmExporterDaemonSet))

	patch := fmt.Appendf(nil,
		`{"spec":{"template":{"metadata":{"annotations":{"kubectl.kubernetes.io/restartedAt":"%s"}}}}}`,
		time.Now().Format(time.RFC3339))
	_, err := inittools.APIClient.DaemonSets(nvidiagpu.NvidiaGPUNamespace).Patch(
		context.TODO(), dcgmExporterDaemonSet, types.StrategicMergePatchType, patch, metav1.PatchOptions{})
	gomega.Expect(err).ToNot(gomega.HaveOccurred(),
		"failed to rollout-restart DaemonSet %s/%s: %v",
		nvidiagpu.NvidiaGPUNamespace, dcgmExporterDaemonSet, err)
}

// currentDCGMExporterMetricsConfigName returns ClusterPolicy dcgmExporter.config.name,
// or "" when MetricsConfig is unset / empty (image-bundled defaults).
func currentDCGMExporterMetricsConfigName() string {
	cp, err := nvidiagpu.Pull(inittools.APIClient, nvidiagpu.ClusterPolicyName)
	gomega.Expect(err).ToNot(gomega.HaveOccurred(),
		"failed to pull ClusterPolicy %q", nvidiagpu.ClusterPolicyName)
	gomega.Expect(cp.Definition).ToNot(gomega.BeNil(), "ClusterPolicy definition is nil")

	if cp.Definition.Spec.DCGMExporter.MetricsConfig == nil {
		return ""
	}
	return cp.Definition.Spec.DCGMExporter.MetricsConfig.Name
}

// ensureSanityCheckMetricsConfigMap creates or updates the sanity ConfigMap.
// created is true when this call created it. For a pre-existing ConfigMap,
// hadMetricsCSVKey / originalMetricsCSV record only the dcgm-metrics.csv key
// so cleanup can restore or delete that key without touching unrelated data.
func ensureSanityCheckMetricsConfigMap() (created, hadMetricsCSVKey bool, originalMetricsCSV string) {
	cmClient := inittools.APIClient.K8sClient.CoreV1().ConfigMaps(nvidiagpu.NvidiaGPUNamespace)
	existing, getErr := cmClient.Get(context.TODO(), dcgmSanityCheckConfigMapName, metav1.GetOptions{})
	if apierrors.IsNotFound(getErr) {
		cm := &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{
				Name:      dcgmSanityCheckConfigMapName,
				Namespace: nvidiagpu.NvidiaGPUNamespace,
			},
			Data: map[string]string{
				dcgmMetricsCSVKey: dcgmSanityCheckMetricsCSV,
			},
		}
		_, err := cmClient.Create(context.TODO(), cm, metav1.CreateOptions{})
		gomega.Expect(err).ToNot(gomega.HaveOccurred(),
			"failed to create ConfigMap %s/%s: %v",
			nvidiagpu.NvidiaGPUNamespace, dcgmSanityCheckConfigMapName, err)
		return true, false, ""
	}
	gomega.Expect(getErr).ToNot(gomega.HaveOccurred(),
		"failed to get ConfigMap %s/%s: %v",
		nvidiagpu.NvidiaGPUNamespace, dcgmSanityCheckConfigMapName, getErr)

	if existing.Data != nil {
		if val, ok := existing.Data[dcgmMetricsCSVKey]; ok {
			hadMetricsCSVKey = true
			originalMetricsCSV = val
		}
	}
	if existing.Data == nil {
		existing.Data = map[string]string{}
	}
	existing.Data[dcgmMetricsCSVKey] = dcgmSanityCheckMetricsCSV
	_, err := cmClient.Update(context.TODO(), existing, metav1.UpdateOptions{})
	gomega.Expect(err).ToNot(gomega.HaveOccurred(),
		"failed to update ConfigMap %s/%s: %v",
		nvidiagpu.NvidiaGPUNamespace, dcgmSanityCheckConfigMapName, err)
	return false, hadMetricsCSVKey, originalMetricsCSV
}

// restoreSanityCheckMetricsCSVKey updates only dcgm-metrics.csv on the latest
// ConfigMap object: restore the original value if the key existed, otherwise
// delete the key. All other data keys are left untouched. Missing ConfigMap is
// treated as already cleaned up (nil error).
func restoreSanityCheckMetricsCSVKey(hadMetricsCSVKey bool, originalMetricsCSV string) error {
	cmClient := inittools.APIClient.K8sClient.CoreV1().ConfigMaps(nvidiagpu.NvidiaGPUNamespace)
	existing, getErr := cmClient.Get(context.TODO(), dcgmSanityCheckConfigMapName, metav1.GetOptions{})
	if apierrors.IsNotFound(getErr) {
		glog.V(gpuparams.GpuLogLevel).Infof(
			"ConfigMap %s/%s missing during restore; skipping data restore",
			nvidiagpu.NvidiaGPUNamespace, dcgmSanityCheckConfigMapName)
		return nil
	}
	if getErr != nil {
		return fmt.Errorf("get ConfigMap %s/%s: %w",
			nvidiagpu.NvidiaGPUNamespace, dcgmSanityCheckConfigMapName, getErr)
	}

	if existing.Data == nil {
		existing.Data = map[string]string{}
	}
	if hadMetricsCSVKey {
		existing.Data[dcgmMetricsCSVKey] = originalMetricsCSV
	} else {
		delete(existing.Data, dcgmMetricsCSVKey)
	}
	_, err := cmClient.Update(context.TODO(), existing, metav1.UpdateOptions{})
	if err != nil {
		return fmt.Errorf("update ConfigMap %s/%s key %s: %w",
			nvidiagpu.NvidiaGPUNamespace, dcgmSanityCheckConfigMapName, dcgmMetricsCSVKey, err)
	}
	glog.V(gpuparams.Gpu10LogLevel).Infof(
		"Restored ConfigMap %s/%s key %s (hadKey=%v); preserved unrelated keys",
		nvidiagpu.NvidiaGPUNamespace, dcgmSanityCheckConfigMapName, dcgmMetricsCSVKey, hadMetricsCSVKey)
	return nil
}

func setDCGMExporterMetricsConfigName(name string) error {
	cp, err := nvidiagpu.Pull(inittools.APIClient, nvidiagpu.ClusterPolicyName)
	if err != nil {
		return fmt.Errorf("pull ClusterPolicy %q: %w", nvidiagpu.ClusterPolicyName, err)
	}
	if cp.Definition == nil {
		return fmt.Errorf("ClusterPolicy %q definition is nil", nvidiagpu.ClusterPolicyName)
	}

	if cp.Definition.Spec.DCGMExporter.MetricsConfig == nil {
		cp.Definition.Spec.DCGMExporter.MetricsConfig = &nvidiagpuv1.DCGMExporterMetricsConfig{}
	}
	cp.Definition.Spec.DCGMExporter.MetricsConfig.Name = name

	_, err = cp.Update(false)
	if err != nil {
		return fmt.Errorf("update ClusterPolicy dcgmExporter.config.name to %q: %w", name, err)
	}
	glog.V(gpuparams.Gpu10LogLevel).Infof(
		"ClusterPolicy dcgmExporter.config.name set to %q", name)
	return nil
}

// waitForDCGMExporterDaemonSetMetricsConfig waits until the exporter DaemonSet
// pod template reflects expectedConfigName: a metrics-config volume whose
// ConfigMap name matches, or no metrics-config volume when expectedConfigName
// is empty (image-bundled defaults). This must run before DaemonSetReady so we
// do not accept a still-ready previous revision.
func waitForDCGMExporterDaemonSetMetricsConfig(expectedConfigName string) {
	ginkgo.By(fmt.Sprintf(
		"Waiting for DaemonSet %s/%s template to reference metrics ConfigMap %q",
		nvidiagpu.NvidiaGPUNamespace, dcgmExporterDaemonSet, expectedConfigName))

	err := apiwait.PollUntilContextTimeout(
		context.TODO(), dcgmExporterDSReadyInterval, dcgmExporterDSReadyTimeout, true,
		func(ctx context.Context) (bool, error) {
			ds, getErr := inittools.APIClient.DaemonSets(nvidiagpu.NvidiaGPUNamespace).
				Get(ctx, dcgmExporterDaemonSet, metav1.GetOptions{})
			if getErr != nil {
				glog.V(gpuparams.GpuLogLevel).Infof(
					"DaemonSet %s/%s get error while waiting for metrics config %q: %v",
					nvidiagpu.NvidiaGPUNamespace, dcgmExporterDaemonSet, expectedConfigName, getErr)
				return false, nil
			}
			if daemonSetReflectsMetricsConfigName(ds.Spec.Template.Spec.Volumes, expectedConfigName) {
				return true, nil
			}
			glog.V(gpuparams.GpuLogLevel).Infof(
				"DaemonSet %s/%s template does not yet reference metrics ConfigMap %q",
				nvidiagpu.NvidiaGPUNamespace, dcgmExporterDaemonSet, expectedConfigName)
			return false, nil
		})
	gomega.Expect(err).ToNot(gomega.HaveOccurred(),
		"DaemonSet %s/%s did not reference metrics ConfigMap %q within %s: %v",
		nvidiagpu.NvidiaGPUNamespace, dcgmExporterDaemonSet, expectedConfigName,
		dcgmExporterDSReadyTimeout, err)
}

// daemonSetReflectsMetricsConfigName reports whether volumes match the GPU
// Operator custom-metrics mount for expectedConfigName.
func daemonSetReflectsMetricsConfigName(volumes []corev1.Volume, expectedConfigName string) bool {
	mountedConfigName := ""
	for i := range volumes {
		vol := &volumes[i]
		if vol.Name != dcgmMetricsConfigVolumeName {
			continue
		}
		if vol.ConfigMap != nil {
			mountedConfigName = vol.ConfigMap.Name
		}
		break
	}
	return mountedConfigName == expectedConfigName
}

func waitForDCGMExporterDaemonSetReady() {
	ginkgo.By(fmt.Sprintf("Waiting for DaemonSet %s/%s to be ready",
		nvidiagpu.NvidiaGPUNamespace, dcgmExporterDaemonSet))
	err := wait.DaemonSetReady(inittools.APIClient, dcgmExporterDaemonSet, nvidiagpu.NvidiaGPUNamespace,
		dcgmExporterDSReadyInterval, dcgmExporterDSReadyTimeout)
	gomega.Expect(err).ToNot(gomega.HaveOccurred(),
		"DaemonSet %s/%s did not become ready: %v",
		nvidiagpu.NvidiaGPUNamespace, dcgmExporterDaemonSet, err)
}

// compareTempFreshness queries timestamp(<temp metric>) and compares the numeric
// sample value for one stable GPU series across rounds. Series identity is the
// full label set; each sample is compared only to the previous sample from that
// same series. Instant-vector Value[0] is evaluation time and is intentionally
// not used for freshness.
//
// If the tracked series disappears (for example after an exporter pod restart
// changes pod/instance labels), the baseline is abandoned without adopting
// another series in the same round. A later round may lock onto a replacement
// series and establish a new baseline; that first sample is never compared to
// the previous series' timestamp.
func compareTempFreshness(
	client *http.Client,
	thanosURL, bearerToken, tempFreshnessQuery string,
	stableSeriesKey *string,
	prevTimestamp *float64,
	havePrev *bool,
) bool {
	if tempFreshnessQuery == "" {
		tempFreshnessQuery = tempTimestampQuery
	}
	result, err := queryThanos(client, thanosURL, bearerToken, tempFreshnessQuery)
	if err != nil {
		// Keep the baseline: a failed query is not evidence the series is gone.
		glog.V(gpuparams.GpuLogLevel).Infof(
			"Thanos timestamp() query failed (missing freshness observation): %v", err)
		return false
	}
	if result == nil {
		glog.V(gpuparams.GpuLogLevel).Infof(
			"Thanos timestamp() query returned a nil response (missing freshness observation)")
		return false
	}
	if len(result.Data.Result) == 0 {
		// A successful empty instant vector means the tracked series is gone.
		// Drop the baseline so the next non-empty result can lock on immediately.
		// Other empty shapes (and query errors above) keep the previous baseline.
		if successfulEmptyInstantVector(result) && (*havePrev || *stableSeriesKey != "") {
			glog.V(gpuparams.Gpu10LogLevel).Infof(
				"Thanos timestamp() returned a valid empty vector; clearing GPU temp baseline %q",
				*stableSeriesKey)
			abandonTempSeriesBaseline(stableSeriesKey, prevTimestamp, havePrev)
		} else {
			glog.V(gpuparams.GpuLogLevel).Infof(
				"Thanos timestamp() query returned no time series (missing freshness observation)")
		}
		return false
	}

	ts, key := pickStableTempSeries(result.Data.Result, *stableSeriesKey)
	if ts == nil {
		if *stableSeriesKey != "" {
			glog.V(gpuparams.Gpu10LogLevel).Infof(
				"tracked GPU temp series %q missing this round (possible exporter restart); "+
					"abandoning baseline without adopting a different series",
				*stableSeriesKey)
			abandonTempSeriesBaseline(stableSeriesKey, prevTimestamp, havePrev)
		} else {
			glog.V(gpuparams.Gpu10LogLevel).Infof(
				"no GPU temp series available in timestamp() result this round")
		}
		return false
	}
	if *stableSeriesKey == "" {
		*stableSeriesKey = key
		glog.V(gpuparams.GpuLogLevel).Infof(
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
		glog.V(gpuparams.Gpu100LogLevel).Infof(
			"GPU temp baseline scrape time=%s age=%v series=%q (waiting for next round to compare)",
			when, age, *stableSeriesKey)
		return false
	}

	prevWhen := time.Unix(int64(*prevTimestamp), 0).Format(time.RFC3339)
	switch {
	case sampleTime > *prevTimestamp:
		*prevTimestamp = sampleTime
		glog.V(gpuparams.GpuLogLevel).Infof("%s",
			colorLog(colorGreen+colorBold,
				fmt.Sprintf("GPU temp scrape timestamp advanced: prev=%s current=%s age=%v series=%q",
					prevWhen, when, age, *stableSeriesKey)))
		return true
	case sampleTime == *prevTimestamp:
		glog.V(gpuparams.Gpu100LogLevel).Infof(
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

// successfulEmptyInstantVector reports a Thanos success with no samples and an
// instant-query result type (vector, or empty resultType allowed for empty results).
func successfulEmptyInstantVector(result *thanosResponse) bool {
	if result == nil || result.Status != thanosStatusSuccess || len(result.Data.Result) != 0 {
		return false
	}
	switch result.Data.ResultType {
	case "", thanosResultTypeVector:
		return true
	default:
		return false
	}
}

func abandonTempSeriesBaseline(stableSeriesKey *string, prevTimestamp *float64, havePrev *bool) {
	*stableSeriesKey = ""
	*prevTimestamp = 0
	*havePrev = false
}

// pickStableTempSeries returns the series matching preferredKey (full label-set
// key). With an empty preferredKey it locks onto the lexicographically smallest
// key so the initial choice is stable across Prometheus result orderings.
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
	bestIdx := 0
	bestKey := tempSeriesKey(results[0].Metric)
	for i := 1; i < len(results); i++ {
		key := tempSeriesKey(results[i].Metric)
		if key < bestKey {
			bestIdx = i
			bestKey = key
		}
	}
	return &results[bestIdx], bestKey
}

// tempSeriesKey identifies a Prometheus series by its full label set with
// sorted keys so map iteration order cannot collide distinct series. Keys and
// values are quoted so delimiter characters inside a value (e.g. "," or "=")
// cannot make two different label sets produce the same string.
func tempSeriesKey(labels map[string]string) string {
	if len(labels) == 0 {
		return ""
	}
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, strconv.Quote(k)+"="+strconv.Quote(labels[k]))
	}
	return strings.Join(parts, ",")
}

// requireNVIDIADCGMDashboard ensures the official NVIDIA DCGM OpenShift console
// dashboard ConfigMap exists (creating it when absent), is labeled for the
// console, and contains valid dashboard JSON under at least one data key.
func requireNVIDIADCGMDashboard() {
	matched := findNVIDIADCGMDashboard()
	if matched == nil || !dashboardConfigMapPopulated(matched) {
		ginkgo.By(fmt.Sprintf("Creating NVIDIA DCGM dashboard ConfigMap %s/%s",
			dashboardConfigNamespace, dcgmDashboardConfigMap))
		ensureNVIDIADCGMDashboardConfigMap()
		matched = findNVIDIADCGMDashboard()
	}

	gomega.Expect(matched).ToNot(gomega.BeNil(),
		"NVIDIA DCGM dashboard ConfigMap %q not found with label %s after ensure "+
			"(expected in namespace %q)",
		dcgmDashboardConfigMap, consoleDashboardLabel, dashboardConfigNamespace)
	gomega.Expect(dashboardConfigMapPopulated(matched)).To(gomega.BeTrue(),
		"DCGM dashboard ConfigMap %s/%s has no data key with valid dashboard JSON",
		matched.Namespace, matched.Name)

	validKeys := 0
	for key, val := range matched.Data {
		if isValidDashboardJSON(val) {
			validKeys++
			glog.V(gpuparams.GpuLogLevel).Infof(
				"DCGM dashboard ConfigMap %s/%s has valid dashboard JSON under key %q (%d bytes)",
				matched.Namespace, matched.Name, key, len(val))
		}
	}
	glog.V(gpuparams.Gpu10LogLevel).Infof("%s",
		colorLog(colorGreen+colorBold,
			fmt.Sprintf("NVIDIA DCGM console dashboard ConfigMap present: %s/%s (%d valid dashboard key(s))",
				matched.Namespace, matched.Name, validKeys)))
}

func findNVIDIADCGMDashboard() *corev1.ConfigMap {
	// Scope to dashboardConfigNamespace only; alternate DCGM dashboard names
	// and data keys are still accepted within that namespace.
	cms, err := inittools.APIClient.K8sClient.CoreV1().ConfigMaps(dashboardConfigNamespace).List(
		context.TODO(), metav1.ListOptions{LabelSelector: consoleDashboardLabel})
	gomega.Expect(err).ToNot(gomega.HaveOccurred(),
		"failed to list ConfigMaps with label %s in namespace %s",
		consoleDashboardLabel, dashboardConfigNamespace)

	var (
		populatedCanonical *corev1.ConfigMap
		populatedOther     *corev1.ConfigMap
		emptyMatch         *corev1.ConfigMap
	)

	for i := range cms.Items {
		cm := &cms.Items[i]
		nameLower := strings.ToLower(cm.Name)
		if cm.Name != dcgmDashboardConfigMap && !strings.Contains(nameLower, "dcgm") {
			continue
		}
		if dashboardConfigMapPopulated(cm) {
			if cm.Name == dcgmDashboardConfigMap && populatedCanonical == nil {
				populatedCanonical = cm
			} else if populatedOther == nil {
				populatedOther = cm
			}
			continue
		}
		if emptyMatch == nil {
			emptyMatch = cm
		}
	}

	// Prefer a populated canonical dashboard, then any other populated DCGM
	// dashboard. Keep an empty match only as a last resort so require*() can
	// repair it — an empty hit must not hide a dashboard created during setup.
	if populatedCanonical != nil {
		return populatedCanonical
	}
	if populatedOther != nil {
		return populatedOther
	}
	return emptyMatch
}

// dashboardConfigMapPopulated reports whether any ConfigMap data value is valid
// Grafana/OpenShift dashboard JSON. The key name is intentionally unrestricted
// so alternate legitimate dashboard ConfigMaps are accepted.
func dashboardConfigMapPopulated(cm *corev1.ConfigMap) bool {
	if cm == nil || len(cm.Data) == 0 {
		return false
	}
	for _, val := range cm.Data {
		if isValidDashboardJSON(val) {
			return true
		}
	}
	return false
}

// isValidDashboardJSON reports whether content is a JSON object that looks like
// a Grafana dashboard (or a wrapper containing one), not merely nonempty text.
// Recognized fields must have valid types: panels as an array, title as a
// string, schemaVersion as a number.
func isValidDashboardJSON(content string) bool {
	content = strings.TrimSpace(content)
	if content == "" {
		return false
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal([]byte(content), &obj); err != nil || len(obj) == 0 {
		return false
	}
	if hasValidDashboardFields(obj) {
		return true
	}
	raw, ok := obj["dashboard"]
	if !ok {
		return false
	}
	var nested map[string]json.RawMessage
	if err := json.Unmarshal(raw, &nested); err != nil {
		return false
	}
	return hasValidDashboardFields(nested)
}

// hasValidDashboardFields reports whether obj has a typed panels array, or both
// a string title and numeric schemaVersion.
func hasValidDashboardFields(obj map[string]json.RawMessage) bool {
	if raw, ok := obj["panels"]; ok && jsonRawIsArray(raw) {
		return true
	}
	title, hasTitle := obj["title"]
	schema, hasSchema := obj["schemaVersion"]
	return hasTitle && hasSchema && jsonRawIsString(title) && jsonRawIsNumber(schema)
}

func jsonRawIsArray(raw json.RawMessage) bool {
	raw = json.RawMessage(strings.TrimSpace(string(raw)))
	return len(raw) > 0 && raw[0] == '['
}

func jsonRawIsString(raw json.RawMessage) bool {
	raw = json.RawMessage(strings.TrimSpace(string(raw)))
	// encoding/json treats JSON null as a valid empty string; reject it.
	if len(raw) == 0 || raw[0] != '"' {
		return false
	}
	var s string
	return json.Unmarshal(raw, &s) == nil
}

func jsonRawIsNumber(raw json.RawMessage) bool {
	raw = json.RawMessage(strings.TrimSpace(string(raw)))
	// json.Number accepts JSON null (as "") and quoted numeric strings.
	if len(raw) == 0 || raw[0] == '"' {
		return false
	}
	var n json.Number
	if err := json.Unmarshal(raw, &n); err != nil || n == "" {
		return false
	}
	return true
}

// ensureNVIDIADCGMDashboardConfigMap creates or repairs the official dashboard
// ConfigMap in openshift-config-managed per NVIDIA OpenShift docs. Reads the
// canonical ConfigMap first: when it already holds valid dashboard JSON, that
// content is preserved and only the console dashboard label is added/repaired.
// JSON is downloaded only when the ConfigMap is missing or has no valid
// dashboard content.
func ensureNVIDIADCGMDashboardConfigMap() {
	cmClient := inittools.APIClient.K8sClient.CoreV1().ConfigMaps(dashboardConfigNamespace)
	existing, getErr := cmClient.Get(context.TODO(), dcgmDashboardConfigMap, metav1.GetOptions{})
	if apierrors.IsNotFound(getErr) {
		dashboardJSON := mustFetchDCGMDashboardJSON()
		cm := &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{
				Name:      dcgmDashboardConfigMap,
				Namespace: dashboardConfigNamespace,
				Labels: map[string]string{
					consoleDashboardLabelKey: consoleDashboardLabelValue,
				},
			},
			Data: map[string]string{
				dcgmDashboardDataKey: dashboardJSON,
			},
		}
		_, err := cmClient.Create(context.TODO(), cm, metav1.CreateOptions{})
		gomega.Expect(err).ToNot(gomega.HaveOccurred(),
			"failed to create ConfigMap %s/%s: %v", dashboardConfigNamespace, dcgmDashboardConfigMap, err)
		glog.V(gpuparams.Gpu10LogLevel).Infof(
			"Created DCGM dashboard ConfigMap %s/%s", dashboardConfigNamespace, dcgmDashboardConfigMap)
		return
	}
	gomega.Expect(getErr).ToNot(gomega.HaveOccurred(),
		"failed to get ConfigMap %s/%s: %v", dashboardConfigNamespace, dcgmDashboardConfigMap, getErr)

	contentOK := dashboardConfigMapPopulated(existing)
	labelOK := existing.Labels != nil && existing.Labels[consoleDashboardLabelKey] == consoleDashboardLabelValue
	if contentOK && labelOK {
		glog.V(gpuparams.Gpu10LogLevel).Infof(
			"DCGM dashboard ConfigMap %s/%s already has valid content and console label; leaving unchanged",
			dashboardConfigNamespace, dcgmDashboardConfigMap)
		return
	}

	if !contentOK {
		if existing.Data == nil {
			existing.Data = map[string]string{}
		}
		existing.Data[dcgmDashboardDataKey] = mustFetchDCGMDashboardJSON()
	} else {
		glog.V(gpuparams.GpuLogLevel).Infof(
			"Preserving existing valid dashboard JSON on ConfigMap %s/%s; repairing console label only",
			dashboardConfigNamespace, dcgmDashboardConfigMap)
	}
	if existing.Labels == nil {
		existing.Labels = map[string]string{}
	}
	existing.Labels[consoleDashboardLabelKey] = consoleDashboardLabelValue
	_, err := cmClient.Update(context.TODO(), existing, metav1.UpdateOptions{})
	gomega.Expect(err).ToNot(gomega.HaveOccurred(),
		"failed to update ConfigMap %s/%s: %v", dashboardConfigNamespace, dcgmDashboardConfigMap, err)
	glog.V(gpuparams.Gpu10LogLevel).Infof(
		"Updated DCGM dashboard ConfigMap %s/%s (contentRepaired=%v labelRepaired=%v)",
		dashboardConfigNamespace, dcgmDashboardConfigMap, !contentOK, !labelOK)
}

func mustFetchDCGMDashboardJSON() string {
	dashboardJSON, err := fetchDCGMDashboardJSON()
	gomega.Expect(err).ToNot(gomega.HaveOccurred(),
		"failed to download NVIDIA DCGM dashboard JSON from %s: %v", dcgmDashboardJSONURL, err)
	gomega.Expect(isValidDashboardJSON(dashboardJSON)).To(gomega.BeTrue(),
		"downloaded NVIDIA DCGM dashboard JSON from %s is not valid dashboard JSON",
		dcgmDashboardJSONURL)
	return dashboardJSON
}

func fetchDCGMDashboardJSON() (string, error) {
	client := &http.Client{Timeout: 60 * time.Second}
	resp, err := client.Get(dcgmDashboardJSONURL)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
		return "", fmt.Errorf("dashboard download HTTP %d from %s", resp.StatusCode, dcgmDashboardJSONURL)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}
	glog.V(gpuparams.Gpu10LogLevel).Infof(
		"Downloaded DCGM dashboard JSON status=%d bytes=%d", resp.StatusCode, len(body))
	return string(body), nil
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

// metricsRBACCleanup tracks run-specific SA/CRB names and whether this run
// created them, so cleanup deletes only our resources (including a SA left
// behind if CRB creation fails).
type metricsRBACCleanup struct {
	saName     string
	crbName    string
	saCreated  bool
	crbCreated bool
	saUID      types.UID
	crbUID     types.UID
}

func newMetricsRBACNames() (saName, crbName string) {
	suffix := fmt.Sprintf("%d-%d", time.Now().UnixNano(), ginkgo.GinkgoParallelProcess())
	return saNamePrefix + "-" + suffix, crbNamePrefix + "-" + suffix
}

func createMetricsRBAC() (*metricsRBACCleanup, error) {
	saName, crbName := newMetricsRBACNames()
	cleanup := &metricsRBACCleanup{saName: saName, crbName: crbName}

	ginkgo.By(fmt.Sprintf("Creating ServiceAccount %s for metrics access", saName))
	sa := &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{
			Name:      saName,
			Namespace: nvidiagpu.NvidiaGPUNamespace,
		},
	}
	createdSA, err := inittools.APIClient.ServiceAccounts(nvidiagpu.NvidiaGPUNamespace).
		Create(context.TODO(), sa, metav1.CreateOptions{})
	if err != nil {
		// Unique names should not collide; do not adopt a pre-existing SA.
		return cleanup, fmt.Errorf("ServiceAccount create failed: %w", err)
	}
	cleanup.saCreated = true
	cleanup.saUID = createdSA.UID
	glog.V(gpuparams.GpuLogLevel).Infof("Created ServiceAccount %s uid=%s", saName, createdSA.UID)

	ginkgo.By(fmt.Sprintf("Creating ClusterRoleBinding %s for cluster-monitoring-view", crbName))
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
	createdCRB, err := inittools.APIClient.K8sClient.RbacV1().ClusterRoleBindings().
		Create(context.TODO(), crb, metav1.CreateOptions{})
	if err != nil {
		// Keep cleanup.saCreated so DeferCleanup still removes the SA.
		return cleanup, fmt.Errorf("ClusterRoleBinding create failed: %w", err)
	}
	cleanup.crbCreated = true
	cleanup.crbUID = createdCRB.UID
	glog.V(gpuparams.GpuLogLevel).Infof("Created ClusterRoleBinding %s uid=%s", crbName, createdCRB.UID)
	return cleanup, nil
}

func createMetricsBearerToken(saName string) (string, error) {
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

func cleanupMetricsRBAC(cleanup *metricsRBACCleanup) {
	if cleanup == nil {
		return
	}
	ginkgo.By("Cleaning up DCGM metrics RBAC resources created by this run")

	// Attempt both deletions independently, then report combined failures.
	// NotFound is treated as success inside the helpers.
	var errs []error
	if cleanup.crbCreated {
		if err := deleteClusterRoleBindingIfUIDMatches(cleanup.crbName, cleanup.crbUID); err != nil {
			errs = append(errs, fmt.Errorf("ClusterRoleBinding %s: %w", cleanup.crbName, err))
		}
	}
	if cleanup.saCreated {
		if err := deleteServiceAccountIfUIDMatches(
			nvidiagpu.NvidiaGPUNamespace, cleanup.saName, cleanup.saUID); err != nil {
			errs = append(errs, fmt.Errorf("ServiceAccount %s/%s: %w",
				nvidiagpu.NvidiaGPUNamespace, cleanup.saName, err))
		}
	}
	gomega.Expect(errors.Join(errs...)).ToNot(gomega.HaveOccurred(),
		"failed to clean up DCGM metrics RBAC resources created by this run")
}

func deleteClusterRoleBindingIfUIDMatches(name string, uid types.UID) error {
	current, err := inittools.APIClient.K8sClient.RbacV1().ClusterRoleBindings().
		Get(context.TODO(), name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if current.UID != uid {
		glog.V(gpuparams.GpuLogLevel).Infof(
			"Skipping delete of ClusterRoleBinding %s: uid %s != created uid %s",
			name, current.UID, uid)
		return nil
	}
	err = inittools.APIClient.K8sClient.RbacV1().ClusterRoleBindings().
		Delete(context.TODO(), name, metav1.DeleteOptions{
			Preconditions: &metav1.Preconditions{UID: &uid},
		})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

func deleteServiceAccountIfUIDMatches(namespace, name string, uid types.UID) error {
	current, err := inittools.APIClient.ServiceAccounts(namespace).
		Get(context.TODO(), name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if current.UID != uid {
		glog.V(gpuparams.GpuLogLevel).Infof(
			"Skipping delete of ServiceAccount %s/%s: uid %s != created uid %s",
			namespace, name, current.UID, uid)
		return nil
	}
	err = inittools.APIClient.ServiceAccounts(namespace).
		Delete(context.TODO(), name, metav1.DeleteOptions{
			Preconditions: &metav1.Preconditions{UID: &uid},
		})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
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

// newThanosTLSConfig starts from the runner's system trust roots and appends
// any usable OpenShift monitoring/service/ingress CA ConfigMap bundles as
// additional roots. Missing bundles do not block client creation; certificate
// chain and hostname verification remain enabled for the TLS handshake.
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
	if len(loadErrs) > 0 {
		glog.V(gpuparams.GpuLogLevel).Infof(
			"OpenShift CA bundles unavailable or unusable (loaded=%d; continuing with system roots plus any loaded bundles): %v",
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

	// partial_response=false: fail the request if any store is unavailable instead
	// of returning a partial success that could hide missing series.
	query := url.Values{
		"query":            {metricName},
		"partial_response": {"false"},
	}
	reqURL := fmt.Sprintf("%s/api/v1/query?%s", baseURL, query.Encode())
	glog.V(gpuparams.GpuLogLevel).Infof("GET metric=%s partial_response=false", metricName)

	req, err := http.NewRequest(http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("thanos query failed for metric %s: %w", metricName, err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			glog.V(gpuparams.GpuLogLevel).Infof("Thanos response body close failed: %v", closeErr)
		}
	}()

	body, readErr := io.ReadAll(resp.Body)
	if readErr != nil {
		return nil, fmt.Errorf("failed to read Thanos response for metric %s: %w", metricName, readErr)
	}
	glog.V(gpuparams.Gpu100LogLevel).Infof(
		"Thanos metric=%s HTTP status=%d bytes=%d", metricName, resp.StatusCode, len(body))

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("thanos metric=%s HTTP status=%d bytes=%d",
			metricName, resp.StatusCode, len(body))
	}

	var result thanosResponse
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, fmt.Errorf("failed to decode Thanos response for metric %s (bytes=%d): %w",
			metricName, len(body), err)
	}
	if result.Status != thanosStatusSuccess {
		return nil, fmt.Errorf("thanos metric=%s query status=%s samples=%d",
			metricName, result.Status, len(result.Data.Result))
	}
	// Treat store warnings / unexpected result types as invalid so callers retry
	// instead of interpreting incomplete data as "no series" / "not fresh".
	if len(result.Warnings) > 0 {
		return nil, fmt.Errorf("thanos metric=%s returned warnings (partial or incomplete data): %v",
			metricName, result.Warnings)
	}
	switch result.Data.ResultType {
	case "", thanosResultTypeVector, thanosResultTypeMatrix:
		// Instant queries use vector; allow empty ResultType with an empty result.
		if result.Data.ResultType == "" && len(result.Data.Result) > 0 {
			return nil, fmt.Errorf("thanos metric=%s missing resultType with %d samples",
				metricName, len(result.Data.Result))
		}
	default:
		return nil, fmt.Errorf("thanos metric=%s unexpected resultType=%q samples=%d",
			metricName, result.Data.ResultType, len(result.Data.Result))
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

// timeFromUnixFloat converts a Prometheus/Thanos unix timestamp (seconds with
// optional fraction) to time.Time without dropping subsecond precision.
func timeFromUnixFloat(unixSec float64) time.Time {
	return time.Unix(0, int64(unixSec*float64(time.Second)))
}
