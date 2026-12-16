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

package policy

import (
	"fmt"
	"maps"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	coreutil "github.com/pingcap/tidb-operator/v2/pkg/apiutil/core/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/client"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
	"github.com/pingcap/tidb-operator/v2/pkg/updater"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/topology"
)

type topologyPolicy[
	S scope.Instance[F, T],
	F client.Object,
	T runtime.Instance,
] struct {
	all     topology.Scheduler
	updated topology.Scheduler

	rev string
}

type TopologyPolicy[F client.Object] interface {
	updater.AddHook[F]
	updater.DelHook[F]
	updater.UpdateHook[F]
	PolicyScaleIn() updater.PreferPolicy[F]
	PolicyUpdate() updater.PreferPolicy[F]
}

func NewTopologyPolicy[
	S scope.Instance[F, T],
	F client.Object,
	T runtime.Instance,
](ts []v1alpha1.ScheduleTopology, rev string, rs ...F) (TopologyPolicy[F], error) {
	all, err := topology.New(ts)
	if err != nil {
		return nil, err
	}
	updated, err := topology.New(ts)
	if err != nil {
		return nil, err
	}
	p := &topologyPolicy[S, F, T]{
		all:     all,
		updated: updated,
		rev:     rev,
	}
	for _, obj := range rs {
		r := scope.From[S](obj)
		// skip deleting instance, now all deleting instances are ignored in updater
		if coreutil.IsDeleting(r) {
			continue
		}
		p.all.Add(r.GetName(), r.GetTopology())
		fmt.Println("preferred delete, add:", r.GetName(), r.GetTopology())
		if r.GetUpdateRevision() == rev {
			p.updated.Add(r.GetName(), r.GetTopology())
		}
	}
	return p, nil
}

func (p *topologyPolicy[S, F, T]) Add(obj F) F {
	update := scope.From[S](obj)
	topo := update.GetTopology()
	// topology is not set
	if len(topo) == 0 {
		all := p.all.NextAdd()
		updated := p.updated.NextAdd()
		topo = choose(all, updated)
	}

	update.SetTopology(topo)
	p.all.Add(update.GetName(), update.GetTopology())
	if update.GetUpdateRevision() == p.rev {
		p.updated.Add(update.GetName(), update.GetTopology())
	}

	return obj
}

func (p *topologyPolicy[S, F, T]) Update(obj, outdated F) F {
	update := scope.From[S](obj)
	update.SetTopology(coreutil.Topology[S](outdated))

	p.all.Add(update.GetName(), update.GetTopology())
	if update.GetUpdateRevision() == p.rev {
		p.updated.Add(update.GetName(), update.GetTopology())
	}

	return obj
}

func (p *topologyPolicy[S, F, T]) Delete(name string) {
	p.all.Del(name)
	p.updated.Del(name)
}

func (p *topologyPolicy[S, F, T]) PolicyScaleIn() updater.PreferPolicy[F] {
	return &deletePreferPolicy[S, F, T]{
		p: p,
	}
}

func (p *topologyPolicy[S, F, T]) PolicyUpdate() updater.PreferPolicy[F] {
	return &updatePreferPolicy[S, F, T]{
		p: p,
	}
}

type deletePreferPolicy[
	S scope.Instance[F, T],
	F client.Object,
	T runtime.Instance,
] struct {
	p *topologyPolicy[S, F, T]
}

func (p *deletePreferPolicy[S, F, T]) Prefer(allowed []F) []F {
	if len(allowed) == 0 {
		return nil
	}
	names := p.p.all.NextDel()

	fmt.Println("preferred delete, next del:", names)

	var preferred []F
	for _, item := range allowed {
		for _, name := range names {
			if item.GetName() == name {
				fmt.Println("preferred delete: ", name)
				preferred = append(preferred, item)
			}
		}
	}
	fmt.Println("preferred delete done")

	return preferred
}

type updatePreferPolicy[
	S scope.Instance[F, T],
	F client.Object,
	T runtime.Instance,
] struct {
	p *topologyPolicy[S, F, T]
}

// Choose a preferred item to update
// Update will not change topology spreads of "all" set.
// However, spreads of "update" set will be changed.
func (p *updatePreferPolicy[S, F, T]) Prefer(allowed []F) []F {
	if len(allowed) == 0 {
		return nil
	}
	topos := p.p.updated.NextAdd()

	var preferred []F
	for _, item := range allowed {
		for _, topo := range topos {
			if maps.Equal(topo, coreutil.Topology[S](item)) {
				preferred = append(preferred, item)
			}
		}
	}

	return preferred
}

// choose a preferred topology
// - prefer "all" and "update" set are well spread, choose the intersection
// - if no intersection, just return the first one of "all" set
func choose(all, update []v1alpha1.Topology) v1alpha1.Topology {
	// No topology is preferred
	// Normally because of no topology policy is specified
	if len(all) == 0 {
		return nil
	}
	// Only one topology can be chosen
	if len(all) == 1 {
		return all[0]
	}

	// More than one topologies can be chosen
	// Try to find the first topology which is in both all and update
	for _, at := range all {
		for _, bt := range update {
			if maps.Equal(at, bt) {
				return at
			}
		}
	}

	// No intersection of preferred topologies of all and update
	// just return the first preferred topology of all
	return all[0]
}
