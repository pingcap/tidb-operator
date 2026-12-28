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

package tikvgroup

import (
	"context"
	"fmt"
	"time"

	"github.com/go-logr/logr"
	"github.com/google/uuid"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/workqueue"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	metav1alpha1 "github.com/pingcap/tidb-operator/api/v2/meta/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/apicall"
	"github.com/pingcap/tidb-operator/v2/pkg/client"
	tikvcfg "github.com/pingcap/tidb-operator/v2/pkg/configs/tikv"
	"github.com/pingcap/tidb-operator/v2/pkg/controllers/tikvgroup/tasks"
	"github.com/pingcap/tidb-operator/v2/pkg/features"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/k8s"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/task/v3"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/tracker"
)

type Reconciler struct {
	Logger          logr.Logger
	Client          client.Client
	AllocateFactory tracker.AllocateFactory
}

func Setup(mgr manager.Manager, c client.Client, af tracker.AllocateFactory) error {
	r := &Reconciler{
		Logger:          mgr.GetLogger().WithName("TiKVGroup"),
		Client:          c,
		AllocateFactory: af,
	}
	return ctrl.NewControllerManagedBy(mgr).
		For(&v1alpha1.TiKVGroup{}).
		Owns(&v1alpha1.TiKV{}).
		Watches(&v1alpha1.TiKVWorkerGroup{}, handler.EnqueueRequestsFromMapFunc(r.workerScaleRequests),
			builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		// Only care about the generation change (i.e. spec update)
		Watches(&v1alpha1.Cluster{}, r.ClusterEventHandler(), builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		WithOptions(controller.Options{RateLimiter: k8s.RateLimiter}).
		Complete(r)
}

func (r *Reconciler) ClusterEventHandler() handler.TypedEventHandler[client.Object, reconcile.Request] {
	return handler.TypedFuncs[client.Object, reconcile.Request]{
		UpdateFunc: func(ctx context.Context, event event.TypedUpdateEvent[client.Object],
			queue workqueue.TypedRateLimitingInterface[reconcile.Request],
		) {
			cluster := event.ObjectNew.(*v1alpha1.Cluster)

			var list v1alpha1.TiKVGroupList
			if err := r.Client.List(ctx, &list, client.InNamespace(cluster.Namespace),
				client.MatchingFields{"spec.cluster.name": cluster.Name}); err != nil {
				if !errors.IsNotFound(err) {
					r.Logger.Error(err, "cannot list all tikv groups", "ns", cluster.Namespace, "cluster", cluster.Name)
				}
				return
			}

			for i := range list.Items {
				kvg := &list.Items[i]
				queue.Add(reconcile.Request{
					NamespacedName: types.NamespacedName{
						Name:      kvg.Name,
						Namespace: kvg.Namespace,
					},
				})
			}
		},
	}
}

func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := logr.FromContextOrDiscard(ctx)
	reporter := task.NewTableTaskReporter(uuid.NewString())

	startTime := time.Now()
	logger.Info("start reconcile")
	defer func() {
		dur := time.Since(startTime)
		logger.Info("end reconcile", "duration", dur)
		summary := fmt.Sprintf("summary for %v\n%s", req.NamespacedName, reporter.Summary())
		logger.Info(summary)
	}()

	rtx := &tasks.ReconcileContext{
		State: tasks.NewState(req.NamespacedName),
	}

	runner := r.NewRunner(rtx, reporter)

	return runner.Run(ctx)
}

func (r *Reconciler) workerScaleRequests(ctx context.Context, obj client.Object) []reconcile.Request {
	cluster, err := apicall.GetCluster[scope.TiKVWorkerGroup](ctx, r.Client, obj.(*v1alpha1.TiKVWorkerGroup))
	if err != nil {
		r.Logger.Error(err, "cannot get cluster for TiKVWorkerGroup", "name", obj.GetName())
		return nil
	}
	gates := features.NewFromCluster(cluster.Spec.FeatureGates)
	if !gates.Enabled(metav1alpha1.TiKVWorkerScaleToZero) && !gates.Enabled(metav1alpha1.FeatureModification) {
		return nil
	}
	groups, err := apicall.ListGroups[scope.TiKVGroup](ctx, r.Client, cluster.Namespace, cluster.Name)
	if err != nil {
		r.Logger.Error(err, "cannot list TiKVGroup objects", "cluster", cluster.Name)
		return nil
	}
	var requests []reconcile.Request
	for _, g := range groups {
		refs := g.Spec.Template.Spec.RemoteWorkers
		fg := features.ForObject[scope.TiKVGroup](g, gates)
		if refs == nil || !fg.Enabled(metav1alpha1.TiKVWorkerScaleToZero) || !tikvcfg.ResolveWorkerGroups(refs, fg).Has(obj.GetName()) {
			continue
		}
		requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(g)})
	}
	return requests
}
