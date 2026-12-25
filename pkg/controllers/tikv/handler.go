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
	"fmt"
	"reflect"

	"github.com/google/go-cmp/cmp"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/workqueue"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	metav1alpha1 "github.com/pingcap/tidb-operator/api/v2/meta/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/apicall"
	coreutil "github.com/pingcap/tidb-operator/v2/pkg/apiutil/core/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/client"
	tikvcfg "github.com/pingcap/tidb-operator/v2/pkg/configs/tikv"
	"github.com/pingcap/tidb-operator/v2/pkg/features"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
	"github.com/pingcap/tidb-operator/v2/pkg/timanager"
	pdv1 "github.com/pingcap/tidb-operator/v2/pkg/timanager/apis/pd/v1"
)

func (r *Reconciler) ClusterEventHandler() handler.TypedEventHandler[client.Object, reconcile.Request] {
	return handler.TypedFuncs[client.Object, reconcile.Request]{
		UpdateFunc: func(ctx context.Context, event event.TypedUpdateEvent[client.Object],
			queue workqueue.TypedRateLimitingInterface[reconcile.Request],
		) {
			oldObj := event.ObjectOld.(*v1alpha1.Cluster)
			newObj := event.ObjectNew.(*v1alpha1.Cluster)

			if newObj.Status.PD != oldObj.Status.PD {
				r.Logger.Info("pd url is updating", "from", oldObj.Status.PD, "to", newObj.Status.PD)
			} else if newObj.Status.ID != oldObj.Status.ID {
				r.Logger.Info("cluster id is updating", "from", oldObj.Status.ID, "to", newObj.Status.ID)
			} else if !reflect.DeepEqual(oldObj.Spec.SuspendAction, newObj.Spec.SuspendAction) {
				r.Logger.Info("suspend action is updating", "from", oldObj.Spec.SuspendAction, "to", newObj.Spec.SuspendAction)
			} else if oldObj.Spec.Paused != newObj.Spec.Paused {
				r.Logger.Info("cluster paused is updating", "from", oldObj.Spec.Paused, "to", newObj.Spec.Paused)
			} else {
				return
			}

			var kvl v1alpha1.TiKVList
			if err := r.Client.List(ctx, &kvl, client.MatchingLabels{
				v1alpha1.LabelKeyManagedBy: v1alpha1.LabelValManagedByOperator,
				v1alpha1.LabelKeyCluster:   newObj.Name,
				v1alpha1.LabelKeyComponent: v1alpha1.LabelValComponentTiKV,
			}, client.InNamespace(newObj.Namespace)); err != nil {
				r.Logger.Error(err, "cannot list all tikv instances", "ns", newObj.Namespace, "cluster", newObj.Name)
				return
			}

			for i := range kvl.Items {
				tikv := &kvl.Items[i]
				queue.Add(reconcile.Request{
					NamespacedName: types.NamespacedName{
						Name:      tikv.Name,
						Namespace: tikv.Namespace,
					},
				})
			}
		},
		DeleteFunc: func(ctx context.Context, event event.TypedDeleteEvent[client.Object],
			queue workqueue.TypedRateLimitingInterface[reconcile.Request],
		) {
			obj := event.Object.(*v1alpha1.Cluster)

			r.Logger.Info("enqueue all tikvs because of the cluster is deleting", "ns", obj.Namespace, "cluster", obj.Name)

			var kvl v1alpha1.TiKVList
			if err := r.Client.List(ctx, &kvl, client.MatchingLabels{
				v1alpha1.LabelKeyManagedBy: v1alpha1.LabelValManagedByOperator,
				v1alpha1.LabelKeyCluster:   obj.Name,
				v1alpha1.LabelKeyComponent: v1alpha1.LabelValComponentTiKV,
			}, client.InNamespace(obj.Namespace)); err != nil {
				r.Logger.Error(err, "cannot list all tikv instances", "ns", obj.Namespace, "cluster", obj.Name)
				return
			}

			for i := range kvl.Items {
				tikv := &kvl.Items[i]
				queue.Add(reconcile.Request{
					NamespacedName: types.NamespacedName{
						Name:      tikv.Name,
						Namespace: tikv.Namespace,
					},
				})
			}
		},
	}
}

func (r *Reconciler) StoreEventHandler() handler.TypedEventHandler[client.Object, reconcile.Request] {
	return handler.TypedFuncs[client.Object, reconcile.Request]{
		CreateFunc: func(ctx context.Context, event event.TypedCreateEvent[client.Object],
			queue workqueue.TypedRateLimitingInterface[reconcile.Request],
		) {
			s := event.Object.(*pdv1.Store)
			if s.Engine() != pdv1.StoreEngineTiKV {
				return
			}
			r.Logger.Info("add tikv store", "ns", event.Object.GetNamespace(), "name", event.Object.GetName())
			req, err := r.getRequestOfTiKVStore(ctx, s)
			if err != nil {
				return
			}
			queue.Add(req)
		},

		UpdateFunc: func(ctx context.Context, event event.TypedUpdateEvent[client.Object],
			queue workqueue.TypedRateLimitingInterface[reconcile.Request],
		) {
			s := event.ObjectNew.(*pdv1.Store)
			if s.Engine() != pdv1.StoreEngineTiKV {
				return
			}
			r.Logger.Info("update tikv store",
				"ns", event.ObjectNew.GetNamespace(),
				"name", event.ObjectNew.GetName(),
				"diff", cmp.Diff(event.ObjectOld, event.ObjectNew),
			)
			req, err := r.getRequestOfTiKVStore(ctx, s)
			if err != nil {
				return
			}
			queue.Add(req)
		},

		DeleteFunc: func(ctx context.Context, event event.TypedDeleteEvent[client.Object],
			queue workqueue.TypedRateLimitingInterface[reconcile.Request],
		) {
			s := event.Object.(*pdv1.Store)
			if s.Engine() != pdv1.StoreEngineTiKV {
				return
			}
			r.Logger.Info("delete tikv store", "ns", event.Object.GetNamespace(), "name", event.Object.GetName())
			req, err := r.getRequestOfTiKVStore(ctx, s)
			if err != nil {
				return
			}
			queue.Add(req)
		},
	}
}

// TODO: maybe change to use tikv labels?
func (r *Reconciler) getRequestOfTiKVStore(ctx context.Context, s *pdv1.Store) (reconcile.Request, error) {
	ns, cluster := timanager.SplitPrimaryKey(s.Namespace)
	var kvl v1alpha1.TiKVList
	if err := r.Client.List(ctx, &kvl, client.MatchingLabels{
		v1alpha1.LabelKeyManagedBy: v1alpha1.LabelValManagedByOperator,
		v1alpha1.LabelKeyCluster:   cluster,
		v1alpha1.LabelKeyComponent: v1alpha1.LabelValComponentTiKV,
	}, client.InNamespace(ns)); err != nil {
		r.Logger.Error(err, "cannot list all tikv instances", "ns", ns, "cluster", cluster)
		return reconcile.Request{}, err
	}

	var c v1alpha1.Cluster
	if err := r.Client.Get(ctx, client.ObjectKey{Name: cluster, Namespace: ns}, &c); err != nil {
		r.Logger.Error(err, "cannot get cluster", "ns", ns, "cluster", cluster)
		return reconcile.Request{}, err
	}

	for i := range kvl.Items {
		tikv := &kvl.Items[i]
		if err := coreutil.ValidateInstanceName(tikv.Name); err != nil {
			r.Logger.V(4).Info("skip invalid tikv instance", "error", err, "namespace", tikv.Namespace, "name", tikv.Name)
			continue
		}
		if s.Name == coreutil.InstanceAdvertiseAddress[scope.TiKV](&c, tikv, coreutil.TiKVClientPort(tikv)) {
			return reconcile.Request{
				NamespacedName: types.NamespacedName{
					Name:      tikv.Name,
					Namespace: tikv.Namespace,
				},
			}, nil
		}
	}

	err := fmt.Errorf("store: %v/%v, addr: %v", s.Namespace, s.Name, s.Address)
	r.Logger.Error(err, "failed to find tikv of store")
	return reconcile.Request{}, err
}

func (r *Reconciler) TiKVWorkerEventHandler() handler.EventHandler {
	return handler.Funcs{
		CreateFunc: func(ctx context.Context, e event.CreateEvent, q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			worker := e.Object.(*v1alpha1.TiKVWorker)
			if coreutil.TiKVWorkerAvailable(worker) {
				r.enqueueWorkerConsumers(ctx, worker, q)
			}
		},
		UpdateFunc: func(ctx context.Context, e event.UpdateEvent, q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			oldWorker, worker := e.ObjectOld.(*v1alpha1.TiKVWorker), e.ObjectNew.(*v1alpha1.TiKVWorker)
			if coreutil.TiKVWorkerAvailable(oldWorker) != coreutil.TiKVWorkerAvailable(worker) {
				r.enqueueWorkerConsumers(ctx, worker, q)
			}
		},
		DeleteFunc: func(ctx context.Context, e event.DeleteEvent, q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			r.enqueueWorkerConsumers(ctx, e.Object.(*v1alpha1.TiKVWorker), q)
		},
	}
}

// TiKVWorkerGroupEventHandler enqueues the TiKVs using a group when its drain token changes.
func (r *Reconciler) TiKVWorkerGroupEventHandler() handler.EventHandler {
	token := func(obj client.Object) string {
		return obj.GetAnnotations()[v1alpha1.AnnoKeyTiKVWorkerRouteDrain]
	}
	enqueue := func(ctx context.Context, obj client.Object, q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
		wg := obj.(*v1alpha1.TiKVWorkerGroup)
		r.enqueueWorkerGroupConsumers(ctx, wg.Namespace, wg.Spec.Cluster.Name, wg.Name, metav1alpha1.TiKVWorkerRouteDrain, q)
	}
	return handler.Funcs{
		CreateFunc: func(ctx context.Context, e event.CreateEvent, q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			if token(e.Object) != "" {
				enqueue(ctx, e.Object, q)
			}
		},
		UpdateFunc: func(ctx context.Context, e event.UpdateEvent, q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			if token(e.ObjectOld) != token(e.ObjectNew) {
				enqueue(ctx, e.ObjectNew, q)
			}
		},
		DeleteFunc: func(ctx context.Context, e event.DeleteEvent, q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			if token(e.Object) != "" {
				enqueue(ctx, e.Object, q)
			}
		},
	}
}

func (r *Reconciler) enqueueWorkerConsumers(
	ctx context.Context,
	worker *v1alpha1.TiKVWorker,
	q workqueue.TypedRateLimitingInterface[reconcile.Request],
) {
	group := worker.Labels[v1alpha1.LabelKeyGroup]
	r.enqueueWorkerGroupConsumers(ctx, worker.Namespace, worker.Spec.Cluster.Name, group, metav1alpha1.TiKVWorkerScaleToZero, q)
}

// enqueueWorkerGroupConsumers enqueues the TiKVs that use the worker group and have the feature enabled.
func (r *Reconciler) enqueueWorkerGroupConsumers(
	ctx context.Context,
	ns, clusterName, group string,
	feature metav1alpha1.Feature,
	q workqueue.TypedRateLimitingInterface[reconcile.Request],
) {
	if group == "" {
		return
	}
	cluster, err := apicall.Get[v1alpha1.Cluster](ctx, r.Client, ns, clusterName)
	if err != nil {
		r.Logger.Error(err, "cannot get cluster for TiKV worker group", "ns", ns, "group", group)
		return
	}
	// With FeatureModification enabled the instance gates can lag behind the cluster.
	gates := features.NewFromCluster(cluster.Spec.FeatureGates)
	if !gates.Enabled(feature) && !gates.Enabled(metav1alpha1.FeatureModification) {
		return
	}
	instances, err := apicall.ListClusterInstances[scope.TiKV](ctx, r.Client, ns, cluster.Name)
	if err != nil {
		r.Logger.Error(err, "cannot list TiKV instances", "cluster", cluster.Name)
		return
	}
	for _, kv := range instances {
		if kv.Spec.RemoteWorkers == nil {
			continue
		}
		fg := features.NewFromObject[scope.TiKV](kv)
		if !fg.Enabled(metav1alpha1.FeatureModification) {
			fg = gates
		}
		if fg.Enabled(feature) && tikvcfg.ResolveWorkerGroups(kv.Spec.RemoteWorkers, fg).Uses(group) {
			q.Add(reconcile.Request{NamespacedName: client.ObjectKeyFromObject(kv)})
		}
	}
}
