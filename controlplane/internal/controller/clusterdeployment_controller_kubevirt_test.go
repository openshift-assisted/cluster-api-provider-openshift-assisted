package controller

import (
	"reflect"
	"slices"
	"testing"
	"time"

	controlplanev1alpha3 "github.com/openshift-assisted/cluster-api-provider-openshift-assisted/controlplane/api/v1alpha3"
	"github.com/openshift-assisted/cluster-api-provider-openshift-assisted/controlplane/internal/kubevirt"
	hiveext "github.com/openshift/assisted-service/api/hiveextension/v1beta1"
	hivev1 "github.com/openshift/hive/apis/hive/v1"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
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

func TestGetClusterAdditionalManifestRefsIncludesPodNetworkingManifests(t *testing.T) {
	cluster := &clusterv1.Cluster{
		Spec: clusterv1.ClusterSpec{
			InfrastructureRef: clusterv1.ContractVersionedObjectReference{Kind: "KubevirtCluster"},
		},
	}
	acp := controlplanev1alpha3.OpenshiftAssistedControlPlane{}
	clusterDeployment := hivev1.ClusterDeployment{}

	refs := getClusterAdditionalManifestRefs(&clusterDeployment, acp, cluster)
	for _, expected := range []string{
		kubevirt.TenantDNSFwdConfigName,
		kubevirt.PodNetDNSFixManifestsConfigMapName,
		kubevirt.NetworkMTUConfigMapName,
		kubevirt.MCSManifestsConfigName,
	} {
		if !slices.Contains(refs, hiveext.ManifestsConfigMapReference{Name: expected}) {
			t.Fatalf("expected manifest reference %q in %#v", expected, refs)
		}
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
