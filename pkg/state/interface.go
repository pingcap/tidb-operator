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

package state

import (
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/client"
	"github.com/pingcap/tidb-operator/v2/pkg/features"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
	pdv1 "github.com/pingcap/tidb-operator/v2/pkg/timanager/apis/pd/v1"
	pdm "github.com/pingcap/tidb-operator/v2/pkg/timanager/pd"
)

type Scope[S scope.Scheme] interface {
	Scope() S
}

type Key interface {
	Key() types.NamespacedName
}

type Object[F client.Object] interface {
	Object() F
}

type WObject[F client.Object] interface {
	SetObject(F)
}

type RWObject[F client.Object] interface {
	Object[F]
	WObject[F]
}

type ScopedObject[S scope.Scheme, F client.Object] interface {
	Scope[S]
	Object[F]
}

type Cluster interface {
	Cluster() *v1alpha1.Cluster
}

type WCluster interface {
	SetCluster(*v1alpha1.Cluster)
}

type RWCluster interface {
	Cluster
	WCluster
}

type ScopedObjectCluster[S scope.Scheme, F client.Object] interface {
	ScopedObject[S, F]
	Cluster
}

type ScopedObjectKey[S scope.Scheme, F client.Object] interface {
	ScopedObject[S, F]
	Key
}

type InstanceSlice[I client.Object] interface {
	InstanceSlice() []I
}

type WInstanceSlice[I client.Object] interface {
	SetInstanceSlice([]I)
}

type RWInstanceSlice[I client.Object] interface {
	InstanceSlice[I]
	WInstanceSlice[I]
}

type Pod interface {
	Pod() *corev1.Pod
	IsPodTerminating() bool
}

type WPod interface {
	SetPod(*corev1.Pod)
	// DeletePod records that a pod is terminating after a successful delete.
	DeletePod(*corev1.Pod)
}

type RWPod interface {
	Pod
	WPod
}

// Health reports whether the instance can serve requests.
type Health interface {
	IsHealthy() bool
}

type WHealth interface {
	SetHealthy()
}

type RWHealth interface {
	Health
	WHealth
}

type StatusChanged interface {
	IsStatusChanged() bool
}

type WStatusChanged interface {
	SetStatusChanged()
}

type RWStatusChanged interface {
	StatusChanged
	WStatusChanged
}

// Revision reports the revisions computed for this reconciliation.
type Revision interface {
	Revision() (update, current string, collisionCount int32)
}

type WRevision interface {
	SetRevision(update, current string, collisionCount int32)
}

type RWRevision interface {
	Revision
	WRevision
}

type Store interface {
	GetStoreState() pdv1.NodeState
	// IsStoreUp returns true if the store state is `Preparing` or `Serving`,
	// which means the store is in the state of providing services.
	IsStoreUp() bool
	// IsStoreBusy returns false if the proportion of regions that are ready exceeds 99%.
	IsStoreBusy() bool
	GetLeaderCount() int
	GetRegionCount() int
}

type WStore interface {
	SetStoreState(pdv1.NodeState)
	SetLeaderCount(int)
	SetRegionCount(int)
	SetStoreBusy(bool)
}

type RWStore interface {
	Store
	WStore
}

type FeatureGates interface {
	FeatureGates() features.Gates
}

// WithFeatureGates preserves the promoted FeatureGates() method when embedded.
type WithFeatureGates = FeatureGates

type PDClient interface {
	GetPDClient(m pdm.PDClientManager) (pdm.PDClient, bool)
}

// WithPDClient is the embeddable form of PDClient.
type WithPDClient = PDClient
