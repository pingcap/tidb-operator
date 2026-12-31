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
	"slices"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	meta "github.com/pingcap/tidb-operator/api/v2/meta/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/client"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
)

// Gates is a read-only view of the supplied configuration.
type Gates interface {
	IsEnabled(meta.Feature) bool
}

// Features is a complete list of enabled features, without implicit defaults.
type Features []meta.Feature

func (fs Features) IsEnabled(name meta.Feature) bool {
	return slices.Contains(fs, name)
}

type clusterGates struct {
	overrides []meta.FeatureGate
	defaults  []FeatureLog
}

func (g clusterGates) IsEnabled(name meta.Feature) bool {
	// The last override wins, including when enabled is omitted (true).
	for i := len(g.overrides) - 1; i >= 0; i-- {
		if f := g.overrides[i]; f.Name == name {
			return f.Enabled == nil || *f.Enabled
		}
	}
	for _, f := range g.defaults {
		if f.Name == name {
			return f.Default
		}
	}
	return false
}

// ForCluster resolves spec.featureGates against the current defaults.
func ForCluster(c *v1alpha1.Cluster) Gates {
	return clusterGates{overrides: c.Spec.FeatureGates, defaults: logs[len(logs)-1]}
}

// ForObject uses the object's own snapshot during feature rollouts.
// Older objects without FeatureModification follow the cluster directly.
func ForObject[S scope.Object[F, T], F client.Object, T runtime.Object](c *v1alpha1.Cluster, obj F) Gates {
	fs := Features(scope.From[S](obj).Features())
	if fs.IsEnabled(meta.FeatureModification) {
		return fs
	}
	return ForCluster(c)
}
