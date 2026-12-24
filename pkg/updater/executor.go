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
	"context"

	"github.com/go-logr/logr"
)

const verbose = 10

type Actor interface {
	// ScaleOut creates a new update instance
	ScaleOut(ctx context.Context) error

	// Update will update an instance CR
	// unavailable means update must choose an unavailable instance to update
	Update(ctx context.Context, unavailable bool) error

	// ScaleInOutdated will scale in an outdated instance
	// If unavailable is true, the chosen instance is unavailable
	ScaleInUpdate(ctx context.Context) (unavailable bool, _ error)

	// ScaleInUpdate will scale in an updated instance
	// If unavailable is true, the chosen instance is unavailable
	ScaleInOutdated(ctx context.Context) (unavailable bool, _ error)

	// Cleanup deletes all instances marked as defer deletion
	Cleanup(ctx context.Context) error
}

// Executor is an executor that updates the instances.
// TODO: return instance list after Do
type Executor interface {
	Do(ctx context.Context) (bool, error)
}

type executor struct {
	update              int
	outdated            int
	desired             int
	unavailableUpdate   int
	unavailableOutdated int
	maxSurge            int
	maxUnavailable      int

	// allowParallelInPlaceUpdate only bypasses the
	// available <= minimum wait in the in-place update branch
	// (actual == maximum, update < desired, no unavailable outdated).
	// It must never be used to relax scale-in/scale-out: those branches
	// keep enforcing maxUnavailable, so a single Do can never offline
	// or delete more than maxUnavailable instances at once.
	allowParallelInPlaceUpdate bool

	act Actor
}

// ExecutorOption configures an Executor created by NewExecutor.
type ExecutorOption func(*executor)

// AllowParallelInPlaceUpdate enables parallel in-place updates of all
// remaining outdated instances. See executor.allowParallelInPlaceUpdate.
func AllowParallelInPlaceUpdate(allow bool) ExecutorOption {
	return func(ex *executor) {
		ex.allowParallelInPlaceUpdate = allow
	}
}

func NewExecutor(
	act Actor,
	update,
	outdated,
	desired,
	unavailableUpdate,
	unavailableOutdated,
	maxSurge,
	maxUnavailable int,
	opts ...ExecutorOption,
) Executor {
	ex := &executor{
		update:              update,
		outdated:            outdated,
		desired:             desired,
		unavailableUpdate:   unavailableUpdate,
		unavailableOutdated: unavailableOutdated,
		maxSurge:            maxSurge,
		maxUnavailable:      maxUnavailable,
		act:                 act,
	}
	for _, opt := range opts {
		opt(ex)
	}
	return ex
}

// TODO: add scale in/out rate limit
//
//nolint:gocyclo // refactor if possible
func (ex *executor) Do(ctx context.Context) (bool, error) {
	logger := logr.FromContextOrDiscard(ctx)
	logger.Info("updater execute",
		"update", ex.update,
		"outdated", ex.outdated,
		"desired", ex.desired,
		"unavailableUpdate", ex.unavailableUpdate,
		"unavailableOutdated", ex.unavailableOutdated,
		"maxSurge", ex.maxSurge,
		"maxUnavailable", ex.maxUnavailable,
		"allowParallelInPlaceUpdate", ex.allowParallelInPlaceUpdate,
	)

	for ex.update != ex.desired || ex.outdated != 0 {
		actual := ex.update + ex.outdated
		available := actual - ex.unavailableUpdate - ex.unavailableOutdated
		maximum := ex.desired + min(ex.maxSurge, ex.outdated)
		minimum := ex.desired - ex.maxUnavailable
		switch {
		case actual < maximum:
			if err := ex.act.ScaleOut(ctx); err != nil {
				return false, err
			}
			ex.update += 1
			ex.unavailableUpdate += 1

		case actual == maximum:
			if ex.update < ex.desired {
				// update will always prefer unavailable one so available will not be changed if there are
				// unavailable and outdated instances
				if ex.unavailableOutdated > 0 {
					logger.V(verbose).Info("update unavailable outdated")
					if err := ex.act.Update(ctx, true); err != nil {
						return false, err
					}
					ex.outdated -= 1
					ex.unavailableOutdated -= 1
					ex.update += 1
					ex.unavailableUpdate += 1
				} else {
					// DON'T decrease available if available is less than minimum,
					// unless the caller has proven this update is purely
					// in-place (e.g. a volume resize/VAC change that TaskPod
					// applies without recreating the pod) and explicitly
					// opted into parallel in-place updates. This bypass is
					// intentionally confined to this branch: it does not
					// change maxUnavailable and does not affect scale-in,
					// scale-out or cleanup below.
					if available <= minimum && !ex.allowParallelInPlaceUpdate {
						logger.Info("wait for update: available instances below minimum threshold",
							"available", available, "minimum", minimum)
						return true, nil
					}
					if available <= minimum {
						logger.V(verbose).Info("update available outdated in parallel despite available instances at minimum threshold",
							"available", available, "minimum", minimum)
					}

					logger.V(verbose).Info("update available outdated")
					if err := ex.act.Update(ctx, false); err != nil {
						return false, err
					}
					ex.outdated -= 1
					ex.update += 1
					ex.unavailableUpdate += 1
				}
			} else {
				// => ex.update + ex.outdated == ex.desired + min(ex.maxSurge, ex.outdated) and ex.update >= ex.desired
				// => ex.outdated <= min(ex.maxSurge, ex.outdated)
				// => ex.outdated <= ex.maxSurge
				// => ex.outdated = min(ex.maxSurge, ex.outdated)
				// => ex.update + ex.outdated >= ex.desired + ex.outdated
				// => ex.update == ex.desired
				// => ex.outdated != 0 (ex.update != ex.desired || ex.outdated != 0 in for loop condition)
				if available <= minimum && ex.unavailableUpdate > 0 {
					// not all available are update
					logger.Info("wait before scale in outdated, not all available are update",
						"available", available, "minimum", minimum, "unavailableUpdate", ex.unavailableUpdate)
					return true, nil
				}

				unavailable, err := ex.act.ScaleInOutdated(ctx)
				if err != nil {
					return false, err
				}
				// scale in may not choose an unavailable outdated so just decrease the outdated
				// and assume we always choose an available outdated.
				// And then wait if next available is less than minimum
				if unavailable {
					ex.outdated -= 1
					ex.unavailableOutdated -= 1
				} else {
					ex.outdated -= 1
				}
			}
		case actual > maximum:
			// Scale in op may choose an available instance.
			// Assume we always choose an unavailable one, we will scale once and wait until next reconcile
			checkAvail := false
			if ex.update > ex.desired {
				unavailable, err := ex.act.ScaleInUpdate(ctx)
				if err != nil {
					return false, err
				}
				if unavailable {
					ex.update -= 1
					ex.unavailableUpdate -= 1
				} else {
					ex.update -= 1
					available -= 1
					checkAvail = true
				}
			} else {
				// ex.update + ex.outdated > ex.desired + min(ex.maxSurge, ex.outdated) and ex.update <= ex.desired
				// => ex.outdated > min(ex.maxSurge, ex.outdated)
				// => ex.outdated > 0
				unavailable, err := ex.act.ScaleInOutdated(ctx)
				if err != nil {
					return false, err
				}
				if unavailable {
					ex.outdated -= 1
					ex.unavailableOutdated -= 1
				} else {
					ex.outdated -= 1
					available -= 1
					checkAvail = true
				}
			}
			// Wait if available is less than minimum
			if checkAvail && available <= minimum {
				logger.Info("wait after scale in outdated: available instances below minimum threshold",
					"available", available, "minimum", minimum)
				return true, nil
			}
		}
	}

	if ex.unavailableUpdate > 0 {
		// wait until update are all available
		logger.Info("wait because unavailable update is not zero",
			"unavailableUpdate", ex.unavailableUpdate, "update", ex.update, "outdated", ex.outdated, "desired", ex.desired)
		return true, nil
	}

	if err := ex.act.Cleanup(ctx); err != nil {
		return false, err
	}

	return false, nil
}
