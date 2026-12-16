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

package updater

import (
	"github.com/pingcap/tidb-operator/v2/pkg/client"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/tracker"
)

// UpdateHook a hook executes when update an instance.
// e.g. for some write once fields(name, topology, etc.)
type UpdateHook[F client.Object] interface {
	Update(update, outdated F) F
}

// AddHook a hook executes when add an instance.
// e.g. for topology scheduling
type AddHook[F client.Object] interface {
	Add(update F) F
}

type DelHook[F client.Object] interface {
	Delete(name string)
}

type UpdateHookFunc[F client.Object] func(update, outdated F) F

func (f UpdateHookFunc[F]) Update(update, outdated F) F {
	return f(update, outdated)
}

type AddHookFunc[PT client.Object] func(update PT) PT

func (f AddHookFunc[PT]) Add(update PT) PT {
	return f(update)
}

type DelHookFunc[PT client.Object] func(name string)

func (f DelHookFunc[PT]) Delete(name string) {
	f(name)
}

// KeepName does not change name when update obj
func KeepName[
	S scope.Instance[F, T],
	F client.Object,
	T runtime.Instance,
]() UpdateHook[F] {
	return UpdateHookFunc[F](func(update, outdated F) F {
		update.SetName(outdated.GetName())
		return update
	})
}

// KeepTopology does not change topology when update obj
func KeepTopology[
	S scope.Instance[F, T],
	F client.Object,
	T runtime.Instance,
]() UpdateHook[F] {
	return UpdateHookFunc[F](func(update, outdated F) F {
		scope.From[S](update).SetTopology(scope.From[S](outdated).GetTopology())
		return update
	})
}

// KeepResourceVersion set resourceVersion when update obj
func KeepResourceVersion[
	S scope.Instance[F, T],
	F client.Object,
	T runtime.Instance,
]() UpdateHook[F] {
	return UpdateHookFunc[F](func(update, outdated F) F {
		update.SetResourceVersion(outdated.GetResourceVersion())
		return update
	})
}

// AllocateName will set name for new instance
// If a new name is allocated, it will be recorded until it is observed.
// This hook is defined to avoid dirty read(no read-after-write consistency) when scale out.
// For example, when a new item is created but not observed in next reconciliation,
// updater will create a new one again with a new name.
// It means an unexpected item may be created.
// This hook can ensure that updater will try to create the item again if it is not observed
func AllocateName[
	S scope.Instance[F, T],
	F client.Object,
	T runtime.Instance,
](allocator tracker.Allocator) AddHook[F] {
	count := 0
	return AddHookFunc[F](func(update F) F {
		// ignore name
		if update.GetName() != "" {
			return update
		}
		name := allocator.Allocate(count)
		count++
		update.SetName(name)

		return update
	})
}
