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

	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	metav1alpha1 "github.com/pingcap/tidb-operator/api/v2/meta/v1alpha1"
	coreutil "github.com/pingcap/tidb-operator/v2/pkg/apiutil/core/v1alpha1"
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
	// RemovalConfirmed is valid only for this reconcile and a live PD observation.
	RemovalConfirmed bool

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
		s, err := lookupStore(ctx, state, c, addr)
		if err != nil {
			return task.Fail().With("failed to get store info: %v", err)
		}

		if s == nil {
			return task.Complete().With("no registered store")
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

		if state.FeatureGates().Enabled(metav1alpha1.UseTiKVReadyAPI) {
			// always set it as healthy
			state.SetHealthy()
		}

		// TODO: cache evict leader scheduler info, then we don't need to check suspend here
		if state.RemovalConfirmed {
			return task.Complete().With("PD confirms removal of store %s", s.ID)
		}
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

		if coreutil.IsOffline[scope.TiKV](tikv) {
			return task.Retry(defaultTaskWaitDuration).With("waiting for PD store %s removal, current state %s", s.ID, s.NodeState)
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
		return state.Object().Spec.RemoteWorkers != nil && state.FeatureGates().Enabled(metav1alpha1.TiKVWorkerScaleToZero)
	})
}

// The informer can be stale across restarts or cancellation. Use a fresh list
// including tombstones for lifecycle decisions, checking both address and ID.
func lookupStore(ctx context.Context, state *ReconcileContext, c pdm.PDClient, addr string) (*pdv1.Store, error) {
	kv := state.Object()
	offline := coreutil.IsOffline[scope.TiKV](kv)
	if !offline && !meta.IsStatusConditionTrue(kv.Status.Conditions, v1alpha1.StoreOfflinedConditionType) {
		s, err := c.Stores().Get(addr)
		if errors.IsNotFound(err) {
			return nil, nil
		}
		return s, err
	}
	stores, err := pdm.NewStoreLister(kv.Spec.Cluster.Name, c.Underlay()).List(ctx)
	if err != nil {
		return nil, fmt.Errorf("waiting for PD to confirm TiKV removal: %w", err)
	}
	store, err := matchStore(stores, addr, kv.Status.ID)
	if err != nil {
		return nil, err
	}
	if store == nil {
		if kv.Status.State != "" || (state.Pod() != nil && state.Pod().Status.StartTime != nil) {
			return nil, fmt.Errorf("cannot confirm that TiKV %s never registered a store", kv.Name)
		}
		state.RemovalConfirmed = offline
		return nil, nil
	}
	state.RemovalConfirmed = offline && store.NodeState == pdv1.NodeStateRemoved && store.State == pdv1.StoreStateTombstone
	return store, nil
}

func matchStore(stores *pdv1.StoreList, addr, id string) (*pdv1.Store, error) {
	var match *pdv1.Store
	for i := range stores.Items {
		s := &stores.Items[i]
		if s.Name != addr && (id == "" || s.ID != id) {
			continue
		}
		if match != nil || s.Name != addr || s.ID == "" || s.ID == "0" || (id != "" && s.ID != id) {
			return nil, fmt.Errorf("ambiguous PD store identity for %s (expected ID %s)", addr, id)
		}
		if (s.NodeState == pdv1.NodeStateRemoved) != (s.State == pdv1.StoreStateTombstone) ||
			(id == "" && s.NodeState == pdv1.NodeStateRemoved) {
			return nil, fmt.Errorf("cannot confirm tombstone for store %s at %s", id, addr)
		}
		match = s
	}
	if match == nil && id != "" {
		return nil, fmt.Errorf("waiting for PD confirmation of store %s at %s", id, addr)
	}
	return match, nil
}
