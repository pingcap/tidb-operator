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

package revision

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/client"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
	"github.com/pingcap/tidb-operator/v2/pkg/scheme"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/fake"
	"github.com/pingcap/tidb-operator/v2/third_party/kubernetes/pkg/controller/history"
)

func TestProgressingDoesNotChangeRevision(t *testing.T) {
	group := fake.FakeObj[v1alpha1.TiKVGroup]("aaa")
	gvk, err := apiutil.GVKForObject(group, scheme.Scheme)
	require.NoError(t, err)
	before, err := getPatch(group, gvk)
	require.NoError(t, err)
	group.Spec.Progressing = ptr.To(false)
	paused, err := getPatch(group, gvk)
	require.NoError(t, err)
	assert.Equal(t, before, paused)
	group.Spec.Progressing = ptr.To(true)
	resumed, err := getPatch(group, gvk)
	require.NoError(t, err)
	assert.Equal(t, before, resumed)
}

func TestRouteDrainDoesNotChangeRevision(t *testing.T) {
	group := fake.FakeObj[v1alpha1.TiKVWorkerGroup]("aaa")
	gvk, err := apiutil.GVKForObject(group, scheme.Scheme)
	require.NoError(t, err)
	before, err := getPatch(group, gvk)
	require.NoError(t, err)
	group.Annotations = map[string]string{v1alpha1.AnnoKeyTiKVWorkerRouteDrain: "token"}
	draining, err := getPatch(group, gvk)
	require.NoError(t, err)
	assert.Equal(t, before, draining)
}

// FakeHistoryClient is a fake implementation of Interface that is useful for testing.
type FakeHistoryClient struct {
	Revisions  []*appsv1.ControllerRevision
	CreateFunc func(parent client.Object, revision *appsv1.ControllerRevision, collisionCount *int32) (*appsv1.ControllerRevision, error)
}

func (f *FakeHistoryClient) CreateControllerRevision(_ context.Context, parent client.Object, revision *appsv1.ControllerRevision, collisionCount *int32) (*appsv1.ControllerRevision, error) {
	if f.CreateFunc != nil {
		rev, err := f.CreateFunc(parent, revision, collisionCount)
		if err != nil {
			f.Revisions = append(f.Revisions, rev)
		}
		return rev, err
	}
	return nil, nil
}

func (f *FakeHistoryClient) DeleteControllerRevision(_ context.Context, revision *appsv1.ControllerRevision) error {
	for i, r := range f.Revisions {
		if r.Name == revision.Name {
			f.Revisions = append(f.Revisions[:i], f.Revisions[i+1:]...)
			return nil
		}
	}
	return nil
}

func (f *FakeHistoryClient) ListControllerRevisions(_ context.Context, _ client.Object, _ labels.Selector) ([]*appsv1.ControllerRevision, error) {
	return f.Revisions, nil
}

func (f *FakeHistoryClient) UpdateControllerRevision(_ context.Context, revision *appsv1.ControllerRevision, newRevision int64) (*appsv1.ControllerRevision, error) {
	for _, r := range f.Revisions {
		if r.Name == revision.Name {
			r.Revision = newRevision
			return r, nil
		}
	}
	return nil, nil
}

var _ history.Interface = &FakeHistoryClient{}

func withRevision(currentRev, updateRev string) fake.ChangeFunc[v1alpha1.TiDB, *v1alpha1.TiDB] {
	return func(tidb *v1alpha1.TiDB) *v1alpha1.TiDB {
		tidb.Status.CurrentRevision = currentRev
		tidb.Status.UpdateRevision = updateRev
		return tidb
	}
}

func TestTruncateHistory(t *testing.T) {
	tests := []struct {
		name      string
		instances []*v1alpha1.TiDB
		revisions []*appsv1.ControllerRevision
		current   *appsv1.ControllerRevision
		update    *appsv1.ControllerRevision
		limit     *int32
		expected  []*appsv1.ControllerRevision
	}{
		{
			name:      "no revisions to truncate",
			instances: []*v1alpha1.TiDB{},
			revisions: []*appsv1.ControllerRevision{
				fake.FakeObj[appsv1.ControllerRevision]("rev1"),
				fake.FakeObj[appsv1.ControllerRevision]("rev2"),
			},
			current: fake.FakeObj[appsv1.ControllerRevision]("rev1"),
			update:  fake.FakeObj[appsv1.ControllerRevision]("rev2"),
			limit:   ptr.To[int32](2),
			expected: []*appsv1.ControllerRevision{
				fake.FakeObj[appsv1.ControllerRevision]("rev1"),
				fake.FakeObj[appsv1.ControllerRevision]("rev2"),
			},
		},
		{
			name:      "truncate one revision",
			instances: []*v1alpha1.TiDB{},
			revisions: []*appsv1.ControllerRevision{
				fake.FakeObj[appsv1.ControllerRevision]("rev1"),
				fake.FakeObj[appsv1.ControllerRevision]("rev2"),
				fake.FakeObj[appsv1.ControllerRevision]("rev3"),
				fake.FakeObj[appsv1.ControllerRevision]("rev4"),
			},
			current: fake.FakeObj[appsv1.ControllerRevision]("rev4"),
			update:  fake.FakeObj[appsv1.ControllerRevision]("rev4"),
			limit:   ptr.To[int32](2),
			expected: []*appsv1.ControllerRevision{
				fake.FakeObj[appsv1.ControllerRevision]("rev2"),
				fake.FakeObj[appsv1.ControllerRevision]("rev3"),
				fake.FakeObj[appsv1.ControllerRevision]("rev4"),
			},
		},
		{
			name:      "truncate multiple revisions",
			instances: []*v1alpha1.TiDB{},
			revisions: []*appsv1.ControllerRevision{
				fake.FakeObj[appsv1.ControllerRevision]("rev1"),
				fake.FakeObj[appsv1.ControllerRevision]("rev2"),
				fake.FakeObj[appsv1.ControllerRevision]("rev3"),
				fake.FakeObj[appsv1.ControllerRevision]("rev4"),
			},
			current: fake.FakeObj[appsv1.ControllerRevision]("rev3"),
			update:  fake.FakeObj[appsv1.ControllerRevision]("rev4"),
			limit:   ptr.To[int32](0),
			expected: []*appsv1.ControllerRevision{
				fake.FakeObj[appsv1.ControllerRevision]("rev3"),
				fake.FakeObj[appsv1.ControllerRevision]("rev4"),
			},
		},
		{
			name: "complex case",
			instances: []*v1alpha1.TiDB{
				fake.FakeObj("tidb1", withRevision("rev4", "rev4")),
				fake.FakeObj("tidb2", withRevision("rev3", "rev4")),
				fake.FakeObj("tidb3", withRevision("rev3", "rev5")),
				fake.FakeObj("tidb4", withRevision("rev4", "rev5")),
			},
			revisions: []*appsv1.ControllerRevision{
				fake.FakeObj[appsv1.ControllerRevision]("rev1"),
				fake.FakeObj[appsv1.ControllerRevision]("rev2"),
				fake.FakeObj[appsv1.ControllerRevision]("rev3"),
				fake.FakeObj[appsv1.ControllerRevision]("rev4"),
				fake.FakeObj[appsv1.ControllerRevision]("rev5"),
				fake.FakeObj[appsv1.ControllerRevision]("rev6"),
			},
			current: fake.FakeObj[appsv1.ControllerRevision]("rev4"),
			update:  fake.FakeObj[appsv1.ControllerRevision]("rev5"),
			limit:   ptr.To[int32](1),
			expected: []*appsv1.ControllerRevision{
				fake.FakeObj[appsv1.ControllerRevision]("rev3"),
				fake.FakeObj[appsv1.ControllerRevision]("rev4"),
				fake.FakeObj[appsv1.ControllerRevision]("rev5"),
				fake.FakeObj[appsv1.ControllerRevision]("rev6"),
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cli := &FakeHistoryClient{
				Revisions: tt.revisions,
			}
			ctx := context.TODO()
			err := TruncateHistory[scope.TiDB](ctx, cli, tt.instances, tt.revisions, tt.current.Name, tt.update.Name, tt.limit)
			require.NoError(t, err)

			remainingRevisions, err := cli.ListControllerRevisions(ctx, nil, labels.Everything())
			require.NoError(t, err)
			assert.Len(t, remainingRevisions, len(tt.expected))
			m := make(map[string]struct{}, len(remainingRevisions))
			for _, r := range remainingRevisions {
				m[r.Name] = struct{}{}
			}
			for _, r := range tt.expected {
				if _, ok := m[r.Name]; !ok {
					t.Errorf("expected revision %s not found", r.Name)
				}
			}
		})
	}
}

func TestGetCurrentAndUpdate(t *testing.T) {
	pdg := &v1alpha1.PDGroup{
		ObjectMeta: metav1.ObjectMeta{
			Name: "basic",
		},
		Spec: v1alpha1.PDGroupSpec{
			Cluster: v1alpha1.ClusterReference{
				Name: "basic",
			},
			Replicas: ptr.To[int32](1),
		},
	}
	gvk, err := apiutil.GVKForObject(pdg, scheme.Scheme)
	require.NoError(t, err)

	rev1, err := newRevision(pdg, "pd", nil, gvk, 0, ptr.To[int32](0))
	require.NoError(t, err)

	pdg2 := pdg.DeepCopy()
	pdg2.Spec.Replicas = ptr.To[int32](3)
	rev2, err := newRevision(pdg2, "pd", nil, gvk, 1, ptr.To[int32](0))
	require.NoError(t, err)

	pdg3 := pdg.DeepCopy()
	pdg3.Spec.Template.Spec.Version = "xxx"
	rev3, err := newRevision(pdg3, "pd", nil, gvk, 2, ptr.To[int32](0))
	require.NoError(t, err)

	require.Equal(t, rev1.Name, rev2.Name)
	require.NotEqual(t, rev1.Name, rev3.Name)

	tests := []struct {
		name           string
		group          client.Object
		revisions      []*appsv1.ControllerRevision
		accessor       *v1alpha1.PDGroup
		expectedCurRev string
		expectedUpdRev string
		expectedErr    bool
	}{
		{
			name:           "no existing revisions",
			group:          pdg,
			revisions:      []*appsv1.ControllerRevision{},
			accessor:       pdg,
			expectedCurRev: rev1.Name,
			expectedUpdRev: rev1.Name,
			expectedErr:    false,
		},
		{
			name:           "change replicas, no revision change",
			group:          pdg2,
			revisions:      []*appsv1.ControllerRevision{rev1},
			accessor:       pdg2,
			expectedCurRev: rev1.Name,
			expectedUpdRev: rev1.Name,
			expectedErr:    false,
		},
		{
			name:           "change template",
			group:          pdg3,
			revisions:      []*appsv1.ControllerRevision{rev1},
			accessor:       pdg3,
			expectedCurRev: rev3.Name,
			expectedUpdRev: rev3.Name,
			expectedErr:    false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cli := &FakeHistoryClient{
				Revisions: tt.revisions,
				CreateFunc: func(_ client.Object, revision *appsv1.ControllerRevision, _ *int32) (*appsv1.ControllerRevision, error) {
					return revision, nil
				},
			}
			curRev, updRev, _, err := GetCurrentAndUpdate(context.TODO(), tt.group, "pd", nil, tt.revisions, cli, tt.accessor.Status.CurrentRevision, tt.accessor.Status.CollisionCount)
			if tt.expectedErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				assert.Equal(t, tt.expectedCurRev, curRev.Name)
				assert.Equal(t, tt.expectedUpdRev, updRev.Name)
			}
		})
	}
}
