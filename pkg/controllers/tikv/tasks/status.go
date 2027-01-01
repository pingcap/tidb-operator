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

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	metav1alpha1 "github.com/pingcap/tidb-operator/api/v2/meta/v1alpha1"
	coreutil "github.com/pingcap/tidb-operator/v2/pkg/apiutil/core/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/client"
	"github.com/pingcap/tidb-operator/v2/pkg/features"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/compare"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/podutil"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/task/v3"
)

const (
	defaultTaskWaitDuration = 5 * time.Second
)

// TODO(liubo02): extract to common task
//
//nolint:gocyclo,staticcheck // refactor is possible
func TaskStatus(state *ReconcileContext, c client.Client) task.Task {
	return task.NameTaskFunc("Status", func(ctx context.Context) task.Result {
		needUpdate := state.IsStatusChanged()
		tikv := state.Object()
		pod := state.Pod()
		// ready condition is updated in previous task
		ready := coreutil.IsReady[scope.TiKV](tikv)

		needUpdate = syncSuspendCond(tikv) || needUpdate
		if state.Store != nil {
			needUpdate = compare.SetIfNotEmptyAndChanged(&tikv.Status.ID, state.Store.ID) || needUpdate
		}
		needUpdate = compare.SetIfNotEmptyAndChanged(&tikv.Status.State, string(state.GetStoreState())) || needUpdate
		needUpdate = compare.SetIfChanged(&tikv.Status.ObservedGeneration, tikv.Generation) || needUpdate
		needUpdate = compare.SetIfNotEmptyAndChanged(
			&tikv.Status.UpdateRevision,
			tikv.Labels[v1alpha1.LabelKeyInstanceRevisionHash],
		) || needUpdate

		if ready && !meta.IsStatusConditionFalse(tikv.Status.Conditions, v1alpha1.CondSynced) {
			needUpdate = compare.SetIfNotEmptyAndChanged(
				&tikv.Status.CurrentRevision,
				pod.Labels[v1alpha1.LabelKeyInstanceRevisionHash],
			) || needUpdate
		}

		if needUpdate {
			if err := c.Status().Update(ctx, tikv); err != nil {
				return task.Fail().With("cannot update status: %v", err)
			}
		}

		// If UseTiKVReadyAPI is enabled, no need to retry, just wait until pod is ready
		if !features.ForObject[scope.TiKV](state.Cluster(), state.Object()).IsEnabled(metav1alpha1.UseTiKVReadyAPI) {
			// pod available cannot be watched so that we have to retry
			if !ready && state.IsStoreReady && podutil.IsReady(pod) {
				return task.Retry(storeStatusStabilizationSeconds*time.Second).
					With("pod has not been ready for %ds, retry", storeStatusStabilizationSeconds)
			}
		}

		if state.IsPodTerminating() {
			return task.Retry(defaultTaskWaitDuration).With("pod is terminating, retry after it's terminated")
		}

		// TODO: use a condition to refactor it
		if !ready || tikv.Status.ID == "" {
			return task.Wait().With("tikv may not be ready, wait")
		}

		return task.Complete().With("status is synced")
	})
}

func syncSuspendCond(tikv *v1alpha1.TiKV) bool {
	// always set it as unsuspended
	return meta.SetStatusCondition(&tikv.Status.Conditions, metav1.Condition{
		Type:               v1alpha1.CondSuspended,
		Status:             metav1.ConditionFalse,
		ObservedGeneration: tikv.Generation,
		Reason:             v1alpha1.ReasonUnsuspended,
		Message:            "instance is not suspended",
	})
}
