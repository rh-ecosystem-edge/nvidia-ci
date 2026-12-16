package mig

import "testing"

func TestLabelFilterSelectsDCGMMonitoringSpec(t *testing.T) {
	labels := dcgmMonitoringSpecLabels

	cases := []struct {
		name   string
		filter string
		want   bool
	}{
		{name: "suite gpu selects DCGM", filter: "gpu", want: true},
		{name: "deploy-gpu-with-dtk selects DCGM", filter: "deploy-gpu-with-dtk", want: true},
		{name: "nvidia-ci:gpu selects DCGM", filter: "nvidia-ci:gpu", want: true},
		{name: "dcgm-monitoring selects DCGM", filter: "dcgm-monitoring", want: true},
		{name: "explicit exclude of dcgm does not select", filter: "nvidia-ci:gpu && !dcgm-monitoring", want: false},
		{name: "unrelated label does not select", filter: "single-mig", want: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := labelFilterSelects(tc.filter, labels)
			if got != tc.want {
				t.Fatalf("labelFilterSelects(%q, %v) = %v, want %v", tc.filter, labels, got, tc.want)
			}
		})
	}
}
