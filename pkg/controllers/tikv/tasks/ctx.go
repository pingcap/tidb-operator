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

	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	metav1alpha1 "github.com/pingcap/tidb-operator/api/v2/meta/v1alpha1"
	coreutil "github.com/pingcap/tidb-operator/v2/pkg/apiutil/core/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/features"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
	pdv1 "github.com/pingcap/tidb-operator/v2/pkg/timanager/apis/pd/v1"
	pdm "github.com/pingcap/tidb-operator/v2/pkg/timanager/pd"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/podutil"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/task/v3"
)

type ReconcileContext struct {
	State

	ShouldEvictLeader bool
	LeaderEvicting    bool

	PDSynced bool

	Store *pdv1.Store

	// IsStoreReady will be set only when pd is synced and the store is ok
	// It may be outdated so the tikv is healthy only when the pod is also available
	// If it's true and the pod is ready but not available,
	// the operator will retry to avoid unexpectedly missing next reconciliation
	IsStoreReady bool
}

// GetStoreID returns the store ID for PD operations
func (r *ReconcileContext) GetStoreID() string {
	if r.Store == nil {
		return ""
	}
	return r.Store.ID
}

// StoreNotExists returns true if the store does not exist in PD
func (r *ReconcileContext) StoreNotExists() bool {
	return r.Store == nil
}

func TaskContextInfoFromPD(state *ReconcileContext, cm pdm.PDClientManager) task.Task {
	return task.NameTaskFunc("ContextInfoFromPD", func(ctx context.Context) task.Result {
		ck := state.Cluster()
		c, ok := pdm.GetSyncedClient(cm, ck)
		if !ok {
			if coreutil.ShouldSuspendCompute(ck) && state.Pod() == nil {
				return task.Complete().With("suspended instance does not need a pd client")
			}
			// We have to retry here because the store may be removed and cannot trigger the changes
			return task.Retry(defaultTaskWaitDuration).With("pd client is not registered")
		}
		state.PDSynced = true

		tikv := state.Object()
		addr := coreutil.InstanceAdvertiseAddress[scope.TiKV](ck, tikv, coreutil.TiKVClientPort(tikv))
		s, err := c.Stores().Get(addr)
		if err != nil {
			if !errors.IsNotFound(err) {
				return task.Fail().With("failed to get store info: %v", err)
			}
			return task.Complete().With("store does not exist")
		}

		state.Store = s
		state.SetStoreState(s.NodeState)
		state.SetLeaderCount(s.LeaderCount)
		state.SetRegionCount(s.RegionCount)
		state.SetStoreBusy(s.IsBusy)
		state.IsStoreReady = IsStoreReady(state)
		pod := state.Pod()
		if state.IsStoreReady && podutil.IsAvailable(pod, storeStatusStabilizationSeconds, metav1.Now()) {
			state.SetHealthy()
		}

		if features.ForObject[scope.TiKV](state.Cluster(), state.Object()).IsEnabled(metav1alpha1.UseTiKVReadyAPI) {
			// always set it as healthy
			state.SetHealthy()
		}

		// TODO: cache evict leader scheduler info, then we don't need to check suspend here
		if coreutil.ShouldSuspendCompute(state.Cluster()) {
			return task.Complete().With("cluster is suspending")
		}

		scheduler, err := c.Underlay().GetEvictLeaderScheduler(ctx, state.Store.ID)
		if err != nil {
			return task.Fail().With("pd is unexpectedly crashed: %v", err)
		}
		if scheduler != "" {
			state.LeaderEvicting = true
		}

		return task.Complete().With("get store info, state: %s, leader count: %v, region count: %v, busy: %v, leader evicting: %v",
			state.GetStoreState(),
			state.GetLeaderCount(),
			state.GetRegionCount(),
			state.IsStoreBusy(),
			state.LeaderEvicting,
		)
	})
}

func CondNeedsTiKVWorkers(state State) task.Condition {
	return task.CondFunc(func() bool {
		return state.Object().Spec.RemoteWorkers != nil && features.ForObject[scope.TiKV](state.Cluster(), state.Object()).IsEnabled(metav1alpha1.TiKVWorkerScaleToZero)
	})
}
