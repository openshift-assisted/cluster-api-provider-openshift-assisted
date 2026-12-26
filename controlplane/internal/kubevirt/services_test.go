package kubevirt_test

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	controlplanev1alpha3 "github.com/openshift-assisted/cluster-api-provider-openshift-assisted/controlplane/api/v1alpha3"
	"github.com/openshift-assisted/cluster-api-provider-openshift-assisted/controlplane/internal/kubevirt"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/intstr"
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

	It("should keep the initial pod-network ingress Service selectorless until NodePort passthrough is ready", func() {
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
		Expect(ingressSvc.Spec.Ports).To(HaveLen(2))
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
		Expect(ingressSvc.Spec.Ports).To(HaveLen(2))
	})

	It("should preserve a legacy selectorless pod-network Service until NodePort passthrough is ready", func() {
		legacyService := &corev1.Service{
			ObjectMeta: metav1.ObjectMeta{
				Name:            "test-cluster-ingress",
				Namespace:       "test-ns",
				ResourceVersion: "1",
			},
			Spec: corev1.ServiceSpec{
				Ports: []corev1.ServicePort{
					{Name: "https", Port: 443},
					{Name: "http", Port: 80},
				},
			},
		}
		fakeClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(oacp, legacyService).Build()

		_, err := kubevirt.EnsureExternalAccessServices(ctx, fakeClient, oacp, "test-cluster", "test-ns")
		Expect(err).NotTo(HaveOccurred())

		ingressSvc := &corev1.Service{}
		err = fakeClient.Get(ctx, client.ObjectKey{Name: "test-cluster-ingress", Namespace: "test-ns"}, ingressSvc)
		Expect(err).NotTo(HaveOccurred())
		Expect(ingressSvc.Spec.Selector).To(BeEmpty())
		Expect(ingressSvc.Spec.Ports).To(HaveLen(2))
	})

	It("should preserve a configured pod-network HTTPS NodePort target", func() {
		nodePortService := legacyIngressService()
		nodePortService.Spec.Selector = map[string]string{
			"cluster.x-k8s.io/cluster-name": "test-cluster",
			"kubevirt.io":                   "virt-launcher",
		}
		nodePortService.Spec.Ports = []corev1.ServicePort{{
			Name:       "https",
			Port:       443,
			TargetPort: intstr.FromInt(31234),
		}}
		fakeClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(oacp, nodePortService).Build()

		_, err := kubevirt.EnsureExternalAccessServices(ctx, fakeClient, oacp, "test-cluster", "test-ns")
		Expect(err).NotTo(HaveOccurred())

		ingressSvc := &corev1.Service{}
		err = fakeClient.Get(ctx, client.ObjectKey{Name: "test-cluster-ingress", Namespace: "test-ns"}, ingressSvc)
		Expect(err).NotTo(HaveOccurred())
		Expect(ingressSvc.Spec.Selector).To(Equal(map[string]string{
			"cluster.x-k8s.io/cluster-name": "test-cluster",
			"kubevirt.io":                   "virt-launcher",
		}))
		Expect(ingressSvc.Spec.Ports).To(HaveLen(1))
		Expect(ingressSvc.Spec.Ports[0].TargetPort.IntValue()).To(Equal(31234))
	})

	It("should be idempotent on re-creation", func() {
		fakeClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(oacp).Build()

		_, err := kubevirt.EnsureExternalAccessServices(ctx, fakeClient, oacp, "test-cluster", "test-ns")
		Expect(err).NotTo(HaveOccurred())

		_, err = kubevirt.EnsureExternalAccessServices(ctx, fakeClient, oacp, "test-cluster", "test-ns")
		Expect(err).NotTo(HaveOccurred())
	})

})

var _ = Describe("EnsureIngressNodePortPassthrough", func() {
	var (
		ctx          context.Context
		scheme       *runtime.Scheme
		infraClient  client.Client
		tenantClient client.Client
		oacp         *controlplanev1alpha3.OpenshiftAssistedControlPlane
	)

	BeforeEach(func() {
		ctx = context.Background()
		scheme = runtime.NewScheme()
		utilruntime.Must(corev1.AddToScheme(scheme))
		utilruntime.Must(controlplanev1alpha3.AddToScheme(scheme))
		ingressControllerSchemeBuilder := runtime.NewSchemeBuilder(func(s *runtime.Scheme) error {
			s.AddKnownTypeWithName(
				schema.GroupVersionKind{Group: "operator.openshift.io", Version: "v1", Kind: "IngressController"},
				&unstructured.Unstructured{},
			)
			s.AddKnownTypeWithName(
				schema.GroupVersionKind{Group: "operator.openshift.io", Version: "v1", Kind: "IngressControllerList"},
				&unstructured.UnstructuredList{},
			)
			return nil
		})
		utilruntime.Must(ingressControllerSchemeBuilder.AddToScheme(scheme))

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
		infraClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(
			oacp,
			legacyIngressService(),
		).Build()
		tenantIngressController := tenantIngressController("NodePortService")
		tenantClient = fake.NewClientBuilder().WithScheme(scheme).
			WithStatusSubresource(tenantIngressController).
			WithObjects(
				tenantIngressController,
				tenantRouterNodePortService(31234),
			).Build()
	})

	It("configures the guest NodePort and infra HTTPS Service selector", func() {
		nodePort, err := kubevirt.EnsureIngressNodePortPassthrough(
			ctx,
			infraClient,
			tenantClient,
			oacp,
			"test-cluster",
			"test-ns",
		)
		Expect(err).NotTo(HaveOccurred())
		Expect(nodePort).To(Equal(int32(31234)))

		ingressController := &unstructured.Unstructured{}
		ingressController.SetGroupVersionKind(schema.GroupVersionKind{
			Group:   "operator.openshift.io",
			Version: "v1",
			Kind:    "IngressController",
		})
		Expect(tenantClient.Get(ctx, client.ObjectKey{
			Name:      "default",
			Namespace: "openshift-ingress-operator",
		}, ingressController)).To(Succeed())
		strategyType, _, _ := unstructured.NestedString(
			ingressController.Object,
			"spec",
			"endpointPublishingStrategy",
			"type",
		)
		Expect(strategyType).To(Equal("NodePortService"))
		statusStrategyType, _, _ := unstructured.NestedString(
			ingressController.Object,
			"status",
			"endpointPublishingStrategy",
			"type",
		)
		Expect(statusStrategyType).To(Equal("NodePortService"))

		ingressSvc := &corev1.Service{}
		Expect(infraClient.Get(ctx, client.ObjectKey{
			Name:      "test-cluster-ingress",
			Namespace: "test-ns",
		}, ingressSvc)).To(Succeed())
		Expect(ingressSvc.Spec.Selector).To(Equal(map[string]string{
			"cluster.x-k8s.io/cluster-name": "test-cluster",
			"kubevirt.io":                   "virt-launcher",
		}))
		Expect(ingressSvc.Spec.Ports).To(HaveLen(1))
		Expect(ingressSvc.Spec.Ports[0].TargetPort.IntValue()).To(Equal(31234))
	})

	It("does not migrate an admitted HostNetwork controller", func() {
		tenantIngressController := tenantIngressController("HostNetwork")
		tenantClient = fake.NewClientBuilder().WithScheme(scheme).
			WithStatusSubresource(tenantIngressController).
			WithObjects(tenantIngressController).
			Build()

		nodePort, err := kubevirt.EnsureIngressNodePortPassthrough(
			ctx,
			infraClient,
			tenantClient,
			oacp,
			"test-cluster",
			"test-ns",
		)
		Expect(err).NotTo(HaveOccurred())
		Expect(nodePort).To(Equal(int32(0)))

		ingressController := &unstructured.Unstructured{}
		ingressController.SetGroupVersionKind(ingressControllerGVK)
		Expect(tenantClient.Get(ctx, client.ObjectKey{
			Name:      "default",
			Namespace: "openshift-ingress-operator",
		}, ingressController)).To(Succeed())
		specStrategyType, _, _ := unstructured.NestedString(
			ingressController.Object,
			"spec",
			"endpointPublishingStrategy",
			"type",
		)
		statusStrategyType, _, _ := unstructured.NestedString(
			ingressController.Object,
			"status",
			"endpointPublishingStrategy",
			"type",
		)
		Expect(specStrategyType).To(Equal("HostNetwork"))
		Expect(statusStrategyType).To(Equal("HostNetwork"))

		ingressSvc := &corev1.Service{}
		Expect(infraClient.Get(ctx, client.ObjectKey{
			Name:      "test-cluster-ingress",
			Namespace: "test-ns",
		}, ingressSvc)).To(Succeed())
		Expect(ingressSvc.Spec.Selector).To(BeEmpty())
		Expect(ingressSvc.Spec.Ports).To(HaveLen(2))
	})

	It("does not change bridge networking", func() {
		bridgeOACP := oacp.DeepCopy()
		bridgeOACP.Spec.Config.APIVIPs = []string{"192.0.2.10"}
		bridgeOACP.Spec.Config.IngressVIPs = []string{"192.0.2.11"}

		nodePort, err := kubevirt.EnsureIngressNodePortPassthrough(
			ctx,
			infraClient,
			tenantClient,
			bridgeOACP,
			"test-cluster",
			"test-ns",
		)
		Expect(err).NotTo(HaveOccurred())
		Expect(nodePort).To(Equal(int32(0)))

		ingressSvc := &corev1.Service{}
		Expect(infraClient.Get(ctx, client.ObjectKey{
			Name:      "test-cluster-ingress",
			Namespace: "test-ns",
		}, ingressSvc)).To(Succeed())
		Expect(ingressSvc.Spec.Selector).To(BeEmpty())
		Expect(ingressSvc.Spec.Ports).To(HaveLen(2))
	})

	It("waits when NodePortService has not been admitted", func() {
		tenantIngressController := tenantIngressControllerStrategies("NodePortService", "HostNetwork")
		tenantClient = fake.NewClientBuilder().WithScheme(scheme).
			WithStatusSubresource(tenantIngressController).
			WithObjects(
				tenantIngressController,
				tenantRouterNodePortService(31234),
			).Build()

		nodePort, err := kubevirt.EnsureIngressNodePortPassthrough(
			ctx,
			infraClient,
			tenantClient,
			oacp,
			"test-cluster",
			"test-ns",
		)
		Expect(err).NotTo(HaveOccurred())
		Expect(nodePort).To(Equal(int32(0)))

		ingressController := &unstructured.Unstructured{}
		ingressController.SetGroupVersionKind(ingressControllerGVK)
		Expect(tenantClient.Get(ctx, client.ObjectKey{
			Name:      "default",
			Namespace: "openshift-ingress-operator",
		}, ingressController)).To(Succeed())
		statusStrategyType, _, _ := unstructured.NestedString(
			ingressController.Object,
			"status",
			"endpointPublishingStrategy",
			"type",
		)
		Expect(statusStrategyType).To(Equal("HostNetwork"))
	})
})

var _ = Describe("GenerateTenantIngressNodePortServiceManifests", func() {
	It("configures the default controller before admission", func() {
		manifests := kubevirt.GenerateTenantIngressNodePortServiceManifests()
		Expect(manifests).To(HaveLen(1))
		Expect(manifests[0].Filename).To(Equal("cluster-ingress-default-ingresscontroller.yaml"))
		Expect(manifests[0].Content).To(ContainSubstring("kind: IngressController"))
		Expect(manifests[0].Content).To(ContainSubstring("name: default"))
		Expect(manifests[0].Content).To(ContainSubstring("type: NodePortService"))
		Expect(manifests[0].Content).To(ContainSubstring("protocol: TCP"))
	})
})

func legacyIngressService() *corev1.Service {
	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:            "test-cluster-ingress",
			Namespace:       "test-ns",
			ResourceVersion: "1",
		},
		Spec: corev1.ServiceSpec{
			Ports: []corev1.ServicePort{
				{Name: "https", Port: 443},
				{Name: "http", Port: 80},
			},
		},
	}
}

func tenantIngressController(strategyType string) *unstructured.Unstructured {
	return tenantIngressControllerStrategies(strategyType, strategyType)
}

func tenantIngressControllerStrategies(specStrategyType, statusStrategyType string) *unstructured.Unstructured {
	ingressController := &unstructured.Unstructured{}
	ingressController.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   "operator.openshift.io",
		Version: "v1",
		Kind:    "IngressController",
	})
	ingressController.SetName("default")
	ingressController.SetNamespace("openshift-ingress-operator")
	Expect(unstructured.SetNestedField(ingressController.Object, specStrategyType, "spec", "endpointPublishingStrategy", "type"))
	Expect(unstructured.SetNestedField(ingressController.Object, statusStrategyType, "status", "endpointPublishingStrategy", "type"))
	return ingressController
}

func tenantRouterNodePortService(nodePort int32) *corev1.Service {
	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "router-nodeport-default",
			Namespace: "openshift-ingress",
		},
		Spec: corev1.ServiceSpec{
			Ports: []corev1.ServicePort{{
				Name:     "https",
				Port:     443,
				NodePort: nodePort,
			}},
		},
	}
}
