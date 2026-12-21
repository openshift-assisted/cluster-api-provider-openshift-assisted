package kubevirt_test

import (
	"encoding/base64"
	"fmt"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/openshift-assisted/cluster-api-provider-openshift-assisted/controlplane/internal/kubevirt"
)

var _ = Describe("Pod Network DNS Fix Manifests", func() {
	It("reloads NetworkManager and restores the MachineConfig resolv.conf", func() {
		manifests := kubevirt.GeneratePodNetworkDNSFixManifests(
			"test-cluster", "test.example.com", "", "10.96.0.10")
		Expect(manifests).To(HaveLen(2))

		resolvConf := "nameserver 10.96.0.10\nsearch cluster.local svc.cluster.local\noptions ndots:5\n"
		resolvConfB64 := base64.StdEncoding.EncodeToString([]byte(resolvConf))
		restoreCommand := fmt.Sprintf(
			"echo %s | base64 -d > /etc/resolv.conf", resolvConfB64)
		activationCommand := "network_manager_activation_failed=0; systemctl reload NetworkManager || { systemctl restart NetworkManager || network_manager_activation_failed=1; }"

		expectedFilenames := []string{
			"00-fix-dns-pod-network.yaml",
			"00-fix-dns-pod-network-worker.yaml",
		}
		roles := []string{"master", "worker"}
		for index, manifest := range manifests {
			Expect(manifest.Filename).To(Equal(expectedFilenames[index]))
			Expect(manifest.Content).To(ContainSubstring(fmt.Sprintf(
				"machineconfiguration.openshift.io/role: %s", roles[index])))
			Expect(manifest.Content).To(ContainSubstring(
				"name: capoa-dns-networkmanager-reload.service"))
			Expect(manifest.Content).To(ContainSubstring(activationCommand))
			Expect(manifest.Content).To(ContainSubstring(
				`&& test "$$network_manager_activation_failed" -eq 0`))
			Expect(manifest.Content).To(ContainSubstring(restoreCommand))
			Expect(manifest.Content).To(ContainSubstring(
				"After=NetworkManager-wait-online.service"))
			Expect(manifest.Content).To(ContainSubstring(
				"Before=kubelet.service crio.service bootkube.service"))
			Expect(strings.Count(manifest.Content, resolvConfB64)).To(Equal(2))
		}
	})
})
