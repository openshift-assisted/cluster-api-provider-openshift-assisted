# KubeVirt Tenant Application Ingress

For a KubeVirt tenant using pod networking, CAPOA publishes tenant application
traffic through one infra-cluster TLS passthrough Route:
`*.apps.<cluster>.<baseDomain>`. The guest default IngressController uses the
`NodePortService` strategy from a day-0 installer manifest, because
`endpointPublishingStrategy` is immutable after the controller is admitted.
The infra ingress Service forwards TCP port 443 to the guest HTTPS NodePort.
The infra wildcard Route's targetPort is the same NodePort, because an
OpenShift Route targetPort selects a Service targetPort rather than a Service
port. The Route host is
`apps.<cluster>.<baseDomain>`; OpenShift's Subdomain wildcard policy matches
every host below that apex, including all tenant application hosts.
Kubernetes maintains the Service backends from the selected tenant
`virt-launcher` pods, so adding, removing, or moving a VM does not require
CAPOA to maintain endpoints.

This path supports HTTPS only. Plain HTTP Routes on the tenant apps domain are
not mirrored through the infra router.

Bridge networking is unchanged. DNS normally resolves the tenant apps wildcard
directly to the tenant IngressVIP, bypassing the infra router. CAPOA retains
the wildcard Route for deployments that deliberately route bridge-networking
application traffic through the infra router, and bridge Services continue to
expose ports 443 and 80 without changing the guest IngressController.

Existing pod-networking tenants that were installed with a `HostNetwork`
default IngressController are not migrated automatically. Recreate the tenant
with the day-0 manifest, or use a supported delete-and-recreate procedure for
the tenant IngressController, before adopting the NodePort passthrough path.
