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

	meta "github.com/pingcap/tidb-operator/api/v2/meta/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/features"
	"github.com/pingcap/tidb-operator/v2/pkg/state"
)

func TestWithFeatureGates(t *testing.T) {
	var s state.RWFeatureGates = &state.WithFeatureGates{}
	require.Nil(t, s.FeatureGates())
	s.SetFeatureGates(features.NewFromFeatures([]meta.Feature{meta.FeatureModification}))
	require.True(t, s.FeatureGates().Enabled(meta.FeatureModification))
	s.SetFeatureGates(features.NewFromFeatures(nil))
	require.False(t, s.FeatureGates().Enabled(meta.FeatureModification))
}
