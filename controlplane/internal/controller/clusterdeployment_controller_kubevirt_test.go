package controller

import (
	"reflect"
	"testing"
	"time"

	ctrl "sigs.k8s.io/controller-runtime"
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

func TestEarliestRequeue(t *testing.T) {
	tests := []struct {
		name     string
		results  []ctrl.Result
		expected ctrl.Result
	}{
		{
			name:     "keeps the shorter ACI deadline",
			results:  []ctrl.Result{{RequeueAfter: 30 * time.Second}, {RequeueAfter: 5 * time.Minute}},
			expected: ctrl.Result{RequeueAfter: 30 * time.Second},
		},
		{
			name:     "keeps the DNS deadline when ACI has no deadline",
			results:  []ctrl.Result{{}, {RequeueAfter: 5 * time.Minute}},
			expected: ctrl.Result{RequeueAfter: 5 * time.Minute},
		},
		{
			name:     "keeps an immediate ACI requeue",
			results:  []ctrl.Result{{Requeue: true}, {RequeueAfter: 5 * time.Minute}},
			expected: ctrl.Result{Requeue: true},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			result := earliestRequeue(test.results...)
			if !reflect.DeepEqual(result, test.expected) {
				t.Fatalf("expected %#v, got %#v", test.expected, result)
			}
		})
	}
}
