package v1alpha3

import clusterv1beta2 "sigs.k8s.io/cluster-api/api/core/v1beta2"

const (
	// ControlPlaneAvailableCondition documents that the OpenshiftAssistedControlPlane is available.
	ControlPlaneAvailableCondition clusterv1beta2.ConditionType = "Available"

	// KubeconfigAvailableCondition documents that the kubeconfig for the workload cluster is available.
	KubeconfigAvailableCondition clusterv1beta2.ConditionType = "KubeconfigAvailable"

	// UpgradeCompletedCondition documents whether an upgrade ran successfully
	UpgradeCompletedCondition clusterv1beta2.ConditionType = "UpgradeCompleted"

	// UpgradeAvailableCondition documents whether an upgrade is available
	UpgradeAvailableCondition clusterv1beta2.ConditionType = "UpgradeAvailable"

	// MachinesCreatedCondition documents that the machines controlled by the OpenshiftAssistedControlPlane are created.
	// When this condition is false, it indicates that there was an error when cloning the infrastructure/bootstrap template or
	// when generating the machine object.
	MachinesCreatedCondition clusterv1beta2.ConditionType = "MachinesCreated"

	// KubernetesVersionAvailableCondition documents that the Kubernetes version could be extracted from the OpenShift version.
	KubernetesVersionAvailableCondition clusterv1beta2.ConditionType = "KubernetesVersionAvailable"

	// ControlPlaneInstallingReason (Severity=Info) documents that the OpenshiftAssistedControlPlane is installing.
	ControlPlaneInstallingReason = "ControlPlaneInstalling"

	// KubernetesVersionUnavailableFailedReason (Severity=Warning) documents that the Kubernetes version could not be extracted
	// from the OpenShift version.
	KubernetesVersionUnavailableFailedReason = "KubernetesVersionUnavailable"

	// KubeconfigUnavailableFailedReason (Severity=Info) documents that the workload cluster kubeconfig is not yet available.
	KubeconfigUnavailableFailedReason = "KubeconfigUnavailable"

	// UpgradeInProgressReason (Severity=Info) documents that an upgrade is in progress.
	UpgradeInProgressReason = "UpgradeInProgress"

	// UpgradeFailedReason (Severity=Error) documents that an upgrade has failed.
	UpgradeFailedReason = "UpgradeFailed"

	// ExternalUpgradeBlockedReason (Severity=Warning) documents that an external
	// upgrade attempt was detected and reverted by the controller.
	ExternalUpgradeBlockedReason = "ExternalUpgradeBlocked"

	// VersionDriftDetectedReason (Severity=Warning) documents that the tenant cluster
	// version differs from spec.distributionVersion due to an external upgrade.
	VersionDriftDetectedReason = "VersionDriftDetected"

	// UpgradeImageUnavailableReason (Severity=Error) documents whether an upgrade image is available
	UpgradeImageUnavailableReason = "UpgradeImageUnavailable"

	// InfrastructureTemplateCloningFailedReason (Severity=Error) documents an OpenshiftAssistedControlPlane failing to
	// clone the infrastructure template.
	InfrastructureTemplateCloningFailedReason = "InfrastructureTemplateCloningFailed"

	// BootstrapTemplateCloningFailedReason (Severity=Error) documents an OpenshiftAssistedControlPlane failing to
	// clone the bootstrap template.
	BootstrapTemplateCloningFailedReason = "BootstrapTemplateCloningFailed"

	// MachineGenerationFailedReason (Severity=Error) documents an OpenshiftAssistedControlPlane failing to
	// generate a machine object.
	MachineGenerationFailedReason = "MachineGenerationFailed"

	// KubeVirtAPIServiceUnavailableReason (Severity=Info) documents that CAPOA is waiting for the
	// KubeVirt API service before creating control-plane machines.
	KubeVirtAPIServiceUnavailableReason = "KubeVirtAPIServiceUnavailable"

	// RHCOSGoldenPVCNotReadyReason (Severity=Info) documents that CAPOA is waiting for the
	// current release's RHCOS golden PVC to finish importing.
	RHCOSGoldenPVCNotReadyReason = "RHCOSGoldenPVCNotReady"

	// EtcdClusterHealthyCondition documents the health of the etcd cluster managed by the control plane.
	EtcdClusterHealthyCondition clusterv1beta2.ConditionType = "EtcdClusterHealthy"

	// EtcdOrphanMembersDetectedReason documents that orphaned etcd members were detected
	// but cannot be removed because provisioning machines exist.
	EtcdOrphanMembersDetectedReason = "EtcdOrphanMembersDetected"

	// EtcdPeerURLMismatchReason documents that an etcd member peer URL no longer
	// matches its KubeVirt pod-network node IP.
	EtcdPeerURLMismatchReason = "EtcdPeerURLMismatch"

	// EtcdMemberReplacementPendingReason documents that CAPOA is replacing a
	// control-plane Machine whose etcd member can no longer use its pod-network address.
	EtcdMemberReplacementPendingReason = "EtcdMemberReplacementPending"
)
