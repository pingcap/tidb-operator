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
	corev1 "k8s.io/api/core/v1"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/client"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
	stateutil "github.com/pingcap/tidb-operator/v2/pkg/state"
)

type Object[T any] interface {
	client.Object
	*T
}

type ObjectList[T any] interface {
	client.ObjectList
	*T
}

type (
	PDSliceInitializer         = ResourceSliceInitializer[v1alpha1.PD]
	TiKVSliceInitializer       = ResourceSliceInitializer[v1alpha1.TiKV]
	TiKVWorkerSliceInitializer = ResourceSliceInitializer[v1alpha1.TiKVWorker]
	TiDBSliceInitializer       = ResourceSliceInitializer[v1alpha1.TiDB]
	TiFlashSliceInitializer    = ResourceSliceInitializer[v1alpha1.TiFlash]
	TiCDCSliceInitializer      = ResourceSliceInitializer[v1alpha1.TiCDC]
	TiProxySliceInitializer    = ResourceSliceInitializer[v1alpha1.TiProxy]
	DMSliceInitializer         = ResourceSliceInitializer[v1alpha1.DM]
	DMWorkerSliceInitializer   = ResourceSliceInitializer[v1alpha1.DMWorker]
)

type RevisionNewer[S scope.Scheme, G client.Object] interface {
	stateutil.Scope[S]
	RevisionInitializer() RevisionInitializer[G]
}

type (
	PDSliceStateInitializer interface {
		PDSliceInitializer() PDSliceInitializer
	}

	TiKVSliceStateInitializer interface {
		TiKVSliceInitializer() TiKVSliceInitializer
	}

	TiKVWorkerSliceStateInitializer interface {
		TiKVWorkerSliceInitializer() TiKVWorkerSliceInitializer
	}

	TiDBSliceStateInitializer interface {
		TiDBSliceInitializer() TiDBSliceInitializer
	}

	TiFlashSliceStateInitializer interface {
		TiFlashSliceInitializer() TiFlashSliceInitializer
	}

	TiCDCSliceStateInitializer interface {
		TiCDCSliceInitializer() TiCDCSliceInitializer
	}

	TiProxySliceStateInitializer interface {
		TiProxySliceInitializer() TiProxySliceInitializer
	}

	DMSliceStateInitializer interface {
		DMSliceInitializer() DMSliceInitializer
	}

	DMWorkerSliceStateInitializer interface {
		DMWorkerSliceInitializer() DMWorkerSliceInitializer
	}
)

// PodDeleter records that a pod is terminating after a successful delete.
type PodDeleter interface {
	DeletePod(*corev1.Pod)
}

// ComponentState groups the state shared by instance and group controllers.
type ComponentState[S scope.Scheme, F client.Object] interface {
	stateutil.Scope[S]
	stateutil.Key
	stateutil.RWObject[F]
	stateutil.RWCluster
	stateutil.RWStatusChanged
}

type GroupState[S scope.Scheme, G, I client.Object] interface {
	ComponentState[S, G]
	stateutil.RWInstanceSlice[I]
	RevisionNewer[S, G]
	stateutil.Revision
}

type InstanceState[S scope.Scheme, F client.Object] interface {
	ComponentState[S, F]
	stateutil.RWPod
	PodDeleter
	stateutil.Health
}
