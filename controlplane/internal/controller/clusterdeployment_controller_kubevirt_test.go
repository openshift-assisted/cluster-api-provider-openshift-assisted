package controller

import (
	"testing"
	"time"
)

func TestKubeVirtDNSRequeue(t *testing.T) {
	tests := []struct {
		name       string
		available  bool
		requeueFor time.Duration
	}{
		{name: "installation", available: false, requeueFor: 30 * time.Second},
		{name: "installed", available: true, requeueFor: 5 * time.Minute},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			result := kubeVirtDNSRequeue(test.available)
			if result.RequeueAfter != test.requeueFor {
				t.Fatalf("expected requeue after %s, got %s", test.requeueFor, result.RequeueAfter)
			}
		})
	}
}
