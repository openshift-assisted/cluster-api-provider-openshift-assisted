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

package kubevirt

import (
	"context"
	"fmt"
	"strings"

	controlplanev1alpha3 "github.com/openshift-assisted/cluster-api-provider-openshift-assisted/controlplane/api/v1alpha3"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

const hubRouterServiceName = "router-default"

var (
	routeGVK             = schema.GroupVersionKind{Group: "route.openshift.io", Version: "v1", Kind: "Route"}
	routeListGVK         = schema.GroupVersionKind{Group: "route.openshift.io", Version: "v1", Kind: "RouteList"}
	ingressControllerGVK = schema.GroupVersionKind{Group: "operator.openshift.io", Version: "v1", Kind: "IngressController"}
)

// EnsureExternalRoutes creates passthrough OpenShift Routes on the infra cluster
// for a bridge-networking tenant's API and ingress traffic.
//
// The API Route forwards SNI-matched traffic on port 443 to the API service
// (targetPort 6443). The wildcard ingress Route forwards
// *.apps.<cluster>.<baseDomain> to the bridge ingress Service on port 443.
// External DNS normally resolves the apps domain directly to the tenant
// IngressVIP; the Routes are retained for compatibility with deployments that
// deliberately resolve that domain through the infra router.
func EnsureExternalRoutes(
	ctx context.Context,
	c client.Client,
	oacp *controlplanev1alpha3.OpenshiftAssistedControlPlane,
	clusterName string,
	namespace string,
) error {
	if err := EnsureExternalAPIRoute(ctx, c, oacp, clusterName, namespace); err != nil {
		return err
	}
	return EnsureExternalIngressRoute(ctx, c, oacp, clusterName, namespace, 443)
}

// EnsureExternalAPIRoute creates the tenant API passthrough Route. Pod-network
// reconciliation creates this Route before the tenant kubeconfig is available;
// it does not depend on the tenant ingress NodePort.
func EnsureExternalAPIRoute(
	ctx context.Context,
	c client.Client,
	oacp *controlplanev1alpha3.OpenshiftAssistedControlPlane,
	clusterName string,
	namespace string,
) error {
	log := ctrl.LoggerFrom(ctx)

	baseDomain := oacp.Spec.Config.BaseDomain
	apiHost := fmt.Sprintf("api.%s.%s", clusterName, baseDomain)
	apiServiceName := clusterName + APIServiceNameSuffix

	apiRoute, err := buildPassthroughRoute(
		clusterName+"-api-route",
		namespace,
		apiHost,
		apiServiceName,
		6443,
		"",
		"",
	)
	if err != nil {
		return fmt.Errorf("failed to build API route: %w", err)
	}
	if err := ensureRoute(ctx, c, apiRoute); err != nil {
		return fmt.Errorf("failed to ensure API route: %w", err)
	}
	log.Info("ensured API passthrough route", "host", apiHost)

	return nil
}

// EnsureExternalIngressRoute creates the tenant apps wildcard passthrough
// Route. OpenShift Route targetPort selects a Service targetPort, not a Service
// port. For pod networking, that value is the tenant router's HTTPS NodePort.
// OpenShift's Subdomain wildcard policy matches every host below the Route's
// host, so the tenant apps-domain apex matches all tenant application hosts.
func EnsureExternalIngressRoute(
	ctx context.Context,
	c client.Client,
	oacp *controlplanev1alpha3.OpenshiftAssistedControlPlane,
	clusterName string,
	namespace string,
	targetPort int,
) error {
	if targetPort <= 0 {
		return fmt.Errorf("invalid tenant ingress target port %d", targetPort)
	}

	log := ctrl.LoggerFrom(ctx)

	baseDomain := oacp.Spec.Config.BaseDomain
	appsHost := fmt.Sprintf("apps.%s.%s", clusterName, baseDomain)
	ingressRoute, err := buildPassthroughRoute(
		clusterName+"-ingress-route",
		namespace,
		appsHost,
		clusterName+IngressServiceNameSuffix,
		targetPort,
		"Subdomain",
		"",
	)
	if err != nil {
		return fmt.Errorf("failed to build ingress route: %w", err)
	}
	if ingressRoute.GetNamespace() == oacp.GetNamespace() &&
		IsPodNetworking(oacp.Spec.Config.APIVIPs, oacp.Spec.Config.IngressVIPs) {
		if err := controllerutil.SetOwnerReference(oacp, ingressRoute, c.Scheme()); err != nil {
			return fmt.Errorf("failed to set ingress route owner: %w", err)
		}
	}
	if err := ensureRoute(ctx, c, ingressRoute); err != nil {
		return fmt.Errorf("failed to ensure ingress wildcard route: %w", err)
	}
	log.Info("ensured ingress wildcard passthrough route", "host", appsHost)

	return nil
}

// DeleteTenantIngressRoutes removes Routes mirrored by the previous
// host-specific implementation. The wildcard passthrough Route makes those
// mirrors unnecessary and can serve every HTTPS host immediately.
func DeleteTenantIngressRoutes(
	ctx context.Context,
	c client.Client,
	clusterName string,
	namespace string,
) error {
	managedRoutes := &unstructured.UnstructuredList{}
	managedRoutes.SetGroupVersionKind(routeListGVK)
	if err := c.List(
		ctx,
		managedRoutes,
		client.InNamespace(namespace),
		client.MatchingLabels{
			LabelApp:             clusterName + "-tenant-ingress",
			LabelCAPIClusterName: clusterName,
		},
	); err != nil {
		return fmt.Errorf("failed to list managed tenant ingress Routes: %w", err)
	}
	for i := range managedRoutes.Items {
		if err := c.Delete(ctx, &managedRoutes.Items[i]); err != nil && !errors.IsNotFound(err) {
			return fmt.Errorf("failed to delete managed tenant ingress Route: %w", err)
		}
	}
	return nil
}

// EnsureIngressControllerWildcardPolicy patches the default IngressController to allow
// wildcard Routes (required for the *.apps subdomain passthrough).
func EnsureIngressControllerWildcardPolicy(ctx context.Context, c client.Client) error {
	log := ctrl.LoggerFrom(ctx)

	ic := &unstructured.Unstructured{}
	ic.SetGroupVersionKind(ingressControllerGVK)

	err := c.Get(ctx, types.NamespacedName{Name: "default", Namespace: "openshift-ingress-operator"}, ic)
	if err != nil {
		return fmt.Errorf("failed to get default IngressController: %w", err)
	}

	routeAdmission, _, _ := unstructured.NestedMap(ic.Object, "spec", "routeAdmission")
	if routeAdmission != nil {
		if policy, ok := routeAdmission["wildcardPolicy"]; ok && policy == "WildcardsAllowed" {
			log.V(1).Info("IngressController already allows wildcard routes")
			return nil
		}
	}

	patch := []byte(`{"spec":{"routeAdmission":{"wildcardPolicy":"WildcardsAllowed"}}}`)
	patchObj := &unstructured.Unstructured{}
	patchObj.SetGroupVersionKind(ingressControllerGVK)
	patchObj.SetName("default")
	patchObj.SetNamespace("openshift-ingress-operator")

	if err := c.Patch(ctx, patchObj, client.RawPatch(types.MergePatchType, patch)); err != nil {
		return fmt.Errorf("failed to patch IngressController wildcard policy: %w", err)
	}

	log.Info("patched IngressController to allow wildcard routes")
	return nil
}

// GetHubRouterCanonicalHostname returns the canonical hostname of the default
// hub router. Unlike a Route status, IngressController.status.domain does not
// depend on admission of a tenant Route.
func GetHubRouterCanonicalHostname(ctx context.Context, c client.Reader) (string, error) {
	ingressController := &unstructured.Unstructured{}
	ingressController.SetGroupVersionKind(ingressControllerGVK)

	if err := c.Get(ctx, types.NamespacedName{
		Name:      "default",
		Namespace: "openshift-ingress-operator",
	}, ingressController); err != nil {
		return "", fmt.Errorf("failed to get default IngressController: %w", err)
	}

	domain, found, err := unstructured.NestedString(ingressController.Object, "status", "domain")
	if err != nil {
		return "", fmt.Errorf("failed to read default IngressController status domain: %w", err)
	}
	if !found || strings.TrimSpace(domain) == "" {
		return "", nil
	}

	domain = strings.TrimSuffix(strings.TrimSpace(domain), ".")
	return absoluteDNSName(hubRouterServiceName + "." + domain), nil
}

func absoluteDNSName(hostname string) string {
	if strings.HasSuffix(hostname, ".") {
		return hostname
	}
	return hostname + "."
}

func buildPassthroughRoute(
	name,
	namespace,
	host,
	serviceName string,
	targetPort int,
	wildcardPolicy string,
	insecurePolicy string,
) (*unstructured.Unstructured, error) {
	route := &unstructured.Unstructured{}
	route.SetGroupVersionKind(routeGVK)
	route.SetName(name)
	route.SetNamespace(namespace)

	tls := map[string]interface{}{
		"termination": "passthrough",
	}
	if insecurePolicy != "" {
		tls["insecureEdgeTerminationPolicy"] = insecurePolicy
	}

	spec := map[string]interface{}{
		"host": host,
		"to": map[string]interface{}{
			"kind": "Service",
			"name": serviceName,
		},
		"port": map[string]interface{}{
			"targetPort": int64(targetPort),
		},
		"tls": tls,
	}

	if wildcardPolicy != "" {
		spec["wildcardPolicy"] = wildcardPolicy
	}

	if err := unstructured.SetNestedMap(route.Object, spec, "spec"); err != nil {
		return nil, fmt.Errorf("failed to build route spec for %s: %w", name, err)
	}

	return route, nil
}

func ensureRoute(ctx context.Context, c client.Client, desired *unstructured.Unstructured) error {
	existing := &unstructured.Unstructured{}
	existing.SetGroupVersionKind(routeGVK)

	err := c.Get(ctx, types.NamespacedName{
		Name:      desired.GetName(),
		Namespace: desired.GetNamespace(),
	}, existing)

	if errors.IsNotFound(err) {
		return c.Create(ctx, desired)
	}
	if err != nil {
		return err
	}

	if labels := desired.GetLabels(); len(labels) > 0 {
		existing.SetLabels(labels)
	}
	if ownerReferences := desired.GetOwnerReferences(); len(ownerReferences) > 0 {
		existing.SetOwnerReferences(ownerReferences)
	}
	desiredSpec, _, _ := unstructured.NestedMap(desired.Object, "spec")
	for _, field := range []string{"host", "path", "to", "port", "tls", "wildcardPolicy"} {
		val, ok := desiredSpec[field]
		if !ok {
			unstructured.RemoveNestedField(existing.Object, "spec", field)
			continue
		}
		_ = unstructured.SetNestedField(existing.Object, val, "spec", field)
	}
	return c.Update(ctx, existing)
}
