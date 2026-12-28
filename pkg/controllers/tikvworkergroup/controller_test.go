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

package tikvworkergroup

import (
	"testing"

	"github.com/stretchr/testify/require"
	"k8s.io/utils/ptr"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	metav1alpha1 "github.com/pingcap/tidb-operator/api/v2/meta/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/client"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/fake"
)

func TestWorkerScaleRequests(t *testing.T) {
	cluster := fake.FakeObj[v1alpha1.Cluster]("cluster")
	cluster.Spec.FeatureGates = []metav1alpha1.FeatureGate{
		{Name: metav1alpha1.FeatureModification},
		{Name: metav1alpha1.TiKVWorkerScaleToZero},
	}

	// A sync event must wake draining groups even after all references have gone.
	kv := fake.FakeObj[v1alpha1.TiKV]("kv-0")
	kv.Spec.Cluster.Name = cluster.Name
	group := func(name string, replicas int32) *v1alpha1.TiKVWorkerGroup {
		g := fake.FakeObj[v1alpha1.TiKVWorkerGroup](name)
		g.Spec.Cluster.Name = cluster.Name
		g.Spec.Replicas = ptr.To(replicas)
		return g
	}
	a, b, other := group("a", 0), group("b", 1), group("other", 0)
	other.Spec.Cluster.Name = "another"
	// The group may still have the previous gates during a feature rollout.
	a.Spec.Features = []metav1alpha1.Feature{metav1alpha1.FeatureModification}
	r := Reconciler{Client: client.NewFakeClient(cluster, a, b, other)}
	requests := r.workerScaleRequests(t.Context(), kv)
	require.Len(t, requests, 1)
	require.Equal(t, "a", requests[0].Name)

	cluster.Spec.FeatureGates = []metav1alpha1.FeatureGate{{Name: metav1alpha1.FeatureModification}}
	a.Spec.Features = append(a.Spec.Features, metav1alpha1.TiKVWorkerScaleToZero)
	r.Client = client.NewFakeClient(cluster, a, b, other)
	require.Equal(t, requests, r.workerScaleRequests(t.Context(), kv))

	cluster.Spec.FeatureGates = []metav1alpha1.FeatureGate{{Name: metav1alpha1.TiKVWorkerScaleToZero}}
	r.Client = client.NewFakeClient(cluster, a, b, other)
	require.Equal(t, requests, r.workerScaleRequests(t.Context(), kv))

	cluster.Spec.FeatureGates = nil
	r.Client = client.NewFakeClient(cluster, a, b, other)
	require.Empty(t, r.workerScaleRequests(t.Context(), kv))
}
