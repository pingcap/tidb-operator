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

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	metav1alpha1 "github.com/pingcap/tidb-operator/api/v2/meta/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/features"
)

func TestWorkerDetached(t *testing.T) {
	gates := features.NewFromFeatures([]metav1alpha1.Feature{metav1alpha1.TiKVWorkerScaleToZero, metav1alpha1.TiKVConfigHotReload})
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
	kv.Spec.ZeroReplicaWorkerGroups = []string{"other", "worker"}
	kv.Labels[v1alpha1.LabelKeyInstanceRevisionHash] = "new"
	require.False(t, workerDetached(kv, "worker", gates))
	kv.Status.CurrentRevision = "new"
	// During a rollout TiKV may carry different gates from the worker group.
	kv.Spec.Features = []metav1alpha1.Feature{metav1alpha1.FeatureModification}
	require.True(t, workerDetached(kv, "worker", gates))
	require.False(t, workerDetached(kv, "worker", features.NewFromFeatures(nil)))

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
	gates := features.NewFromFeatures([]metav1alpha1.Feature{metav1alpha1.TiKVWorkerScaleToZero, metav1alpha1.TiKVConfigHotReload})
	kv := &v1alpha1.TiKV{}
	kv.Spec.RemoteWorkers = &v1alpha1.TiKVRemoteWorkers{Worker: v1alpha1.WorkerReference{Name: "worker"}}
	kv.Labels = map[string]string{v1alpha1.LabelKeyInstanceRevisionHash: "A"}
	kv.Spec.ZeroReplicaWorkerGroups = []string{"worker"}
	kv.Generation = 1
	kv.Status.ObservedGeneration = 1
	kv.Status.CurrentRevision = "A"
	kv.Status.Conditions = []metav1.Condition{{Type: v1alpha1.CondSynced, Status: metav1.ConditionTrue, ObservedGeneration: 1}}
	require.True(t, workerDetached(kv, "worker", gates))

	// TiKV has reloaded the worker address but hasn't persisted status for B yet.
	kv.Spec.ZeroReplicaWorkerGroups = nil
	kv.Labels[v1alpha1.LabelKeyInstanceRevisionHash] = "B"
	kv.Generation = 2
	require.False(t, workerDetached(kv, "worker", gates))

	// Scaling back to zero reuses A. Both the revision and Synced still match generation 1.
	kv.Spec.ZeroReplicaWorkerGroups = []string{"worker"}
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
