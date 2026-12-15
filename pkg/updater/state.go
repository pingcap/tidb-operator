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
	"cmp"
	"slices"

	"github.com/pingcap/tidb-operator/v2/pkg/client"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
)

type State[F client.Object] interface {
	Add(obj F)
	Del(name string) F
	Get(name string) F
	List() []F
	Len() int
}

type state[F client.Object] struct {
	nameToObj map[string]F
}

func NewState[
	S scope.Instance[F, T],
	F client.Object,
	T runtime.Instance,
](instances []F) State[F] {
	nameToObj := make(map[string]F)
	for _, instance := range instances {
		nameToObj[instance.GetName()] = instance
	}
	return &state[F]{
		nameToObj: nameToObj,
	}
}

func (s *state[F]) Add(obj F) {
	s.nameToObj[obj.GetName()] = obj
}

func (s *state[F]) Del(name string) F {
	obj := s.nameToObj[name]
	delete(s.nameToObj, name)
	return obj
}

func (s *state[F]) Get(name string) F {
	return s.nameToObj[name]
}

func (s *state[F]) List() []F {
	l := make([]F, 0, len(s.nameToObj))
	for _, obj := range s.nameToObj {
		l = append(l, obj)
	}
	slices.SortFunc(l, func(a, b F) int {
		return cmp.Compare(a.GetName(), b.GetName())
	})
	return l
}

func (s *state[F]) Len() int {
	return len(s.nameToObj)
}
