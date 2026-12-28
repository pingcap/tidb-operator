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
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	metav1alpha1 "github.com/pingcap/tidb-operator/api/v2/meta/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/client"
	"github.com/pingcap/tidb-operator/v2/pkg/controllers/common"
	"github.com/pingcap/tidb-operator/v2/pkg/features"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/fake"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/task/v3"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/tracker"
)

const (
	oldRevision = "old"
	newRevision = "new"
)

func TestTaskUpdater(t *testing.T) {
	cases := []struct {
		desc          string
		state         *ReconcileContext
		objs          []client.Object
		unexpectedErr bool

		expectedStatus  task.Status
		expectedTiKVNum int
	}{
		{
			desc: "no kvs with 1 replicas",
			state: &ReconcileContext{
				State: &state{
					kvg:     fake.FakeObj[v1alpha1.TiKVGroup]("aaa"),
					cluster: fake.FakeObj[v1alpha1.Cluster]("cluster"),
				},
			},

			expectedStatus:  task.SWait,
			expectedTiKVNum: 1,
		},
		{
			desc: "version upgrade check",
			state: &ReconcileContext{
				State: &state{
					kvg: fake.FakeObj("aaa", func(obj *v1alpha1.TiKVGroup) *v1alpha1.TiKVGroup {
						obj.Spec.Template.Spec.Version = "v8.1.0"
						obj.Spec.Cluster.Name = "cluster"
						obj.Status.Version = "v8.0.0"
						return obj
					}),
					cluster: fake.FakeObj[v1alpha1.Cluster]("cluster"),
				},
			},
			objs: []client.Object{
				fake.FakeObj("aaa", func(obj *v1alpha1.PDGroup) *v1alpha1.PDGroup {
					obj.Spec.Cluster.Name = "cluster"
					obj.Spec.Replicas = ptr.To[int32](1)
					obj.Spec.Template.Spec.Version = "v8.1.0"
					obj.Status.Version = "v8.0.0"
					return obj
				}),
			},

			expectedStatus: task.SRetry,
		},
		{
			desc: "1 updated tikv with 1 replicas",
			state: &ReconcileContext{
				State: &state{
					kvg:     fake.FakeObj[v1alpha1.TiKVGroup]("aaa"),
					cluster: fake.FakeObj[v1alpha1.Cluster]("cluster"),
					kvs: []*v1alpha1.TiKV{
						fakeAvailableTiKV("aaa-xxx", fake.FakeObj[v1alpha1.TiKVGroup]("aaa"), newRevision),
					},
					updateRevision: newRevision,
				},
			},

			expectedStatus:  task.SComplete,
			expectedTiKVNum: 1,
		},
		{
			desc: "no kvs with 2 replicas",
			state: &ReconcileContext{
				State: &state{
					kvg: fake.FakeObj("aaa", func(obj *v1alpha1.TiKVGroup) *v1alpha1.TiKVGroup {
						obj.Spec.Replicas = ptr.To[int32](2)
						return obj
					}),
					cluster: fake.FakeObj[v1alpha1.Cluster]("cluster"),
				},
			},

			expectedStatus:  task.SWait,
			expectedTiKVNum: 2,
		},
		{
			desc: "no kvs with 2 replicas and call api failed",
			state: &ReconcileContext{
				State: &state{
					kvg: fake.FakeObj("aaa", func(obj *v1alpha1.TiKVGroup) *v1alpha1.TiKVGroup {
						obj.Spec.Replicas = ptr.To[int32](2)
						return obj
					}),
					cluster: fake.FakeObj[v1alpha1.Cluster]("cluster"),
				},
			},
			unexpectedErr: true,

			expectedStatus: task.SFail,
		},
		{
			desc: "1 outdated tikv with 2 replicas",
			state: &ReconcileContext{
				State: &state{
					kvg: fake.FakeObj("aaa", func(obj *v1alpha1.TiKVGroup) *v1alpha1.TiKVGroup {
						obj.Spec.Replicas = ptr.To[int32](2)
						return obj
					}),
					cluster: fake.FakeObj[v1alpha1.Cluster]("cluster"),
					kvs: []*v1alpha1.TiKV{
						fakeAvailableTiKV("aaa-xxx", fake.FakeObj[v1alpha1.TiKVGroup]("aaa"), oldRevision),
					},
					updateRevision: newRevision,
				},
			},

			expectedStatus:  task.SWait,
			expectedTiKVNum: 2,
		},
		{
			desc: "1 outdated tikv with 2 replicas but cannot call api, will fail",
			state: &ReconcileContext{
				State: &state{
					kvg: fake.FakeObj("aaa", func(obj *v1alpha1.TiKVGroup) *v1alpha1.TiKVGroup {
						obj.Spec.Replicas = ptr.To[int32](2)
						return obj
					}),
					cluster: fake.FakeObj[v1alpha1.Cluster]("cluster"),
					kvs: []*v1alpha1.TiKV{
						fakeAvailableTiKV("aaa-xxx", fake.FakeObj[v1alpha1.TiKVGroup]("aaa"), oldRevision),
					},
					updateRevision: newRevision,
				},
			},
			unexpectedErr: true,

			expectedStatus: task.SFail,
		},
		{
			desc: "2 updated tikv with 2 replicas",
			state: &ReconcileContext{
				State: &state{
					kvg: fake.FakeObj("aaa", func(obj *v1alpha1.TiKVGroup) *v1alpha1.TiKVGroup {
						obj.Spec.Replicas = ptr.To[int32](2)
						return obj
					}),
					cluster: fake.FakeObj[v1alpha1.Cluster]("cluster"),
					kvs: []*v1alpha1.TiKV{
						fakeAvailableTiKV("aaa-xxx", fake.FakeObj[v1alpha1.TiKVGroup]("aaa"), newRevision),
						fakeAvailableTiKV("aaa-yyy", fake.FakeObj[v1alpha1.TiKVGroup]("aaa"), newRevision),
					},
					updateRevision: newRevision,
				},
			},

			expectedStatus:  task.SComplete,
			expectedTiKVNum: 2,
		},
		{
			desc: "2 updated tikv with 2 replicas and cannot call api, can complete",
			state: &ReconcileContext{
				State: &state{
					kvg: fake.FakeObj("aaa", func(obj *v1alpha1.TiKVGroup) *v1alpha1.TiKVGroup {
						obj.Spec.Replicas = ptr.To[int32](2)
						return obj
					}),
					cluster: fake.FakeObj[v1alpha1.Cluster]("cluster"),
					kvs: []*v1alpha1.TiKV{
						fakeAvailableTiKV("aaa-xxx", fake.FakeObj[v1alpha1.TiKVGroup]("aaa"), newRevision),
						fakeAvailableTiKV("aaa-yyy", fake.FakeObj[v1alpha1.TiKVGroup]("aaa"), newRevision),
					},
					updateRevision: newRevision,
				},
			},
			unexpectedErr: true,

			expectedStatus:  task.SComplete,
			expectedTiKVNum: 2,
		},
		{
			desc: "updated tikv waits until evict leader scheduler is removed",
			state: &ReconcileContext{
				State: &state{
					kvg:     fake.FakeObj[v1alpha1.TiKVGroup]("aaa"),
					cluster: fake.FakeObj[v1alpha1.Cluster]("cluster"),
					kvs: []*v1alpha1.TiKV{
						fakeAvailableTiKV("aaa-xxx", fake.FakeObj[v1alpha1.TiKVGroup]("aaa"), newRevision, func(obj *v1alpha1.TiKV) *v1alpha1.TiKV {
							for i := range obj.Status.Conditions {
								if obj.Status.Conditions[i].Type == v1alpha1.TiKVCondLeadersEvicted {
									obj.Status.Conditions[i].Status = metav1.ConditionTrue
									obj.Status.Conditions[i].Reason = v1alpha1.ReasonEvicted
								}
							}
							return obj
						}),
					},
					updateRevision: newRevision,
				},
			},

			expectedStatus:  task.SWait,
			expectedTiKVNum: 1,
		},
		{
			desc: "updated tikv waits until evict leader scheduler removal is stable",
			state: &ReconcileContext{
				State: &state{
					kvg: fake.FakeObj("aaa", func(obj *v1alpha1.TiKVGroup) *v1alpha1.TiKVGroup {
						obj.Spec.MinReadySeconds = ptr.To[int64](60)
						return obj
					}),
					cluster: fake.FakeObj[v1alpha1.Cluster]("cluster"),
					kvs: []*v1alpha1.TiKV{
						fakeAvailableTiKV("aaa-xxx", fake.FakeObj[v1alpha1.TiKVGroup]("aaa"), newRevision, func(obj *v1alpha1.TiKV) *v1alpha1.TiKV {
							for i := range obj.Status.Conditions {
								if obj.Status.Conditions[i].Type == v1alpha1.TiKVCondLeadersEvicted {
									obj.Status.Conditions[i].LastTransitionTime = metav1.NewTime(time.Now().Add(-30 * time.Second))
								}
							}
							return obj
						}),
					},
					updateRevision: newRevision,
				},
			},

			expectedStatus:  task.SRetry,
			expectedTiKVNum: 1,
		},
		{
			// NOTE: it not really check whether the policy is worked
			// It should be tested in /pkg/updater and /pkg/updater/policy package
			desc: "topology evenly spread",
			state: &ReconcileContext{
				State: &state{
					kvg: fake.FakeObj("aaa", func(obj *v1alpha1.TiKVGroup) *v1alpha1.TiKVGroup {
						obj.Spec.Replicas = ptr.To[int32](3)
						obj.Spec.SchedulePolicies = append(obj.Spec.SchedulePolicies, v1alpha1.SchedulePolicy{
							Type: v1alpha1.SchedulePolicyTypeEvenlySpread,
							EvenlySpread: &v1alpha1.SchedulePolicyEvenlySpread{
								Topologies: []v1alpha1.ScheduleTopology{
									{
										Topology: v1alpha1.Topology{
											"zone": "us-west-1a",
										},
									},
									{
										Topology: v1alpha1.Topology{
											"zone": "us-west-1b",
										},
									},
									{
										Topology: v1alpha1.Topology{
											"zone": "us-west-1c",
										},
									},
								},
							},
						})
						return obj
					}),
					cluster: fake.FakeObj[v1alpha1.Cluster]("cluster"),
				},
			},

			expectedStatus:  task.SWait,
			expectedTiKVNum: 3,
		},
	}

	for i := range cases {
		c := &cases[i]
		t.Run(c.desc, func(tt *testing.T) {
			tt.Parallel()

			ctx := context.Background()
			c.objs = append(c.objs, c.state.Object(), c.state.Cluster())
			fc := client.NewFakeClient(c.objs...)
			for _, obj := range c.state.InstanceSlice() {
				require.NoError(tt, fc.Apply(ctx, obj.DeepCopy()), c.desc)
				require.NoError(tt, fc.Status().Update(ctx, obj.DeepCopy()), c.desc)
			}

			if c.unexpectedErr {
				// cannot create or update tikv instance
				fc.WithError("patch", "tikvs", errors.NewInternalError(fmt.Errorf("fake internal err")))
			}

			af := tracker.New().AllocateFactory("tikv")
			res, done := task.RunTask(ctx, TaskUpdater(c.state, fc, af))
			assert.Equal(tt, c.expectedStatus.String(), res.Status().String(), c.desc)
			assert.False(tt, done, c.desc)

			if !c.unexpectedErr {
				kvs := v1alpha1.TiKVList{}
				require.NoError(tt, fc.List(ctx, &kvs), c.desc)
				assert.Len(tt, kvs.Items, c.expectedTiKVNum, c.desc)
			}
		})
	}
}

func TestTiKVNewerCopiesTemplateCacheTTLSeconds(t *testing.T) {
	kvg := fake.FakeObj("aaa", func(obj *v1alpha1.TiKVGroup) *v1alpha1.TiKVGroup {
		obj.Spec.Template.Spec.CacheTTLSeconds = ptr.To[int64](600)
		return obj
	})

	tikv := TiKVNewer(kvg, newRevision, features.NewFromFeatures(nil)).New()
	require.NotNil(t, tikv.Spec.CacheTTLSeconds)
	assert.Equal(t, int64(600), *tikv.Spec.CacheTTLSeconds)
}

func TestTiKVNewerCopiesTemplateMinReadyForLeaderSeconds(t *testing.T) {
	kvg := fake.FakeObj("aaa", func(obj *v1alpha1.TiKVGroup) *v1alpha1.TiKVGroup {
		obj.Spec.Template.Spec.MinReadyForLeaderSeconds = ptr.To[int64](60)
		return obj
	})

	tikv := TiKVNewer(kvg, newRevision, features.NewFromFeatures(nil)).New()
	require.NotNil(t, tikv.Spec.MinReadyForLeaderSeconds)
	assert.Equal(t, int64(60), *tikv.Spec.MinReadyForLeaderSeconds)
}

func fakeAvailableTiKV(name string, kvg *v1alpha1.TiKVGroup, rev string, changes ...fake.ChangeFunc[v1alpha1.TiKV, *v1alpha1.TiKV]) *v1alpha1.TiKV {
	base := func(obj *v1alpha1.TiKV) *v1alpha1.TiKV {
		tikv := TiKVNewer(kvg, rev, features.NewFromFeatures(nil)).New()
		tikv.Name = ""
		tikv.Status.Conditions = append(tikv.Status.Conditions, metav1.Condition{
			Type:               v1alpha1.CondReady,
			Status:             metav1.ConditionTrue,
			ObservedGeneration: tikv.Generation,
			LastTransitionTime: metav1.Unix(0, 0),
		}, metav1.Condition{
			Type:               v1alpha1.TiKVCondLeadersEvicted,
			Status:             metav1.ConditionFalse,
			ObservedGeneration: tikv.Generation,
			Reason:             v1alpha1.ReasonNotEvicted,
			LastTransitionTime: metav1.Unix(0, 0),
		})
		tikv.Status.ObservedGeneration = tikv.Generation
		tikv.Status.CurrentRevision = rev
		tikv.DeepCopyInto(obj)
		return obj
	}
	return fake.FakeObj(name, append([]fake.ChangeFunc[v1alpha1.TiKV, *v1alpha1.TiKV]{base}, changes...)...)
}

func TestWorkerGroupRevision(t *testing.T) {
	group := fake.FakeObj[v1alpha1.TiKVGroup]("kv")
	group.Spec.Cluster.Name = "cluster"
	group.Spec.Template.Spec.RemoteWorkers = &v1alpha1.TiKVRemoteWorkers{
		Worker:    v1alpha1.WorkerReference{Name: "z"},
		Compactor: &v1alpha1.CompactorReference{Name: "a"},
	}
	original := group.DeepCopy()
	worker := func(name string, replicas int32) *v1alpha1.TiKVWorkerGroup {
		wg := fake.FakeObj[v1alpha1.TiKVWorkerGroup](name)
		wg.Spec.Cluster.Name = "cluster"
		wg.Spec.Replicas = ptr.To(replicas)
		return wg
	}
	revision := func(enabled bool, wantWorker, wantCompactor bool, workers ...client.Object) string {
		t.Helper()
		c := client.NewFakeClient(workers...)
		s := &ReconcileContext{State: &state{kvg: group}}
		cluster := &v1alpha1.Cluster{}
		if enabled {
			cluster.Spec.FeatureGates = []metav1alpha1.FeatureGate{
				{Name: metav1alpha1.TiKVWorkerScaleToZero},
				{Name: metav1alpha1.IndependentKVEngineWorker},
				{Name: metav1alpha1.TiKVConfigHotReload},
			}
		} else {
			c.WithError("list", "tikvworkergroups", fmt.Errorf("unexpected worker group query"))
		}
		s.SetCluster(cluster)
		res, _ := task.RunTask(t.Context(), task.Block(
			task.If(CondNeedsWorkerGroups(s), TaskResolveWorkerGroups(s, c)),
			common.TaskRevision(s, c),
		))
		refs := s.Object().Spec.Template.Spec.RemoteWorkers
		require.Equal(t, wantWorker, ptr.Deref(refs.Worker.Enabled, true))
		require.Equal(t, wantCompactor, ptr.Deref(refs.Compactor.Enabled, true))
		require.Equal(t, group.Spec.Template.Spec.RemoteWorkers.Coprocessor == nil, refs.Coprocessor == nil)
		if refs.Coprocessor != nil {
			require.Equal(t, wantWorker, ptr.Deref(refs.Coprocessor.Enabled, true))
		}
		require.Equal(t, task.SComplete, res.Status(), res.Message())
		rev, _, _ := s.Revision()
		kv := TiKVNewer(s.Object(), rev, features.ForObject[scope.TiKVGroup](s.Cluster(), s.Object())).New()
		require.Equal(t, refs, kv.Spec.RemoteWorkers)
		var revisions appsv1.ControllerRevisionList
		require.NoError(t, c.List(t.Context(), &revisions))
		require.Len(t, revisions.Items, 1)
		var data v1alpha1.TiKVGroup
		require.NoError(t, json.Unmarshal(revisions.Items[0].Data.Raw, &data))
		require.Equal(t, refs, data.Spec.Template.Spec.RemoteWorkers)
		require.Equal(t, original.Spec.Template.Annotations, data.Spec.Template.Annotations)
		require.Equal(t, original, group)
		return rev
	}
	base := revision(true, true, true)
	assert.Equal(t, base, revision(true, true, true, worker("z", 1), worker("a", 2), worker("other", 0)))
	assert.Equal(t, base, revision(false, true, true, worker("z", 0)))
	single := revision(true, false, true, worker("z", 0))
	assert.NotEqual(t, base, single)
	both := revision(true, false, false, worker("z", 0), worker("a", 0))
	assert.NotEqual(t, single, both)
	assert.Equal(t, both, revision(true, false, false, worker("a", 0), worker("z", 0)))

	// A user-disabled reference stays disabled when its group scales back up.
	group.Spec.Template.Spec.RemoteWorkers.Worker.Enabled = ptr.To(false)
	original = group.DeepCopy()
	assert.Equal(t, single, revision(true, false, true, worker("z", 1)))

	// Each explicit reference to the same group must be turned off.
	group.Spec.Template.Spec.RemoteWorkers = &v1alpha1.TiKVRemoteWorkers{
		Worker:      v1alpha1.WorkerReference{Name: "z"},
		Coprocessor: &v1alpha1.CoprocessorReference{Name: "z", Enabled: ptr.To(true)},
		Compactor:   &v1alpha1.CompactorReference{Name: "z"},
	}
	original = group.DeepCopy()
	on := revision(true, true, true, worker("z", 1))
	assert.NotEqual(t, on, revision(true, false, false, worker("z", 0)))
	assert.Equal(t, on, revision(true, true, true, worker("z", 1)))
}

func TestWorkerGroupRevisionLookupFailure(t *testing.T) {
	group := fake.FakeObj[v1alpha1.TiKVGroup]("kv")
	group.Spec.Cluster.Name = "cluster"
	s := &ReconcileContext{State: &state{kvg: group}}
	group.Spec.Features = []metav1alpha1.Feature{
		metav1alpha1.FeatureModification, metav1alpha1.TiKVWorkerScaleToZero,
		metav1alpha1.IndependentKVEngineWorker, metav1alpha1.TiKVConfigHotReload,
	}
	c := client.NewFakeClient()
	c.WithError("list", "tikvworkergroups", fmt.Errorf("worker groups unavailable"))
	run := task.Block(
		task.If(CondNeedsWorkerGroups(s), TaskResolveWorkerGroups(s, c)),
		common.TaskRevision(s, c),
	)

	// A group without references does not need a worker lookup.
	res, _ := task.RunTask(t.Context(), run)
	require.Equal(t, task.SComplete, res.Status(), res.Message())
	group.Spec.Template.Spec.RemoteWorkers = &v1alpha1.TiKVRemoteWorkers{
		Worker: v1alpha1.WorkerReference{Name: "worker"},
	}
	res, _ = task.RunTask(t.Context(), run)
	require.Equal(t, task.SFail, res.Status(), res.Message())
	require.Contains(t, res.Message(), "worker groups unavailable")
	var revisions appsv1.ControllerRevisionList
	require.NoError(t, c.List(t.Context(), &revisions))
	require.Len(t, revisions.Items, 1)
}
