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

package tiproxy

import (
	"context"

	"github.com/pingcap/tidb-operator/v2/pkg/controllers/common"
	"github.com/pingcap/tidb-operator/v2/pkg/controllers/tiproxy/tasks"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/task/v3"
)

func (r *Reconciler) NewRunner(state *tasks.ReconcileContext, reporter task.TaskReporter) task.TaskRunner {
	runner := task.NewTaskRunner(reporter,
		// get tiproxy
		common.TaskContextObject(state, r.Client),
		common.TaskTrack(state, r.Tracker),
		// refresh the abnormal_instance gauge, or clear it if the CR is gone
		common.TaskObserveInstance(state),
		// if it's deleted just return
		task.IfBreak(common.CondObjectHasBeenDeleted(state)),

		// get cluster info, FinalizerDel will use it
		common.TaskContextCluster(state, r.Client),
		common.TaskContextFeatureGates(state),
		// if it's paused just return
		task.IfBreak(common.CondClusterIsPaused(state)),
		// if the cluster is deleting, del all subresources and remove the finalizer directly
		task.IfBreak(common.CondClusterIsDeleting(state),
			common.TaskInstanceFinalizerDel(state, r.Client, common.DefaultInstanceSubresourceLister),
		),
		common.TaskContextPod(state, r.Client),
		// return if cluster's status is not updated
		task.IfBreak(common.CondClusterPDAddrIsNotRegistered(state)),

		task.IfBreak(tasks.CondOfflineScaleInDrainComplete(state),
			tasks.TaskDeleteOfflinedTiProxy(state, r.Client),
		),

		task.IfBreak(tasks.CondObjectIsOfflineForGracefulScaleIn(state),
			tasks.TaskContextInfoFromTiProxy(state, r.Client),
			tasks.TaskOfflineScaleInDrain(state, r.Client),
			common.TaskInstanceConditionSynced(state),
			common.TaskInstanceConditionReady(state),
			common.TaskInstanceConditionRunning(state),
			// Drain may keep the pod deliberately unhealthy. Persist status here instead
			// of tasks.TaskStatus, which would Retry on not-ready and fight drain requeue.
			common.TaskStatusPersister(state, r.Client),
		),

		task.IfBreak(common.CondObjectIsDeleting(state),
			tasks.TaskDrainPodForDelete(state, r.Client),
			task.If(task.CondFunc(func() bool { return state.Pod() == nil }),
				common.TaskInstanceFinalizerDel(state, r.Client, common.DefaultInstanceSubresourceLister),
			),
			// TODO(liubo02): if the finalizer has been removed, no need to update status
			common.TaskInstanceConditionSynced(state),
			common.TaskInstanceConditionReady(state),
			common.TaskInstanceConditionRunning(state),
			// See offline drain branch: avoid TaskStatus not-ready Retry during graceful delete.
			common.TaskStatusPersister(state, r.Client),
		),
		common.TaskValidateInstanceName(state),
		tasks.TaskClearHPAScaleInAnnotation(state, r.Client),
		common.TaskFinalizerAdd(state, r.Client),
		common.TaskInstanceConditionVolumeCapacityExceedsRequest(state, r.Client),
		common.TaskInstanceConditionSuspended(state),

		// check whether the cluster is suspending
		task.IfBreak(common.CondClusterIsSuspending(state),
			common.TaskInstanceConditionSynced(state),
			common.TaskInstanceConditionReady(state),
			common.TaskInstanceConditionRunning(state),
			common.TaskStatusPersister(state, r.Client),
			common.TaskSuspendPod(state, r.Client),
		),

		// normal process
		task.IfBreak(tasks.CondTiProxyNeedsScaleInRevive(state),
			tasks.TaskContextInfoFromTiProxy(state, r.Client),
			tasks.TaskReviveFromScaleIn(state, r.Client),
		),
		tasks.TaskContextInfoFromTiProxy(state, r.Client),
		tasks.TaskConfigMap(state, r.Client),
		common.TaskPVC(state, r.Client, r.VolumeModifierFactory, tasks.PVCBuilder()),
		tasks.TaskPod(state, r.Client, r.EventRecorder),
		// Custom labels are available from the startup config, while Node labels can only be added after scheduling.
		common.TaskServerLabels(state, r.Client, r.PDClientManager, func(ctx context.Context, labels map[string]string) error {
			return state.TiProxyClient.SetLabels(ctx, labels)
		}),
		common.TaskInstanceConditionSynced(state),
		common.TaskInstanceConditionReady(state),
		common.TaskInstanceConditionRunning(state),
		tasks.TaskStatus(state, r.Client),
	)

	return runner
}
