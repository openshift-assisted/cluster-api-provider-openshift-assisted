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
	"crypto/sha256"
	"encoding/hex"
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
// for the tenant cluster's API and bridge-networking ingress traffic.
//
// The API Route forwards SNI-matched traffic on port 443 to the API service
// (targetPort 6443). In bridge networking, the wildcard ingress Route forwards
// *.apps.<cluster>.<baseDomain> to the ingress service. Pod networking creates
// per-tenant-route Routes after the tenant kubeconfig is available.
//
// This is used in pod-networking mode where baseDomain is a subdomain of the
// infra cluster's apps domain.
func EnsureExternalRoutes(
	ctx context.Context,
	c client.Client,
	oacp *controlplanev1alpha3.OpenshiftAssistedControlPlane,
	clusterName string,
	namespace string,
) error {
	log := ctrl.LoggerFrom(ctx)

	baseDomain := oacp.Spec.Config.BaseDomain
	apiHost := fmt.Sprintf("api.%s.%s", clusterName, baseDomain)
	appsHost := fmt.Sprintf("apps.%s.%s", clusterName, baseDomain)
	apiServiceName := clusterName + APIServiceNameSuffix
	ingressServiceName := clusterName + IngressServiceNameSuffix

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

	podNetworking := IsPodNetworking(oacp.Spec.Config.APIVIPs, oacp.Spec.Config.IngressVIPs)
	if podNetworking {
		legacyIngressRoute := &unstructured.Unstructured{}
		legacyIngressRoute.SetGroupVersionKind(routeGVK)
		legacyIngressRoute.SetName(clusterName + "-ingress-route")
		legacyIngressRoute.SetNamespace(namespace)
		if err := c.Delete(ctx, legacyIngressRoute); err != nil && !errors.IsNotFound(err) {
			return fmt.Errorf("failed to delete legacy ingress wildcard route: %w", err)
		}
	}
	if !podNetworking {
		ingressRoute, err := buildPassthroughRoute(
			clusterName+"-ingress-route",
			namespace,
			"wildcard."+appsHost,
			ingressServiceName,
			443,
			"Subdomain",
			"",
		)
		if err != nil {
			return fmt.Errorf("failed to build ingress route: %w", err)
		}
		if err := ensureRoute(ctx, c, ingressRoute); err != nil {
			return fmt.Errorf("failed to ensure ingress wildcard route: %w", err)
		}
		log.Info("ensured ingress wildcard passthrough route", "host", "*."+appsHost)
	}

	return nil
}

type tenantIngressHostConfig struct {
	host           string
	secure         bool
	rootInsecure   bool
	wildcardPolicy string
	paths          map[string]struct{}
}

// EnsureTenantIngressRoutes mirrors tenant Routes that use the tenant apps
// domain onto the infra cluster's default router. A host with TLS Routes gets
// a host-level passthrough Route, while each non-root path gets a port-80
// Route that lets the tenant router apply its own HTTP behavior. Hosts with
// only HTTP traffic use a non-TLS Route on port 80.
func EnsureTenantIngressRoutes(
	ctx context.Context,
	infraClient client.Client,
	tenantClient client.Client,
	oacp *controlplanev1alpha3.OpenshiftAssistedControlPlane,
	clusterName string,
	namespace string,
) error {
	hosts, err := collectTenantIngressHostConfigs(ctx, tenantClient, oacp, clusterName)
	if err != nil {
		return err
	}

	desiredRoutes := make(map[string]struct{})
	ensureDesiredRoute := func(name string, route *unstructured.Unstructured, err error) error {
		if err != nil {
			return fmt.Errorf("failed to build tenant ingress Route: %w", err)
		}
		route.SetLabels(map[string]string{
			LabelApp:             clusterName + "-tenant-ingress",
			LabelCAPIClusterName: clusterName,
		})
		if route.GetNamespace() == oacp.Namespace {
			if err := controllerutil.SetOwnerReference(oacp, route, infraClient.Scheme()); err != nil {
				return fmt.Errorf("failed to set tenant ingress Route owner: %w", err)
			}
		}
		if err := ensureRoute(ctx, infraClient, route); err != nil {
			return fmt.Errorf("failed to ensure tenant ingress Route: %w", err)
		}
		desiredRoutes[name] = struct{}{}
		return nil
	}

	for _, config := range hosts {
		if config.secure {
			insecurePolicy := "Redirect"
			if len(config.paths) > 0 {
				insecurePolicy = "None"
			}
			name := tenantIngressRouteName(clusterName, config.host, "", "https")
			route, err := buildPassthroughRoute(
				name,
				namespace,
				config.host,
				clusterName+IngressServiceNameSuffix,
				443,
				config.wildcardPolicy,
				insecurePolicy,
			)
			if err := ensureDesiredRoute(name, route, err); err != nil {
				return err
			}
		}

		for path := range config.paths {
			name := tenantIngressRouteName(clusterName, config.host, path, "http")
			route, err := buildTenantHTTPRoute(
				name,
				namespace,
				config.host,
				path,
				config.wildcardPolicy,
				clusterName+IngressServiceNameSuffix,
			)
			if err := ensureDesiredRoute(name, route, err); err != nil {
				return err
			}
		}

		if config.rootInsecure {
			rootHTTPPath := ""
			if config.secure {
				rootHTTPPath = "/"
			}
			name := tenantIngressRouteName(clusterName, config.host, "", "http")
			route, err := buildTenantHTTPRoute(
				name,
				namespace,
				config.host,
				rootHTTPPath,
				config.wildcardPolicy,
				clusterName+IngressServiceNameSuffix,
			)
			if err := ensureDesiredRoute(name, route, err); err != nil {
				return err
			}
		}
	}

	managedRoutes := &unstructured.UnstructuredList{}
	managedRoutes.SetGroupVersionKind(routeListGVK)
	if err := infraClient.List(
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
		managedRoute := &managedRoutes.Items[i]
		if _, exists := desiredRoutes[managedRoute.GetName()]; exists {
			continue
		}
		if err := infraClient.Delete(ctx, managedRoute); err != nil {
			return fmt.Errorf("failed to delete stale tenant ingress Route: %w", err)
		}
	}

	return nil
}

func collectTenantIngressHostConfigs(
	ctx context.Context,
	tenantClient client.Client,
	oacp *controlplanev1alpha3.OpenshiftAssistedControlPlane,
	clusterName string,
) (map[string]*tenantIngressHostConfig, error) {
	tenantRoutes := &unstructured.UnstructuredList{}
	tenantRoutes.SetGroupVersionKind(routeListGVK)
	if err := tenantClient.List(ctx, tenantRoutes); err != nil {
		return nil, fmt.Errorf("failed to list tenant Routes: %w", err)
	}

	appsHost := strings.ToLower(fmt.Sprintf("apps.%s.%s", clusterName, oacp.Spec.Config.BaseDomain))
	hosts := make(map[string]*tenantIngressHostConfig)
	for i := range tenantRoutes.Items {
		tenantRoute := &tenantRoutes.Items[i]
		host, err := tenantRouteHostName(tenantRoute)
		if err != nil {
			return nil, fmt.Errorf("failed to read tenant Route host: %w", err)
		}
		if !isTenantAppsHost(host, appsHost) {
			continue
		}

		tls, found, err := unstructured.NestedMap(tenantRoute.Object, "spec", "tls")
		if err != nil {
			return nil, fmt.Errorf("failed to read tenant Route TLS: %w", err)
		}
		wildcardPolicy, _, err := unstructured.NestedString(tenantRoute.Object, "spec", "wildcardPolicy")
		if err != nil {
			return nil, fmt.Errorf("failed to read tenant Route wildcard policy: %w", err)
		}
		path, _, err := unstructured.NestedString(tenantRoute.Object, "spec", "path")
		if err != nil {
			return nil, fmt.Errorf("failed to read tenant Route path: %w", err)
		}

		config, exists := hosts[host]
		if !exists {
			config = &tenantIngressHostConfig{host: host, paths: map[string]struct{}{}}
			hosts[host] = config
		}
		secure := found && len(tls) > 0
		config.secure = config.secure || secure
		if wildcardPolicy == "Subdomain" {
			config.wildcardPolicy = "Subdomain"
		}
		if path == "" {
			config.rootInsecure = config.rootInsecure || !secure
			continue
		}
		config.paths[path] = struct{}{}
	}
	return hosts, nil
}

func tenantRouteHostName(route *unstructured.Unstructured) (string, error) {
	host, _, err := unstructured.NestedString(route.Object, "spec", "host")
	if err != nil {
		return "", fmt.Errorf("failed to read spec.host: %w", err)
	}
	host = strings.ToLower(strings.TrimSpace(host))
	if host != "" {
		return host, nil
	}

	ingresses, _, err := unstructured.NestedSlice(route.Object, "status", "ingress")
	if err != nil {
		return "", fmt.Errorf("failed to read status.ingress: %w", err)
	}
	if len(ingresses) == 0 {
		return "", nil
	}
	ingress, ok := ingresses[0].(map[string]interface{})
	if !ok {
		return "", fmt.Errorf("status.ingress[0] is not an object")
	}
	host, _, err = unstructured.NestedString(ingress, "host")
	if err != nil {
		return "", fmt.Errorf("failed to read status.ingress[0].host: %w", err)
	}
	return strings.ToLower(strings.TrimSpace(host)), nil
}

func isTenantAppsHost(host, appsHost string) bool {
	return host != "" && (host == appsHost || strings.HasSuffix(host, "."+appsHost))
}

func tenantIngressRouteName(clusterName, host, path, protocol string) string {
	hash := sha256.Sum256([]byte(host + "\x00" + path + "\x00" + protocol))
	return fmt.Sprintf("%s-ingress-%s", clusterName, hex.EncodeToString(hash[:])[:12])
}

func buildTenantHTTPRoute(
	name,
	namespace string,
	host,
	path,
	wildcardPolicy,
	serviceName string,
) (*unstructured.Unstructured, error) {
	route := &unstructured.Unstructured{}
	route.SetGroupVersionKind(routeGVK)
	route.SetName(name)
	route.SetNamespace(namespace)

	spec := map[string]interface{}{
		"host": host,
		"to": map[string]interface{}{
			"kind": "Service",
			"name": serviceName,
		},
		"port": map[string]interface{}{
			"targetPort": int64(80),
		},
	}
	if wildcardPolicy != "" {
		spec["wildcardPolicy"] = wildcardPolicy
	}
	if path != "" {
		spec["path"] = path
	}
	if err := unstructured.SetNestedMap(route.Object, spec, "spec"); err != nil {
		return nil, fmt.Errorf("failed to build route spec for %s: %w", name, err)
	}
	return route, nil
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
