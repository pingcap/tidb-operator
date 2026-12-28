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
	"context"

	coreutil "github.com/pingcap/tidb-operator/v2/pkg/apiutil/core/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/client"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
	stateutil "github.com/pingcap/tidb-operator/v2/pkg/state"
	revisionutil "github.com/pingcap/tidb-operator/v2/pkg/utils/k8s/revision"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/task/v3"
	"github.com/pingcap/tidb-operator/v2/third_party/kubernetes/pkg/controller/history"
)

type taskRevisionState[S scope.Scheme, F client.Object] interface {
	stateutil.ScopedObject[S, F]
	stateutil.WRevision
}

// TaskRevision computes the group's revisions. Transforms must return a copy
// when changing the parent so the reconciled object remains unchanged.
func TaskRevision[
	S scope.Group[F, T],
	F client.Object,
	T runtime.Group,
](state taskRevisionState[S, F], c client.Client, transforms ...func(F) F) task.Task {
	return task.NameTaskFunc("ContextRevision", func(ctx context.Context) task.Result {
		group := state.Object()
		_, current, collisions := scope.From[S](group).StatusRevision()
		lbs := coreutil.GroupSelectorLabels[S](group)
		parent := group
		for _, transform := range transforms {
			parent = transform(parent)
		}
		component := scope.Component[S]()
		historyCli := history.NewClient(c, component)
		revisions, err := historyCli.ListControllerRevisions(ctx, parent, lbs.AsSelector())
		if err != nil {
			return task.Fail().With("cannot list controller revisions: %v", err)
		}
		history.SortControllerRevisions(revisions)

		// Get the current(old) and update(new) ControllerRevisions.
		currentRevision, updateRevision, collisionCount, err := revisionutil.GetCurrentAndUpdate(
			ctx,
			parent,
			component,
			lbs,
			revisions,
			historyCli,
			current,
			collisions,
		)
		if err != nil {
			return task.Fail().With("cannot get revisions: %v", err)
		}

		state.SetRevision(updateRevision.Name, currentRevision.Name, collisionCount)
		return task.Complete().With("revision is set")
	})
}
