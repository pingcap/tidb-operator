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

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	meta "github.com/pingcap/tidb-operator/api/v2/meta/v1alpha1"
	coreutil "github.com/pingcap/tidb-operator/v2/pkg/apiutil/core/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/client"
	"github.com/pingcap/tidb-operator/v2/pkg/controllers/common"
	"github.com/pingcap/tidb-operator/v2/pkg/features"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
	pdm "github.com/pingcap/tidb-operator/v2/pkg/timanager/pd"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/task/v3"
)

const (
	defaultLeaderEvictTimeout = 5 * time.Minute
	jitter                    = 10 * time.Second
)

func TaskOfflineStore(state *ReconcileContext, m pdm.PDClientManager, c client.Client) task.Task {
	return task.NameTaskFunc("OfflineStore", func(ctx context.Context) task.Result {
		if !state.PDSynced {
			return task.Wait().With("pd is not synced")
		}

		tikv := state.Object()
		isOffline := coreutil.IsOffline[scope.TiKV](tikv)

		// If the store is nil, it means the store has been deleted or not created yet.
		// No need to check if leaders are evicted.
		if state.Store != nil && isOffline && !features.ForCluster(state.Cluster()).IsEnabled(meta.TiKVSequentialScaleIn) {
			state.ShouldEvictLeader = true

			if err := CheckTiKVLeadersEvictedOrTimeout(tikv, defaultLeaderEvictTimeout); err != nil {
				return task.Retry(offlineRetryInterval(tikv)).
					With("waiting for leaders evicted or timeout: %v", err)
			}
		}

		pc, ok := pdm.GetSyncedClient(m, state.Cluster())
		if !ok {
			return task.Wait().With("pd client is not registered")
		}

		isSelected := !features.ForCluster(state.Cluster()).IsEnabled(meta.TiKVSequentialScaleIn) ||
			tikv.Annotations[v1alpha1.AnnoKeySelectedToDelete] == v1alpha1.AnnoValTrue

		if err := common.TaskOfflineStore[scope.TiKV](
			ctx,
			pc.Underlay(),
			tikv,
			state.GetStoreID(),
			state.GetStoreState(),
			isSelected,
		); err != nil {
			// refresh store state
			pc.Stores().Refresh()

			if task.IsWaitError(err) {
				return task.Wait().With("%v", err)
			}

			// PD may reject scale-in while there are too few stores. Keep
			// reconciling routes even during deletion or after the last ref was removed.
			if isOffline && features.ForObject[scope.TiKV](state.Cluster(), state.Object()).IsEnabled(meta.TiKVWorkerScaleToZero) {
				return task.Retry(0).With("cannot offline store: %v", err)
			}
			return task.Fail().With("%v", err)
		}

		// Release the persisted selection only after the PD-backed offline task
		// confirms cancellation (or that the store has already been removed).
		if !isOffline && tikv.Annotations[v1alpha1.AnnoKeySelectedToDelete] == v1alpha1.AnnoValTrue {
			updated := tikv.DeepCopy()
			delete(updated.Annotations, v1alpha1.AnnoKeySelectedToDelete)
			patch := ctrlclient.MergeFromWithOptions(tikv, ctrlclient.MergeFromWithOptimisticLock{})
			if err := c.Patch(ctx, updated, patch); err != nil {
				return task.Fail().With("cannot clear selected-to-delete annotation: %v", err)
			}
			*tikv = *updated
		}

		return task.Complete().With("offline is completed or no need, spec.offline: %v", isOffline)
	})
}

// The runner takes the longest retry interval. Do not let leader eviction
// delay a retryable config reload on a still-serving store.
func offlineRetryInterval(tikv *v1alpha1.TiKV) time.Duration {
	cond := coreutil.FindStatusCondition[scope.TiKV](tikv, v1alpha1.CondConfigReloaded)
	if cond != nil && cond.Status == metav1.ConditionFalse {
		switch cond.Reason {
		case v1alpha1.ReasonTiKVConfigContentMismatch, v1alpha1.ReasonTiKVConfigReloadFailed,
			v1alpha1.ReasonTiKVConfigReadFailed, v1alpha1.ReasonTiKVConfigApplyFailed,
			v1alpha1.ReasonTiKVConfigRuntimeStateUncertain:
			return defaultTaskWaitDuration
		}
	}
	return defaultLeaderEvictTimeout + jitter
}
