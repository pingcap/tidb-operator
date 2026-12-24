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

package tasks

import (
	"maps"
	"slices"

	apiequality "k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/utils/ptr"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	metav1alpha1 "github.com/pingcap/tidb-operator/api/v2/meta/v1alpha1"
	coreutil "github.com/pingcap/tidb-operator/v2/pkg/apiutil/core/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/features"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
)

// tikvBookkeepingAnnotations are annotations written on a TiKV CR by the
// TiKV/cluster controllers themselves (via MergePatch), not by the TiKVGroup
// updater:
//
//   - AnnoKeyStoreLimits: original PD store limits saved before a scale-in
//     adjustment, restored and cleared after cancellation
//     (pkg/controllers/tikv/tasks/store_limit.go).
//   - AnnoKeySelectedToDelete: the instance persisted as selected for a
//     sequential scale-in; cleared by the TiKV controller once PD confirms
//     the offline cancellation (pkg/controllers/cluster/tasks/select_tikv.go,
//     pkg/controllers/tikv/tasks/offline.go).
//   - AnnoKeyDeferDelete: written by the updater itself when an instance is
//     being deleted. canParallelVolumeUpdate rejects such instances
//     outright; it is stripped here only as defense in depth for direct
//     callers of isVolumeResizeOrVACOnly.
//
// The updater applies the desired TiKV with server-side apply under the
// tidb-operator field manager (pkg/client/client.go), so fields owned by
// other managers/operations are not in the desired object and are preserved
// by SSA — exactly how the serial path already coexists with these
// annotations today. reloadable.convertAnnotations in
// pkg/reloadable/common.go ignores the same keys for the same reason.
//
// They are stripped from the *actual* object only, never from the desired
// one. A user who puts one of these keys into
// TiKVGroup.spec.template.annotations therefore still produces a mismatch
// and falls back to the serial path, while pre-existing bookkeeping does
// not spuriously disable parallel updates. Any other (e.g. third-party)
// label/annotation present on the instance but absent from the desired
// object also fails closed to the serial path.
var tikvBookkeepingAnnotations = []string{
	v1alpha1.AnnoKeyDeferDelete,
	v1alpha1.AnnoKeyStoreLimits,
	v1alpha1.AnnoKeySelectedToDelete,
}

// canParallelVolumeUpdate reports whether every outdated TiKV instance may
// be updated in place in parallel in a single updater run, bypassing the
// maxUnavailable=1 wait that would otherwise stop at a NotReady instance
// whose currentRevision never advances.
//
// It is deliberately much stricter than reloadable.CheckTiKV, which
// ignores Config, Server.Labels, Placement, Overlay, PreStop.Image,
// StorageClassName and more: parallelizing those changes could restart
// every healthy pod at once. This precheck only unlocks when the update
// is a pure volume storage expansion and/or VolumeAttributesClassName
// change on every outdated instance, which the TiKV controller applies
// without recreating the pod (reloadable.convertVolumes zeroes exactly
// Storage/StorageClassName/VolumeAttributesClassName for CheckTiKVPod):
// TaskPVC expands/retunes the PVC in place and TaskPod applies the pod
// in place. No TiKV-controller change is needed for that to be safe.
//
// All of the following must hold, otherwise the caller must fall back to
// the serial maxUnavailable=1 path:
//
//  1. The VolumeAttributesClass feature gate is enabled. Legacy clusters
//     see zero behavior change.
//  2. No scale-in/scale-out/drain is in flight: the observed instance
//     count equals spec.replicas and no instance is deleting, deferred
//     for deletion, offline, or recorded as offlined. These are exactly
//     the instances updater.split would exclude from the
//     update/outdated buckets, so checking every observed instance keeps
//     the executor's counts (actual == desired) meaningful — without
//     this, bypassing the availability gate could delete/orphan
//     instances during a concurrent scale operation.
//  3. At least one instance is outdated (otherwise there is nothing to
//     parallelize and no reason to bypass anything).
//  4. At least one instance is not ready — its Ready condition is not
//     True (CondReady=False or absent). A fully ready group stays on
//     the serial maxUnavailable=1 path, which completes a volume-only
//     update in seconds with no pod restarts. This check must use
//     !meta.IsStatusConditionTrue(kv.Status.Conditions,
//     v1alpha1.CondReady), never !coreutil.IsReady[scope.TiKV](kv):
//     IsReady also requires CondReady.ObservedGeneration ==
//     kv.Generation, and on a healthy group whose PVC update is
//     rejected by the apiserver (e.g. a StorageClass that forbids
//     expansion) the serial first reconcile bumps instance 1's
//     Generation (1 -> 2) and TaskPVC fails before TaskStatus
//     refreshes ObservedGeneration, leaving CondReady=True with
//     stale ObservedGeneration=1. IsReady would falsely call that
//     healthy instance NotReady on the next reconcile and blast
//     the rejected change onto all remaining instances;
//     IsStatusConditionTrue still reads it as Ready, so the blast
//     radius stays strictly contained to one instance. (A
//     non-existent VAC is not such a case: Kubernetes accepts it
//     as a pending modification and TaskPVC does not fail.)
//     A genuinely unhealthy instance (disk full, CrashLoopBackOff,
//     Pending, no pod yet, unhealthy store) has CondReady=False or
//     no CondReady at all, which is exactly the stuck case this
//     bypass exists to unblock.
//  5. Every outdated instance satisfies isVolumeResizeOrVACOnly.
func canParallelVolumeUpdate(
	kvg *v1alpha1.TiKVGroup,
	kvs []*v1alpha1.TiKV,
	updateRevision string,
	fg features.Gates,
) bool {
	if kvg == nil || fg == nil || updateRevision == "" {
		return false
	}
	if !fg.Enabled(metav1alpha1.VolumeAttributesClass) {
		return false
	}
	if len(kvs) != int(coreutil.Replicas[scope.TiKVGroup](kvg)) {
		return false
	}

	hasOutdated := false
	hasUnready := false
	for _, kv := range kvs {
		if kv == nil {
			return false
		}
		// See point 4 above: deliberately not coreutil.IsReady, whose
		// ObservedGeneration check would misclassify the instance
		// bumped by a failed serial first attempt as unready.
		if !meta.IsStatusConditionTrue(kv.Status.Conditions, v1alpha1.CondReady) {
			hasUnready = true
		}
		if !kv.DeletionTimestamp.IsZero() {
			return false
		}
		if _, ok := kv.Annotations[v1alpha1.AnnoKeyDeferDelete]; ok {
			return false
		}
		if coreutil.IsOffline[scope.TiKV](kv) {
			return false
		}
		if meta.IsStatusConditionTrue(kv.Status.Conditions, v1alpha1.StoreOfflinedConditionType) {
			return false
		}

		if coreutil.UpdateRevision[scope.TiKV](kv) != updateRevision {
			hasOutdated = true
			if !isVolumeResizeOrVACOnly(kvg, kv, updateRevision, fg) {
				return false
			}
		}
	}

	return hasOutdated && hasUnready
}

// isVolumeResizeOrVACOnly reports whether updating kv to the revision
// desired by kvg changes nothing except per-volume Storage (monotonically
// non-decreasing) and VolumeAttributesClassName.
//
// The desired object is built exactly as the updater will build it
// (TiKVNewer, then the KeepName/KeepTopology update hooks), so every
// field the apply would write is compared: namespace, labels,
// annotations, Cluster, Features, Subdomain, Offline, Replicas
// (see below) and the full TiKVTemplateSpec. UID/ResourceVersion/
// Generation/status/finalizers/ownerReferences are not written from the
// template in a way that differs per instance (finalizers and the
// controller reference are constants derived from kvg, and SSA preserves
// fields owned by others), so they are not part of this comparison.
//
// At least one volume must actually change (storage or VAC). A
// revision-only bump with an identical spec (e.g. a hash change from a
// field outside the instance template, such as schedule policies) stays
// on the serial path: this bypass exists only to unstick volume
// expansions, and requiring a real volume delta keeps it from ever
// masking an unrelated rollout.
func isVolumeResizeOrVACOnly(
	kvg *v1alpha1.TiKVGroup,
	kv *v1alpha1.TiKV,
	updateRevision string,
	fg features.Gates,
) bool {
	if kvg == nil || kv == nil || fg == nil {
		return false
	}

	desired := TiKVNewer(kvg, updateRevision, fg).New()
	// Match the hooks updater.Builder applies on update:
	// KeepName and KeepTopology (topologyPolicy.Update also copies the
	// outdated instance's topology onto the update).
	desired.SetName(kv.GetName())
	desired.Spec.Topology = kv.Spec.Topology

	if kv.Namespace != desired.Namespace {
		return false
	}

	// Labels: the instance revision hash is expected to change — it is
	// what makes kv outdated — so strip it from both sides. Everything
	// else TiKVNewer writes (template labels plus the operator's
	// managed-by/component/cluster/group labels) must already match;
	// any template-label change therefore stays serial.
	desiredLabels := maps.Clone(desired.Labels)
	delete(desiredLabels, v1alpha1.LabelKeyInstanceRevisionHash)
	actualLabels := maps.Clone(kv.Labels)
	delete(actualLabels, v1alpha1.LabelKeyInstanceRevisionHash)
	if !maps.Equal(desiredLabels, actualLabels) {
		return false
	}

	// Annotations: strip operator bookkeeping from the actual object
	// only (see tikvBookkeepingAnnotations).
	desiredAnnotations := maps.Clone(desired.Annotations)
	actualAnnotations := maps.Clone(kv.Annotations)
	for _, key := range tikvBookkeepingAnnotations {
		delete(actualAnnotations, key)
	}
	if !maps.Equal(desiredAnnotations, actualAnnotations) {
		return false
	}

	if !apiequality.Semantic.DeepEqual(desired.Spec.Cluster, kv.Spec.Cluster) {
		return false
	}
	if !slices.Equal(desired.Spec.Features, kv.Spec.Features) {
		return false
	}
	if desired.Spec.Subdomain != kv.Spec.Subdomain {
		return false
	}
	// TiKVNewer always writes Offline=false; an existing CR may store
	// nil for the same meaning.
	if ptr.Deref(desired.Spec.Offline, false) != ptr.Deref(kv.Spec.Offline, false) {
		return false
	}
	// TiKVNewer does not set Spec.Replicas (read-only PDB compatibility
	// field); apiserver defaulting stores 1 on existing CRs and an SSA
	// apply of the absent field does not unset it. Normalize nil to the
	// default 1 on both sides and reject anything else as drift.
	if ptr.Deref(desired.Spec.Replicas, 1) != ptr.Deref(kv.Spec.Replicas, 1) {
		return false
	}

	if !isMonotonicVolumeChange(desired.Spec.Volumes, kv.Spec.Volumes) {
		return false
	}

	// Fail closed on every other template field — including any field
	// added to TiKVTemplateSpec in the future — by comparing the full
	// template spec after zeroing only the two volume fields this
	// function is allowed to change. Mounts and StorageClassName are
	// not zeroed, so the comparison below also verifies them.
	desiredSpec := desired.Spec.TiKVTemplateSpec.DeepCopy()
	actualSpec := kv.Spec.TiKVTemplateSpec.DeepCopy()
	for i := range desiredSpec.Volumes {
		desiredSpec.Volumes[i].Storage = resource.Quantity{}
		desiredSpec.Volumes[i].VolumeAttributesClassName = nil
		actualSpec.Volumes[i].Storage = resource.Quantity{}
		actualSpec.Volumes[i].VolumeAttributesClassName = nil
	}
	// A raw-YAML TiKVGroup may omit updateStrategy entirely, leaving
	// Config ""; the persisted TiKV CR may instead carry the CRD
	// default "Restart". Normalize both to the default so that alone
	// is not a false mismatch — "" vs HotReload and Restart vs
	// HotReload still differ after normalization and stay serial.
	if desiredSpec.UpdateStrategy.Config == "" {
		desiredSpec.UpdateStrategy.Config = v1alpha1.ConfigUpdateStrategyRestart
	}
	if actualSpec.UpdateStrategy.Config == "" {
		actualSpec.UpdateStrategy.Config = v1alpha1.ConfigUpdateStrategyRestart
	}

	return apiequality.Semantic.DeepEqual(*desiredSpec, *actualSpec)
}

// isMonotonicVolumeChange reports whether desired volumes are the same
// volumes as actual (same non-zero count, same Name at every index) with
// storage only growing and VolumeAttributesClassName never cleared from
// a non-empty value, and at least one volume actually changes storage
// or VAC. Mounts and StorageClassName are verified by the full-spec
// comparison in isVolumeResizeOrVACOnly, not here.
func isMonotonicVolumeChange(desired, actual []v1alpha1.Volume) bool {
	if len(desired) != len(actual) || len(desired) == 0 {
		return false
	}

	hasChange := false
	for i := range desired {
		dv := &desired[i]
		av := &actual[i]

		if dv.Name != av.Name {
			return false
		}
		// Storage may only grow (or stay equal), never shrink.
		if dv.Storage.Cmp(av.Storage) < 0 {
			return false
		}
		// VAC may be set or changed, but never cleared once set. The
		// CRD also forbids non-nil -> nil on the Volume type itself.
		if ptr.Deref(av.VolumeAttributesClassName, "") != "" &&
			ptr.Deref(dv.VolumeAttributesClassName, "") == "" {
			return false
		}
		if dv.Storage.Cmp(av.Storage) != 0 ||
			ptr.Deref(dv.VolumeAttributesClassName, "") != ptr.Deref(av.VolumeAttributesClassName, "") {
			hasChange = true
		}
	}

	return hasChange
}
