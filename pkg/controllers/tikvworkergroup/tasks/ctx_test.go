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
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	metav1alpha1 "github.com/pingcap/tidb-operator/api/v2/meta/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/client"
	"github.com/pingcap/tidb-operator/v2/pkg/controllers/common"
	"github.com/pingcap/tidb-operator/v2/pkg/features"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/fake"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/task/v3"
)

func TestTiKVContextForScaleToZero(t *testing.T) {
	cluster := fake.FakeObj[v1alpha1.Cluster]("tc")
	kv := fake.FakeObj[v1alpha1.TiKV]("kv-0")
	kv.Labels = map[string]string{
		v1alpha1.LabelKeyCluster:   cluster.Name,
		v1alpha1.LabelKeyManagedBy: v1alpha1.LabelValManagedByOperator,
		v1alpha1.LabelKeyComponent: v1alpha1.LabelValComponentTiKV,
	}
	c := client.NewFakeClient(kv)
	s := &ReconcileContext{State: NewState(types.NamespacedName{Name: "wg"})}
	needs := CondNeedsTiKVs(s)
	load := task.If(needs, common.TaskContextClusterInstanceSlice[scope.TiKV](s.TiKV(), c))

	wg := fake.FakeObj[v1alpha1.TiKVWorkerGroup]("wg")
	wg.Spec.Replicas = ptr.To[int32](0)
	s.SetObject(wg)
	s.SetCluster(cluster)
	s.SetFeatureGates(features.NewFromFeatures([]metav1alpha1.Feature{metav1alpha1.TiKVWorkerScaleToZero}))
	require.False(t, needs.Satisfy())
	worker := fake.FakeObj[v1alpha1.TiKVWorker]("wg-0")
	s.SetInstanceSlice([]*v1alpha1.TiKVWorker{worker})
	res, _ := task.RunTask(t.Context(), load)
	require.Equal(t, task.SComplete, res.Status(), res.Message())
	require.Len(t, s.TiKV().InstanceSlice(), 1)
	require.Equal(t, kv.Name, s.TiKV().InstanceSlice()[0].Name)
	require.Same(t, worker, s.InstanceSlice()[0])

	// The updater must use the loaded snapshot, and a failed context read must stop reconciliation.
	c.WithError("list", "tikvs", errors.New("list failed"))
	res, _ = task.RunTask(t.Context(), TaskUpdater(s, c, nil))
	require.Equal(t, task.SWait, res.Status(), res.Message())
	res, _ = task.RunTask(t.Context(), load)
	require.Equal(t, task.SFail, res.Status(), res.Message())
	wg.Spec.Replicas = ptr.To[int32](1)
	require.False(t, needs.Satisfy())
	wg.Spec.Replicas = ptr.To[int32](0)
	s.SetFeatureGates(features.NewFromFeatures(nil))
	require.False(t, needs.Satisfy())
}
