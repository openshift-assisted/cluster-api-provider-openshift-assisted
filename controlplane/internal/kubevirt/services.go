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

	controlplanev1alpha3 "github.com/openshift-assisted/cluster-api-provider-openshift-assisted/controlplane/api/v1alpha3"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

const (
	APIServiceNameSuffix     = "-api"
	IngressServiceNameSuffix = "-ingress"

	tenantIngressNamespace = "openshift-ingress"
	defaultRouterLabel     = "ingresscontroller.operator.openshift.io/deployment-ingresscontroller"
)

// ServiceDNSConfig holds the values used by the DNS proxy to provide stable
// name resolution for api/api-int and *.apps domains during and after
// installation.
type ServiceDNSConfig struct {
	APIClusterIP string
	IngressCNAME string
}

// EnsureExternalAccessServices creates ClusterIP Services on the infra cluster
// to expose the tenant cluster's API and Ingress endpoints.
//
// The API service exposes ports 6443 (kube-apiserver), 22623 (MCS for bootstrap),
// 443 (for Route-based access where kubeconfig is rewritten to port 443), and
// 30624 (MCS NodePort for day-2 worker ignition via the MCS proxy).
//
// The Ingress service exposes ports 443 (HTTPS) and 80 (HTTP) for tenant
// cluster ingress traffic forwarded through the wildcard Route.
//
// API traffic selects control-plane VMs. Pod-network ingress traffic is backed
// by controller-managed core Endpoints. Bridge networking retains its
// control-plane selector.
func EnsureExternalAccessServices(
	ctx context.Context,
	c client.Client,
	oacp *controlplanev1alpha3.OpenshiftAssistedControlPlane,
	clusterName string,
	namespace string,
) (*ServiceDNSConfig, error) {
	apiSvc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:      clusterName + APIServiceNameSuffix,
			Namespace: namespace,
		},
	}

	if _, err := controllerutil.CreateOrUpdate(ctx, c, apiSvc, func() error {
		apiSvc.Labels = map[string]string{
			LabelApp:             clusterName + "-api",
			LabelCAPIClusterName: clusterName,
		}
		apiSvc.Spec.Type = corev1.ServiceTypeClusterIP
		apiSvc.Spec.Selector = map[string]string{
			LabelCAPIClusterName: clusterName,
			LabelCAPIRole:        "control-plane",
		}
		apiSvc.Spec.Ports = []corev1.ServicePort{
			{
				Name:       "api",
				Port:       6443,
				TargetPort: intstr.FromInt(6443),
				Protocol:   corev1.ProtocolTCP,
			},
			{
				Name:       "mcs",
				Port:       22623,
				TargetPort: intstr.FromInt(22623),
				Protocol:   corev1.ProtocolTCP,
			},
			{
				Name:       "api-route",
				Port:       443,
				TargetPort: intstr.FromInt(6443),
				Protocol:   corev1.ProtocolTCP,
			},
			{
				Name:       "mcs-nodeport",
				Port:       MCSNodePort,
				TargetPort: intstr.FromInt(MCSNodePort),
				Protocol:   corev1.ProtocolTCP,
			},
		}
		if apiSvc.Namespace == oacp.Namespace {
			return controllerutil.SetOwnerReference(oacp, apiSvc, c.Scheme())
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("failed to ensure API service: %w", err)
	}

	dnsConfig := &ServiceDNSConfig{
		APIClusterIP: apiSvc.Spec.ClusterIP,
	}

	ingressSvc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:      clusterName + IngressServiceNameSuffix,
			Namespace: namespace,
		},
	}

	if _, err := controllerutil.CreateOrUpdate(ctx, c, ingressSvc, func() error {
		ingressSvc.Labels = map[string]string{
			LabelApp:             clusterName + "-ingress",
			LabelCAPIClusterName: clusterName,
		}
		ingressSvc.Spec.Type = corev1.ServiceTypeClusterIP
		if IsPodNetworking(oacp.Spec.Config.APIVIPs, oacp.Spec.Config.IngressVIPs) {
			ingressSvc.Spec.Selector = nil
		} else {
			ingressSvc.Spec.Selector = map[string]string{
				LabelCAPIClusterName: clusterName,
				LabelCAPIRole:        "control-plane",
			}
		}
		ingressSvc.Spec.Ports = []corev1.ServicePort{
			{
				Name:       "https",
				Port:       443,
				TargetPort: intstr.FromInt(443),
				Protocol:   corev1.ProtocolTCP,
			},
			{
				Name:       "http",
				Port:       80,
				TargetPort: intstr.FromInt(80),
				Protocol:   corev1.ProtocolTCP,
			},
		}
		if ingressSvc.Namespace == oacp.Namespace {
			return controllerutil.SetOwnerReference(oacp, ingressSvc, c.Scheme())
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("failed to ensure Ingress service: %w", err)
	}
	return dnsConfig, nil
}

// EnsureIngressServiceEndpoints publishes only the infra VM IPs that host
// ready default tenant ingress routers. The Service intentionally has no
// selector: a virt-launcher pod being ready does not mean the guest node runs
// a router.
func EnsureIngressServiceEndpoints(
	ctx context.Context,
	c client.Client,
	tenantClient client.Reader,
	oacp *controlplanev1alpha3.OpenshiftAssistedControlPlane,
	clusterName string,
	namespace string,
) error {
	if !IsPodNetworking(oacp.Spec.Config.APIVIPs, oacp.Spec.Config.IngressVIPs) {
		return nil
	}

	routerPods := &corev1.PodList{}
	if err := tenantClient.List(ctx, routerPods,
		client.InNamespace(tenantIngressNamespace),
		client.MatchingLabels{defaultRouterLabel: "default"},
	); err != nil {
		return fmt.Errorf("failed to list tenant ingress routers: %w", err)
	}

	nodeIPs := make(map[string]string)
	nodes := &corev1.NodeList{}
	if err := tenantClient.List(ctx, nodes); err != nil {
		return fmt.Errorf("failed to list tenant nodes: %w", err)
	}
	for i := range nodes.Items {
		for _, address := range nodes.Items[i].Status.Addresses {
			if address.Type == corev1.NodeInternalIP && address.Address != "" {
				nodeIPs[nodes.Items[i].Name] = address.Address
				break
			}
		}
	}

	addresses := make([]corev1.EndpointAddress, 0, len(routerPods.Items))
	seenIPs := make(map[string]struct{}, len(routerPods.Items))
	for i := range routerPods.Items {
		routerPod := &routerPods.Items[i]
		if !isPodReady(routerPod) || routerPod.Spec.NodeName == "" {
			continue
		}
		ip, found := nodeIPs[routerPod.Spec.NodeName]
		if !found || ip == "" {
			continue
		}
		if _, seen := seenIPs[ip]; seen {
			continue
		}
		seenIPs[ip] = struct{}{}
		addresses = append(addresses, corev1.EndpointAddress{IP: ip})
	}

	endpoints := &corev1.Endpoints{ //nolint:staticcheck // core Endpoints intentionally used for restricted endpoints admission.
		ObjectMeta: metav1.ObjectMeta{
			Name:      clusterName + IngressServiceNameSuffix,
			Namespace: namespace,
		},
	}
	if _, err := controllerutil.CreateOrUpdate(ctx, c, endpoints, func() error {
		endpoints.Labels = map[string]string{
			LabelApp:             clusterName + "-ingress",
			LabelCAPIClusterName: clusterName,
		}
		if len(addresses) == 0 {
			endpoints.Subsets = nil
		} else {
			endpoints.Subsets = []corev1.EndpointSubset{{ //nolint:staticcheck // core EndpointSubset intentionally used for restricted endpoints admission.
				Addresses: addresses,
				Ports: []corev1.EndpointPort{
					{Name: "https", Port: 443, Protocol: corev1.ProtocolTCP},
					{Name: "http", Port: 80, Protocol: corev1.ProtocolTCP},
				},
			}}
		}
		if endpoints.Namespace == oacp.Namespace {
			return controllerutil.SetOwnerReference(oacp, endpoints, c.Scheme())
		}
		return nil
	}); err != nil {
		return fmt.Errorf("failed to ensure ingress Endpoints: %w", err)
	}

	return nil
}

func isPodReady(pod *corev1.Pod) bool {
	if pod.Status.Phase != corev1.PodRunning {
		return false
	}
	for _, condition := range pod.Status.Conditions {
		if condition.Type == corev1.PodReady && condition.Status == corev1.ConditionTrue {
			return true
		}
	}
	return false
}

// GetServiceClusterIP returns the ClusterIP of a named Service, or empty string if not found.
func GetServiceClusterIP(ctx context.Context, c client.Client, name, namespace string) string {
	svc := &corev1.Service{}
	if err := c.Get(ctx, client.ObjectKey{Name: name, Namespace: namespace}, svc); err != nil {
		return ""
	}
	return svc.Spec.ClusterIP
}
