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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strings"
	"time"

	controlplanev1alpha3 "github.com/openshift-assisted/cluster-api-provider-openshift-assisted/controlplane/api/v1alpha3"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/utils/ptr"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	capiutil "sigs.k8s.io/cluster-api/util"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// GetJobImage returns the image to use for RHCOS provisioning Jobs.
// Priority: resolved CLI image from release payload > RELATED_IMAGE_CLI env var > default.
func GetJobImage(resolvedCliImage string) string {
	if resolvedCliImage != "" {
		return resolvedCliImage
	}
	if img := os.Getenv(RelatedImageCLIEnvVar); img != "" {
		return img
	}
	return DefaultJobImage
}

const (
	RHCOSGoldenPVCReadyAnnotation     = "capoa.openshift.io/rhcos-golden-pvc"
	RHCOSGoldenPVCNamespaceAnnotation = "capoa.openshift.io/rhcos-golden-pvc-namespace"
	RHCOSGoldenPVCNamePrefix          = "rhcos-golden-"
	RHCOSGoldenPVCDefaultSize         = "30Gi"
	RHCOSURLConfigMapName             = "capoa-rhcos-url"
	RHCOSURLJobNamePrefix             = "rhcos-url-resolve-"
	RHCOSURLConfigMapKey              = "rhcos-url"
	RHCOSMachineImageConfigMapKey     = "machine-image"

	RHCOSImportJobNamePrefix = "rhcos-import-"

	RHCOSGoldenPVCReadyDataAnnotation        = "capoa.openshift.io/rhcos-ready"
	RHCOSGoldenPVCReadyArtifactIDAnnotation  = "capoa.openshift.io/rhcos-ready-artifact-id"
	RHCOSGoldenPVCTargetNameAnnotation       = "capoa.openshift.io/rhcos-golden-pvc-target"
	RHCOSGoldenPVCTargetNamespaceAnnotation  = "capoa.openshift.io/rhcos-golden-pvc-target-namespace"
	RHCOSGoldenPVCTargetArtifactIDAnnotation = "capoa.openshift.io/rhcos-golden-pvc-target-artifact-id"
	RHCOSGoldenPVCTargetReleaseIDAnnotation  = "capoa.openshift.io/rhcos-release-identity"
	RHCOSGoldenPVCReadyReleaseIDAnnotation   = "capoa.openshift.io/rhcos-ready-release-identity"
	RHCOSGoldenPVCArtifactIDAnnotation       = "capoa.openshift.io/rhcos-artifact-id"
	RHCOSGoldenPVCArtifactAnnotation         = "capoa.openshift.io/rhcos-machine-image"
	RHCOSGoldenPVCArtifactURLAnnotation      = "capoa.openshift.io/rhcos-url"

	RHCOSJobReleaseIdentityAnnotation = "capoa.openshift.io/release-identity"
	RHCOSJobArtifactIDAnnotation      = "capoa.openshift.io/artifact-id"
	RHCOSJobTargetPVCAnnotation       = "capoa.openshift.io/target-pvc"

	jobFailedCooldownAnnotation = "capoa.openshift.io/last-job-failure"
	jobFailedCooldown           = 5 * time.Minute
	jobTTLSeconds               = int32(3600)

	// DefaultJobImage is used only when no release-payload-resolved image is
	// available (e.g., during the initial CLI image resolution bootstrap).
	// In disconnected environments, the operator deployment must set the
	// RELATED_IMAGE_CLI env var via the CSV to an accessible mirror.
	DefaultJobImage = "registry.redhat.io/openshift4/ose-tools-rhel9:latest"

	// RelatedImageCLIEnvVar is the env var injected by OLM (via CSV RELATED_IMAGES)
	// to provide a mirrored CLI/tools image for disconnected environments.
	RelatedImageCLIEnvVar = "RELATED_IMAGE_CLI"

	// RelatedImageCDIImporterEnvVar is an optional controller-provided image used
	// when the importer image cannot be resolved from the infra cluster's CDI
	// deployment, for example when the infra credentials are namespace-scoped.
	RelatedImageCDIImporterEnvVar = "RELATED_IMAGE_CDI_IMPORTER"

	// CDI deployment coordinates for resolving the importer image at runtime.
	cdiDeploymentName      = "cdi-deployment"
	cdiDeploymentNamespace = "openshift-cnv"
	cdiImporterImageEnvVar = "IMPORTER_IMAGE"

	kubevirtInfraGroup             = "infrastructure.cluster.x-k8s.io"
	kubevirtMachineTemplateKind    = "KubevirtMachineTemplate"
	kubevirtMachineTemplateVersion = "v1alpha1"
)

type RHCOSArtifact struct {
	MachineImage string `json:"machineImage"`
	URL          string `json:"url"`
}

// GoldenPVCName returns a Kubernetes-safe content-addressed name for the golden
// PVC. OCP major.minor remains useful for operators, while the bounded artifact
// key prevents a later z-stream from silently consuming a different RHCOS image.
func GoldenPVCName(version, artifactID string) string {
	return RHCOSGoldenPVCNamePrefix + majorMinorVersionKey(version) + "-" + shortResourceKey(artifactID)
}

func boundedResourceKey(identity string) string {
	return resourceKey(identity, 32)
}

func shortResourceKey(identity string) string {
	return resourceKey(identity, 5)
}

func resourceKey(identity string, length int) string {
	digest := sha256.Sum256([]byte(identity))
	return hex.EncodeToString(digest[:])[:length]
}

func rhcosURLConfigMapName(releaseID string) string {
	return RHCOSURLConfigMapName + "-" + boundedResourceKey(releaseID)
}

func rhcosURLResolveJobName(releaseID string) string {
	return RHCOSURLJobNamePrefix + boundedResourceKey(releaseID)
}

func rhcosImportJobName(version, artifactID string) string {
	return RHCOSImportJobNamePrefix + majorMinorVersionKey(version) + "-" + shortResourceKey(artifactID)
}

func majorMinorVersionKey(version string) string {
	majorMinor := extractMajorMinor(version)
	versionKey := version
	if majorMinor != "" {
		versionKey = majorMinor
	}
	return strings.ReplaceAll(versionKey, ".", "-")
}

// EnsureRHCOSGoldenPVC provisions a golden PVC containing the RHCOS disk image.
//
// The approach uses two Jobs:
//  1. A URL-resolution Job extracts the RHCOS ociarchive download URL from the release
//     payload's coreos-stream.json and writes it to /dev/termination-log.
//  2. An import Job downloads the ociarchive, parses the OCI layout, extracts the
//     qcow2 disk, and converts it to raw format using qemu-img (from the CDI importer
//     image, resolved dynamically from the running CNV installation).
//
// Returns true when the golden PVC contains the requested RHCOS artifact.
func EnsureRHCOSGoldenPVC(
	ctx context.Context,
	c client.Client,
	infraClient client.Client,
	oacp *controlplanev1alpha3.OpenshiftAssistedControlPlane,
	releaseImage string,
	pullSecretName string,
	infraNamespace string,
	resolvedCliImage string,
) (bool, error) {
	log := ctrl.LoggerFrom(ctx)

	majorMinor := extractMajorMinor(oacp.Spec.DistributionVersion)
	if majorMinor == "" {
		return false, fmt.Errorf("cannot extract major.minor from version %q", oacp.Spec.DistributionVersion)
	}
	namespace := infraNamespace

	releaseID, err := imageIdentityID(releaseImage)
	if err != nil {
		return false, fmt.Errorf("cannot identify release image %q: %w", releaseImage, err)
	}
	if err := ensureGoldenPVCSelectionRequest(ctx, c, oacp, releaseID); err != nil {
		return false, err
	}
	artifact, err := ensureRHCOSArtifactResolved(
		ctx, infraClient, namespace, releaseID, releaseImage, pullSecretName, resolvedCliImage,
	)
	if err != nil {
		return false, err
	}
	if artifact == nil {
		return false, nil
	}
	if artifact.MachineImage == "" || artifact.URL == "" {
		return false, fmt.Errorf("resolved RHCOS artifact is incomplete: %+v", *artifact)
	}

	artifactID, err := imageIdentityID(artifact.MachineImage)
	if err != nil {
		return false, fmt.Errorf("cannot identify RHCOS machine image %q: %w", artifact.MachineImage, err)
	}
	pvcName := GoldenPVCName(oacp.Spec.DistributionVersion, artifactID)
	if err := persistGoldenPVCTarget(ctx, c, oacp, namespace, pvcName, artifactID, releaseID); err != nil {
		return false, err
	}

	// Step 2: Create the golden PVC
	pvc := &corev1.PersistentVolumeClaim{}
	err = infraClient.Get(ctx, client.ObjectKey{Name: pvcName, Namespace: namespace}, pvc)
	if errors.IsNotFound(err) {
		pvc = buildGoldenPVC(pvcName, namespace, artifact, artifactID, oacp)
		if createErr := infraClient.Create(ctx, pvc); createErr != nil {
			if errors.IsAlreadyExists(createErr) {
				return false, nil
			}
			return false, fmt.Errorf("failed to create golden PVC: %w", createErr)
		}
		log.Info("created RHCOS golden PVC", "name", pvcName)
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("failed to check golden PVC: %w", err)
	}
	if isGoldenPVCReady(pvc, artifactID) {
		if err := finalizeReadyGoldenPVC(ctx, c, oacp, namespace, pvcName, artifactID, releaseID); err != nil {
			return false, err
		}
		log.Info("reusing ready RHCOS golden PVC", "name", pvcName, "artifactID", artifactID)
		return true, nil
	}
	if pvc.Annotations[RHCOSGoldenPVCArtifactIDAnnotation] != "" &&
		pvc.Annotations[RHCOSGoldenPVCArtifactIDAnnotation] != artifactID {
		return false, fmt.Errorf(
			"golden PVC %s/%s contains RHCOS artifact %s, but the requested artifact is %s",
			namespace, pvcName, pvc.Annotations[RHCOSGoldenPVCArtifactIDAnnotation], artifactID,
		)
	}

	return ensureRHCOSImportJob(
		ctx, infraClient, c, oacp, pvc, artifact, namespace, pvcName, artifactID, releaseID,
	)
}

func validateRHCOSImportJobTarget(job *batchv1.Job, pvcName, artifactID string) error {
	if job.Annotations[RHCOSJobTargetPVCAnnotation] != pvcName {
		return fmt.Errorf("target PVC is %q, expected %q", job.Annotations[RHCOSJobTargetPVCAnnotation], pvcName)
	}
	if job.Annotations[RHCOSJobArtifactIDAnnotation] != artifactID {
		return fmt.Errorf("artifact ID is %q, expected %q", job.Annotations[RHCOSJobArtifactIDAnnotation], artifactID)
	}
	return nil
}

func ensureRHCOSImportJob(
	ctx context.Context,
	infraClient client.Client,
	managementClient client.Client,
	oacp *controlplanev1alpha3.OpenshiftAssistedControlPlane,
	pvc *corev1.PersistentVolumeClaim,
	artifact *RHCOSArtifact,
	namespace string,
	pvcName string,
	artifactID string,
	releaseID string,
) (bool, error) {
	log := ctrl.LoggerFrom(ctx)
	jobName := rhcosImportJobName(oacp.Spec.DistributionVersion, artifactID)
	existingJob := &batchv1.Job{}
	err := infraClient.Get(ctx, client.ObjectKey{Name: jobName, Namespace: namespace}, existingJob)
	if err == nil {
		if err := validateRHCOSImportJobTarget(existingJob, pvcName, artifactID); err != nil {
			return false, fmt.Errorf("invalid RHCOS import Job %s/%s: %w", namespace, jobName, err)
		}
		if existingJob.Status.Succeeded > 0 {
			if err := markGoldenPVCReady(ctx, infraClient, pvc, artifact, artifactID); err != nil {
				return false, err
			}
			if err := finalizeReadyGoldenPVC(ctx, managementClient, oacp, namespace, pvcName, artifactID, releaseID); err != nil {
				return false, err
			}
			log.Info("RHCOS golden PVC ready", "name", pvcName, "artifactID", artifactID)
			return true, nil
		}
		if existingJob.Status.Failed > 0 {
			if !isJobFailureCooldownElapsed(oacp) {
				log.V(1).Info("RHCOS import Job failed recently, waiting for cooldown", "job", jobName)
				return false, nil
			}
			log.Info("RHCOS import Job failed, deleting for retry", "job", jobName)
			if err := infraClient.Delete(ctx, existingJob, client.PropagationPolicy(metav1.DeletePropagationBackground)); err != nil && !errors.IsNotFound(err) {
				return false, fmt.Errorf("failed to delete failed RHCOS import Job: %w", err)
			}
			setJobFailureCooldown(oacp)
			if err := managementClient.Update(ctx, oacp); err != nil {
				return false, fmt.Errorf("failed to persist RHCOS import Job failure cooldown: %w", err)
			}
			return false, nil
		}
		log.V(1).Info("RHCOS import Job still running", "job", jobName)
		return false, nil
	}
	if !errors.IsNotFound(err) {
		return false, fmt.Errorf("failed to check RHCOS import Job: %w", err)
	}

	importImage, imgErr := resolveRHCOSImportImage(ctx, infraClient, managementClient)
	if imgErr != nil {
		return false, fmt.Errorf("failed to resolve CDI importer image: %w", imgErr)
	}
	job := buildRHCOSImportJob(jobName, namespace, pvcName, artifactID, artifact.URL, importImage)
	if err := infraClient.Create(ctx, job); err != nil {
		if errors.IsAlreadyExists(err) {
			return false, nil
		}
		return false, fmt.Errorf("failed to create RHCOS import Job: %w", err)
	}
	log.Info("created RHCOS import Job", "job", jobName, "url", artifact.URL, "artifactID", artifactID)
	return false, nil
}

func finalizeReadyGoldenPVC(
	ctx context.Context,
	c client.Client,
	oacp *controlplanev1alpha3.OpenshiftAssistedControlPlane,
	namespace string,
	pvcName string,
	artifactID string,
	releaseID string,
) error {
	if err := ensureGoldenPVCSourceOnMachineTemplates(ctx, c, oacp, namespace, pvcName); err != nil {
		return err
	}
	return persistGoldenPVCAnnotation(ctx, c, oacp, namespace, pvcName, artifactID, releaseID)
}

var algorithmBitSize = map[string]int{
	"sha256": 256,
	"sha384": 384,
	"sha512": 512,
}

func imageIdentityID(image string) (string, error) {
	trimmedImage := strings.TrimSpace(image)
	if trimmedImage == "" {
		return "", fmt.Errorf("image reference is empty")
	}

	digestSeparator := strings.LastIndex(trimmedImage, "@")
	if digestSeparator < 0 || digestSeparator == len(trimmedImage)-1 {
		return "", fmt.Errorf("image reference must contain an immutable digest")
	}
	algorithm, digest, found := strings.Cut(trimmedImage[digestSeparator+1:], ":")
	if !found || digest == "" {
		return "", fmt.Errorf("image digest must be in <algorithm>:<digest> format")
	}
	decodedDigest, err := hex.DecodeString(digest)
	if err != nil {
		return "", fmt.Errorf("image digest %s:%s is not valid hex", algorithm, digest)
	}
	switch algorithm {
	case "sha256", "sha384", "sha512":
		if len(decodedDigest)*8 != algorithmBitSize[algorithm] {
			return "", fmt.Errorf("image digest %s:%s has the wrong length", algorithm, digest)
		}
	default:
		return "", fmt.Errorf("unsupported image digest algorithm %q", algorithm)
	}
	return algorithm + "-" + digest, nil
}

func isGoldenPVCReady(pvc *corev1.PersistentVolumeClaim, artifactID string) bool {
	return pvc.Annotations[RHCOSGoldenPVCReadyDataAnnotation] == "true" &&
		pvc.Annotations[RHCOSGoldenPVCArtifactIDAnnotation] == artifactID
}

func markGoldenPVCReady(
	ctx context.Context,
	infraClient client.Client,
	pvc *corev1.PersistentVolumeClaim,
	artifact *RHCOSArtifact,
	artifactID string,
) error {
	patch := client.MergeFrom(pvc.DeepCopy())
	if pvc.Annotations == nil {
		pvc.Annotations = make(map[string]string)
	}
	pvc.Annotations[RHCOSGoldenPVCReadyDataAnnotation] = "true"
	pvc.Annotations[RHCOSGoldenPVCArtifactIDAnnotation] = artifactID
	pvc.Annotations[RHCOSGoldenPVCArtifactAnnotation] = artifact.MachineImage
	pvc.Annotations[RHCOSGoldenPVCArtifactURLAnnotation] = artifact.URL
	if err := infraClient.Patch(ctx, pvc, patch); err != nil {
		return fmt.Errorf("failed to persist RHCOS golden PVC readiness: %w", err)
	}
	return nil
}

func ensureGoldenPVCSelectionRequest(
	ctx context.Context,
	c client.Client,
	oacp *controlplanev1alpha3.OpenshiftAssistedControlPlane,
	releaseID string,
) error {
	if oacp.Annotations != nil &&
		oacp.Annotations[RHCOSGoldenPVCTargetReleaseIDAnnotation] == releaseID {
		return nil
	}
	if oacp.Annotations == nil {
		oacp.Annotations = make(map[string]string)
	}
	oacp.Annotations[RHCOSGoldenPVCTargetReleaseIDAnnotation] = releaseID
	delete(oacp.Annotations, RHCOSGoldenPVCTargetNameAnnotation)
	delete(oacp.Annotations, RHCOSGoldenPVCTargetNamespaceAnnotation)
	delete(oacp.Annotations, RHCOSGoldenPVCTargetArtifactIDAnnotation)
	delete(oacp.Annotations, RHCOSGoldenPVCReadyAnnotation)
	delete(oacp.Annotations, RHCOSGoldenPVCNamespaceAnnotation)
	delete(oacp.Annotations, RHCOSGoldenPVCReadyArtifactIDAnnotation)
	delete(oacp.Annotations, RHCOSGoldenPVCReadyReleaseIDAnnotation)
	if err := c.Update(ctx, oacp); err != nil {
		return fmt.Errorf("failed to persist RHCOS release selection: %w", err)
	}
	return nil
}

func persistGoldenPVCTarget(
	ctx context.Context,
	c client.Client,
	oacp *controlplanev1alpha3.OpenshiftAssistedControlPlane,
	namespace string,
	pvcName string,
	artifactID string,
	releaseID string,
) error {
	if oacp.Annotations != nil &&
		oacp.Annotations[RHCOSGoldenPVCTargetReleaseIDAnnotation] == releaseID &&
		oacp.Annotations[RHCOSGoldenPVCTargetNameAnnotation] == pvcName &&
		oacp.Annotations[RHCOSGoldenPVCTargetNamespaceAnnotation] == namespace &&
		oacp.Annotations[RHCOSGoldenPVCTargetArtifactIDAnnotation] == artifactID {
		return nil
	}
	if oacp.Annotations == nil {
		oacp.Annotations = make(map[string]string)
	}
	oacp.Annotations[RHCOSGoldenPVCTargetReleaseIDAnnotation] = releaseID
	oacp.Annotations[RHCOSGoldenPVCTargetNameAnnotation] = pvcName
	oacp.Annotations[RHCOSGoldenPVCTargetNamespaceAnnotation] = namespace
	oacp.Annotations[RHCOSGoldenPVCTargetArtifactIDAnnotation] = artifactID
	if err := c.Update(ctx, oacp); err != nil {
		return fmt.Errorf("failed to persist target golden PVC annotation: %w", err)
	}
	return nil
}

func persistGoldenPVCAnnotation(
	ctx context.Context,
	c client.Client,
	oacp *controlplanev1alpha3.OpenshiftAssistedControlPlane,
	namespace string,
	pvcName string,
	artifactID string,
	releaseID string,
) error {
	if oacp.Annotations != nil &&
		oacp.Annotations[RHCOSGoldenPVCReadyReleaseIDAnnotation] == releaseID &&
		oacp.Annotations[RHCOSGoldenPVCReadyAnnotation] == pvcName &&
		oacp.Annotations[RHCOSGoldenPVCNamespaceAnnotation] == namespace &&
		oacp.Annotations[RHCOSGoldenPVCReadyArtifactIDAnnotation] == artifactID {
		return nil
	}
	if oacp.Annotations == nil {
		oacp.Annotations = make(map[string]string)
	}
	oacp.Annotations[RHCOSGoldenPVCReadyReleaseIDAnnotation] = releaseID
	oacp.Annotations[RHCOSGoldenPVCReadyAnnotation] = pvcName
	oacp.Annotations[RHCOSGoldenPVCNamespaceAnnotation] = namespace
	oacp.Annotations[RHCOSGoldenPVCReadyArtifactIDAnnotation] = artifactID
	if err := c.Update(ctx, oacp); err != nil {
		return fmt.Errorf("failed to persist golden PVC annotation: %w", err)
	}
	return nil
}

func IsGoldenPVCSelectionCurrent(
	oacp *controlplanev1alpha3.OpenshiftAssistedControlPlane,
	pvcName string,
	pvcNamespace string,
) bool {
	if oacp == nil || oacp.Annotations == nil {
		return false
	}
	targetName := oacp.Annotations[RHCOSGoldenPVCTargetNameAnnotation]
	targetNamespace := oacp.Annotations[RHCOSGoldenPVCTargetNamespaceAnnotation]
	targetArtifactID := oacp.Annotations[RHCOSGoldenPVCTargetArtifactIDAnnotation]
	targetReleaseID := oacp.Annotations[RHCOSGoldenPVCTargetReleaseIDAnnotation]
	readyArtifactID := oacp.Annotations[RHCOSGoldenPVCReadyArtifactIDAnnotation]
	readyReleaseID := oacp.Annotations[RHCOSGoldenPVCReadyReleaseIDAnnotation]

	return targetName != "" &&
		targetNamespace != "" &&
		targetArtifactID != "" &&
		targetReleaseID != "" &&
		pvcName == targetName &&
		pvcNamespace == targetNamespace &&
		readyArtifactID == targetArtifactID &&
		readyReleaseID == targetReleaseID
}

func ensureGoldenPVCSourceOnMachineTemplates(
	ctx context.Context,
	c client.Client,
	oacp *controlplanev1alpha3.OpenshiftAssistedControlPlane,
	infraNamespace string,
	pvcName string,
) error {
	ownerCluster, err := capiutil.GetOwnerCluster(ctx, c, oacp.ObjectMeta)
	if err != nil {
		return fmt.Errorf("failed to resolve owning Cluster for OACP %s/%s: %w", oacp.Namespace, oacp.Name, err)
	}
	if ownerCluster == nil {
		return fmt.Errorf("OACP %s/%s has no owning Cluster", oacp.Namespace, oacp.Name)
	}

	machineDeployments := &clusterv1.MachineDeploymentList{}
	if err := c.List(
		ctx,
		machineDeployments,
		client.InNamespace(oacp.Namespace),
		client.MatchingLabels{clusterv1.ClusterNameLabel: ownerCluster.Name},
	); err != nil {
		return fmt.Errorf("failed to list MachineDeployments for cluster %s: %w", ownerCluster.Name, err)
	}
	replacementNames := map[string]string{}
	for index := range machineDeployments.Items {
		machineDeployment := &machineDeployments.Items[index]
		reference := machineDeployment.Spec.Template.Spec.InfrastructureRef
		if reference.APIGroup != kubevirtInfraGroup ||
			reference.Kind != kubevirtMachineTemplateKind ||
			reference.Name == "" {
			continue
		}

		replacementName, found := replacementNames[reference.Name]
		if !found {
			replacementName, err = ensureGoldenPVCReplacementMachineTemplate(
				ctx, c, ownerCluster, oacp.Namespace, reference.Name, infraNamespace, pvcName,
			)
			if err != nil {
				return err
			}
			replacementNames[reference.Name] = replacementName
		}

		if machineDeployment.Spec.Template.Spec.InfrastructureRef.Name == replacementName {
			continue
		}
		patch := client.MergeFrom(machineDeployment.DeepCopy())
		machineDeployment.Spec.Template.Spec.InfrastructureRef.Name = replacementName
		if err := c.Patch(ctx, machineDeployment, patch); err != nil {
			return fmt.Errorf(
				"failed to point MachineDeployment %s/%s at RHCOS golden PVC machine template %s/%s: %w",
				oacp.Namespace, machineDeployment.Name, oacp.Namespace, replacementName, err,
			)
		}
	}
	return nil
}

func ensureGoldenPVCReplacementMachineTemplate(
	ctx context.Context,
	c client.Client,
	ownerCluster *clusterv1.Cluster,
	namespace string,
	templateName string,
	infraNamespace string,
	pvcName string,
) (string, error) {
	template := &unstructured.Unstructured{}
	template.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   kubevirtInfraGroup,
		Version: kubevirtMachineTemplateVersion,
		Kind:    kubevirtMachineTemplateKind,
	})
	if err := c.Get(ctx, client.ObjectKey{Name: templateName, Namespace: namespace}, template); err != nil {
		return "", fmt.Errorf("failed to get KubeVirt machine template %s/%s: %w", namespace, templateName, err)
	}

	updated := template.DeepCopy()
	if err := SetGoldenPVCSourceOnMachineTemplate(updated, infraNamespace, pvcName); err != nil {
		return "", fmt.Errorf("failed to select RHCOS golden PVC on machine template %s/%s: %w", namespace, templateName, err)
	}
	if reflect.DeepEqual(template.Object["spec"], updated.Object["spec"]) {
		return templateName, nil
	}

	replacementName := replacementMachineTemplateName(templateName, pvcName)
	existing := &unstructured.Unstructured{}
	existing.SetGroupVersionKind(template.GroupVersionKind())
	err := c.Get(ctx, client.ObjectKey{Name: replacementName, Namespace: namespace}, existing)
	if err == nil {
		expected := existing.DeepCopy()
		if err := SetGoldenPVCSourceOnMachineTemplate(expected, infraNamespace, pvcName); err != nil {
			return "", fmt.Errorf("failed to validate RHCOS golden PVC machine template %s/%s: %w", namespace, replacementName, err)
		}
		if !reflect.DeepEqual(existing.Object["spec"], expected.Object["spec"]) {
			return "", fmt.Errorf(
				"RHCOS golden PVC machine template %s/%s does not match the requested PVC %s/%s",
				namespace, replacementName, infraNamespace, pvcName,
			)
		}
		return replacementName, nil
	}
	if !errors.IsNotFound(err) {
		return "", fmt.Errorf("failed to check RHCOS golden PVC machine template %s/%s: %w", namespace, replacementName, err)
	}

	replacement := &unstructured.Unstructured{Object: map[string]interface{}{
		"spec": updated.Object["spec"],
	}}
	replacement.SetGroupVersionKind(template.GroupVersionKind())
	replacement.SetName(replacementName)
	replacement.SetNamespace(namespace)
	replacement.SetLabels(template.GetLabels())
	replacement.SetAnnotations(template.GetAnnotations())
	replacement.SetOwnerReferences([]metav1.OwnerReference{{
		APIVersion: clusterv1.GroupVersion.String(),
		Kind:       "Cluster",
		Name:       ownerCluster.Name,
		UID:        ownerCluster.UID,
	}})
	if err := c.Create(ctx, replacement); err != nil {
		if errors.IsAlreadyExists(err) {
			if getErr := c.Get(ctx, client.ObjectKey{
				Name: replacementName, Namespace: namespace,
			}, existing); getErr != nil {
				return "", fmt.Errorf("failed to check RHCOS golden PVC machine template %s/%s: %w", namespace, replacementName, getErr)
			}
			expected := existing.DeepCopy()
			if setErr := SetGoldenPVCSourceOnMachineTemplate(expected, infraNamespace, pvcName); setErr != nil {
				return "", fmt.Errorf("failed to validate RHCOS golden PVC machine template %s/%s: %w", namespace, replacementName, setErr)
			}
			if !reflect.DeepEqual(existing.Object["spec"], expected.Object["spec"]) {
				return "", fmt.Errorf(
					"RHCOS golden PVC machine template %s/%s does not match the requested PVC %s/%s",
					namespace, replacementName, infraNamespace, pvcName,
				)
			}
			return replacementName, nil
		}
		return "", fmt.Errorf("failed to create RHCOS golden PVC machine template %s/%s: %w", namespace, replacementName, err)
	}
	return replacementName, nil
}

func replacementMachineTemplateName(templateName, pvcName string) string {
	suffix := shortResourceKey(templateName + "\x00" + pvcName)
	prefix := templateName
	maxPrefixLength := 253 - len(suffix) - 1
	if len(prefix) > maxPrefixLength {
		prefix = prefix[:maxPrefixLength]
	}
	return prefix + "-" + suffix
}

// isJobFailureCooldownElapsed checks whether enough time has passed since
// the last recorded Job failure to allow a retry.
func isJobFailureCooldownElapsed(oacp *controlplanev1alpha3.OpenshiftAssistedControlPlane) bool {
	if oacp.Annotations == nil {
		return true
	}
	lastFailure := oacp.Annotations[jobFailedCooldownAnnotation]
	if lastFailure == "" {
		return true
	}
	t, err := time.Parse(time.RFC3339, lastFailure)
	if err != nil {
		return true
	}
	return time.Since(t) > jobFailedCooldown
}

func setJobFailureCooldown(oacp *controlplanev1alpha3.OpenshiftAssistedControlPlane) {
	if oacp.Annotations == nil {
		oacp.Annotations = make(map[string]string)
	}
	oacp.Annotations[jobFailedCooldownAnnotation] = time.Now().UTC().Format(time.RFC3339)
}

// ResolveCDIImporterImage dynamically resolves the CDI importer image from the
// running CDI deployment. The CDI importer has qemu-img which is needed for
// qcow2-to-raw conversion. CNV (and therefore CDI) is a prerequisite for
// KubeVirt VM provisioning.
func ResolveCDIImporterImage(ctx context.Context, c client.Client) (string, error) {
	deploy := &appsv1.Deployment{}
	if err := c.Get(ctx, client.ObjectKey{Name: cdiDeploymentName, Namespace: cdiDeploymentNamespace}, deploy); err != nil {
		return "", fmt.Errorf("CDI deployment %s/%s not found: %w", cdiDeploymentNamespace, cdiDeploymentName, err)
	}
	for _, container := range deploy.Spec.Template.Spec.Containers {
		for _, env := range container.Env {
			if env.Name == cdiImporterImageEnvVar && env.Value != "" {
				return env.Value, nil
			}
		}
	}
	return "", fmt.Errorf("%s env var not found in CDI deployment %s/%s", cdiImporterImageEnvVar, cdiDeploymentNamespace, cdiDeploymentName)
}

func resolveRHCOSImportImage(ctx context.Context, infraClient, localClient client.Client) (string, error) {
	var resolveErrs []error
	clients := []client.Client{infraClient}
	if localClient != nil && localClient != infraClient {
		clients = append(clients, localClient)
	}

	for _, candidateClient := range clients {
		importImage, err := ResolveCDIImporterImage(ctx, candidateClient)
		if err == nil {
			if candidateClient != infraClient {
				ctrl.LoggerFrom(ctx).Info(
					"using the management cluster's CDI importer image after infra discovery failed",
					"error", resolveErrs[0],
				)
			}
			return importImage, nil
		}
		resolveErrs = append(resolveErrs, err)
	}

	fallbackImage := strings.TrimSpace(os.Getenv(RelatedImageCDIImporterEnvVar))
	if fallbackImage == "" {
		if len(resolveErrs) == 1 {
			return "", fmt.Errorf("infra cluster: %w", resolveErrs[0])
		}
		return "", fmt.Errorf(
			"infra cluster: %w; management cluster: %w",
			resolveErrs[0], resolveErrs[len(resolveErrs)-1],
		)
	}

	ctrl.LoggerFrom(ctx).Info(
		"using configured CDI importer image after dynamic resolution failed",
		"envVar", RelatedImageCDIImporterEnvVar,
		"error", fmt.Errorf(
			"infra cluster: %w; management cluster: %w",
			resolveErrs[0], resolveErrs[len(resolveErrs)-1],
		),
	)
	return fallbackImage, nil
}

func buildGoldenPVC(
	name string,
	namespace string,
	artifact *RHCOSArtifact,
	artifactID string,
	oacp *controlplanev1alpha3.OpenshiftAssistedControlPlane,
) *corev1.PersistentVolumeClaim {
	volumeMode := corev1.PersistentVolumeBlock
	pvc := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
			Annotations: map[string]string{
				RHCOSGoldenPVCArtifactIDAnnotation:  artifactID,
				RHCOSGoldenPVCArtifactAnnotation:    artifact.MachineImage,
				RHCOSGoldenPVCArtifactURLAnnotation: artifact.URL,
			},
			Labels: map[string]string{
				"capoa.openshift.io/cluster-name": oacp.Name,
			},
		},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			VolumeMode:  &volumeMode,
			Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{
					corev1.ResourceStorage: resource.MustParse(RHCOSGoldenPVCDefaultSize),
				},
			},
		},
	}

	if oacp.Spec.Config.CSIDriver != nil && oacp.Spec.Config.CSIDriver.InfraStorageClass != "" {
		pvc.Spec.StorageClassName = ptr.To(oacp.Spec.Config.CSIDriver.InfraStorageClass)
	}

	return pvc
}

func buildRHCOSImportJob(name, namespace, pvcName, artifactID, rhcosURL, jobImage string) *batchv1.Job {
	// The RHCOS kubevirt ociarchive is ~1GB compressed. The script extracts
	// the qcow2 disk from the OCI layer and converts it to raw format using
	// qemu-img (available in the CDI importer image, resolved dynamically from
	// the running CNV installation). Block PVCs require raw format because
	// KubeVirt mounts them with driver type='raw'.
	// Note: CDI importer image has sh (not bash), curl, tar, sed, grep, qemu-img
	// but NOT jq, python3, or bash.
	script := `#!/bin/sh
set -eu

WORKDIR=$(mktemp -d)
EXTRACT_DIR=""
trap 'rm -rf "$WORKDIR" "$EXTRACT_DIR" 2>/dev/null' EXIT
cd "$WORKDIR"

echo "Downloading ociarchive from $RHCOS_URL..."
curl -fsSL --retry 3 --retry-delay 5 "$RHCOS_URL" -o rhcos.ociarchive
echo "Download complete"

echo "Extracting ociarchive..."
tar xf rhcos.ociarchive
rm -f rhcos.ociarchive

if [ ! -f index.json ]; then
  echo "ERROR: Not a valid OCI archive" >&2
  exit 1
fi

echo "Parsing OCI layout..."
# Extract the first manifest digest from "manifests" array in index.json.
# OCI index.json has a top-level "manifests" array; we grep for "digest" lines
# only after seeing "manifests", taking the first match.
MANIFEST_DIGEST=$(sed -n '/"manifests"/,/\]/{ s/.*"digest"[[:space:]]*:[[:space:]]*"sha256:\([a-f0-9]*\)".*/\1/p; }' index.json | head -1)
if [ -z "$MANIFEST_DIGEST" ]; then
  echo "ERROR: Could not parse manifest digest from index.json" >&2
  cat index.json >&2
  exit 1
fi
MANIFEST_PATH="blobs/sha256/$MANIFEST_DIGEST"

# Extract the last layer digest from the "layers" array in the manifest.
# The disk layer is typically the last (or only) layer in RHCOS ociarchives.
LAYER_DIGEST=$(sed -n '/"layers"/,/\]/{ s/.*"digest"[[:space:]]*:[[:space:]]*"sha256:\([a-f0-9]*\)".*/\1/p; }' "$MANIFEST_PATH" | tail -1)
if [ -z "$LAYER_DIGEST" ]; then
  echo "ERROR: Could not parse layer digest from manifest" >&2
  cat "$MANIFEST_PATH" >&2
  exit 1
fi
LAYER_PATH="blobs/sha256/$LAYER_DIGEST"
echo "  manifest=$MANIFEST_DIGEST"
echo "  layer=$LAYER_DIGEST"

echo "Extracting disk from layer..."
EXTRACT_DIR=$(mktemp -d)
gunzip -c "$LAYER_PATH" | tar -xf - -C "$EXTRACT_DIR"

DISK_FILE=$(find "$EXTRACT_DIR" -type f \( -name "*.qcow2" -o -name "*.raw" -o -name "*.img" \) | head -1)
if [ -z "$DISK_FILE" ]; then
  echo "ERROR: No disk file found in layer" >&2
  exit 1
fi
echo "  disk=$DISK_FILE"

echo "Converting disk to raw on block device /dev/disk..."
qemu-img convert -O raw -t none "$DISK_FILE" /dev/disk

echo "Disk write complete."
`

	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
			Annotations: map[string]string{
				RHCOSJobArtifactIDAnnotation: artifactID,
				RHCOSJobTargetPVCAnnotation:  pvcName,
			},
		},
		Spec: batchv1.JobSpec{
			BackoffLimit:            ptr.To[int32](2),
			TTLSecondsAfterFinished: ptr.To(jobTTLSeconds),
			ActiveDeadlineSeconds:   ptr.To[int64](3600),
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					RestartPolicy: corev1.RestartPolicyOnFailure,
					Containers: []corev1.Container{
						{
							Name:    "import-rhcos",
							Image:   jobImage,
							Command: []string{"/bin/sh", "-c", script},
							Env: []corev1.EnvVar{
								{Name: "RHCOS_URL", Value: rhcosURL},
							},
							VolumeDevices: []corev1.VolumeDevice{
								{Name: "disk", DevicePath: "/dev/disk"},
							},
							Resources: corev1.ResourceRequirements{
								Requests: corev1.ResourceList{
									corev1.ResourceCPU:              resource.MustParse("500m"),
									corev1.ResourceMemory:           resource.MustParse("512Mi"),
									corev1.ResourceEphemeralStorage: resource.MustParse("4Gi"),
								},
								Limits: corev1.ResourceList{
									corev1.ResourceMemory: resource.MustParse("2Gi"),
								},
							},
						},
					},
					Volumes: []corev1.Volume{
						{
							Name: "disk",
							VolumeSource: corev1.VolumeSource{
								PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
									ClaimName: pvcName,
								},
							},
						},
					},
				},
			},
		},
	}
}

// ensureRHCOSArtifactResolved resolves the exact machine-os-images reference and
// RHCOS KubeVirt ociarchive URL from a release payload. The result is cached by
// release-image identity so later z-streams cannot reuse an earlier payload's URL.
func ensureRHCOSArtifactResolved(
	ctx context.Context,
	c client.Client,
	namespace string,
	releaseID string,
	releaseImage string,
	pullSecretName string,
	resolvedCliImage string,
) (*RHCOSArtifact, error) {
	log := ctrl.LoggerFrom(ctx)

	cmName := rhcosURLConfigMapName(releaseID)
	cm := &corev1.ConfigMap{}
	if err := c.Get(ctx, client.ObjectKey{Name: cmName, Namespace: namespace}, cm); err == nil {
		artifact := &RHCOSArtifact{
			MachineImage: cm.Data[RHCOSMachineImageConfigMapKey],
			URL:          cm.Data[RHCOSURLConfigMapKey],
		}
		if artifact.MachineImage != "" && artifact.URL != "" {
			return artifact, nil
		}
	} else if !errors.IsNotFound(err) {
		return nil, fmt.Errorf("failed to check RHCOS artifact ConfigMap: %w", err)
	}

	jobName := rhcosURLResolveJobName(releaseID)
	existingJob := &batchv1.Job{}
	err := c.Get(ctx, client.ObjectKey{Name: jobName, Namespace: namespace}, existingJob)
	if err == nil {
		if existingJob.Status.Succeeded > 0 {
			artifact, logErr := ReadRHCOSArtifactFromJobPod(ctx, c, jobName, namespace)
			if logErr != nil || artifact == nil {
				log.Info("RHCOS artifact Job completed but result could not be read, deleting for retry", "error", logErr)
				if err := c.Delete(ctx, existingJob, client.PropagationPolicy(metav1.DeletePropagationBackground)); err != nil && !errors.IsNotFound(err) {
					return nil, fmt.Errorf("failed to delete invalid RHCOS artifact Job: %w", err)
				}
				return nil, nil
			}
			newCM := &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Name: cmName, Namespace: namespace},
				Data: map[string]string{
					RHCOSMachineImageConfigMapKey: artifact.MachineImage,
					RHCOSURLConfigMapKey:          artifact.URL,
				},
			}
			if createErr := c.Create(ctx, newCM); createErr != nil && !errors.IsAlreadyExists(createErr) {
				return nil, fmt.Errorf("failed to create RHCOS artifact ConfigMap: %w", createErr)
			}
			log.Info("resolved RHCOS artifact from release payload", "machineImage", artifact.MachineImage, "url", artifact.URL)
			return artifact, nil
		}
		if existingJob.Status.Failed > 0 {
			log.Info("RHCOS artifact resolution Job failed, deleting for retry", "job", jobName)
			if err := c.Delete(ctx, existingJob, client.PropagationPolicy(metav1.DeletePropagationBackground)); err != nil && !errors.IsNotFound(err) {
				return nil, fmt.Errorf("failed to delete failed RHCOS artifact Job: %w", err)
			}
			return nil, nil
		}
		log.V(1).Info("RHCOS artifact resolution Job still running", "job", jobName)
		return nil, nil
	}
	if !errors.IsNotFound(err) {
		return nil, fmt.Errorf("failed to check RHCOS artifact Job: %w", err)
	}

	job := buildRHCOSURLResolveJob(
		jobName, namespace, releaseID, releaseImage, pullSecretName, GetJobImage(resolvedCliImage),
	)
	if err := c.Create(ctx, job); err != nil {
		if errors.IsAlreadyExists(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to create RHCOS artifact resolve Job: %w", err)
	}
	log.Info("created RHCOS artifact resolution Job", "job", jobName)
	return nil, nil
}

func ReadRHCOSArtifactFromJobPod(ctx context.Context, c client.Client, jobName, namespace string) (*RHCOSArtifact, error) {
	pods := &corev1.PodList{}
	if err := c.List(ctx, pods, client.InNamespace(namespace), client.MatchingLabels{"job-name": jobName}); err != nil {
		return nil, err
	}
	for _, pod := range pods.Items {
		if pod.Status.Phase != corev1.PodSucceeded {
			continue
		}
		for _, containerStatus := range pod.Status.ContainerStatuses {
			if containerStatus.State.Terminated == nil || containerStatus.State.Terminated.Message == "" {
				continue
			}
			artifact := &RHCOSArtifact{}
			message := strings.TrimSpace(containerStatus.State.Terminated.Message)
			if err := json.Unmarshal([]byte(message), artifact); err != nil {
				return nil, fmt.Errorf("invalid RHCOS artifact result in pod %s: %w", pod.Name, err)
			}
			if artifact.MachineImage != "" && artifact.URL != "" {
				return artifact, nil
			}
		}
	}
	return nil, fmt.Errorf("no completed pod with a valid RHCOS artifact found for job %s", jobName)
}

func buildRHCOSURLResolveJob(name, namespace, releaseID, releaseImage, pullSecretName, jobImage string) *batchv1.Job {
	script := `#!/bin/bash
set -euo pipefail

ERRTMP=$(mktemp)
MOS_IMAGE=$(oc adm release info "$RELEASE_IMAGE" --image-for=machine-os-images --registry-config=/pull-secret/.dockerconfigjson 2>"$ERRTMP" || true)
if [ -z "$MOS_IMAGE" ]; then
  echo "ERROR: Could not find machine-os-images in release payload" >&2
  cat "$ERRTMP" >&2
  rm -f "$ERRTMP"
  exit 1
fi
rm -f "$ERRTMP"

TMPDIR=$(mktemp -d)
trap 'rm -rf "$TMPDIR"' EXIT
oc image extract "$MOS_IMAGE" --path /coreos/coreos-stream.json:"$TMPDIR" --registry-config=/pull-secret/.dockerconfigjson

URL=$(jq -r '.architectures.x86_64.artifacts.kubevirt.formats.ociarchive.disk.location' "$TMPDIR/coreos-stream.json")
if [ -z "$URL" ] || [ "$URL" = "null" ]; then
  echo "ERROR: RHCOS kubevirt ociarchive URL not found in coreos-stream.json" >&2
  jq '.architectures.x86_64.artifacts | keys' "$TMPDIR/coreos-stream.json" >&2
  exit 1
fi

ARTIFACT=$(jq -n --arg machineImage "$MOS_IMAGE" --arg url "$URL" '{machineImage:$machineImage,url:$url}')
echo "$ARTIFACT" > /dev/termination-log
echo "Resolved: $URL"
`
	job := buildPullSecretJob(name, namespace, releaseImage, pullSecretName, jobImage, script, "resolve-url",
		corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("100m"), corev1.ResourceMemory: resource.MustParse("256Mi")},
		corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("512Mi")},
	)
	job.Annotations = map[string]string{RHCOSJobReleaseIdentityAnnotation: releaseID}
	return job
}

// buildPullSecretJob creates a Job that runs a script with access to the release
// image env var and a mounted pull secret. Used by both URL resolution and CLI
// image resolution Jobs.
func buildPullSecretJob(name, namespace, releaseImage, pullSecretName, jobImage, script, containerName string, requests, limits corev1.ResourceList) *batchv1.Job {
	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
		},
		Spec: batchv1.JobSpec{
			BackoffLimit:            ptr.To[int32](3),
			TTLSecondsAfterFinished: ptr.To(jobTTLSeconds),
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					RestartPolicy: corev1.RestartPolicyOnFailure,
					Containers: []corev1.Container{
						{
							Name:    containerName,
							Image:   jobImage,
							Command: []string{"/bin/bash", "-c", script},
							Env: []corev1.EnvVar{
								{Name: "RELEASE_IMAGE", Value: releaseImage},
							},
							VolumeMounts: []corev1.VolumeMount{
								{Name: "pull-secret", MountPath: "/pull-secret", ReadOnly: true},
							},
							Resources: corev1.ResourceRequirements{
								Requests: requests,
								Limits:   limits,
							},
						},
					},
					Volumes: []corev1.Volume{
						{
							Name: "pull-secret",
							VolumeSource: corev1.VolumeSource{
								Secret: &corev1.SecretVolumeSource{
									SecretName: pullSecretName,
								},
							},
						},
					},
				},
			},
		},
	}
}

func SetGoldenPVCSource(infraMachine *unstructured.Unstructured, pvcNamespace, pvcName string) error {
	if infraMachine == nil {
		return fmt.Errorf("infrastructure machine is nil")
	}
	return setGoldenPVCSource(
		infraMachine.Object,
		"KubeVirt infrastructure machine",
		pvcNamespace,
		pvcName,
		"spec", "virtualMachineTemplate", "spec", "dataVolumeTemplates",
	)
}

func SetGoldenPVCSourceOnMachineTemplate(machineTemplate *unstructured.Unstructured, pvcNamespace, pvcName string) error {
	if machineTemplate == nil {
		return fmt.Errorf("KubeVirt machine template is nil")
	}
	return setGoldenPVCSource(
		machineTemplate.Object,
		"KubeVirt machine template",
		pvcNamespace,
		pvcName,
		"spec", "template", "spec", "virtualMachineTemplate", "spec", "dataVolumeTemplates",
	)
}

func setGoldenPVCSource(
	object map[string]interface{},
	description string,
	pvcNamespace string,
	pvcName string,
	dataVolumeTemplatesPath ...string,
) error {
	if pvcNamespace == "" {
		return fmt.Errorf("RHCOS golden PVC namespace is empty")
	}
	if pvcName == "" {
		return fmt.Errorf("RHCOS golden PVC name is empty")
	}

	dataVolumeTemplates, found, err := unstructured.NestedSlice(
		object, dataVolumeTemplatesPath...,
	)
	if err != nil {
		return fmt.Errorf("failed to read KubeVirt DataVolume templates: %w", err)
	}
	if !found || len(dataVolumeTemplates) == 0 {
		return fmt.Errorf("%s has no DataVolume templates", description)
	}

	goldenSourceCount := 0
	for index, templateValue := range dataVolumeTemplates {
		template, ok := templateValue.(map[string]interface{})
		if !ok {
			return fmt.Errorf("DataVolume template at index %d is not an object", index)
		}
		sourcePVC, found, err := unstructured.NestedMap(template, "spec", "source", "pvc")
		if err != nil {
			return fmt.Errorf("failed to read DataVolume PVC source at index %d: %w", index, err)
		}
		if !found {
			continue
		}
		sourceName, _, err := unstructured.NestedString(sourcePVC, "name")
		if err != nil {
			return fmt.Errorf("failed to read DataVolume source PVC name at index %d: %w", index, err)
		}
		if !strings.HasPrefix(sourceName, RHCOSGoldenPVCNamePrefix) {
			continue
		}
		goldenSourceCount++
		if err := unstructured.SetNestedField(template, pvcName, "spec", "source", "pvc", "name"); err != nil {
			return fmt.Errorf("failed to set DataVolume source PVC name at index %d: %w", index, err)
		}
		if err := unstructured.SetNestedField(template, pvcNamespace, "spec", "source", "pvc", "namespace"); err != nil {
			return fmt.Errorf("failed to set DataVolume source PVC namespace at index %d: %w", index, err)
		}
		dataVolumeTemplates[index] = template
	}
	if goldenSourceCount == 0 {
		return fmt.Errorf("%s has no RHCOS golden PVC source", description)
	}
	if goldenSourceCount > 1 {
		return fmt.Errorf("%s has %d RHCOS golden PVC sources; expected one", description, goldenSourceCount)
	}
	if err := unstructured.SetNestedSlice(
		object, dataVolumeTemplates, dataVolumeTemplatesPath...,
	); err != nil {
		return fmt.Errorf("failed to write KubeVirt DataVolume templates: %w", err)
	}
	return nil
}

// extractMajorMinor returns "X.Y" from a version string like "4.20.24" or "4.20".
func extractMajorMinor(version string) string {
	parts := strings.SplitN(version, ".", 3)
	if len(parts) < 2 {
		return ""
	}
	return parts[0] + "." + parts[1]
}
