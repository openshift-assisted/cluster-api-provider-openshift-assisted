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
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

const (
	APIServiceNameSuffix                = "-api"
	IngressServiceNameSuffix            = "-ingress"
	TenantIngressManifestsConfigMapName = "kubevirt-tenant-ingress-manifests"
	ingressHTTPSPortName                = "https"

	tenantIngressNamespace = "openshift-ingress"
)

// GenerateTenantIngressNodePortServiceManifests configures the default guest
// IngressController before the ingress operator first reconciles it. The
// endpointPublishingStrategy is immutable after admission, so this must be a
// day-0 installer manifest rather than a post-install patch.
func GenerateTenantIngressNodePortServiceManifests() []ManifestEntry {
	return []ManifestEntry{
		{
			Filename: "cluster-ingress-default-ingresscontroller.yaml",
			Content: `apiVersion: operator.openshift.io/v1
kind: IngressController
metadata:
  name: default
  namespace: openshift-ingress-operator
spec:
  endpointPublishingStrategy:
    type: NodePortService
    nodePort:
      protocol: TCP
`,
		},
	}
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
// In bridge networking, the Ingress service exposes ports 443 and 80. In pod
// networking, it exposes only HTTPS through the wildcard Route.
//
// API traffic selects control-plane VMs. Pod-network ingress traffic selects
// all tenant virt-launcher pods; Kubernetes maintains their Endpoints. Bridge
// networking retains its control-plane selector.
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
			if isPodNetworkIngressSelector(ingressSvc.Spec.Selector) {
				ingressSvc.Spec.Selector = map[string]string{
					LabelCAPIClusterName: clusterName,
					LabelKubeVirt:        LabelKubeVirtLauncher,
				}
				ingressSvc.Spec.Ports = []corev1.ServicePort{{
					Name:       ingressHTTPSPortName,
					Port:       443,
					TargetPort: intstr.FromInt(ingressServiceTargetPort(ingressSvc, 443)),
					Protocol:   corev1.ProtocolTCP,
				}}
			} else {
				ingressSvc.Spec.Selector = nil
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
			}
		} else {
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

// EnsureIngressNodePortPassthrough points the infra ingress Service at the
// guest router's HTTPS NodePort. The day-0 tenant manifest configures the
// controller for NodePortService before admission. Kubernetes maintains the
// Service backends from the selected virt-launcher pods, so CAPOA does not
// write Endpoints or EndpointSlices. It returns the tenant router's HTTPS
// NodePort, or zero while it is not ready.
func EnsureIngressNodePortPassthrough(
	ctx context.Context,
	c client.Client,
	tenantClient client.Client,
	oacp *controlplanev1alpha3.OpenshiftAssistedControlPlane,
	clusterName string,
	namespace string,
) (int32, error) {
	if !IsPodNetworking(oacp.Spec.Config.APIVIPs, oacp.Spec.Config.IngressVIPs) {
		return 0, nil
	}

	nodePort, err := ensureTenantIngressNodePortService(ctx, tenantClient)
	if err != nil {
		return 0, err
	}
	if nodePort == 0 {
		return 0, nil
	}

	ingressSvc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:      clusterName + IngressServiceNameSuffix,
			Namespace: namespace,
		},
	}
	if _, err := controllerutil.CreateOrUpdate(ctx, c, ingressSvc, func() error {
		ingressSvc.Spec.Selector = map[string]string{
			LabelCAPIClusterName: clusterName,
			LabelKubeVirt:        LabelKubeVirtLauncher,
		}
		ingressSvc.Spec.Ports = []corev1.ServicePort{{
			Name:       ingressHTTPSPortName,
			Port:       443,
			TargetPort: intstr.FromInt(int(nodePort)),
			Protocol:   corev1.ProtocolTCP,
		}}
		if ingressSvc.Namespace == oacp.Namespace {
			return controllerutil.SetOwnerReference(oacp, ingressSvc, c.Scheme())
		}
		return nil
	}); err != nil {
		return 0, fmt.Errorf("failed to configure ingress NodePort passthrough: %w", err)
	}

	if err := DeleteTenantIngressRoutes(ctx, c, clusterName, namespace); err != nil {
		return 0, err
	}
	return nodePort, nil
}

func ensureTenantIngressNodePortService(ctx context.Context, tenantClient client.Client) (int32, error) {
	log := ctrl.LoggerFrom(ctx)
	ingressController := &unstructured.Unstructured{}
	ingressController.SetGroupVersionKind(ingressControllerGVK)
	if err := tenantClient.Get(ctx, types.NamespacedName{
		Name:      "default",
		Namespace: "openshift-ingress-operator",
	}, ingressController); err != nil {
		if apierrors.IsNotFound(err) {
			return 0, nil
		}
		return 0, fmt.Errorf("failed to get tenant default IngressController: %w", err)
	}

	strategyType, _, _ := unstructured.NestedString(ingressController.Object, "spec", "endpointPublishingStrategy", "type")
	if strategyType != "NodePortService" {
		log.V(1).Info(
			"tenant default IngressController does not request NodePortService",
			"strategy", strategyType,
		)
		return 0, nil
	}

	statusStrategyType, _, _ := unstructured.NestedString(
		ingressController.Object,
		"status",
		"endpointPublishingStrategy",
		"type",
	)
	if statusStrategyType != "NodePortService" {
		log.V(1).Info(
			"tenant default IngressController has not admitted NodePortService yet",
			"strategy", statusStrategyType,
		)
		return 0, nil
	}

	routerService := &corev1.Service{}
	if err := tenantClient.Get(ctx, types.NamespacedName{
		Name:      "router-nodeport-default",
		Namespace: tenantIngressNamespace,
	}, routerService); err != nil {
		if apierrors.IsNotFound(err) {
			return 0, nil
		}
		return 0, fmt.Errorf("failed to get tenant default ingress NodePort Service: %w", err)
	}
	for _, port := range routerService.Spec.Ports {
		if port.Name == ingressHTTPSPortName && port.NodePort > 0 {
			return port.NodePort, nil
		}
	}
	return 0, nil
}

func isPodNetworkIngressSelector(selector map[string]string) bool {
	return selector != nil &&
		selector[LabelCAPIClusterName] != "" &&
		selector[LabelKubeVirt] == LabelKubeVirtLauncher
}

func ingressServiceTargetPort(service *corev1.Service, defaultPort int) int {
	for _, port := range service.Spec.Ports {
		if port.Name == ingressHTTPSPortName {
			return port.TargetPort.IntValue()
		}
	}
	return defaultPort
}

// GetServiceClusterIP returns the ClusterIP of a named Service, or empty string if not found.
func GetServiceClusterIP(ctx context.Context, c client.Client, name, namespace string) string {
	svc := &corev1.Service{}
	if err := c.Get(ctx, client.ObjectKey{Name: name, Namespace: namespace}, svc); err != nil {
		return ""
	}
	return svc.Spec.ClusterIP
}
