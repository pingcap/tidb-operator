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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	metav1alpha1 "github.com/pingcap/tidb-operator/api/v2/meta/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/action"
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

		// A pure volume expansion/VAC change must not be blocked forever
		// by a single NotReady instance: the serial maxUnavailable=1
		// path updates the unhealthy instance first, its
		// currentRevision does not advance while it stays NotReady, and
		// the executor then waits at available == desired-1 forever.
		// canParallelVolumeUpdate is fail-closed (see volume_update.go):
		// only when every outdated instance differs from the desired
		// instance solely by volume storage/VAC and at least one
		// instance is genuinely unready (CondReady != True — never
		// coreutil.IsReady, see volume_update.go) may the remaining
		// instances be updated in parallel in this single run. A fully
		// ready group always stays on the serial path.
		// maxUnavailable stays 1, so scale-in/scale-out keep their
		// existing strict semantics. The version-upgrade gate above
		// and RetryIfInstancesReadyButNotAvailable intentionally run
		// before this check unchanged: a pending version upgrade whose
		// preconditions are unmet still retries, and one whose
		// preconditions are met still fails isVolumeResizeOrVACOnly on
		// the version field for any instance not already upgraded, so
		// a stuck version upgrade is never parallelized.
		allowParallel := canParallelVolumeUpdate(kvg, kvs, updateRevision, state.FeatureGates())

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
			WithAllowParallelInPlaceUpdate(allowParallel).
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
