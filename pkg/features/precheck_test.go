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
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	meta "github.com/pingcap/tidb-operator/api/v2/meta/v1alpha1"
)

func TestCheckCluster(t *testing.T) {
	installTestDefaults(t)
	logs[0] = append(logs[0], FeatureLog{Name: "NewBeta", Default: false})
	c := &v1alpha1.Cluster{}
	c.Status.FeatureGatesHash = "old"
	require.ErrorContains(t, checkCluster(c), "NewBeta would change from false to true")
	disabled, enabled := false, true
	for _, value := range []*bool{nil, &enabled, &disabled} {
		c.Spec.FeatureGates = []meta.FeatureGate{{Name: "NewBeta", Enabled: value}}
		require.NoError(t, checkCluster(c))
	}
	c.Spec.FeatureGates = nil
	logs[1][2].Default = false
	require.NoError(t, checkCluster(c))
	logs[1][1].Default = false
	require.ErrorContains(t, checkCluster(c), "Beta would change from true to false")
	c.Status.FeatureGatesHash = CurrentFeatureGateDefinitionHash
	require.NoError(t, checkCluster(c))
}

type clusterReader struct {
	client.Reader
	pages []v1alpha1.ClusterList
	err   error
}

func (r *clusterReader) List(_ context.Context, list client.ObjectList, opts ...client.ListOption) error {
	if r.err != nil {
		return r.err
	}
	options := (&client.ListOptions{}).ApplyOptions(opts)
	if options.Namespace != "" || options.LabelSelector != nil {
		return errors.New("unexpected cluster filter")
	}
	page := r.pages[0]
	if options.Continue != "" {
		page = r.pages[1]
	}
	*list.(*v1alpha1.ClusterList) = page
	return nil
}

func TestPrecheck(t *testing.T) {
	installTestDefaults(t)
	first, second := v1alpha1.ClusterList{}, v1alpha1.ClusterList{}
	first.Continue = "next"
	c := v1alpha1.Cluster{}
	c.Namespace, c.Name = "one", "db"
	c.Spec.Paused = true
	c.Status.FeatureGatesHash = "old"
	first.Items = append(first.Items, c)
	c.Namespace, c.Status.FeatureGatesHash = "two", "unknown"
	second.Items = append(second.Items, c)
	c.Namespace, c.Status.FeatureGatesHash = "legacy", ""
	second.Items = append(second.Items, c)
	reader := &clusterReader{pages: []v1alpha1.ClusterList{first, second}}
	err := Precheck(t.Context(), reader)
	require.ErrorContains(t, err, "one/db: NewBeta would change from false to true")
	require.ErrorContains(t, err, "two/db: unknown feature gate definition hash")
	require.ErrorContains(t, err, "legacy/db: Beta would change from false to true")
	require.Equal(t, "old", first.Items[0].Status.FeatureGatesHash)

	reader.pages[0].Items[0].Spec.FeatureGates = []meta.FeatureGate{{Name: "NewBeta"}}
	reader.pages[1].Items = nil
	require.NoError(t, Precheck(t.Context(), reader))
	reader.err = errors.New("list failed")
	require.ErrorIs(t, Precheck(t.Context(), reader), reader.err)
}
