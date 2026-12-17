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
	"fmt"
	"testing"
	"time"

	bootstrapv1alpha2 "github.com/openshift-assisted/cluster-api-provider-openshift-assisted/bootstrap/api/v1alpha2"
	controlplanev1alpha3 "github.com/openshift-assisted/cluster-api-provider-openshift-assisted/controlplane/api/v1alpha3"
	"github.com/openshift-assisted/cluster-api-provider-openshift-assisted/controlplane/internal/workloadclient"
	testutils "github.com/openshift-assisted/cluster-api-provider-openshift-assisted/test/utils"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/cluster-api/util/collections"
	"sigs.k8s.io/cluster-api/util/conditions"
	"sigs.k8s.io/controller-runtime/pkg/client"
	fakeclient "sigs.k8s.io/controller-runtime/pkg/client/fake"
)

type replacementClientGenerator struct {
	workloadClient client.Client
	members        []workloadclient.EtcdMember
	removedIDs     []uint64
}

func (g *replacementClientGenerator) GetWorkloadClusterClient([]byte) (client.Client, error) {
	return g.workloadClient, nil
}

func (g *replacementClientGenerator) RemoveEtcdMember(context.Context, []byte, string) error {
	return nil
}

func (g *replacementClientGenerator) ListEtcdMembers(context.Context, []byte) ([]workloadclient.EtcdMember, error) {
	return g.members, nil
}

func (g *replacementClientGenerator) RemoveEtcdMemberByID(_ context.Context, _ []byte, memberID uint64) error {
	g.removedIDs = append(g.removedIDs, memberID)
	return nil
}

func (g *replacementClientGenerator) ProtectEtcdLeadership(context.Context, []byte, string, string) error {
	return nil
}

func machineObjects(machines []*clusterv1.Machine) []client.Object {
	objects := make([]client.Object, len(machines))
	for index, machine := range machines {
		objects[index] = machine
	}
	return objects
}

func TestReconcileReplicasUsesAPIReaderForKubeVirtMachineCount(t *testing.T) {
	ctx := context.Background()
	scheme := runtime.NewScheme()
	utilruntime.Must(corev1.AddToScheme(scheme))
	utilruntime.Must(clusterv1.AddToScheme(scheme))
	utilruntime.Must(controlplanev1alpha3.AddToScheme(scheme))

	oacp := testutils.NewOpenshiftAssistedControlPlane("test-namespace", "test-control-plane")
	oacp.Spec.Replicas = 1
	cluster := testutils.NewCluster("test-cluster", "test-namespace")
	cluster.Spec.InfrastructureRef.Kind = kubevirtClusterKind
	machine := testutils.NewMachineWithOwner("test-namespace", "existing-machine", "test-cluster", oacp)

	cachedClient := fakeclient.NewClientBuilder().WithScheme(scheme).Build()
	apiReader := fakeclient.NewClientBuilder().WithScheme(scheme).WithObjects(machine).Build()
	reconciler := &OpenshiftAssistedControlPlaneReconciler{
		Client:    cachedClient,
		APIReader: apiReader,
		Scheme:    scheme,
	}

	if err := reconciler.reconcileReplicas(ctx, oacp, cluster); err != nil {
		t.Fatalf("reconcileReplicas() error = %v", err)
	}

	machineList := &clusterv1.MachineList{}
	if err := cachedClient.List(ctx, machineList, client.InNamespace("test-namespace")); err != nil {
		t.Fatalf("failed to list cached machines: %v", err)
	}
	if len(machineList.Items) != 0 {
		t.Fatalf("expected no duplicate machine creation, got %d machines", len(machineList.Items))
	}

	if err := apiReader.List(ctx, machineList, client.InNamespace("test-namespace")); err != nil {
		t.Fatalf("failed to list API-reader machines: %v", err)
	}
	if len(machineList.Items) != 1 {
		t.Fatalf("expected one machine, got %d machines", len(machineList.Items))
	}
}

func TestReconcileReplicasUsesCachedReaderForMetal3MachineCount(t *testing.T) {
	ctx := context.Background()
	scheme := runtime.NewScheme()
	utilruntime.Must(corev1.AddToScheme(scheme))
	utilruntime.Must(clusterv1.AddToScheme(scheme))
	utilruntime.Must(controlplanev1alpha3.AddToScheme(scheme))

	oacp := testutils.NewOpenshiftAssistedControlPlane("test-namespace", "test-control-plane")
	oacp.Spec.Replicas = 1
	cluster := testutils.NewCluster("test-cluster", "test-namespace")
	cluster.Spec.InfrastructureRef.Kind = "Metal3Cluster"
	machine := testutils.NewMachineWithOwner("test-namespace", "existing-machine", "test-cluster", oacp)

	cachedClient := fakeclient.NewClientBuilder().WithScheme(scheme).WithObjects(machine).Build()
	apiReader := fakeclient.NewClientBuilder().WithScheme(scheme).Build()
	reconciler := &OpenshiftAssistedControlPlaneReconciler{
		Client:    cachedClient,
		APIReader: apiReader,
		Scheme:    scheme,
	}

	if err := reconciler.reconcileReplicas(ctx, oacp, cluster); err != nil {
		t.Fatalf("reconcileReplicas() error = %v", err)
	}

	machineList := &clusterv1.MachineList{}
	if err := cachedClient.List(ctx, machineList, client.InNamespace("test-namespace")); err != nil {
		t.Fatalf("failed to list cached machines: %v", err)
	}
	if len(machineList.Items) != 1 {
		t.Fatalf("expected the cached metal3 machine to be used, got %d machines", len(machineList.Items))
	}
}

func TestReconcileEtcdMemberReplacementDeletesStaleMachine(t *testing.T) {
	ctx := context.Background()
	scheme := runtime.NewScheme()
	utilruntime.Must(corev1.AddToScheme(scheme))
	utilruntime.Must(clusterv1.AddToScheme(scheme))
	utilruntime.Must(controlplanev1alpha3.AddToScheme(scheme))

	oacp := testutils.NewOpenshiftAssistedControlPlane("test-namespace", "test-control-plane")
	oacp.Spec.Replicas = 3
	cluster := testutils.NewCluster("test-cluster", "test-namespace")
	cluster.Spec.InfrastructureRef.Kind = kubevirtClusterKind

	machines := make([]*clusterv1.Machine, 3)
	for index := range machines {
		machine := testutils.NewMachineWithOwner("test-namespace", "machine-"+string(rune('0'+index)), "test-cluster", oacp)
		machine.Status.NodeRef = clusterv1.MachineNodeReference{Name: "node-" + string(rune('0'+index))}
		machines[index] = machine
	}

	nodes := make([]client.Object, 3)
	for index := range nodes {
		nodes[index] = &corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: "node-" + string(rune('0'+index))},
			Status: corev1.NodeStatus{
				Addresses: []corev1.NodeAddress{
					{Type: corev1.NodeInternalIP, Address: fmt.Sprintf("10.0.0.%d", index+1)},
				},
			},
		}
	}

	managementClient := fakeclient.NewClientBuilder().WithScheme(scheme).WithObjects(machineObjects(machines)...).Build()
	workloadClient := fakeclient.NewClientBuilder().WithScheme(scheme).WithObjects(nodes...).Build()
	generator := &replacementClientGenerator{
		workloadClient: workloadClient,
		members: []workloadclient.EtcdMember{
			{ID: 1, Name: "node-0", PeerURLs: []string{"https://10.0.0.1:2380"}},
			{ID: 2, Name: "node-1", PeerURLs: []string{"https://10.0.0.99:2380"}},
			{ID: 3, Name: "node-2", PeerURLs: []string{"https://10.0.0.3:2380"}},
		},
	}

	reconciler := &OpenshiftAssistedControlPlaneReconciler{
		Client:                  managementClient,
		Scheme:                  scheme,
		WorkloadClientGenerator: generator,
	}

	result, err := reconciler.reconcileEtcdMemberReplacement(ctx, oacp, cluster, collections.FromMachines(machines...), []byte("kubeconfig"), generator.members)
	if err != nil {
		t.Fatalf("reconcileEtcdMemberReplacement() error = %v", err)
	}
	if result.RequeueAfter != 10*time.Second {
		t.Fatalf("expected a 10s requeue, got %v", result.RequeueAfter)
	}

	machine := &clusterv1.Machine{}
	err = managementClient.Get(ctx, types.NamespacedName{Namespace: "test-namespace", Name: "machine-1"}, machine)
	if !apierrors.IsNotFound(err) {
		t.Fatalf("expected stale machine to be deleted, got %v", err)
	}

	condition := conditions.Get(oacp, string(controlplanev1alpha3.EtcdClusterHealthyCondition))
	if condition == nil || condition.Reason != controlplanev1alpha3.EtcdMemberReplacementPendingReason {
		t.Fatalf("expected EtcdMemberReplacementPending, got %+v", condition)
	}
}

func TestReconcileEtcdMemberReplacementDefersMultipleStaleMachines(t *testing.T) {
	ctx := context.Background()
	scheme := runtime.NewScheme()
	utilruntime.Must(corev1.AddToScheme(scheme))
	utilruntime.Must(clusterv1.AddToScheme(scheme))
	utilruntime.Must(controlplanev1alpha3.AddToScheme(scheme))

	oacp := testutils.NewOpenshiftAssistedControlPlane("test-namespace", "test-control-plane")
	oacp.Spec.Replicas = 3
	cluster := testutils.NewCluster("test-cluster", "test-namespace")
	cluster.Spec.InfrastructureRef.Kind = kubevirtClusterKind

	machines := make([]*clusterv1.Machine, 3)
	for index := range machines {
		machine := testutils.NewMachineWithOwner("test-namespace", "machine-"+string(rune('0'+index)), "test-cluster", oacp)
		machine.Status.NodeRef = clusterv1.MachineNodeReference{Name: "node-" + string(rune('0'+index))}
		machines[index] = machine
	}

	nodes := make([]client.Object, 3)
	for index := range nodes {
		nodes[index] = &corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: "node-" + string(rune('0'+index))},
			Status: corev1.NodeStatus{
				Addresses: []corev1.NodeAddress{
					{Type: corev1.NodeInternalIP, Address: fmt.Sprintf("10.0.0.%d", index+1)},
				},
			},
		}
	}

	managementClient := fakeclient.NewClientBuilder().WithScheme(scheme).WithObjects(machineObjects(machines)...).Build()
	workloadClient := fakeclient.NewClientBuilder().WithScheme(scheme).WithObjects(nodes...).Build()
	generator := &replacementClientGenerator{
		workloadClient: workloadClient,
		members: []workloadclient.EtcdMember{
			{ID: 1, Name: "node-0", PeerURLs: []string{"https://10.0.0.99:2380"}},
			{ID: 2, Name: "node-1", PeerURLs: []string{"https://10.0.0.98:2380"}},
			{ID: 3, Name: "node-2", PeerURLs: []string{"https://10.0.0.3:2380"}},
		},
	}

	reconciler := &OpenshiftAssistedControlPlaneReconciler{
		Client:                  managementClient,
		Scheme:                  scheme,
		WorkloadClientGenerator: generator,
	}

	result, err := reconciler.reconcileEtcdMemberReplacement(ctx, oacp, cluster, collections.FromMachines(machines...), []byte("kubeconfig"), generator.members)
	if err != nil {
		t.Fatalf("reconcileEtcdMemberReplacement() error = %v", err)
	}
	if result.RequeueAfter != time.Minute {
		t.Fatalf("expected a one-minute requeue, got %v", result.RequeueAfter)
	}

	for _, machine := range machines {
		stored := &clusterv1.Machine{}
		if err := managementClient.Get(ctx, types.NamespacedName{Namespace: machine.Namespace, Name: machine.Name}, stored); err != nil {
			t.Fatalf("expected machine %s to remain, got %v", machine.Name, err)
		}
	}

	condition := conditions.Get(oacp, string(controlplanev1alpha3.EtcdClusterHealthyCondition))
	if condition == nil || condition.Reason != controlplanev1alpha3.EtcdPeerURLMismatchReason {
		t.Fatalf("expected EtcdPeerURLMismatch, got %+v", condition)
	}
}

func TestReconcileEtcdMemberReplacementDefersWhenPeerURLStateIsUnknown(t *testing.T) {
	tests := []struct {
		name         string
		omitNode     bool
		omitIP       bool
		stalePrimary bool
	}{
		{
			name:         "node is missing with a stale member",
			omitNode:     true,
			stalePrimary: true,
		},
		{
			name:         "node IP is missing with a stale member",
			omitIP:       true,
			stalePrimary: true,
		},
		{
			name:   "node IP is missing without a stale member",
			omitIP: true,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			ctx := context.Background()
			scheme := runtime.NewScheme()
			utilruntime.Must(corev1.AddToScheme(scheme))
			utilruntime.Must(clusterv1.AddToScheme(scheme))
			utilruntime.Must(controlplanev1alpha3.AddToScheme(scheme))

			oacp := testutils.NewOpenshiftAssistedControlPlane("test-namespace", "test-control-plane")
			oacp.Spec.Replicas = 3
			cluster := testutils.NewCluster("test-cluster", "test-namespace")
			cluster.Spec.InfrastructureRef.Kind = kubevirtClusterKind

			machines := make([]*clusterv1.Machine, 3)
			var nodes []client.Object
			for index := range machines {
				nodeName := fmt.Sprintf("node-%d", index)
				machine := testutils.NewMachineWithOwner("test-namespace", fmt.Sprintf("machine-%d", index), "test-cluster", oacp)
				machine.Status.NodeRef = clusterv1.MachineNodeReference{Name: nodeName}
				machines[index] = machine

				if index == 1 && test.omitNode {
					continue
				}
				node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: nodeName}}
				if index != 1 || !test.omitIP {
					node.Status.Addresses = []corev1.NodeAddress{
						{Type: corev1.NodeInternalIP, Address: fmt.Sprintf("10.0.0.%d", index+1)},
					}
				}
				nodes = append(nodes, node)
			}

			managementClient := fakeclient.NewClientBuilder().WithScheme(scheme).WithObjects(machineObjects(machines)...).Build()
			workloadClient := fakeclient.NewClientBuilder().WithScheme(scheme).WithObjects(nodes...).Build()
			generator := &replacementClientGenerator{
				workloadClient: workloadClient,
				members: []workloadclient.EtcdMember{
					{ID: 1, Name: "node-0", PeerURLs: []string{"https://10.0.0.99:2380"}},
					{ID: 2, Name: "node-1", PeerURLs: []string{"https://10.0.0.2:2380"}},
					{ID: 3, Name: "node-2", PeerURLs: []string{"https://10.0.0.3:2380"}},
				},
			}
			if !test.stalePrimary {
				generator.members[0].PeerURLs = []string{"https://10.0.0.1:2380"}
			}
			reconciler := &OpenshiftAssistedControlPlaneReconciler{
				Client:                  managementClient,
				Scheme:                  scheme,
				WorkloadClientGenerator: generator,
			}

			result, err := reconciler.reconcileEtcdMemberReplacement(
				ctx, oacp, cluster, collections.FromMachines(machines...), []byte("kubeconfig"), generator.members)
			if err != nil {
				t.Fatalf("reconcileEtcdMemberReplacement() error = %v", err)
			}
			if result.RequeueAfter != 10*time.Second {
				t.Fatalf("expected a 10s requeue while peer-URL state is unknown, got %v", result)
			}
			for _, machine := range machines {
				stored := &clusterv1.Machine{}
				if err := managementClient.Get(ctx, types.NamespacedName{Namespace: machine.Namespace, Name: machine.Name}, stored); err != nil {
					t.Fatalf("expected machine %s to remain, got %v", machine.Name, err)
				}
			}
			condition := conditions.Get(oacp, string(controlplanev1alpha3.EtcdClusterHealthyCondition))
			if condition == nil || condition.Reason != controlplanev1alpha3.EtcdMemberReplacementPendingReason {
				t.Fatalf("expected EtcdMemberReplacementPending, got %+v", condition)
			}
		})
	}
}

func TestReconcileEtcdMemberReplacementAllowsScaleUp(t *testing.T) {
	ctx := context.Background()
	scheme := runtime.NewScheme()
	utilruntime.Must(corev1.AddToScheme(scheme))
	utilruntime.Must(clusterv1.AddToScheme(scheme))
	utilruntime.Must(controlplanev1alpha3.AddToScheme(scheme))

	oacp := testutils.NewOpenshiftAssistedControlPlane("test-namespace", "test-control-plane")
	oacp.Spec.Replicas = 3
	cluster := testutils.NewCluster("test-cluster", "test-namespace")
	cluster.Spec.InfrastructureRef.Kind = kubevirtClusterKind

	machines := make([]*clusterv1.Machine, 2)
	nodes := make([]client.Object, 2)
	for index := range machines {
		nodeName := fmt.Sprintf("node-%d", index)
		machine := testutils.NewMachineWithOwner("test-namespace", fmt.Sprintf("machine-%d", index), "test-cluster", oacp)
		machine.Status.NodeRef = clusterv1.MachineNodeReference{Name: nodeName}
		machines[index] = machine
		nodes[index] = &corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: nodeName},
			Status: corev1.NodeStatus{
				Addresses: []corev1.NodeAddress{{Type: corev1.NodeInternalIP, Address: fmt.Sprintf("10.0.0.%d", index+1)}},
			},
		}
	}

	managementClient := fakeclient.NewClientBuilder().WithScheme(scheme).WithObjects(machineObjects(machines)...).Build()
	workloadClient := fakeclient.NewClientBuilder().WithScheme(scheme).WithObjects(nodes...).Build()
	generator := &replacementClientGenerator{
		workloadClient: workloadClient,
		members: []workloadclient.EtcdMember{
			{ID: 1, Name: "node-0", PeerURLs: []string{"https://10.0.0.99:2380"}},
			{ID: 2, Name: "node-1", PeerURLs: []string{"https://10.0.0.2:2380"}},
		},
	}
	reconciler := &OpenshiftAssistedControlPlaneReconciler{
		Client:                  managementClient,
		Scheme:                  scheme,
		WorkloadClientGenerator: generator,
	}

	result, err := reconciler.reconcileEtcdMemberReplacement(
		ctx, oacp, cluster, collections.FromMachines(machines...), []byte("kubeconfig"), generator.members)
	if err != nil {
		t.Fatalf("reconcileEtcdMemberReplacement() error = %v", err)
	}
	if !result.IsZero() {
		t.Fatalf("expected no requeue so replica reconciliation can run, got %v", result)
	}
	for _, machine := range machines {
		stored := &clusterv1.Machine{}
		if err := managementClient.Get(ctx, types.NamespacedName{Namespace: machine.Namespace, Name: machine.Name}, stored); err != nil {
			t.Fatalf("expected machine %s to remain, got %v", machine.Name, err)
		}
	}
	condition := conditions.Get(oacp, string(controlplanev1alpha3.EtcdClusterHealthyCondition))
	if condition == nil || condition.Reason != controlplanev1alpha3.EtcdMemberReplacementPendingReason {
		t.Fatalf("expected EtcdMemberReplacementPending, got %+v", condition)
	}
}

func TestReconcileEtcdMemberReplacementKeepsPendingWhenExpectedMemberIsMissing(t *testing.T) {
	ctx := context.Background()
	scheme := runtime.NewScheme()
	utilruntime.Must(corev1.AddToScheme(scheme))
	utilruntime.Must(clusterv1.AddToScheme(scheme))
	utilruntime.Must(controlplanev1alpha3.AddToScheme(scheme))

	oacp := testutils.NewOpenshiftAssistedControlPlane("test-namespace", "test-control-plane")
	oacp.Spec.Replicas = 3
	cluster := testutils.NewCluster("test-cluster", "test-namespace")
	cluster.Spec.InfrastructureRef.Kind = kubevirtClusterKind

	machines := make([]*clusterv1.Machine, 3)
	nodes := make([]client.Object, 3)
	for index := range machines {
		nodeName := fmt.Sprintf("node-%d", index)
		machine := testutils.NewMachineWithOwner("test-namespace", fmt.Sprintf("machine-%d", index), "test-cluster", oacp)
		machine.Status.NodeRef = clusterv1.MachineNodeReference{Name: nodeName}
		machines[index] = machine
		nodes[index] = &corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: nodeName},
			Status: corev1.NodeStatus{
				Addresses: []corev1.NodeAddress{{Type: corev1.NodeInternalIP, Address: fmt.Sprintf("10.0.0.%d", index+1)}},
			},
		}
	}

	managementClient := fakeclient.NewClientBuilder().WithScheme(scheme).WithObjects(machineObjects(machines)...).Build()
	workloadClient := fakeclient.NewClientBuilder().WithScheme(scheme).WithObjects(nodes...).Build()
	generator := &replacementClientGenerator{
		workloadClient: workloadClient,
		members: []workloadclient.EtcdMember{
			{ID: 1, Name: "node-0", PeerURLs: []string{"https://10.0.0.1:2380"}},
			{ID: 2, Name: "node-1", PeerURLs: []string{"https://10.0.0.2:2380"}},
		},
	}
	reconciler := &OpenshiftAssistedControlPlaneReconciler{
		Client:                  managementClient,
		Scheme:                  scheme,
		WorkloadClientGenerator: generator,
	}

	result, err := reconciler.reconcileEtcdMemberReplacement(
		ctx, oacp, cluster, collections.FromMachines(machines...), []byte("kubeconfig"), generator.members)
	if err != nil {
		t.Fatalf("reconcileEtcdMemberReplacement() error = %v", err)
	}
	if !result.IsZero() {
		t.Fatalf("expected no requeue so replica reconciliation can run, got %v", result)
	}
	condition := conditions.Get(oacp, string(controlplanev1alpha3.EtcdClusterHealthyCondition))
	if condition == nil || condition.Reason != controlplanev1alpha3.EtcdMemberReplacementPendingReason {
		t.Fatalf("expected EtcdMemberReplacementPending, got %+v", condition)
	}
}

func TestReconcileEtcdMembersRemovesOneOrphanAndRequeues(t *testing.T) {
	ctx := context.Background()
	scheme := runtime.NewScheme()
	utilruntime.Must(corev1.AddToScheme(scheme))
	utilruntime.Must(clusterv1.AddToScheme(scheme))
	utilruntime.Must(controlplanev1alpha3.AddToScheme(scheme))

	oacp := testutils.NewOpenshiftAssistedControlPlane("test-namespace", "test-control-plane")
	oacp.Spec.Replicas = 3
	cluster := testutils.NewCluster("test-cluster", "test-namespace")
	cluster.Spec.InfrastructureRef.Kind = kubevirtClusterKind
	machine := testutils.NewMachineWithOwner("test-namespace", "machine-0", "test-cluster", oacp)
	machine.Status.NodeRef = clusterv1.MachineNodeReference{Name: "node-0"}
	kubeconfigSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "test-cluster-kubeconfig", Namespace: "test-namespace"},
		Data:       map[string][]byte{"value": []byte("kubeconfig")},
	}

	managementClient := fakeclient.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(machine, kubeconfigSecret).
		Build()
	workloadClient := fakeclient.NewClientBuilder().WithScheme(scheme).Build()
	generator := &replacementClientGenerator{
		workloadClient: workloadClient,
		members: []workloadclient.EtcdMember{
			{ID: 1, Name: "node-0", PeerURLs: []string{"https://10.0.0.1:2380"}},
			{ID: 98, Name: "orphan-node-1", PeerURLs: []string{"https://10.0.0.98:2380"}},
			{ID: 99, Name: "orphan-node-2", PeerURLs: []string{"https://10.0.0.99:2380"}},
		},
	}
	reconciler := &OpenshiftAssistedControlPlaneReconciler{
		Client:                  managementClient,
		Scheme:                  scheme,
		WorkloadClientGenerator: generator,
	}

	result, err := reconciler.reconcileEtcdMembers(ctx, oacp, cluster)
	if err != nil {
		t.Fatalf("reconcileEtcdMembers() error = %v", err)
	}
	if result.RequeueAfter != time.Second {
		t.Fatalf("expected a one-second requeue, got %v", result)
	}
	if len(generator.removedIDs) != 1 || generator.removedIDs[0] != 98 {
		t.Fatalf("expected only orphan member 98 to be removed, got %v", generator.removedIDs)
	}
}

func TestEtcdPeerURLsMatchNodeIPs(t *testing.T) {
	if !etcdPeerURLsMatchNodeIPs([]string{"https://10.0.0.1:2380"}, []string{"10.0.0.1"}) {
		t.Fatal("expected IPv4 peer URL to match node IP")
	}
	if !etcdPeerURLsMatchNodeIPs([]string{"https://[fd00::1]:2380"}, []string{"fd00:0:0:0:0:0:0:1"}) {
		t.Fatal("expected IPv6 peer URL to match node IP")
	}
	if etcdPeerURLsMatchNodeIPs([]string{"https://10.0.0.2:2380"}, []string{"10.0.0.1"}) {
		t.Fatal("expected stale IPv4 peer URL not to match node IP")
	}
	if etcdPeerURLsMatchNodeIPs([]string{}, []string{"10.0.0.1"}) {
		t.Fatal("expected empty peer URLs not to match node IP")
	}
}

func TestGetReleaseArchitecture(t *testing.T) {
	tests := []struct {
		name     string
		oacp     *controlplanev1alpha3.OpenshiftAssistedControlPlane
		expected string
	}{
		{
			name:     "nil control plane defaults to x86_64",
			oacp:     nil,
			expected: defaultReleaseArchitecture,
		},
		{
			name:     "empty architecture defaults to x86_64",
			oacp:     &controlplanev1alpha3.OpenshiftAssistedControlPlane{},
			expected: defaultReleaseArchitecture,
		},
		{
			name: "explicit x86_64 architecture is preserved",
			oacp: &controlplanev1alpha3.OpenshiftAssistedControlPlane{
				Spec: controlplanev1alpha3.OpenshiftAssistedControlPlaneSpec{
					OpenshiftAssistedConfigSpec: bootstrapv1alpha2.OpenshiftAssistedConfigSpec{
						CpuArchitecture: "x86_64",
					},
				},
			},
			expected: "x86_64",
		},
		{
			name: "explicit arm64 architecture is preserved",
			oacp: &controlplanev1alpha3.OpenshiftAssistedControlPlane{
				Spec: controlplanev1alpha3.OpenshiftAssistedControlPlaneSpec{
					OpenshiftAssistedConfigSpec: bootstrapv1alpha2.OpenshiftAssistedConfigSpec{
						CpuArchitecture: "arm64",
					},
				},
			},
			expected: "arm64",
		},
		{
			name: "explicit multi architecture is preserved",
			oacp: &controlplanev1alpha3.OpenshiftAssistedControlPlane{
				Spec: controlplanev1alpha3.OpenshiftAssistedControlPlaneSpec{
					OpenshiftAssistedConfigSpec: bootstrapv1alpha2.OpenshiftAssistedConfigSpec{
						CpuArchitecture: "multi",
					},
				},
			},
			expected: "multi",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := getReleaseArchitecture(test.oacp); got != test.expected {
				t.Fatalf("expected architecture %q, got %q", test.expected, got)
			}
		})
	}
}

func TestGetReleaseImageArchitecture(t *testing.T) {
	tests := []struct {
		name       string
		oacp       *controlplanev1alpha3.OpenshiftAssistedControlPlane
		childArchs []string
		expected   string
	}{
		{
			name:     "nil control plane defaults to x86_64",
			oacp:     nil,
			expected: defaultReleaseArchitecture,
		},
		{
			name: "arm64 without cluster label is preserved",
			oacp: &controlplanev1alpha3.OpenshiftAssistedControlPlane{
				Spec: controlplanev1alpha3.OpenshiftAssistedControlPlaneSpec{
					OpenshiftAssistedConfigSpec: bootstrapv1alpha2.OpenshiftAssistedConfigSpec{
						CpuArchitecture: "arm64",
					},
				},
			},
			expected: "arm64",
		},
		{
			name: "arm64 with no child configs is preserved",
			oacp: &controlplanev1alpha3.OpenshiftAssistedControlPlane{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-oacp",
					Namespace: "test",
					Labels: map[string]string{
						clusterv1.ClusterNameLabel: "test-cluster",
					},
				},
				Spec: controlplanev1alpha3.OpenshiftAssistedControlPlaneSpec{
					OpenshiftAssistedConfigSpec: bootstrapv1alpha2.OpenshiftAssistedConfigSpec{
						CpuArchitecture: "arm64",
					},
				},
			},
			expected: "arm64",
		},
		{
			name: "empty and arm64 child configs select multi",
			oacp: &controlplanev1alpha3.OpenshiftAssistedControlPlane{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-oacp",
					Namespace: "test",
					Labels: map[string]string{
						clusterv1.ClusterNameLabel: "test-cluster",
					},
				},
				Spec: controlplanev1alpha3.OpenshiftAssistedControlPlaneSpec{
					OpenshiftAssistedConfigSpec: bootstrapv1alpha2.OpenshiftAssistedConfigSpec{
						CpuArchitecture: defaultReleaseArchitecture,
					},
				},
			},
			childArchs: []string{"", "arm64"},
			expected:   multiReleaseArchitecture,
		},
		{
			name: "explicit multi overrides a stale child architecture",
			oacp: &controlplanev1alpha3.OpenshiftAssistedControlPlane{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-oacp",
					Namespace: "test",
					Labels: map[string]string{
						clusterv1.ClusterNameLabel: "test-cluster",
					},
				},
				Spec: controlplanev1alpha3.OpenshiftAssistedControlPlaneSpec{
					OpenshiftAssistedConfigSpec: bootstrapv1alpha2.OpenshiftAssistedConfigSpec{
						CpuArchitecture: multiReleaseArchitecture,
					},
				},
			},
			childArchs: []string{defaultReleaseArchitecture},
			expected:   multiReleaseArchitecture,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			scheme := runtime.NewScheme()
			utilruntime.Must(controlplanev1alpha3.AddToScheme(scheme))
			utilruntime.Must(bootstrapv1alpha2.AddToScheme(scheme))

			objects := make([]client.Object, 0, len(test.childArchs))
			for index, architecture := range test.childArchs {
				objects = append(objects, &bootstrapv1alpha2.OpenshiftAssistedConfig{
					ObjectMeta: metav1.ObjectMeta{
						Name:      fmt.Sprintf("config-%d", index),
						Namespace: "test",
						Labels: map[string]string{
							clusterv1.ClusterNameLabel: "test-cluster",
						},
					},
					Spec: bootstrapv1alpha2.OpenshiftAssistedConfigSpec{
						CpuArchitecture: architecture,
					},
				})
			}

			k8sClient := fakeclient.NewClientBuilder().
				WithScheme(scheme).
				WithObjects(objects...).
				Build()

			architecture, err := getReleaseImageArchitecture(context.Background(), k8sClient, test.oacp)
			if err != nil {
				t.Fatalf("getReleaseImageArchitecture() error = %v", err)
			}
			if architecture != test.expected {
				t.Fatalf("expected architecture %q, got %q", test.expected, architecture)
			}
		})
	}
}

func TestNormalizedOpenshiftAssistedConfigSpec(t *testing.T) {
	tests := []struct {
		name              string
		architecture      string
		expectedBootstrap string
	}{
		{
			name:              "empty architecture defaults bootstrap to x86_64",
			architecture:      "",
			expectedBootstrap: defaultReleaseArchitecture,
		},
		{
			name:              "multi release architecture uses concrete bootstrap architecture",
			architecture:      multiReleaseArchitecture,
			expectedBootstrap: defaultReleaseArchitecture,
		},
		{
			name:              "arm64 architecture is preserved for bootstrap",
			architecture:      "arm64",
			expectedBootstrap: "arm64",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			oacp := &controlplanev1alpha3.OpenshiftAssistedControlPlane{
				Spec: controlplanev1alpha3.OpenshiftAssistedControlPlaneSpec{
					OpenshiftAssistedConfigSpec: bootstrapv1alpha2.OpenshiftAssistedConfigSpec{
						CpuArchitecture:  test.architecture,
						SSHAuthorizedKey: "test-ssh-key",
					},
				},
			}

			spec := normalizedOpenshiftAssistedConfigSpec(oacp)

			if spec.CpuArchitecture != test.expectedBootstrap {
				t.Fatalf("expected bootstrap architecture %q, got %q", test.expectedBootstrap, spec.CpuArchitecture)
			}
			if spec.SSHAuthorizedKey != oacp.Spec.OpenshiftAssistedConfigSpec.SSHAuthorizedKey {
				t.Fatalf("expected SSH key %q, got %q", oacp.Spec.OpenshiftAssistedConfigSpec.SSHAuthorizedKey, spec.SSHAuthorizedKey)
			}
		})
	}
}

func TestIsMachineUpToDateDefaultsStoredArchitecture(t *testing.T) {
	ctx := context.Background()
	scheme := runtime.NewScheme()
	utilruntime.Must(controlplanev1alpha3.AddToScheme(scheme))
	utilruntime.Must(bootstrapv1alpha2.AddToScheme(scheme))
	utilruntime.Must(clusterv1.AddToScheme(scheme))

	oacp := testutils.NewOpenshiftAssistedControlPlane("test", "test-control-plane")
	machine := testutils.NewMachineWithOwner("test", "test-machine", "test-cluster", oacp)
	machine.Spec.Bootstrap.ConfigRef = clusterv1.ContractVersionedObjectReference{
		Name: "test-bootstrap",
	}
	bootstrapConfig := &bootstrapv1alpha2.OpenshiftAssistedConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-bootstrap",
			Namespace: "test",
		},
		Spec: bootstrapv1alpha2.OpenshiftAssistedConfigSpec{},
	}

	reconciler := &OpenshiftAssistedControlPlaneReconciler{
		Client: fakeclient.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(machine, bootstrapConfig).
			Build(),
	}

	if !reconciler.isMachineUpToDate(ctx, machine, oacp) {
		t.Fatal("expected machine to be up to date when the stored architecture is empty")
	}
}
