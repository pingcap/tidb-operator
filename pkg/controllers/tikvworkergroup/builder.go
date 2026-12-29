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

package tikvworkergroup

import (
	"github.com/pingcap/tidb-operator/v2/pkg/controllers/common"
	"github.com/pingcap/tidb-operator/v2/pkg/controllers/tikvworkergroup/tasks"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/task/v3"
)

func (r *Reconciler) NewRunner(state *tasks.ReconcileContext, reporter task.TaskReporter) task.TaskRunner {
	waitingForDetach := tasks.CondWaitingForTiKVDetach(state)
	runner := task.NewTaskRunner(reporter,
		// get tikv worker group
		common.TaskContextObject(state, r.Client),
		// if it's gone just return
		task.IfBreak(common.CondObjectHasBeenDeleted(state)),

		// get cluster
		common.TaskContextCluster(state, r.Client),
		common.TaskContextFeatureGates(state),
		// if it's paused just return
		task.IfBreak(common.CondClusterIsPaused(state)),
		task.IfBreak(common.CondGroupIsNotProgressing(state)),
		task.IfBreak(common.CondFeatureGatesIsNotSynced(state)),

		// get all tikv workers
		common.TaskContextSlice(state, r.Client),

		task.IfBreak(common.CondObjectIsDeleting(state),
			common.TaskGroupFinalizerDel(state, r.Client),
			common.TaskGroupConditionReady(state),
			common.TaskGroupConditionSynced(state),
			common.TaskStatusRevisionAndReplicas(state),
			common.TaskStatusPersister(state, r.Client),
		),
		common.TaskFinalizerAdd(state, r.Client),

		task.IfBreak(
			common.CondClusterIsSuspending(state),
			common.TaskGroupConditionSuspended(state),
			common.TaskGroupConditionReady(state),
			common.TaskGroupConditionSynced(state),
			common.TaskStatusPersister(state, r.Client),
		),

		tasks.TaskContextTiKVs(state, r.Client),
		common.TaskRevision(state, r.Client),
		tasks.TaskService(state, r.Client),
		tasks.TaskCheckTiKVDetached(state),
		task.IfNot(waitingForDetach, tasks.TaskUpdater(state, r.Client, r.AllocateFactory)),
		common.TaskGroupStatusSelector(state),
		common.TaskGroupConditionSuspended(state),
		common.TaskGroupConditionReady(state),
		task.IfNot(waitingForDetach, common.TaskGroupConditionSynced(state)),
		common.TaskStatusRevisionAndReplicas(state),
		common.TaskStatusPersister(state, r.Client),
	)

	return runner
}
