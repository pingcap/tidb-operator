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

package updater

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/client"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/fake"
)

func TestBuilder(t *testing.T) {
	addHook := AddHookFunc[*v1alpha1.PD](func(pd *v1alpha1.PD) *v1alpha1.PD { return pd })
	updateHook := UpdateHookFunc[*v1alpha1.PD](func(update, _ *v1alpha1.PD) *v1alpha1.PD { return update })
	delHook := DelHookFunc[*v1alpha1.PD](func(_ string) {})
	pd0 := fake.FakeObj[v1alpha1.PD]("pd-0")
	pd1 := fake.FakeObj[v1alpha1.PD]("pd-1")
	cli := client.NewFakeClient(pd0, pd1)

	cases := []struct {
		desc         string
		desired      int
		revision     string
		expectedWait bool
	}{
		{
			desc:         "update",
			desired:      2,
			revision:     "v1",
			expectedWait: true,
		},
		{
			desc:         "scale out",
			desired:      3,
			expectedWait: true,
		},
		{
			desc:         "scale in",
			desired:      1,
			expectedWait: true,
		},
	}

	for _, c := range cases {
		t.Run(c.desc, func(t *testing.T) {
			bld := New[scope.PD]().
				WithInstances(fake.FakeObj[v1alpha1.PD]("pd-0"), fake.FakeObj[v1alpha1.PD]("pd-1")).WithDesired(c.desired).
				WithMaxSurge(1).
				WithMaxUnavailable(1).
				WithRevision(c.revision).
				WithClient(cli).
				WithNewFactory(NewFunc[*v1alpha1.PD](func() *v1alpha1.PD { return &v1alpha1.PD{} })).
				WithAddHooks(addHook).
				WithUpdateHooks(updateHook).
				WithDelHooks(delHook).Build()
			wait, err := bld.Do(context.Background())
			require.NoError(t, err)
			assert.Equal(t, c.expectedWait, wait)
		})
	}
}

func TestBuilderScaleInPrefersNewer(t *testing.T) {
	cases := []struct {
		name   string
		older  *v1alpha1.PD
		custom bool
		want   string
	}{
		{name: "newer by default", older: fakePD("older", true, true), want: "newer"},
		{name: "manual priority wins", older: fakePDWithPriority("older", true, true, "0"), want: "older"},
		{name: "unready wins", older: fakePD("older", true, false), want: "older"},
		{name: "not running wins", older: fakePD("older", false, true), want: "older"},
		{name: "custom policy wins", older: fakePD("older", true, true), custom: true, want: "older"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.older.SetCreationTimestamp(metav1.NewTime(time.Unix(100, 0)))
			newer := fakePD("newer", true, true)
			newer.SetCreationTimestamp(metav1.NewTime(time.Unix(200, 0)))
			b := New[scope.PD]()
			if tc.custom {
				b.WithScaleInPreferPolicy(PreferPolicyFunc[*v1alpha1.PD](func([]*v1alpha1.PD) []*v1alpha1.PD {
					return []*v1alpha1.PD{tc.older}
				}))
			}
			act := b.Build().(*executor).act.(*actor[scope.PD, *v1alpha1.PD, *runtime.PD])
			instances := []*v1alpha1.PD{tc.older, newer}
			assert.Equal(t, tc.want, act.scaleInSelector.Choose(instances))
			assert.Equal(t, "older", act.updateSelector.Choose(instances))
		})
	}
}

func TestSplit(t *testing.T) {
	instance := func(revision string, changes ...func(*v1alpha1.TiKV)) *v1alpha1.TiKV {
		obj := &v1alpha1.TiKV{}
		obj.Labels = map[string]string{v1alpha1.LabelKeyInstanceRevisionHash: revision}
		for _, change := range changes {
			change(obj)
		}
		return obj
	}
	deleting := func(obj *v1alpha1.TiKV) {
		now := metav1.Now()
		obj.DeletionTimestamp = &now
	}
	deferred := func(obj *v1alpha1.TiKV) {
		obj.Annotations = map[string]string{v1alpha1.AnnoKeyDeferDelete: "true"}
	}
	offlining := func(obj *v1alpha1.TiKV) { obj.Spec.Offline = ptr.To(true) }
	offlined := func(obj *v1alpha1.TiKV) {
		obj.Status.Conditions = []metav1.Condition{{Type: v1alpha1.StoreOfflinedConditionType, Status: metav1.ConditionTrue}}
	}

	tests := []struct {
		name             string
		instances        []*v1alpha1.TiKV
		revision         string
		expectedUpdate   int
		expectedOutdated int
		expectedOffline  int
		expectedDeleted  int
	}{
		{
			name:      "empty input",
			instances: []*v1alpha1.TiKV{},
			revision:  "v1",
		},
		{
			name: "standard classification - update",
			instances: []*v1alpha1.TiKV{
				instance("v1"),
			},
			revision:       "v1",
			expectedUpdate: 1,
		},
		{
			name: "standard classification - outdated",
			instances: []*v1alpha1.TiKV{
				instance("v0"),
			},
			revision:         "v1",
			expectedOutdated: 1,
		},
		{
			name: "standard classification - defer delete",
			instances: []*v1alpha1.TiKV{
				instance("v1", deferred),
			},
			revision:        "v1",
			expectedDeleted: 1,
		},
		{
			name: "being deleted instance should be skipped",
			instances: []*v1alpha1.TiKV{
				instance("v1", deleting),
			},
			revision: "v1",
		},
		{
			name: "being offline",
			instances: []*v1alpha1.TiKV{
				instance("v1", offlining),
			},
			revision:        "v1",
			expectedOffline: 1,
		},
		{
			name: "offline completed",
			instances: []*v1alpha1.TiKV{
				instance("v1", offlined),
			},
			revision:        "v1",
			expectedDeleted: 1,
		},
		// more edge case tests
		{
			name: "empty revision matching",
			instances: []*v1alpha1.TiKV{
				instance(""),
			},
			revision:         "",
			expectedUpdate:   1,
			expectedOutdated: 0,
			expectedDeleted:  0,
		},
		{
			name: "instance with nil annotations",
			instances: []*v1alpha1.TiKV{
				instance("v0"),
			},
			revision:         "v1",
			expectedUpdate:   0,
			expectedOutdated: 1,
			expectedDeleted:  0,
		},
		{
			name: "defer delete annotation exists (value irrelevant)",
			instances: []*v1alpha1.TiKV{
				instance("v1", func(obj *v1alpha1.TiKV) {
					obj.Annotations = map[string]string{
						v1alpha1.AnnoKeyDeferDelete: "false",
					}
				}),
			},
			revision:         "v1",
			expectedUpdate:   0,
			expectedOutdated: 0,
			expectedDeleted:  1,
		},
		{
			name: "zero deletion timestamp",
			instances: []*v1alpha1.TiKV{
				instance("v1", func(obj *v1alpha1.TiKV) { obj.DeletionTimestamp = &metav1.Time{} }),
			},
			revision:         "v1",
			expectedUpdate:   1,
			expectedOutdated: 0,
			expectedDeleted:  0,
		},
		{
			name: "multiple conditions",
			instances: []*v1alpha1.TiKV{
				instance("v1", func(obj *v1alpha1.TiKV) {
					obj.Status.Conditions = []metav1.Condition{
						{
							Type:   "SomeOtherCondition",
							Status: metav1.ConditionTrue,
						},
						{
							Type:   v1alpha1.StoreOfflinedConditionType,
							Status: metav1.ConditionTrue,
						},
						{
							Type:   "AnotherCondition",
							Status: metav1.ConditionFalse,
						},
					}
				}),
			},
			revision:         "v1",
			expectedUpdate:   0,
			expectedOutdated: 0,
			expectedDeleted:  1,
		},
		{
			name: "offline condition exists but not true",
			instances: []*v1alpha1.TiKV{
				instance("v1", func(obj *v1alpha1.TiKV) {
					obj.Status.Conditions = []metav1.Condition{
						{
							Type:   v1alpha1.StoreOfflinedConditionType,
							Status: metav1.ConditionFalse, // not True
						},
					}
				}),
			},
			revision:         "v1",
			expectedUpdate:   1,
			expectedOutdated: 0,
			expectedDeleted:  0,
		},
		// mixed scenario tests
		{
			name: "mixed instances",
			instances: []*v1alpha1.TiKV{
				// Update instance
				instance("v1"),
				// Outdated instance
				instance("v0"),
				// Defer delete instance
				instance("v1", deferred),
				// Being deleted instance (should be skipped)
				instance("v1", deleting),
			},
			revision:         "v1",
			expectedUpdate:   1,
			expectedOutdated: 1,
			expectedDeleted:  1,
		},
		// Additional edge cases
		{
			name: "offline condition with empty reason",
			instances: []*v1alpha1.TiKV{
				instance("v1", func(obj *v1alpha1.TiKV) {
					obj.Status.Conditions = []metav1.Condition{
						{
							Type:   v1alpha1.StoreOfflinedConditionType,
							Status: metav1.ConditionFalse, // not True, so should not be deleted
							Reason: "",                    // empty reason
						},
					}
				}),
			},
			revision:         "v1",
			expectedUpdate:   1,
			expectedOutdated: 0,
			expectedDeleted:  0,
		},
		{
			name: "offline condition with different status values",
			instances: []*v1alpha1.TiKV{
				instance("v1", func(obj *v1alpha1.TiKV) {
					obj.Status.Conditions = []metav1.Condition{
						{
							Type:   v1alpha1.StoreOfflinedConditionType,
							Status: metav1.ConditionFalse,
							Reason: "SomeOtherReason",
						},
					}
				}),
			},
			revision:         "v1",
			expectedUpdate:   1,
			expectedOutdated: 0,
			expectedDeleted:  0,
		},
		{
			name: "revision with special characters",
			instances: []*v1alpha1.TiKV{
				instance("v1-beta.1+sha.abc123"),
			},
			revision:         "v1-beta.1+sha.abc123",
			expectedUpdate:   1,
			expectedOutdated: 0,
			expectedDeleted:  0,
		},
		{
			name: "very long revision string",
			instances: []*v1alpha1.TiKV{
				instance("v1-" + strings.Repeat("a", 200)),
			},
			revision:         "v1-" + strings.Repeat("a", 200),
			expectedUpdate:   1,
			expectedOutdated: 0,
			expectedDeleted:  0,
		},
		{
			name: "multiple annotations including defer delete",
			instances: []*v1alpha1.TiKV{
				instance("v1", func(obj *v1alpha1.TiKV) {
					obj.Annotations = map[string]string{
						"some-other-annotation":     "value",
						v1alpha1.AnnoKeyDeferDelete: "", // empty value still triggers deletion
						"another-annotation":        "value2",
					}
				}),
			},
			revision:         "v1",
			expectedUpdate:   0,
			expectedOutdated: 0,
			expectedDeleted:  1,
		},
		// Priority order tests - multiple conditions
		{
			name: "defer delete annotation takes priority over IsOffline()",
			instances: []*v1alpha1.TiKV{
				instance("v1", deferred, offlining),
			},
			revision:        "v1",
			expectedDeleted: 1,
		},
		{
			name: "StoreOfflined condition takes priority over IsOffline()",
			instances: []*v1alpha1.TiKV{
				instance("v1", offlined, offlining),
			},
			revision:        "v1",
			expectedDeleted: 1,
		},
		{
			name: "both defer delete and StoreOfflined condition present",
			instances: []*v1alpha1.TiKV{
				instance("v1", deferred, offlined),
			},
			revision:        "v1",
			expectedDeleted: 1,
		},
		{
			name: "IsOffline() true with version mismatch - should be beingOffline, not outdated",
			instances: []*v1alpha1.TiKV{
				instance("v0", offlining),
			},
			revision:        "v1",
			expectedOffline: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			update, outdated, beingOffline, deleted := split[scope.TiKV](tt.instances, tt.revision)

			assert.Len(t, update, tt.expectedUpdate, "update count mismatch")
			assert.Len(t, outdated, tt.expectedOutdated, "outdated count mismatch")
			assert.Len(t, beingOffline, tt.expectedOffline, "beingOffline count mismatch")
			assert.Len(t, deleted, tt.expectedDeleted, "deleted count mismatch")
		})
	}
}

func TestBuilderScalesInExcessCapacity(t *testing.T) {
	small, large := fakePD("small-0", true, true), fakePD("large-0", true, true)
	meta.SetStatusCondition(&large.Status.Conditions, metav1.Condition{
		Type: v1alpha1.CondVolumeCapacityExceedsRequest, Status: metav1.ConditionTrue,
		Reason: v1alpha1.ReasonCapacityExceedsRequest, ObservedGeneration: large.Generation,
	})
	cli := client.NewFakeClient(small, large)
	executor := New[scope.PD]().WithInstances(small, large).
		WithRevision("test").WithDesired(1).WithMaxUnavailable(1).WithClient(cli).Build()
	_, err := executor.Do(context.Background())
	require.NoError(t, err)
	require.True(t, errors.IsNotFound(cli.Get(context.Background(), client.ObjectKeyFromObject(large), &v1alpha1.PD{})))
	require.NoError(t, cli.Get(context.Background(), client.ObjectKeyFromObject(small), &v1alpha1.PD{}))
}

func TestBuilderPodDeletionCost(t *testing.T) {
	cases := []struct {
		name                   string
		firstCost, secondCost  string
		priority               bool
		wantScaleIn, wantOther string
	}{
		{name: "cost beats creation time", firstCost: "-1", secondCost: "0", wantScaleIn: "first", wantOther: "first"},
		{name: "all selectors use cost", firstCost: "10", secondCost: "0", wantScaleIn: "second", wantOther: "second"},
		{name: "equal costs use existing fallback", firstCost: "1", secondCost: "1", wantScaleIn: "second", wantOther: "first"},
		{name: "instance priority wins", firstCost: "10", secondCost: "-1", priority: true, wantScaleIn: "first", wantOther: "first"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			first, second := fakePD("first", true, true), fakePD("second", true, true)
			first.CreationTimestamp = metav1.NewTime(time.Unix(100, 0))
			second.CreationTimestamp = metav1.NewTime(time.Unix(200, 0))
			if tc.priority {
				first.Annotations = map[string]string{v1alpha1.AnnoKeyPriority: "0"}
			}
			cli := client.NewFakeClient(podWithDeletionCost(first, tc.firstCost), podWithDeletionCost(second, tc.secondCost))
			act := New[scope.PD]().WithClient(cli).Build().(*executor).act.(*actor[scope.PD, *v1alpha1.PD, *runtime.PD])
			instances := []*v1alpha1.PD{first, second}
			assert.Equal(t, tc.wantScaleIn, act.scaleInSelector.Choose(instances))
			assert.Equal(t, tc.wantOther, act.updateSelector.Choose(instances))
			assert.Equal(t, tc.wantOther, act.cancelOfflineSelector.Choose(instances))
		})
	}
}

func TestBuilderAllowParallelInPlaceUpdate(t *testing.T) {
	cases := []struct {
		desc            string
		allowParallel   bool
		noInPlaceUpdate bool
		expected        bool
	}{
		{desc: "disabled by default"},
		{desc: "enabled", allowParallel: true, expected: true},
		{desc: "explicitly disabled", allowParallel: false},
		{
			desc:            "no-in-place update overrides parallel",
			allowParallel:   true,
			noInPlaceUpdate: true,
		},
	}

	for _, c := range cases {
		t.Run(c.desc, func(t *testing.T) {
			ex := New[scope.PD]().
				WithAllowParallelInPlaceUpdate(c.allowParallel).
				WithNoInPaceUpdate(c.noInPlaceUpdate).
				Build()
			assert.Equal(t, c.expected, ex.(*executor).allowParallelInPlaceUpdate)
		})
	}
}
