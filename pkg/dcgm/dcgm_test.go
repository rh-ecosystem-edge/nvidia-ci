package dcgm

import (
	"fmt"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	labelUUID     = "UUID"
	labelGPU      = "gpu"
	labelPod      = "pod"
	labelInstance = "instance"
	labelName     = "__name__"
	testGPUUUID   = "gpu-1"
)

func TestIsValidDashboardJSON(t *testing.T) {
	cases := []struct {
		name    string
		content string
		want    bool
	}{
		{name: "empty", content: "", want: false},
		{name: "nonempty non-json", content: "not-json", want: false},
		{name: "json string only", content: `"hello"`, want: false},
		{name: "empty object", content: `{}`, want: false},
		{name: "unrelated object", content: `{"foo":"bar"}`, want: false},
		{
			name:    "panels present",
			content: `{"title":"DCGM","panels":[]}`,
			want:    true,
		},
		{
			name:    "title and schemaVersion",
			content: `{"title":"DCGM","schemaVersion":38}`,
			want:    true,
		},
		{
			name:    "wrapped dashboard with panels",
			content: `{"dashboard":{"title":"DCGM","panels":[{"id":1}]}}`,
			want:    true,
		},
		{
			name:    "wrapped dashboard title+schema",
			content: `{"dashboard":{"title":"DCGM","schemaVersion":38}}`,
			want:    true,
		},
		{
			name:    "panels string rejected",
			content: `{"panels":"not-an-array"}`,
			want:    false,
		},
		{
			name:    "null title rejected",
			content: `{"title":null,"schemaVersion":38}`,
			want:    false,
		},
		{
			name:    "boolean schemaVersion rejected",
			content: `{"title":"DCGM","schemaVersion":true}`,
			want:    false,
		},
		{
			name:    "null schemaVersion rejected",
			content: `{"title":"DCGM","schemaVersion":null}`,
			want:    false,
		},
		{
			name:    "string schemaVersion rejected",
			content: `{"title":"DCGM","schemaVersion":"38"}`,
			want:    false,
		},
		{
			name:    "panels array still accepted with bad schemaVersion",
			content: `{"panels":[],"schemaVersion":"38"}`,
			want:    true,
		},
		{
			name:    "wrapped null panels rejected",
			content: `{"dashboard":{"panels":null}}`,
			want:    false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := isValidDashboardJSON(tc.content)
			if got != tc.want {
				t.Fatalf("isValidDashboardJSON() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestDashboardConfigMapPopulatedAnyKey(t *testing.T) {
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "custom-dcgm-dash"},
		Data: map[string]string{
			"garbage":             "not-json",
			"alternate-dash.json": `{"title":"Alt","panels":[]}`,
		},
	}
	if !dashboardConfigMapPopulated(cm) {
		t.Fatal("expected ConfigMap with valid JSON under a non-canonical key to count as populated")
	}

	bad := &corev1.ConfigMap{
		Data: map[string]string{"only": "nonempty but not dashboard json"},
	}
	if dashboardConfigMapPopulated(bad) {
		t.Fatal("expected nonempty non-dashboard content to be rejected")
	}
}

func TestTimeFromUnixFloatPreservesFractionalSeconds(t *testing.T) {
	notBefore := timeFromUnixFloat(1_700_000_000.400)
	oldSample := timeFromUnixFloat(1_700_000_000.300)
	freshSample := timeFromUnixFloat(1_700_000_000.700)

	if !oldSample.Before(notBefore) {
		t.Fatalf("sample at N+0.300s should be old relative to notBefore N+0.400s")
	}
	if freshSample.Before(notBefore) {
		t.Fatalf("sample at N+0.700s should be fresh relative to notBefore N+0.400s")
	}
}

func TestClassifyExcludedMetricFreshness(t *testing.T) {
	notBefore := timeFromUnixFloat(1_700_000_000.400)

	emptyVector := &thanosResponse{Status: thanosStatusSuccess}
	emptyVector.Data.ResultType = thanosResultTypeVector

	allStale := &thanosResponse{Status: thanosStatusSuccess}
	allStale.Data.ResultType = thanosResultTypeVector
	allStale.Data.Result = []thanosResult{{
		Value: []interface{}{float64(1_700_000_000), "1700000000.300"},
	}}

	fresh := &thanosResponse{Status: thanosStatusSuccess}
	fresh.Data.ResultType = thanosResultTypeVector
	fresh.Data.Result = []thanosResult{{
		Value: []interface{}{float64(1_700_000_000), "1700000000.700"},
	}}

	unreadable := &thanosResponse{Status: thanosStatusSuccess}
	unreadable.Data.ResultType = thanosResultTypeVector
	unreadable.Data.Result = []thanosResult{{
		Value: []interface{}{float64(1_700_000_000)},
	}}

	cases := []struct {
		name      string
		result    *thanosResponse
		err       error
		wantRetry bool
	}{
		{name: "query error retries", err: fmt.Errorf("store unavailable"), wantRetry: true},
		{name: "nil response retries", wantRetry: true},
		{name: "non-success status retries", result: &thanosResponse{Status: "error"}, wantRetry: true},
		{name: "valid empty vector succeeds", result: emptyVector, wantRetry: false},
		{name: "all timestamps before cutoff succeed", result: allStale, wantRetry: false},
		{name: "fresh timestamp retries", result: fresh, wantRetry: true},
		{name: "unreadable timestamp retries", result: unreadable, wantRetry: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			obs := classifyExcludedMetricFreshness(tc.result, tc.err, notBefore)
			if obs.retry != tc.wantRetry {
				t.Fatalf("classifyExcludedMetricFreshness() retry=%v reason=%q, want retry=%v",
					obs.retry, obs.reason, tc.wantRetry)
			}
		})
	}
}

func TestPickExcludedDefaultSelector(t *testing.T) {
	fbUsed := `{__name__=~"DCGM_FI_DEV_FB_USED.*"}`
	power := `{__name__=~"DCGM_FI_DEV_(POWER_USAGE.*|BOARD_POWER_WATTS)"}`

	observed := map[string]bool{
		`{__name__=~"DCGM_FI_DEV_GPU_UTIL.*"}`: true,
		tempExposureQuery:                      true,
		power:                                  true,
		fbUsed:                                 true,
	}
	got := pickExcludedDefaultSelector(observed)
	if got != power {
		t.Fatalf("pickExcludedDefaultSelector() = %q, want first non-TEMP/UTIL family %q", got, power)
	}

	onlyOverlap := map[string]bool{
		`{__name__=~"DCGM_FI_DEV_GPU_UTIL.*"}`: true,
		tempExposureQuery:                      true,
	}
	if got := pickExcludedDefaultSelector(onlyOverlap); got != "" {
		t.Fatalf("pickExcludedDefaultSelector() = %q, want empty when only TEMP/UTIL observed", got)
	}
}

func TestTempSeriesKeyUsesFullSortedLabelSet(t *testing.T) {
	a := map[string]string{
		labelUUID:     testGPUUUID,
		labelGPU:      "0",
		labelPod:      "dcgm-exporter-aaa",
		labelInstance: "10.0.0.1:9400",
		labelName:     dcgmSanityTempMetric,
	}
	b := map[string]string{
		labelName:     dcgmSanityTempMetric,
		labelInstance: "10.0.0.1:9400",
		labelPod:      "dcgm-exporter-aaa",
		labelGPU:      "0",
		labelUUID:     testGPUUUID,
	}
	if got, want := tempSeriesKey(a), tempSeriesKey(b); got != want {
		t.Fatalf("tempSeriesKey order-dependent: %q vs %q", got, want)
	}

	replaced := map[string]string{
		labelUUID:     testGPUUUID,
		labelGPU:      "0",
		labelPod:      "dcgm-exporter-bbb",
		labelInstance: "10.0.0.2:9400",
		labelName:     dcgmSanityTempMetric,
	}
	if tempSeriesKey(a) == tempSeriesKey(replaced) {
		t.Fatalf("tempSeriesKey should change when exporter pod/instance labels change")
	}

	// Delimiter-containing values must not collapse into a multi-label encoding.
	oneValue := map[string]string{"zone": "west,zone_id=1"}
	twoLabels := map[string]string{"zone": "west", "zone_id": "1"}
	if tempSeriesKey(oneValue) == tempSeriesKey(twoLabels) {
		t.Fatalf("tempSeriesKey collided for zone=%q vs zone=%q zone_id=%q: %q",
			oneValue["zone"], twoLabels["zone"], twoLabels["zone_id"], tempSeriesKey(oneValue))
	}
}

func TestPickStableTempSeriesSameSeriesOnly(t *testing.T) {
	results := []thanosResult{
		{Metric: map[string]string{labelUUID: "b", labelGPU: "1"}},
		{Metric: map[string]string{labelUUID: "a", labelGPU: "0"}},
	}
	ts, key := pickStableTempSeries(results, "")
	if ts == nil {
		t.Fatal("expected a series when preferredKey is empty")
	}
	wantKey := tempSeriesKey(map[string]string{labelUUID: "a", labelGPU: "0"})
	if key != wantKey {
		t.Fatalf("pickStableTempSeries() key = %q, want lexicographically smallest %q", key, wantKey)
	}

	missingPreferred := tempSeriesKey(map[string]string{labelUUID: "missing", labelGPU: "9"})
	missing, gotKey := pickStableTempSeries(results, missingPreferred)
	if missing != nil {
		t.Fatalf("expected nil when preferred series is absent, got %#v", missing)
	}
	if gotKey != missingPreferred {
		t.Fatalf("pickStableTempSeries() preferred key = %q, want unchanged preferred", gotKey)
	}

	found, foundKey := pickStableTempSeries(results, wantKey)
	if found == nil || foundKey != wantKey {
		t.Fatalf("expected preferred series %q, got key=%q series=%v", wantKey, foundKey, found)
	}
}

func TestSuccessfulEmptyInstantVector(t *testing.T) {
	emptyVector := &thanosResponse{Status: thanosStatusSuccess}
	emptyVector.Data.ResultType = thanosResultTypeVector
	if !successfulEmptyInstantVector(emptyVector) {
		t.Fatal("expected success + empty vector to clear the baseline")
	}

	emptyType := &thanosResponse{Status: thanosStatusSuccess}
	if !successfulEmptyInstantVector(emptyType) {
		t.Fatal("expected success + empty resultType to count as an empty instant vector")
	}

	withSample := &thanosResponse{Status: thanosStatusSuccess}
	withSample.Data.ResultType = thanosResultTypeVector
	withSample.Data.Result = []thanosResult{{Value: []interface{}{float64(1), "1"}}}
	if successfulEmptyInstantVector(withSample) {
		t.Fatal("non-empty vector must not clear the baseline")
	}

	emptyMatrix := &thanosResponse{Status: thanosStatusSuccess}
	emptyMatrix.Data.ResultType = thanosResultTypeMatrix
	if successfulEmptyInstantVector(emptyMatrix) {
		t.Fatal("empty matrix must not clear the baseline")
	}

	if successfulEmptyInstantVector(nil) || successfulEmptyInstantVector(&thanosResponse{Status: thanosStatusError}) {
		t.Fatal("nil or non-success responses must preserve the baseline")
	}
}

func TestAbandonTempSeriesBaselineClearsState(t *testing.T) {
	key := tempSeriesKey(map[string]string{labelUUID: testGPUUUID, labelGPU: "0"})
	prev := 1_700_000_000.5
	havePrev := true

	abandonTempSeriesBaseline(&key, &prev, &havePrev)
	if key != "" || prev != 0 || havePrev {
		t.Fatalf("abandonTempSeriesBaseline() left state key=%q prev=%v havePrev=%v", key, prev, havePrev)
	}
}
