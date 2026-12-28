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

package tso

import (
	"github.com/pingcap/tidb-operator/v2/pkg/controllers/common"
	"github.com/pingcap/tidb-operator/v2/pkg/controllers/tso/tasks"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/task/v3"
)

func (r *Reconciler) NewRunner(state *tasks.ReconcileContext, reporter task.TaskReporter) task.TaskRunner {
	runner := task.NewTaskRunner(reporter,
		// get tso
		common.TaskContextObject(state, r.Client),
		common.TaskTrack(state, r.Tracker),
		// refresh the abnormal_instance gauge, or clear it if the CR is gone
		common.TaskObserveInstance(state),
		// if it's gone just return
		task.IfBreak(common.CondObjectHasBeenDeleted(state)),

		// get cluster
		common.TaskContextCluster(state, r.Client),
		common.TaskContextFeatureGates(state),
		// if it's paused just return
		task.IfBreak(common.CondClusterIsPaused(state)),
		// if the cluster is deleting, del all subresources and remove the finalizer directly
		task.IfBreak(common.CondClusterIsDeleting(state),
			common.TaskInstanceFinalizerDel(state, r.Client, common.DefaultInstanceSubresourceLister),
		),
		// return if cluster's status is not updated
		task.IfBreak(common.CondClusterPDAddrIsNotRegistered(state)),

		// get info from pd
		// tasks.TaskContextInfoFromPD(state, r.PDClientManager),
		task.IfBreak(common.CondObjectIsDeleting(state),
			common.TaskInstanceFinalizerDel(state, r.Client, common.DefaultInstanceSubresourceLister),
			// TODO(liubo02): if the finalizer has been removed, no need to update status
			common.TaskInstanceConditionSynced(state),
			common.TaskInstanceConditionReady(state),
			common.TaskInstanceConditionRunning(state),
			common.TaskStatusPersister(state, r.Client),
		),
		common.TaskFinalizerAdd(state, r.Client),

		// get pod
		common.TaskValidateInstanceName(state),
		common.TaskContextPod(state, r.Client),
		common.TaskInstanceConditionVolumeCapacityExceedsRequest(state, r.Client),
		common.TaskInstanceConditionSuspended(state),

		task.IfBreak(
			common.CondClusterIsSuspending(state),
			common.TaskInstanceConditionSynced(state),
			common.TaskInstanceConditionReady(state),
			common.TaskInstanceConditionRunning(state),
			common.TaskStatusPersister(state, r.Client),
			common.TaskSuspendPod(state, r.Client),
		),

		// get peers
		common.TaskContextPeerSlice(state, r.Client),
		// init client
		tasks.TaskContextClient(state, r.PDClientManager, r.TSOClientManager),

		tasks.TaskConfigMap(state, r.Client),
		common.TaskPVC(state, r.Client, r.VolumeModifierFactory, common.DefaultPVCBuilder[scope.TSO]()),
		tasks.TaskPod(state, r.Client, r.EventRecorder),
		common.TaskInstanceConditionSynced(state),
		common.TaskInstanceConditionReady(state),
		common.TaskInstanceConditionRunning(state),
		tasks.TaskStatus(state, r.Client),
	)

	return runner
}
