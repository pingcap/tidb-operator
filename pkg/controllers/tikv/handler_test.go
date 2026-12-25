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
	"sigs.k8s.io/controller-runtime/pkg/handler"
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

func TestTiKVWorkerEventHandler(t *testing.T) {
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
	h := r.TiKVWorkerEventHandler()
	worker := &v1alpha1.TiKVWorker{ObjectMeta: metav1.ObjectMeta{
		Name: "worker", Namespace: "ns", Labels: map[string]string{v1alpha1.LabelKeyGroup: "target"},
	}}
	worker.Spec.Cluster.Name = cluster.Name
	ready := worker.DeepCopy()
	ready.Status.Conditions = []metav1.Condition{{Type: v1alpha1.CondReady, Status: metav1.ConditionTrue}}
	deleting := ready.DeepCopy()
	now := metav1.Now()
	deleting.DeletionTimestamp = &now
	q := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[reconcile.Request]())
	defer q.ShutDown()
	check := func() {
		t.Helper()
		require.Equal(t, 1, q.Len())
		req, _ := q.Get()
		require.Equal(t, client.ObjectKeyFromObject(kv), req.NamespacedName)
		q.Done(req)
	}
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
	cluster := &v1alpha1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "tc", Namespace: "ns"}}
	cluster.Spec.FeatureGates = []metav1alpha1.FeatureGate{
		{Name: metav1alpha1.TiKVConfigHotReload},
		{Name: metav1alpha1.TiKVWorkerRouteDrain},
	}
	tikv := func(name, group string) *v1alpha1.TiKV {
		kv := &v1alpha1.TiKV{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ns", Labels: map[string]string{
			v1alpha1.LabelKeyManagedBy: v1alpha1.LabelValManagedByOperator,
			v1alpha1.LabelKeyCluster:   cluster.Name,
			v1alpha1.LabelKeyComponent: v1alpha1.LabelValComponentTiKV,
		}}}
		kv.Spec.RemoteWorkers = &v1alpha1.TiKVRemoteWorkers{Worker: v1alpha1.WorkerReference{Name: group}}
		return kv
	}
	consumer, unrelated, noWorkers := tikv("consumer", "target"), tikv("unrelated", "other"), tikv("no-workers", "")
	noWorkers.Spec.RemoteWorkers = nil
	disabled := tikv("disabled", "target")
	disabled.Spec.Features = []metav1alpha1.Feature{metav1alpha1.FeatureModification}

	group := func(token string) *v1alpha1.TiKVWorkerGroup {
		wg := &v1alpha1.TiKVWorkerGroup{ObjectMeta: metav1.ObjectMeta{Name: "target", Namespace: "ns"}}
		wg.Spec.Cluster.Name = cluster.Name
		if token != "" {
			wg.Annotations = map[string]string{v1alpha1.AnnoKeyTiKVWorkerRouteDrain: token}
		}
		return wg
	}
	scaled := group("a")
	scaled.Spec.Replicas = ptr.To[int32](0)

	for _, tc := range []struct {
		name   string
		gates  []metav1alpha1.FeatureGate
		handle handleFunc
		want   int
	}{
		{name: "created without intent", handle: createEvent(group(""))},
		{name: "created with intent", handle: createEvent(group("a")), want: 1},
		{name: "intent added", handle: updateEvent(group(""), group("a")), want: 1},
		{name: "intent changed", handle: updateEvent(group("a"), group("b")), want: 1},
		{name: "intent removed", handle: updateEvent(group("a"), group("")), want: 1},
		{name: "intent unchanged", handle: updateEvent(group("a"), scaled)},
		{name: "deleted with intent", handle: deleteEvent(group("a")), want: 1},
		{name: "deleted without intent", handle: deleteEvent(group(""))},
		{
			name: "gate off", gates: []metav1alpha1.FeatureGate{
				{Name: metav1alpha1.TiKVConfigHotReload}, {Name: metav1alpha1.TiKVWorkerScaleToZero},
			}, handle: updateEvent(group(""), group("a")),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tikvCluster := cluster.DeepCopy()
			if tc.gates != nil {
				tikvCluster.Spec.FeatureGates = tc.gates
			}
			r := &Reconciler{Client: client.NewFakeClient(tikvCluster, consumer, unrelated, noWorkers, disabled), Logger: logr.Discard()}
			q := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[reconcile.Request]())
			defer q.ShutDown()
			tc.handle(t.Context(), r.TiKVWorkerGroupEventHandler(), q)
			require.Equal(t, tc.want, q.Len())
			if tc.want > 0 {
				req, _ := q.Get()
				require.Equal(t, client.ObjectKeyFromObject(consumer), req.NamespacedName)
			}
		})
	}
}

type handleFunc = func(context.Context, handler.EventHandler, workqueue.TypedRateLimitingInterface[reconcile.Request])

func createEvent(obj client.Object) handleFunc {
	return func(ctx context.Context, h handler.EventHandler, q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
		h.Create(ctx, event.CreateEvent{Object: obj}, q)
	}
}

func updateEvent(oldObj, newObj client.Object) handleFunc {
	return func(ctx context.Context, h handler.EventHandler, q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
		h.Update(ctx, event.UpdateEvent{ObjectOld: oldObj, ObjectNew: newObj}, q)
	}
}

func deleteEvent(obj client.Object) handleFunc {
	return func(ctx context.Context, h handler.EventHandler, q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
		h.Delete(ctx, event.DeleteEvent{Object: obj}, q)
	}
}
