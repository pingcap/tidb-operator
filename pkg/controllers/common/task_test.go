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
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	gomock "go.uber.org/mock/gomock"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	meta "github.com/pingcap/tidb-operator/api/v2/meta/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/client"
	"github.com/pingcap/tidb-operator/v2/pkg/pdapi/v1"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
	stateutil "github.com/pingcap/tidb-operator/v2/pkg/state"
	pdm "github.com/pingcap/tidb-operator/v2/pkg/timanager/pd"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/fake"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/task/v3"
)

func TestTaskContextObject(t *testing.T) {
	cases := []struct {
		desc          string
		state         *fakeState[v1alpha1.PD]
		objs          []client.Object
		unexpectedErr bool

		expectedResult task.Status
		expectedObj    *v1alpha1.PD
	}{
		{
			desc: "success",
			state: &fakeState[v1alpha1.PD]{
				ns:   "aaa",
				name: "aaa",
			},
			objs: []client.Object{
				fake.FakeObj("aaa", fake.SetNamespace[v1alpha1.PD]("aaa")),
			},
			expectedResult: task.SComplete,
			expectedObj:    fake.FakeObj("aaa", fake.SetNamespace[v1alpha1.PD]("aaa")),
		},
		{
			desc: "not found",
			state: &fakeState[v1alpha1.PD]{
				ns:   "aaa",
				name: "aaa",
			},
			expectedResult: task.SComplete,
		},
		{
			desc: "has unexpected error",
			state: &fakeState[v1alpha1.PD]{
				ns:   "aaa",
				name: "aaa",
			},
			objs: []client.Object{
				fake.FakeObj("aaa", fake.SetNamespace[v1alpha1.PD]("aaa")),
			},
			unexpectedErr:  true,
			expectedResult: task.SFail,
		},
	}

	for i := range cases {
		c := &cases[i]
		t.Run(c.desc, func(tt *testing.T) {
			tt.Parallel()

			fc := client.NewFakeClient(c.objs...)

			if c.unexpectedErr {
				fc.WithError("*", "*", errors.NewInternalError(fmt.Errorf("fake internal err")))
			}

			res, done := task.RunTask(context.Background(), TaskContextObject(c.state, fc))
			assert.Equal(tt, c.expectedResult, res.Status(), c.desc)
			assert.False(tt, done, c.desc)
			assert.Equal(tt, c.expectedObj, c.state.obj, c.desc)
		})
	}
}

func TestTaskContextCluster(t *testing.T) {
	const ns = "aaa"
	const name = "bbb-abc"
	cases := []struct {
		desc          string
		state         *fakeObjectState[scope.PD, *v1alpha1.PD]
		objs          []client.Object
		unexpectedErr bool

		expectedResult task.Status
		expectedObj    *v1alpha1.Cluster
	}{
		{
			desc: "success",
			state: newFakeObjectState[scope.PD](fake.FakeObj(name, func(obj *v1alpha1.PD) *v1alpha1.PD {
				obj.Namespace = ns
				obj.Spec.Cluster.Name = name
				return obj
			})),
			objs: []client.Object{
				fake.FakeObj(name, fake.SetNamespace[v1alpha1.Cluster](ns)),
			},
			expectedResult: task.SComplete,
			expectedObj:    fake.FakeObj(name, fake.SetNamespace[v1alpha1.Cluster](ns)),
		},
		{
			desc:           "legacy invalid instance can reach deletion tasks",
			state:          newFakeObjectState[scope.PD](fake.FakeObj("invalid", func(obj *v1alpha1.PD) *v1alpha1.PD { obj.Namespace = ns; obj.Spec.Cluster.Name = name; return obj })),
			objs:           []client.Object{fake.FakeObj(name, fake.SetNamespace[v1alpha1.Cluster](ns))},
			expectedResult: task.SComplete,
			expectedObj:    fake.FakeObj(name, fake.SetNamespace[v1alpha1.Cluster](ns)),
		},
		{
			desc: "not found",
			state: newFakeObjectState[scope.PD](fake.FakeObj(name, func(obj *v1alpha1.PD) *v1alpha1.PD {
				obj.Namespace = ns
				obj.Spec.Cluster.Name = name
				return obj
			})),
			expectedResult: task.SFail,
		},
		{
			desc: "has unexpected error",
			state: newFakeObjectState[scope.PD](fake.FakeObj(name, func(obj *v1alpha1.PD) *v1alpha1.PD {
				obj.Namespace = ns
				obj.Spec.Cluster.Name = name
				return obj
			})),
			objs: []client.Object{
				fake.FakeObj(name, fake.SetNamespace[v1alpha1.Cluster](ns)),
			},
			unexpectedErr:  true,
			expectedResult: task.SFail,
		},
	}

	for i := range cases {
		c := &cases[i]
		t.Run(c.desc, func(tt *testing.T) {
			tt.Parallel()

			fc := client.NewFakeClient(c.objs...)

			if c.unexpectedErr {
				fc.WithError("*", "*", errors.NewInternalError(fmt.Errorf("fake internal err")))
			}
			res, done := task.RunTask(context.Background(), TaskContextCluster(c.state, fc))
			assert.Equal(tt, c.expectedResult, res.Status(), c.desc)
			assert.False(tt, done, c.desc)
			assert.Equal(tt, c.expectedObj, c.state.cluster, c.desc)
		})
	}
}

func TestTaskContextClusterAllowsGroupName(t *testing.T) {
	group := &v1alpha1.PDGroup{}
	group.Name, group.Namespace = "group", "test"
	group.Spec.Cluster.Name = "cluster"
	cluster := &v1alpha1.Cluster{}
	cluster.Name, cluster.Namespace = "cluster", "test"
	state := newFakeObjectState[scope.PDGroup](group)
	result, _ := task.RunTask(context.Background(), TaskContextCluster(state, client.NewFakeClient(cluster)))
	assert.Equal(t, task.SComplete, result.Status())
	assert.Equal(t, cluster.Name, state.cluster.Name)
}

func TestTaskValidateInstanceName(t *testing.T) {
	for _, name := range []string{"invalid", "-suffix", "prefix-", "valid-name"} {
		t.Run(name, func(t *testing.T) {
			state := newFakeObjectState[scope.PD](fake.FakeObj[v1alpha1.PD](name))
			result, _ := task.RunTask(t.Context(), TaskValidateInstanceName(state))
			expected := task.SFail
			if name == "valid-name" {
				expected = task.SComplete
			}
			assert.Equal(t, expected, result.Status())
		})
	}
}

func TestTaskContextFeatureGates(t *testing.T) {
	t.Run("object features take precedence when modification is enabled", func(t *testing.T) {
		s := &struct {
			fakeObjectState[scope.PD, *v1alpha1.PD]
			stateutil.WithFeatureGates
		}{}
		// The runner is built before the context tasks load the object and cluster.
		initGates := TaskContextFeatureGates(s)
		s.obj = &v1alpha1.PD{}
		s.obj.Spec.Features = []meta.Feature{meta.FeatureModification, meta.UsePDReadyAPI}
		s.cluster = &v1alpha1.Cluster{}
		s.cluster.Spec.FeatureGates = []meta.FeatureGate{{Name: meta.VolumeAttributesClass}}

		res, done := task.RunTask(context.Background(), initGates)
		require.Equal(t, task.SComplete, res.Status())
		require.False(t, done)
		// Changing the object before the first read must not change the resolved gates.
		s.obj.Spec.Features = nil
		require.True(t, s.FeatureGates().Enabled(meta.UsePDReadyAPI))
		require.False(t, s.FeatureGates().Enabled(meta.VolumeAttributesClass))
	})

	t.Run("group falls back to cluster features", func(t *testing.T) {
		s := &struct {
			fakeObjectState[scope.PDGroup, *v1alpha1.PDGroup]
			stateutil.WithFeatureGates
		}{}
		s.obj = &v1alpha1.PDGroup{}
		s.cluster = &v1alpha1.Cluster{}
		s.cluster.Spec.FeatureGates = []meta.FeatureGate{{Name: meta.VolumeAttributesClass}}

		res, done := task.RunTask(context.Background(), TaskContextFeatureGates(s))
		require.Equal(t, task.SComplete, res.Status())
		require.False(t, done)
		s.cluster.Spec.FeatureGates = nil
		require.True(t, s.FeatureGates().Enabled(meta.VolumeAttributesClass))
	})
}

func TestTaskContextPod(t *testing.T) {
	const name = "bbb-abc"
	cases := []struct {
		desc          string
		state         *fakeObjectState[scope.PD, *v1alpha1.PD]
		objs          []client.Object
		unexpectedErr bool

		expectedResult task.Status
		expectedObj    *corev1.Pod
	}{
		{
			desc:           "invalid instance name without pod",
			state:          newFakeObjectState[scope.PD](fake.FakeObj[v1alpha1.PD]("invalid")),
			expectedResult: task.SComplete,
		},
		{
			desc: "success",
			state: newFakeObjectState[scope.PD](fake.FakeObj(name, func(obj *v1alpha1.PD) *v1alpha1.PD {
				return obj
			})),
			objs: []client.Object{
				fake.FakeObj(name, fake.InstanceOwner[scope.PD, corev1.Pod](fake.FakeObj[v1alpha1.PD](name))),
			},
			expectedResult: task.SComplete,
			expectedObj:    fake.FakeObj(name, fake.InstanceOwner[scope.PD, corev1.Pod](fake.FakeObj[v1alpha1.PD](name))),
		},
		{
			desc: "not found",
			state: newFakeObjectState[scope.PD](fake.FakeObj(name, func(obj *v1alpha1.PD) *v1alpha1.PD {
				return obj
			})),
			objs:           []client.Object{},
			expectedResult: task.SComplete,
		},
		{
			desc: "has unexpected error",
			state: newFakeObjectState[scope.PD](fake.FakeObj(name, func(obj *v1alpha1.PD) *v1alpha1.PD {
				return obj
			})),
			objs: []client.Object{
				fake.FakeObj(name, fake.InstanceOwner[scope.PD, corev1.Pod](fake.FakeObj[v1alpha1.PD](name))),
			},
			unexpectedErr:  true,
			expectedResult: task.SFail,
		},
	}

	for i := range cases {
		c := &cases[i]
		t.Run(c.desc, func(tt *testing.T) {
			tt.Parallel()

			fc := client.NewFakeClient(c.objs...)

			if c.unexpectedErr {
				fc.WithError("*", "*", errors.NewInternalError(fmt.Errorf("fake internal err")))
			}

			res, done := task.RunTask(context.Background(), TaskContextPod(c.state, fc))
			assert.Equal(tt, c.expectedResult, res.Status(), c.desc)
			assert.False(tt, done, c.desc)
			assert.Equal(tt, c.expectedObj, c.state.pod, c.desc)
		})
	}
}

func TestTaskSuspendPod(t *testing.T) {
	now := metav1.Now()
	cases := []struct {
		desc          string
		state         *fakeState[corev1.Pod]
		objs          []client.Object
		unexpectedErr bool

		expectedResult task.Status
		expectedObj    *corev1.Pod
	}{
		{
			desc:           "pod is nil",
			state:          &fakeState[corev1.Pod]{},
			expectedResult: task.SComplete,
		},
		{
			desc: "pod is deleting",
			state: &fakeState[corev1.Pod]{
				obj: fake.FakeObj("aaa", fake.DeleteTimestamp[corev1.Pod](&now)),
			},
			expectedResult: task.SComplete,
			expectedObj:    fake.FakeObj("aaa", fake.DeleteTimestamp[corev1.Pod](&now)),
		},
		{
			// means pod has been fully deleted after it is fetched previously
			desc: "pod is deleted",
			state: &fakeState[corev1.Pod]{
				obj: fake.FakeObj[corev1.Pod]("aaa"),
			},
			expectedResult: task.SComplete,
			expectedObj:    fake.FakeObj[corev1.Pod]("aaa"),
		},
		{
			desc: "delete pod",
			state: &fakeState[corev1.Pod]{
				obj: fake.FakeObj[corev1.Pod]("aaa"),
			},
			objs: []client.Object{
				fake.FakeObj[corev1.Pod]("aaa"),
			},
			expectedResult: task.SRetry,
			expectedObj:    fake.FakeObj[corev1.Pod]("aaa"),
		},
		{
			desc: "delete pod with unexpected err",
			state: &fakeState[corev1.Pod]{
				obj: fake.FakeObj[corev1.Pod]("aaa"),
			},
			objs: []client.Object{
				fake.FakeObj[corev1.Pod]("aaa"),
			},
			unexpectedErr:  true,
			expectedResult: task.SFail,
		},
	}

	for i := range cases {
		c := &cases[i]
		t.Run(c.desc, func(tt *testing.T) {
			tt.Parallel()

			fc := client.NewFakeClient(c.objs...)

			if c.unexpectedErr {
				fc.WithError("*", "*", errors.NewInternalError(fmt.Errorf("fake internal err")))
			}

			s := &fakePodState{s: c.state}
			res, done := task.RunTask(context.Background(), TaskSuspendPod(s, fc))
			assert.Equal(tt, c.expectedResult, res.Status(), c.desc)
			assert.False(tt, done, c.desc)
			if !c.unexpectedErr {
				assert.Equal(tt, c.expectedObj, c.state.obj, c.desc)
			}
		})
	}
}

func TestTaskServerLabels(t *testing.T) {
	cases := []struct {
		desc          string
		pdUnavailable bool
		state         *fakeServerLabelsState
		objs          []client.Object
		pdConfig      *pdapi.PDConfigFromAPI
		pdErr         error
		setLabelsErr  error
		unexpectedErr bool

		expectedResult task.Status
		expectedLabels map[string]string
	}{
		{
			desc:           "pd client is unavailable or caches are not synced",
			pdUnavailable:  true,
			state:          &fakeServerLabelsState{},
			expectedResult: task.SRetry,
		},
		{
			desc:           "pod is nil",
			state:          &fakeServerLabelsState{},
			expectedResult: task.SWait,
		},
		{
			desc: "pod is terminating",
			state: &fakeServerLabelsState{
				pod: fake.FakeObj("test-pod", func(obj *corev1.Pod) *corev1.Pod {
					obj.DeletionTimestamp = &metav1.Time{Time: time.Now()}
					return obj
				}),
			},
			expectedResult: task.SWait,
		},
		{
			desc: "pod is not scheduled",
			state: &fakeServerLabelsState{
				obj: fake.FakeObj[v1alpha1.TiDB]("test-tidb"),
				pod: fake.FakeObj("test-pod", func(obj *corev1.Pod) *corev1.Pod {
					obj.Spec.NodeName = ""
					return obj
				}),
			},
			expectedResult: task.SWait,
		},
		{
			desc: "failed to get node",
			state: &fakeServerLabelsState{
				obj: fake.FakeObj[v1alpha1.TiDB]("test-tidb"),
				pod: fake.FakeObj("test-pod", func(obj *corev1.Pod) *corev1.Pod {
					obj.Spec.NodeName = "test-node"
					return obj
				}),
			},
			unexpectedErr:  true,
			expectedResult: task.SFail,
		},
		{
			desc: "failed to get pd config",
			state: &fakeServerLabelsState{
				obj: fake.FakeObj[v1alpha1.TiDB]("test-tidb"),
				pod: fake.FakeObj("test-pod", func(obj *corev1.Pod) *corev1.Pod {
					obj.Spec.NodeName = "test-node"
					return obj
				}),
			},
			objs: []client.Object{
				fake.FakeObj("test-node", func(obj *corev1.Node) *corev1.Node {
					obj.Name = "test-node"
					return obj
				}),
			},
			pdErr:          fmt.Errorf("failed to get pd config"),
			expectedResult: task.SFail,
		},
		{
			desc: "zone label not found",
			state: &fakeServerLabelsState{
				obj: fake.FakeObj("test-tidb", func(obj *v1alpha1.TiDB) *v1alpha1.TiDB {
					obj.Spec.Server.Labels = map[string]string{
						"foo": "bar",
					}
					return obj
				}),
				pod: fake.FakeObj("test-pod", func(obj *corev1.Pod) *corev1.Pod {
					obj.Spec.NodeName = "test-node"
					return obj
				}),
				serverLabels: map[string]string{
					"foo": "bar",
				},
			},
			objs: []client.Object{
				fake.FakeObj("test-node", func(obj *corev1.Node) *corev1.Node {
					obj.Name = "test-node"
					return obj
				}),
			},
			pdConfig: &pdapi.PDConfigFromAPI{
				Replication: &pdapi.PDReplicationConfig{
					LocationLabels: []string{"other-label"},
				},
			},
			expectedResult: task.SComplete,
			expectedLabels: map[string]string{
				"foo": "bar",
			},
		},
		{
			desc: "failed to set labels",
			state: &fakeServerLabelsState{
				obj: fake.FakeObj("test-tidb", func(obj *v1alpha1.TiDB) *v1alpha1.TiDB {
					obj.Spec.Server.Labels = map[string]string{
						"existing-label": "value",
					}
					return obj
				}),
				pod: fake.FakeObj("test-pod", func(obj *corev1.Pod) *corev1.Pod {
					obj.Spec.NodeName = "test-node"
					return obj
				}),
				serverLabels: map[string]string{
					"existing-label": "value",
				},
			},
			objs: []client.Object{
				fake.FakeObj("test-node", func(obj *corev1.Node) *corev1.Node {
					obj.Name = "test-node"
					obj.Labels = map[string]string{
						"zone": "zone1",
					}
					return obj
				}),
			},
			pdConfig: &pdapi.PDConfigFromAPI{
				Replication: &pdapi.PDReplicationConfig{
					LocationLabels: []string{"zone"},
				},
			},
			setLabelsErr:   fmt.Errorf("failed to set labels"),
			expectedResult: task.SFail,
		},
		{
			desc: "success",
			state: &fakeServerLabelsState{
				obj: fake.FakeObj("test-tidb", func(obj *v1alpha1.TiDB) *v1alpha1.TiDB {
					obj.Spec.Server.Labels = map[string]string{
						"existing-label": "value",
					}
					return obj
				}),
				pod: fake.FakeObj("test-pod", func(obj *corev1.Pod) *corev1.Pod {
					obj.Spec.NodeName = "test-node"
					return obj
				}),
				serverLabels: map[string]string{
					"existing-label": "value",
				},
			},
			objs: []client.Object{
				fake.FakeObj("test-node", func(obj *corev1.Node) *corev1.Node {
					obj.Name = "test-node"
					obj.Labels = map[string]string{
						"zone": "zone1",
					}
					return obj
				}),
			},
			pdConfig: &pdapi.PDConfigFromAPI{
				Replication: &pdapi.PDReplicationConfig{
					LocationLabels: []string{"zone"},
				},
			},
			expectedResult: task.SComplete,
			expectedLabels: map[string]string{
				"existing-label": "value",
				"zone":           "zone1",
			},
		},
	}

	for i := range cases {
		c := &cases[i]
		t.Run(c.desc, func(tt *testing.T) {
			tt.Parallel()

			fc := client.NewFakeClient(c.objs...)
			if c.unexpectedErr {
				fc.WithError("*", "*", errors.NewInternalError(fmt.Errorf("fake internal err")))
			}

			ctrl := gomock.NewController(tt)
			pdClient := pdapi.NewMockPDClient(ctrl)
			if c.pdConfig != nil {
				pdClient.EXPECT().GetConfig(gomock.Any()).Return(c.pdConfig, nil)
			} else if c.pdErr != nil {
				pdClient.EXPECT().GetConfig(gomock.Any()).Return(nil, c.pdErr)
			} else {
				pdClient.EXPECT().GetConfig(gomock.Any()).Return(&pdapi.PDConfigFromAPI{
					Replication: &pdapi.PDReplicationConfig{
						LocationLabels: []string{},
					},
				}, nil).AnyTimes()
			}
			manager := pdm.NewMockPDClientManager[*v1alpha1.Cluster, pdm.PDClient](ctrl)
			if c.pdUnavailable {
				manager.EXPECT().Get(gomock.Any()).Return(nil, false)
			} else {
				pc := pdm.NewMockPDClient(ctrl)
				manager.EXPECT().Get(gomock.Any()).Return(pc, true)
				pc.EXPECT().HasSynced().Return(true)
				pc.EXPECT().Underlay().Return(pdClient).AnyTimes()
			}
			setLabelsCalled := false
			setLabelsFunc := func(ctx context.Context, labels map[string]string) error {
				setLabelsCalled = true
				if c.setLabelsErr != nil {
					return c.setLabelsErr
				}
				c.state.serverLabels = labels
				return nil
			}

			res, done := task.RunTask(context.Background(), TaskServerLabels(c.state, fc, manager, setLabelsFunc))
			assert.Equal(tt, c.expectedResult, res.Status(), c.desc)
			assert.False(tt, done, c.desc)
			if c.pdUnavailable {
				assert.Equal(tt, task.DefaultRequeueAfter, res.RequeueAfter())
				assert.False(tt, setLabelsCalled)
			}

			if c.expectedLabels != nil {
				assert.True(tt, setLabelsCalled, c.desc)
				assert.Equal(tt, c.expectedLabels, c.state.serverLabels, c.desc)
			}
		})
	}
}

type peerSliceState struct {
	*fakeObjectState[scope.PD, *v1alpha1.PD]
	peers []*v1alpha1.PD
}

func (s *peerSliceState) SetInstanceSlice(peers []*v1alpha1.PD) { s.peers = peers }

func TestTaskContextPeerSlicePreservesAllPeers(t *testing.T) {
	for _, peerName := range []string{"pd-xyz", "invalid", "-suffix", "prefix-"} {
		t.Run(peerName, func(t *testing.T) {
			current := &v1alpha1.PD{ObjectMeta: metav1.ObjectMeta{Name: "pd-abc", Namespace: "test"}}
			current.Spec.Cluster.Name = "cluster"
			peer := current.DeepCopy()
			peer.Name = peerName
			peer.Labels = map[string]string{
				v1alpha1.LabelKeyManagedBy: v1alpha1.LabelValManagedByOperator,
				v1alpha1.LabelKeyCluster:   "cluster",
				v1alpha1.LabelKeyComponent: "pd",
			}
			state := &peerSliceState{fakeObjectState: newFakeObjectState[scope.PD](current)}
			result, _ := task.RunTask(t.Context(), TaskContextPeerSlice(state, client.NewFakeClient(peer)))
			assert.Equal(t, task.SComplete, result.Status())
			assert.Len(t, state.peers, 1)
			assert.Equal(t, peerName, state.peers[0].Name)
		})
	}
}

func TestTaskContextClusterInstanceSlice(t *testing.T) {
	state := &peerSliceState{fakeObjectState: newFakeObjectState[scope.PD](&v1alpha1.PD{})}
	state.SetCluster(&v1alpha1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "tc", Namespace: "test"}})
	pd := func(name, namespace, cluster, group string) *v1alpha1.PD {
		return &v1alpha1.PD{ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: namespace,
			Labels: map[string]string{
				v1alpha1.LabelKeyManagedBy: v1alpha1.LabelValManagedByOperator,
				v1alpha1.LabelKeyCluster:   cluster,
				v1alpha1.LabelKeyComponent: "pd",
				v1alpha1.LabelKeyGroup:     group,
			},
		}}
	}
	c := client.NewFakeClient(
		pd("pd-a", "test", "tc", "a"),
		pd("pd-b", "test", "tc", "b"),
		pd("other-cluster", "test", "other", "a"),
		pd("other-namespace", "other", "tc", "a"),
	)
	result, _ := task.RunTask(t.Context(), TaskContextClusterInstanceSlice[scope.PD](state, c))
	require.Equal(t, task.SComplete, result.Status(), result.Message())
	require.Len(t, state.peers, 2)
	assert.Equal(t, "pd-a", state.peers[0].Name)
	assert.Equal(t, "pd-b", state.peers[1].Name)
}

func TestTaskContextClusterGroupSlice(t *testing.T) {
	state := &struct {
		*fakeObjectState[scope.PD, *v1alpha1.PD]
		stateutil.WithGroupSlice[*v1alpha1.PDGroup]
	}{fakeObjectState: newFakeObjectState[scope.PD](&v1alpha1.PD{})}
	group := func(name, namespace, cluster string) *v1alpha1.PDGroup {
		g := &v1alpha1.PDGroup{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace}}
		g.Spec.Cluster.Name = cluster
		return g
	}
	c := client.NewFakeClient(
		group("b", "test", "tc"),
		group("a", "test", "tc"),
		group("other-cluster", "test", "other"),
		group("other-namespace", "other", "tc"),
	)
	load := TaskContextClusterGroupSlice[scope.PDGroup](state, c)
	state.SetCluster(&v1alpha1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "tc", Namespace: "test"}})
	result, _ := task.RunTask(t.Context(), load)
	require.Equal(t, task.SComplete, result.Status(), result.Message())
	require.Len(t, state.GroupSlice(), 2)
	require.Equal(t, "a", state.GroupSlice()[0].Name)
	require.Equal(t, "b", state.GroupSlice()[1].Name)
}
