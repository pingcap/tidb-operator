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

// Package features resolves feature gates for controllers.
//
// Use ForCluster for cluster-wide decisions and ForObject for a group or instance.
// Both read the supplied objects directly. Use NewFromObject or NewFromFeatures
// for an independent snapshot of a complete feature list.
package features

import (
	"slices"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	meta "github.com/pingcap/tidb-operator/api/v2/meta/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/client"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
)

// ForCluster applies cluster overrides to the current defaults.
func ForCluster(cluster *v1alpha1.Cluster) Gates {
	return clusterOverrides(cluster.Spec.FeatureGates)
}

// ForObject uses the object's complete feature list once FeatureModification
// reaches it. Until then the object follows the cluster, even during a rollout.
func ForObject[S scope.Object[F, T], F client.Object, T runtime.Object](cluster *v1alpha1.Cluster, obj F) Gates {
	fs := objectGates(scope.From[S](obj).Features())
	if fs.Enabled(meta.FeatureModification) {
		return fs
	}
	return ForCluster(cluster)
}

type objectGates []meta.Feature

func (g objectGates) Enabled(feat meta.Feature) bool {
	return slices.Contains(g, feat)
}

type clusterOverrides []meta.FeatureGate

func (g clusterOverrides) Enabled(feat meta.Feature) bool {
	// Match newFromCluster when a feature appears more than once.
	for i := len(g) - 1; i >= 0; i-- {
		if g[i].Name == feat {
			return g[i].Enabled == nil || *g[i].Enabled
		}
	}
	return defaultGates.Enabled(feat)
}

// ClusterFeatures returns the effective list to propagate to Groups/Instances.
// Explicit entries retain spec order; default-only entries follow log order.
func ClusterFeatures(fs []meta.FeatureGate) []meta.Feature {
	configured := clusterOverrides(fs)
	enabled := make([]meta.Feature, 0, len(fs))
	appendEnabled := func(name meta.Feature) {
		if configured.Enabled(name) && !slices.Contains(enabled, name) {
			enabled = append(enabled, name)
		}
	}
	for _, feature := range fs {
		appendEnabled(feature.Name)
	}
	for _, feature := range logs[len(logs)-1] {
		appendEnabled(feature.Name)
	}
	return enabled
}
