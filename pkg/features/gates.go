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

type Gates interface {
	Enabled(feat meta.Feature) bool
}

// Group and instance features are complete lists. Missing features are disabled.
type objectGates []meta.Feature

func (g objectGates) Enabled(feat meta.Feature) bool {
	return slices.Contains(g, feat)
}

// Current defaults are shared by all clusters.
var defaultGates = NewFromLogs(logs[len(logs)-1])

// NewFromLogs constructs default gates from a complete feature log snapshot.
func NewFromLogs(definitions []FeatureLog) Gates {
	var enabled objectGates
	for _, definition := range definitions {
		if definition.Default {
			enabled = append(enabled, definition.Name)
		}
	}
	return enabled
}

// NewFromHash reconstructs the default gates at hash.
// Unknown hashes, including an empty hash, return an error.
func NewFromHash(hash string) (Gates, error) {
	definitions, err := DefinitionsAt(hash)
	if err != nil {
		return nil, err
	}
	if hash == CurrentFeatureGateDefinitionHash {
		return defaultGates, nil
	}
	return NewFromLogs(definitions), nil
}

// NewFromObject constructs gates using only the Group/Instance features field.
func NewFromObject[
	S scope.Object[F, T],
	F client.Object,
	T runtime.Object,
](obj F) Gates {
	return NewFromFeatures(scope.From[S](obj).Features())
}

// ForObject resolves gates for a group or instance. During feature rollouts
// each object uses its own features once FeatureModification reaches it.
// The returned view borrows the input slices for the duration of the task.
func ForObject[S scope.Object[F, T], F client.Object, T runtime.Object](cluster *v1alpha1.Cluster, obj F) Gates {
	fs := objectGates(scope.From[S](obj).Features())
	if fs.Enabled(meta.FeatureModification) {
		return fs
	}
	return ForCluster(cluster)
}

// ForCluster resolves cluster-wide decisions and the fallback for ForObject.
func ForCluster(cluster *v1alpha1.Cluster) Gates {
	return clusterGates{overrides: cluster.Spec.FeatureGates, defaults: defaultGates}
}

// NewFromFeatures snapshots a complete list without applying cluster defaults.
func NewFromFeatures(fs []meta.Feature) Gates {
	return objectGates(slices.Clone(fs))
}

type clusterGates struct {
	overrides []meta.FeatureGate
	defaults  Gates
}

func (g clusterGates) Enabled(feat meta.Feature) bool {
	// Preserve last-entry precedence for duplicate overrides.
	for i := len(g.overrides) - 1; i >= 0; i-- {
		f := g.overrides[i]
		if f.Name == feat {
			return f.Enabled == nil || *f.Enabled
		}
	}
	return g.defaults.Enabled(feat)
}

// NewFromCluster snapshots cluster overrides with the current defaults.
func NewFromCluster(fs []meta.FeatureGate) Gates {
	return NewFromClusterWithDefaults(fs, defaultGates)
}

// NewFromClusterWithHash applies Cluster spec overrides over historical defaults.
func NewFromClusterWithHash(fs []meta.FeatureGate, hash string) (Gates, error) {
	defaults, err := NewFromHash(hash)
	if err != nil {
		return nil, err
	}
	return NewFromClusterWithDefaults(fs, defaults), nil
}

// NewFromClusterWithDefaults applies Cluster spec overrides over the supplied default gates.
func NewFromClusterWithDefaults(fs []meta.FeatureGate, defaults Gates) Gates {
	overrides := make([]meta.FeatureGate, len(fs))
	for i := range fs {
		fs[i].DeepCopyInto(&overrides[i])
	}
	return clusterGates{overrides: overrides, defaults: defaults}
}
