package kubevirt_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	controlplanev1alpha3 "github.com/openshift-assisted/cluster-api-provider-openshift-assisted/controlplane/api/v1alpha3"
	"github.com/openshift-assisted/cluster-api-provider-openshift-assisted/controlplane/internal/kubevirt"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

const (
	testNamespace = "test-ns"

	releaseImage = "registry.example.com/ocp/release@sha256:1111111111111111111111111111111111111111111111111111111111111111"
	otherRelease = "registry.example.com/ocp/other-release@sha256:3333333333333333333333333333333333333333333333333333333333333333"
	machineImage = "registry.example.com/ocp/machine-os-images@sha256:2222222222222222222222222222222222222222222222222222222222222222"

	releaseID      = "sha256-1111111111111111111111111111111111111111111111111111111111111111"
	otherReleaseID = "sha256-3333333333333333333333333333333333333333333333333333333333333333"
	artifactID     = "sha256-2222222222222222222222222222222222222222222222222222222222222222"

	controlPlaneMachineTemplateName = "test-cluster"
	ownerClusterName                = "test-cluster-owner"
	workerMachineTemplateName       = "test-cluster-compute"
	otherMachineTemplateName        = "other-cluster-compute"
)

var (
	otherArtifactConfigMapName = "capoa-rhcos-url-" + testBoundedResourceKey(otherReleaseID)
	artifactConfigMapName      = "capoa-rhcos-url-" + testBoundedResourceKey(releaseID)
	artifactResolveJobName     = "rhcos-url-resolve-" + testBoundedResourceKey(releaseID)
	goldenPVCName              = kubevirt.GoldenPVCName("4.22.20", artifactID)
	artifactImportJobName      = "rhcos-import-4-22-" + testShortResourceKey()
)

func testBoundedResourceKey(identity string) string {
	digest := sha256.Sum256([]byte(identity))
	return hex.EncodeToString(digest[:])[:32]
}

func testShortResourceKey() string {
	digest := sha256.Sum256([]byte(artifactID))
	return hex.EncodeToString(digest[:])[:5]
}

func testReplacementMachineTemplateName(templateName, pvcName string) string {
	digest := sha256.Sum256([]byte(templateName + "\x00" + pvcName))
	return templateName + "-" + hex.EncodeToString(digest[:])[:5]
}

var _ = Describe("RHCOS Golden PVC", func() {
	var (
		ctx         context.Context
		scheme      *runtime.Scheme
		oacp        *controlplanev1alpha3.OpenshiftAssistedControlPlane
		fakeClient  client.Client
		infraClient client.Client
	)

	BeforeEach(func() {
		ctx = context.Background()
		previousImage, imageWasSet := os.LookupEnv(kubevirt.RelatedImageCDIImporterEnvVar)
		DeferCleanup(func() {
			if imageWasSet {
				Expect(os.Setenv(kubevirt.RelatedImageCDIImporterEnvVar, previousImage)).To(Succeed())
				return
			}
			Expect(os.Unsetenv(kubevirt.RelatedImageCDIImporterEnvVar)).To(Succeed())
		})
		Expect(os.Unsetenv(kubevirt.RelatedImageCDIImporterEnvVar)).To(Succeed())

		scheme = runtime.NewScheme()
		utilruntime.Must(corev1.AddToScheme(scheme))
		utilruntime.Must(batchv1.AddToScheme(scheme))
		utilruntime.Must(appsv1.AddToScheme(scheme))
		utilruntime.Must(controlplanev1alpha3.AddToScheme(scheme))
		utilruntime.Must(clusterv1.AddToScheme(scheme))

		oacp = newOACP()
	})

	Describe("GoldenPVCName", func() {
		It("uses a bounded OCP major.minor and RHCOS artifact identity", func() {
			name := kubevirt.GoldenPVCName("4.22.20", artifactID)
			Expect(name).To(HavePrefix("rhcos-golden-4-22-"))
			Expect(name).To(HaveLen(23))
			Expect(name).To(Equal("rhcos-golden-4-22-" + testShortResourceKey()))
			Expect(kubevirt.GoldenPVCName("4.22", artifactID)).To(Equal(name))
		})

		It("reuses a PVC only when the RHCOS artifact identity matches", func() {
			Expect(kubevirt.GoldenPVCName("4.22.20", artifactID)).To(Equal(kubevirt.GoldenPVCName("4.22.27", artifactID)))
			Expect(kubevirt.GoldenPVCName("4.22.20", artifactID)).NotTo(Equal(kubevirt.GoldenPVCName("4.22.20", "sha256-9999999999999999")))
		})

		It("does not treat a ready PVC as current until its target matches the requested artifact", func() {
			currentOACP := newOACP()
			currentOACP.Annotations = map[string]string{
				kubevirt.RHCOSGoldenPVCTargetNameAnnotation:       goldenPVCName,
				kubevirt.RHCOSGoldenPVCTargetNamespaceAnnotation:  testNamespace,
				kubevirt.RHCOSGoldenPVCTargetArtifactIDAnnotation: artifactID,
				kubevirt.RHCOSGoldenPVCTargetReleaseIDAnnotation:  releaseID,
				kubevirt.RHCOSGoldenPVCReadyAnnotation:            goldenPVCName,
				kubevirt.RHCOSGoldenPVCNamespaceAnnotation:        testNamespace,
				kubevirt.RHCOSGoldenPVCReadyArtifactIDAnnotation:  artifactID,
				kubevirt.RHCOSGoldenPVCReadyReleaseIDAnnotation:   releaseID,
			}
			Expect(kubevirt.IsGoldenPVCSelectionCurrent(currentOACP, goldenPVCName, testNamespace)).To(BeTrue())

			staleOACP := currentOACP.DeepCopy()
			staleOACP.Annotations[kubevirt.RHCOSGoldenPVCTargetNameAnnotation] = "new-pvc"
			Expect(kubevirt.IsGoldenPVCSelectionCurrent(staleOACP, goldenPVCName, testNamespace)).To(BeFalse())

			pendingOACP := currentOACP.DeepCopy()
			delete(pendingOACP.Annotations, kubevirt.RHCOSGoldenPVCReadyArtifactIDAnnotation)
			Expect(kubevirt.IsGoldenPVCSelectionCurrent(pendingOACP, goldenPVCName, testNamespace)).To(BeFalse())
		})
	})

	Describe("EnsureRHCOSGoldenPVC", func() {
		It("rejects a release image without an immutable digest", func() {
			fakeClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(oacp).Build()
			infraClient = fake.NewClientBuilder().WithScheme(scheme).Build()

			_, err := kubevirt.EnsureRHCOSGoldenPVC(
				ctx, fakeClient, infraClient, oacp, "registry.example.com/ocp/release:4.22.20",
				"pull-secret", testNamespace, "",
			)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("release image"))
			Expect(err.Error()).To(ContainSubstring("must contain an immutable digest"))
		})

		It("creates a release-keyed artifact resolution Job", func() {
			fakeClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(oacp).Build()
			infraClient = fake.NewClientBuilder().WithScheme(scheme).Build()

			ready, err := kubevirt.EnsureRHCOSGoldenPVC(
				ctx, fakeClient, infraClient, oacp, releaseImage,
				"pull-secret", testNamespace, "registry.example.com/cli:v4.22",
			)
			Expect(err).NotTo(HaveOccurred())
			Expect(ready).To(BeFalse())

			job := &batchv1.Job{}
			Expect(infraClient.Get(ctx, client.ObjectKey{
				Name: artifactResolveJobName, Namespace: testNamespace,
			}, job)).To(Succeed())
			Expect(job.Name).To(HaveLen(50))
			Expect(job.Annotations).To(HaveKeyWithValue(kubevirt.RHCOSJobReleaseIdentityAnnotation, releaseID))
			Expect(job.Spec.Template.Spec.Containers[0].Image).To(Equal("registry.example.com/cli:v4.22"))

			pvc := &corev1.PersistentVolumeClaim{}
			Expect(infraClient.Get(ctx, client.ObjectKey{
				Name: goldenPVCName, Namespace: testNamespace,
			}, pvc)).To(MatchError(ContainSubstring("not found")))
		})

		It("caches the resolved artifact and creates an artifact-keyed PVC", func() {
			artifactPod := newSucceededPod(artifactResolveJobName, artifactMessage())
			job := newSucceededJob(artifactResolveJobName)
			fakeClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(oacp).Build()
			infraClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(job, artifactPod).Build()

			ready, err := kubevirt.EnsureRHCOSGoldenPVC(
				ctx, fakeClient, infraClient, oacp, releaseImage,
				"pull-secret", testNamespace, "",
			)
			Expect(err).NotTo(HaveOccurred())
			Expect(ready).To(BeFalse())

			configMap := &corev1.ConfigMap{}
			Expect(infraClient.Get(ctx, client.ObjectKey{
				Name: artifactConfigMapName, Namespace: testNamespace,
			}, configMap)).To(Succeed())
			Expect(configMap.Name).To(HaveLen(48))
			Expect(configMap.Data[kubevirt.RHCOSMachineImageConfigMapKey]).To(Equal(machineImage))
			Expect(configMap.Data[kubevirt.RHCOSURLConfigMapKey]).To(Equal("https://example.com/rhcos.ociarchive"))

			pvc := &corev1.PersistentVolumeClaim{}
			Expect(infraClient.Get(ctx, client.ObjectKey{
				Name: goldenPVCName, Namespace: testNamespace,
			}, pvc)).To(Succeed())
			Expect(pvc.Annotations).To(HaveKeyWithValue(kubevirt.RHCOSGoldenPVCArtifactIDAnnotation, artifactID))
			Expect(pvc.Annotations).To(HaveKeyWithValue(kubevirt.RHCOSGoldenPVCArtifactAnnotation, machineImage))
		})

		It("reuses a durably ready PVC after the import Job is deleted", func() {
			secondWorkerDeployment := newMachineDeployment(ownerClusterName, workerMachineTemplateName)
			secondWorkerDeployment.Name = workerMachineTemplateName + "-second"
			fakeClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(
				oacp,
				newCluster(ownerClusterName),
				newKubevirtMachineTemplate(controlPlaneMachineTemplateName),
				newKubevirtMachineTemplate(workerMachineTemplateName),
				newKubevirtMachineTemplate(otherMachineTemplateName),
				newMachineDeployment(ownerClusterName, workerMachineTemplateName),
				secondWorkerDeployment,
				newMachineDeployment("other-cluster", otherMachineTemplateName),
			).WithInterceptorFuncs(interceptor.Funcs{
				Update: func(ctx context.Context, innerClient client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
					if template, ok := obj.(*unstructured.Unstructured); ok && template.GetKind() == "KubevirtMachineTemplate" {
						return fmt.Errorf("KubevirtMachineTemplateSpec is immutable")
					}
					return innerClient.Update(ctx, obj, opts...)
				},
			}).Build()
			infraClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(
				newArtifactConfigMap(artifactConfigMapName),
				newGoldenPVC(true),
			).Build()

			ready, err := kubevirt.EnsureRHCOSGoldenPVC(
				ctx, fakeClient, infraClient, oacp, releaseImage,
				"pull-secret", testNamespace, "",
			)
			Expect(err).NotTo(HaveOccurred())
			Expect(ready).To(BeTrue())
			expectGoldenPVCAnnotations(oacp)
			expectMachineTemplateSource(fakeClient, controlPlaneMachineTemplateName, "rhcos-golden-4.22", "old-ns")
			expectMachineTemplateSource(fakeClient, workerMachineTemplateName, "rhcos-golden-4.22", "old-ns")
			replacementName := testReplacementMachineTemplateName(workerMachineTemplateName, goldenPVCName)
			expectGoldenPVCSourceOnMachineTemplate(fakeClient, replacementName)
			expectMachineTemplateSource(fakeClient, otherMachineTemplateName, "rhcos-golden-4.22", "old-ns")
			workerDeployment := &clusterv1.MachineDeployment{}
			Expect(fakeClient.Get(ctx, client.ObjectKey{
				Name: workerMachineTemplateName, Namespace: testNamespace,
			}, workerDeployment)).To(Succeed())
			Expect(workerDeployment.Spec.Template.Spec.InfrastructureRef.Name).To(Equal(replacementName))
			Expect(fakeClient.Get(ctx, client.ObjectKey{
				Name: secondWorkerDeployment.Name, Namespace: testNamespace,
			}, secondWorkerDeployment)).To(Succeed())
			Expect(secondWorkerDeployment.Spec.Template.Spec.InfrastructureRef.Name).To(Equal(replacementName))
			otherDeployment := &clusterv1.MachineDeployment{}
			Expect(fakeClient.Get(ctx, client.ObjectKey{
				Name: otherMachineTemplateName, Namespace: testNamespace,
			}, otherDeployment)).To(Succeed())
			Expect(otherDeployment.Spec.Template.Spec.InfrastructureRef.Name).To(Equal(otherMachineTemplateName))

			job := &batchv1.Job{}
			Expect(infraClient.Get(ctx, client.ObjectKey{
				Name: artifactImportJobName, Namespace: testNamespace,
			}, job)).To(MatchError(ContainSubstring("not found")))
		})

		It("marks the PVC and OACP after a successful import Job", func() {
			fakeClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(
				oacp,
				newCluster(ownerClusterName),
				newKubevirtMachineTemplate(controlPlaneMachineTemplateName),
			).Build()
			infraClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(
				newArtifactConfigMap(artifactConfigMapName),
				newGoldenPVC(false),
				newSucceededImportJob(artifactImportJobName, goldenPVCName, artifactID),
			).Build()

			ready, err := kubevirt.EnsureRHCOSGoldenPVC(
				ctx, fakeClient, infraClient, oacp, releaseImage,
				"pull-secret", testNamespace, "",
			)
			Expect(err).NotTo(HaveOccurred())
			Expect(ready).To(BeTrue())

			pvc := &corev1.PersistentVolumeClaim{}
			Expect(infraClient.Get(ctx, client.ObjectKey{
				Name: goldenPVCName, Namespace: testNamespace,
			}, pvc)).To(Succeed())
			Expect(pvc.Annotations[kubevirt.RHCOSGoldenPVCReadyDataAnnotation]).To(Equal("true"))
			Expect(pvc.Annotations[kubevirt.RHCOSGoldenPVCArtifactURLAnnotation]).To(Equal("https://example.com/rhcos.ociarchive"))
			expectGoldenPVCAnnotations(oacp)
			expectMachineTemplateSource(fakeClient, controlPlaneMachineTemplateName, "rhcos-golden-4.22", "old-ns")
		})

		It("rejects a PVC belonging to another RHCOS artifact", func() {
			pvc := newGoldenPVC(true)
			pvc.Annotations[kubevirt.RHCOSGoldenPVCArtifactIDAnnotation] = "sha256-9999999999999999"
			fakeClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(oacp).Build()
			infraClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(
				newArtifactConfigMap(artifactConfigMapName), pvc,
			).Build()

			_, err := kubevirt.EnsureRHCOSGoldenPVC(
				ctx, fakeClient, infraClient, oacp, releaseImage,
				"pull-secret", testNamespace, "",
			)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("contains RHCOS artifact"))
		})

		It("uses the infra cluster CDI importer image", func() {
			fakeClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(oacp).Build()
			infraClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(
				newArtifactConfigMap(artifactConfigMapName),
				newGoldenPVC(false),
				newCDIDeployment("registry.example.com/infra-cdi-importer:v4.22"),
			).Build()

			ready, err := kubevirt.EnsureRHCOSGoldenPVC(
				ctx, fakeClient, infraClient, oacp, releaseImage,
				"pull-secret", testNamespace, "",
			)
			Expect(err).NotTo(HaveOccurred())
			Expect(ready).To(BeFalse())

			job := &batchv1.Job{}
			Expect(infraClient.Get(ctx, client.ObjectKey{
				Name: artifactImportJobName, Namespace: testNamespace,
			}, job)).To(Succeed())
			Expect(job.Name).To(HaveLen(23))
			Expect(job.Annotations).To(HaveKeyWithValue(kubevirt.RHCOSJobArtifactIDAnnotation, artifactID))
			Expect(job.Annotations).To(HaveKeyWithValue(kubevirt.RHCOSJobTargetPVCAnnotation, goldenPVCName))
			Expect(job.Spec.Template.Spec.Containers[0].Image).To(Equal("registry.example.com/infra-cdi-importer:v4.22"))
			Expect(job.Spec.Template.Spec.Containers[0].Command[2]).To(ContainSubstring("qemu-img convert -O raw"))
		})

		It("falls back to the management cluster CDI importer image", func() {
			fakeClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(
				oacp, newCDIDeployment("registry.example.com/management-cdi-importer:v4.22"),
			).Build()
			infraClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(
				newArtifactConfigMap(artifactConfigMapName), newGoldenPVC(false),
			).Build()

			_, err := kubevirt.EnsureRHCOSGoldenPVC(
				ctx, fakeClient, infraClient, oacp, releaseImage,
				"pull-secret", testNamespace, "",
			)
			Expect(err).NotTo(HaveOccurred())

			job := &batchv1.Job{}
			Expect(infraClient.Get(ctx, client.ObjectKey{
				Name: artifactImportJobName, Namespace: testNamespace,
			}, job)).To(Succeed())
			Expect(job.Spec.Template.Spec.Containers[0].Image).To(Equal("registry.example.com/management-cdi-importer:v4.22"))
		})

		It("falls back to the configured CDI importer image", func() {
			Expect(os.Setenv(kubevirt.RelatedImageCDIImporterEnvVar, "registry.example.com/fallback-cdi-importer:v4.22")).To(Succeed())
			fakeClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(oacp).Build()
			infraClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(
				newArtifactConfigMap(artifactConfigMapName), newGoldenPVC(false),
			).Build()

			_, err := kubevirt.EnsureRHCOSGoldenPVC(
				ctx, fakeClient, infraClient, oacp, releaseImage,
				"pull-secret", testNamespace, "",
			)
			Expect(err).NotTo(HaveOccurred())

			job := &batchv1.Job{}
			Expect(infraClient.Get(ctx, client.ObjectKey{
				Name: artifactImportJobName, Namespace: testNamespace,
			}, job)).To(Succeed())
			Expect(job.Spec.Template.Spec.Containers[0].Image).To(Equal("registry.example.com/fallback-cdi-importer:v4.22"))
		})

		It("reports infra and management CDI resolution failures", func() {
			fakeClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(oacp).Build()
			infraClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(
				newArtifactConfigMap(artifactConfigMapName), newGoldenPVC(false),
			).Build()

			_, err := kubevirt.EnsureRHCOSGoldenPVC(
				ctx, fakeClient, infraClient, oacp, releaseImage,
				"pull-secret", testNamespace, "",
			)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("infra cluster"))
			Expect(err.Error()).To(ContainSubstring("management cluster"))
		})

		It("caches release artifacts independently even when they resolve to the same RHCOS image", func() {
			fakeClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(
				oacp,
				newCluster(ownerClusterName),
				newKubevirtMachineTemplate(controlPlaneMachineTemplateName),
			).Build()
			infraClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(
				newArtifactConfigMap(artifactConfigMapName),
				newArtifactConfigMap(otherArtifactConfigMapName),
				newGoldenPVC(true),
			).Build()

			for _, image := range []string{releaseImage, otherRelease} {
				ready, err := kubevirt.EnsureRHCOSGoldenPVC(
					ctx, fakeClient, infraClient, oacp, image,
					"pull-secret", testNamespace, "",
				)
				Expect(err).NotTo(HaveOccurred())
				Expect(ready).To(BeTrue())
			}

			Expect(kubevirt.GoldenPVCName("4.22.20", artifactID)).To(Equal(kubevirt.GoldenPVCName("4.22.27", artifactID)))
		})

		It("invalidates the previous golden PVC selection before a new artifact resolves", func() {
			oacp.Annotations = map[string]string{
				kubevirt.RHCOSGoldenPVCTargetNameAnnotation:       goldenPVCName,
				kubevirt.RHCOSGoldenPVCTargetNamespaceAnnotation:  testNamespace,
				kubevirt.RHCOSGoldenPVCTargetArtifactIDAnnotation: artifactID,
				kubevirt.RHCOSGoldenPVCTargetReleaseIDAnnotation:  releaseID,
				kubevirt.RHCOSGoldenPVCReadyAnnotation:            goldenPVCName,
				kubevirt.RHCOSGoldenPVCNamespaceAnnotation:        testNamespace,
				kubevirt.RHCOSGoldenPVCReadyArtifactIDAnnotation:  artifactID,
				kubevirt.RHCOSGoldenPVCReadyReleaseIDAnnotation:   releaseID,
			}
			fakeClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(oacp).Build()
			infraClient = fake.NewClientBuilder().WithScheme(scheme).Build()

			ready, err := kubevirt.EnsureRHCOSGoldenPVC(
				ctx, fakeClient, infraClient, oacp, otherRelease,
				"pull-secret", testNamespace, "registry.example.com/cli:v4.22",
			)
			Expect(err).NotTo(HaveOccurred())
			Expect(ready).To(BeFalse())

			Expect(oacp.Annotations).To(HaveKeyWithValue(
				kubevirt.RHCOSGoldenPVCTargetReleaseIDAnnotation, otherReleaseID,
			))
			Expect(oacp.Annotations).NotTo(HaveKey(kubevirt.RHCOSGoldenPVCTargetNameAnnotation))
			Expect(oacp.Annotations).NotTo(HaveKey(kubevirt.RHCOSGoldenPVCReadyAnnotation))
			Expect(kubevirt.IsGoldenPVCSelectionCurrent(oacp, goldenPVCName, testNamespace)).To(BeFalse())
		})

		It("binds import Job success to the target golden PVC", func() {
			otherGoldenPVCName := kubevirt.GoldenPVCName("4.23.0", artifactID)
			targetPVC := newGoldenPVC(false)
			targetPVC.Name = otherGoldenPVCName
			oldImportJobName := "rhcos-import-4-22-" + testShortResourceKey()
			oldPVC := newGoldenPVC(true)
			oacp.Spec.DistributionVersion = "4.23.0"

			fakeClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(oacp).Build()
			infraClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(
				newArtifactConfigMap(otherArtifactConfigMapName),
				oldPVC,
				targetPVC,
				newSucceededJob(oldImportJobName),
				newCDIDeployment("registry.example.com/infra-cdi-importer:v4.23"),
			).Build()

			ready, err := kubevirt.EnsureRHCOSGoldenPVC(
				ctx, fakeClient, infraClient, oacp, otherRelease,
				"pull-secret", testNamespace, "",
			)
			Expect(err).NotTo(HaveOccurred())
			Expect(ready).To(BeFalse())

			pvc := &corev1.PersistentVolumeClaim{}
			Expect(infraClient.Get(ctx, client.ObjectKey{
				Name: otherGoldenPVCName, Namespace: testNamespace,
			}, pvc)).To(Succeed())
			Expect(pvc.Annotations).NotTo(HaveKey(kubevirt.RHCOSGoldenPVCReadyDataAnnotation))

			importJob := &batchv1.Job{}
			Expect(infraClient.Get(ctx, client.ObjectKey{
				Name: "rhcos-import-4-23-" + testShortResourceKey(), Namespace: testNamespace,
			}, importJob)).To(Succeed())
			Expect(importJob.Name).NotTo(Equal(oldImportJobName))
			Expect(importJob.Annotations).To(HaveKeyWithValue(kubevirt.RHCOSJobTargetPVCAnnotation, otherGoldenPVCName))
		})

		It("rejects an import Job bound to another target", func() {
			staleJob := newSucceededJob(artifactImportJobName)
			staleJob.Annotations = map[string]string{
				kubevirt.RHCOSJobTargetPVCAnnotation:  "other-pvc",
				kubevirt.RHCOSJobArtifactIDAnnotation: "sha256-9999999999999999",
			}
			fakeClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(
				oacp,
				newKubevirtMachineTemplate(controlPlaneMachineTemplateName),
			).Build()
			infraClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(
				newArtifactConfigMap(artifactConfigMapName),
				newGoldenPVC(false),
				staleJob,
				newCDIDeployment("registry.example.com/infra-cdi-importer:v4.22"),
			).Build()

			ready, err := kubevirt.EnsureRHCOSGoldenPVC(
				ctx, fakeClient, infraClient, oacp, releaseImage,
				"pull-secret", testNamespace, "",
			)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("target PVC is"))
			Expect(ready).To(BeFalse())

			pvc := &corev1.PersistentVolumeClaim{}
			Expect(infraClient.Get(ctx, client.ObjectKey{
				Name: goldenPVCName, Namespace: testNamespace,
			}, pvc)).To(Succeed())
			Expect(pvc.Annotations).NotTo(HaveKey(kubevirt.RHCOSGoldenPVCReadyDataAnnotation))
		})

		It("returns an error when the owning Cluster cannot be resolved", func() {
			fakeClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(
				oacp,
				newKubevirtMachineTemplate(controlPlaneMachineTemplateName),
			).Build()
			infraClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(
				newArtifactConfigMap(artifactConfigMapName),
				newGoldenPVC(true),
			).Build()

			ready, err := kubevirt.EnsureRHCOSGoldenPVC(
				ctx, fakeClient, infraClient, oacp, releaseImage,
				"pull-secret", testNamespace, "",
			)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("failed to resolve owning Cluster"))
			Expect(ready).To(BeFalse())
		})
	})
})

var _ = Describe("ReadRHCOSArtifactFromJobPod", func() {
	var (
		ctx        context.Context
		scheme     *runtime.Scheme
		fakeClient client.Client
	)

	BeforeEach(func() {
		ctx = context.Background()
		scheme = runtime.NewScheme()
		utilruntime.Must(corev1.AddToScheme(scheme))
	})

	It("reads machine image and URL from the termination message", func() {
		pod := newSucceededPod("test-job", artifactMessage())
		fakeClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(pod).Build()

		artifact, err := kubevirt.ReadRHCOSArtifactFromJobPod(ctx, fakeClient, "test-job", testNamespace)
		Expect(err).NotTo(HaveOccurred())
		Expect(artifact.MachineImage).To(Equal(machineImage))
		Expect(artifact.URL).To(Equal("https://example.com/rhcos.ociarchive"))
	})

	It("rejects invalid JSON", func() {
		pod := newSucceededPod("test-job", "not-json")
		fakeClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(pod).Build()

		_, err := kubevirt.ReadRHCOSArtifactFromJobPod(ctx, fakeClient, "test-job", testNamespace)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("invalid RHCOS artifact result"))
	})

	It("rejects an incomplete artifact", func() {
		pod := newSucceededPod("test-job", `{"machineImage":"`+machineImage+`"}`)
		fakeClient = fake.NewClientBuilder().WithScheme(scheme).WithObjects(pod).Build()

		_, err := kubevirt.ReadRHCOSArtifactFromJobPod(ctx, fakeClient, "test-job", testNamespace)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("no completed pod with a valid RHCOS artifact"))
	})
})

var _ = Describe("SetGoldenPVCSource", func() {
	It("sets the selected PVC name and infra namespace", func() {
		infraMachine := &unstructured.Unstructured{Object: map[string]interface{}{
			"apiVersion": "infrastructure.cluster.x-k8s.io/v1beta1",
			"kind":       "KubevirtMachine",
			"metadata": map[string]interface{}{
				"name":      "machine",
				"namespace": "management-ns",
			},
			"spec": map[string]interface{}{
				"virtualMachineTemplate": map[string]interface{}{
					"spec": map[string]interface{}{
						"dataVolumeTemplates": []interface{}{
							map[string]interface{}{
								"spec": map[string]interface{}{
									"source": map[string]interface{}{
										"pvc": map[string]interface{}{
											"name":      "rhcos-golden-4.22",
											"namespace": "old-ns",
										},
									},
								},
							},
							map[string]interface{}{
								"spec": map[string]interface{}{
									"source": map[string]interface{}{
										"pvc": map[string]interface{}{
											"name":      "other-source",
											"namespace": "other-ns",
										},
									},
								},
							},
						},
					},
				},
			},
		}}

		Expect(kubevirt.SetGoldenPVCSource(infraMachine, "infra-ns", "new-pvc")).To(Succeed())
		templates, found, err := unstructured.NestedSlice(
			infraMachine.Object, "spec", "virtualMachineTemplate", "spec", "dataVolumeTemplates",
		)
		Expect(err).NotTo(HaveOccurred())
		Expect(found).To(BeTrue())
		Expect(templates).To(HaveLen(2))
		template, ok := templates[0].(map[string]interface{})
		Expect(ok).To(BeTrue())
		Expect(template).To(HaveKeyWithValue(
			"spec",
			map[string]interface{}{
				"source": map[string]interface{}{
					"pvc": map[string]interface{}{
						"name":      "new-pvc",
						"namespace": "infra-ns",
					},
				},
			},
		))
		otherTemplate, ok := templates[1].(map[string]interface{})
		Expect(ok).To(BeTrue())
		Expect(otherTemplate).To(HaveKeyWithValue(
			"spec",
			map[string]interface{}{
				"source": map[string]interface{}{
					"pvc": map[string]interface{}{
						"name":      "other-source",
						"namespace": "other-ns",
					},
				},
			},
		))
	})

	It("keeps unrelated non-PVC DataVolume sources", func() {
		infraMachine := &unstructured.Unstructured{Object: map[string]interface{}{
			"spec": map[string]interface{}{
				"virtualMachineTemplate": map[string]interface{}{
					"spec": map[string]interface{}{
						"dataVolumeTemplates": []interface{}{
							map[string]interface{}{
								"spec": map[string]interface{}{
									"source": map[string]interface{}{
										"http": map[string]interface{}{"url": "https://example.com/data.iso"},
									},
								},
							},
							map[string]interface{}{
								"spec": map[string]interface{}{
									"source": map[string]interface{}{
										"pvc": map[string]interface{}{
											"name":      "rhcos-golden-4.22",
											"namespace": "old-ns",
										},
									},
								},
							},
						},
					},
				},
			},
		}}

		Expect(kubevirt.SetGoldenPVCSource(infraMachine, "infra-ns", "new-pvc")).To(Succeed())
		templates, found, err := unstructured.NestedSlice(
			infraMachine.Object, "spec", "virtualMachineTemplate", "spec", "dataVolumeTemplates",
		)
		Expect(err).NotTo(HaveOccurred())
		Expect(found).To(BeTrue())
		Expect(templates).To(HaveLen(2))
		Expect(templates[0].(map[string]interface{})["spec"]).To(Equal(map[string]interface{}{
			"source": map[string]interface{}{"http": map[string]interface{}{"url": "https://example.com/data.iso"}},
		}))
		Expect(templates[1].(map[string]interface{})["spec"]).To(Equal(map[string]interface{}{
			"source": map[string]interface{}{
				"pvc": map[string]interface{}{"name": "new-pvc", "namespace": "infra-ns"},
			},
		}))
	})

	It("rejects a machine without DataVolume templates", func() {
		infraMachine := &unstructured.Unstructured{Object: map[string]interface{}{
			"spec": map[string]interface{}{},
		}}
		err := kubevirt.SetGoldenPVCSource(infraMachine, "infra-ns", "pvc")
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("no DataVolume templates"))
	})

	It("rejects a machine without an RHCOS golden PVC source", func() {
		infraMachine := &unstructured.Unstructured{Object: map[string]interface{}{
			"spec": map[string]interface{}{
				"virtualMachineTemplate": map[string]interface{}{
					"spec": map[string]interface{}{
						"dataVolumeTemplates": []interface{}{
							map[string]interface{}{
								"spec": map[string]interface{}{
									"source": map[string]interface{}{
										"http": map[string]interface{}{"url": "https://example.com/data.iso"},
									},
								},
							},
						},
					},
				},
			},
		}}
		err := kubevirt.SetGoldenPVCSource(infraMachine, "infra-ns", "pvc")
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("no RHCOS golden PVC source"))
	})
})

var _ = Describe("ResolveCDIImporterImage", func() {
	var (
		ctx    context.Context
		scheme *runtime.Scheme
	)

	BeforeEach(func() {
		ctx = context.Background()
		scheme = runtime.NewScheme()
		utilruntime.Must(appsv1.AddToScheme(scheme))
	})

	It("returns the CDI importer image", func() {
		c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
			newCDIDeployment("registry.example.com/cdi-importer:v4.22"),
		).Build()

		image, err := kubevirt.ResolveCDIImporterImage(ctx, c)
		Expect(err).NotTo(HaveOccurred())
		Expect(image).To(Equal("registry.example.com/cdi-importer:v4.22"))
	})

	It("returns an error when the CDI deployment is missing", func() {
		c := fake.NewClientBuilder().WithScheme(scheme).Build()

		_, err := kubevirt.ResolveCDIImporterImage(ctx, c)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("CDI deployment openshift-cnv/cdi-deployment not found"))
	})

	It("returns an error when the importer image environment variable is missing", func() {
		deployment := newCDIDeployment("registry.example.com/cdi-importer:v4.22")
		deployment.Spec.Template.Spec.Containers[0].Env = []corev1.EnvVar{{Name: "OTHER_VAR"}}
		c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(deployment).Build()

		_, err := kubevirt.ResolveCDIImporterImage(ctx, c)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("IMPORTER_IMAGE env var not found"))
	})
})

func newOACP() *controlplanev1alpha3.OpenshiftAssistedControlPlane {
	return &controlplanev1alpha3.OpenshiftAssistedControlPlane{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-cluster",
			Namespace: testNamespace,
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: clusterv1.GroupVersion.String(),
				Kind:       "Cluster",
				Name:       ownerClusterName,
				UID:        "cluster-uid",
			}},
		},
		Spec: controlplanev1alpha3.OpenshiftAssistedControlPlaneSpec{
			DistributionVersion: "4.22.20",
			MachineTemplate: controlplanev1alpha3.OpenshiftAssistedControlPlaneMachineTemplate{
				InfrastructureRef: clusterv1.ContractVersionedObjectReference{
					Kind:     "KubevirtMachineTemplate",
					Name:     controlPlaneMachineTemplateName,
					APIGroup: "infrastructure.cluster.x-k8s.io",
				},
			},
		},
	}
}

func newCluster(name string) *clusterv1.Cluster {
	return &clusterv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNamespace},
	}
}

func newKubevirtMachineTemplate(name string) *unstructured.Unstructured {
	template := &unstructured.Unstructured{Object: map[string]interface{}{
		"metadata": map[string]interface{}{
			"name":      name,
			"namespace": testNamespace,
		},
		"spec": map[string]interface{}{
			"template": map[string]interface{}{
				"spec": map[string]interface{}{
					"virtualMachineTemplate": map[string]interface{}{
						"spec": map[string]interface{}{
							"dataVolumeTemplates": []interface{}{
								map[string]interface{}{
									"spec": map[string]interface{}{
										"source": map[string]interface{}{
											"pvc": map[string]interface{}{
												"name":      "rhcos-golden-4.22",
												"namespace": "old-ns",
											},
										},
									},
								},
							},
						},
					},
				},
			},
		},
	}}
	template.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   "infrastructure.cluster.x-k8s.io",
		Version: "v1alpha1",
		Kind:    "KubevirtMachineTemplate",
	})
	return template
}

func newMachineDeployment(clusterName, machineTemplateName string) *clusterv1.MachineDeployment {
	return &clusterv1.MachineDeployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      machineTemplateName,
			Namespace: testNamespace,
			Labels:    map[string]string{clusterv1.ClusterNameLabel: clusterName},
		},
		Spec: clusterv1.MachineDeploymentSpec{
			Template: clusterv1.MachineTemplateSpec{
				Spec: clusterv1.MachineSpec{
					InfrastructureRef: clusterv1.ContractVersionedObjectReference{
						Kind:     "KubevirtMachineTemplate",
						Name:     machineTemplateName,
						APIGroup: "infrastructure.cluster.x-k8s.io",
					},
				},
			},
		},
	}
}

func expectGoldenPVCSourceOnMachineTemplate(c client.Client, name string) {
	expectMachineTemplateSource(c, name, goldenPVCName, testNamespace)
}

func expectMachineTemplateSource(c client.Client, name, pvcName, pvcNamespace string) {
	template := &unstructured.Unstructured{}
	template.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   "infrastructure.cluster.x-k8s.io",
		Version: "v1alpha1",
		Kind:    "KubevirtMachineTemplate",
	})
	Expect(c.Get(context.Background(), client.ObjectKey{
		Name: name, Namespace: testNamespace,
	}, template)).To(Succeed())
	templates, found, err := unstructured.NestedSlice(
		template.Object, "spec", "template", "spec", "virtualMachineTemplate", "spec", "dataVolumeTemplates",
	)
	Expect(err).NotTo(HaveOccurred())
	Expect(found).To(BeTrue())
	Expect(templates).To(HaveLen(1))
	Expect(templates[0].(map[string]interface{})["spec"]).To(Equal(map[string]interface{}{
		"source": map[string]interface{}{
			"pvc": map[string]interface{}{"name": pvcName, "namespace": pvcNamespace},
		},
	}))
}

func newArtifactConfigMap(name string) *corev1.ConfigMap {
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNamespace},
		Data: map[string]string{
			kubevirt.RHCOSMachineImageConfigMapKey: machineImage,
			kubevirt.RHCOSURLConfigMapKey:          "https://example.com/rhcos.ociarchive",
		},
	}
}

func newGoldenPVC(ready bool) *corev1.PersistentVolumeClaim {
	annotations := map[string]string{
		kubevirt.RHCOSGoldenPVCArtifactIDAnnotation:  artifactID,
		kubevirt.RHCOSGoldenPVCArtifactAnnotation:    machineImage,
		kubevirt.RHCOSGoldenPVCArtifactURLAnnotation: "https://example.com/rhcos.ociarchive",
	}
	if ready {
		annotations[kubevirt.RHCOSGoldenPVCReadyDataAnnotation] = "true"
	}
	return &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name:        goldenPVCName,
			Namespace:   testNamespace,
			Annotations: annotations,
		},
	}
}

func newSucceededJob(name string) *batchv1.Job {
	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNamespace},
		Status:     batchv1.JobStatus{Succeeded: 1},
	}
}

func newSucceededImportJob(name, pvcName, artifactID string) *batchv1.Job {
	job := newSucceededJob(name)
	job.Annotations = map[string]string{
		kubevirt.RHCOSJobTargetPVCAnnotation:  pvcName,
		kubevirt.RHCOSJobArtifactIDAnnotation: artifactID,
	}
	return job
}

func newSucceededPod(jobName, message string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      jobName + "-pod",
			Namespace: testNamespace,
			Labels:    map[string]string{"job-name": jobName},
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodSucceeded,
			ContainerStatuses: []corev1.ContainerStatus{{
				State: corev1.ContainerState{
					Terminated: &corev1.ContainerStateTerminated{Message: message},
				},
			}},
		},
	}
}

func artifactMessage() string {
	message, err := json.Marshal(kubevirt.RHCOSArtifact{
		MachineImage: machineImage,
		URL:          "https://example.com/rhcos.ociarchive",
	})
	Expect(err).NotTo(HaveOccurred())
	return string(message)
}

func expectGoldenPVCAnnotations(oacp *controlplanev1alpha3.OpenshiftAssistedControlPlane) {
	Expect(oacp.Annotations).To(HaveKeyWithValue(kubevirt.RHCOSGoldenPVCReadyAnnotation, goldenPVCName))
	Expect(oacp.Annotations).To(HaveKeyWithValue(kubevirt.RHCOSGoldenPVCNamespaceAnnotation, testNamespace))
	Expect(oacp.Annotations).To(HaveKeyWithValue(kubevirt.RHCOSGoldenPVCReadyArtifactIDAnnotation, artifactID))
	Expect(oacp.Annotations).To(HaveKeyWithValue(kubevirt.RHCOSGoldenPVCReadyReleaseIDAnnotation, releaseID))
	Expect(oacp.Annotations).To(HaveKeyWithValue(kubevirt.RHCOSGoldenPVCTargetNameAnnotation, goldenPVCName))
	Expect(oacp.Annotations).To(HaveKeyWithValue(kubevirt.RHCOSGoldenPVCTargetNamespaceAnnotation, testNamespace))
	Expect(oacp.Annotations).To(HaveKeyWithValue(kubevirt.RHCOSGoldenPVCTargetArtifactIDAnnotation, artifactID))
	Expect(oacp.Annotations).To(HaveKeyWithValue(kubevirt.RHCOSGoldenPVCTargetReleaseIDAnnotation, releaseID))
}

func newCDIDeployment(importerImage string) *appsv1.Deployment {
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "cdi-deployment", Namespace: "openshift-cnv"},
		Spec: appsv1.DeploymentSpec{
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "cdi"}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "cdi"}},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{{
						Name: "cdi-operator",
						Env:  []corev1.EnvVar{{Name: "IMPORTER_IMAGE", Value: importerImage}},
					}},
				},
			},
		},
	}
}
