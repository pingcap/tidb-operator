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

package tikv

import (
	"context"
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/workqueue"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	metav1alpha1 "github.com/pingcap/tidb-operator/api/v2/meta/v1alpha1"
	coreutil "github.com/pingcap/tidb-operator/v2/pkg/apiutil/core/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/client"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
	"github.com/pingcap/tidb-operator/v2/pkg/timanager"
	pdv1 "github.com/pingcap/tidb-operator/v2/pkg/timanager/apis/pd/v1"
)

func TestStoreEventHandlesMalformedInstanceName(t *testing.T) {
	for _, valid := range []bool{false, true} {
		t.Run(map[bool]string{false: "invalid", true: "valid"}[valid], func(t *testing.T) {
			name := "invalid"
			if valid {
				name = "instance-abc"
			}
			instance := &v1alpha1.TiKV{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "test", Labels: map[string]string{
				v1alpha1.LabelKeyManagedBy: v1alpha1.LabelValManagedByOperator,
				v1alpha1.LabelKeyCluster:   "cluster",
				v1alpha1.LabelKeyComponent: v1alpha1.LabelValComponentTiKV,
			}}}
			cluster := &v1alpha1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "cluster", Namespace: "test"}}
			address := "no-match"
			if valid {
				address = coreutil.InstanceAdvertiseAddress[scope.TiKV](cluster, instance, coreutil.TiKVClientPort(instance))
			}
			store := &pdv1.Store{ObjectMeta: metav1.ObjectMeta{Name: address, Namespace: timanager.PrimaryKey("test", "cluster")}}
			objects := []client.Object{cluster, instance}
			if valid {
				malformed := instance.DeepCopy()
				malformed.Name = "aaa"
				objects = append(objects, malformed)
			}
			r := &Reconciler{Client: client.NewFakeClient(objects...), Logger: logr.Discard()}
			req, err := r.getRequestOfTiKVStore(context.Background(), store)
			if valid {
				require.NoError(t, err)
				require.Equal(t, name, req.Name)
			} else {
				require.Error(t, err)
			}
		})
	}
}

func workerConsumerQueue(t *testing.T) (*Reconciler, workqueue.TypedRateLimitingInterface[reconcile.Request], func()) {
	t.Helper()
	cluster := &v1alpha1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "tc", Namespace: "ns"}}
	cluster.Spec.FeatureGates = []metav1alpha1.FeatureGate{
		{Name: metav1alpha1.TiKVConfigHotReload},
		{Name: metav1alpha1.TiKVWorkerScaleToZero},
	}
	kv := &v1alpha1.TiKV{ObjectMeta: metav1.ObjectMeta{Name: "consumer", Namespace: "ns", Labels: map[string]string{
		v1alpha1.LabelKeyManagedBy: v1alpha1.LabelValManagedByOperator,
		v1alpha1.LabelKeyCluster:   cluster.Name,
		v1alpha1.LabelKeyComponent: v1alpha1.LabelValComponentTiKV,
	}}}
	kv.Spec.RemoteWorkers = &v1alpha1.TiKVRemoteWorkers{
		Worker:    v1alpha1.WorkerReference{Name: "default"},
		Compactor: &v1alpha1.CompactorReference{Name: "target"},
	}
	unrelated := kv.DeepCopy()
	unrelated.Name = "unrelated"
	unrelated.Spec.RemoteWorkers.Compactor = nil
	unrelated.Spec.RemoteWorkers.Coprocessor = &v1alpha1.CoprocessorReference{Name: "target", Enabled: ptr.To(false)}
	unrelated.Spec.Features = []metav1alpha1.Feature{
		metav1alpha1.FeatureModification, metav1alpha1.TiKVConfigHotReload,
		metav1alpha1.TiKVWorkerScaleToZero, metav1alpha1.IndependentKVEngineWorker,
	}
	disabled := kv.DeepCopy()
	disabled.Name = "disabled"
	disabled.Spec.Features = []metav1alpha1.Feature{metav1alpha1.FeatureModification}
	r := &Reconciler{Client: client.NewFakeClient(cluster, kv, unrelated, disabled), Logger: logr.Discard()}
	q := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[reconcile.Request]())
	t.Cleanup(q.ShutDown)
	check := func() {
		t.Helper()
		require.Equal(t, 1, q.Len())
		req, _ := q.Get()
		require.Equal(t, client.ObjectKeyFromObject(kv), req.NamespacedName)
		q.Done(req)
	}
	return r, q, check
}

func TestTiKVWorkerEventHandler(t *testing.T) {
	r, q, check := workerConsumerQueue(t)
	h := r.TiKVWorkerEventHandler()
	worker := &v1alpha1.TiKVWorker{ObjectMeta: metav1.ObjectMeta{
		Name: "worker", Namespace: "ns", Labels: map[string]string{v1alpha1.LabelKeyGroup: "target"},
	}}
	worker.Spec.Cluster.Name = "tc"
	ready := worker.DeepCopy()
	ready.Status.Conditions = []metav1.Condition{{Type: v1alpha1.CondReady, Status: metav1.ConditionTrue}}
	deleting := ready.DeepCopy()
	now := metav1.Now()
	deleting.DeletionTimestamp = &now
	ctx := t.Context()
	unlabeled := ready.DeepCopy()
	delete(unlabeled.Labels, v1alpha1.LabelKeyGroup)
	h.Create(ctx, event.CreateEvent{Object: unlabeled}, q)
	h.Create(ctx, event.CreateEvent{Object: worker}, q)
	h.Update(ctx, event.UpdateEvent{ObjectOld: ready, ObjectNew: ready.DeepCopy()}, q)
	require.Zero(t, q.Len())
	h.Create(ctx, event.CreateEvent{Object: ready}, q)
	check()
	h.Update(ctx, event.UpdateEvent{ObjectOld: worker, ObjectNew: ready}, q)
	check()
	h.Update(ctx, event.UpdateEvent{ObjectOld: ready, ObjectNew: worker}, q)
	check()
	h.Update(ctx, event.UpdateEvent{ObjectOld: ready, ObjectNew: deleting}, q)
	check()
	h.Delete(ctx, event.DeleteEvent{Object: deleting}, q)
	check()
}

func TestTiKVWorkerGroupEventHandler(t *testing.T) {
	r, q, check := workerConsumerQueue(t)
	h := r.TiKVWorkerGroupEventHandler()
	ctx := t.Context()
	wg := &v1alpha1.TiKVWorkerGroup{ObjectMeta: metav1.ObjectMeta{Name: "target", Namespace: "ns", UID: "group", Generation: 1}}
	wg.Spec.Cluster.Name = "tc"
	wg.Spec.Replicas = ptr.To[int32](2)
	h.Create(ctx, event.CreateEvent{Object: wg}, q)
	check()
	update := func(old, next *v1alpha1.TiKVWorkerGroup, enqueued bool) {
		t.Helper()
		h.Update(ctx, event.UpdateEvent{ObjectOld: old, ObjectNew: next}, q)
		if enqueued {
			check()
		} else {
			require.Zero(t, q.Len())
		}
	}
	next := wg.DeepCopy()
	next.Generation++
	next.Spec.Replicas = ptr.To[int32](3)
	update(wg, next, false)
	update(next, wg, false)
	next = wg.DeepCopy()
	next.Generation++
	next.Spec.Progressing = ptr.To(false)
	update(wg, next, false)
	next = wg.DeepCopy()
	next.Generation++
	next.Spec.Template.Spec.Version = "v8.5.0"
	update(wg, next, false)
	next = wg.DeepCopy()
	next.Status.ReadyReplicas = 1
	update(wg, next, false)

	zero := wg.DeepCopy()
	zero.Generation++
	zero.Spec.Replicas = ptr.To[int32](0)
	update(wg, zero, true)
	update(zero, wg, true)
	next = zero.DeepCopy()
	next.Status.ObservedGeneration = zero.Generation
	update(zero, next, false)
	next.Generation++
	update(zero, next, true)
	next = wg.DeepCopy()
	next.UID = "replacement"
	update(wg, next, true)
	next = wg.DeepCopy()
	now := metav1.Now()
	next.DeletionTimestamp = &now
	update(wg, next, true)
	h.Delete(ctx, event.DeleteEvent{Object: next}, q)
	check()
}
