package kubevirt_test

import (
	"encoding/base64"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/openshift-assisted/cluster-api-provider-openshift-assisted/controlplane/internal/kubevirt"
)

var _ = Describe("DNS Proxy Manifests", func() {
	Describe("GenerateDNSProxyManifests", func() {
		It("should generate configmap and daemonset manifests", func() {
			manifests := kubevirt.GenerateDNSProxyManifests("test-cluster", "apps.mgmt.example.com", "test-ns", "10.96.0.10")
			Expect(manifests).To(HaveLen(2))
			Expect(manifests[0].Filename).To(Equal("01-dns-proxy-configmap.yaml"))
			Expect(manifests[0].Content).To(ContainSubstring("test-cluster.apps.mgmt.example.com"))
			Expect(manifests[1].Filename).To(Equal("02-dns-proxy-daemonset.yaml"))
		})
	})

	Describe("GenerateDNSProxyManifestsWithIPs", func() {
		It("should generate a wildcard CNAME for tenant apps DNS", func() {
			manifests := kubevirt.GenerateDNSProxyManifestsWithIPs(
				"test-cluster",
				"apps.mgmt.example.com",
				"test-ns",
				"10.96.0.10",
				[]string{"10.96.0.1"},
				"router-default.apps.mgmt.example.com",
			)

			Expect(manifests).To(HaveLen(2))
			Expect(manifests[0].Content).To(ContainSubstring(
				"*  60   IN CNAME   router-default.apps.mgmt.example.com.",
			))
		})

		It("should forward external CNAME targets to the infra DNS service", func() {
			manifests := kubevirt.GenerateDNSProxyManifestsWithIPs(
				"test-cluster",
				"apps.mgmt.example.com",
				"test-ns",
				"10.96.0.10",
				[]string{"10.96.0.1"},
				"router-default.apps.mgmt.example.com",
			)

			Expect(manifests[0].Content).To(ContainSubstring(".:5353"))
			Expect(manifests[0].Content).To(ContainSubstring("forward . 10.96.0.10"))
		})

		It("should omit the apps CNAME when the router hostname is unavailable", func() {
			manifests := kubevirt.GenerateDNSProxyManifestsWithIPs(
				"test-cluster",
				"apps.mgmt.example.com",
				"test-ns",
				"10.96.0.10",
				[]string{"10.96.0.1"},
				"",
			)

			Expect(manifests[0].Content).NotTo(ContainSubstring("IN CNAME"))
		})
	})

	Describe("GenerateTenantDNSForwarderManifests", func() {
		It("should generate a forwarder manifest with node IPs", func() {
			manifests := kubevirt.GenerateTenantDNSForwarderManifests(
				"test-cluster.apps.mgmt.example.com",
				[]string{"10.128.2.5", "10.128.2.6"},
			)
			Expect(manifests).To(HaveLen(1))
			Expect(manifests[0].Filename).To(Equal("99-tenant-dns-forwarder.yaml"))
			Expect(manifests[0].Content).To(ContainSubstring("10.128.2.5"))
			Expect(manifests[0].Content).To(ContainSubstring("test-cluster.apps.mgmt.example.com"))
		})
	})
})

var _ = Describe("Ignition Overrides", func() {
	Describe("KubeVirtDiscoveryIgnitionOverride", func() {
		It("should generate ignition JSON containing API IP in base64 encoded content", func() {
			override, err := kubevirt.KubeVirtDiscoveryIgnitionOverride(
				"ssh-rsa AAAA...", "10.96.0.100", "test-cluster", "apps.mgmt.example.com", "")
			Expect(err).NotTo(HaveOccurred())
			Expect(override).To(ContainSubstring("ignition"))

			// The IP is base64 encoded inside the ignition script content
			for _, part := range strings.Split(override, "base64,") {
				if len(part) > 10 {
					decoded, err := base64.StdEncoding.DecodeString(strings.Split(part, "\"")[0])
					if err == nil && strings.Contains(string(decoded), "10.96.0.100") {
						Expect(string(decoded)).To(ContainSubstring("10.96.0.100"))
						return
					}
				}
			}
			Fail("API IP 10.96.0.100 not found in any base64 encoded content")
		})
	})

	Describe("KubeVirtInstallIgnitionOverride", func() {
		It("should generate valid ignition JSON with SSH key and placeholder manifests", func() {
			override, err := kubevirt.KubeVirtInstallIgnitionOverride("ssh-rsa AAAA...")
			Expect(err).NotTo(HaveOccurred())
			Expect(override).To(ContainSubstring("ignition"))
			Expect(override).To(ContainSubstring("ssh-rsa AAAA..."))
			Expect(override).To(ContainSubstring("placeholder"))
			// DNS files must NOT be in install ignition — the MachineConfig rendered
			// by MCS provides the correct DNS config; adding them here would override
			// the MCS files due to Ignition parent-config-takes-precedence merge semantics.
			Expect(override).NotTo(ContainSubstring("resolv.conf"))
			Expect(override).NotTo(ContainSubstring("99-capoa-dns"))
			Expect(override).NotTo(ContainSubstring("gai.conf"))
		})

		It("should generate valid ignition JSON without SSH key", func() {
			override, err := kubevirt.KubeVirtInstallIgnitionOverride("")
			Expect(err).NotTo(HaveOccurred())
			Expect(override).To(ContainSubstring("ignition"))
			Expect(override).To(ContainSubstring("placeholder"))
			Expect(override).NotTo(ContainSubstring("resolv.conf"))
		})
	})
})
