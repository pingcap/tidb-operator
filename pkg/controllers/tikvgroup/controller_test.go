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

package tikvgroup

import (
	"testing"

	"github.com/stretchr/testify/require"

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

	wg := fake.FakeObj[v1alpha1.TiKVWorkerGroup]("worker")
	wg.Spec.Cluster.Name = cluster.Name
	group := func(name, worker string) *v1alpha1.TiKVGroup {
		g := fake.FakeObj[v1alpha1.TiKVGroup](name)
		g.Spec.Cluster.Name = cluster.Name
		g.Spec.Template.Spec.RemoteWorkers = &v1alpha1.TiKVRemoteWorkers{Worker: v1alpha1.WorkerReference{Name: worker}}
		return g
	}
	a, b, other := group("a", wg.Name), group("b", wg.Name), group("other", "unrelated")
	// The group may still have the previous gates during a feature rollout.
	a.Spec.Features = []metav1alpha1.Feature{metav1alpha1.FeatureModification}
	r := Reconciler{Client: client.NewFakeClient(cluster, a, b, other)}
	requests := r.workerScaleRequests(t.Context(), wg)
	require.Len(t, requests, 2)
	require.Equal(t, "a", requests[0].Name)
	require.Equal(t, "b", requests[1].Name)

	cluster.Spec.FeatureGates = []metav1alpha1.FeatureGate{{Name: metav1alpha1.FeatureModification}}
	a.Spec.Features = append(a.Spec.Features, metav1alpha1.TiKVWorkerScaleToZero)
	r.Client = client.NewFakeClient(cluster, a, b, other)
	require.Equal(t, requests, r.workerScaleRequests(t.Context(), wg))

	cluster.Spec.FeatureGates = []metav1alpha1.FeatureGate{{Name: metav1alpha1.TiKVWorkerScaleToZero}}
	r.Client = client.NewFakeClient(cluster, a, b, other)
	require.Equal(t, requests, r.workerScaleRequests(t.Context(), wg))

	cluster.Spec.FeatureGates = nil
	r.Client = client.NewFakeClient(cluster, a, b, other)
	require.Empty(t, r.workerScaleRequests(t.Context(), wg))
}
