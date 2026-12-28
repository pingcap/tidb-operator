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
	"testing"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	metav1alpha1 "github.com/pingcap/tidb-operator/api/v2/meta/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/features"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/task/v3"
)

func TestWorkerDetached(t *testing.T) {
	gates := features.NewFromFeatures([]metav1alpha1.Feature{metav1alpha1.TiKVWorkerScaleToZero, metav1alpha1.TiKVConfigHotReload, metav1alpha1.IndependentKVEngineWorker})
	kv := &v1alpha1.TiKV{}
	kv.Generation = 1
	kv.Status.ObservedGeneration = 1
	kv.Labels = map[string]string{v1alpha1.LabelKeyInstanceRevisionHash: "old"}
	kv.Status.CurrentRevision = "old"
	kv.Status.Conditions = []metav1.Condition{{Type: v1alpha1.CondSynced, Status: metav1.ConditionTrue}}
	kv.Spec.RemoteWorkers = &v1alpha1.TiKVRemoteWorkers{Worker: v1alpha1.WorkerReference{Name: "worker"}}
	require.False(t, workerDetached(kv, "worker", gates))
	require.True(t, workerDetached(kv, "other", gates))

	kv.Generation++
	kv.Status.ObservedGeneration = kv.Generation
	kv.Spec.RemoteWorkers.Worker.Enabled = ptr.To(false)
	kv.Labels[v1alpha1.LabelKeyInstanceRevisionHash] = "new"
	require.False(t, workerDetached(kv, "worker", gates))
	kv.Status.CurrentRevision = "new"
	require.True(t, workerDetached(kv, "worker", gates))
	kv.Spec.RemoteWorkers.Compactor = &v1alpha1.CompactorReference{Name: "worker"}
	require.False(t, workerDetached(kv, "worker", gates))
	kv.Spec.RemoteWorkers.Compactor.Enabled = ptr.To(false)
	require.True(t, workerDetached(kv, "worker", gates))

	kv.Status.Conditions[0].Status = metav1.ConditionFalse
	require.False(t, workerDetached(kv, "worker", gates))
	kv.Spec.RemoteWorkers = nil
	require.False(t, workerDetached(kv, "worker", gates))
	kv.Status.Conditions[0].Status = metav1.ConditionTrue
	kv.Generation++
	require.False(t, workerDetached(kv, "worker", gates))
	kv.Status.ObservedGeneration++
	require.True(t, workerDetached(kv, "worker", gates))
}

func TestWorkerDetachedRejectsStaleSyncedOnRevisionReuse(t *testing.T) {
	gates := features.NewFromFeatures([]metav1alpha1.Feature{metav1alpha1.TiKVWorkerScaleToZero, metav1alpha1.TiKVConfigHotReload, metav1alpha1.IndependentKVEngineWorker})
	kv := &v1alpha1.TiKV{}
	kv.Spec.RemoteWorkers = &v1alpha1.TiKVRemoteWorkers{Worker: v1alpha1.WorkerReference{Name: "worker"}}
	kv.Labels = map[string]string{v1alpha1.LabelKeyInstanceRevisionHash: "A"}
	kv.Spec.RemoteWorkers.Worker.Enabled = ptr.To(false)
	kv.Generation = 1
	kv.Status.ObservedGeneration = 1
	kv.Status.CurrentRevision = "A"
	kv.Status.Conditions = []metav1.Condition{{Type: v1alpha1.CondSynced, Status: metav1.ConditionTrue, ObservedGeneration: 1}}
	require.True(t, workerDetached(kv, "worker", gates))

	// TiKV has reloaded the worker address but hasn't persisted status for B yet.
	kv.Spec.RemoteWorkers.Worker.Enabled = nil
	kv.Labels[v1alpha1.LabelKeyInstanceRevisionHash] = "B"
	kv.Generation = 2
	require.False(t, workerDetached(kv, "worker", gates))

	// Scaling back to zero reuses A. Both the revision and Synced still match generation 1.
	kv.Spec.RemoteWorkers.Worker.Enabled = ptr.To(false)
	kv.Labels[v1alpha1.LabelKeyInstanceRevisionHash] = "A"
	kv.Generation = 3
	require.False(t, workerDetached(kv, "worker", gates))
	kv.Status.ObservedGeneration = 2
	require.False(t, workerDetached(kv, "worker", gates))
	kv.Status.ObservedGeneration = 3
	kv.Status.Conditions[0].ObservedGeneration = 3
	kv.Status.Conditions[0].Status = metav1.ConditionFalse
	require.False(t, workerDetached(kv, "worker", gates))
	kv.Status.Conditions[0].Status = metav1.ConditionTrue
	require.True(t, workerDetached(kv, "worker", gates))
}

func TestWorkerScaleInDuringFeatureRollout(t *testing.T) {
	const (
		modification = metav1alpha1.FeatureModification
		independent  = metav1alpha1.IndependentKVEngineWorker
		scale        = metav1alpha1.TiKVWorkerScaleToZero
		reload       = metav1alpha1.TiKVConfigHotReload
	)
	for _, tc := range []struct {
		name, group               string
		features                  []metav1alpha1.Feature
		disableCopr, peerDisabled bool
	}{
		{name: "disabling independent routing", group: "w1", features: []metav1alpha1.Feature{modification, reload, scale, independent}},
		{name: "enabling independent routing with coprocessor disabled", group: "c1", features: []metav1alpha1.Feature{modification, reload}, disableCopr: true},
		{name: "enabling scale to zero", group: "c1", features: []metav1alpha1.Feature{modification, reload, independent}, peerDisabled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cluster := &v1alpha1.Cluster{}
			cluster.Spec.FeatureGates = []metav1alpha1.FeatureGate{{Name: modification}, {Name: reload}}
			if tc.disableCopr || tc.peerDisabled {
				cluster.Spec.FeatureGates = append(cluster.Spec.FeatureGates, metav1alpha1.FeatureGate{Name: independent}, metav1alpha1.FeatureGate{Name: scale})
			}
			wg := &v1alpha1.TiKVWorkerGroup{}
			wg.Name = tc.group
			wg.Spec.Replicas = ptr.To[int32](0)
			s := &ReconcileContext{State: NewState(types.NamespacedName{Name: wg.Name})}
			s.SetCluster(cluster)
			s.SetObject(wg)
			// The worker group may still have its previous gates during rollout.
			wg.Spec.Features = []metav1alpha1.Feature{modification, reload, independent, scale}
			s.SetInstanceSlice([]*v1alpha1.TiKVWorker{{}})
			require.True(t, CondNeedsTiKVs(s).Satisfy())

			kv := &v1alpha1.TiKV{}
			kv.Name = "old"
			kv.Generation = 1
			kv.Labels = map[string]string{v1alpha1.LabelKeyInstanceRevisionHash: "old"}
			kv.Status.CurrentRevision = "old"
			kv.Status.ObservedGeneration = 1
			kv.Status.Conditions = []metav1.Condition{{Type: v1alpha1.CondSynced, Status: metav1.ConditionTrue, ObservedGeneration: 1}}
			kv.Spec.RemoteWorkers = &v1alpha1.TiKVRemoteWorkers{
				Worker:      v1alpha1.WorkerReference{Name: "w1"},
				Coprocessor: &v1alpha1.CoprocessorReference{Name: "c1", Enabled: ptr.To(!tc.disableCopr)},
				Compactor:   &v1alpha1.CompactorReference{Name: "comp"},
			}
			kv.Spec.Features = tc.features
			// A peer without FeatureModification falls back to the current cluster gates.
			peer := kv.DeepCopy()
			peer.Name = "peer"
			peer.Spec.Features = nil
			if tc.peerDisabled {
				peer.Spec.RemoteWorkers.Coprocessor.Enabled = ptr.To(false)
			}
			s.TiKV().SetInstanceSlice([]*v1alpha1.TiKV{peer, kv})
			require.True(t, workerDetached(peer, wg.Name, features.ForObject[scope.TiKV](cluster, peer)))
			require.False(t, workerDetached(kv, wg.Name, features.ForObject[scope.TiKV](cluster, kv)))
			res, _ := task.RunTask(t.Context(), TaskUpdater(s, nil, nil))
			require.Equal(t, task.SWait, res.Status(), res.Message())
			require.Contains(t, res.Message(), "TiKV old ")
		})
	}
}
