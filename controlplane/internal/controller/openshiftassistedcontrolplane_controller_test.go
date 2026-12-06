/*
Copyright 2024.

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

package controller_test

import (
	"context"
	"fmt"
	"time"

	"github.com/openshift-assisted/cluster-api-provider-openshift-assisted/assistedinstaller"

	metal3v1beta1 "github.com/metal3-io/cluster-api-provider-metal3/api/v1beta1"
	"github.com/openshift/assisted-service/api/v1beta1"

	"github.com/openshift-assisted/cluster-api-provider-openshift-assisted/controlplane/internal/controller"
	"github.com/openshift-assisted/cluster-api-provider-openshift-assisted/controlplane/internal/release"
	"github.com/openshift-assisted/cluster-api-provider-openshift-assisted/controlplane/internal/upgrade"
	"github.com/openshift-assisted/cluster-api-provider-openshift-assisted/controlplane/internal/version"
	"github.com/openshift-assisted/cluster-api-provider-openshift-assisted/controlplane/internal/workloadclient"

	"github.com/golang/mock/gomock"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	hivev1 "github.com/openshift/hive/apis/hive/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/cluster-api/util/conditions"
	ctrlruntime "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	fakeclient "sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	bootstrapv1alpha2 "github.com/openshift-assisted/cluster-api-provider-openshift-assisted/bootstrap/api/v1alpha2"
	controlplanev1alpha3 "github.com/openshift-assisted/cluster-api-provider-openshift-assisted/controlplane/api/v1alpha3"

	testutils "github.com/openshift-assisted/cluster-api-provider-openshift-assisted/test/utils"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

var testK8sVersion = "1.30.0"

var _ = Describe("OpenshiftAssistedControlPlane Controller", func() {
	Context("When reconciling a resource", func() {
		const (
			openshiftAssistedControlPlaneName = "test-resource"
			clusterName                       = "test-cluster"
			namespace                         = "test"
		)
		var (
			ctx                           = context.Background()
			typeNamespacedName            types.NamespacedName
			cluster                       *clusterv1.Cluster
			controllerReconciler          *controller.OpenshiftAssistedControlPlaneReconciler
			k8sClient                     client.Client
			ctrl                          *gomock.Controller
			mockKubernetesVersionDetector *version.MockKubernetesVersionDetector
			mockUpgradeFactory            *upgrade.MockClusterUpgradeFactory
			mockUpgrader                  *upgrade.MockClusterUpgrade
		)

		BeforeEach(func() {
			ctrl = gomock.NewController(GinkgoT())
			k8sClient = fakeclient.NewClientBuilder().
				WithScheme(testScheme).
				WithStatusSubresource(&controlplanev1alpha3.OpenshiftAssistedControlPlane{}).
				Build()

			mockKubernetesVersionDetector = version.NewMockKubernetesVersionDetector(ctrl)
			mockKubernetesVersionDetector.EXPECT().GetKubernetesVersion(gomock.Any(), gomock.Any()).Return(&testK8sVersion, nil).AnyTimes()

			mockUpgrader = upgrade.NewMockClusterUpgrade(ctrl)
			mockUpgrader.EXPECT().IsUpgradeInProgress(gomock.Any()).Return(false, nil).AnyTimes()
			mockUpgrader.EXPECT().GetCurrentVersion(gomock.Any()).Return("4.18.0", nil).AnyTimes()
			mockUpgrader.EXPECT().IsDesiredVersionUpdated(gomock.Any(), gomock.Any()).Return(true, nil).AnyTimes()
			mockUpgrader.EXPECT().GetUpgradeStatus(gomock.Any()).Return("", nil).AnyTimes()

			mockUpgradeFactory = upgrade.NewMockClusterUpgradeFactory(ctrl)
			mockUpgradeFactory.EXPECT().NewUpgrader(gomock.Any()).Return(mockUpgrader, nil).AnyTimes()

			ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace}}
			Expect(k8sClient.Create(ctx, ns)).To(Succeed())
			typeNamespacedName = types.NamespacedName{
				Name:      openshiftAssistedControlPlaneName,
				Namespace: namespace,
			}
			controllerReconciler = &controller.OpenshiftAssistedControlPlaneReconciler{
				Client:             k8sClient,
				Scheme:             k8sClient.Scheme(),
				K8sVersionDetector: mockKubernetesVersionDetector,
				UpgradeFactory:     mockUpgradeFactory,
			}

			By("creating a cluster")
			cluster = &clusterv1.Cluster{}
			err := k8sClient.Get(ctx, types.NamespacedName{Name: clusterName, Namespace: namespace}, cluster)
			if err != nil && errors.IsNotFound(err) {
				cluster = testutils.NewCluster(clusterName, namespace)
				err := k8sClient.Create(ctx, cluster)
				Expect(err).NotTo(HaveOccurred())
			}
		})

		AfterEach(func() {
			ctrl.Finish()
			k8sClient = nil
		})

		When("when a cluster owns this OpenshiftAssistedControlPlane", func() {
			It("should successfully create a cluster deployment", func() {
				By("setting the cluster as the owner ref on the OACP")

				openshiftAssistedControlPlane := testutils.NewOpenshiftAssistedControlPlane(namespace, openshiftAssistedControlPlaneName)
				openshiftAssistedControlPlane.SetOwnerReferences(
					[]metav1.OwnerReference{
						*metav1.NewControllerRef(cluster, clusterv1.GroupVersion.WithKind(clusterv1.ClusterKind)),
					},
				)
				Expect(k8sClient.Create(ctx, openshiftAssistedControlPlane)).To(Succeed())

				By("checking if the OpenshiftAssistedControlPlane created the cluster deployment after reconcile")
				_, err := controllerReconciler.Reconcile(ctx, reconcile.Request{
					NamespacedName: typeNamespacedName,
				})
				Expect(err).NotTo(HaveOccurred())
				err = k8sClient.Get(ctx, typeNamespacedName, openshiftAssistedControlPlane)
				Expect(err).NotTo(HaveOccurred())

				Expect(openshiftAssistedControlPlane.Status.Version).To(Equal(testK8sVersion))
				By("checking that the cluster deployment was created")
				cd := &hivev1.ClusterDeployment{}
				err = k8sClient.Get(ctx, typeNamespacedName, cd)
				Expect(err).NotTo(HaveOccurred())
				Expect(cd).NotTo(BeNil())

				// assert ClusterDeployment properties
				Expect(cd.Spec.ClusterName).To(Equal(clusterName))
				Expect(cd.Spec.BaseDomain).To(Equal(openshiftAssistedControlPlane.Spec.Config.BaseDomain))
				Expect(cd.Spec.PullSecretRef).To(Equal(openshiftAssistedControlPlane.Spec.Config.PullSecretRef))

			})
		})

		When("a cluster owns this OpenshiftAssistedControlPlane", func() {
			It("should successfully create a cluster deployment and match OpenshiftAssistedControlPlane properties", func() {
				By("setting the cluster as the owner ref on the OpenshiftAssistedControlPlane")

				pullSecret := assistedinstaller.GenerateFakePullSecret("my-pullsecret", namespace)
				Expect(k8sClient.Create(ctx, pullSecret)).To(Succeed())

				kubeconfigSecret := &corev1.Secret{
					TypeMeta: metav1.TypeMeta{},
					ObjectMeta: metav1.ObjectMeta{
						Name:      "test-cluster-kubeconfig",
						Namespace: namespace,
					},
					Data: map[string][]byte{"value": []byte("fake-kubeconfig")},
				}
				Expect(k8sClient.Create(ctx, kubeconfigSecret)).To(Succeed())

				openshiftAssistedControlPlane := testutils.NewOpenshiftAssistedControlPlane(namespace, openshiftAssistedControlPlaneName)
				openshiftAssistedControlPlane.Spec.Config.ClusterName = "my-cluster"
				openshiftAssistedControlPlane.Spec.Config.PullSecretRef = &corev1.LocalObjectReference{
					Name: "my-pullsecret",
				}
				openshiftAssistedControlPlane.Spec.Config.BaseDomain = "example.com"
				openshiftAssistedControlPlane.SetOwnerReferences(
					[]metav1.OwnerReference{
						*metav1.NewControllerRef(cluster, clusterv1.GroupVersion.WithKind(clusterv1.ClusterKind)),
					},
				)
				// Simulate AgentClusterInstall marking KubeconfigAvailableCondition and ControlPlaneAvailableCondition
				conditions.Set(openshiftAssistedControlPlane, metav1.Condition{
					Type:   string(controlplanev1alpha3.KubeconfigAvailableCondition),
					Status: metav1.ConditionTrue,
					Reason: string(controlplanev1alpha3.KubeconfigAvailableCondition),
				})
				conditions.Set(openshiftAssistedControlPlane, metav1.Condition{
					Type:   string(controlplanev1alpha3.ControlPlaneAvailableCondition),
					Status: metav1.ConditionTrue,
					Reason: string(controlplanev1alpha3.ControlPlaneAvailableCondition),
				})

				Expect(k8sClient.Create(ctx, openshiftAssistedControlPlane)).To(Succeed())

				By("checking if the OpenshiftAssistedControlPlane created the cluster deployment after reconcile")
				_, err := controllerReconciler.Reconcile(ctx, reconcile.Request{
					NamespacedName: typeNamespacedName,
				})
				Expect(err).NotTo(HaveOccurred())
				err = k8sClient.Get(ctx, typeNamespacedName, openshiftAssistedControlPlane)
				Expect(err).NotTo(HaveOccurred())

				By("checking conditions ready")
				expectedReadyConditions := []clusterv1.ConditionType{
					controlplanev1alpha3.MachinesCreatedCondition,
					controlplanev1alpha3.KubeconfigAvailableCondition,
					controlplanev1alpha3.KubernetesVersionAvailableCondition,
				}
				checkReadyConditions(expectedReadyConditions, openshiftAssistedControlPlane)

				By("checking that the cluster deployment was created")
				cd := &hivev1.ClusterDeployment{}
				err = k8sClient.Get(ctx, typeNamespacedName, cd)
				Expect(err).NotTo(HaveOccurred())
				Expect(cd).NotTo(BeNil())

				// assert ClusterDeployment properties
				Expect(cd.Spec.ClusterName).To(Equal(openshiftAssistedControlPlane.Spec.Config.ClusterName))
				Expect(cd.Spec.BaseDomain).To(Equal(openshiftAssistedControlPlane.Spec.Config.BaseDomain))
				Expect(cd.Spec.PullSecretRef).To(Equal(openshiftAssistedControlPlane.Spec.Config.PullSecretRef))
			})
		})

		When("a pull secret isn't set on the OpenshiftAssistedControlPlane", func() {
			It("should successfully create the ClusterDeployment with the default fake pull secret", func() {
				By("setting the cluster as the owner ref on the OpenshiftAssistedControlPlane")
				openshiftAssistedControlPlane := testutils.NewOpenshiftAssistedControlPlane(namespace, openshiftAssistedControlPlaneName)
				openshiftAssistedControlPlane.SetOwnerReferences(
					[]metav1.OwnerReference{
						*metav1.NewControllerRef(cluster, clusterv1.GroupVersion.WithKind(clusterv1.ClusterKind)),
					},
				)
				Expect(k8sClient.Create(ctx, openshiftAssistedControlPlane)).To(Succeed())

				By("checking if the OpenshiftAssistedControlPlane created the cluster deployment after reconcile")
				_, err := controllerReconciler.Reconcile(ctx, reconcile.Request{
					NamespacedName: typeNamespacedName,
				})
				Expect(err).NotTo(HaveOccurred())
				err = k8sClient.Get(ctx, typeNamespacedName, openshiftAssistedControlPlane)
				Expect(err).NotTo(HaveOccurred())

				By("checking that the fake pull secret was created")
				pullSecret := &corev1.Secret{}
				err = k8sClient.Get(ctx, types.NamespacedName{Name: "placeholder-pull-secret", Namespace: namespace}, pullSecret)
				Expect(err).NotTo(HaveOccurred())
				Expect(pullSecret).NotTo(BeNil())
				Expect(pullSecret.Data).NotTo(BeNil())
				Expect(pullSecret.Data).To(HaveKey(".dockerconfigjson"))

				By("checking that the cluster deployment was created and references the fake pull secret")
				cd := &hivev1.ClusterDeployment{}
				err = k8sClient.Get(ctx, typeNamespacedName, cd)
				Expect(err).NotTo(HaveOccurred())
				Expect(cd).NotTo(BeNil())

				Expect(cd.Spec.PullSecretRef).NotTo(BeNil())
				Expect(cd.Spec.PullSecretRef.Name).To(Equal("placeholder-pull-secret"))

			})
		})
		It("should add a finalizer to the OpenshiftAssistedControlPlane if it's not being deleted", func() {
			By("setting the owner ref on the OpenshiftAssistedControlPlane")

			openshiftAssistedControlPlane := testutils.NewOpenshiftAssistedControlPlane(namespace, openshiftAssistedControlPlaneName)
			openshiftAssistedControlPlane.SetOwnerReferences(
				[]metav1.OwnerReference{
					*metav1.NewControllerRef(cluster, clusterv1.GroupVersion.WithKind(clusterv1.ClusterKind)),
				},
			)
			Expect(k8sClient.Create(ctx, openshiftAssistedControlPlane)).To(Succeed())

			_, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())

			By("checking if the OpenshiftAssistedControlPlane has the finalizer")
			err = k8sClient.Get(ctx, typeNamespacedName, openshiftAssistedControlPlane)
			Expect(err).NotTo(HaveOccurred())
			Expect(openshiftAssistedControlPlane.Finalizers).NotTo(BeEmpty())
			Expect(openshiftAssistedControlPlane.Finalizers).To(ContainElement("openshiftassistedcontrolplane." + controlplanev1alpha3.Group + "/deprovision"))
		})
		When("an invalid version is set on the OpenshiftAssistedControlPlane", func() {
			It("should return error", func() {
				By("setting the cluster as the owner ref on the OpenshiftAssistedControlPlane")
				openshiftAssistedControlPlane := testutils.NewOpenshiftAssistedControlPlane(namespace, openshiftAssistedControlPlaneName)
				openshiftAssistedControlPlane.Spec.DistributionVersion = "4.12.0"
				openshiftAssistedControlPlane.SetOwnerReferences(
					[]metav1.OwnerReference{
						*metav1.NewControllerRef(cluster, clusterv1.GroupVersion.WithKind(clusterv1.ClusterKind)),
					},
				)
				Expect(k8sClient.Create(ctx, openshiftAssistedControlPlane)).To(Succeed())
				By("checking if the condition of invalid version")
				_, err := controllerReconciler.Reconcile(ctx, reconcile.Request{
					NamespacedName: typeNamespacedName,
				})
				Expect(err).NotTo(HaveOccurred())

				Expect(k8sClient.Get(ctx, typeNamespacedName, openshiftAssistedControlPlane)).To(Succeed())

				condition := conditions.Get(openshiftAssistedControlPlane,
					string(controlplanev1alpha3.MachinesCreatedCondition),
				)
				Expect(condition).NotTo(BeNil())
				Expect(condition.Message).To(Equal("version 4.12.0 is not supported, the minimum supported version is 4.14.0"))

			})
		})
	})
})

var _ = Describe("Upgrade scenarios", func() {
	const (
		openshiftAssistedControlPlaneName = "test-resource"
		clusterName                       = "test-cluster"
		namespace                         = "test"
		currentVersion                    = "4.14.0"
		desiredVersion                    = "4.15.0"
	)

	var (
		ctx                           context.Context
		typeNamespacedName            types.NamespacedName
		cluster                       *clusterv1.Cluster
		controllerReconciler          *controller.OpenshiftAssistedControlPlaneReconciler
		k8sClient                     client.Client
		ctrl                          *gomock.Controller
		mockKubernetesVersionDetector *version.MockKubernetesVersionDetector
		mockUpgradeFactory            *upgrade.MockClusterUpgradeFactory
		mockUpgrader                  *upgrade.MockClusterUpgrade
		openshiftAssistedControlPlane *controlplanev1alpha3.OpenshiftAssistedControlPlane
	)

	BeforeEach(func() {
		ctx = context.Background()
		ctrl = gomock.NewController(GinkgoT())
		k8sClient = fakeclient.NewClientBuilder().
			WithScheme(testScheme).
			WithStatusSubresource(&controlplanev1alpha3.OpenshiftAssistedControlPlane{}).
			Build()

		mockKubernetesVersionDetector = version.NewMockKubernetesVersionDetector(ctrl)
		mockKubernetesVersionDetector.EXPECT().GetKubernetesVersion(gomock.Any(), gomock.Any()).Return(&testK8sVersion, nil).AnyTimes()

		mockUpgrader = upgrade.NewMockClusterUpgrade(ctrl)
		mockUpgradeFactory = upgrade.NewMockClusterUpgradeFactory(ctrl)

		typeNamespacedName = types.NamespacedName{
			Name:      openshiftAssistedControlPlaneName,
			Namespace: namespace,
		}

		controllerReconciler = &controller.OpenshiftAssistedControlPlaneReconciler{
			Client:             k8sClient,
			Scheme:             k8sClient.Scheme(),
			K8sVersionDetector: mockKubernetesVersionDetector,
			UpgradeFactory:     mockUpgradeFactory,
		}

		ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace}}
		Expect(k8sClient.Create(ctx, ns)).To(Succeed())

		cluster = testutils.NewCluster(clusterName, namespace)
		Expect(k8sClient.Create(ctx, cluster)).To(Succeed())

		// Create kubeconfig secret
		kubeconfigSecret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-cluster-kubeconfig",
				Namespace: namespace,
			},
			Data: map[string][]byte{"value": []byte("fake-kubeconfig")},
		}
		Expect(k8sClient.Create(ctx, kubeconfigSecret)).To(Succeed())

		openshiftAssistedControlPlane = testutils.NewOpenshiftAssistedControlPlane(namespace, openshiftAssistedControlPlaneName)
		openshiftAssistedControlPlane.SetOwnerReferences([]metav1.OwnerReference{
			*metav1.NewControllerRef(cluster, clusterv1.GroupVersion.WithKind(clusterv1.ClusterKind)),
		})
		openshiftAssistedControlPlane.Spec.DistributionVersion = desiredVersion
		conditions.Set(openshiftAssistedControlPlane, metav1.Condition{
			Type:   string(controlplanev1alpha3.KubeconfigAvailableCondition),
			Status: metav1.ConditionTrue,
			Reason: string(controlplanev1alpha3.KubeconfigAvailableCondition),
		})
		conditions.Set(openshiftAssistedControlPlane, metav1.Condition{
			Type:   string(controlplanev1alpha3.ControlPlaneAvailableCondition),
			Status: metav1.ConditionTrue,
			Reason: string(controlplanev1alpha3.ControlPlaneAvailableCondition),
		})
		Expect(k8sClient.Create(ctx, openshiftAssistedControlPlane)).To(Succeed())
	})

	AfterEach(func() {
		ctrl.Finish()
	})

	It("should handle upgrade when no upgrade is in progress", func() {
		mockUpgradeFactory.EXPECT().NewUpgrader(gomock.Any()).Return(mockUpgrader, nil)
		mockUpgrader.EXPECT().IsUpgradeInProgress(gomock.Any()).Return(false, nil)
		mockUpgrader.EXPECT().GetCurrentVersion(gomock.Any()).Return(currentVersion, nil)
		mockUpgrader.EXPECT().GetUpgradeStatus(gomock.Any()).Return("", nil)
		mockUpgrader.EXPECT().IsDesiredVersionUpdated(gomock.Any(), desiredVersion).Return(false, nil)
		mockUpgrader.EXPECT().UpdateClusterVersionDesiredUpdate(gomock.Any(), desiredVersion, gomock.Any(), gomock.Any()).Return(nil)

		result, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
		Expect(err).NotTo(HaveOccurred())
		Expect(result).To(Equal(ctrlruntime.Result{
			RequeueAfter: 1 * time.Minute,
		}))

		err = k8sClient.Get(ctx, typeNamespacedName, openshiftAssistedControlPlane)
		Expect(err).NotTo(HaveOccurred())
		Expect(openshiftAssistedControlPlane.Status.DistributionVersion).To(Equal(currentVersion))
	})

	It("should handle upgrade in progress", func() {
		mockUpgradeFactory.EXPECT().NewUpgrader(gomock.Any()).Return(mockUpgrader, nil)
		mockUpgrader.EXPECT().IsUpgradeInProgress(gomock.Any()).Return(true, nil)
		mockUpgrader.EXPECT().GetCurrentVersion(gomock.Any()).Return(currentVersion, nil)
		mockUpgrader.EXPECT().GetUpgradeStatus(gomock.Any()).Return("upgrading cluster", nil)
		mockUpgrader.EXPECT().IsDesiredVersionUpdated(gomock.Any(), desiredVersion).Return(true, nil)
		conditions.Set(openshiftAssistedControlPlane, metav1.Condition{
			Type:    string(controlplanev1alpha3.UpgradeCompletedCondition),
			Status:  metav1.ConditionFalse,
			Reason:  controlplanev1alpha3.UpgradeInProgressReason,
			Message: "upgrade in progress",
		})

		result, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
		Expect(err).NotTo(HaveOccurred())
		Expect(result).To(Equal(ctrlruntime.Result{RequeueAfter: time.Minute}))

		err = k8sClient.Get(ctx, typeNamespacedName, openshiftAssistedControlPlane)
		Expect(err).NotTo(HaveOccurred())
		condition := conditions.Get(openshiftAssistedControlPlane, string(controlplanev1alpha3.UpgradeCompletedCondition))
		// we expect the upgrade to be in progress
		Expect(condition).NotTo(BeNil())
		Expect(condition.Status).To(Equal(metav1.ConditionFalse))
		Expect(condition.Reason).To(Equal(controlplanev1alpha3.UpgradeInProgressReason))
		Expect(condition.Message).To(Equal("upgrade to version 4.15.0 in progress\nupgrading cluster"))
	})

	It("should handle completed upgrade", func() {
		mockUpgradeFactory.EXPECT().NewUpgrader(gomock.Any()).Return(mockUpgrader, nil)
		mockUpgrader.EXPECT().IsUpgradeInProgress(gomock.Any()).Return(false, nil)
		mockUpgrader.EXPECT().GetCurrentVersion(gomock.Any()).Return(desiredVersion, nil)
		mockUpgrader.EXPECT().GetUpgradeStatus(gomock.Any()).Return("", nil)
		mockUpgrader.EXPECT().IsDesiredVersionUpdated(gomock.Any(), desiredVersion).Return(true, nil)

		// Make sure upgrade is in progress: once we reconcile it should be marked as complete
		conditions.Set(openshiftAssistedControlPlane, metav1.Condition{
			Type:    string(controlplanev1alpha3.UpgradeCompletedCondition),
			Status:  metav1.ConditionFalse,
			Reason:  controlplanev1alpha3.UpgradeInProgressReason,
			Message: "upgrade in progress",
		})
		Expect(k8sClient.Status().Update(ctx, openshiftAssistedControlPlane)).To(Succeed())

		result, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
		Expect(err).NotTo(HaveOccurred())
		Expect(result).To(Equal(ctrlruntime.Result{}))

		err = k8sClient.Get(ctx, typeNamespacedName, openshiftAssistedControlPlane)
		Expect(err).NotTo(HaveOccurred())
		Expect(openshiftAssistedControlPlane.Status.DistributionVersion).To(Equal(desiredVersion))

		condition := conditions.Get(openshiftAssistedControlPlane, string(controlplanev1alpha3.UpgradeCompletedCondition))
		Expect(condition).NotTo(BeNil())
		Expect(condition.Status).To(Equal(metav1.ConditionTrue))
	})

	It("should handle upgrade errors", func() {
		expectedError := fmt.Errorf("upgrade failed")
		mockUpgradeFactory.EXPECT().NewUpgrader(gomock.Any()).Return(mockUpgrader, nil)
		mockUpgrader.EXPECT().IsUpgradeInProgress(gomock.Any()).Return(false, nil)
		mockUpgrader.EXPECT().GetCurrentVersion(gomock.Any()).Return(currentVersion, nil)
		mockUpgrader.EXPECT().GetUpgradeStatus(gomock.Any()).Return("failed to upgrade", nil)
		mockUpgrader.EXPECT().IsDesiredVersionUpdated(gomock.Any(), desiredVersion).Return(false, nil)
		mockUpgrader.EXPECT().UpdateClusterVersionDesiredUpdate(gomock.Any(), desiredVersion, gomock.Any(), gomock.Any()).Return(expectedError)

		_, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring(expectedError.Error()))
	})

	It("should handle errors getting current version", func() {
		expectedError := fmt.Errorf("failed to get version")
		mockUpgradeFactory.EXPECT().NewUpgrader(gomock.Any()).Return(mockUpgrader, nil)
		mockUpgrader.EXPECT().IsUpgradeInProgress(gomock.Any()).Return(false, nil)
		mockUpgrader.EXPECT().GetUpgradeStatus(gomock.Any()).Return("", nil)
		mockUpgrader.EXPECT().GetCurrentVersion(gomock.Any()).Return("", expectedError)

		// When current version can't be determined (cluster may still be installing,
		// e.g. ClusterVersion has no completed history entry yet), the controller
		// defers upgrade reconciliation gracefully rather than treating this as a
		// hard error, and crucially must not fall through to the upgrade-push logic
		// with a stale/empty status.DistributionVersion.
		result, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(30 * time.Second))
	})

	It("should not push upgrade when already in progress regardless of repository override", func() {
		repoOverride := "custom.registry.io/openshift-release-dev/ocp-release"
		openshiftAssistedControlPlane.Annotations = map[string]string{
			release.ReleaseImageRepositoryOverrideAnnotation: repoOverride,
		}
		Expect(k8sClient.Update(ctx, openshiftAssistedControlPlane)).To(Succeed())

		mockUpgradeFactory.EXPECT().NewUpgrader(gomock.Any()).Return(mockUpgrader, nil)
		mockUpgrader.EXPECT().IsUpgradeInProgress(gomock.Any()).Return(true, nil)
		mockUpgrader.EXPECT().GetCurrentVersion(gomock.Any()).Return(currentVersion, nil)
		mockUpgrader.EXPECT().GetUpgradeStatus(gomock.Any()).Return("", nil)
		mockUpgrader.EXPECT().IsDesiredVersionUpdated(gomock.Any(), desiredVersion).Return(false, nil)

		// When upgrade is already in progress, the controller observes without
		// pushing another update, regardless of repository overrides.
		result, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(1 * time.Minute))

		err = k8sClient.Get(ctx, typeNamespacedName, openshiftAssistedControlPlane)
		Expect(err).NotTo(HaveOccurred())
		condition := conditions.Get(openshiftAssistedControlPlane, string(controlplanev1alpha3.UpgradeCompletedCondition))
		Expect(condition).NotTo(BeNil())
		Expect(condition.Status).To(Equal(metav1.ConditionFalse))
		Expect(condition.Message).To(Equal("upgrade to version 4.15.0 in progress\n"))
	})

	It("should pass repository override option when pushing upgrade", func() {
		repoOverride := "custom.registry.io/openshift-release-dev/ocp-release"
		openshiftAssistedControlPlane.Annotations = map[string]string{
			release.ReleaseImageRepositoryOverrideAnnotation: repoOverride,
		}
		Expect(k8sClient.Update(ctx, openshiftAssistedControlPlane)).To(Succeed())

		mockUpgradeFactory.EXPECT().NewUpgrader(gomock.Any()).Return(mockUpgrader, nil)
		mockUpgrader.EXPECT().IsUpgradeInProgress(gomock.Any()).Return(false, nil)
		mockUpgrader.EXPECT().GetCurrentVersion(gomock.Any()).Return(currentVersion, nil)
		mockUpgrader.EXPECT().GetUpgradeStatus(gomock.Any()).Return("", nil)
		mockUpgrader.EXPECT().IsDesiredVersionUpdated(gomock.Any(), desiredVersion).Return(false, nil)
		mockUpgrader.EXPECT().UpdateClusterVersionDesiredUpdate(gomock.Any(), desiredVersion, gomock.Any(),
			gomock.Any(), // pull secret option
			upgrade.ClusterUpgradeOption{
				Name:  upgrade.ReleaseImageRepositoryOverrideOption,
				Value: repoOverride,
			},
		).Return(nil)

		result, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(1 * time.Minute))
	})
})

var _ = Describe("Scale operations and machine updates", func() {
	const (
		openshiftAssistedControlPlaneName = "test-resource"
		clusterName                       = "test-cluster"
		namespace                         = "test"
	)

	var (
		ctx                           context.Context
		typeNamespacedName            types.NamespacedName
		cluster                       *clusterv1.Cluster
		controllerReconciler          *controller.OpenshiftAssistedControlPlaneReconciler
		k8sClient                     client.Client
		ctrl                          *gomock.Controller
		mockKubernetesVersionDetector *version.MockKubernetesVersionDetector
		oacp                          *controlplanev1alpha3.OpenshiftAssistedControlPlane
	)

	BeforeEach(func() {
		ctx = context.Background()
		ctrl = gomock.NewController(GinkgoT())
		k8sClient = fakeclient.NewClientBuilder().
			WithScheme(testScheme).
			WithStatusSubresource(&clusterv1.Cluster{}, &controlplanev1alpha3.OpenshiftAssistedControlPlane{}, &clusterv1.Machine{}).
			Build()

		mockKubernetesVersionDetector = version.NewMockKubernetesVersionDetector(ctrl)
		mockKubernetesVersionDetector.EXPECT().GetKubernetesVersion(gomock.Any(), gomock.Any()).Return(&testK8sVersion, nil).AnyTimes()

		Expect(k8sClient.Create(ctx, getMetal3MachineTemplateCRD())).To(Succeed())
		machineTemplate := getMachineTemplate("infratemplate", namespace)
		Expect(k8sClient.Create(ctx, &machineTemplate)).To(Succeed())

		typeNamespacedName = types.NamespacedName{
			Name:      openshiftAssistedControlPlaneName,
			Namespace: namespace,
		}

		controllerReconciler = &controller.OpenshiftAssistedControlPlaneReconciler{
			Client:             k8sClient,
			Scheme:             k8sClient.Scheme(),
			K8sVersionDetector: mockKubernetesVersionDetector,
		}

		ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace}}
		Expect(k8sClient.Create(ctx, ns)).To(Succeed())

		cluster = testutils.NewCluster(clusterName, namespace)
		Expect(k8sClient.Create(ctx, cluster)).To(Succeed())

		oacp = testutils.NewOpenshiftAssistedControlPlane(namespace, openshiftAssistedControlPlaneName)
		oacp.SetOwnerReferences([]metav1.OwnerReference{
			*metav1.NewControllerRef(cluster, clusterv1.GroupVersion.WithKind(clusterv1.ClusterKind)),
		})
		oacp.Spec.MachineTemplate.InfrastructureRef = clusterv1.ContractVersionedObjectReference{
			Kind:     "Metal3MachineTemplate",
			Name:     "infratemplate",
			APIGroup: "infrastructure.cluster.x-k8s.io",
		}
	})

	AfterEach(func() {
		ctrl.Finish()
	})

	Context("Scale up operations", func() {
		It("should create a new machine when scaling up", func() {
			expectedMachineNumber := 3

			oacp.Spec.Replicas = int32(expectedMachineNumber)
			Expect(k8sClient.Create(ctx, oacp)).To(Succeed())

			// Each reconcile will only scale up one machine
			for i := 0; i < expectedMachineNumber; i++ {
				result, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
				Expect(err).NotTo(HaveOccurred())
				Expect(result).To(Equal(ctrlruntime.Result{}))
			}

			// the fourth reconcile should have no effect on scaling up machines
			result, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(Equal(ctrlruntime.Result{}))

			machineList := &clusterv1.MachineList{}
			Expect(k8sClient.List(ctx, machineList, client.InNamespace(namespace))).To(Succeed())
			Expect(machineList.Items).To(HaveLen(expectedMachineNumber))

			// Verify machine properties
			for _, machine := range machineList.Items {
				Expect(machine.Labels).To(HaveKeyWithValue(clusterv1.ClusterNameLabel, clusterName))
				Expect(machine.Labels).To(HaveKeyWithValue(clusterv1.MachineControlPlaneLabel, ""))
				Expect(machine.Annotations).To(HaveKeyWithValue("bmac.agent-install.openshift.io/role", "master"))
			}
		})

		It("should distribute machines across failure domains", func() {
			expectedMachineNumber := 3

			oacp.Spec.Replicas = int32(expectedMachineNumber)
			Expect(k8sClient.Create(ctx, oacp)).To(Succeed())

			isControlPlane := true
			cluster.Status.FailureDomains = []clusterv1.FailureDomain{
				{Name: "zone-1", ControlPlane: &isControlPlane},
				{Name: "zone-2", ControlPlane: &isControlPlane},
				{Name: "zone-3", ControlPlane: &isControlPlane},
			}
			Expect(k8sClient.Status().Update(ctx, cluster)).To(Succeed())

			// Each reconcile will only scale up one machine
			for i := 0; i < expectedMachineNumber; i++ {
				result, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
				Expect(err).NotTo(HaveOccurred())
				Expect(result).To(Equal(ctrlruntime.Result{}))
			}

			machineList := &clusterv1.MachineList{}
			Expect(k8sClient.List(ctx, machineList, client.InNamespace(namespace))).To(Succeed())
			Expect(machineList.Items).To(HaveLen(3))

			// Count machines per failure domain
			fdCount := make(map[string]int)
			for _, machine := range machineList.Items {
				if machine.Spec.FailureDomain != "" {
					fdCount[machine.Spec.FailureDomain]++
				}
			}

			// Verify distribution
			Expect(fdCount).To(HaveLen(3))
			for _, count := range fdCount {
				Expect(count).To(Equal(1))
			}
		})
	})

	Context("ReadyReplicas status", func() {
		var (
			machineList *clusterv1.MachineList
		)

		BeforeEach(func() {
			oacp.Spec.Replicas = 3
			Expect(k8sClient.Create(ctx, oacp)).To(Succeed())
			for i := 0; i < 3; i++ {
				_, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
				Expect(err).NotTo(HaveOccurred())
			}
			machineList = &clusterv1.MachineList{}
			Expect(k8sClient.List(ctx, machineList, client.InNamespace(namespace))).To(Succeed())
		})

		It("should have ReadyReplicas count correct when all machines are ready", func() {
			readyCondition := metav1.Condition{
				Type:   clusterv1.MachineReadyCondition,
				Status: metav1.ConditionTrue,
				Reason: clusterv1.MachineReadyReason,
			}
			for i := range machineList.Items {
				machine := &machineList.Items[i]
				conditions.Set(machine, readyCondition)
				Expect(k8sClient.Status().Update(ctx, machine)).To(Succeed())
			}

			_, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())

			Expect(k8sClient.Get(ctx, typeNamespacedName, oacp)).To(Succeed())
			Expect(oacp.Status.ReadyReplicas).NotTo(BeNil())
			Expect(*oacp.Status.ReadyReplicas).To(Equal(int32(3)))
		})

		It("should have ReadyReplicas count correct when no machines are ready", func() {
			readyCondition := metav1.Condition{
				Type:    clusterv1.MachineReadyCondition,
				Status:  metav1.ConditionFalse,
				Reason:  clusterv1.MachineNotReadyReason,
				Message: "Machine is not ready",
			}
			for i := range machineList.Items {
				machine := &machineList.Items[i]
				conditions.Set(machine, readyCondition)
				Expect(k8sClient.Status().Update(ctx, machine)).To(Succeed())
			}

			_, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())

			Expect(k8sClient.Get(ctx, typeNamespacedName, oacp)).To(Succeed())
			Expect(oacp.Status.ReadyReplicas).NotTo(BeNil())
			Expect(*oacp.Status.ReadyReplicas).To(Equal(int32(0)))
		})

		It("should have ReadyReplicas count correct when some machines are ready", func() {
			unreadyCondition := metav1.Condition{
				Type:    clusterv1.MachineReadyCondition,
				Status:  metav1.ConditionFalse,
				Reason:  clusterv1.MachineNotReadyReason,
				Message: "Machine is not ready",
			}
			readyCondition := metav1.Condition{
				Type:    clusterv1.MachineReadyCondition,
				Status:  metav1.ConditionTrue,
				Reason:  clusterv1.MachineReadyReason,
				Message: "Machine is ready",
			}
			for i := range machineList.Items {
				machine := &machineList.Items[i]
				if i%2 == 0 {
					conditions.Set(machine, readyCondition)
				} else {
					conditions.Set(machine, unreadyCondition)
				}
				Expect(k8sClient.Status().Update(ctx, machine)).To(Succeed())
			}

			_, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())

			Expect(k8sClient.Get(ctx, typeNamespacedName, oacp)).To(Succeed())
			Expect(oacp.Status.ReadyReplicas).NotTo(BeNil())
			Expect(*oacp.Status.ReadyReplicas).To(Equal(int32(2)))
		})
	})

	Context("Scale down operations", func() {
		BeforeEach(func() {
			isControlPlane := true
			// Ensures Cluster has Failure Domains for the initial machines
			cluster.Status.FailureDomains = []clusterv1.FailureDomain{
				{Name: "zone-1", ControlPlane: &isControlPlane},
				{Name: "zone-2", ControlPlane: &isControlPlane},
				{Name: "zone-3", ControlPlane: &isControlPlane},
			}
			Expect(k8sClient.Status().Update(ctx, cluster)).To(Succeed())

			// Create initial machines
			oacp.Spec.Replicas = 3
			Expect(k8sClient.Create(ctx, oacp)).To(Succeed())
			// reconcile 3 times to scale up all replicas
			for i := 0; i < 3; i++ {
				_, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
				Expect(err).NotTo(HaveOccurred())
			}
			Expect(k8sClient.Get(ctx, typeNamespacedName, oacp)).To(Succeed())
		})

		It("should remove machines when scaling down", func() {
			// Update replicas to scale down
			oacp.Spec.Replicas = 1
			Expect(k8sClient.Update(ctx, oacp)).To(Succeed())

			// we need to reconcile 3 times: first two loops will downscale a replica, third will do nothing
			for i := 0; i < 3; i++ {
				result, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
				Expect(err).NotTo(HaveOccurred())
				Expect(result).To(Equal(ctrlruntime.Result{}))
			}

			machineList := &clusterv1.MachineList{}
			Expect(k8sClient.List(ctx, machineList, client.InNamespace(namespace))).To(Succeed())
			Expect(machineList.Items).To(HaveLen(1))
		})

		It("should maintain failure domain balance when scaling down", func() {

			// Scale down to 2 replicas
			oacp.Spec.Replicas = 2
			Expect(k8sClient.Update(ctx, oacp)).To(Succeed())

			result, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(Equal(ctrlruntime.Result{}))

			machineList := &clusterv1.MachineList{}
			Expect(k8sClient.List(ctx, machineList, client.InNamespace(namespace))).To(Succeed())
			Expect(machineList.Items).To(HaveLen(2))

			// Verify remaining machines are in different failure domains
			domains := make(map[string]bool)
			for _, machine := range machineList.Items {
				Expect(machine.Spec.FailureDomain).NotTo(BeNil())
				domains[machine.Spec.FailureDomain] = true
			}
			Expect(domains).To(HaveLen(2))
		})
	})

	Context("Machine updates", func() {
		BeforeEach(func() {
			oacp.Spec.Replicas = 3
			Expect(k8sClient.Create(ctx, oacp)).To(Succeed())
			for i := 0; i < 3; i++ {
				_, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
				Expect(err).NotTo(HaveOccurred())
			}
		})

		It("should correctly track updated machines", func() {
			// Modify machine template
			Expect(k8sClient.Get(ctx, typeNamespacedName, oacp)).To(Succeed())
			drainTimeout := int32(10 * 60)
			oacp.Spec.MachineTemplate.Deletion.NodeDrainTimeoutSeconds = &drainTimeout
			Expect(k8sClient.Update(ctx, oacp)).To(Succeed())

			result, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(Equal(ctrlruntime.Result{}))

			// Verify status reflects machines needing updates
			Expect(k8sClient.Get(ctx, typeNamespacedName, oacp)).To(Succeed())
			Expect(oacp.Status.UpToDateReplicas).NotTo(BeNil())
			Expect(*oacp.Status.UpToDateReplicas).To(Equal(int32(0)))
			Expect(oacp.Status.Replicas).NotTo(BeNil())
			Expect(*oacp.Status.Replicas).To(Equal(int32(3)))
		})

		It("should mark machines as updated when matching desired state", func() {

			machineList := &clusterv1.MachineList{}
			Expect(k8sClient.List(ctx, machineList, client.InNamespace(namespace))).To(Succeed())

			// Update all machines to match desired state
			for i := range machineList.Items {
				machine := &machineList.Items[i]
				machine.Spec.Deletion.NodeDrainTimeoutSeconds = oacp.Spec.MachineTemplate.Deletion.NodeDrainTimeoutSeconds
				Expect(k8sClient.Update(ctx, machine)).To(Succeed())
			}

			result, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(Equal(ctrlruntime.Result{}))

			// Verify status shows all machines updated
			Expect(k8sClient.Get(ctx, typeNamespacedName, oacp)).To(Succeed())
			Expect(oacp.Status.UpToDateReplicas).To(Equal(oacp.Status.Replicas))
		})

		It("should handle bootstrap config updates", func() {
			// Modify bootstrap config spec
			Expect(k8sClient.Get(ctx, typeNamespacedName, oacp)).To(Succeed())
			oacp.Spec.OpenshiftAssistedConfigSpec.KernelArguments = []v1beta1.KernelArgument{{
				Operation: "foobar",
				Value:     "barfoo",
			}}
			Expect(k8sClient.Update(ctx, oacp)).To(Succeed())

			result, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(Equal(ctrlruntime.Result{}))

			// Verify machines are marked for update
			Expect(k8sClient.Get(ctx, typeNamespacedName, oacp)).To(Succeed())
			Expect(oacp.Status.UpToDateReplicas).NotTo(BeNil())
			Expect(*oacp.Status.UpToDateReplicas).To(Equal(int32(0)))
		})

		It("should set UpToDate condition on machines when they are up-to-date", func() {
			// After initial creation, machines should be up-to-date
			result, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(Equal(ctrlruntime.Result{}))

			machineList := &clusterv1.MachineList{}
			Expect(k8sClient.List(ctx, machineList, client.InNamespace(namespace))).To(Succeed())
			Expect(machineList.Items).To(HaveLen(3))

			// All machines should have UpToDate condition set to True
			for _, machine := range machineList.Items {
				condition := conditions.Get(&machine, clusterv1.MachineUpToDateCondition)
				Expect(condition).NotTo(BeNil(), "Machine %s should have UpToDate condition", machine.Name)
				Expect(condition.Status).To(Equal(metav1.ConditionTrue), "Machine %s should be up-to-date", machine.Name)
				Expect(condition.Reason).To(Equal(clusterv1.MachineUpToDateReason))
			}
		})

		It("should set UpToDate condition to False on machines when spec changes", func() {
			// Modify machine template to make machines not up-to-date
			Expect(k8sClient.Get(ctx, typeNamespacedName, oacp)).To(Succeed())
			drainTimeout := int32(999)
			oacp.Spec.MachineTemplate.Deletion.NodeDrainTimeoutSeconds = &drainTimeout
			Expect(k8sClient.Update(ctx, oacp)).To(Succeed())

			result, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(Equal(ctrlruntime.Result{}))

			machineList := &clusterv1.MachineList{}
			Expect(k8sClient.List(ctx, machineList, client.InNamespace(namespace))).To(Succeed())
			Expect(machineList.Items).To(HaveLen(3))

			// All machines should have UpToDate condition set to False
			for _, machine := range machineList.Items {
				condition := conditions.Get(&machine, clusterv1.MachineUpToDateCondition)
				Expect(condition).NotTo(BeNil(), "Machine %s should have UpToDate condition", machine.Name)
				Expect(condition.Status).To(Equal(metav1.ConditionFalse), "Machine %s should not be up-to-date", machine.Name)
				Expect(condition.Reason).To(Equal(clusterv1.MachineNotUpToDateReason))
			}
		})
	})

	Context("Label propagation", func() {
		BeforeEach(func() {
			oacp.Spec.Replicas = 1
			// Add custom labels to the OpenshiftAssistedControlPlane
			oacp.Labels = map[string]string{
				"custom-label":       "custom-value",
				"discovery-ignition": "enabled",
				"test-label":         "test-value",
			}
			Expect(k8sClient.Create(ctx, oacp)).To(Succeed())
		})

		It("should copy labels from OpenshiftAssistedControlPlane to OpenshiftAssistedConfig", func() {
			// Reconcile to create machines and bootstrap configs
			result, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(Equal(ctrlruntime.Result{}))

			// Get the created bootstrap configs
			bootstrapConfigList := &bootstrapv1alpha2.OpenshiftAssistedConfigList{}
			Expect(k8sClient.List(ctx, bootstrapConfigList, client.InNamespace(namespace))).To(Succeed())
			Expect(bootstrapConfigList.Items).To(HaveLen(1))

			bootstrapConfig := &bootstrapConfigList.Items[0]

			// Verify that custom labels from oacp are present in the bootstrap config
			Expect(bootstrapConfig.Labels).To(HaveKeyWithValue("custom-label", "custom-value"))
			Expect(bootstrapConfig.Labels).To(HaveKeyWithValue("discovery-ignition", "enabled"))
			Expect(bootstrapConfig.Labels).To(HaveKeyWithValue("test-label", "test-value"))

			// Verify that standard control plane labels are also present
			Expect(bootstrapConfig.Labels).To(HaveKeyWithValue(clusterv1.ClusterNameLabel, clusterName))
			Expect(bootstrapConfig.Labels).To(HaveKey(clusterv1.MachineControlPlaneLabel))
			Expect(bootstrapConfig.Labels).To(HaveKey(clusterv1.MachineControlPlaneNameLabel))
		})

		It("should not override standard control plane labels with custom labels", func() {
			// Update oacp with labels that would conflict with standard labels
			Expect(k8sClient.Get(ctx, typeNamespacedName, oacp)).To(Succeed())
			oacp.Labels[clusterv1.ClusterNameLabel] = "wrong-cluster-name"
			Expect(k8sClient.Update(ctx, oacp)).To(Succeed())

			// Reconcile to create machines and bootstrap configs
			result, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(Equal(ctrlruntime.Result{}))

			// Get the created bootstrap configs
			bootstrapConfigList := &bootstrapv1alpha2.OpenshiftAssistedConfigList{}
			Expect(k8sClient.List(ctx, bootstrapConfigList, client.InNamespace(namespace))).To(Succeed())
			Expect(bootstrapConfigList.Items).To(HaveLen(1))

			bootstrapConfig := &bootstrapConfigList.Items[0]

			// Verify that the standard cluster name label is NOT overridden by the custom label
			Expect(bootstrapConfig.Labels).To(HaveKeyWithValue(clusterv1.ClusterNameLabel, clusterName))
			Expect(bootstrapConfig.Labels).NotTo(HaveKeyWithValue(clusterv1.ClusterNameLabel, "wrong-cluster-name"))
		})
	})

	Context("Annotation propagation for discovery ignition", func() {
		BeforeEach(func() {
			oacp.Spec.Replicas = 1
		})

		It("should propagate discovery-ignition-override annotation from OpenshiftAssistedControlPlane to OpenshiftAssistedConfig", func() {
			// Add discovery-ignition-override annotation to the OpenshiftAssistedControlPlane
			discoveryIgnitionOverride := `{"ignition":{"version":"3.2.0"},"storage":{"files":[{"path":"/etc/test","contents":{"source":"data:,test"}}]}}`
			oacp.Annotations = map[string]string{
				bootstrapv1alpha2.DiscoveryIgnitionOverrideAnnotation: discoveryIgnitionOverride,
				"custom-annotation": "custom-value",
			}
			Expect(k8sClient.Create(ctx, oacp)).To(Succeed())

			// Reconcile to create machines and bootstrap configs
			result, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(Equal(ctrlruntime.Result{}))

			// Get the created bootstrap configs
			bootstrapConfigList := &bootstrapv1alpha2.OpenshiftAssistedConfigList{}
			Expect(k8sClient.List(ctx, bootstrapConfigList, client.InNamespace(namespace))).To(Succeed())
			Expect(bootstrapConfigList.Items).To(HaveLen(1))

			bootstrapConfig := &bootstrapConfigList.Items[0]

			// Verify that annotations from oacp are present in the bootstrap config
			Expect(bootstrapConfig.Annotations).To(HaveKeyWithValue(bootstrapv1alpha2.DiscoveryIgnitionOverrideAnnotation, discoveryIgnitionOverride))
			Expect(bootstrapConfig.Annotations).To(HaveKeyWithValue("custom-annotation", "custom-value"))
		})
	})
})

var _ = Describe("Pre-terminate hook and etcd cleanup", func() {
	const (
		openshiftAssistedControlPlaneName = "test-resource"
		clusterName                       = "test-cluster"
		namespace                         = "test"
	)

	var (
		ctx                           context.Context
		typeNamespacedName            types.NamespacedName
		cluster                       *clusterv1.Cluster
		controllerReconciler          *controller.OpenshiftAssistedControlPlaneReconciler
		k8sClient                     client.Client
		ctrl                          *gomock.Controller
		mockKubernetesVersionDetector *version.MockKubernetesVersionDetector
		mockUpgradeFactory            *upgrade.MockClusterUpgradeFactory
		mockUpgrader                  *upgrade.MockClusterUpgrade
		mockClientGenerator           *workloadclient.MockClientGenerator
		oacp                          *controlplanev1alpha3.OpenshiftAssistedControlPlane
	)

	BeforeEach(func() {
		ctx = context.Background()
		ctrl = gomock.NewController(GinkgoT())
		k8sClient = fakeclient.NewClientBuilder().
			WithScheme(testScheme).
			WithStatusSubresource(&clusterv1.Cluster{}, &controlplanev1alpha3.OpenshiftAssistedControlPlane{}, &clusterv1.Machine{}).
			Build()

		mockKubernetesVersionDetector = version.NewMockKubernetesVersionDetector(ctrl)
		mockKubernetesVersionDetector.EXPECT().GetKubernetesVersion(gomock.Any(), gomock.Any()).Return(&testK8sVersion, nil).AnyTimes()

		mockUpgrader = upgrade.NewMockClusterUpgrade(ctrl)
		mockUpgrader.EXPECT().IsUpgradeInProgress(gomock.Any()).Return(false, nil).AnyTimes()
		mockUpgrader.EXPECT().GetCurrentVersion(gomock.Any()).Return("4.18.0", nil).AnyTimes()
		mockUpgrader.EXPECT().IsDesiredVersionUpdated(gomock.Any(), gomock.Any()).Return(true, nil).AnyTimes()
		mockUpgrader.EXPECT().GetUpgradeStatus(gomock.Any()).Return("", nil).AnyTimes()

		mockUpgradeFactory = upgrade.NewMockClusterUpgradeFactory(ctrl)
		mockUpgradeFactory.EXPECT().NewUpgrader(gomock.Any()).Return(mockUpgrader, nil).AnyTimes()

		mockClientGenerator = workloadclient.NewMockClientGenerator(ctrl)

		Expect(k8sClient.Create(ctx, getMetal3MachineTemplateCRD())).To(Succeed())
		machineTemplate := getMachineTemplate("infratemplate", namespace)
		Expect(k8sClient.Create(ctx, &machineTemplate)).To(Succeed())

		ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace}}
		Expect(k8sClient.Create(ctx, ns)).To(Succeed())

		typeNamespacedName = types.NamespacedName{
			Name:      openshiftAssistedControlPlaneName,
			Namespace: namespace,
		}

		controllerReconciler = &controller.OpenshiftAssistedControlPlaneReconciler{
			Client:                  k8sClient,
			Scheme:                  k8sClient.Scheme(),
			K8sVersionDetector:      mockKubernetesVersionDetector,
			UpgradeFactory:          mockUpgradeFactory,
			WorkloadClientGenerator: mockClientGenerator,
		}

		cluster = testutils.NewCluster(clusterName, namespace)
		Expect(k8sClient.Create(ctx, cluster)).To(Succeed())

		kubeconfigSecret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      clusterName + "-kubeconfig",
				Namespace: namespace,
			},
			Data: map[string][]byte{"value": []byte("fake-kubeconfig")},
		}
		Expect(k8sClient.Create(ctx, kubeconfigSecret)).To(Succeed())

		oacp = testutils.NewOpenshiftAssistedControlPlane(namespace, openshiftAssistedControlPlaneName)
		oacp.SetOwnerReferences([]metav1.OwnerReference{
			*metav1.NewControllerRef(cluster, clusterv1.GroupVersion.WithKind(clusterv1.ClusterKind)),
		})
		oacp.Spec.MachineTemplate.InfrastructureRef = clusterv1.ContractVersionedObjectReference{
			Kind:     "Metal3MachineTemplate",
			Name:     "infratemplate",
			APIGroup: "infrastructure.cluster.x-k8s.io",
		}
		conditions.Set(oacp, metav1.Condition{
			Type:   string(controlplanev1alpha3.KubeconfigAvailableCondition),
			Status: metav1.ConditionTrue,
			Reason: string(controlplanev1alpha3.KubeconfigAvailableCondition),
		})
	})

	AfterEach(func() {
		ctrl.Finish()
	})

	Context("pre-terminate hook annotation on machines", func() {
		It("should set pre-terminate hook annotation on new machines during scale up", func() {
			oacp.Spec.Replicas = 1
			Expect(k8sClient.Create(ctx, oacp)).To(Succeed())

			_, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())

			machineList := &clusterv1.MachineList{}
			Expect(k8sClient.List(ctx, machineList, client.InNamespace(namespace))).To(Succeed())
			Expect(machineList.Items).To(HaveLen(1))
			Expect(machineList.Items[0].Annotations).To(HaveKey(clusterv1.PreTerminateDeleteHookAnnotationPrefix + "/oacp-etcd-cleanup"))
		})
	})

	Context("reconcilePreTerminateHook removes etcd member", func() {
		It("should call RemoveEtcdMember and clear the hook annotation for a deleting machine", func() {
			oacp.Spec.Replicas = 3
			Expect(k8sClient.Create(ctx, oacp)).To(Succeed())

			for i := 0; i < 3; i++ {
				_, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
				Expect(err).NotTo(HaveOccurred())
			}

			machineList := &clusterv1.MachineList{}
			Expect(k8sClient.List(ctx, machineList, client.InNamespace(namespace))).To(Succeed())
			Expect(machineList.Items).To(HaveLen(3))

			machineToDelete := &machineList.Items[0]
			machineToDelete.Status.NodeRef = clusterv1.MachineNodeReference{Name: "node-0"}
			Expect(k8sClient.Status().Update(ctx, machineToDelete)).To(Succeed())
			replacementMachine := &machineList.Items[1]
			replacementMachine.Status.NodeRef = clusterv1.MachineNodeReference{Name: "node-1"}
			Expect(k8sClient.Status().Update(ctx, replacementMachine)).To(Succeed())

			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: machineToDelete.Name, Namespace: namespace}, machineToDelete)).To(Succeed())
			machineToDelete.Finalizers = append(machineToDelete.Finalizers, "test-finalizer")
			Expect(k8sClient.Update(ctx, machineToDelete)).To(Succeed())

			Expect(k8sClient.Delete(ctx, machineToDelete)).To(Succeed())

			gomock.InOrder(
				mockClientGenerator.EXPECT().ProtectEtcdLeadership(gomock.Any(), gomock.Any(), "node-0", "node-1").Return(nil).Times(1),
				mockClientGenerator.EXPECT().RemoveEtcdMember(gomock.Any(), gomock.Any(), "node-0").Return(nil).Times(1),
			)

			result, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(10 * time.Second))

			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: machineToDelete.Name, Namespace: namespace}, machineToDelete)).To(Succeed())
			Expect(machineToDelete.Annotations).NotTo(HaveKey(clusterv1.PreTerminateDeleteHookAnnotationPrefix + "/oacp-etcd-cleanup"))
		})
	})

	Context("reconcilePreTerminateHook skips hook-cleared machines", func() {
		It("should proceed to reconcileReplicas when deleting machine has no hook annotation", func() {
			oacp.Spec.Replicas = 3
			Expect(k8sClient.Create(ctx, oacp)).To(Succeed())

			for i := 0; i < 3; i++ {
				_, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
				Expect(err).NotTo(HaveOccurred())
			}

			machineList := &clusterv1.MachineList{}
			Expect(k8sClient.List(ctx, machineList, client.InNamespace(namespace))).To(Succeed())

			machineToDelete := &machineList.Items[0]
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: machineToDelete.Name, Namespace: namespace}, machineToDelete)).To(Succeed())
			machineToDelete.Finalizers = append(machineToDelete.Finalizers, "test-finalizer")
			delete(machineToDelete.Annotations, clusterv1.PreTerminateDeleteHookAnnotationPrefix+"/oacp-etcd-cleanup")
			Expect(k8sClient.Update(ctx, machineToDelete)).To(Succeed())

			Expect(k8sClient.Delete(ctx, machineToDelete)).To(Succeed())

			_, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())

			// reconcileReplicas runs and creates a replacement (active=2, desired=3)
			Expect(k8sClient.List(ctx, machineList, client.InNamespace(namespace))).To(Succeed())
			Expect(machineList.Items).To(HaveLen(4))
		})
	})

	Context("reconcilePreTerminateHook error handling", func() {
		It("should retain the hook and block deletion when leadership forwarding fails", func() {
			oacp.Spec.Replicas = 3
			Expect(k8sClient.Create(ctx, oacp)).To(Succeed())

			for i := 0; i < 3; i++ {
				_, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
				Expect(err).NotTo(HaveOccurred())
			}

			machineList := &clusterv1.MachineList{}
			Expect(k8sClient.List(ctx, machineList, client.InNamespace(namespace))).To(Succeed())
			Expect(machineList.Items).To(HaveLen(3))

			machineToDelete := &machineList.Items[0]
			machineToDelete.Status.NodeRef = clusterv1.MachineNodeReference{Name: "node-0"}
			Expect(k8sClient.Status().Update(ctx, machineToDelete)).To(Succeed())
			replacementMachine := &machineList.Items[1]
			replacementMachine.Status.NodeRef = clusterv1.MachineNodeReference{Name: "node-1"}
			Expect(k8sClient.Status().Update(ctx, replacementMachine)).To(Succeed())

			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: machineToDelete.Name, Namespace: namespace}, machineToDelete)).To(Succeed())
			machineToDelete.Finalizers = append(machineToDelete.Finalizers, "test-finalizer")
			Expect(k8sClient.Update(ctx, machineToDelete)).To(Succeed())
			Expect(k8sClient.Delete(ctx, machineToDelete)).To(Succeed())

			mockClientGenerator.EXPECT().ProtectEtcdLeadership(gomock.Any(), gomock.Any(), "node-0", "node-1").Return(fmt.Errorf("transfer failed")).Times(1)

			result, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).To(MatchError(ContainSubstring("failed to ensure a safe etcd leadership state before member removal")))
			Expect(result).To(Equal(ctrlruntime.Result{}))
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: machineToDelete.Name, Namespace: namespace}, machineToDelete)).To(Succeed())
			Expect(machineToDelete.Annotations).To(HaveKey(clusterv1.PreTerminateDeleteHookAnnotationPrefix + "/oacp-etcd-cleanup"))
		})

		It("should retain the hook and block deletion when RemoveEtcdMember fails", func() {
			oacp.Spec.Replicas = 3
			Expect(k8sClient.Create(ctx, oacp)).To(Succeed())

			for i := 0; i < 3; i++ {
				_, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
				Expect(err).NotTo(HaveOccurred())
			}

			machineList := &clusterv1.MachineList{}
			Expect(k8sClient.List(ctx, machineList, client.InNamespace(namespace))).To(Succeed())
			Expect(machineList.Items).To(HaveLen(3))

			machineToDelete := &machineList.Items[0]
			machineToDelete.Status.NodeRef = clusterv1.MachineNodeReference{Name: "node-0"}
			Expect(k8sClient.Status().Update(ctx, machineToDelete)).To(Succeed())
			replacementMachine := &machineList.Items[1]
			replacementMachine.Status.NodeRef = clusterv1.MachineNodeReference{Name: "node-1"}
			Expect(k8sClient.Status().Update(ctx, replacementMachine)).To(Succeed())

			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: machineToDelete.Name, Namespace: namespace}, machineToDelete)).To(Succeed())
			machineToDelete.Finalizers = append(machineToDelete.Finalizers, "test-finalizer")
			Expect(k8sClient.Update(ctx, machineToDelete)).To(Succeed())

			Expect(k8sClient.Delete(ctx, machineToDelete)).To(Succeed())

			gomock.InOrder(
				mockClientGenerator.EXPECT().ProtectEtcdLeadership(gomock.Any(), gomock.Any(), "node-0", "node-1").Return(nil).Times(1),
				mockClientGenerator.EXPECT().RemoveEtcdMember(gomock.Any(), gomock.Any(), "node-0").Return(fmt.Errorf("connection refused")).Times(1),
			)

			result, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).To(MatchError(ContainSubstring("failed to remove etcd member for node node-0")))
			Expect(result).To(Equal(ctrlruntime.Result{}))

			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: machineToDelete.Name, Namespace: namespace}, machineToDelete)).To(Succeed())
			Expect(machineToDelete.Annotations).To(HaveKey(clusterv1.PreTerminateDeleteHookAnnotationPrefix + "/oacp-etcd-cleanup"))

			gomock.InOrder(
				mockClientGenerator.EXPECT().ProtectEtcdLeadership(gomock.Any(), gomock.Any(), "node-0", "node-1").Return(nil).Times(1),
				mockClientGenerator.EXPECT().RemoveEtcdMember(gomock.Any(), gomock.Any(), "node-0").Return(nil).Times(1),
			)

			result, err = controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(10 * time.Second))

			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: machineToDelete.Name, Namespace: namespace}, machineToDelete)).To(Succeed())
			Expect(machineToDelete.Annotations).NotTo(HaveKey(clusterv1.PreTerminateDeleteHookAnnotationPrefix + "/oacp-etcd-cleanup"))
		})
	})

	Context("reconcilePreTerminateHook one-at-a-time processing", func() {
		It("should process only one deleting machine per reconcile", func() {
			oacp.Spec.Replicas = 3
			Expect(k8sClient.Create(ctx, oacp)).To(Succeed())

			for i := 0; i < 3; i++ {
				_, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
				Expect(err).NotTo(HaveOccurred())
			}

			machineList := &clusterv1.MachineList{}
			Expect(k8sClient.List(ctx, machineList, client.InNamespace(namespace))).To(Succeed())
			Expect(machineList.Items).To(HaveLen(3))

			for i := 0; i < 2; i++ {
				machine := &machineList.Items[i]
				machine.Status.NodeRef = clusterv1.MachineNodeReference{Name: fmt.Sprintf("node-%d", i)}
				Expect(k8sClient.Status().Update(ctx, machine)).To(Succeed())

				Expect(k8sClient.Get(ctx, types.NamespacedName{Name: machine.Name, Namespace: namespace}, machine)).To(Succeed())
				machine.Finalizers = append(machine.Finalizers, "test-finalizer")
				Expect(k8sClient.Update(ctx, machine)).To(Succeed())

				Expect(k8sClient.Delete(ctx, machine)).To(Succeed())
			}

			mockClientGenerator.EXPECT().RemoveEtcdMember(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil).Times(1)

			result, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(10 * time.Second))
		})
	})

	Context("reconcilePreTerminateHook no NodeRef", func() {
		It("should clear the hook when infrastructure is not provisioned", func() {
			oacp.Spec.Replicas = 1
			Expect(k8sClient.Create(ctx, oacp)).To(Succeed())

			_, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())

			machineList := &clusterv1.MachineList{}
			Expect(k8sClient.List(ctx, machineList, client.InNamespace(namespace))).To(Succeed())
			Expect(machineList.Items).To(HaveLen(1))

			machineToDelete := &machineList.Items[0]
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: machineToDelete.Name, Namespace: namespace}, machineToDelete)).To(Succeed())
			machineToDelete.Finalizers = append(machineToDelete.Finalizers, "test-finalizer")
			Expect(k8sClient.Update(ctx, machineToDelete)).To(Succeed())

			Expect(k8sClient.Delete(ctx, machineToDelete)).To(Succeed())

			result, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(10 * time.Second))

			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: machineToDelete.Name, Namespace: namespace}, machineToDelete)).To(Succeed())
			_, hasHook := machineToDelete.Annotations[clusterv1.PreTerminateDeleteHookAnnotationPrefix+"/oacp-etcd-cleanup"]
			Expect(hasHook).To(BeFalse(), "pre-terminate hook should be cleared for machine without NodeRef and no infrastructure")
		})

		It("should clear hook and rely on etcd member reconciliation when infrastructure is provisioned but NodeRef is not set", func() {
			oacp.Spec.Replicas = 1
			Expect(k8sClient.Create(ctx, oacp)).To(Succeed())

			_, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())

			machineList := &clusterv1.MachineList{}
			Expect(k8sClient.List(ctx, machineList, client.InNamespace(namespace))).To(Succeed())
			Expect(machineList.Items).To(HaveLen(1))

			machineToDelete := &machineList.Items[0]
			infraProvisioned := true
			machineToDelete.Status.Initialization.InfrastructureProvisioned = &infraProvisioned
			Expect(k8sClient.Status().Update(ctx, machineToDelete)).To(Succeed())

			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: machineToDelete.Name, Namespace: namespace}, machineToDelete)).To(Succeed())
			machineToDelete.Finalizers = append(machineToDelete.Finalizers, "test-finalizer")
			Expect(k8sClient.Update(ctx, machineToDelete)).To(Succeed())

			Expect(k8sClient.Delete(ctx, machineToDelete)).To(Succeed())

			result, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(10 * time.Second))

			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: machineToDelete.Name, Namespace: namespace}, machineToDelete)).To(Succeed())
			_, hasHook := machineToDelete.Annotations[clusterv1.PreTerminateDeleteHookAnnotationPrefix+"/oacp-etcd-cleanup"]
			Expect(hasHook).To(BeFalse(), "pre-terminate hook should be cleared for machine without NodeRef, relying on etcd member reconciliation")
		})
	})

	Context("ensurePreTerminateHooks adds annotation to existing machines", func() {
		It("should add the pre-terminate hook annotation to machines missing it", func() {
			oacp.Spec.Replicas = 3
			Expect(k8sClient.Create(ctx, oacp)).To(Succeed())

			for i := 0; i < 3; i++ {
				_, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
				Expect(err).NotTo(HaveOccurred())
			}

			machineList := &clusterv1.MachineList{}
			Expect(k8sClient.List(ctx, machineList, client.InNamespace(namespace))).To(Succeed())
			Expect(machineList.Items).To(HaveLen(3))

			for i := range machineList.Items {
				machine := &machineList.Items[i]
				Expect(k8sClient.Get(ctx, types.NamespacedName{Name: machine.Name, Namespace: namespace}, machine)).To(Succeed())
				delete(machine.Annotations, clusterv1.PreTerminateDeleteHookAnnotationPrefix+"/oacp-etcd-cleanup")
				Expect(k8sClient.Update(ctx, machine)).To(Succeed())
			}

			_, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())

			Expect(k8sClient.List(ctx, machineList, client.InNamespace(namespace))).To(Succeed())
			for _, machine := range machineList.Items {
				Expect(machine.Annotations).To(HaveKey(clusterv1.PreTerminateDeleteHookAnnotationPrefix + "/oacp-etcd-cleanup"))
			}
		})
	})

	Context("handleDeletion waits for owned machines", func() {
		It("should clear hooks, delete machines, and retain the finalizer until machines are gone", func() {
			oacp.Spec.Replicas = 3
			Expect(k8sClient.Create(ctx, oacp)).To(Succeed())

			for i := 0; i < 3; i++ {
				_, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
				Expect(err).NotTo(HaveOccurred())
			}

			machineList := &clusterv1.MachineList{}
			Expect(k8sClient.List(ctx, machineList, client.InNamespace(namespace))).To(Succeed())
			Expect(machineList.Items).To(HaveLen(3))

			for _, machine := range machineList.Items {
				Expect(machine.Annotations).To(HaveKey(clusterv1.PreTerminateDeleteHookAnnotationPrefix + "/oacp-etcd-cleanup"))
			}

			for i := range machineList.Items {
				machineList.Items[i].Finalizers = []string{clusterv1.MachineFinalizer}
				Expect(k8sClient.Update(ctx, &machineList.Items[i])).To(Succeed())
			}

			Expect(k8sClient.Get(ctx, typeNamespacedName, oacp)).To(Succeed())
			Expect(k8sClient.Delete(ctx, oacp)).To(Succeed())

			_, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())

			Expect(k8sClient.List(ctx, machineList, client.InNamespace(namespace))).To(Succeed())
			for _, machine := range machineList.Items {
				Expect(machine.Annotations).NotTo(HaveKey(clusterv1.PreTerminateDeleteHookAnnotationPrefix + "/oacp-etcd-cleanup"))
				Expect(machine.DeletionTimestamp).NotTo(BeNil())
			}

			Expect(k8sClient.Get(ctx, typeNamespacedName, oacp)).To(Succeed())
			Expect(oacp.Finalizers).To(ContainElement("openshiftassistedcontrolplane.controlplane.cluster.x-k8s.io/deprovision"))

			for i := range machineList.Items {
				machineList.Items[i].Finalizers = nil
				Expect(k8sClient.Update(ctx, &machineList.Items[i])).To(Succeed())
			}

			_, err = controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())

			Expect(k8sClient.List(ctx, machineList, client.InNamespace(namespace))).To(Succeed())
			Expect(machineList.Items).To(BeEmpty())
			err = k8sClient.Get(ctx, typeNamespacedName, oacp)
			Expect(errors.IsNotFound(err)).To(BeTrue())
		})
	})

	Context("reconcileEtcdMembers orphan pruning", func() {
		It("should remove an orphaned etcd member when no provisioning machines exist", func() {
			oacp.Spec.Replicas = 3
			Expect(k8sClient.Create(ctx, oacp)).To(Succeed())

			for i := 0; i < 3; i++ {
				_, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
				Expect(err).NotTo(HaveOccurred())
			}

			machineList := &clusterv1.MachineList{}
			Expect(k8sClient.List(ctx, machineList, client.InNamespace(namespace))).To(Succeed())
			Expect(machineList.Items).To(HaveLen(3))

			for i := range machineList.Items {
				machine := &machineList.Items[i]
				machine.Status.NodeRef = clusterv1.MachineNodeReference{Name: fmt.Sprintf("node-%d", i)}
				Expect(k8sClient.Status().Update(ctx, machine)).To(Succeed())
			}

			mockClientGenerator.EXPECT().ListEtcdMembers(gomock.Any(), gomock.Any()).Return([]workloadclient.EtcdMember{
				{ID: 1, Name: "node-0"},
				{ID: 2, Name: "node-1"},
				{ID: 3, Name: "node-2"},
				{ID: 99, Name: "orphaned-node"},
			}, nil).Times(1)
			mockClientGenerator.EXPECT().RemoveEtcdMemberByID(gomock.Any(), gomock.Any(), uint64(99)).Return(nil).Times(1)

			result, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(1 * time.Second))
		})

		It("should not remove orphaned members when provisioning machines exist", func() {
			oacp.Spec.Replicas = 3
			Expect(k8sClient.Create(ctx, oacp)).To(Succeed())

			for i := 0; i < 3; i++ {
				_, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
				Expect(err).NotTo(HaveOccurred())
			}

			machineList := &clusterv1.MachineList{}
			Expect(k8sClient.List(ctx, machineList, client.InNamespace(namespace))).To(Succeed())
			Expect(machineList.Items).To(HaveLen(3))

			for i := 0; i < 2; i++ {
				machine := &machineList.Items[i]
				machine.Status.NodeRef = clusterv1.MachineNodeReference{Name: fmt.Sprintf("node-%d", i)}
				Expect(k8sClient.Status().Update(ctx, machine)).To(Succeed())
			}

			mockClientGenerator.EXPECT().ListEtcdMembers(gomock.Any(), gomock.Any()).Return([]workloadclient.EtcdMember{
				{ID: 1, Name: "node-0"},
				{ID: 2, Name: "node-1"},
				{ID: 3, Name: "new-member"},
			}, nil).Times(1)

			result, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(Equal(ctrlruntime.Result{}))

			Expect(k8sClient.Get(ctx, typeNamespacedName, oacp)).To(Succeed())
			condition := conditions.Get(oacp, string(controlplanev1alpha3.EtcdClusterHealthyCondition))
			Expect(condition).NotTo(BeNil())
			Expect(condition.Status).To(Equal(metav1.ConditionFalse))
			Expect(condition.Reason).To(Equal(controlplanev1alpha3.EtcdOrphanMembersDetectedReason))
		})

		It("should set EtcdClusterHealthy to true when no orphans exist", func() {
			oacp.Spec.Replicas = 3
			Expect(k8sClient.Create(ctx, oacp)).To(Succeed())

			for i := 0; i < 3; i++ {
				_, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
				Expect(err).NotTo(HaveOccurred())
			}

			machineList := &clusterv1.MachineList{}
			Expect(k8sClient.List(ctx, machineList, client.InNamespace(namespace))).To(Succeed())
			Expect(machineList.Items).To(HaveLen(3))

			for i := range machineList.Items {
				machine := &machineList.Items[i]
				machine.Status.NodeRef = clusterv1.MachineNodeReference{Name: fmt.Sprintf("node-%d", i)}
				Expect(k8sClient.Status().Update(ctx, machine)).To(Succeed())
			}

			mockClientGenerator.EXPECT().ListEtcdMembers(gomock.Any(), gomock.Any()).Return([]workloadclient.EtcdMember{
				{ID: 1, Name: "node-0"},
				{ID: 2, Name: "node-1"},
				{ID: 3, Name: "node-2"},
			}, nil).Times(1)

			result, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(Equal(ctrlruntime.Result{}))

			Expect(k8sClient.Get(ctx, typeNamespacedName, oacp)).To(Succeed())
			condition := conditions.Get(oacp, string(controlplanev1alpha3.EtcdClusterHealthyCondition))
			Expect(condition).NotTo(BeNil())
			Expect(condition.Status).To(Equal(metav1.ConditionTrue))
		})

		It("should treat etcd members with empty name as unexpected", func() {
			oacp.Spec.Replicas = 2
			Expect(k8sClient.Create(ctx, oacp)).To(Succeed())

			for i := 0; i < 2; i++ {
				_, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
				Expect(err).NotTo(HaveOccurred())
			}

			machineList := &clusterv1.MachineList{}
			Expect(k8sClient.List(ctx, machineList, client.InNamespace(namespace))).To(Succeed())
			Expect(machineList.Items).To(HaveLen(2))

			for i := range machineList.Items {
				machine := &machineList.Items[i]
				machine.Status.NodeRef = clusterv1.MachineNodeReference{Name: fmt.Sprintf("node-%d", i)}
				Expect(k8sClient.Status().Update(ctx, machine)).To(Succeed())
			}

			mockClientGenerator.EXPECT().ListEtcdMembers(gomock.Any(), gomock.Any()).Return([]workloadclient.EtcdMember{
				{ID: 1, Name: "node-0"},
				{ID: 2, Name: "node-1"},
				{ID: 3, Name: ""},
			}, nil).Times(1)
			mockClientGenerator.EXPECT().RemoveEtcdMemberByID(gomock.Any(), gomock.Any(), uint64(3)).Return(nil).Times(1)

			result, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(1 * time.Second))
		})
	})
})

func getMachineTemplate(name string, namespace string) metal3v1beta1.Metal3MachineTemplate {
	return metal3v1beta1.Metal3MachineTemplate{
		TypeMeta: metav1.TypeMeta{
			Kind:       "Metal3MachineTemplate",
			APIVersion: "infrastructure.cluster.x-k8s.io/v1beta1",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
		},
		Spec: metal3v1beta1.Metal3MachineTemplateSpec{},
	}
}

func getMetal3MachineTemplateCRD() *apiextensionsv1.CustomResourceDefinition {
	return &apiextensionsv1.CustomResourceDefinition{
		ObjectMeta: metav1.ObjectMeta{
			Name: "metal3machinetemplates.infrastructure.cluster.x-k8s.io",
			Labels: map[string]string{
				"cluster.x-k8s.io/v1beta1": "v1beta1",
			},
		},
		Spec: apiextensionsv1.CustomResourceDefinitionSpec{
			Group: "infrastructure.cluster.x-k8s.io",
			Names: apiextensionsv1.CustomResourceDefinitionNames{
				Kind:   "Metal3MachineTemplate",
				Plural: "metal3machinetemplates",
			},
			Scope: apiextensionsv1.NamespaceScoped,
			Versions: []apiextensionsv1.CustomResourceDefinitionVersion{
				{Name: "v1beta1", Served: true, Storage: true},
			},
		},
	}
}

func checkReadyConditions(expectedReadyConditions []clusterv1.ConditionType, openshiftAssistedControlPlane *controlplanev1alpha3.OpenshiftAssistedControlPlane) {
	for _, conditionType := range expectedReadyConditions {
		By(fmt.Sprintf("checking condition %s ready", conditionType))
		condition := conditions.Get(openshiftAssistedControlPlane,
			string(conditionType),
		)
		Expect(condition).NotTo(BeNil())
		Expect(condition.Status).To(Equal(metav1.ConditionTrue))
	}
}
