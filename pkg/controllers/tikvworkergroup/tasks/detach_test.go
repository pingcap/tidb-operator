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
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	meta "github.com/pingcap/tidb-operator/api/v2/meta/v1alpha1"
	coreutil "github.com/pingcap/tidb-operator/v2/pkg/apiutil/core/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/client"
	"github.com/pingcap/tidb-operator/v2/pkg/controllers/common"
	"github.com/pingcap/tidb-operator/v2/pkg/features"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/task/v3"
)

func TestWorkerDetached(t *testing.T) {
	wg := &v1alpha1.TiKVWorkerGroup{ObjectMeta: metav1.ObjectMeta{Name: "wg", UID: "uid", Generation: 3}}
	kv := &v1alpha1.TiKV{ObjectMeta: metav1.ObjectMeta{Generation: 7}}
	kv.Spec.RemoteWorkers = &v1alpha1.TiKVRemoteWorkers{Worker: v1alpha1.WorkerReference{Name: wg.Name}}
	fg := features.NewFromFeatures([]meta.Feature{meta.TiKVWorkerScaleToZero, meta.TiKVConfigHotReload})
	const key = coreutil.AnnoKeyWorkerGroupAttachments
	const detached = `{"wg":{"uid":"uid","generation":3,"attached":false}}`
	const attached = `{"wg":{"uid":"uid","generation":2,"attached":true}}`
	for _, record := range []string{"", "invalid", "null", "{}", attached,
		`{"wg":{"uid":"uid","generation":3}}`,
		`{"wg":{"uid":"uid","generation":1,"attached":false}}`,
		`{"wg":{"uid":"old","generation":3,"attached":false}}`,
		`{"wg":{"uid":"uid","generation":4,"attached":false}}`,
	} {
		kv.Annotations = map[string]string{key: record}
		require.False(t, workerDetached(kv, wg, fg), record)
	}

	// Neither a stale CurrentRevision nor deletion invalidates a confirmed drain.
	kv.Status.CurrentRevision = "old"
	kv.Status.Conditions = []metav1.Condition{{Type: v1alpha1.CondReady, Status: metav1.ConditionFalse}}
	kv.Annotations[key] = detached
	require.True(t, workerDetached(kv, wg, fg))
	require.False(t, workerDetached(kv, wg, features.NewFromFeatures(nil)))
	kv.DeletionTimestamp = ptr.To(metav1.Now())
	kv.Status.Conditions = []metav1.Condition{{Type: v1alpha1.CondSynced, Status: metav1.ConditionFalse}}
	require.True(t, workerDetached(kv, wg, fg))

	kv.Spec.RemoteWorkers = nil
	for _, record := range []string{"", "invalid", "null", attached} {
		kv.Annotations[key] = record
		require.False(t, workerDetached(kv, wg, fg), record)
	}
	for _, record := range []string{"{}", detached, `{"other":{"uid":"other","generation":1,"attached":true}}`} {
		kv.Annotations[key] = record
		require.True(t, workerDetached(kv, wg, fg), record)
	}
}

func TestScaleInUsesConsumerFeatures(t *testing.T) {
	cluster := &v1alpha1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "tc"}}
	cluster.Spec.FeatureGates = []meta.FeatureGate{{Name: meta.TiKVWorkerScaleToZero}, {Name: meta.TiKVConfigHotReload}}
	wg := &v1alpha1.TiKVWorkerGroup{ObjectMeta: metav1.ObjectMeta{Name: "wg", UID: "group", Generation: 1}}
	wg.Spec.Replicas = ptr.To[int32](0)
	kv := &v1alpha1.TiKV{ObjectMeta: metav1.ObjectMeta{Name: "consumer", Labels: map[string]string{
		v1alpha1.LabelKeyManagedBy: v1alpha1.LabelValManagedByOperator,
		v1alpha1.LabelKeyCluster:   cluster.Name,
		v1alpha1.LabelKeyComponent: v1alpha1.LabelValComponentTiKV,
	}}}
	kv.Status.Conditions = []metav1.Condition{{Type: v1alpha1.CondSynced, Status: metav1.ConditionTrue}}
	kv.Spec.RemoteWorkers = &v1alpha1.TiKVRemoteWorkers{
		Worker:      v1alpha1.WorkerReference{Name: "wg"},
		Coprocessor: &v1alpha1.CoprocessorReference{Name: "copr"},
		Compactor:   &v1alpha1.CompactorReference{Name: "compact"},
	}
	kv.Annotations = map[string]string{coreutil.AnnoKeyWorkerGroupAttachments: "{}"}
	kv.Spec.Features = []meta.Feature{meta.FeatureModification, meta.IndependentKVEngineWorker, meta.TiKVWorkerScaleToZero, meta.TiKVConfigHotReload}
	rc := &ReconcileContext{State: &state{wg: wg, ws: []*v1alpha1.TiKVWorker{{}}}}
	tikv := rc.TiKV()
	rc.SetCluster(cluster)
	require.Same(t, cluster, tikv.Cluster())
	rc.SetFeatureGates(features.NewFromCluster(cluster.Spec.FeatureGates))
	fc := client.NewFakeClient(kv)
	res, _ := task.RunTask(t.Context(), TaskContextTiKVs(rc, fc))
	require.Equal(t, task.SComplete, res.Status())
	require.Len(t, tikv.InstanceSlice(), 1)
	res, _ = task.RunTask(t.Context(), TaskCheckTiKVDetached(rc))
	require.Equal(t, task.SRetry, res.Status())
	require.Contains(t, res.Message(), "consumer")
	// Without FeatureModification, legacy routing uses the coprocessor group.
	kv.Spec.Features = nil
	require.True(t, workerDetached(kv, wg, tikv.FeatureGates(kv)))
}

func TestTiKVDetachCondition(t *testing.T) {
	wg := &v1alpha1.TiKVWorkerGroup{ObjectMeta: metav1.ObjectMeta{Name: "wg", Generation: 4}}
	wg.Spec.Replicas = ptr.To[int32](0)
	worker := &v1alpha1.TiKVWorker{}
	first := &v1alpha1.TiKV{ObjectMeta: metav1.ObjectMeta{Name: "kv-1"}}
	last := &v1alpha1.TiKV{ObjectMeta: metav1.ObjectMeta{Name: "kv-3"}}
	detached := &v1alpha1.TiKV{ObjectMeta: metav1.ObjectMeta{Name: "kv-2", Annotations: map[string]string{coreutil.AnnoKeyWorkerGroupAttachments: "{}"}}}
	reconcile := func(kvs ...*v1alpha1.TiKV) (*state, *metav1.Condition) {
		s := &state{wg: wg, ws: []*v1alpha1.TiKVWorker{worker}}
		s.SetCluster(&v1alpha1.Cluster{})
		s.TiKV().SetInstanceSlice(kvs)
		waiting := CondWaitingForTiKVDetach(s)
		task.RunTask(t.Context(), TaskCheckTiKVDetached(s))
		task.RunTask(t.Context(), task.IfNot(waiting, common.TaskGroupConditionSynced(s)))
		return s, coreutil.FindStatusCondition[scope.TiKVWorkerGroup](wg, v1alpha1.CondSynced)
	}
	s, cond := reconcile(last, detached, first)
	require.True(t, s.WaitingForTiKVDetach())
	require.True(t, s.IsStatusChanged())
	require.NotNil(t, cond)
	require.Equal(t, wg.Generation, cond.ObservedGeneration)
	require.Equal(t, metav1.ConditionFalse, cond.Status)
	require.Equal(t, v1alpha1.ReasonWaitingForTiKVDetach, cond.Reason)
	require.Equal(t, "Waiting for 2 TiKV instances to detach: kv-1, kv-3", cond.Message)

	s, _ = reconcile(first, last, detached)
	require.False(t, s.IsStatusChanged())

	s, cond = reconcile(detached)
	require.False(t, s.WaitingForTiKVDetach())
	require.Equal(t, v1alpha1.ReasonNotAllInstancesUpToDate, cond.Reason)

	var pending []*v1alpha1.TiKV
	for i := 11; i > 0; i-- {
		pending = append(pending, &v1alpha1.TiKV{ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("kv-%02d", i)}})
	}
	_, cond = reconcile(pending...)
	require.Equal(t, "Waiting for 11 TiKV instances to detach: kv-01, kv-02, kv-03, kv-04, kv-05, kv-06, kv-07, kv-08, kv-09, kv-10, ...", cond.Message)

	// Canceling scale-in skips the TiKV list, even with a persisted waiting condition.
	wg.Generation++
	wg.Spec.Replicas = ptr.To[int32](1)
	coreutil.SetStatusCondition[scope.TiKVWorker](worker, *coreutil.Synced())
	s, cond = reconcile()
	require.False(t, s.WaitingForTiKVDetach())
	require.Equal(t, wg.Generation, cond.ObservedGeneration)
	require.Equal(t, metav1.ConditionTrue, cond.Status)
	require.Equal(t, v1alpha1.ReasonSynced, cond.Reason)
}
