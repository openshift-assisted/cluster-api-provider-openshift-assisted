package kubevirt_test

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	controlplanev1alpha3 "github.com/openshift-assisted/cluster-api-provider-openshift-assisted/controlplane/api/v1alpha3"
	"github.com/openshift-assisted/cluster-api-provider-openshift-assisted/controlplane/internal/kubevirt"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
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

	It("creates only the API Service for pod networking", func() {
		fakeClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(oacp).Build()

		dnsConfig, err := kubevirt.EnsureExternalAccessServices(ctx, fakeClient, oacp, "test-cluster", "test-ns", false)
		Expect(err).NotTo(HaveOccurred())
		Expect(dnsConfig).NotTo(BeNil())

		apiService := &corev1.Service{}
		Expect(fakeClient.Get(ctx, client.ObjectKey{
			Name:      "test-cluster-api",
			Namespace: "test-ns",
		}, apiService)).To(Succeed())
		Expect(apiService.Spec.Type).To(Equal(corev1.ServiceTypeClusterIP))
		Expect(apiService.Spec.Ports).To(HaveLen(4))

		ingressService := &corev1.Service{}
		err = fakeClient.Get(ctx, client.ObjectKey{
			Name:      "test-cluster-ingress",
			Namespace: "test-ns",
		}, ingressService)
		Expect(apierrors.IsNotFound(err)).To(BeTrue())
	})

	It("leaves a legacy ingress Service untouched during pod-network upgrade", func() {
		legacyService := legacyIngressService()
		fakeClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(
			oacp,
			legacyService,
		).Build()

		_, err := kubevirt.EnsureExternalAccessServices(ctx, fakeClient, oacp, "test-cluster", "test-ns", false)
		Expect(err).NotTo(HaveOccurred())

		ingressService := &corev1.Service{}
		Expect(fakeClient.Get(ctx, client.ObjectKey{
			Name:      "test-cluster-ingress",
			Namespace: "test-ns",
		}, ingressService)).To(Succeed())
		Expect(ingressService.Spec.Selector).To(BeEmpty())
		Expect(ingressService.Spec.Ports).To(HaveLen(2))
		Expect(ingressService.Spec.Ports[0].TargetPort.IntValue()).To(Equal(443))
		Expect(ingressService.Spec.Ports[1].TargetPort.IntValue()).To(Equal(80))
	})

	It("retains the control-plane ingress selector for bridge networking", func() {
		bridgeOACP := oacp.DeepCopy()
		bridgeOACP.Spec.Config.APIVIPs = []string{"192.0.2.10"}
		bridgeOACP.Spec.Config.IngressVIPs = []string{"192.0.2.11"}
		fakeClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(bridgeOACP).Build()

		_, err := kubevirt.EnsureExternalAccessServices(ctx, fakeClient, bridgeOACP, "test-cluster", "test-ns", false)
		Expect(err).NotTo(HaveOccurred())

		ingressService := &corev1.Service{}
		Expect(fakeClient.Get(ctx, client.ObjectKey{
			Name:      "test-cluster-ingress",
			Namespace: "test-ns",
		}, ingressService)).To(Succeed())
		Expect(ingressService.Spec.Selector).To(Equal(map[string]string{
			"cluster.x-k8s.io/cluster-name": "test-cluster",
			"cluster.x-k8s.io/role":         "control-plane",
		}))
		Expect(ingressService.Spec.Ports).To(HaveLen(2))
	})

	It("restores bridge ports after pod-network passthrough", func() {
		bridgeOACP := oacp.DeepCopy()
		bridgeOACP.Spec.Config.APIVIPs = []string{"192.0.2.10"}
		bridgeOACP.Spec.Config.IngressVIPs = []string{"192.0.2.11"}
		ingressService := legacyIngressService()
		ingressService.Spec.Selector = map[string]string{
			"cluster.x-k8s.io/cluster-name": "test-cluster",
			"cluster.x-k8s.io/role":         "control-plane",
			"kubevirt.io":                   "virt-launcher",
		}
		ingressService.Spec.Ports = []corev1.ServicePort{{
			Name:       "https",
			Port:       443,
			TargetPort: intstr.FromInt(31234),
			Protocol:   corev1.ProtocolTCP,
		}}
		fakeClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(
			bridgeOACP,
			ingressService,
		).Build()

		_, err := kubevirt.EnsureExternalAccessServices(ctx, fakeClient, bridgeOACP, "test-cluster", "test-ns", false)
		Expect(err).NotTo(HaveOccurred())

		updatedService := &corev1.Service{}
		Expect(fakeClient.Get(ctx, client.ObjectKey{
			Name:      "test-cluster-ingress",
			Namespace: "test-ns",
		}, updatedService)).To(Succeed())
		Expect(updatedService.Spec.Selector).To(Equal(map[string]string{
			"cluster.x-k8s.io/cluster-name": "test-cluster",
			"cluster.x-k8s.io/role":         "control-plane",
		}))
		Expect(updatedService.Spec.Ports).To(HaveLen(2))
		Expect(updatedService.Spec.Ports[0].TargetPort.IntValue()).To(Equal(443))
		Expect(updatedService.Spec.Ports[1].TargetPort.IntValue()).To(Equal(80))
	})

	It("is idempotent", func() {
		bridgeOACP := oacp.DeepCopy()
		bridgeOACP.Spec.Config.APIVIPs = []string{"192.0.2.10"}
		bridgeOACP.Spec.Config.IngressVIPs = []string{"192.0.2.11"}
		fakeClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(bridgeOACP).Build()

		_, err := kubevirt.EnsureExternalAccessServices(ctx, fakeClient, bridgeOACP, "test-cluster", "test-ns", false)
		Expect(err).NotTo(HaveOccurred())
		firstReconcile := &corev1.Service{}
		Expect(fakeClient.Get(ctx, client.ObjectKey{
			Name:      "test-cluster-ingress",
			Namespace: "test-ns",
		}, firstReconcile)).To(Succeed())

		_, err = kubevirt.EnsureExternalAccessServices(ctx, fakeClient, bridgeOACP, "test-cluster", "test-ns", false)
		Expect(err).NotTo(HaveOccurred())
		secondReconcile := &corev1.Service{}
		Expect(fakeClient.Get(ctx, client.ObjectKey{
			Name:      "test-cluster-ingress",
			Namespace: "test-ns",
		}, secondReconcile)).To(Succeed())
		Expect(secondReconcile.Spec).To(Equal(firstReconcile.Spec))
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
		routeSchemeBuilder := runtime.NewSchemeBuilder(func(s *runtime.Scheme) error {
			s.AddKnownTypeWithName(routeGVK, &unstructured.Unstructured{})
			s.AddKnownTypeWithName(
				schema.GroupVersionKind{Group: "route.openshift.io", Version: "v1", Kind: "RouteList"},
				&unstructured.UnstructuredList{},
			)
			return nil
		})
		utilruntime.Must(routeSchemeBuilder.AddToScheme(scheme))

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
		tenantClient = fake.NewClientBuilder().WithScheme(scheme).Build()
	})

	It("creates the tenant default-router NodePort Service", func() {
		nodePort, err := kubevirt.EnsureIngressNodePortPassthrough(
			ctx,
			infraClient,
			tenantClient,
			oacp,
			"test-cluster",
			"test-ns",
			false,
		)
		Expect(err).NotTo(HaveOccurred())
		Expect(nodePort).To(Equal(int32(0)))

		routerService := &corev1.Service{}
		Expect(tenantClient.Get(ctx, client.ObjectKey{
			Name:      "capoa-router-nodeport-default",
			Namespace: "openshift-ingress",
		}, routerService)).To(Succeed())
		Expect(routerService.Spec.Type).To(Equal(corev1.ServiceTypeNodePort))
		Expect(routerService.Spec.Selector).To(Equal(map[string]string{
			"ingresscontroller.operator.openshift.io/deployment-ingresscontroller": "default",
		}))
		Expect(routerService.Spec.Ports).To(HaveLen(1))
		Expect(routerService.Spec.Ports[0].Name).To(Equal("https"))
		Expect(routerService.Spec.Ports[0].Port).To(Equal(int32(443)))
		Expect(routerService.Spec.Ports[0].TargetPort.String()).To(Equal("https"))
		Expect(routerService.Spec.Ports[0].Protocol).To(Equal(corev1.ProtocolTCP))
	})

	It("uses an allocated NodePort to configure the infra Service", func() {
		tenantClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(
			tenantRouterNodePortService(31234),
		).Build()

		nodePort, err := kubevirt.EnsureIngressNodePortPassthrough(
			ctx,
			infraClient,
			tenantClient,
			oacp,
			"test-cluster",
			"test-ns",
			false,
		)
		Expect(err).NotTo(HaveOccurred())
		Expect(nodePort).To(Equal(int32(31234)))

		ingressService := &corev1.Service{}
		Expect(infraClient.Get(ctx, client.ObjectKey{
			Name:      "test-cluster-ingress-passthrough",
			Namespace: "test-ns",
		}, ingressService)).To(Succeed())
		Expect(ingressService.Spec.Selector).To(Equal(map[string]string{
			"cluster.x-k8s.io/cluster-name": "test-cluster",
			"cluster.x-k8s.io/role":         "control-plane",
			"kubevirt.io":                   "virt-launcher",
		}))
		Expect(ingressService.Spec.Ports).To(HaveLen(1))
		Expect(ingressService.Spec.Ports[0].Name).To(Equal("https"))
		Expect(ingressService.Spec.Ports[0].Port).To(Equal(int32(443)))
		Expect(ingressService.Spec.Ports[0].TargetPort.IntValue()).To(Equal(31234))
		Expect(ingressService.Spec.Ports[0].Protocol).To(Equal(corev1.ProtocolTCP))
	})

	It("preserves an allocated NodePort while correcting the tenant Service", func() {
		routerService := tenantRouterNodePortService(31234)
		routerService.Spec.Selector = map[string]string{"wrong": "selector"}
		routerService.Spec.Ports = []corev1.ServicePort{{
			Name:       "https",
			Port:       8443,
			TargetPort: intstr.FromInt(8443),
			NodePort:   31234,
		}}
		tenantClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(
			routerService,
		).Build()

		nodePort, err := kubevirt.EnsureIngressNodePortPassthrough(
			ctx,
			infraClient,
			tenantClient,
			oacp,
			"test-cluster",
			"test-ns",
			false,
		)
		Expect(err).NotTo(HaveOccurred())
		Expect(nodePort).To(Equal(int32(31234)))

		updatedService := &corev1.Service{}
		Expect(tenantClient.Get(ctx, client.ObjectKey{
			Name:      "capoa-router-nodeport-default",
			Namespace: "openshift-ingress",
		}, updatedService)).To(Succeed())
		Expect(updatedService.Spec.Selector).To(Equal(map[string]string{
			"ingresscontroller.operator.openshift.io/deployment-ingresscontroller": "default",
		}))
		Expect(updatedService.Spec.Ports).To(HaveLen(1))
		Expect(updatedService.Spec.Ports[0].Port).To(Equal(int32(443)))
		Expect(updatedService.Spec.Ports[0].TargetPort.String()).To(Equal("https"))
		Expect(updatedService.Spec.Ports[0].NodePort).To(Equal(int32(31234)))
		Expect(updatedService.Spec.Ports[0].Protocol).To(Equal(corev1.ProtocolTCP))
	})

	It("creates a passthrough Service without disrupting the legacy path", func() {
		legacyEndpoints := &corev1.Endpoints{ //nolint:staticcheck // legacy Endpoints are the upgrade input.
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-cluster-ingress",
				Namespace: "test-ns",
			},
		}
		managedRoute := managedIngressRoute(
			"managed",
			"managed.apps.test-cluster.apps.mgmt.example.com",
			"test-cluster",
		)
		infraClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(
			oacp,
			legacyIngressService(),
			legacyEndpoints,
			managedRoute,
		).Build()
		tenantClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(
			tenantRouterNodePortService(31234),
		).Build()

		nodePort, err := kubevirt.EnsureIngressNodePortPassthrough(
			ctx,
			infraClient,
			tenantClient,
			oacp,
			"test-cluster",
			"test-ns",
			false,
		)
		Expect(err).NotTo(HaveOccurred())
		Expect(nodePort).To(Equal(int32(31234)))

		ingressService := &corev1.Service{}
		Expect(infraClient.Get(ctx, client.ObjectKey{
			Name:      "test-cluster-ingress",
			Namespace: "test-ns",
		}, ingressService)).To(Succeed())
		Expect(ingressService.Spec.Selector).To(BeEmpty())
		Expect(ingressService.Spec.Ports).To(HaveLen(2))

		passthroughService := &corev1.Service{}
		Expect(infraClient.Get(ctx, client.ObjectKey{
			Name:      "test-cluster-ingress-passthrough",
			Namespace: "test-ns",
		}, passthroughService)).To(Succeed())
		Expect(passthroughService.Spec.Selector).To(Equal(map[string]string{
			"cluster.x-k8s.io/cluster-name": "test-cluster",
			"cluster.x-k8s.io/role":         "control-plane",
			"kubevirt.io":                   "virt-launcher",
		}))
		Expect(passthroughService.Spec.Ports).To(HaveLen(1))
		Expect(passthroughService.Spec.Ports[0].TargetPort.IntValue()).To(Equal(31234))

		routes := &unstructured.UnstructuredList{}
		routes.SetGroupVersionKind(routeGVK)
		Expect(infraClient.List(ctx, routes, client.InNamespace("test-ns"))).To(Succeed())
		Expect(routes.Items).To(HaveLen(1))
	})

	It("removes legacy Routes and Service only after wildcard admission", func() {
		managedRoute := managedIngressRoute(
			"managed",
			"managed.apps.test-cluster.apps.mgmt.example.com",
			"test-cluster",
		)
		infraClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(
			oacp,
			legacyIngressService(),
			managedRoute,
		).Build()

		Expect(kubevirt.DeleteTenantIngressRoutes(ctx, infraClient, "test-cluster", "test-ns")).To(Succeed())
		Expect(kubevirt.DeleteLegacyIngressService(ctx, infraClient, "test-cluster", "test-ns")).To(Succeed())

		routes := &unstructured.UnstructuredList{}
		routes.SetGroupVersionKind(routeGVK)
		Expect(infraClient.List(ctx, routes, client.InNamespace("test-ns"))).To(Succeed())
		Expect(routes.Items).To(BeEmpty())

		legacyService := &corev1.Service{}
		err := infraClient.Get(ctx, client.ObjectKey{
			Name:      "test-cluster-ingress",
			Namespace: "test-ns",
		}, legacyService)
		Expect(apierrors.IsNotFound(err)).To(BeTrue())
	})

	It("does not create a tenant router Service for bridge networking", func() {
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
			false,
		)
		Expect(err).NotTo(HaveOccurred())
		Expect(nodePort).To(Equal(int32(0)))

		services := &corev1.ServiceList{}
		Expect(tenantClient.List(ctx, services)).To(Succeed())
		Expect(services.Items).To(BeEmpty())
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
				{Name: "https", Port: 443, TargetPort: intstr.FromInt(443)},
				{Name: "http", Port: 80, TargetPort: intstr.FromInt(80)},
			},
		},
	}
}

func tenantRouterNodePortService(nodePort int32) *corev1.Service {
	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "capoa-router-nodeport-default",
			Namespace: "openshift-ingress",
		},
		Spec: corev1.ServiceSpec{
			Type: corev1.ServiceTypeNodePort,
			Selector: map[string]string{
				"ingresscontroller.operator.openshift.io/deployment-ingresscontroller": "default",
			},
			Ports: []corev1.ServicePort{{
				Name:       "https",
				Port:       443,
				TargetPort: intstr.FromInt(443),
				NodePort:   nodePort,
			}},
		},
	}
}
