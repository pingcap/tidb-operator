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

package pdgroup

import (
	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/controllers/common"
	"github.com/pingcap/tidb-operator/v2/pkg/controllers/pdgroup/tasks"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/task/v3"
)

func (r *Reconciler) NewRunner(state *tasks.ReconcileContext, reporter task.TaskReporter) task.TaskRunner {
	runner := task.NewTaskRunner(reporter,
		// get pdgroup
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

		// get all pds
		common.TaskContextSlice(state, r.Client),

		task.IfBreak(common.CondObjectIsDeleting(state),
			tasks.TaskFinalizerDel(state, r.Client),
			common.TaskGroupConditionReady(state),
			common.TaskGroupConditionSynced(state),
			common.TaskStatusRevisionAndReplicas(state),
			common.TaskStatusPersister(state, r.Client),
		),
		common.TaskFinalizerAdd(state, r.Client),

		common.TaskRevision(state, r.Client, revisionParent),

		task.IfBreak(
			common.CondClusterIsSuspending(state),
			common.TaskGroupConditionSuspended(state),
			common.TaskGroupConditionReady(state),
			common.TaskGroupConditionSynced(state),
			common.TaskStatusPersister(state, r.Client),
		),
		tasks.TaskContextPDClient(state, r.PDClientManager),
		tasks.TaskBoot(state, r.Client),
		tasks.TaskService(state, r.Client),
		tasks.TaskContextPDMSDependencies(state, r.Client),
		tasks.TaskModeSwitch(state, r.TSOClientManager),
		task.IfBreak(
			tasks.CondModeSwitchBlocked(state),
			common.TaskGroupStatusSelector(state),
			common.TaskGroupConditionSuspended(state),
			common.TaskGroupConditionReady(state),
			common.TaskGroupConditionSynced(state),
			common.TaskStatusRevisionAndReplicas(state),
			common.TaskStatusPersister(state, r.Client),
		),
		tasks.TaskUpdater(state, r.Client, r.AllocateFactory),
		common.TaskGroupStatusSelector(state),
		common.TaskGroupConditionSuspended(state),
		common.TaskGroupConditionReady(state),
		common.TaskGroupConditionSynced(state),
		common.TaskStatusRevisionAndReplicas(state),
		common.TaskStatusPersister(state, r.Client),
	)

	return runner
}

// Bootstrapping a PD group must not trigger a rolling update.
func revisionParent(group *v1alpha1.PDGroup) *v1alpha1.PDGroup {
	parent := group.DeepCopy()
	parent.Spec.Bootstrapped = false
	return parent
}
