// Copyright 2024 PingCAP, Inc.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package v1alpha1

import (
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	meta "github.com/pingcap/tidb-operator/api/v2/meta/v1alpha1"
)

const (
	// CondVolumeCapacityExceedsRequest reports excess allocated capacity, a normal steady state.
	CondVolumeCapacityExceedsRequest   = "VolumeCapacityExceedsRequest"
	ReasonCapacityExceedsRequest       = "CapacityExceedsRequest"
	ReasonCapacityDoesNotExceedRequest = "CapacityDoesNotExceedRequest"
	ReasonCapacityUnknown              = "CapacityUnknown"
	ReasonNoVolumes                    = "NoVolumes"
)

const (
	// CondSuspended is a condition to display whether the group or instance is suspended
	CondSuspended     = "Suspended"
	ReasonSuspended   = "Suspended"
	ReasonSuspending  = "Suspending"
	ReasonUnsuspended = "Unsuspended"
)

const (
	CondModeSwitching = "ModeSwitching"

	ReasonWaitingForSinglePDGroup = "WaitingForSinglePDGroup"
	ReasonWaitingForTSOGroup      = "WaitingForTSOGroup"
	ReasonWaitingForTSOGroupReady = "WaitingForTSOGroupReady"
	ReasonWaitingForTSOPrimary    = "WaitingForTSOPrimary"
	ReasonSwitchingPDInstances    = "SwitchingPDInstances"
	ReasonModeSwitchComplete      = "ModeSwitchComplete"
	ReasonModeSwitchNotNeeded     = "ModeSwitchNotNeeded"

	CondPDMSProtected             = "PDMSProtected"
	ReasonBlockedByPDMSMode       = "BlockedByPDMSMode"
	ReasonPDMSProtectionNotNeeded = "PDMSProtectionNotNeeded"
)

const (
	ReasonUnknown = "Unknown"
	// Ready means all managed resources are ready.
	// NOTE: It does not mean all managed resources are up to date.
	//
	// condition
	CondRunning = "Running"
	CondReady   = "Ready"

	// reason for both
	ReasonReady   = CondReady
	ReasonRunning = CondRunning
	// reason for group
	ReasonNotAllInstancesReady = "NotAllInstancesReady"
	// reason for instance
	ReasonPodNotCreated      = "PodNotCreated"
	ReasonPodNotReady        = "PodNotReady"
	ReasonPodNotRunning      = "PodNotRunning"
	ReasonPodTerminating     = "PodTerminating"
	ReasonInstanceNotHealthy = "InstanceNotHealthy"

	// Synced means all specs of managed resources are up to date and
	// nothing need to do in controller but only status updation.
	CondSynced = "Synced"
	// reason for both
	ReasonSynced = CondSynced
	// reason for group
	ReasonNotAllInstancesUpToDate = "NotAllInstancesUpToDate"
	// reason for instance
	ReasonPodNotUpToDate    = "PodNotUpToDate"
	ReasonPodNotDeleted     = "PodNotDeleted"
	ReasonConfigNotReloaded = "ConfigNotReloaded"

	// Deprecated: not used anymore
	ReasonUnready  = "Unready"
	ReasonUnsynced = "Unsynced"
)

const (
	// CondConfigReloaded indicates whether the running instance has confirmed
	// the latest configuration when config hot reload is enabled.
	CondConfigReloaded = "ConfigReloaded"
)

const (
	// StoreOfflinedConditionType represents if the store complete the offline.
	StoreOfflinedConditionType = "Offlined"
)

const (
	// ReasonOfflineProcessing means the store is being offlined.
	ReasonOfflineProcessing = "Processing"
	// ReasonOfflineCanceling means the store is being offlined.
	ReasonOfflineCanceling = "Canceling"
	// ReasonOfflineCompleted means the store has been successfully offlined and removed from PD.
	ReasonOfflineCompleted = "Completed"

	// ReasonOfflineFailed means the offline operation failed.
	// Deprecated: cannot indicate its delete failure or cancel failure
	ReasonOfflineFailed = "Failed"
)

// TODO(liubo02): move to meta
const (
	// KeyPrefix defines key prefix of well known labels and annotations
	KeyPrefix = "pingcap.com/"

	// LabelKeyManagedBy means resources are managed by tidb operator
	LabelKeyManagedBy         = KeyPrefix + "managed-by"
	LabelValManagedByOperator = "tidb-operator"

	// LabelKeyCluster means which tidb cluster the resource belongs to
	LabelKeyCluster = KeyPrefix + "cluster"
	// LabelKeyComponent means the component of the resource
	LabelKeyComponent = KeyPrefix + "component"
	// LabelKeyGroup means the component group of the resource
	LabelKeyGroup = KeyPrefix + "group"
	// LabelKeyInstance means the instance of the resource
	LabelKeyInstance = KeyPrefix + "instance"
	// LabelKeyName means the name of the resource
	LabelKeyName = KeyPrefix + "name"

	// LabelKeyPodSpecHash is the hash of the pod spec.
	LabelKeyPodSpecHash = KeyPrefix + "pod-spec-hash"

	// LabelKeyInstanceRevisionHash is the revision hash of the instance
	LabelKeyInstanceRevisionHash = KeyPrefix + "instance-revision-hash"

	// LabelKeyConfigHash is the hash of the user-specified config (i.e., `.Spec.Config`),
	// which will be used to determine whether the config has changed.
	// Since the tidb operator will overlay the user-specified config with some operator-managed fields,
	// if we hash the overlayed config, with the evolving TiDB Operator, the hash may change,
	// potentially triggering an unexpected rolling update.
	// Instead, we choose to hash the user-specified config,
	// and the worst case is that users expect a reboot but it doesn't happen.
	LabelKeyConfigHash = KeyPrefix + "config-hash"

	// LabelKeyVolumeName is used to distinguish different volumes, e.g. data volumes, log volumes, etc.
	// This label will be added to the PVCs created by the tidb operator.
	LabelKeyVolumeName = KeyPrefix + "volume-name"
)

const (
	// Label value for meta.LabelKeyComponent
	LabelValComponentPD              = string(meta.ComponentPD)
	LabelValComponentTiDB            = string(meta.ComponentTiDB)
	LabelValComponentTiKV            = string(meta.ComponentTiKV)
	LabelValComponentTiKVWorker      = string(meta.ComponentTiKVWorker)
	LabelValComponentTiFlash         = string(meta.ComponentTiFlash)
	LabelValComponentTiCDC           = string(meta.ComponentTiCDC)
	LabelValComponentTSO             = string(meta.ComponentTSO)
	LabelValComponentScheduling      = string(meta.ComponentScheduling)
	LabelValComponentRouter          = string(meta.ComponentRouter)
	LabelValComponentResourceManager = string(meta.ComponentResourceManager)
	LabelValComponentTiProxy         = string(meta.ComponentTiProxy)
	LabelValComponentDMMaster        = string(meta.ComponentDMMaster)
	LabelValComponentDMWorker        = string(meta.ComponentDMWorker)
	// Deprecated: use LabelValComponentScheduling
	LabelValComponentScheduler = string(meta.ComponentScheduler)

	// LabelKeyClusterID is the unique identifier of the cluster.
	// This label is used for backward compatibility with TiDB Operator v1, so it has a different prefix.
	LabelKeyClusterID = "tidb.pingcap.com/cluster-id"
	// LabelKeyMemberID is the unique identifier of a PD member.
	// This label is used for backward compatibility with TiDB Operator v1, so it has a different prefix.
	LabelKeyMemberID = "tidb.pingcap.com/member-id"
	// LabelKeyStoreID is the unique identifier of a TiKV or TiFlash store.
	// This label is used for backward compatibility with TiDB Operator v1, so it has a different prefix.
	LabelKeyStoreID = "tidb.pingcap.com/store-id"
)

const (
	// AnnoKeyRestartedAt records the time of a requested rolling restart.
	AnnoKeyRestartedAt = "pingcap.com/restartedAt"

	// AnnoKeyIgnoreDiff lists fields set by mutating webhooks on Pods.
	AnnoKeyIgnoreDiff = "pingcap.com/ignore-diff"

	// AnnoKeyPrefix defines key prefix of well known annotations
	AnnoKeyPrefix = "core.pingcap.com/"

	// all bool anno will use this val as default
	AnnoValTrue = "true"

	// means the instance is marked as deleted and will be deleted later
	AnnoKeyDeferDelete = AnnoKeyPrefix + "defer-delete"

	// AnnoKeySelectedToDelete persists the instance selected for sequential store removal.
	AnnoKeySelectedToDelete = AnnoKeyPrefix + "selected-to-delete"

	// AnnoKeyStoreLimits records original incoming store limits for restoration after scale-in cancellation.
	AnnoKeyStoreLimits = AnnoKeyPrefix + "store-limits"

	// AnnoKeyTiKVWorkerRouteDrain on a TiKVWorkerGroup asks the operator to remove the group's
	// addresses from every TiKV that uses it, even while its workers are ready.
	// The value is an opaque token, reported back in TiKV status.remoteWorkerDrains.
	// An empty value is the same as no annotation. Removing it restores the addresses.
	// It only takes effect if TiKVWorkerRouteDrain is enabled.
	AnnoKeyTiKVWorkerRouteDrain = AnnoKeyPrefix + "tikv-worker-route-drain"

	// Last instance template is recorded to check whether the pod should be restarted because of changes of instance template
	AnnoKeyLastInstanceTemplate = AnnoKeyPrefix + "last-instance-template"

	// TiProxy graceful shutdown begin time is recorded on the pod when graceful
	// shutdown starts, before MarkUnhealthy. It is the revive signal and the
	// delete-delay clock; HPA and monitoring may exclude pods carrying this annotation.
	AnnoKeyTiProxyGracefulShutdownBeginTime = AnnoKeyPrefix + "tiproxy-graceful-shutdown-begin-time"

	// TiProxy graceful shutdown delete delay controls how long operator waits before deleting a TiProxy pod
	// after it has been marked unhealthy during graceful shutdown.
	AnnoKeyTiProxyGracefulShutdownDeleteDelaySeconds = AnnoKeyPrefix + "tiproxy-graceful-shutdown-delete-delay-seconds"

	// AnnoKeyTiProxyHPAScaleIn is set when this TiProxy is taken offline by an HPA scale-in.
	// Graceful shutdown then waits until connections drain instead of the configured delete delay.
	// The wait ends after one year from the graceful-shutdown begin time, whether or not the
	// connection count could be read and whether or not it is zero.
	// GET or PUT 404/405 on the health override API uses the delete delay instead: the instance
	// stays healthy and would keep accepting connections. Deleting the object also uses the delete
	// delay. If the connection wait has already outlasted that delay, it is measured from the
	// deletion time so the remaining connections are not dropped immediately.
	AnnoKeyTiProxyHPAScaleIn = AnnoKeyPrefix + "tiproxy-hpa-scale-in"

	// TiProxy revive was abandoned because health override API is unsupported.
	// Instances carrying this annotation must not be selected by cancelOffline again.
	AnnoKeyTiProxyReviveAbandoned = AnnoKeyPrefix + "tiproxy-revive-abandoned"

	// Features is recorded to check whether the pod should be restarted because of changes of features
	AnnoKeyFeatures = AnnoKeyPrefix + "features"

	// Priority is the manually specified priority for the scale-in/update operation, the val is a non-negative integer.
	// 0 is the highest priority to be chosen to be deleted.
	// unset is the lowest priority.
	// Priority is the highest doesn't mean the instance must be chosen. For example, operator will try to ensure the topology spreading.
	// The operator also prefers instances that are not running or not ready over those with a higher priority.
	AnnoKeyPriority = AnnoKeyPrefix + "priority"
)

// ConfigUpdateStrategy represents the strategy to update configuration.
type ConfigUpdateStrategy string

const (
	// ConfigUpdateStrategyHotReload updates config without restarting.
	ConfigUpdateStrategyHotReload ConfigUpdateStrategy = "HotReload"

	// ConfigUpdateStrategyRestart performs a restart to apply changed configs.
	ConfigUpdateStrategyRestart ConfigUpdateStrategy = "Restart"
)

// ObjectMeta is defined for replacing the embedded metav1.ObjectMeta
// Now only labels and annotations are allowed
type ObjectMeta struct {
	// Name must be unique within a namespace. Is required when creating resources, although
	// some resources may allow a client to request the generation of an appropriate name
	// automatically. Name is primarily intended for creation idempotence and configuration
	// definition.
	// Cannot be updated.
	// More info: http://kubernetes.io/docs/user-guide/identifiers#names
	// +optional
	Name string `json:"name,omitempty"`
	// Map of string keys and values that can be used to organize and categorize
	// (scope and select) objects. May match selectors of replication controllers
	// and services.
	// More info: http://kubernetes.io/docs/user-guide/labels
	// +optional
	// +kubebuilder:validation:MaxProperties=512
	Labels map[string]string `json:"labels,omitempty"`

	// Annotations is an unstructured key value map stored with a resource that may be
	// set by external tools to store and retrieve arbitrary metadata. They are not
	// queryable and should be preserved when modifying objects.
	// More info: http://kubernetes.io/docs/user-guide/annotations
	// +optional
	Annotations map[string]string `json:"annotations,omitempty"`
}

// ClusterReference is a reference to cluster
// NOTE: namespace may be added into the reference in the future
type ClusterReference struct {
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="cluster name is immutable"
	// +kubebuilder:validation:Pattern=^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$
	Name string `json:"name"`
}

// Topology means the topo for scheduling
// e.g. topology.kubernetes.io/zone: us-west-1a
// It will be translated to pod.spec.nodeSelector
// IMPORTANT: Topology is immutable for an instance
// +kubebuilder:validation:MinProperties=1
type Topology map[string]string

// Overlay defines some templates of k8s native resources.
// Users can specify this field to overlay the spec of managed resources(pod, pvcs, ...).
type Overlay struct {
	Pod *PodOverlay `json:"pod,omitempty"`
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=256
	PersistentVolumeClaims []NamedPersistentVolumeClaimOverlay `json:"volumeClaims,omitempty"`
}

type PodOverlay struct {
	ObjectMeta `json:"metadata,omitempty"`
	Spec       *corev1.PodSpec `json:"spec,omitempty"`
}

type NamedPersistentVolumeClaimOverlay struct {
	Name                  string                       `json:"name"`
	PersistentVolumeClaim PersistentVolumeClaimOverlay `json:"volumeClaim"`
}

type PersistentVolumeClaimOverlay struct {
	ObjectMeta `json:"metadata,omitempty"`
	Spec       *corev1.PersistentVolumeClaimSpec `json:"spec,omitempty"`
}

type ConfigFile string

// Volume defines a persistent volume, it will be mounted at a specified root path
// A volume can be mounted for multiple different usages.
// For example, a volume can be mounted for both data and raft log.
// +kubebuilder:validation:XValidation:rule="!has(oldSelf.volumeAttributesClassName) || has(self.volumeAttributesClassName)",message="VolumeAttributesClassName cannot be changed from non-nil to nil"
type Volume struct {
	// Name is volume name.
	Name string `json:"name"`

	// Mounts defines mount infos of this volume
	// NOTE(liubo02): it cannot be a list map because the key is "type" or "mountPath" which is not supported
	// +listType=atomic
	Mounts []VolumeMount `json:"mounts"`

	// Storage defines the request size of this volume
	Storage resource.Quantity `json:"storage"`

	// StorageClassName means the storage class the volume used.
	// You can modify volumes' attributes by changing the StorageClass
	// when VolumeAttributesClass is not available.
	// Note that only newly created PV will use the new StorageClass.
	StorageClassName *string `json:"storageClassName,omitempty"`

	// VolumeAttributesClassName means the VolumeAttributesClass the volume used.
	// You can modify volumes' attributes by changing it.
	// This feature is introduced since K8s 1.29 as alpha feature and disabled by default.
	// It's only available when the feature is enabled.
	VolumeAttributesClassName *string `json:"volumeAttributesClassName,omitempty"`
}

type VolumeMount struct {
	// Type is a type of the volume mount.
	// If it's empty, the mount is treated as a custom mount without built-in semantics.
	Type VolumeMountType `json:"type,omitempty"`
	// Mount path of volume, if it's not set, use the default path of this type.
	// TODO: webhook for empty path if it's not a built-in type.
	MountPath string `json:"mountPath,omitempty"`
	// SubPath is the path of the volume's root path.
	SubPath string `json:"subPath,omitempty"`
}

type VolumeMountType string

// Port defines a listen port
type Port struct {
	Port int32 `json:"port"`
}

// SchedulePolicy defines how instances of the group schedules its pod.
type SchedulePolicy struct {
	Type         SchedulePolicyType          `json:"type"`
	EvenlySpread *SchedulePolicyEvenlySpread `json:"evenlySpread,omitempty"`
}

type SchedulePolicyType string

const (
	// This policy is defined to evenly spread all instances of a group
	// e.g. we may hope tikvs can evenly spread in 3 az
	SchedulePolicyTypeEvenlySpread = "EvenlySpread"
)

type SchedulePolicyEvenlySpread struct {
	// All instances of a group will evenly spread in different topologies
	Topologies []ScheduleTopology `json:"topologies"`
}

type ScheduleTopology struct {
	// Topology means the topo for scheduling
	Topology Topology `json:"topology"`
	// Weight defines how many pods will be scheduled to this topo
	// default is 1
	// +kubebuilder:validation:Minimum=1
	Weight *int32 `json:"weight,omitempty"`
}

// ResourceRequirements describes the compute resource requirements.
// It's simplified from corev1.ResourceRequirements to fit the most common use cases.
// This field will be translated to requests=limits for all resources.
// If users need to specify more advanced resource requirements, just try to use overlay to override it
type ResourceRequirements struct {
	CPU    *resource.Quantity `json:"cpu,omitempty"`
	Memory *resource.Quantity `json:"memory,omitempty"`
}

// CommonStatus defines common status fields for instances and groups managed by TiDB Operator.
type CommonStatus struct {
	// Conditions contain details of the current state.
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// ObservedGeneration is the most recent generation observed by the controller.
	// It's used to determine whether the controller has reconciled the latest spec.
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// ObservedClusterGeneration is the most recent generation of the referenced
	// Cluster for which the controller completed its cluster-dependent status
	// calculations.
	ObservedClusterGeneration int64 `json:"observedClusterGeneration,omitempty"`

	// CurrentRevision is the revision of the Controller that created the resource.
	CurrentRevision string `json:"currentRevision,omitempty"`

	// UpdateRevision is the revision of the Controller that should modify the resource.
	UpdateRevision string `json:"updateRevision,omitempty"`

	// CollisionCount is the count of hash collisions. The controller
	// uses this field as a collision avoidance mechanism when it needs to create the name for the
	// newest ControllerRevision.
	// +optional
	CollisionCount *int32 `json:"collisionCount,omitempty"`
}

// StoreStatus defines the common status fields for all stores.
type StoreStatus struct {
	// ID is the store id.
	ID string `json:"id,omitempty"`

	// State is the store state.
	State string `json:"state,omitempty"`
}

// GroupStatus defines the common status fields for all component groups.
type GroupStatus struct {
	// Version is the version of all instances in the group.
	// It will be same as the `spec.version` only when all instances are upgraded to the desired version.
	Version string `json:"version,omitempty"`

	// Selector is the label selector for scale subresource.
	Selector string `json:"selector"`

	// Replicas is the number of Instance created by the controller.
	Replicas int32 `json:"replicas"`

	// ReadyReplicas is the number of Instances created for this ComponentGroup with a Ready Condition.
	ReadyReplicas int32 `json:"readyReplicas"`

	// CurrentReplicas is the number of Instances created by the Group controller from the Group version
	// indicated by currentRevision.
	CurrentReplicas int32 `json:"currentReplicas"`

	// UpdatedReplicas is the number of Instances created by the Group controller from the Group version
	// indicated by updateRevision.
	UpdatedReplicas int32 `json:"updatedReplicas"`
}

type UpdateStrategy struct {
	// Config determines how the configuration change is applied to the cluster.
	// Valid values are "Restart" (by default) and "HotReload".
	// +kubebuilder:validation:Enum=Restart;HotReload
	// +kubebuilder:default="Restart"
	Config ConfigUpdateStrategy `json:"config,omitempty"`
}

// There are three types of tls configs
// - TLS: tls config for a server, it can be enabled or disabled, and can disable mtls
// - ClientTLS: tls config for a client, it can skip tls verification
// - InternalTLS: tls config for internal components. It's for both clients and servers, and enabled or disabled at the same time
type (
	// TLS defines the tls config of a server which can be disabled or enabled
	// 1. No TLS: Enabled=false(CA and CertKeyPair are not needed)
	// 2. No mTLS: Enabled=true,ClientAuth=NoCientCert(CA is not needed)
	// 3. mTLS: Enabled=true,ClientAuth=VerifyClientCertIfNeed(Both are needed)
	TLS struct {
		// Enabled means whether enable tls
		Enabled bool `json:"enabled"`

		// Defaults to VerifyClientCertIfNeed
		// +optional
		ClientAuth ClientAuthType `json:"clientAuth,omitempty"`

		// TLSSecret defines secret references for tls config
		TLSSecret `json:",inline"`
	}

	// ClientTLS defines tls config for clients
	// 1. No TLS: Enabled=false(CA and CertKeyPair are not needed)
	// 2. No mTLS: Enabled=true,Mutual=false(CA is needed)
	// 3. No mTLS and skip CA: Enabled=true,Mutual=false,InsecureSkipTLSVerify=true(CA and CertKeyPair are not needed)
	// 4. mTLS: Enabled=true,Mutual=true(Both are needed)
	// 5. mTLS and skip CA: Enabled=true,Mutual=true,InsecureSkipTLSVerify=true(CertKeyPair is needed)
	ClientTLS struct {
		// Enabled means whether enable tls
		Enabled bool `json:"enabled"`

		// Defaults to true
		// +kubebuilder:default=true
		// +optional
		Mutual bool `json:"mutual,omitempty"`

		// If true, we will skip CA verification, it means CA can be omitted
		// Defaults to false
		// +optional
		InsecureSkipTLSVerify bool `json:"insecureSkipTLSVerify,omitempty"`

		// TLSSecret defines secret references for tls config
		TLSSecret `json:",inline"`
	}

	// InternalTLS defines a tls config between components. This config of all components
	// can only be enabled or disabled at the same time.
	InternalTLS struct {
		// TLSSecret defines the secret references.
		// Now we have to ensure all CAs are same because all internal
		// components use a same CA to authenticate all servers. (e.g. TiDB uses a same CA to visit PD and TiKV)
		TLSSecret `json:",inline"`
	}

	// InternalClientTLS defines the tls config for the tidb operator to visit components. Components may want to authenticate all clients
	// by verifying their CN.
	// NOTE: This secret have to be read by the tidb operator, it may be optimized in the future to avoid reading all secrets
	// NOTE: Client cert rotation is not supported.
	InternalClientTLS struct {
		// If true, we will skip CA verification, it means CA can be omitted
		// Defaults to false
		// +optional
		InsecureSkipTLSVerify bool `json:"insecureSkipTLSVerify,omitempty"`
		// TLSSecret defines the secret references.
		// Now we have to ensure all client CAs(except tiproxy) are same because now all internal tls certs are for both client auth and server auth.
		// NOTE: if CN verification is specified in the config file, users should ensure that CN of this CertKeyPair is verfied.
		TLSSecret `json:",inline"`
	}
)

// ClientAuthType defines the auth type of the server.
// Now only two types are supported to check whether CA is needed.
// NOTE: A new type "RequireAndVerifyClientCert" may be introduced in the future to force mTLS.
// NOTE: It's not same as https://pkg.go.dev/crypto/tls#ClientAuthType
type ClientAuthType string

const (
	// NoCientCert means the server doesn't enable mtls. The CA can be omitted.
	ClientAuthTypeNoClientCert ClientAuthType = "NoClientCert"
	// VerifyClientCertIfNeed means the server needs CA to verify client certs.
	// However, the server may not verify client certs. It depends on the config of the server.
	// For example, TiDBs may not verify cert even if client auth type is VerifyClientCertIfNeed.
	ClientAuthTypeVerifyClientCertIfNeed ClientAuthType = "VerifyClientCertIfNeed"
)

// TLSSecret defines the secret references.
// CA and CertKeyPair should be allowed to be stored in different secrets
// so that we can use cert-manager(trust-manager) to rotate CAs.
// For compatibility, we keep the default behavior:
// - For Internal TLS: defaults to <groupName>-<componentName>-cluster-secret
// - For Internal Client TLS, defaults to <clusterName>-cluster-client-secret:
// - For TiDB MySQL TLS: defaults to <groupName>-tidb-server-secret
// - For TiProxy MySQL TLS: defaults to <groupName>-tiproxy-server-secret
// - For TiProxy backend TLS: defaults to <groupName>-tiproxy-tidb-secret
type TLSSecret struct {
	// CA defines the ref of the secret which contains ca.crt
	// +optional
	CA *CAReference `json:"ca,omitempty"`
	// CertKeyPair defines the ref of the secret which contains tls.crt and tls.key
	// +optional
	CertKeyPair *CertKeyPairReference `json:"certKeyPair,omitempty"`
}

// CAReference defines the reference to CA
// It may support secret and configmap, but now only secret is supported
type CAReference struct {
	// +optional
	Name string `json:"name,omitempty"`
}

// CertKeyPairReference defines the secret reference to CertKeyPair
type CertKeyPairReference struct {
	// +optional
	Name string `json:"name,omitempty"`
}

// Security defines the security config of a component
type Security struct {
	// TLS defines the tls configs of components
	TLS *ComponentTLSConfig `json:"tls,omitempty"`
}

// ComponentTLSConfig defines the tls config of a component
type ComponentTLSConfig struct {
	Cluster *InternalTLS `json:"cluster,omitempty"`
}
