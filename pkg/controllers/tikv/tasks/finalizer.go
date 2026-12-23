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

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/utils/ptr"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	coreutil "github.com/pingcap/tidb-operator/v2/pkg/apiutil/core/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/client"
	"github.com/pingcap/tidb-operator/v2/pkg/controllers/common"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
	"github.com/pingcap/tidb-operator/v2/pkg/timanager"
	pdv1 "github.com/pingcap/tidb-operator/v2/pkg/timanager/apis/pd/v1"
	tikvm "github.com/pingcap/tidb-operator/v2/pkg/timanager/tikv"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/task/v3"
)

const (
	// for deleted store, we'll set grace period to the default
	// 30s for prestop hook and 30s for tikv
	defaultGracePeriod = 60
)

var SubresourceLister = common.NewSubresourceLister(
	common.NewSubresource[corev1.PodList](client.GracePeriodSeconds(defaultGracePeriod)),
	common.NewSubresource[corev1.ConfigMapList](),
	common.NewSubresource[corev1.PersistentVolumeClaimList](),
)

// TaskWaitCacheTTLAfterStoreRemoved keeps the Pod alive until TiDB's region cache
// expires. The Offlined condition must be persisted before running this task.
func TaskWaitCacheTTLAfterStoreRemoved(state *ReconcileContext) task.Task {
	var remaining time.Duration
	return task.IfBreak(task.CondFunc(func() bool {
		remaining = cacheTTLRemaining(state.Object(), time.Now(), v1alpha1.StoreOfflinedConditionType)
		return remaining > 0
	}), task.NameTaskFunc("WaitCacheTTLAfterStoreRemoved", func(context.Context) task.Result {
		return task.Retry(remaining).With("wait for TiDB region cache to refresh after store removal")
	}))
}

func TaskDeregisterTiKVClient(state State, kvcm tikvm.TiKVClientManager, cache *ConfigReloadCache) task.Task {
	return task.NameTaskFunc("DeregisterTiKVClient", func(_ context.Context) task.Result {
		key := state.Key()
		cache.Delete(key)
		if kvcm == nil {
			return task.Complete().With("tikv client manager is not configured")
		}
		kvcm.Deregister(timanager.PrimaryKey(key.Namespace, key.Name))
		return task.Complete().With("deregister tikv client")
	})
}

func RemovalStatusChanged(state *ReconcileContext) task.Condition {
	return task.CondFunc(func() bool {
		recorded := meta.IsStatusConditionTrue(state.Object().Status.Conditions, v1alpha1.StoreOfflinedConditionType)
		return state.PDSynced && state.RemovalConfirmed != recorded
	})
}

func TaskOfflineCondition(state *ReconcileContext) task.Task {
	// A canceled scale-in must not reassert completion from a cached tombstone.
	return task.IfNot(task.CondFunc(func() bool {
		return !state.RemovalConfirmed && state.GetStoreState() == pdv1.NodeStateRemoved
	}), common.TaskInstanceConditionOffline(state))
}

func TaskRecordRemoval(state *ReconcileContext) task.Task {
	return task.NameTaskFunc("RecordRemoval", func(context.Context) task.Result {
		kv := state.Object()
		if state.Store != nil {
			kv.Status.ID = state.Store.ID
			kv.Status.State = string(state.GetStoreState())
		}
		if state.RemovalConfirmed {
			coreutil.SetStatusCondition[scope.TiKV](kv, *coreutil.Offlined())
		} else {
			coreutil.RemoveStatusCondition[scope.TiKV](kv, v1alpha1.StoreOfflinedConditionType)
		}
		state.SetStatusChanged()
		return task.Retry(defaultTaskWaitDuration).With("recheck PD after updating removal status")
	})
}

func TaskDeleteConfirmedInstance(state *ReconcileContext, c client.Client) task.Task {
	return task.NameTaskFunc("DeleteConfirmedInstance", func(ctx context.Context) task.Result {
		kv := state.Object()
		if !state.RemovalConfirmed || !coreutil.IsOffline[scope.TiKV](kv) {
			return task.Retry(defaultTaskWaitDuration).With("waiting for TiKV removal confirmation")
		}
		// Do not race a cancellation or a replacement with the same name.
		err := c.Delete(ctx, kv, client.Preconditions{UID: ptr.To(kv.UID), ResourceVersion: ptr.To(kv.ResourceVersion)})
		if err != nil && !errors.IsNotFound(err) {
			return task.Fail().With("cannot delete TiKV: %v", err)
		}
		return task.Wait().With("waiting for TiKV deletion")
	})
}
