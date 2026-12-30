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

package tasks

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/client"
	"github.com/pingcap/tidb-operator/v2/pkg/controllers/common"
	"github.com/pingcap/tidb-operator/v2/pkg/features"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
	stateutil "github.com/pingcap/tidb-operator/v2/pkg/state"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/fake"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/task/v3"
)

func TestState(t *testing.T) {
	cases := []struct {
		desc string
		key  types.NamespacedName
		objs []client.Object

		expected State
	}{
		{
			desc: "normal",
			key: types.NamespacedName{
				Name: "aaa-xxx",
			},
			objs: []client.Object{
				fake.FakeObj("aaa-xxx", func(obj *v1alpha1.TiKV) *v1alpha1.TiKV {
					obj.Spec.Cluster.Name = "aaa"
					return obj
				}),
				fake.FakeObj[v1alpha1.Cluster]("aaa"),
				fake.FakeObj("aaa-tikv-xxx", fake.InstanceOwner[scope.TiKV, corev1.Pod](fake.FakeObj[v1alpha1.TiKV]("aaa-xxx"))),
			},

			expected: &state{
				key: types.NamespacedName{
					Name: "aaa-xxx",
				},
				tikv: fake.FakeObj("aaa-xxx", func(obj *v1alpha1.TiKV) *v1alpha1.TiKV {
					obj.Spec.Cluster.Name = "aaa"
					return obj
				}),
				cluster: fake.FakeObj[v1alpha1.Cluster]("aaa"),
				pod:     fake.FakeObj("aaa-tikv-xxx", fake.InstanceOwner[scope.TiKV, corev1.Pod](fake.FakeObj[v1alpha1.TiKV]("aaa-xxx"))),
			},
		},
	}

	for i := range cases {
		c := &cases[i]
		t.Run(c.desc, func(tt *testing.T) {
			tt.Parallel()

			fc := client.NewFakeClient(c.objs...)

			s := NewState(c.key)
			c.expected.SetFeatureGates(features.NewFromCluster(c.expected.Cluster().Spec.FeatureGates))

			ctx := context.Background()
			res, done := task.RunTask(ctx, task.Block(
				common.TaskContextObject(s, fc),
				common.TaskContextCluster(s, fc),
				common.TaskContextFeatureGates(s),
				common.TaskContextPod(s, fc),
			))
			assert.Equal(tt, task.SComplete, res.Status(), c.desc)
			assert.False(tt, done, c.desc)
			assert.Equal(tt, c.expected, s, c.desc)
		})
	}
}

func TestTiKVWorkerStateIsIndependentOfPeers(t *testing.T) {
	// Model a TiKV controller that also lists its own peers.
	s := &struct {
		State
		stateutil.WithInstanceSlice[*v1alpha1.TiKV]
	}{State: NewState(types.NamespacedName{Name: "kv-0"})}
	cluster := fake.FakeObj[v1alpha1.Cluster]("tc")
	peer := fake.FakeObj[v1alpha1.TiKV]("kv-1")
	peer.Spec.Cluster.Name = cluster.Name
	peer.Labels = map[string]string{
		v1alpha1.LabelKeyCluster:   cluster.Name,
		v1alpha1.LabelKeyManagedBy: v1alpha1.LabelValManagedByOperator,
		v1alpha1.LabelKeyComponent: v1alpha1.LabelValComponentTiKV,
	}
	worker := fake.FakeObj[v1alpha1.TiKVWorker]("worker-0")
	worker.Labels = map[string]string{
		v1alpha1.LabelKeyCluster:   cluster.Name,
		v1alpha1.LabelKeyManagedBy: v1alpha1.LabelValManagedByOperator,
		v1alpha1.LabelKeyComponent: v1alpha1.LabelValComponentTiKVWorker,
	}
	group := fake.FakeObj[v1alpha1.TiKVWorkerGroup]("wg")
	group.Spec.Cluster.Name = cluster.Name
	c := client.NewFakeClient(peer, worker, group)
	workers := s.TiKVWorker()
	load := task.Block(
		common.TaskContextPeerSlice(s, c),
		common.TaskContextClusterInstanceSlice[scope.TiKVWorker](workers, c),
		common.TaskContextClusterGroupSlice[scope.TiKVWorkerGroup](workers, c),
	)
	s.SetCluster(cluster)
	require.Same(t, cluster, workers.Cluster())
	current := peer.DeepCopy()
	current.Name = "kv-0"
	s.SetObject(current)
	res, _ := task.RunTask(t.Context(), load)
	require.Equal(t, task.SComplete, res.Status(), res.Message())
	require.Len(t, s.InstanceSlice(), 1)
	require.Len(t, s.TiKVWorker().InstanceSlice(), 1)
	assert.Equal(t, peer.Name, s.InstanceSlice()[0].Name)
	assert.Equal(t, worker.Name, s.TiKVWorker().InstanceSlice()[0].Name)
	require.Len(t, workers.GroupSlice(), 1)
	require.Equal(t, group.Name, workers.GroupSlice()[0].Name)
	require.Same(t, workers.GroupSlice()[0], s.TiKVWorker().GroupSlice()[0])

	require.NoError(t, c.Delete(t.Context(), group))
	res, _ = task.RunTask(t.Context(), common.TaskContextClusterGroupSlice[scope.TiKVWorkerGroup](s.TiKVWorker(), c))
	require.Equal(t, task.SComplete, res.Status(), res.Message())
	require.Empty(t, workers.GroupSlice())
	require.Len(t, workers.InstanceSlice(), 1)
	require.Len(t, s.InstanceSlice(), 1)
}
