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

package features

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	meta "github.com/pingcap/tidb-operator/api/v2/meta/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
)

func installTestDefaults(t *testing.T) {
	t.Helper()
	// Tests using this fixture must remain non-parallel.
	originalLogs, originalHashes := logs, hashToRev
	t.Cleanup(func() { logs, hashToRev = originalLogs, originalHashes })
	logs = [][]FeatureLog{
		{
			{Name: "Alpha", Stage: meta.FeatureStageAlpha, Default: false},
			{Name: "Beta", Stage: meta.FeatureStageBeta, Default: true},
		},
		{
			{Name: "Alpha", Stage: meta.FeatureStageAlpha, Default: false},
			{Name: "Beta", Stage: meta.FeatureStageBeta, Default: true},
			{Name: "NewBeta", Stage: meta.FeatureStageBeta, Default: true},
		},
	}
	hashToRev = map[string]int{"old": 0, "new": 1}
}

func TestForCluster(t *testing.T) {
	installTestDefaults(t)
	disabled := false
	c := &v1alpha1.Cluster{}
	c.Spec.FeatureGates = []meta.FeatureGate{
		{Name: "Alpha"}, {Name: "Beta"}, {Name: "Beta", Enabled: &disabled},
	}
	require.True(t, ForCluster(c).IsEnabled("Alpha"))
	require.False(t, ForCluster(c).IsEnabled("Beta"))
	require.True(t, ForCluster(c).IsEnabled("NewBeta"))
	require.False(t, ForCluster(c).IsEnabled("Unknown"))
	require.True(t, ForCluster(&v1alpha1.Cluster{}).IsEnabled("Beta"))
}

func TestForObject(t *testing.T) {
	installTestDefaults(t)
	c := &v1alpha1.Cluster{}
	c.Spec.FeatureGates = []meta.FeatureGate{{Name: meta.VolumeAttributesClass}}
	pd := &v1alpha1.PD{}
	pd.Spec.Features = []meta.Feature{meta.UsePDReadyAPI}
	require.True(t, ForObject[scope.PD](c, pd).IsEnabled(meta.VolumeAttributesClass))
	require.True(t, ForObject[scope.PD](c, pd).IsEnabled("Beta"))
	require.False(t, ForObject[scope.PD](c, pd).IsEnabled(meta.UsePDReadyAPI))

	pd.Spec.Features = append(pd.Spec.Features, meta.FeatureModification)
	require.False(t, ForObject[scope.PD](c, pd).IsEnabled(meta.VolumeAttributesClass))
	require.False(t, ForObject[scope.PD](c, pd).IsEnabled("Beta"))
	require.True(t, ForObject[scope.PD](c, pd).IsEnabled(meta.UsePDReadyAPI))
}

func TestCurrentDefaultFeatureGates(t *testing.T) {
	for _, def := range logs[len(logs)-1] {
		require.Equal(t, def.Default, ForCluster(&v1alpha1.Cluster{}).IsEnabled(def.Name), string(def.Name))
	}
}
