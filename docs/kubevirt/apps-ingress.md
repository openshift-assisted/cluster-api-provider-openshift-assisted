# KubeVirt Tenant Application Ingress

For a KubeVirt tenant using pod networking, CAPOA publishes tenant application
traffic through one infra-cluster TLS-passthrough Route for
`*.apps.<cluster>.<baseDomain>`.

CAPOA creates a tenant-side `capoa-router-nodeport-default` Service in
`openshift-ingress`. The Service selects the operator-created default router
pods and exposes HTTPS on a NodePort. HyperShift KubeVirt uses the same
default-router NodePort path: it creates its default IngressController with
`NodePortService`, and the ingress operator creates
`router-nodeport-default`. CAPOA cannot safely mutate a default controller that
the ingress operator may already have created during bootstrap, so it creates
`capoa-router-nodeport-default` instead. This avoids changing the immutable
`endpointPublishingStrategy` or introducing a second tenant router while
preserving the same traffic path through the default router.

CAPOA creates a separate infra Service named `<cluster>-ingress-passthrough`.
The Service selects the tenant's control-plane `virt-launcher` Pods and
forwards TCP port 443 to the tenant NodePort. Kubernetes maintains both Service
backends, so adding, removing, or moving a VM does not require CAPOA to
maintain Endpoints or EndpointSlices. A control-plane NodePort can still
forward to tenant router Pods running on worker nodes through the tenant's
service network.

The backend selection is based on the readiness of the outer `virt-launcher`
Pods, not on the readiness of every nested tenant Node. If all control-plane
VMs are replaced simultaneously, apps traffic can be unavailable until at
least one nested control-plane Node is ready and can forward NodePort traffic
to a tenant router.

The wildcard Route host is `wildcard.apps.<cluster>.<baseDomain>` and its
`WildcardPolicy` is `Subdomain`. OpenShift replaces the configured host's first
label, so the Route matches `*.apps.<cluster>.<baseDomain>` and admits every
HTTPS tenant Route immediately. Its `targetPort` is the tenant NodePort because
an OpenShift Route `targetPort` selects a Service `targetPort`, not a Service
port.

Because external traffic reaches the default router, the tenant's default
router certificate and canary checks remain authoritative. This avoids the
canary-host mismatch that occurs when a wildcard Route forwards traffic to a
different router with a different admitted domain. The wildcard is intended for
standard OpenShift application hosts with one label before
`apps.<cluster>.<baseDomain>`, such as `console-openshift-console.apps...`;
it is not a general-purpose DNS wildcard for arbitrary nested application
subdomains.

CAPOA treats the wildcard Route as ready only after the default infra router
reports `Admitted=True`. Until the tenant NodePort is allocated or the infra
Route is admitted, reconciliation retries every 30 seconds.

This path supports HTTPS only. Plain HTTP Routes on the tenant apps domain are
not mirrored through the infra router. Port-80 requests, including redirect or
mixed HTTP paths, are not served by this path.

Bridge networking is unchanged. DNS normally resolves the tenant apps wildcard
directly to the tenant IngressVIP, bypassing the infra router. CAPOA retains the
wildcard Route for deployments that deliberately route bridge-networking
application traffic through the infra router, and bridge Services continue to
expose ports 443 and 80 without creating or modifying a tenant IngressController.

Existing pod-networking tenants receive the tenant Service and separate infra
passthrough Service on the next CAPOA reconciliation. CAPOA keeps the earlier
`<cluster>-ingress` Service and host-specific mirrored Routes until the new
wildcard Route is admitted, then removes them. This provides a non-destructive
cutover; existing tenants do not need to be recreated.
