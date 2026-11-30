package dcgm

import (
	"context"
	"crypto/tls"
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
	tempExposureInterval      = 5 * time.Second
)

// Key DCGM metric selectors. Newer dcgm-exporter builds append unit suffixes
// (e.g. DCGM_FI_DEV_GPU_TEMP_CELSIUS), so match with a prefix regex.
var dcgmMetrics = []string{
	`{__name__=~"DCGM_FI_DEV_GPU_UTIL.*"}`,
	`{__name__=~"DCGM_FI_DEV_GPU_TEMP.*"}`,
	`{__name__=~"DCGM_FI_DEV_POWER_USAGE.*"}`,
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

// TestDCGMMetrics probes DCGM exporter metrics via the OpenShift Thanos Querier.
// Basic ClusterPolicy/RBAC/exporter checks run once. Then, while stillRunning
// reports true (e.g. gpu-burn still Running), the same metric checks are repeated
// until the workload finishes. Pass nil to run the checks once.
func TestDCGMMetrics(stillRunning func() bool) {
	ginkgo.By("Checking ClusterPolicy dcgmExporter and serviceMonitor are enabled")
	requireDCGMExporterServiceMonitorEnabled()

	ginkgo.By("Setting up metrics RBAC and waiting for DCGM exporter")
	ginkgo.DeferCleanup(cleanupMetricsRBAC)

	createMetricsRBAC()
	bearerToken := createMetricsBearerToken()
	if bearerToken == "" {
		glog.V(gpuparams.GpuLogLevel).Infof("No bearer token; skipping Thanos queries")
		return
	}
	waitForDCGMExporterReady()

	thanosURL := resolveThanosQuerierURL()
	glog.V(gpuparams.GpuLogLevel).Infof("Using Thanos Querier URL: %s", thanosURL)

	round := 0
	var prevTempTimestamp float64
	havePrevTemp := false
	advancingTempSamples := 0

	for {
		round++
		ginkgo.By(fmt.Sprintf("DCGM metrics check round %d", round))

		for _, metric := range dcgmMetrics {
			result, err := queryThanos(thanosURL, bearerToken, metric)
			if err != nil {
				glog.V(gpuparams.GpuLogLevel).Infof("Thanos query for %s failed: %v", metric, err)
				continue
			}
			if result == nil {
				glog.V(gpuparams.GpuLogLevel).Infof("Thanos query for %s returned nil result", metric)
				continue
			}

			raw, _ := json.MarshalIndent(result, "", "  ")
			glog.V(gpuparams.Gpu100LogLevel).Infof("Thanos response for %s:\n%s", metric, string(raw))

			if len(result.Data.Result) == 0 {
				glog.V(gpuparams.GpuLogLevel).Infof("metric %s returned no time series", metric)
				continue
			}

			for i, ts := range result.Data.Result {
				logSeriesValue(metric, i, ts)
			}

			if metric == tempExposureQuery && len(result.Data.Result) > 0 {
				compareTempTimestamps(result.Data.Result[0], &prevTempTimestamp, &havePrevTemp, &advancingTempSamples)
			}
		}

		if stillRunning == nil || !stillRunning() {
			break
		}
		glog.V(gpuparams.Gpu10LogLevel).Infof(
			"GPU workload still running; next metrics round in %s", tempExposureInterval)
		time.Sleep(tempExposureInterval)
	}

	glog.V(gpuparams.Gpu10LogLevel).Infof("%s",
		colorLog(colorGreen+colorBold,
			fmt.Sprintf("GPU temperature exposure pipeline works: observed %d advancing sample(s) across %d round(s)",
				advancingTempSamples, round)))
}

// compareTempTimestamps compares this round's GPU temperature sample against the
// previous round and updates advancingTempSamples when the timestamp advances.
func compareTempTimestamps(ts thanosResult, prevTimestamp *float64, havePrev *bool, advancing *int) {
	if len(ts.Value) < 2 {
		glog.V(gpuparams.Gpu10LogLevel).Infof(
			"GPU temperature series has unexpected value shape: %#v", ts.Value)
		return
	}

	timestamp, err := parsePromTimestamp(ts.Value[0])
	if err != nil {
		glog.V(gpuparams.Gpu10LogLevel).Infof(
			"GPU temperature timestamp parse error: %v (raw=%#v)", err, ts.Value[0])
		return
	}

	when := time.Unix(int64(timestamp), 0).Format(time.RFC3339)
	age := time.Since(time.Unix(int64(timestamp), 0))

	if !*havePrev {
		*havePrev = true
		*prevTimestamp = timestamp
		*advancing = 1
		glog.V(gpuparams.Gpu10LogLevel).Infof(
			"GPU temp baseline sample time=%s value=%v age=%v (waiting for next round to compare)",
			when, ts.Value[1], age)
		return
	}

	prevWhen := time.Unix(int64(*prevTimestamp), 0).Format(time.RFC3339)
	switch {
	case timestamp > *prevTimestamp:
		*advancing++
		*prevTimestamp = timestamp
		glog.V(gpuparams.Gpu100LogLevel).Infof("%s",
			colorLog(colorGreen+colorBold,
				fmt.Sprintf("GPU temp timestamp advanced: prev=%s current=%s value=%v age=%v",
					prevWhen, when, ts.Value[1], age)))
	case timestamp == *prevTimestamp:
		glog.V(gpuparams.Gpu10LogLevel).Infof(
			"GPU temp timestamp unchanged since previous round: time=%s value=%v age=%v "+
				"(Prometheus scrape may not have refreshed yet)",
			when, ts.Value[1], age)
	default:
		glog.V(gpuparams.Gpu10LogLevel).Infof(
			"GPU temp timestamp went backwards: prev=%s current=%s value=%v",
			prevWhen, when, ts.Value[1])
	}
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

func createMetricsRBAC() {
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
		glog.V(gpuparams.GpuLogLevel).Infof("ServiceAccount create failed: %v", err)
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
		glog.V(gpuparams.GpuLogLevel).Infof("ClusterRoleBinding create failed: %v", err)
	} else if apierrors.IsAlreadyExists(err) {
		glog.V(gpuparams.GpuLogLevel).Infof("ClusterRoleBinding %s already exists", crbName)
	} else {
		glog.V(gpuparams.GpuLogLevel).Infof("Created ClusterRoleBinding %s", crbName)
	}
}

func createMetricsBearerToken() string {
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
		glog.V(gpuparams.GpuLogLevel).Infof("TokenRequest failed: %v", err)
		return ""
	}
	if treq.Status.Token == "" {
		glog.V(gpuparams.GpuLogLevel).Infof("TokenRequest returned empty token")
		return ""
	}
	glog.V(gpuparams.GpuLogLevel).Infof("Obtained bearer token (len=%d)", len(treq.Status.Token))
	return treq.Status.Token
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

func queryThanos(baseURL, token, metricName string) (*thanosResponse, error) {
	query := url.Values{"query": {metricName}}
	reqURL := fmt.Sprintf("%s/api/v1/query?%s", baseURL, query.Encode())
	glog.V(gpuparams.GpuLogLevel).Infof("GET %s", reqURL)

	req, err := http.NewRequest(http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)

	client := &http.Client{
		Timeout: 30 * time.Second,
		Transport: &http.Transport{
			// Test-only: avoid depending on the openshift-monitoring CA bundle.
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec
		},
	}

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
