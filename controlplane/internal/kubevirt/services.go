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
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

const (
	APIServiceNameSuffix                = "-api"
	IngressServiceNameSuffix            = "-ingress"
	IngressPassthroughServiceNameSuffix = "-ingress-passthrough"
	tenantDefaultIngressServiceName     = "capoa-router-nodeport-default"
	tenantDefaultIngressControllerName  = "default"
	tenantDefaultIngressControllerLabel = "ingresscontroller.operator.openshift.io/deployment-ingresscontroller"
	ingressHTTPSPortName                = "https"

	tenantIngressNamespace = "openshift-ingress"
)

// ensureTenantDefaultIngressNodePortService creates or updates a tenant Service
// that exposes the operator-created default router over a NodePort. It returns
// the assigned HTTPS NodePort, or zero while one has not been allocated yet.
func ensureTenantDefaultIngressNodePortService(ctx context.Context, tenantClient client.Client) (int32, error) {
	routerService := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:      tenantDefaultIngressServiceName,
			Namespace: tenantIngressNamespace,
		},
	}
	if _, err := controllerutil.CreateOrUpdate(ctx, tenantClient, routerService, func() error {
		nodePort := int32(0)
		for _, port := range routerService.Spec.Ports {
			if port.Name == ingressHTTPSPortName {
				nodePort = port.NodePort
				break
			}
		}

		routerService.Spec.Type = corev1.ServiceTypeNodePort
		routerService.Spec.Selector = map[string]string{
			tenantDefaultIngressControllerLabel: tenantDefaultIngressControllerName,
		}
		routerService.Spec.Ports = []corev1.ServicePort{{
			Name:       ingressHTTPSPortName,
			Port:       443,
			TargetPort: intstr.FromString(ingressHTTPSPortName),
			NodePort:   nodePort,
			Protocol:   corev1.ProtocolTCP,
		}}
		return nil
	}); err != nil {
		return 0, fmt.Errorf("failed to ensure tenant default ingress NodePort Service: %w", err)
	}

	if err := tenantClient.Get(ctx, client.ObjectKeyFromObject(routerService), routerService); err != nil {
		return 0, fmt.Errorf("failed to read tenant default ingress NodePort Service: %w", err)
	}
	for _, port := range routerService.Spec.Ports {
		if port.Name == ingressHTTPSPortName && port.NodePort > 0 {
			return port.NodePort, nil
		}
	}
	return 0, nil
}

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
// In bridge networking, the Ingress Service exposes ports 443 and 80. Pod
// networking uses a separate passthrough Service, created after the tenant
// router NodePort is available.
//
// API traffic selects control-plane VMs. Bridge networking retains its
// control-plane selector.
func EnsureExternalAccessServices(
	ctx context.Context,
	c client.Client,
	oacp *controlplanev1alpha3.OpenshiftAssistedControlPlane,
	clusterName string,
	namespace string,
	isRemoteInfra bool,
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
		if apiSvc.Namespace == oacp.Namespace && !isRemoteInfra {
			return controllerutil.SetOwnerReference(oacp, apiSvc, c.Scheme())
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("failed to ensure API service: %w", err)
	}

	dnsConfig := &ServiceDNSConfig{
		APIClusterIP: apiSvc.Spec.ClusterIP,
	}

	if IsPodNetworking(oacp.Spec.Config.APIVIPs, oacp.Spec.Config.IngressVIPs) {
		return dnsConfig, nil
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
		ingressSvc.Spec.Selector = map[string]string{
			LabelCAPIClusterName: clusterName,
			LabelCAPIRole:        "control-plane",
		}
		ingressSvc.Spec.Ports = []corev1.ServicePort{
			{
				Name:       ingressHTTPSPortName,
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
		if ingressSvc.Namespace == oacp.Namespace && !isRemoteInfra {
			return controllerutil.SetOwnerReference(oacp, ingressSvc, c.Scheme())
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("failed to ensure Ingress service: %w", err)
	}
	return dnsConfig, nil
}

// EnsureIngressNodePortPassthrough creates the tenant default-router NodePort
// Service and the infra passthrough Service. CAPOA does not mutate the default
// IngressController, which avoids the bootstrap race caused by its immutable
// endpointPublishingStrategy. Kubernetes maintains both Service backends, so
// CAPOA does not write Endpoints or EndpointSlices. It returns the tenant
// router's HTTPS NodePort, or zero while one has not been allocated.
func EnsureIngressNodePortPassthrough(
	ctx context.Context,
	c client.Client,
	tenantClient client.Client,
	oacp *controlplanev1alpha3.OpenshiftAssistedControlPlane,
	clusterName string,
	namespace string,
	isRemoteInfra bool,
) (int32, error) {
	if !IsPodNetworking(oacp.Spec.Config.APIVIPs, oacp.Spec.Config.IngressVIPs) {
		return 0, nil
	}

	nodePort, err := ensureTenantDefaultIngressNodePortService(ctx, tenantClient)
	if err != nil {
		return 0, err
	}
	if nodePort == 0 {
		return 0, nil
	}

	ingressSvc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:      clusterName + IngressPassthroughServiceNameSuffix,
			Namespace: namespace,
		},
	}
	if _, err := controllerutil.CreateOrUpdate(ctx, c, ingressSvc, func() error {
		ingressSvc.Spec.Selector = map[string]string{
			LabelCAPIClusterName: clusterName,
			LabelCAPIRole:        "control-plane",
			LabelKubeVirt:        LabelKubeVirtLauncher,
		}
		ingressSvc.Spec.Ports = []corev1.ServicePort{{
			Name:       ingressHTTPSPortName,
			Port:       443,
			TargetPort: intstr.FromInt(int(nodePort)),
			Protocol:   corev1.ProtocolTCP,
		}}
		if ingressSvc.Namespace == oacp.Namespace && !isRemoteInfra {
			return controllerutil.SetOwnerReference(oacp, ingressSvc, c.Scheme())
		}
		return nil
	}); err != nil {
		return 0, fmt.Errorf("failed to configure ingress NodePort passthrough: %w", err)
	}

	return nodePort, nil
}

// DeleteLegacyIngressService removes the pre-passthrough pod-network Service
// after the wildcard Route has been admitted. Keeping it until admission lets
// legacy host-specific Routes continue working during an upgrade.
func DeleteLegacyIngressService(ctx context.Context, c client.Client, clusterName, namespace string) error {
	legacyService := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:      clusterName + IngressServiceNameSuffix,
			Namespace: namespace,
		},
	}
	if err := c.Delete(ctx, legacyService); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("failed to delete legacy ingress Service: %w", err)
	}
	return nil
}

// GetServiceClusterIP returns the ClusterIP of a named Service, or empty string if not found.
func GetServiceClusterIP(ctx context.Context, c client.Client, name, namespace string) string {
	svc := &corev1.Service{}
	if err := c.Get(ctx, client.ObjectKey{Name: name, Namespace: namespace}, svc); err != nil {
		return ""
	}
	return svc.Spec.ClusterIP
}
