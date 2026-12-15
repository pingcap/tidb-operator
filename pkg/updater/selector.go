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
	"slices"
	"strconv"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/apicall"
	"github.com/pingcap/tidb-operator/v2/pkg/client"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
)

type PreferPolicy[F client.Object] interface {
	// Prefer returns the preferred instances
	// If no preferred, just return nil or empty
	Prefer([]F) []F
}

type PreferPolicyFunc[F client.Object] func([]F) []F

func (f PreferPolicyFunc[F]) Prefer(in []F) []F {
	return f(in)
}

// FilterPolicy narrows the allowed instances before prefer policies run.
type FilterPolicy[F client.Object] interface {
	// Filter returns eligible instances. An empty slice means no instance is eligible.
	Filter([]F) []F
}

type FilterPolicyFunc[F client.Object] func([]F) []F

func (f FilterPolicyFunc[F]) Filter(in []F) []F {
	return f(in)
}

type Selector[F client.Object] interface {
	Choose([]F) string
}

type selector[F client.Object] struct {
	filters []FilterPolicy[F]
	ps      []PreferPolicy[F]
}

// NewSelector with prefer policies, the last policy has highest priority
func NewSelector[
	S scope.Instance[F, T],
	F client.Object,
	T runtime.Instance,
](ps ...PreferPolicy[F]) Selector[F] {
	return &selector[F]{ps: ps}
}

// NewSelectorWithFilter creates a selector with filter and prefer policies.
func NewSelectorWithFilter[
	S scope.Instance[F, T],
	F client.Object,
	T runtime.Instance,
](filters []FilterPolicy[F], ps ...PreferPolicy[F]) Selector[F] {
	return &selector[F]{filters: filters, ps: ps}
}

func (s *selector[F]) Choose(allowed []F) string {
	for _, filter := range s.filters {
		allowed = filter.Filter(allowed)
	}
	if len(allowed) == 0 {
		return ""
	}

	for _, p := range slices.Backward(s.ps) {
		preferred := p.Prefer(allowed)
		switch {
		case len(preferred) == 1:
			// only one preferred, return this one
			return preferred[0].GetName()
		case len(preferred) == 0:
			// no preferred, see next policy
			continue
		}

		// more than one preferred, minimize the allowed set
		allowed = preferred
	}

	// no preferred, return first allowed
	if len(allowed) > 0 {
		return allowed[0].GetName()
	}
	return ""
}

// PreferNewer returns instances with the latest creation timestamp.
// Instances with equal timestamps remain candidates for subsequent policies.
func PreferNewer[
	S scope.Instance[F, T],
	F client.Object,
	T runtime.Instance,
]() PreferPolicy[F] {
	return PreferPolicyFunc[F](func(s []F) []F {
		var chosen []F
		for _, in := range s {
			if len(chosen) == 0 {
				chosen = append(chosen, in)
				continue
			}
			latest := chosen[0].GetCreationTimestamp()
			created := in.GetCreationTimestamp()
			switch {
			case latest.Before(&created):
				chosen = []F{in}
			case latest.Equal(&created):
				chosen = append(chosen, in)
			}
		}
		return chosen
	})
}

func PreferUnready[
	S scope.Instance[F, T],
	F client.Object,
	T runtime.Instance,
]() PreferPolicy[F] {
	return PreferPolicyFunc[F](func(s []F) []F {
		var unavail []F
		for _, in := range s {
			instance := scope.From[S](in)
			if !instance.IsUpToDate() || !instance.IsReady() {
				unavail = append(unavail, in)
			}
		}
		return unavail
	})
}

func PreferNotRunning[
	S scope.Instance[F, T],
	F client.Object,
	T runtime.Instance,
]() PreferPolicy[F] {
	return PreferPolicyFunc[F](func(s []F) []F {
		var unavail []F
		for _, in := range s {
			if scope.From[S](in).IsNotRunning() {
				unavail = append(unavail, in)
			}
		}
		return unavail
	})
}

// PreferPriority returns instances which have a minimal priority val in annotation
// 0 is the highest priority
// unset/invalid is the lowest priority
func PreferPriority[
	S scope.Instance[F, T],
	F client.Object,
	T runtime.Instance,
]() PreferPolicy[F] {
	return PreferPolicyFunc[F](func(s []F) []F {
		var chosen []F
		var minimal int64 = -1
		for _, in := range s {
			anno := in.GetAnnotations()
			sPrio, ok := anno[v1alpha1.AnnoKeyPriority]
			if !ok {
				continue
			}
			// not a valid priority
			// TODO(liubo02): add a validation
			prio, err := strconv.ParseInt(sPrio, 10, 64)
			if err != nil || prio < 0 {
				continue
			}

			switch {
			case minimal == -1:
				minimal = prio
				chosen = []F{in}
			case prio < minimal:
				minimal = prio
				chosen = []F{in}
			case prio == minimal:
				chosen = append(chosen, in)
			}
		}

		if minimal == -1 {
			return s
		}

		return chosen
	})
}

// PreferPodDeletionCost lets applications express which managed Pods are cheaper
// to remove using the standard controller.kubernetes.io/pod-deletion-cost annotation.
// Group controllers manage instances directly, so they must honor this hint themselves
// instead of relying on ReplicaSet downscaling. Read the actual Pod annotation, not
// instance CR metadata, so applications can use the same convention as Kubernetes.
// See https://kubernetes.io/docs/concepts/workloads/controllers/replicaset/#pod-deletion-cost
//
// Lower signed int32 costs are preferred; negative values are allowed and an unset
// annotation means zero. This is a best-effort preference, not a deletion-order
// guarantee: higher-priority policies run first.
func PreferPodDeletionCost[
	S scope.Instance[F, T],
	F client.Object,
	T runtime.Instance,
](c client.Client) PreferPolicy[F] {
	// Build creates fresh policies for each executor. Reuse costs across its selections,
	// to avoid repeatedly listing the same Pods. Failed reads remain retryable.
	costs := make(map[types.UID]int32)
	return PreferPolicyFunc[F](func(instances []F) []F {
		if c == nil || len(instances) < 2 {
			return instances
		}
		var chosen []F
		var minimum int32
		for _, in := range instances {
			cost, ok := costs[in.GetUID()]
			if !ok {
				// Prefer has no reconcile context; the manager client reads Pods from cache.
				pod, err := apicall.GetInstancePod(context.Background(), c, scope.From[S](in))
				if err == nil {
					cost = podDeletionCost(pod.Annotations)
					costs[in.GetUID()] = cost
				}
			}
			switch {
			case len(chosen) == 0 || cost < minimum:
				minimum = cost
				chosen = []F{in}
			case cost == minimum:
				chosen = append(chosen, in)
			}
		}
		return chosen
	})
}

// podDeletionCost follows Kubernetes' signed int32 annotation semantics:
// absent or invalid values cost zero; a leading '+' or positive leading zeros
// are invalid. Negative costs are allowed and preferred over zero.
func podDeletionCost(annotations map[string]string) int32 {
	value, ok := annotations[corev1.PodDeletionCost]
	if !ok || value == "" || value[0] == '+' || (value[0] == '0' && value != "0") {
		return 0
	}
	cost, err := strconv.ParseInt(value, 10, 32)
	if err != nil {
		return 0
	}
	return int32(cost)
}

// FilterAnnotationAbsent excludes instances that have the given annotation key set.
func FilterAnnotationAbsent[
	S scope.Instance[F, T],
	F client.Object,
	T runtime.Instance,
](key string) FilterPolicy[F] {
	return FilterPolicyFunc[F](func(s []F) []F {
		var eligible []F
		for _, in := range s {
			if _, ok := in.GetAnnotations()[key]; ok {
				continue
			}
			eligible = append(eligible, in)
		}
		if len(eligible) == 0 {
			return []F{}
		}
		return eligible
	})
}

// FilterOutdated excludes instances not on the target revision.
func FilterOutdated[
	S scope.Instance[F, T],
	F client.Object,
	T runtime.Instance,
](revision string) FilterPolicy[F] {
	return FilterPolicyFunc[F](func(s []F) []F {
		var updated []F
		for _, in := range s {
			if scope.From[S](in).GetUpdateRevision() == revision {
				updated = append(updated, in)
			}
		}
		if len(updated) == 0 {
			return []F{}
		}
		return updated
	})
}

// PreferVolumeCapacityExceedsRequest prefers instances with observed excess volume capacity.
func PreferVolumeCapacityExceedsRequest[
	S scope.Instance[F, T],
	F client.Object,
	T runtime.Instance,
]() PreferPolicy[F] {
	return PreferPolicyFunc[F](func(instances []F) []F {
		var preferred []F
		for _, in := range instances {
			cond := meta.FindStatusCondition(scope.From[S](in).Conditions(), v1alpha1.CondVolumeCapacityExceedsRequest)
			if cond != nil && cond.Status == metav1.ConditionTrue && cond.ObservedGeneration == in.GetGeneration() {
				preferred = append(preferred, in)
			}
		}
		return preferred
	})
}
