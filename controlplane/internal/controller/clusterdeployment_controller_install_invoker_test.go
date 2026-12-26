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
	"errors"
	"testing"
	"time"

	hiveext "github.com/openshift/assisted-service/api/hiveextension/v1beta1"
	hivev1 "github.com/openshift/hive/apis/hive/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	fakeclient "sigs.k8s.io/controller-runtime/pkg/client"
	controllerfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	controlplanev1alpha3 "github.com/openshift-assisted/cluster-api-provider-openshift-assisted/controlplane/api/v1alpha3"
	"github.com/openshift-assisted/cluster-api-provider-openshift-assisted/controlplane/internal/workloadclient"
)

type installInvokerClientGenerator struct {
	tenantClient fakeclient.Client
}

func (g *installInvokerClientGenerator) GetWorkloadClusterClient([]byte) (fakeclient.Client, error) {
	return g.tenantClient, nil
}

func (g *installInvokerClientGenerator) RemoveEtcdMember(context.Context, []byte, string) error {
	return errors.New("not implemented")
}

func (g *installInvokerClientGenerator) ListEtcdMembers(context.Context, []byte) ([]workloadclient.EtcdMember, error) {
	return nil, errors.New("not implemented")
}

func (g *installInvokerClientGenerator) RemoveEtcdMemberByID(context.Context, []byte, uint64) error {
	return errors.New("not implemented")
}

func (g *installInvokerClientGenerator) ProtectEtcdLeadership(context.Context, []byte, string, string) error {
	return errors.New("not implemented")
}

func TestEnsureAgentClusterInstallDoesNotReferenceInstallInvokerManifests(t *testing.T) {
	for _, infrastructureKind := range []string{"KubevirtCluster", "Metal3Cluster"} {
		t.Run(infrastructureKind, func(t *testing.T) {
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
						Kind: infrastructureKind,
					},
				},
			}

			k8sClient := controllerfake.NewClientBuilder().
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
			for _, reference := range aci.Spec.ManifestsConfigMapRefs {
				if reference.Name == "test-cluster-capoa-install-invoker-manifests" {
					t.Fatalf("unexpected install invoker manifest reference: %#v", aci.Spec.ManifestsConfigMapRefs)
				}
			}
		})
	}
}

func TestEnsureInstallInvokerPatchesOnlyInvoker(t *testing.T) {
	tests := []struct {
		name               string
		infrastructureKind string
		expectedInvoker    string
	}{
		{
			name:               "KubeVirt infrastructure",
			infrastructureKind: "KubevirtCluster",
			expectedInvoker:    "capoa-kubevirt",
		},
		{
			name:               "metal3 infrastructure",
			infrastructureKind: "Metal3Cluster",
			expectedInvoker:    "capoa-metal3",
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
					Name:      "test-cluster",
					Namespace: "test",
				},
				Status: controlplanev1alpha3.OpenshiftAssistedControlPlaneStatus{
					Conditions: []metav1.Condition{{
						Type:   string(controlplanev1alpha3.KubeconfigAvailableCondition),
						Status: metav1.ConditionTrue,
					}},
				},
			}
			clusterDeployment := &hivev1.ClusterDeployment{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-cluster",
					Namespace: "test",
				},
				Spec: hivev1.ClusterDeploymentSpec{
					ClusterName: "hive-cluster-name",
				},
			}
			cluster := &clusterv1.Cluster{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "capi-cluster-name",
					Namespace: "test",
				},
				Spec: clusterv1.ClusterSpec{
					InfrastructureRef: clusterv1.ContractVersionedObjectReference{
						Kind: test.infrastructureKind,
					},
				},
			}
			kubeconfigSecret := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "capi-cluster-name-kubeconfig",
					Namespace: "test",
				},
				Data: map[string][]byte{"value": []byte("kubeconfig")},
			}
			tenantConfigMap := &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Name:      installInvokerConfigMapName,
					Namespace: installInvokerConfigMapNamespace,
				},
				Data: map[string]string{
					"invoker": "openshift-install",
					"version": "4.22.0",
					"other":   "preserve-me",
				},
			}

			managementClient := controllerfake.NewClientBuilder().
				WithScheme(scheme).
				WithObjects(oacp, clusterDeployment, cluster, kubeconfigSecret).
				Build()
			tenantClient := controllerfake.NewClientBuilder().
				WithScheme(scheme).
				WithObjects(tenantConfigMap).
				Build()
			reconciler := &ClusterDeploymentReconciler{
				Client:                  managementClient,
				Scheme:                  scheme,
				WorkloadClientGenerator: &installInvokerClientGenerator{tenantClient: tenantClient},
			}

			result, err := reconciler.ensureInstallInvoker(context.Background(), clusterDeployment, oacp, cluster)
			if err != nil {
				t.Fatalf("ensureInstallInvoker() error = %v", err)
			}
			if !result.IsZero() {
				t.Fatalf("expected no requeue, got %#v", result)
			}

			patchedConfigMap := &corev1.ConfigMap{}
			if err := tenantClient.Get(context.Background(), types.NamespacedName{
				Name:      installInvokerConfigMapName,
				Namespace: installInvokerConfigMapNamespace,
			}, patchedConfigMap); err != nil {
				t.Fatalf("failed to get patched ConfigMap: %v", err)
			}
			if patchedConfigMap.Data["invoker"] != test.expectedInvoker {
				t.Fatalf("expected invoker %q, got %q", test.expectedInvoker, patchedConfigMap.Data["invoker"])
			}
			if patchedConfigMap.Data["version"] != tenantConfigMap.Data["version"] {
				t.Fatalf("expected version to remain %q, got %q", tenantConfigMap.Data["version"], patchedConfigMap.Data["version"])
			}
			if patchedConfigMap.Data["other"] != tenantConfigMap.Data["other"] {
				t.Fatalf("expected unrelated key to remain %q, got %q", tenantConfigMap.Data["other"], patchedConfigMap.Data["other"])
			}
		})
	}
}

func TestEnsureInstallInvokerWaitsForKubeconfig(t *testing.T) {
	reconciler := &ClusterDeploymentReconciler{}
	result, err := reconciler.ensureInstallInvoker(context.Background(), nil, &controlplanev1alpha3.OpenshiftAssistedControlPlane{}, nil)
	if err != nil {
		t.Fatalf("ensureInstallInvoker() error = %v", err)
	}
	if result.RequeueAfter != 30*time.Second {
		t.Fatalf("expected a 30s requeue, got %#v", result)
	}
}

func TestEnsureInstallInvokerCreatesConfigMapFromInstallerManifests(t *testing.T) {
	scheme := runtime.NewScheme()
	utilruntime.Must(controlplanev1alpha3.AddToScheme(scheme))
	utilruntime.Must(corev1.AddToScheme(scheme))
	utilruntime.Must(clusterv1.AddToScheme(scheme))
	utilruntime.Must(hivev1.AddToScheme(scheme))
	utilruntime.Must(hiveext.AddToScheme(scheme))

	oacp := &controlplanev1alpha3.OpenshiftAssistedControlPlane{
		ObjectMeta: metav1.ObjectMeta{Name: "test-cluster", Namespace: "test"},
		Spec: controlplanev1alpha3.OpenshiftAssistedControlPlaneSpec{
			DistributionVersion: "4.22.18",
		},
		Status: controlplanev1alpha3.OpenshiftAssistedControlPlaneStatus{
			Conditions: []metav1.Condition{{
				Type:   string(controlplanev1alpha3.KubeconfigAvailableCondition),
				Status: metav1.ConditionTrue,
			}},
		},
	}
	clusterDeployment := &hivev1.ClusterDeployment{
		ObjectMeta: metav1.ObjectMeta{Name: "test-cluster", Namespace: "test"},
		Spec:       hivev1.ClusterDeploymentSpec{ClusterName: "hive-cluster-name"},
	}
	cluster := &clusterv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: "capi-cluster-name", Namespace: "test"},
		Spec: clusterv1.ClusterSpec{
			InfrastructureRef: clusterv1.ContractVersionedObjectReference{
				Kind: "KubevirtCluster",
			},
		},
	}
	kubeconfigSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "capi-cluster-name-kubeconfig", Namespace: "test"},
		Data:       map[string][]byte{"value": []byte("kubeconfig")},
	}
	managementClient := controllerfake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(oacp, clusterDeployment, cluster, kubeconfigSecret).
		Build()
	tenantManifestsConfigMap := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      installerManifestsConfigMapName,
			Namespace: installInvokerConfigMapNamespace,
		},
		Data: map[string]string{"version": "v4.22.0"},
	}
	tenantClient := controllerfake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(tenantManifestsConfigMap).
		Build()
	reconciler := &ClusterDeploymentReconciler{
		Client:                  managementClient,
		Scheme:                  scheme,
		WorkloadClientGenerator: &installInvokerClientGenerator{tenantClient: tenantClient},
	}

	result, err := reconciler.ensureInstallInvoker(context.Background(), clusterDeployment, oacp, cluster)
	if err != nil {
		t.Fatalf("ensureInstallInvoker() error = %v", err)
	}
	if !result.IsZero() {
		t.Fatalf("expected no requeue, got %#v", result)
	}

	createdConfigMap := &corev1.ConfigMap{}
	err = tenantClient.Get(context.Background(), types.NamespacedName{
		Name:      installInvokerConfigMapName,
		Namespace: installInvokerConfigMapNamespace,
	}, createdConfigMap)
	if err != nil {
		t.Fatalf("failed to get created ConfigMap: %v", err)
	}
	if createdConfigMap.Data["invoker"] != kubeVirtInstallInvoker {
		t.Fatalf("expected invoker %q, got %q", kubeVirtInstallInvoker, createdConfigMap.Data["invoker"])
	}
	if createdConfigMap.Data["version"] != tenantManifestsConfigMap.Data["version"] {
		t.Fatalf(
			"expected version %q, got %q",
			tenantManifestsConfigMap.Data["version"],
			createdConfigMap.Data["version"],
		)
	}
}
