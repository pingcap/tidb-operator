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

	pdv1 "github.com/pingcap/tidb-operator/v2/pkg/timanager/apis/pd/v1"
)

type Pod interface {
	Pod() *corev1.Pod
	IsPodTerminating() bool
}

type WPod interface {
	SetPod(*corev1.Pod)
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

// Revision is read from state. The revision builder handles writes.
type Revision interface {
	Revision() (update, current string, collisionCount int32)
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
