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
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	meta "github.com/pingcap/tidb-operator/api/v2/meta/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
)

func TestClusterFeatures(t *testing.T) {
	installTestDefaults(t)
	disabled := false
	enabled := true
	spec := []meta.FeatureGate{
		{Name: "Alpha"},
		{Name: "Beta", Enabled: &disabled},
		{Name: "Explicit", Enabled: &enabled},
	}
	configured := newFromCluster(spec)
	cluster := &v1alpha1.Cluster{}
	cluster.Spec.FeatureGates = spec
	view := ForCluster(cluster)
	want := []meta.Feature{"Alpha", "Explicit", "NewBeta"}
	if got := ClusterFeatures(spec); !reflect.DeepEqual(got, want) {
		t.Fatalf("wrong propagated features: got %v, want %v", got, want)
	}
	group := NewFromFeatures(ClusterFeatures(spec))
	for _, name := range []meta.Feature{"Alpha", "Beta", "NewBeta", "Explicit", "Unknown"} {
		assert.Equal(t, configured.Enabled(name), view.Enabled(name), string(name))
		if group.Enabled(name) != configured.Enabled(name) {
			t.Fatalf("propagated gate mismatch for %s", name)
		}
	}
}

func TestForObjectDuringFeatureRollout(t *testing.T) {
	installTestDefaults(t)
	disabled := false
	cluster := &v1alpha1.Cluster{}
	cluster.Spec.FeatureGates = []meta.FeatureGate{
		{Name: meta.FeatureModification},
		{Name: "Alpha"},
		{Name: "Beta", Enabled: &disabled},
	}
	group := &v1alpha1.PDGroup{}
	group.Spec.Features = []meta.Feature{meta.FeatureModification, "Beta"}
	instance := &v1alpha1.PD{}
	instance.Spec.Features = []meta.Feature{"Beta"}

	// Group and instance may be on different revisions of the same cluster.
	g := ForObject[scope.PDGroup](cluster, group)
	assert.True(t, g.Enabled("Beta"))
	assert.False(t, g.Enabled("Alpha"))
	assert.False(t, g.Enabled("NewBeta"))

	// Until FeatureModification reaches the instance it follows the cluster.
	i := ForObject[scope.PD](cluster, instance)
	assert.True(t, i.Enabled("Alpha"))
	assert.False(t, i.Enabled("Beta"))
	assert.True(t, i.Enabled("NewBeta"))

	instance.Spec.Features = group.Spec.Features
	assert.True(t, ForObject[scope.PD](cluster, instance).Enabled("Beta"))
	assert.False(t, ForCluster(cluster).Enabled("Beta"))

	group.Spec.Features = nil
	cluster.Spec.FeatureGates = nil
	assert.True(t, ForObject[scope.PDGroup](cluster, group).Enabled("NewBeta"))
	assert.False(t, ForObject[scope.PD](cluster, instance).Enabled("NewBeta"))
}

func TestForClusterLastOverrideWins(t *testing.T) {
	disabled := false
	cluster := &v1alpha1.Cluster{}
	cluster.Spec.FeatureGates = []meta.FeatureGate{
		{Name: meta.UsePDReadyAPI},
		{Name: meta.UsePDReadyAPI, Enabled: &disabled},
	}
	assert.False(t, ForCluster(cluster).Enabled(meta.UsePDReadyAPI))
	cluster.Spec.FeatureGates = cluster.Spec.FeatureGates[:1]
	assert.True(t, ForCluster(cluster).Enabled(meta.UsePDReadyAPI))
}
