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

package pdgroup

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/client"
	"github.com/pingcap/tidb-operator/v2/pkg/controllers/common"
	"github.com/pingcap/tidb-operator/v2/pkg/controllers/pdgroup/tasks"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/fake"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/task/v3"
)

func TestRevisionIgnoresBootstrapped(t *testing.T) {
	ctx := context.Background()
	group := fake.FakeObj[v1alpha1.PDGroup]("pd")
	group.Spec.Cluster.Name = "cluster"
	s := tasks.NewState(client.ObjectKeyFromObject(group))
	s.SetObject(group)
	c := client.NewFakeClient()
	run := common.TaskRevision(s, c, revisionParent)

	res, _ := task.RunTask(ctx, run)
	require.Equal(t, task.SComplete, res.Status())
	before, _, _ := s.Revision()
	require.NotEmpty(t, before)

	group.Spec.Bootstrapped = true
	res, _ = task.RunTask(ctx, run)
	require.Equal(t, task.SComplete, res.Status())
	after, _, _ := s.Revision()
	require.Equal(t, before, after)
	require.True(t, group.Spec.Bootstrapped)

	var revisions appsv1.ControllerRevisionList
	require.NoError(t, c.List(ctx, &revisions))
	require.Len(t, revisions.Items, 1)
	require.Subset(t, revisions.Items[0].Labels, map[string]string{
		v1alpha1.LabelKeyManagedBy: v1alpha1.LabelValManagedByOperator,
		v1alpha1.LabelKeyComponent: v1alpha1.LabelValComponentPD,
		v1alpha1.LabelKeyCluster:   "cluster",
		v1alpha1.LabelKeyGroup:     "pd",
	})
}
