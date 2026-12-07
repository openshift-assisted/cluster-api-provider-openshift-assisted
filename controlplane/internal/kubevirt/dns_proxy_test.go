package kubevirt_test

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	controlplanev1alpha3 "github.com/openshift-assisted/cluster-api-provider-openshift-assisted/controlplane/api/v1alpha3"
	"github.com/openshift-assisted/cluster-api-provider-openshift-assisted/controlplane/internal/kubevirt"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

var _ = Describe("EnsureDNSProxy", func() {
	It("preserves the last apps CNAME when router discovery fails", func() {
		ctx := context.Background()
		scheme := runtime.NewScheme()
		utilruntime.Must(corev1.AddToScheme(scheme))
		utilruntime.Must(appsv1.AddToScheme(scheme))
		utilruntime.Must(controlplanev1alpha3.AddToScheme(scheme))

		oacp := &controlplanev1alpha3.OpenshiftAssistedControlPlane{
			ObjectMeta: metav1.ObjectMeta{Name: "test-cluster", Namespace: "test-ns"},
			Spec: controlplanev1alpha3.OpenshiftAssistedControlPlaneSpec{
				Config: controlplanev1alpha3.OpenshiftAssistedControlPlaneConfigSpec{
					ClusterName: "test-cluster",
					BaseDomain:  "apps.mgmt.example.com",
				},
			},
		}
		existingZone := "$ORIGIN apps.test-cluster.apps.mgmt.example.com.\n" +
			"*  60   IN CNAME   router-default.apps.mgmt.example.com.\n"
		configMap := &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: kubevirt.TenantDNSCorefileName, Namespace: "test-ns"},
			Data:       map[string]string{"apps.db": existingZone},
		}
		infraDNS := &corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: "dns-default", Namespace: "openshift-dns"},
			Spec:       corev1.ServiceSpec{ClusterIP: "10.96.10.1"},
		}
		fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(oacp, configMap, infraDNS).Build()

		err := kubevirt.EnsureDNSProxy(ctx, fakeClient, oacp, &kubevirt.DNSProxyConfig{
			APIIP: "10.96.10.10",
		}, "test-ns")
		Expect(err).NotTo(HaveOccurred())

		updatedConfigMap := &corev1.ConfigMap{}
		Expect(fakeClient.Get(ctx, client.ObjectKeyFromObject(configMap), updatedConfigMap)).To(Succeed())
		Expect(updatedConfigMap.Data["apps.db"]).To(Equal(existingZone))
		Expect(updatedConfigMap.Data["Corefile"]).To(ContainSubstring(".:5353"))
		Expect(updatedConfigMap.Data["Corefile"]).To(ContainSubstring("forward . 10.96.10.1"))
	})

	It("does not overwrite the Corefile when infra DNS discovery fails", func() {
		ctx := context.Background()
		scheme := runtime.NewScheme()
		utilruntime.Must(corev1.AddToScheme(scheme))
		utilruntime.Must(appsv1.AddToScheme(scheme))
		utilruntime.Must(controlplanev1alpha3.AddToScheme(scheme))

		oacp := &controlplanev1alpha3.OpenshiftAssistedControlPlane{
			ObjectMeta: metav1.ObjectMeta{Name: "test-cluster", Namespace: "test-ns"},
			Spec: controlplanev1alpha3.OpenshiftAssistedControlPlaneSpec{
				Config: controlplanev1alpha3.OpenshiftAssistedControlPlaneConfigSpec{
					ClusterName: "test-cluster",
					BaseDomain:  "apps.mgmt.example.com",
				},
			},
		}
		existingCorefile := "forward . 10.96.10.1:53\n"
		configMap := &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: kubevirt.TenantDNSCorefileName, Namespace: "test-ns"},
			Data:       map[string]string{"Corefile": existingCorefile},
		}
		fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(oacp, configMap).Build()

		err := kubevirt.EnsureDNSProxy(ctx, fakeClient, oacp, &kubevirt.DNSProxyConfig{
			APIIP: "10.96.10.10",
		}, "test-ns")
		Expect(err).To(HaveOccurred())

		updatedConfigMap := &corev1.ConfigMap{}
		Expect(fakeClient.Get(ctx, client.ObjectKeyFromObject(configMap), updatedConfigMap)).To(Succeed())
		Expect(updatedConfigMap.Data["Corefile"]).To(Equal(existingCorefile))
	})
})
