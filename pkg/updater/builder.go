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
	"time"

	"k8s.io/apimachinery/pkg/api/meta"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/client"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
)

type Builder[F client.Object] interface {
	WithInstances(...F) Builder[F]
	WithDesired(desired int) Builder[F]
	WithMaxSurge(maxSurge int) Builder[F]
	WithMaxUnavailable(maxUnavailable int) Builder[F]
	WithRevision(rev string) Builder[F]
	WithClient(c client.Client) Builder[F]
	WithNewFactory(NewFactory[F]) Builder[F]
	WithAddHooks(hooks ...AddHook[F]) Builder[F]
	WithUpdateHooks(hooks ...UpdateHook[F]) Builder[F]
	WithDelHooks(hooks ...DelHook[F]) Builder[F]
	WithScaleInPreferPolicy(ps ...PreferPolicy[F]) Builder[F]
	WithCancelOfflineFilterPolicy(fs ...FilterPolicy[F]) Builder[F]
	WithUpdatePreferPolicy(ps ...PreferPolicy[F]) Builder[F]
	// NoInPlaceUpdate if true, actor will use Scale in and Scale out to replace Update operation
	WithNoInPaceUpdate(noUpdate bool) Builder[F]
	// WithAllowParallelInPlaceUpdate, when true, lets the executor update all
	// remaining outdated instances in place in a single Do call even if
	// available instances drop to the maxUnavailable minimum. It only
	// bypasses that gate in the in-place update branch: scale-in, scale-out,
	// cleanup and the final unavailableUpdate wait still enforce
	// maxUnavailable exactly as before. It has no effect when
	// WithNoInPaceUpdate(true) is set, because then an update is really a
	// delete+create and must never be parallelized by this option.
	WithAllowParallelInPlaceUpdate(allow bool) Builder[F]
	// DirectDeleteOutdated if true, deleting outdated instances (rolling replace /
	// Cleanup) skips offline-before-delete and removes the CR immediately.
	// Pure scale-in of updated instances still honors SupportsOffline().
	// TiProxy sets this so rolling restart does not enter a long drain window.
	WithDirectDeleteOutdated(direct bool) Builder[F]
	// MinReadySeconds means instances are available only when they keep ready more than minReadySeconds
	WithMinReadySeconds(minReadySeconds int64) Builder[F]
	Build() Executor
}

type builder[S scope.Instance[F, T], F client.Object, T runtime.Instance] struct {
	instances      []F
	desired        int
	maxSurge       int
	maxUnavailable int
	rev            string

	noInPlaceUpdate      bool
	allowParallelUpdate  bool
	directDeleteOutdated bool
	minReadySeconds      int64

	c client.Client

	f NewFactory[F]

	addHooks    []AddHook[F]
	updateHooks []UpdateHook[F]
	delHooks    []DelHook[F]

	scaleInPreferPolicies       []PreferPolicy[F]
	cancelOfflineFilterPolicies []FilterPolicy[F]
	updatePreferPolicies        []PreferPolicy[F]
}

func (b *builder[S, F, T]) Build() Executor {
	update, outdated, beingOffline, deleted := split[S](b.instances, b.rev)

	updatePolicies := []PreferPolicy[F]{
		PreferPodDeletionCost[S](b.c),
		PreferPriority[S](),
		PreferUnready[S](),
		PreferNotRunning[S](),
	}
	updatePolicies = append(updatePolicies, b.updatePreferPolicies...)

	scaleInPolicies := []PreferPolicy[F]{
		// Prefer newer instances when higher-priority policies do not decide.
		PreferNewer[S](),
		PreferPodDeletionCost[S](b.c),
		PreferPriority[S](),
		PreferUnready[S](),
		PreferNotRunning[S](),
		PreferVolumeCapacityExceedsRequest[S](),
	}
	scaleInPolicies = append(scaleInPolicies, b.scaleInPreferPolicies...)

	cancelOfflinePolicies := []PreferPolicy[F]{
		PreferPodDeletionCost[S](b.c),
		PreferPriority[S](),
	}

	actor := &actor[S, F, T]{
		c: b.c,
		f: b.f,

		noInPlaceUpdate:      b.noInPlaceUpdate,
		directDeleteOutdated: b.directDeleteOutdated,

		update:       NewState(update),
		outdated:     NewState(outdated),
		beingOffline: NewState(beingOffline),
		deleted:      NewState(deleted),

		addHooks:    b.addHooks,
		updateHooks: append(b.updateHooks, KeepName[S](), KeepTopology[S](), KeepResourceVersion[S]()),
		delHooks:    b.delHooks,

		scaleInSelector:       NewSelector(scaleInPolicies...),
		updateSelector:        NewSelector(updatePolicies...),
		cancelOfflineSelector: NewSelectorWithFilter(b.cancelOfflineFilterPolicies, cancelOfflinePolicies...),
	}
	return NewExecutor(
		actor,
		len(update),
		len(outdated),
		b.desired,
		countUnavailableUpdate[S](update, b.minReadySeconds),
		countUnavailableOutdated[S](outdated),
		b.maxSurge,
		b.maxUnavailable,
		AllowParallelInPlaceUpdate(b.allowParallelUpdate && !b.noInPlaceUpdate),
	)
}

func New[S scope.Instance[F, T], F client.Object, T runtime.Instance]() Builder[F] {
	return &builder[S, F, T]{}
}

func (b *builder[S, F, T]) WithInstances(instances ...F) Builder[F] {
	b.instances = append(b.instances, instances...)
	return b
}

func (b *builder[S, F, T]) WithDesired(desired int) Builder[F] {
	b.desired = desired
	return b
}

func (b *builder[S, F, T]) WithMaxSurge(maxSurge int) Builder[F] {
	b.maxSurge = maxSurge
	return b
}

func (b *builder[S, F, T]) WithMaxUnavailable(maxUnavailable int) Builder[F] {
	b.maxUnavailable = maxUnavailable
	return b
}

func (b *builder[S, F, T]) WithRevision(revision string) Builder[F] {
	b.rev = revision
	return b
}

func (b *builder[S, F, T]) WithClient(c client.Client) Builder[F] {
	b.c = c
	return b
}

func (b *builder[S, F, T]) WithNewFactory(f NewFactory[F]) Builder[F] {
	b.f = f
	return b
}

func (b *builder[S, F, T]) WithAddHooks(hooks ...AddHook[F]) Builder[F] {
	b.addHooks = append(b.addHooks, hooks...)
	return b
}

func (b *builder[S, F, T]) WithUpdateHooks(hooks ...UpdateHook[F]) Builder[F] {
	b.updateHooks = append(b.updateHooks, hooks...)
	return b
}

func (b *builder[S, F, T]) WithDelHooks(hooks ...DelHook[F]) Builder[F] {
	b.delHooks = append(b.delHooks, hooks...)
	return b
}

func (b *builder[S, F, T]) WithScaleInPreferPolicy(ps ...PreferPolicy[F]) Builder[F] {
	b.scaleInPreferPolicies = append(b.scaleInPreferPolicies, ps...)
	return b
}

func (b *builder[S, F, T]) WithCancelOfflineFilterPolicy(fs ...FilterPolicy[F]) Builder[F] {
	b.cancelOfflineFilterPolicies = append(b.cancelOfflineFilterPolicies, fs...)
	return b
}

func (b *builder[S, F, T]) WithUpdatePreferPolicy(ps ...PreferPolicy[F]) Builder[F] {
	b.updatePreferPolicies = append(b.updatePreferPolicies, ps...)
	return b
}

// NoInPlaceUpdate if true, actor will use Scale in and Scale out to replace Update operation
func (b *builder[S, F, T]) WithNoInPaceUpdate(noUpdate bool) Builder[F] {
	b.noInPlaceUpdate = noUpdate
	return b
}

// WithAllowParallelInPlaceUpdate see the Builder interface for the contract.
func (b *builder[S, F, T]) WithAllowParallelInPlaceUpdate(allow bool) Builder[F] {
	b.allowParallelUpdate = allow
	return b
}

// DirectDeleteOutdated if true, deleting outdated instances skips offline-before-delete.
func (b *builder[S, F, T]) WithDirectDeleteOutdated(direct bool) Builder[F] {
	b.directDeleteOutdated = direct
	return b
}

func (b *builder[S, F, T]) WithMinReadySeconds(minReadySeconds int64) Builder[F] {
	b.minReadySeconds = minReadySeconds
	return b
}

func split[
	S scope.Instance[F, T],
	F client.Object,
	T runtime.Instance,
](all []F, rev string) (update, outdated, beingOffline, deleted []F) {
	for _, obj := range all {
		instance := scope.From[S](obj)
		// if instance is deleting, just ignore it
		// TODO(liubo02): make sure it's ok for PD
		// TODO(liubo02): combine with coreutil.IsDeleting
		if !instance.GetDeletionTimestamp().IsZero() {
			continue
		}

		if _, ok := instance.GetAnnotations()[v1alpha1.AnnoKeyDeferDelete]; ok ||
			meta.IsStatusConditionTrue(instance.Conditions(), v1alpha1.StoreOfflinedConditionType) {
			deleted = append(deleted, obj)
			continue
		}
		if instance.IsOffline() {
			beingOffline = append(beingOffline, obj)
			continue
		}
		if instance.GetUpdateRevision() == rev {
			update = append(update, obj)
		} else {
			outdated = append(outdated, obj)
		}
	}

	return update, outdated, beingOffline, deleted
}

// All update but unready instance will be counted as unavailable.
func countUnavailableUpdate[
	S scope.Instance[F, T],
	F client.Object,
	T runtime.Instance,
](all []F, minReadySeconds int64) int {
	unavailable := 0
	now := time.Now()
	for _, obj := range all {
		instance := scope.From[S](obj)
		available, _ := instance.IsAvailable(minReadySeconds, now)
		if !available || !instance.IsUpToDate() {
			unavailable++
		}
	}

	return unavailable
}

// If an instance is outdated, it will be counted as unavailable only when it's not running
func countUnavailableOutdated[
	S scope.Instance[F, T],
	F client.Object,
	T runtime.Instance,
](all []F) int {
	unavailable := 0
	for _, obj := range all {
		instance := scope.From[S](obj)
		if instance.IsNotRunning() {
			unavailable++
		}
	}

	return unavailable
}
