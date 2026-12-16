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

package common

import (
	"slices"

	"k8s.io/apimachinery/pkg/api/meta"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	coreutil "github.com/pingcap/tidb-operator/v2/pkg/apiutil/core/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/client"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
	stateutil "github.com/pingcap/tidb-operator/v2/pkg/state"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/task/v3"
)

func CondClusterIsSuspending(ctx stateutil.Cluster) task.Condition {
	return task.CondFunc(func() bool {
		return coreutil.ShouldSuspendCompute(ctx.Cluster())
	})
}

func CondClusterIsPaused(ctx stateutil.Cluster) task.Condition {
	return task.CondFunc(func() bool {
		return coreutil.ShouldPauseReconcile(ctx.Cluster())
	})
}

// CondGroupIsNotProgressing reports whether group reconciliation is paused.
func CondGroupIsNotProgressing[
	S scope.Group[F, T],
	F client.Object,
	T runtime.Group,
](state stateutil.ScopedObject[S, F]) task.Condition {
	return task.CondFunc(func() bool {
		return !scope.From[S](state.Object()).Progressing()
	})
}

func CondClusterIsDeleting(ctx stateutil.Cluster) task.Condition {
	return task.CondFunc(func() bool {
		return !ctx.Cluster().DeletionTimestamp.IsZero()
	})
}

func CondClusterPDAddrIsNotRegistered(ctx stateutil.Cluster) task.Condition {
	return task.CondFunc(func() bool {
		return ctx.Cluster().Status.PD == ""
	})
}

func CondObjectHasBeenDeleted[F runtime.ClientObject[O], O any](state stateutil.Object[F]) task.Condition {
	return task.CondFunc(func() bool {
		return state.Object() == nil
	})
}

func CondObjectIsDeleting[F client.Object](state stateutil.Object[F]) task.Condition {
	return task.CondFunc(func() bool {
		return !state.Object().GetDeletionTimestamp().IsZero()
	})
}

type condFeatureGatesIsNotSyncedState[S scope.Scheme, F client.Object] interface {
	stateutil.ScopedObject[S, F]
	stateutil.Cluster
}

// CondFeatureGatesIsNotSynced reports whether the group's features differ from the cluster's.
func CondFeatureGatesIsNotSynced[
	S scope.Group[F, T],
	F client.Object,
	T runtime.Group,
](state condFeatureGatesIsNotSyncedState[S, F]) task.Condition {
	return task.CondFunc(func() bool {
		obj := state.Object()
		cluster := state.Cluster()
		return !slices.Equal(coreutil.Features[S](obj), coreutil.EnabledFeatures(cluster))
	})
}

func CondObjectIsNotDeletingButOfflined[
	S scope.Instance[F, T],
	F client.Object,
	T runtime.Instance,
](state stateutil.ScopedObject[S, F]) task.Condition {
	return task.CondFunc(func() bool {
		if !state.Object().GetDeletionTimestamp().IsZero() {
			return false
		}
		conds := coreutil.StatusConditions[S](state.Object())
		return meta.IsStatusConditionTrue(conds, v1alpha1.StoreOfflinedConditionType)
	})
}
