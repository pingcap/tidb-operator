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
	"github.com/pingcap/tidb-operator/v2/pkg/features"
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
	tikvs   TiKVState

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
	stateutil.RWRevision
	stateutil.RWFeatureGates

	TiKV() *TiKVState
}

type TiKVState struct {
	stateutil.WithInstanceSlice[*v1alpha1.TiKV]
	parent stateutil.Cluster
	gates  map[string]features.Gates
}

func (s *TiKVState) Cluster() *v1alpha1.Cluster {
	return s.parent.Cluster()
}

// SetInstanceSlice snapshots each consumer's routing gates when the context loads
// the TiKVs. A rolling feature update can leave different stores on different routes.
func (s *TiKVState) SetInstanceSlice(kvs []*v1alpha1.TiKV) {
	s.WithInstanceSlice.SetInstanceSlice(kvs)
	clusterGates := features.NewFromCluster(s.Cluster().Spec.FeatureGates)
	s.gates = make(map[string]features.Gates, len(kvs))
	for _, kv := range kvs {
		s.gates[kv.Name] = features.ForObject[scope.TiKV](kv, clusterGates)
	}
}

func (s *TiKVState) FeatureGates(kv *v1alpha1.TiKV) features.Gates {
	return s.gates[kv.Name]
}

func (s *state) TiKV() *TiKVState {
	return &s.tikvs
}

func NewState(key types.NamespacedName) State {
	s := &state{key: key}
	s.tikvs.parent = s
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

func (s *state) SetRevision(update, current string, collisionCount int32) {
	s.updateRevision = update
	s.currentRevision = current
	s.collisionCount = collisionCount
}

func (s *state) Revision() (update, current string, collisionCount int32) {
	return s.updateRevision, s.currentRevision, s.collisionCount
}
