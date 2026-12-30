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

package tikv

import (
	"k8s.io/apimachinery/pkg/api/meta"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	coreutil "github.com/pingcap/tidb-operator/v2/pkg/apiutil/core/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/controllers/common"
	"github.com/pingcap/tidb-operator/v2/pkg/controllers/tikv/tasks"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/task/v3"
)

func (r *Reconciler) NewRunner(state *tasks.ReconcileContext, reporter task.TaskReporter) task.TaskRunner {
	runner := task.NewTaskRunner(reporter,
		// get tikv
		common.TaskContextObject(state, r.Client),
		common.TaskTrack(state, r.Tracker),
		// refresh the abnormal_instance gauge, or clear it if the CR is gone
		common.TaskObserveInstance(state),
		// if it's deleted just return
		task.IfBreak(common.CondObjectHasBeenDeleted(state),
			tasks.TaskDeregisterTiKVClient(state, r.TiKVClientManager, r.ConfigReloadCache)),

		// get cluster info, FinalizerDel will use it
		common.TaskContextCluster(state, r.Client),
		common.TaskContextFeatureGates(state),

		// check whether it's paused
		task.IfBreak(common.CondClusterIsPaused(state)),

		// if the cluster is deleting, del all subresources and remove the finalizer directly
		task.IfBreak(common.CondClusterIsDeleting(state),
			common.TaskInstanceFinalizerDel(state, r.Client, tasks.SubresourceLister),
		),

		// return if cluster's status is not updated
		task.IfBreak(common.CondClusterPDAddrIsNotRegistered(state)),

		// Record deletion intent before considering any persisted status.
		task.IfBreak(ObjectIsDeletingAndNotOffline(state), common.TaskSetOffline(state, r.Client)),
		// get pod and check whether the cluster is suspending
		common.TaskValidateInstanceName(state),
		common.TaskContextPod(state, r.Client),
		// get info from pd
		tasks.TaskContextInfoFromPD(state, r.PDClientManager),
		task.IfBreak(task.CondFunc(func() bool {
			return !state.PDSynced && coreutil.IsOffline[scope.TiKV](state.Object()) && !coreutil.ShouldSuspendCompute(state.Cluster())
		})),

		// Persist the transition first so the cache TTL survives restarts.
		task.IfBreak(tasks.RemovalStatusChanged(state),
			tasks.TaskRecordRemoval(state),
			common.TaskStatusPersister(state, r.Client),
		),
		task.IfBreak(task.CondFunc(func() bool { return state.RemovalConfirmed && state.Object().DeletionTimestamp.IsZero() }),
			tasks.TaskDeleteConfirmedInstance(state, r.Client),
		),
		// Recheck PD on every retry, including after the cache TTL expires.
		task.IfBreak(ObjectIsDeletingAndStoreIsOfflined(state),
			tasks.TaskEndEvictLeader(state, r.PDClientManager),
			tasks.TaskWaitCacheTTLAfterStoreRemoved(state),
			common.TaskInstanceFinalizerDel(state, r.Client, tasks.SubresourceLister),
		),

		common.TaskFinalizerAdd(state, r.Client),
		common.TaskInstanceConditionVolumeCapacityExceedsRequest(state, r.Client),
		common.TaskInstanceConditionSuspended(state),

		// check whether the cluster is suspending
		// if cluster is suspending, we cannot handle any tikv deletion
		task.IfBreak(common.CondClusterIsSuspending(state),
			// NOTE: suspend tikv pod should delete with grace peroid
			// TODO(liubo02): combine with the common one
			common.TaskInstanceConditionSynced(state),
			common.TaskInstanceConditionReady(state),
			common.TaskInstanceConditionRunning(state),
			task.If(PDIsSynced(state), tasks.TaskOfflineCondition(state)),
			common.TaskStatusPersister(state, r.Client),
			tasks.TaskSuspendPod(state, r.Client),
		),

		// normal process
		tasks.TaskStoreLimitAdjust(state, r.Client, r.PDClientManager),
		tasks.TaskOfflineStore(state, r.PDClientManager, r.Client),
		task.If(tasks.CondNeedsTiKVWorkers(state),
			common.TaskContextClusterInstanceSlice[scope.TiKVWorker](state.TiKVWorker(), r.Client),
			common.TaskContextClusterGroupSlice[scope.TiKVWorkerGroup](state.TiKVWorker(), r.Client),
		),
		tasks.TaskConfigMap(state, r.Client, r.TiKVClientManager, r.ConfigReloadCache, r.EventRecorder),
		common.TaskPVC(state, r.Client, r.VolumeModifierFactory, tasks.PVCBuilder()),
		tasks.TaskPod(state, r.Client, r.PDClientManager, r.EventRecorder),
		tasks.TaskStoreLabels(state, r.Client, r.PDClientManager),
		tasks.TaskEvictLeader(state, r.PDClientManager),
		common.TaskInstanceConditionSynced(state),
		// only set ready if pd is synced
		task.If(PDIsSynced(state),
			common.TaskInstanceConditionReady(state),
			tasks.TaskOfflineCondition(state),
		),
		common.TaskInstanceConditionRunning(state),
		tasks.TaskStatus(state, r.Client),
	)

	return runner
}

func ObjectIsDeletingAndStoreIsOfflined(state *tasks.ReconcileContext) task.Condition {
	return task.CondFunc(func() bool {
		return state.RemovalConfirmed && !state.Object().GetDeletionTimestamp().IsZero() &&
			meta.IsStatusConditionTrue(state.Object().Status.Conditions, v1alpha1.StoreOfflinedConditionType)
	})
}

func ObjectIsDeletingAndNotOffline(state *tasks.ReconcileContext) task.Condition {
	return task.CondFunc(func() bool {
		obj := state.Object()
		return !obj.GetDeletionTimestamp().IsZero() && !coreutil.IsOffline[scope.TiKV](obj)
	})
}

func PDIsSynced(state *tasks.ReconcileContext) task.Condition {
	return task.CondFunc(func() bool {
		return state.PDSynced
	})
}
