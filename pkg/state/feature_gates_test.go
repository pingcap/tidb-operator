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

package state_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	meta "github.com/pingcap/tidb-operator/api/v2/meta/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
	"github.com/pingcap/tidb-operator/v2/pkg/state"
)

type pdState struct {
	state.WithScope[scope.PD]
	state.WithFeatureGates
	pd      *v1alpha1.PD
	cluster v1alpha1.Cluster
}

func (s *pdState) Object() *v1alpha1.PD       { return s.pd }
func (s *pdState) Cluster() *v1alpha1.Cluster { return &s.cluster }

func TestWithFeatureGates(t *testing.T) {
	s := &pdState{}
	s.WithFeatureGates = state.NewFeatureGates(s)
	var reader state.FeatureGates = s

	// Controllers load the object after constructing the state.
	s.pd = &v1alpha1.PD{}
	s.pd.Spec.Features = []meta.Feature{meta.FeatureModification}
	require.True(t, reader.FeatureGates().Enabled(meta.FeatureModification))

	// Subsequent reads use the cached gates for this reconciliation.
	s.pd.Spec.Features = nil
	require.True(t, s.FeatureGates().Enabled(meta.FeatureModification))
}

func TestFeatureGatesFromCluster(t *testing.T) {
	s := &pdState{}
	s.WithFeatureGates = state.NewFeatureGates(s)
	s.pd = &v1alpha1.PD{}
	s.cluster.Spec.FeatureGates = []meta.FeatureGate{{Name: meta.VolumeAttributesClass}}
	require.True(t, s.FeatureGates().Enabled(meta.VolumeAttributesClass))
}
