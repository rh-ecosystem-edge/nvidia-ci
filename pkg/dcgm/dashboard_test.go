package dcgm

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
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
