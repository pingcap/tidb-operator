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

	"k8s.io/utils/ptr"

	metav1alpha1 "github.com/pingcap/tidb-operator/api/v2/meta/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/apicall"
	coreutil "github.com/pingcap/tidb-operator/v2/pkg/apiutil/core/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/client"
	"github.com/pingcap/tidb-operator/v2/pkg/features"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/task/v3"
)

type ReconcileContext struct {
	State
}

func CondNeedsWorkerGroups(state State) task.Condition {
	return task.CondFunc(func() bool {
		return features.ForObject[scope.TiKVGroup](state.Cluster(), state.Object()).Enabled(metav1alpha1.TiKVWorkerScaleToZero) &&
			state.Object().Spec.Template.Spec.RemoteWorkers != nil
	})
}

func TaskResolveWorkerGroups(state *ReconcileContext, c client.Client) task.Task {
	return task.NameTaskFunc("ResolveWorkerGroups", func(ctx context.Context) task.Result {
		group := state.Object()
		workers, err := apicall.ListGroups[scope.TiKVWorkerGroup](ctx, c, group.Namespace, group.Spec.Cluster.Name)
		if err != nil {
			return task.Fail().With("cannot list TiKV worker groups: %v", err)
		}
		// Revision hashing and TiKVNewer share this copy. Restore user settings on
		// scale-out by starting each reconcile from the persisted template.
		group = group.DeepCopy()
		refs := group.Spec.Template.Spec.RemoteWorkers
		for _, wg := range workers {
			if coreutil.Replicas[scope.TiKVWorkerGroup](wg) != 0 {
				continue
			}
			if refs.Worker.Name == wg.Name {
				refs.Worker.Enabled = ptr.To(false)
			}
			if refs.Coprocessor != nil && refs.Coprocessor.Name == wg.Name {
				refs.Coprocessor.Enabled = ptr.To(false)
			}
			if refs.Compactor != nil && refs.Compactor.Name == wg.Name {
				refs.Compactor.Enabled = ptr.To(false)
			}
		}
		state.SetObject(group)
		return task.Complete().With("worker groups resolved")
	})
}
