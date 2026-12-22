/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

	http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"context"
	"testing"

	hiveext "github.com/openshift/assisted-service/api/hiveextension/v1beta1"
	hivev1 "github.com/openshift/hive/apis/hive/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	fakeclient "sigs.k8s.io/controller-runtime/pkg/client/fake"

	controlplanev1alpha3 "github.com/openshift-assisted/cluster-api-provider-openshift-assisted/controlplane/api/v1alpha3"
)

func TestEnsureAgentClusterInstallSetsInstallInvoker(t *testing.T) {
	tests := []struct {
		name               string
		infrastructureKind string
		expectedInvoker    string
	}{
		{
			name:               "KubeVirt infrastructure",
			infrastructureKind: "KubevirtCluster",
			expectedInvoker:    kubeVirtInstallInvoker,
		},
		{
			name:               "metal3 infrastructure",
			infrastructureKind: "Metal3Cluster",
			expectedInvoker:    metal3InstallInvoker,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			scheme := runtime.NewScheme()
			utilruntime.Must(controlplanev1alpha3.AddToScheme(scheme))
			utilruntime.Must(corev1.AddToScheme(scheme))
			utilruntime.Must(clusterv1.AddToScheme(scheme))
			utilruntime.Must(hivev1.AddToScheme(scheme))
			utilruntime.Must(hiveext.AddToScheme(scheme))

			oacp := &controlplanev1alpha3.OpenshiftAssistedControlPlane{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-control-plane",
					Namespace: "test",
					UID:       "oacp-uid",
				},
			}
			clusterDeployment := &hivev1.ClusterDeployment{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-cluster",
					Namespace: "test",
					Labels: map[string]string{
						clusterv1.ClusterNameLabel: "test-cluster",
					},
				},
			}
			cluster := &clusterv1.Cluster{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-cluster",
					Namespace: "test",
				},
				Spec: clusterv1.ClusterSpec{
					InfrastructureRef: clusterv1.ContractVersionedObjectReference{
						Kind: test.infrastructureKind,
					},
				},
			}

			k8sClient := fakeclient.NewClientBuilder().
				WithScheme(scheme).
				WithObjects(oacp, clusterDeployment, cluster).
				Build()
			reconciler := &ClusterDeploymentReconciler{
				Client: k8sClient,
				Scheme: scheme,
			}

			result, err := reconciler.ensureAgentClusterInstall(
				context.Background(),
				clusterDeployment,
				*oacp,
				cluster,
				nil,
			)
			if err != nil {
				t.Fatalf("ensureAgentClusterInstall() error = %v", err)
			}
			if !result.IsZero() {
				t.Fatalf("expected no requeue, got %#v", result)
			}

			aci := &hiveext.AgentClusterInstall{}
			if err := k8sClient.Get(context.Background(), types.NamespacedName{
				Name:      clusterDeployment.Name,
				Namespace: clusterDeployment.Namespace,
			}, aci); err != nil {
				t.Fatalf("failed to get AgentClusterInstall: %v", err)
			}

			foundRef := false
			for _, ref := range aci.Spec.ManifestsConfigMapRefs {
				if ref.Name == installInvokerManifestsConfigMap {
					foundRef = true
					break
				}
			}
			if !foundRef {
				t.Fatalf("expected AgentClusterInstall to reference %s, got %#v",
					installInvokerManifestsConfigMap, aci.Spec.ManifestsConfigMapRefs)
			}

			configMap := &corev1.ConfigMap{}
			if err := k8sClient.Get(context.Background(), types.NamespacedName{
				Name:      installInvokerManifestsConfigMap,
				Namespace: clusterDeployment.Namespace,
			}, configMap); err != nil {
				t.Fatalf("failed to get install invoker ConfigMap: %v", err)
			}

			expectedPatch := getInstallInvokerPatch(test.expectedInvoker)
			if configMap.Data[installInvokerPatchFilename] != expectedPatch {
				t.Fatalf("expected patch %q, got %q", expectedPatch, configMap.Data[installInvokerPatchFilename])
			}

			foundOwner := false
			for _, ownerReference := range configMap.OwnerReferences {
				if ownerReference.UID == oacp.UID {
					foundOwner = true
					break
				}
			}
			if !foundOwner {
				t.Fatalf("expected ConfigMap to be owned by %s, got %#v", oacp.Name, configMap.OwnerReferences)
			}
		})
	}
}
