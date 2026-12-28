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
	"github.com/pingcap/tidb-operator/v2/pkg/client"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/fake"
)

func TestWorkerScaleRequests(t *testing.T) {
	wg := fake.FakeObj[v1alpha1.TiKVWorkerGroup]("worker")
	wg.Spec.Cluster.Name = "cluster"
	group := func(name, worker string) *v1alpha1.TiKVGroup {
		g := fake.FakeObj[v1alpha1.TiKVGroup](name)
		g.Spec.Cluster.Name = "cluster"
		g.Spec.Template.Spec.RemoteWorkers = &v1alpha1.TiKVRemoteWorkers{Worker: v1alpha1.WorkerReference{Name: worker}}
		return g
	}
	a, b, c := group("a", wg.Name), group("b", "default"), group("c", "default")
	b.Spec.Template.Spec.RemoteWorkers.Coprocessor = &v1alpha1.CoprocessorReference{Name: wg.Name}
	c.Spec.Template.Spec.RemoteWorkers.Compactor = &v1alpha1.CompactorReference{Name: wg.Name}
	other := group("other", wg.Name)
	other.Spec.Cluster.Name = "another"
	r := Reconciler{Client: client.NewFakeClient(a, b, c, other, group("unrelated", "other"))}
	requests := r.workerScaleRequests(t.Context(), wg)
	require.Len(t, requests, 3)
	require.Equal(t, "a", requests[0].Name)
	require.Equal(t, "b", requests[1].Name)
	require.Equal(t, "c", requests[2].Name)
}
