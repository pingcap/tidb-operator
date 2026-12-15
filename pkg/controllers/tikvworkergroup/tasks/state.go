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
	"k8s.io/apimachinery/pkg/types"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/controllers/common"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
	stateutil "github.com/pingcap/tidb-operator/v2/pkg/state"
)

type ReconcileContext struct {
	State
}

type state struct {
	stateutil.WithScope[scope.TiKVWorkerGroup]

	key types.NamespacedName

	cluster *v1alpha1.Cluster
	wg      *v1alpha1.TiKVWorkerGroup
	ws      []*v1alpha1.TiKVWorker

	updateRevision  string
	currentRevision string
	collisionCount  int32

	statusChanged bool

	stateutil.WithFeatureGates
}

type State interface {
	stateutil.Scope[scope.TiKVWorkerGroup]
	stateutil.Key
	stateutil.RWObject[*v1alpha1.TiKVWorkerGroup]
	stateutil.RWCluster
	stateutil.RWStatusChanged
	stateutil.RWInstanceSlice[*v1alpha1.TiKVWorker]
	stateutil.Revision
	common.RevisionNewer[scope.TiKVWorkerGroup, *v1alpha1.TiKVWorkerGroup]
	stateutil.FeatureGates
}

func NewState(key types.NamespacedName) State {
	s := &state{
		key: key,
	}
	s.WithFeatureGates = stateutil.NewFeatureGates(s)
	return s
}

func (s *state) Key() types.NamespacedName {
	return s.key
}

func (s *state) Object() *v1alpha1.TiKVWorkerGroup {
	return s.wg
}

func (s *state) SetObject(wg *v1alpha1.TiKVWorkerGroup) {
	s.wg = wg
}

func (s *state) Cluster() *v1alpha1.Cluster {
	return s.cluster
}

func (s *state) InstanceSlice() []*v1alpha1.TiKVWorker {
	return s.ws
}

func (s *state) SetInstanceSlice(ws []*v1alpha1.TiKVWorker) {
	s.ws = ws
}

func (s *state) SetCluster(cluster *v1alpha1.Cluster) {
	s.cluster = cluster
}

func (s *state) IsStatusChanged() bool {
	return s.statusChanged
}

func (s *state) SetStatusChanged() {
	s.statusChanged = true
}

func (s *state) RevisionInitializer() common.RevisionInitializer[*v1alpha1.TiKVWorkerGroup] {
	return common.NewRevision[scope.TiKVWorkerGroup](
		common.RevisionSetterFunc(func(update, current string, collisionCount int32) {
			s.updateRevision = update
			s.currentRevision = current
			s.collisionCount = collisionCount
		})).
		WithCurrentRevision(common.Lazy[string](func() string {
			return s.wg.Status.CurrentRevision
		})).
		WithCollisionCount(common.Lazy[*int32](func() *int32 {
			return s.wg.Status.CollisionCount
		})).
		WithParent(common.Lazy[*v1alpha1.TiKVWorkerGroup](s.Object)).
		WithLabels(s.Labels()).
		Initializer()
}

func (s *state) Revision() (update, current string, collisionCount int32) {
	return s.updateRevision, s.currentRevision, s.collisionCount
}

func (s *state) Labels() common.LabelsOption {
	return common.Lazy[map[string]string](func() map[string]string {
		return map[string]string{
			v1alpha1.LabelKeyManagedBy: v1alpha1.LabelValManagedByOperator,
			v1alpha1.LabelKeyComponent: v1alpha1.LabelValComponentTiKVWorker,
			v1alpha1.LabelKeyCluster:   s.cluster.Name,
			v1alpha1.LabelKeyGroup:     s.wg.Name,
		}
	})
}
