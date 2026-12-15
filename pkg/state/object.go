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
	"k8s.io/apimachinery/pkg/types"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/client"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
)

type Scope[S scope.Scheme] interface {
	Scope() S
}

// WithScope provides the zero value of the component's scope.
type WithScope[S scope.Scheme] struct{}

func (WithScope[S]) Scope() S {
	var s S
	return s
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
