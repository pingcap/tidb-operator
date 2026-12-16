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

package common

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	"k8s.io/utils/ptr"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/client"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/fake"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/task/v3"
)

type fakeRevisionState struct {
	fakeObjectState[scope.PDGroup, *v1alpha1.PDGroup]
	update, current string
	collisions      int32
}

func (s *fakeRevisionState) SetRevision(update, current string, collisions int32) {
	s.update, s.current, s.collisions = update, current, collisions
}

func TestTaskRevision(t *testing.T) {
	const (
		first  = "aaa-pd-68cf8745d6"
		second = "aaa-pd-68cf8745d7"
	)
	cases := []struct {
		desc                    string
		current                 string
		existing                []string
		collisions              *int32
		wantUpdate, wantCurrent string
		wantCollisions          int32
	}{
		{
			desc:        "no revisions",
			wantUpdate:  first,
			wantCurrent: first,
		},
		{
			desc:        "existing current revision",
			current:     "xxx",
			existing:    []string{"xxx"},
			wantUpdate:  first,
			wantCurrent: "xxx",
		},
		{
			desc:           "use persisted collision count",
			collisions:     ptr.To[int32](1),
			wantUpdate:     second,
			wantCurrent:    second,
			wantCollisions: 1,
		},
		{
			desc:           "one collision",
			current:        first,
			existing:       []string{first},
			wantUpdate:     second,
			wantCurrent:    first,
			wantCollisions: 1,
		},
		{
			desc:           "two collisions",
			current:        first,
			existing:       []string{first, second},
			wantUpdate:     "aaa-pd-68cf8745d4",
			wantCurrent:    first,
			wantCollisions: 2,
		},
	}

	for _, tc := range cases {
		t.Run(tc.desc, func(t *testing.T) {
			t.Parallel()
			var objs []client.Object
			for _, name := range tc.existing {
				rev := fake.FakeObj[appsv1.ControllerRevision](name)
				rev.Labels = map[string]string{
					v1alpha1.LabelKeyManagedBy: v1alpha1.LabelValManagedByOperator,
					v1alpha1.LabelKeyComponent: v1alpha1.LabelValComponentPD,
					v1alpha1.LabelKeyCluster:   "",
					v1alpha1.LabelKeyGroup:     "aaa",
				}
				objs = append(objs, rev)
			}
			fc := client.NewFakeClient(objs...)
			s := &fakeRevisionState{}
			// The runner is built before the group is loaded.
			run := TaskRevision(s, fc)
			s.obj = fake.FakeObj("aaa", fake.Label[v1alpha1.PDGroup]("aaa", "bbb"))
			s.obj.Status.CurrentRevision = tc.current
			s.obj.Status.CollisionCount = tc.collisions

			for range 2 {
				res, done := task.RunTask(context.Background(), run)
				require.Equal(t, task.SComplete, res.Status())
				require.False(t, done)
				assert.Equal(t, tc.wantUpdate, s.update)
				assert.Equal(t, tc.wantCurrent, s.current)
				assert.Equal(t, tc.wantCollisions, s.collisions)

				// Reconcile again with the previous result persisted in status.
				s.obj.Status.CurrentRevision = s.current
				s.obj.Status.CollisionCount = ptr.To(s.collisions)
				s.update, s.current, s.collisions = "", "", 0
			}
		})
	}
}
