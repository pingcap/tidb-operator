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
	"testing"

	"github.com/stretchr/testify/assert"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	metav1alpha1 "github.com/pingcap/tidb-operator/api/v2/meta/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
	stateutil "github.com/pingcap/tidb-operator/v2/pkg/state"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/fake"
)

func TestCondObjectIsDeleting(t *testing.T) {
	cases := []struct {
		desc         string
		state        stateutil.Object[*v1alpha1.PD]
		expectedCond bool
	}{
		{
			desc: "cond is false",
			state: newFakeObjectState[scope.PD](
				fake.FakeObj[v1alpha1.PD]("test"),
			),
		},
		{
			desc: "cond is true",
			state: newFakeObjectState[scope.PD](
				fake.FakeObj("test", fake.DeleteNow[v1alpha1.PD]()),
			),
			expectedCond: true,
		},
	}

	for i := range cases {
		c := &cases[i]
		t.Run(c.desc, func(tt *testing.T) {
			tt.Parallel()

			cond := CondObjectIsDeleting(c.state)
			assert.Equal(tt, c.expectedCond, cond.Satisfy(), c.desc)
		})
	}
}

func TestCondObjectHasBeenDeleted(t *testing.T) {
	cases := []struct {
		desc         string
		state        stateutil.Object[*v1alpha1.PD]
		expectedCond bool
	}{
		{
			desc: "cond is false",
			state: newFakeObjectState[scope.PD](
				fake.FakeObj[v1alpha1.PD]("test"),
			),
		},
		{
			desc:         "cond is true",
			state:        newFakeObjectState[scope.PD, *v1alpha1.PD](nil),
			expectedCond: true,
		},
	}

	for i := range cases {
		c := &cases[i]
		t.Run(c.desc, func(tt *testing.T) {
			tt.Parallel()

			cond := CondObjectHasBeenDeleted(c.state)
			assert.Equal(tt, c.expectedCond, cond.Satisfy(), c.desc)
		})
	}
}

func TestCondClusterIsSuspending(t *testing.T) {
	cases := []struct {
		desc         string
		state        *fakeState[v1alpha1.Cluster]
		expectedCond bool
	}{
		{
			desc: "cond is false",
			state: &fakeState[v1alpha1.Cluster]{
				obj: fake.FakeObj[v1alpha1.Cluster]("test"),
			},
		},
		{
			desc: "cond is true",
			state: &fakeState[v1alpha1.Cluster]{
				obj: fake.FakeObj("test", func(obj *v1alpha1.Cluster) *v1alpha1.Cluster {
					obj.Spec.SuspendAction = &v1alpha1.SuspendAction{
						SuspendCompute: true,
					}
					return obj
				}),
			},
			expectedCond: true,
		},
	}

	for i := range cases {
		c := &cases[i]
		t.Run(c.desc, func(tt *testing.T) {
			tt.Parallel()

			s := &fakeClusterState{s: c.state}
			cond := CondClusterIsSuspending(s)
			assert.Equal(tt, c.expectedCond, cond.Satisfy(), c.desc)
		})
	}
}

func TestCondClusterIsPaused(t *testing.T) {
	cases := []struct {
		desc         string
		state        *fakeState[v1alpha1.Cluster]
		expectedCond bool
	}{
		{
			desc: "cond is false",
			state: &fakeState[v1alpha1.Cluster]{
				obj: fake.FakeObj[v1alpha1.Cluster]("test"),
			},
		},
		{
			desc: "cond is true",
			state: &fakeState[v1alpha1.Cluster]{
				obj: fake.FakeObj("test", func(obj *v1alpha1.Cluster) *v1alpha1.Cluster {
					obj.Spec.Paused = true
					return obj
				}),
			},
			expectedCond: true,
		},
	}

	for i := range cases {
		c := &cases[i]
		t.Run(c.desc, func(tt *testing.T) {
			tt.Parallel()

			s := &fakeClusterState{s: c.state}
			cond := CondClusterIsPaused(s)
			assert.Equal(tt, c.expectedCond, cond.Satisfy(), c.desc)
		})
	}
}

func TestCondGroupIsNotProgressing(t *testing.T) {
	for _, tc := range []struct {
		name        string
		progressing *bool
		want        bool
	}{
		{name: "omitted"},
		{name: "enabled", progressing: ptr.To(true)},
		{name: "paused", progressing: ptr.To(false), want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Run("PDGroup", func(t *testing.T) {
				state := newFakeObjectState[scope.PDGroup](&v1alpha1.PDGroup{Spec: v1alpha1.PDGroupSpec{Progressing: tc.progressing}})
				assert.Equal(t, tc.want, CondGroupIsNotProgressing(state).Satisfy())
			})
			t.Run("DMGroup", func(t *testing.T) {
				state := newFakeObjectState[scope.DMGroup](&v1alpha1.DMGroup{Spec: v1alpha1.DMGroupSpec{Progressing: tc.progressing}})
				assert.Equal(t, tc.want, CondGroupIsNotProgressing(state).Satisfy())
			})
			t.Run("DMWorkerGroup", func(t *testing.T) {
				state := newFakeObjectState[scope.DMWorkerGroup](&v1alpha1.DMWorkerGroup{Spec: v1alpha1.DMWorkerGroupSpec{Progressing: tc.progressing}})
				assert.Equal(t, tc.want, CondGroupIsNotProgressing(state).Satisfy())
			})
		})
	}
}

func TestCondClusterPDAddrIsNotRegistered(t *testing.T) {
	cases := []struct {
		desc         string
		state        *fakeState[v1alpha1.Cluster]
		expectedCond bool
	}{
		{
			desc: "cond is true",
			state: &fakeState[v1alpha1.Cluster]{
				obj: fake.FakeObj[v1alpha1.Cluster]("test"),
			},
			expectedCond: true,
		},
		{
			desc: "cond is false",
			state: &fakeState[v1alpha1.Cluster]{
				obj: fake.FakeObj("test", func(obj *v1alpha1.Cluster) *v1alpha1.Cluster {
					obj.Status.PD = "http://pd:2379"
					return obj
				}),
			},
		},
	}

	for i := range cases {
		c := &cases[i]
		t.Run(c.desc, func(tt *testing.T) {
			tt.Parallel()

			s := &fakeClusterState{s: c.state}
			cond := CondClusterPDAddrIsNotRegistered(s)
			assert.Equal(tt, c.expectedCond, cond.Satisfy(), c.desc)
		})
	}
}

func TestCondFeatureGatesIsNotSynced(t *testing.T) {
	type state struct {
		stateutil.WithScope[scope.PDGroup]
		ClusterStateFunc
		ObjectStateFunc[*v1alpha1.PDGroup]
	}

	cases := []struct {
		desc         string
		state        *state
		expectedCond bool
	}{
		{
			desc: "synced, cond is false",
			state: &state{
				ClusterStateFunc: func() *v1alpha1.Cluster {
					return &v1alpha1.Cluster{
						Spec: v1alpha1.ClusterSpec{
							FeatureGates: []metav1alpha1.FeatureGate{
								{
									Name: "xxx",
								},
							},
						},
					}
				},
				ObjectStateFunc: func() *v1alpha1.PDGroup {
					return &v1alpha1.PDGroup{
						Spec: v1alpha1.PDGroupSpec{
							Features: []metav1alpha1.Feature{
								"xxx",
							},
						},
					}
				},
			},
			expectedCond: false,
		},
		{
			desc: "not synced, cond is true",
			state: &state{
				ClusterStateFunc: func() *v1alpha1.Cluster {
					return &v1alpha1.Cluster{
						Spec: v1alpha1.ClusterSpec{
							FeatureGates: []metav1alpha1.FeatureGate{
								{
									Name: "xxx",
								},
							},
						},
					}
				},
				ObjectStateFunc: func() *v1alpha1.PDGroup {
					return &v1alpha1.PDGroup{
						Spec: v1alpha1.PDGroupSpec{
							Features: []metav1alpha1.Feature{},
						},
					}
				},
			},
			expectedCond: true,
		},
		{
			desc: "unordered, cond is true",
			state: &state{
				ClusterStateFunc: func() *v1alpha1.Cluster {
					return &v1alpha1.Cluster{
						Spec: v1alpha1.ClusterSpec{
							FeatureGates: []metav1alpha1.FeatureGate{
								{
									Name: "xxx",
								},
								{
									Name: "yyy",
								},
							},
						},
					}
				},
				ObjectStateFunc: func() *v1alpha1.PDGroup {
					return &v1alpha1.PDGroup{
						Spec: v1alpha1.PDGroupSpec{
							Features: []metav1alpha1.Feature{
								"yyy",
								"xxx",
							},
						},
					}
				},
			},
			expectedCond: true,
		},
	}

	for i := range cases {
		c := &cases[i]
		t.Run(c.desc, func(tt *testing.T) {
			tt.Parallel()

			cond := CondFeatureGatesIsNotSynced(c.state)
			assert.Equal(tt, c.expectedCond, cond.Satisfy(), c.desc)
		})
	}
}

func TestCondObjectIsNotDeletingButOfflined(t *testing.T) {
	cases := []struct {
		desc         string
		state        stateutil.ScopedObject[scope.TiKV, *v1alpha1.TiKV]
		expectedCond bool
	}{
		{
			desc: "cond is false, not offlined",
			state: newFakeObjectState[scope.TiKV](
				fake.FakeObj[v1alpha1.TiKV]("test"),
			),
		},
		{
			desc: "cond is false, deleting",
			state: newFakeObjectState[scope.TiKV](
				fake.FakeObj("test", fake.DeleteNow[v1alpha1.TiKV]()),
			),
		},
		{
			desc: "cond is true",
			state: newFakeObjectState[scope.TiKV](
				fake.FakeObj("test", func(obj *v1alpha1.TiKV) *v1alpha1.TiKV {
					obj.Status.Conditions = []metav1.Condition{
						{
							Type:   v1alpha1.StoreOfflinedConditionType,
							Status: metav1.ConditionTrue,
						},
					}
					return obj
				}),
			),
			expectedCond: true,
		},
	}

	for i := range cases {
		c := &cases[i]
		t.Run(c.desc, func(tt *testing.T) {
			tt.Parallel()

			cond := CondObjectIsNotDeletingButOfflined(c.state)
			assert.Equal(tt, c.expectedCond, cond.Satisfy(), c.desc)
		})
	}
}
