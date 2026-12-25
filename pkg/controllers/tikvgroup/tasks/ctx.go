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
	"strings"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	metav1alpha1 "github.com/pingcap/tidb-operator/api/v2/meta/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/apicall"
	coreutil "github.com/pingcap/tidb-operator/v2/pkg/apiutil/core/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/client"
	tikvcfg "github.com/pingcap/tidb-operator/v2/pkg/configs/tikv"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/task/v3"
)

type ReconcileContext struct {
	State
	effective *v1alpha1.TiKVGroup
}

// EffectiveGroup supplies the same template snapshot to revision hashing and instance creation.
func (s *ReconcileContext) EffectiveGroup(group *v1alpha1.TiKVGroup) *v1alpha1.TiKVGroup {
	if s.effective != nil {
		return s.effective
	}
	return group
}

func TaskResolveWorkerGroups(state *ReconcileContext, c client.Client) task.Task {
	return task.NameTaskFunc("ResolveWorkerGroups", func(ctx context.Context) task.Result {
		group := state.Object()
		refs := group.Spec.Template.Spec.RemoteWorkers
		if refs == nil || !state.FeatureGates().Enabled(metav1alpha1.TiKVWorkerScaleToZero) {
			return task.Complete().With("worker groups resolved")
		}
		workers, err := apicall.ListGroups[scope.TiKVWorkerGroup](ctx, c, group.Namespace, group.Spec.Cluster.Name)
		if err != nil {
			return task.Fail().With("cannot list TiKV worker groups: %v", err)
		}
		routes := tikvcfg.ResolveWorkerGroups(refs, state.FeatureGates())
		// ListGroups returns groups in name order, keeping the revision deterministic.
		var zero []string
		for _, wg := range workers {
			if routes.Has(wg.Name) && coreutil.Replicas[scope.TiKVWorkerGroup](wg) == 0 {
				zero = append(zero, wg.Name)
			}
		}
		state.effective = group.DeepCopy()
		tmpl := &state.effective.Spec.Template
		delete(tmpl.Annotations, v1alpha1.AnnoKeyTiKVZeroReplicaWorkerGroups)
		if len(zero) > 0 {
			if tmpl.Annotations == nil {
				tmpl.Annotations = map[string]string{}
			}
			tmpl.Annotations[v1alpha1.AnnoKeyTiKVZeroReplicaWorkerGroups] = strings.Join(zero, ",")
		}
		return task.Complete().With("worker groups resolved")
	})
}
