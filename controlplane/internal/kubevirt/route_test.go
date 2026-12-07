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
			},
			Spec: controlplanev1alpha3.OpenshiftAssistedControlPlaneSpec{
				Config: controlplanev1alpha3.OpenshiftAssistedControlPlaneConfigSpec{
					BaseDomain: "apps.mgmt.example.com",
				},
			},
		}
	})

	It("should create API and ingress passthrough routes", func() {
		oacp.Spec.Config.APIVIPs = []string{"192.0.2.10"}
		oacp.Spec.Config.IngressVIPs = []string{"192.0.2.11"}
		fakeClient = fake.NewClientBuilder().WithScheme(scheme).Build()

		err := kubevirt.EnsureExternalRoutes(ctx, fakeClient, oacp, "test-cluster", "test-ns")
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
	})

	It("should not create the ingress wildcard route in pod networking", func() {
		legacyRoute := managedIngressRoute("test-cluster-ingress-route", "wildcard.apps.test-cluster.apps.mgmt.example.com", "test-cluster")
		fakeClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(legacyRoute).Build()

		err := kubevirt.EnsureExternalRoutes(ctx, fakeClient, oacp, "test-cluster", "test-ns")
		Expect(err).NotTo(HaveOccurred())

		routes := &unstructured.UnstructuredList{}
		routes.SetGroupVersionKind(routeGVK)
		Expect(fakeClient.List(ctx, routes, client.InNamespace("test-ns"))).To(Succeed())
		Expect(routes.Items).To(HaveLen(1))
		Expect(routes.Items[0].GetName()).To(Equal("test-cluster-api-route"))
	})

	It("should target the correct services", func() {
		oacp.Spec.Config.APIVIPs = []string{"192.0.2.10"}
		oacp.Spec.Config.IngressVIPs = []string{"192.0.2.11"}
		fakeClient = fake.NewClientBuilder().WithScheme(scheme).Build()

		err := kubevirt.EnsureExternalRoutes(ctx, fakeClient, oacp, "test-cluster", "test-ns")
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

		err := kubevirt.EnsureExternalRoutes(ctx, fakeClient, oacp, "test-cluster", "test-ns")
		Expect(err).NotTo(HaveOccurred())

		err = kubevirt.EnsureExternalRoutes(ctx, fakeClient, oacp, "test-cluster", "test-ns")
		Expect(err).NotTo(HaveOccurred())
	})
})

var _ = Describe("EnsureTenantIngressRoutes", func() {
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

	It("mirrors HTTPS routes as passthrough and HTTP-only routes on port 80", func() {
		infraClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(oacp).Build()
		tenantClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(
			tenantRoute("secure", "openshift-console", "console.apps.test-cluster.apps.mgmt.example.com", true),
			tenantRoute("http-only", "test-app", "app.apps.test-cluster.apps.mgmt.example.com", false),
			tenantRoute("outside", "test-app", "outside.example.com", false),
		).Build()

		err := kubevirt.EnsureTenantIngressRoutes(ctx, infraClient, tenantClient, oacp, "test-cluster", "test-ns")
		Expect(err).NotTo(HaveOccurred())

		routes := &unstructured.UnstructuredList{}
		routes.SetGroupVersionKind(routeGVK)
		Expect(infraClient.List(ctx, routes, client.InNamespace("test-ns"))).To(Succeed())
		Expect(routes.Items).To(HaveLen(2))

		byHost := map[string]unstructured.Unstructured{}
		for _, route := range routes.Items {
			host, _, _ := unstructured.NestedString(route.Object, "spec", "host")
			byHost[host] = route
		}

		secureRoute := byHost["console.apps.test-cluster.apps.mgmt.example.com"]
		termination, _, _ := unstructured.NestedString(secureRoute.Object, "spec", "tls", "termination")
		insecurePolicy, _, _ := unstructured.NestedString(secureRoute.Object, "spec", "tls", "insecureEdgeTerminationPolicy")
		securePort, _, _ := unstructured.NestedInt64(secureRoute.Object, "spec", "port", "targetPort")
		Expect(termination).To(Equal("passthrough"))
		Expect(insecurePolicy).To(Equal("Redirect"))
		Expect(securePort).To(Equal(int64(443)))

		httpRoute := byHost["app.apps.test-cluster.apps.mgmt.example.com"]
		_, found, _ := unstructured.NestedMap(httpRoute.Object, "spec", "tls")
		httpPort, _, _ := unstructured.NestedInt64(httpRoute.Object, "spec", "port", "targetPort")
		Expect(found).To(BeFalse())
		Expect(httpPort).To(Equal(int64(80)))
	})

	It("removes managed routes whose tenant route disappeared", func() {
		staleRoute := managedIngressRoute("stale", "stale.apps.test-cluster.apps.mgmt.example.com", "test-cluster")
		infraClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(oacp, staleRoute).Build()
		tenantClient = fake.NewClientBuilder().WithScheme(scheme).Build()

		err := kubevirt.EnsureTenantIngressRoutes(ctx, infraClient, tenantClient, oacp, "test-cluster", "test-ns")
		Expect(err).NotTo(HaveOccurred())

		routes := &unstructured.UnstructuredList{}
		routes.SetGroupVersionKind(routeGVK)
		Expect(infraClient.List(ctx, routes, client.InNamespace("test-ns"))).To(Succeed())
		Expect(routes.Items).To(BeEmpty())
	})

	It("preserves HTTP access for path-based routes that share a host", func() {
		sharedHost := "shared.apps.test-cluster.apps.mgmt.example.com"
		infraClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(oacp).Build()
		tenantClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(
			tenantRoute("secure-path", "test-app", sharedHost, true, "/secure"),
			tenantRoute("plain-path", "test-app", sharedHost, false, "/plain"),
		).Build()

		err := kubevirt.EnsureTenantIngressRoutes(ctx, infraClient, tenantClient, oacp, "test-cluster", "test-ns")
		Expect(err).NotTo(HaveOccurred())

		routes := &unstructured.UnstructuredList{}
		routes.SetGroupVersionKind(routeGVK)
		Expect(infraClient.List(ctx, routes, client.InNamespace("test-ns"))).To(Succeed())
		Expect(routes.Items).To(HaveLen(3))

		byPath := map[string][]unstructured.Unstructured{}
		for _, route := range routes.Items {
			path, _, _ := unstructured.NestedString(route.Object, "spec", "path")
			byPath[path] = append(byPath[path], route)
		}

		Expect(byPath[""]).To(HaveLen(1))
		secureRoute := byPath[""][0]
		securePath, _, _ := unstructured.NestedString(secureRoute.Object, "spec", "path")
		termination, _, _ := unstructured.NestedString(secureRoute.Object, "spec", "tls", "termination")
		insecurePolicy, _, _ := unstructured.NestedString(secureRoute.Object, "spec", "tls", "insecureEdgeTerminationPolicy")
		Expect(securePath).To(BeEmpty())
		Expect(termination).To(Equal("passthrough"))
		Expect(insecurePolicy).To(Equal("None"))

		for _, path := range []string{"/plain", "/secure"} {
			Expect(byPath[path]).To(HaveLen(1))
			httpRoute := byPath[path][0]
			_, tlsFound, _ := unstructured.NestedMap(httpRoute.Object, "spec", "tls")
			targetPort, _, _ := unstructured.NestedInt64(httpRoute.Object, "spec", "port", "targetPort")
			Expect(tlsFound).To(BeFalse())
			Expect(targetPort).To(Equal(int64(80)))
		}
	})

	It("preserves HTTP access for an HTTP root route that shares a host with TLS paths", func() {
		sharedHost := "shared-root.apps.test-cluster.apps.mgmt.example.com"
		infraClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(oacp).Build()
		tenantClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(
			tenantRoute("secure-path", "test-app", sharedHost, true, "/secure"),
			tenantRoute("plain-root", "test-app", sharedHost, false, ""),
		).Build()

		err := kubevirt.EnsureTenantIngressRoutes(ctx, infraClient, tenantClient, oacp, "test-cluster", "test-ns")
		Expect(err).NotTo(HaveOccurred())

		routes := &unstructured.UnstructuredList{}
		routes.SetGroupVersionKind(routeGVK)
		Expect(infraClient.List(ctx, routes, client.InNamespace("test-ns"))).To(Succeed())
		Expect(routes.Items).To(HaveLen(3))

		passthroughRoutes := []unstructured.Unstructured{}
		httpRoutes := []unstructured.Unstructured{}
		for _, route := range routes.Items {
			_, hasTLS, _ := unstructured.NestedMap(route.Object, "spec", "tls")
			if hasTLS {
				passthroughRoutes = append(passthroughRoutes, route)
			} else {
				httpRoutes = append(httpRoutes, route)
			}
		}

		Expect(passthroughRoutes).To(HaveLen(1))
		passthroughPath, _, _ := unstructured.NestedString(passthroughRoutes[0].Object, "spec", "path")
		Expect(passthroughPath).To(BeEmpty())
		termination, _, _ := unstructured.NestedString(passthroughRoutes[0].Object, "spec", "tls", "termination")
		insecurePolicy, _, _ := unstructured.NestedString(passthroughRoutes[0].Object, "spec", "tls", "insecureEdgeTerminationPolicy")
		Expect(termination).To(Equal("passthrough"))
		Expect(insecurePolicy).To(Equal("None"))

		Expect(httpRoutes).To(HaveLen(2))
		httpPaths := make([]string, 0, len(httpRoutes))
		for _, route := range httpRoutes {
			path, _, _ := unstructured.NestedString(route.Object, "spec", "path")
			targetPort, _, _ := unstructured.NestedInt64(route.Object, "spec", "port", "targetPort")
			httpPaths = append(httpPaths, path)
			Expect(targetPort).To(Equal(int64(80)))
		}
		Expect(httpPaths).To(ConsistOf("/", "/secure"))
	})

	It("updates a mirrored route when a tenant route changes from TLS to HTTP-only", func() {
		transitionRoute := tenantRoute(
			"transition",
			"test-app",
			"transition.apps.test-cluster.apps.mgmt.example.com",
			true,
		)
		infraClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(oacp).Build()
		tenantClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(transitionRoute).Build()

		err := kubevirt.EnsureTenantIngressRoutes(ctx, infraClient, tenantClient, oacp, "test-cluster", "test-ns")
		Expect(err).NotTo(HaveOccurred())

		routes := &unstructured.UnstructuredList{}
		routes.SetGroupVersionKind(routeGVK)
		Expect(infraClient.List(ctx, routes, client.InNamespace("test-ns"))).To(Succeed())
		Expect(routes.Items).To(HaveLen(1))
		termination, found, _ := unstructured.NestedString(routes.Items[0].Object, "spec", "tls", "termination")
		Expect(found).To(BeTrue())
		Expect(termination).To(Equal("passthrough"))

		unstructured.RemoveNestedField(transitionRoute.Object, "spec", "tls")
		Expect(tenantClient.Update(ctx, transitionRoute)).To(Succeed())

		err = kubevirt.EnsureTenantIngressRoutes(ctx, infraClient, tenantClient, oacp, "test-cluster", "test-ns")
		Expect(err).NotTo(HaveOccurred())

		routes = &unstructured.UnstructuredList{}
		routes.SetGroupVersionKind(routeGVK)
		Expect(infraClient.List(ctx, routes, client.InNamespace("test-ns"))).To(Succeed())
		Expect(routes.Items).To(HaveLen(1))
		_, found, _ = unstructured.NestedMap(routes.Items[0].Object, "spec", "tls")
		targetPort, _, _ := unstructured.NestedInt64(routes.Items[0].Object, "spec", "port", "targetPort")
		Expect(found).To(BeFalse())
		Expect(targetPort).To(Equal(int64(80)))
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
