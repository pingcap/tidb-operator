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
	"context"
	"time"

	"github.com/go-logr/logr"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	metav1alpha1 "github.com/pingcap/tidb-operator/api/v2/meta/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/action"
	"github.com/pingcap/tidb-operator/v2/pkg/apicall"
	coreutil "github.com/pingcap/tidb-operator/v2/pkg/apiutil/core/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/client"
	"github.com/pingcap/tidb-operator/v2/pkg/features"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
	"github.com/pingcap/tidb-operator/v2/pkg/updater"
	"github.com/pingcap/tidb-operator/v2/pkg/updater/policy"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/task/v3"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/tracker"
)

const (
	defaultUpdateWaitTime = time.Second * 30
)

// TaskUpdater is a task to scale or update TiKV instances when spec of TiKVGroup is changed.
func TaskUpdater(state *ReconcileContext, c client.Client, af tracker.AllocateFactory) task.Task {
	return task.NameTaskFunc("Updater", func(ctx context.Context) task.Result {
		logger := logr.FromContextOrDiscard(ctx)
		kvg := state.Object()
		// Only the instance controller has a fresh PD observation. Keep the
		// generic updater from classifying a persisted condition as deleted.
		for _, kv := range state.InstanceSlice() {
			if !kv.DeletionTimestamp.IsZero() {
				continue
			}
			_, deferred := kv.Annotations[v1alpha1.AnnoKeyDeferDelete]
			if meta.IsStatusConditionTrue(kv.Status.Conditions, v1alpha1.StoreOfflinedConditionType) ||
				(deferred && coreutil.IsOffline[scope.TiKV](kv)) {
				return task.Retry(defaultUpdateWaitTime).With("waiting for TiKV %s to verify removal with PD", kv.Name)
			}
		}

		checker := action.NewUpgradeChecker[scope.TiKVGroup](c, state.Cluster(), logger)

		if needVersionUpgrade(kvg) && !checker.CanUpgrade(ctx, kvg) {
			// TODO(liubo02): change to Wait
			return task.Retry(defaultUpdateWaitTime).With("wait until preconditions of upgrading is met")
		}

		retryAfter := coreutil.RetryIfInstancesReadyButNotAvailable[scope.TiKV](
			state.InstanceSlice(),
			coreutil.MinReadySeconds[scope.TiKVGroup](kvg),
		)
		if retryAfter != 0 {
			return task.Retry(retryAfter).With("wait until no instances is ready but not available")
		}

		var topos []v1alpha1.ScheduleTopology
		for _, p := range kvg.Spec.SchedulePolicies {
			switch p.Type {
			case v1alpha1.SchedulePolicyTypeEvenlySpread:
				topos = p.EvenlySpread.Topologies
			default:
				// do nothing
			}
		}

		updateRevision, _, _ := state.Revision()

		kvs := state.InstanceSlice()

		topoPolicy, err := policy.NewTopologyPolicy[scope.TiKV](topos, updateRevision, kvs...)
		if err != nil {
			return task.Fail().With("invalid topo policy, it should be validated: %v", err)
		}

		var instances []string
		for _, in := range kvs {
			instances = append(instances, in.Name)
		}

		allocator := af.New(kvg.Namespace, kvg.Name, instances...)
		wait, err := updater.New[scope.TiKV]().
			WithInstances(kvs...).
			WithDesired(int(coreutil.Replicas[scope.TiKVGroup](kvg))).
			WithClient(c).
			WithMaxSurge(0).
			WithMaxUnavailable(1).
			WithRevision(updateRevision).
			WithNewFactory(TiKVNewer(kvg, updateRevision, state.FeatureGates())).
			WithAddHooks(
				updater.AllocateName[scope.TiKV](allocator),
				topoPolicy,
			).
			WithDelHooks(topoPolicy).
			WithUpdateHooks(topoPolicy).
			WithScaleInPreferPolicy(
				topoPolicy.PolicyScaleIn(),
			).
			WithMinReadySeconds(coreutil.MinReadySeconds[scope.TiKVGroup](kvg)).
			Build().
			Do(ctx)
		if err != nil {
			return task.Fail().With("cannot update instances: %v", err)
		}
		if wait {
			return task.Wait().With("wait for all instances ready")
		}
		return task.Complete().With("all instances are synced")
	})
}

func needVersionUpgrade(kvg *v1alpha1.TiKVGroup) bool {
	return kvg.Spec.Template.Spec.Version != kvg.Status.Version && kvg.Status.Version != ""
}

func TiKVNewer(kvg *v1alpha1.TiKVGroup, rev string, fg features.Gates) updater.NewFactory[*v1alpha1.TiKV] {
	return updater.NewFunc[*v1alpha1.TiKV](func() *v1alpha1.TiKV {
		spec := kvg.Spec.Template.Spec.DeepCopy()

		tikv := &v1alpha1.TiKV{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: kvg.Namespace,
				// Name will be allocated by updater.AllocateName
				Labels:      coreutil.InstanceLabels[scope.TiKVGroup](kvg, rev),
				Annotations: coreutil.InstanceAnnotations[scope.TiKVGroup](kvg),
				Finalizers:  []string{metav1alpha1.Finalizer},
				OwnerReferences: []metav1.OwnerReference{
					*metav1.NewControllerRef(kvg, v1alpha1.SchemeGroupVersion.WithKind("TiKVGroup")),
				},
			},
			Spec: v1alpha1.TiKVSpec{
				Cluster:          kvg.Spec.Cluster,
				Features:         kvg.Spec.Features,
				Subdomain:        coreutil.HeadlessServiceName[scope.TiKVGroup](kvg),
				TiKVTemplateSpec: *spec,
				Offline:          ptr.To(false),
			},
		}
		if fg.Enabled(metav1alpha1.ClusterSubdomain) {
			tikv.Spec.Subdomain = coreutil.ClusterSubdomain(kvg.Spec.Cluster.Name)
		}

		return tikv
	})
}

// TaskOfflineGroup keeps the peer Service until the instance controllers have
// confirmed removal and deleted the stores. Whole-cluster teardown bypasses it.
func TaskOfflineGroup(state *ReconcileContext, c client.Client) task.Task {
	return task.NameTaskFunc("OfflineGroup", func(ctx context.Context) task.Result {
		for _, kv := range state.InstanceSlice() {
			if !kv.DeletionTimestamp.IsZero() || coreutil.IsOffline[scope.TiKV](kv) {
				continue
			}
			if err := apicall.SetOffline[scope.TiKV](ctx, c, kv); err != nil {
				return task.Fail().With("cannot mark TiKV %s offline: %v", kv.Name, err)
			}
		}
		return task.Retry(defaultUpdateWaitTime).With("waiting for TiKV instances to confirm removal with PD")
	})
}
