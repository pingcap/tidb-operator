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
	metav1alpha1 "github.com/pingcap/tidb-operator/api/v2/meta/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/client"
	"github.com/pingcap/tidb-operator/v2/pkg/features"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
)

type FeatureGates interface {
	FeatureGates() features.Gates
}

// WithFeatureGates preserves the promoted FeatureGates() method when embedded.
type WithFeatureGates = FeatureGates

type featureGates[
	S scope.Object[F, T],
	F client.Object,
	T runtime.Object,
] struct {
	obj ScopedObjectCluster[S, F]

	gates features.Gates
}

func (s *featureGates[S, F, T]) FeatureGates() features.Gates {
	if s.gates == nil {
		gates := features.NewFromObject[S](s.obj.Object())
		// if feature modification is not enabled, use features defined in cluster directly
		if !gates.Enabled(metav1alpha1.FeatureModification) {
			c := s.obj.Cluster()
			s.gates = features.NewFromCluster(c.Spec.FeatureGates)
		} else {
			s.gates = gates
		}
	}

	return s.gates
}

func NewFeatureGates[
	S scope.Object[F, T],
	F client.Object,
	T runtime.Object,
](obj ScopedObjectCluster[S, F]) FeatureGates {
	return &featureGates[S, F, T]{
		obj: obj,
	}
}
