package kubevirt_test

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	controlplanev1alpha3 "github.com/openshift-assisted/cluster-api-provider-openshift-assisted/controlplane/api/v1alpha3"
	"github.com/openshift-assisted/cluster-api-provider-openshift-assisted/controlplane/internal/kubevirt"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

var routeGVK = schema.GroupVersionKind{Group: "route.openshift.io", Version: "v1", Kind: "Route"}
var ingressControllerGVK = schema.GroupVersionKind{Group: "operator.openshift.io", Version: "v1", Kind: "IngressController"}

var _ = Describe("EnsureExternalRoutes", func() {
	var (
		ctx        context.Context
		scheme     *runtime.Scheme
		fakeClient client.Client
		oacp       *controlplanev1alpha3.OpenshiftAssistedControlPlane
	)

	BeforeEach(func() {
		ctx = context.Background()
		scheme = runtime.NewScheme()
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

		ingressControllerSchemeBuilder := runtime.NewSchemeBuilder(func(s *runtime.Scheme) error {
			s.AddKnownTypeWithName(ingressControllerGVK, &unstructured.Unstructured{})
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
	})

	It("should create bridge API and ingress passthrough routes", func() {
		oacp.Spec.Config.APIVIPs = []string{"192.0.2.10"}
		oacp.Spec.Config.IngressVIPs = []string{"192.0.2.11"}
		fakeClient = fake.NewClientBuilder().WithScheme(scheme).Build()

		err := kubevirt.EnsureExternalRoutes(ctx, fakeClient, oacp, "test-cluster", "test-ns", true)
		Expect(err).NotTo(HaveOccurred())

		apiRoute := &unstructured.Unstructured{}
		apiRoute.SetGroupVersionKind(routeGVK)
		err = fakeClient.Get(ctx, client.ObjectKey{Name: "test-cluster-api-route", Namespace: "test-ns"}, apiRoute)
		Expect(err).NotTo(HaveOccurred())

		host, _, _ := unstructured.NestedString(apiRoute.Object, "spec", "host")
		Expect(host).To(Equal("api.test-cluster.apps.mgmt.example.com"))

		tls, _, _ := unstructured.NestedString(apiRoute.Object, "spec", "tls", "termination")
		Expect(tls).To(Equal("passthrough"))

		ingressRoute := &unstructured.Unstructured{}
		ingressRoute.SetGroupVersionKind(routeGVK)
		err = fakeClient.Get(ctx, client.ObjectKey{Name: "test-cluster-ingress-route", Namespace: "test-ns"}, ingressRoute)
		Expect(err).NotTo(HaveOccurred())

		ingressHost, _, _ := unstructured.NestedString(ingressRoute.Object, "spec", "host")
		Expect(ingressHost).To(Equal("wildcard.apps.test-cluster.apps.mgmt.example.com"))

		wildcardPolicy, _, _ := unstructured.NestedString(ingressRoute.Object, "spec", "wildcardPolicy")
		Expect(wildcardPolicy).To(Equal("Subdomain"))

		targetPort, _, _ := unstructured.NestedInt64(ingressRoute.Object, "spec", "port", "targetPort")
		Expect(targetPort).To(Equal(int64(443)))
		Expect(ingressRoute.GetOwnerReferences()).To(BeEmpty())
	})

	It("should create only the API route before the pod-network NodePort is known", func() {
		fakeClient = fake.NewClientBuilder().WithScheme(scheme).Build()

		err := kubevirt.EnsureExternalAPIRoute(ctx, fakeClient, oacp, "test-cluster", "test-ns")
		Expect(err).NotTo(HaveOccurred())

		routes := &unstructured.UnstructuredList{}
		routes.SetGroupVersionKind(routeGVK)
		Expect(fakeClient.List(ctx, routes, client.InNamespace("test-ns"))).To(Succeed())
		Expect(routes.Items).To(HaveLen(1))
		Expect(routes.Items[0].GetName()).To(Equal("test-cluster-api-route"))
	})

	It("should create the pod-network ingress wildcard route with the NodePort target", func() {
		fakeClient = fake.NewClientBuilder().WithScheme(scheme).Build()

		err := kubevirt.EnsureExternalIngressRoute(
			ctx,
			fakeClient,
			oacp,
			"test-cluster",
			"test-ns",
			"test-cluster-ingress-passthrough",
			31234,
			true,
		)
		Expect(err).NotTo(HaveOccurred())

		routes := &unstructured.UnstructuredList{}
		routes.SetGroupVersionKind(routeGVK)
		Expect(fakeClient.List(ctx, routes, client.InNamespace("test-ns"))).To(Succeed())
		Expect(routes.Items).To(HaveLen(1))

		ingressRoute := &unstructured.Unstructured{}
		ingressRoute.SetGroupVersionKind(routeGVK)
		Expect(fakeClient.Get(ctx, client.ObjectKey{
			Name:      "test-cluster-ingress-route",
			Namespace: "test-ns",
		}, ingressRoute)).To(Succeed())

		termination, _, _ := unstructured.NestedString(ingressRoute.Object, "spec", "tls", "termination")
		targetServiceName, _, _ := unstructured.NestedString(ingressRoute.Object, "spec", "to", "name")
		_, insecurePolicyFound, _ := unstructured.NestedString(
			ingressRoute.Object,
			"spec",
			"tls",
			"insecureEdgeTerminationPolicy",
		)
		targetPort, _, _ := unstructured.NestedInt64(ingressRoute.Object, "spec", "port", "targetPort")
		Expect(termination).To(Equal("passthrough"))
		Expect(targetServiceName).To(Equal("test-cluster-ingress-passthrough"))
		Expect(insecurePolicyFound).To(BeFalse())
		Expect(targetPort).To(Equal(int64(31234)))
		Expect(ingressRoute.GetOwnerReferences()).To(HaveLen(1))
	})

	It("should set a pod-network owner reference for the local infra cluster", func() {
		fakeClient = fake.NewClientBuilder().WithScheme(scheme).Build()

		err := kubevirt.EnsureExternalIngressRoute(
			ctx,
			fakeClient,
			oacp,
			"test-cluster",
			"test-ns",
			"test-cluster-ingress-passthrough",
			31234,
			true,
		)
		Expect(err).NotTo(HaveOccurred())

		ingressRoute := &unstructured.Unstructured{}
		ingressRoute.SetGroupVersionKind(routeGVK)
		Expect(fakeClient.Get(ctx, client.ObjectKey{
			Name:      "test-cluster-ingress-route",
			Namespace: "test-ns",
		}, ingressRoute)).To(Succeed())
		Expect(ingressRoute.GetOwnerReferences()).To(HaveLen(1))
		Expect(ingressRoute.GetOwnerReferences()[0].Name).To(Equal("test-cluster"))
	})

	It("should not set a pod-network owner reference for a remote infra cluster", func() {
		fakeClient = fake.NewClientBuilder().WithScheme(scheme).Build()

		err := kubevirt.EnsureExternalIngressRoute(
			ctx,
			fakeClient,
			oacp,
			"test-cluster",
			"test-ns",
			"test-cluster-ingress-passthrough",
			31234,
			false,
		)
		Expect(err).NotTo(HaveOccurred())

		ingressRoute := &unstructured.Unstructured{}
		ingressRoute.SetGroupVersionKind(routeGVK)
		Expect(fakeClient.Get(ctx, client.ObjectKey{
			Name:      "test-cluster-ingress-route",
			Namespace: "test-ns",
		}, ingressRoute)).To(Succeed())
		Expect(ingressRoute.GetOwnerReferences()).To(BeEmpty())
	})

	It("should target the correct services", func() {
		oacp.Spec.Config.APIVIPs = []string{"192.0.2.10"}
		oacp.Spec.Config.IngressVIPs = []string{"192.0.2.11"}
		fakeClient = fake.NewClientBuilder().WithScheme(scheme).Build()

		err := kubevirt.EnsureExternalRoutes(ctx, fakeClient, oacp, "test-cluster", "test-ns", true)
		Expect(err).NotTo(HaveOccurred())

		apiRoute := &unstructured.Unstructured{}
		apiRoute.SetGroupVersionKind(routeGVK)
		_ = fakeClient.Get(ctx, client.ObjectKey{Name: "test-cluster-api-route", Namespace: "test-ns"}, apiRoute)

		svcName, _, _ := unstructured.NestedString(apiRoute.Object, "spec", "to", "name")
		Expect(svcName).To(Equal("test-cluster-api"))

		ingressRoute := &unstructured.Unstructured{}
		ingressRoute.SetGroupVersionKind(routeGVK)
		_ = fakeClient.Get(ctx, client.ObjectKey{Name: "test-cluster-ingress-route", Namespace: "test-ns"}, ingressRoute)

		ingressSvcName, _, _ := unstructured.NestedString(ingressRoute.Object, "spec", "to", "name")
		Expect(ingressSvcName).To(Equal("test-cluster-ingress"))
	})

	It("should be idempotent on re-creation", func() {
		oacp.Spec.Config.APIVIPs = []string{"192.0.2.10"}
		oacp.Spec.Config.IngressVIPs = []string{"192.0.2.11"}
		fakeClient = fake.NewClientBuilder().WithScheme(scheme).Build()

		err := kubevirt.EnsureExternalRoutes(ctx, fakeClient, oacp, "test-cluster", "test-ns", true)
		Expect(err).NotTo(HaveOccurred())

		err = kubevirt.EnsureExternalRoutes(ctx, fakeClient, oacp, "test-cluster", "test-ns", true)
		Expect(err).NotTo(HaveOccurred())
	})

	It("should update the pod-network ingress target when the NodePort changes", func() {
		fakeClient = fake.NewClientBuilder().WithScheme(scheme).Build()

		Expect(kubevirt.EnsureExternalIngressRoute(
			ctx,
			fakeClient,
			oacp,
			"test-cluster",
			"test-ns",
			"test-cluster-ingress-passthrough",
			31234,
			false,
		)).To(Succeed())
		Expect(kubevirt.EnsureExternalIngressRoute(
			ctx,
			fakeClient,
			oacp,
			"test-cluster",
			"test-ns",
			"test-cluster-ingress-passthrough",
			31235,
			false,
		)).To(Succeed())

		ingressRoute := &unstructured.Unstructured{}
		ingressRoute.SetGroupVersionKind(routeGVK)
		Expect(fakeClient.Get(ctx, client.ObjectKey{
			Name:      "test-cluster-ingress-route",
			Namespace: "test-ns",
		}, ingressRoute)).To(Succeed())
		targetPort, _, _ := unstructured.NestedInt64(ingressRoute.Object, "spec", "port", "targetPort")
		Expect(targetPort).To(Equal(int64(31235)))
	})
})

var _ = Describe("IsExternalIngressRouteAdmitted", func() {
	var (
		ctx        context.Context
		scheme     *runtime.Scheme
		fakeClient client.Client
	)

	BeforeEach(func() {
		ctx = context.Background()
		scheme = runtime.NewScheme()
		routeSchemeBuilder := runtime.NewSchemeBuilder(func(s *runtime.Scheme) error {
			scheme.AddKnownTypeWithName(routeGVK, &unstructured.Unstructured{})
			scheme.AddKnownTypeWithName(
				schema.GroupVersionKind{Group: "route.openshift.io", Version: "v1", Kind: "RouteList"},
				&unstructured.UnstructuredList{},
			)
			return nil
		})
		utilruntime.Must(routeSchemeBuilder.AddToScheme(scheme))
	})

	It("reports an admitted default router", func() {
		fakeClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(
			ingressRouteWithStatus([]map[string]interface{}{
				{
					"routerName": "default",
					"conditions": []interface{}{
						map[string]interface{}{"type": "Admitted", "status": "True"},
					},
				},
			}),
		).Build()

		admitted, err := kubevirt.IsExternalIngressRouteAdmitted(ctx, fakeClient, "test-cluster", "test-ns")
		Expect(err).NotTo(HaveOccurred())
		Expect(admitted).To(BeTrue())
	})

	It("treats missing admission status as pending", func() {
		fakeClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(
			ingressRouteWithStatus(nil),
		).Build()

		admitted, err := kubevirt.IsExternalIngressRouteAdmitted(ctx, fakeClient, "test-cluster", "test-ns")
		Expect(err).NotTo(HaveOccurred())
		Expect(admitted).To(BeFalse())
	})

	It("returns an error when the default router rejects the Route", func() {
		fakeClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(
			ingressRouteWithStatus([]map[string]interface{}{
				{
					"routerName": "default",
					"conditions": []interface{}{
						map[string]interface{}{
							"type":    "Admitted",
							"status":  "False",
							"reason":  "WildcardsNotAllowed",
							"message": "wildcard routes are not allowed",
						},
					},
				},
			}),
		).Build()

		admitted, err := kubevirt.IsExternalIngressRouteAdmitted(ctx, fakeClient, "test-cluster", "test-ns")
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("default router rejected ingress wildcard route"))
		Expect(err.Error()).To(ContainSubstring("WildcardsNotAllowed"))
		Expect(admitted).To(BeFalse())
	})

	It("waits when only another router has admitted the Route", func() {
		fakeClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(
			ingressRouteWithStatus([]map[string]interface{}{
				{
					"routerName": "other",
					"conditions": []interface{}{
						map[string]interface{}{"type": "Admitted", "status": "True"},
					},
				},
			}),
		).Build()

		admitted, err := kubevirt.IsExternalIngressRouteAdmitted(ctx, fakeClient, "test-cluster", "test-ns")
		Expect(err).NotTo(HaveOccurred())
		Expect(admitted).To(BeFalse())
	})
})

var _ = Describe("DeleteTenantIngressRoutes", func() {
	var (
		ctx        context.Context
		scheme     *runtime.Scheme
		fakeClient client.Client
		oacp       *controlplanev1alpha3.OpenshiftAssistedControlPlane
	)

	BeforeEach(func() {
		ctx = context.Background()
		scheme = runtime.NewScheme()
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
			ObjectMeta: metav1.ObjectMeta{Name: "test-cluster", Namespace: "test-ns"},
			Spec: controlplanev1alpha3.OpenshiftAssistedControlPlaneSpec{
				Config: controlplanev1alpha3.OpenshiftAssistedControlPlaneConfigSpec{
					BaseDomain: "apps.mgmt.example.com",
				},
			},
		}
	})

	It("removes only Routes mirrored for the cluster", func() {
		managedRoute := managedIngressRoute("managed", "managed.apps.test-cluster.apps.mgmt.example.com", "test-cluster")
		otherClusterRoute := managedIngressRoute("other", "other.apps.other-cluster.apps.mgmt.example.com", "other-cluster")
		fakeClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(
			oacp,
			managedRoute,
			otherClusterRoute,
		).Build()

		Expect(kubevirt.DeleteTenantIngressRoutes(ctx, fakeClient, "test-cluster", "test-ns")).To(Succeed())

		routes := &unstructured.UnstructuredList{}
		routes.SetGroupVersionKind(routeGVK)
		Expect(fakeClient.List(ctx, routes, client.InNamespace("test-ns"))).To(Succeed())
		Expect(routes.Items).To(HaveLen(1))
		Expect(routes.Items[0].GetName()).To(Equal("other"))
	})

	It("succeeds when no mirrored Routes remain", func() {
		fakeClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(oacp).Build()

		Expect(kubevirt.DeleteTenantIngressRoutes(ctx, fakeClient, "test-cluster", "test-ns")).To(Succeed())
	})
})
var _ = Describe("GetHubRouterCanonicalHostname", func() {
	It("returns the default router hostname from the IngressController domain", func() {
		scheme := runtime.NewScheme()
		ingressControllerTestScheme(scheme)
		fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
			ingressControllerWithDomain("apps.mgmt.example.com"),
		).Build()

		hostname, err := kubevirt.GetHubRouterCanonicalHostname(context.Background(), fakeClient)
		Expect(err).NotTo(HaveOccurred())
		Expect(hostname).To(Equal("router-default.apps.mgmt.example.com."))
	})

	It("normalizes an absolute IngressController domain", func() {
		scheme := runtime.NewScheme()
		ingressControllerTestScheme(scheme)
		fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
			ingressControllerWithDomain("apps.mgmt.example.com."),
		).Build()

		hostname, err := kubevirt.GetHubRouterCanonicalHostname(context.Background(), fakeClient)
		Expect(err).NotTo(HaveOccurred())
		Expect(hostname).To(Equal("router-default.apps.mgmt.example.com."))
	})

	It("returns an empty hostname before the IngressController reports a domain", func() {
		scheme := runtime.NewScheme()
		ingressControllerTestScheme(scheme)
		fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
			ingressControllerWithDomain(""),
		).Build()

		hostname, err := kubevirt.GetHubRouterCanonicalHostname(context.Background(), fakeClient)
		Expect(err).NotTo(HaveOccurred())
		Expect(hostname).To(BeEmpty())
	})
})

func ingressControllerTestScheme(scheme *runtime.Scheme) {
	scheme.AddKnownTypeWithName(ingressControllerGVK, &unstructured.Unstructured{})
	scheme.AddKnownTypeWithName(
		schema.GroupVersionKind{Group: "operator.openshift.io", Version: "v1", Kind: "IngressControllerList"},
		&unstructured.UnstructuredList{},
	)
}

func ingressControllerWithDomain(domain string) *unstructured.Unstructured {
	ingressController := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"status": map[string]interface{}{"domain": domain},
		},
	}
	ingressController.SetGroupVersionKind(ingressControllerGVK)
	ingressController.SetName("default")
	ingressController.SetNamespace("openshift-ingress-operator")
	return ingressController
}

func tenantRoute(name, namespace, host string, secure bool, paths ...string) *unstructured.Unstructured {
	route := &unstructured.Unstructured{}
	route.SetGroupVersionKind(routeGVK)
	route.SetName(name)
	route.SetNamespace(namespace)

	spec := map[string]interface{}{
		"host": host,
		"to": map[string]interface{}{
			"kind": "Service",
			"name": "service",
		},
	}
	if secure {
		spec["tls"] = map[string]interface{}{"termination": "edge"}
	}
	if len(paths) > 0 && paths[0] != "" {
		spec["path"] = paths[0]
	}
	route.Object["spec"] = spec
	return route
}

func managedIngressRoute(name, host, clusterName string) *unstructured.Unstructured {
	route := tenantRoute(name, "test-ns", host, false)
	route.SetLabels(map[string]string{
		"app":                           clusterName + "-tenant-ingress",
		"cluster.x-k8s.io/cluster-name": clusterName,
	})
	return route
}

func ingressRouteWithStatus(ingresses []map[string]interface{}) *unstructured.Unstructured {
	route := tenantRoute(
		"test-cluster-ingress-route",
		"test-ns",
		"wildcard.apps.test-cluster.apps.mgmt.example.com",
		true,
	)
	if ingresses != nil {
		statusIngresses := make([]interface{}, 0, len(ingresses))
		for _, ingress := range ingresses {
			statusIngresses = append(statusIngresses, ingress)
		}
		Expect(unstructured.SetNestedSlice(route.Object, statusIngresses, "status", "ingress")).To(Succeed())
	}
	return route
}
