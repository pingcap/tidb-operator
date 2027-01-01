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
	"fmt"
	"slices"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	metav1alpha1 "github.com/pingcap/tidb-operator/api/v2/meta/v1alpha1"
	coreutil "github.com/pingcap/tidb-operator/v2/pkg/apiutil/core/v1alpha1"
	tikvcfg "github.com/pingcap/tidb-operator/v2/pkg/configs/tikv"
	"github.com/pingcap/tidb-operator/v2/pkg/features"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/task/v3"
)

func CondWaitingForTiKVDetach(state State) task.Condition {
	return task.CondFunc(state.WaitingForTiKVDetach)
}

func TaskCheckTiKVDetached(state State) task.Task {
	return task.NameTaskFunc("CheckTiKVDetached", func(context.Context) task.Result {
		wg := state.Object()
		tikv := state.TiKV()
		var pending []string
		for _, kv := range tikv.InstanceSlice() {
			if !workerDetached(kv, wg, features.ForObject[scope.TiKV](tikv.Cluster(), kv)) {
				pending = append(pending, kv.Name)
			}
		}
		state.SetWaitingForTiKVDetach(len(pending) > 0)
		if len(pending) == 0 {
			return task.Complete().With("no pending TiKV detachments")
		}

		// Keep the condition stable across list order changes and bound its size.
		const maxNames = 10
		slices.Sort(pending)
		count := len(pending)
		if count > maxNames {
			pending = append(pending[:maxNames], "...")
		}
		msg := fmt.Sprintf("Waiting for %d TiKV instances to detach: %s", count, strings.Join(pending, ", "))
		if count == 1 {
			msg = fmt.Sprintf("Waiting for 1 TiKV instance to detach: %s", pending[0])
		}
		if coreutil.SetStatusCondition[scope.TiKVWorkerGroup](wg, metav1.Condition{
			Type:    v1alpha1.CondSynced,
			Status:  metav1.ConditionFalse,
			Reason:  v1alpha1.ReasonWaitingForTiKVDetach,
			Message: msg,
		}) {
			state.SetStatusChanged()
		}
		return task.Retry(defaultUpdateWaitTime).With("%s", msg)
	})
}

func workerDetached(kv *v1alpha1.TiKV, wg *v1alpha1.TiKVWorkerGroup, fg features.Gates) bool {
	records := coreutil.ReadWorkerGroupAttachments(kv)
	if records == nil {
		// A pre-upgrade TiKV may still use routes absent from its current spec.
		return false
	}
	record, found := records[wg.Name]
	if found && *record.Attached {
		// An old route can still target this service, even after a ref change.
		return false
	}
	if kv.Spec.RemoteWorkers == nil || !tikvcfg.ResolveWorkerGroups(kv.Spec.RemoteWorkers, fg).Has(wg.Name) {
		return true
	}
	// A referenced group needs confirmation for this exact scale-to-zero cycle.
	return fg.IsEnabled(metav1alpha1.TiKVWorkerScaleToZero) && found &&
		record.UID == wg.UID && record.Generation == wg.Generation
}
