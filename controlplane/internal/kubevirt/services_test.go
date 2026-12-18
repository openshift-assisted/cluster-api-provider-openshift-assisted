package kubevirt_test

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	controlplanev1alpha3 "github.com/openshift-assisted/cluster-api-provider-openshift-assisted/controlplane/api/v1alpha3"
	"github.com/openshift-assisted/cluster-api-provider-openshift-assisted/controlplane/internal/kubevirt"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

var _ = Describe("EnsureExternalAccessServices", func() {
	var (
		ctx        context.Context
		scheme     *runtime.Scheme
		fakeClient client.Client
		oacp       *controlplanev1alpha3.OpenshiftAssistedControlPlane
	)

	BeforeEach(func() {
		ctx = context.Background()
		scheme = runtime.NewScheme()
		utilruntime.Must(corev1.AddToScheme(scheme))
		utilruntime.Must(controlplanev1alpha3.AddToScheme(scheme))

		oacp = &controlplanev1alpha3.OpenshiftAssistedControlPlane{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-cluster",
				Namespace: "test-ns",
				UID:       "test-uid",
			},
			Spec: controlplanev1alpha3.OpenshiftAssistedControlPlaneSpec{
				Config: controlplanev1alpha3.OpenshiftAssistedControlPlaneConfigSpec{
					BaseDomain: "apps.mgmt.example.com",
				},
			},
		}
	})

	It("should create API and Ingress services with correct ports", func() {
		fakeClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(oacp).Build()

		ips, err := kubevirt.EnsureExternalAccessServices(ctx, fakeClient, oacp, "test-cluster", "test-ns")
		Expect(err).NotTo(HaveOccurred())
		Expect(ips).NotTo(BeNil())

		apiSvc := &corev1.Service{}
		err = fakeClient.Get(ctx, client.ObjectKey{Name: "test-cluster-api", Namespace: "test-ns"}, apiSvc)
		Expect(err).NotTo(HaveOccurred())
		Expect(apiSvc.Spec.Type).To(Equal(corev1.ServiceTypeClusterIP))
		Expect(apiSvc.Spec.Ports).To(HaveLen(4))

		portNames := make([]string, 0, len(apiSvc.Spec.Ports))
		for _, p := range apiSvc.Spec.Ports {
			portNames = append(portNames, p.Name)
		}
		Expect(portNames).To(ContainElements("api", "mcs", "api-route", "mcs-nodeport"))

		ingressSvc := &corev1.Service{}
		err = fakeClient.Get(ctx, client.ObjectKey{Name: "test-cluster-ingress", Namespace: "test-ns"}, ingressSvc)
		Expect(err).NotTo(HaveOccurred())
		Expect(ingressSvc.Spec.Ports).To(HaveLen(2))
	})

	It("should use a selectorless ingress Service for pod networking", func() {
		fakeClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(oacp).Build()

		_, err := kubevirt.EnsureExternalAccessServices(ctx, fakeClient, oacp, "test-cluster", "test-ns")
		Expect(err).NotTo(HaveOccurred())

		apiSvc := &corev1.Service{}
		err = fakeClient.Get(ctx, client.ObjectKey{Name: "test-cluster-api", Namespace: "test-ns"}, apiSvc)
		Expect(err).NotTo(HaveOccurred())
		Expect(apiSvc.Spec.Selector["cluster.x-k8s.io/cluster-name"]).To(Equal("test-cluster"))
		Expect(apiSvc.Spec.Selector["cluster.x-k8s.io/role"]).To(Equal("control-plane"))

		ingressSvc := &corev1.Service{}
		err = fakeClient.Get(ctx, client.ObjectKey{Name: "test-cluster-ingress", Namespace: "test-ns"}, ingressSvc)
		Expect(err).NotTo(HaveOccurred())
		Expect(ingressSvc.Spec.Selector).To(BeEmpty())
	})

	It("should retain the control-plane ingress selector for bridge networking", func() {
		bridgeOACP := oacp.DeepCopy()
		bridgeOACP.Spec.Config.APIVIPs = []string{"192.0.2.10"}
		bridgeOACP.Spec.Config.IngressVIPs = []string{"192.0.2.11"}
		fakeClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(bridgeOACP).Build()

		_, err := kubevirt.EnsureExternalAccessServices(ctx, fakeClient, bridgeOACP, "test-cluster", "test-ns")
		Expect(err).NotTo(HaveOccurred())

		ingressSvc := &corev1.Service{}
		err = fakeClient.Get(ctx, client.ObjectKey{Name: "test-cluster-ingress", Namespace: "test-ns"}, ingressSvc)
		Expect(err).NotTo(HaveOccurred())
		Expect(ingressSvc.Spec.Selector["cluster.x-k8s.io/cluster-name"]).To(Equal("test-cluster"))
		Expect(ingressSvc.Spec.Selector["cluster.x-k8s.io/role"]).To(Equal("control-plane"))
	})

	It("should be idempotent on re-creation", func() {
		fakeClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(oacp).Build()

		_, err := kubevirt.EnsureExternalAccessServices(ctx, fakeClient, oacp, "test-cluster", "test-ns")
		Expect(err).NotTo(HaveOccurred())

		_, err = kubevirt.EnsureExternalAccessServices(ctx, fakeClient, oacp, "test-cluster", "test-ns")
		Expect(err).NotTo(HaveOccurred())
	})

	It("should create ingress Endpoints only for nodes with ready tenant routers", func() {
		ctx := context.Background()
		scheme := runtime.NewScheme()
		utilruntime.Must(corev1.AddToScheme(scheme))
		utilruntime.Must(controlplanev1alpha3.AddToScheme(scheme))
		infraClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(oacp).Build()
		tenantClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
			tenantNode("router-node", "10.128.1.10"),
			tenantNode("idle-node", "10.128.1.11"),
			tenantRouterPod("router-ready", "router-node", true),
			tenantRouterPod("router-unready", "idle-node", false),
		).Build()

		_, err := kubevirt.EnsureExternalAccessServices(ctx, infraClient, oacp, "test-cluster", "test-ns")
		Expect(err).NotTo(HaveOccurred())
		err = kubevirt.EnsureIngressServiceEndpoints(ctx, infraClient, tenantClient, oacp, "test-cluster", "test-ns")
		Expect(err).NotTo(HaveOccurred())

		endpoints := &corev1.Endpoints{} //nolint:staticcheck // core Endpoints intentionally used for restricted endpoints admission.
		err = infraClient.Get(ctx, client.ObjectKey{Name: "test-cluster-ingress", Namespace: "test-ns"}, endpoints)
		Expect(err).NotTo(HaveOccurred())
		Expect(endpoints.Subsets).To(HaveLen(1))
		Expect(endpoints.Subsets[0].Addresses).To(Equal([]corev1.EndpointAddress{{IP: "10.128.1.10"}}))
		Expect(endpoints.Subsets[0].Ports).To(Equal([]corev1.EndpointPort{
			{Name: "https", Port: 443, Protocol: corev1.ProtocolTCP},
			{Name: "http", Port: 80, Protocol: corev1.ProtocolTCP},
		}))
	})

	It("should remove stale ingress Endpoints when no tenant router is ready", func() {
		ctx := context.Background()
		scheme := runtime.NewScheme()
		utilruntime.Must(corev1.AddToScheme(scheme))
		utilruntime.Must(controlplanev1alpha3.AddToScheme(scheme))
		infraClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(oacp).Build()
		tenantClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
			tenantNode("idle-node", "10.128.1.11"),
			tenantRouterPod("router-unready", "idle-node", false),
		).Build()

		_, err := kubevirt.EnsureExternalAccessServices(ctx, infraClient, oacp, "test-cluster", "test-ns")
		Expect(err).NotTo(HaveOccurred())
		err = kubevirt.EnsureIngressServiceEndpoints(ctx, infraClient, tenantClient, oacp, "test-cluster", "test-ns")
		Expect(err).NotTo(HaveOccurred())

		endpoints := &corev1.Endpoints{} //nolint:staticcheck // core Endpoints intentionally used for restricted endpoints admission.
		err = infraClient.Get(ctx, client.ObjectKey{Name: "test-cluster-ingress", Namespace: "test-ns"}, endpoints)
		Expect(err).NotTo(HaveOccurred())
		Expect(endpoints.Subsets).To(BeEmpty())
	})
})

func tenantNode(name, ip string) *corev1.Node {
	return &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Status: corev1.NodeStatus{
			Addresses: []corev1.NodeAddress{{Type: corev1.NodeInternalIP, Address: ip}},
		},
	}
}

func tenantRouterPod(name, nodeName string, ready bool) *corev1.Pod {
	conditionStatus := corev1.ConditionFalse
	if ready {
		conditionStatus = corev1.ConditionTrue
	}
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: "openshift-ingress",
			Labels: map[string]string{
				"ingresscontroller.operator.openshift.io/deployment-ingresscontroller": "default",
			},
		},
		Spec: corev1.PodSpec{NodeName: nodeName},
		Status: corev1.PodStatus{
			Phase:      corev1.PodRunning,
			Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: conditionStatus}},
		},
	}
}
