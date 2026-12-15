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
	"fmt"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/rand"
	"k8s.io/utils/ptr"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	coreutil "github.com/pingcap/tidb-operator/v2/pkg/apiutil/core/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/client"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
)

// Add this mock implementation in your test file
type mockPreferPolicy struct {
	items []*v1alpha1.TiKV
}

func (m *mockPreferPolicy) Prefer(items []*v1alpha1.TiKV) []*v1alpha1.TiKV {
	if len(items) > 0 {
		return items[:1]
	}
	return nil
}

func newMockPreferPolicy(items []*v1alpha1.TiKV) PreferPolicy[*v1alpha1.TiKV] {
	return &mockPreferPolicy{items: items}
}

// assertTiKVState verifies the expected TiKV count and offline status
func assertTiKVState(t *testing.T, cli client.Client, expectedTotal, expectedOffline int) {
	var tikvs v1alpha1.TiKVList
	require.NoError(t, cli.List(context.TODO(), &tikvs), "failed to list TiKVs")
	assert.Len(t, tikvs.Items, expectedTotal, "expected %d TiKVs", expectedTotal)

	offlineCount := 0
	for i := range tikvs.Items {
		tikv := &tikvs.Items[i]
		if coreutil.IsOffline[scope.TiKV](tikv) {
			offlineCount++
		}
	}
	assert.Equal(t, expectedOffline, offlineCount, "expected %d TiKVs to be offline", expectedOffline)
}

// buildObjects converts TiKV instances to client.Object slice
func buildObjects(tikvs ...*v1alpha1.TiKV) []client.Object {
	objs := make([]client.Object, 0, len(tikvs))
	for _, tikv := range tikvs {
		if tikv != nil {
			objs = append(objs, tikv)
		}
	}
	return objs
}

type patch func(tikv *v1alpha1.TiKV)

// nolint: unparam
func buildTestTiKV(nameIndex string, gen int64, ready bool, apply ...patch) *v1alpha1.TiKV {
	rev := strconv.FormatInt(gen, 10)
	tikv := &v1alpha1.TiKV{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "tikv-" + nameIndex,
			Generation: gen,
			Labels:     map[string]string{v1alpha1.LabelKeyInstanceRevisionHash: rev},
		},
		Status: v1alpha1.TiKVStatus{
			CommonStatus: v1alpha1.CommonStatus{
				Conditions:         make([]metav1.Condition, 0),
				CurrentRevision:    rev,
				ObservedGeneration: gen,
			},
		},
	}
	condStatus := metav1.ConditionTrue
	if !ready {
		condStatus = metav1.ConditionFalse
	}
	meta.SetStatusCondition(&tikv.Status.Conditions, metav1.Condition{
		Type:               v1alpha1.CondReady,
		Status:             condStatus,
		ObservedGeneration: gen,
	})

	for _, p := range apply {
		p(tikv)
	}
	return tikv
}

func offline() func(tikv *v1alpha1.TiKV) {
	return func(tikv *v1alpha1.TiKV) {
		tikv.Spec.Offline = ptr.To(true)
	}
}

func testTiKVNewer() NewFactory[*v1alpha1.TiKV] {
	return NewFunc[*v1alpha1.TiKV](func() *v1alpha1.TiKV {
		tikv := &v1alpha1.TiKV{
			ObjectMeta: metav1.ObjectMeta{
				Name: fmt.Sprintf("tikv-%d", rand.IntnRange(10, 99)),
			},
		}
		return tikv
	})
}

func TestExecutorForCancelableScaleIn(t *testing.T) {
	tests := []struct {
		name                  string
		setupStates           func() (update, outdated, beingOffline, deleted []*v1alpha1.TiKV, objs []client.Object)
		scaleInPreferPolicies []PreferPolicy[*v1alpha1.TiKV]

		desired             int
		unavailableUpdate   int
		unavailableOutdated int

		expectedActions []action
		expectedWait    bool
		expectedError   bool
		expectedTotal   int
		expectedOffline int
	}{
		// Normal scale in scenarios
		{
			name: "when scale in tikv from 3 to 1, set two of them offline first",
			setupStates: func() (update, outdated, beingOffline, deleted []*v1alpha1.TiKV, objs []client.Object) {
				update = []*v1alpha1.TiKV{
					buildTestTiKV("1", 1, true),
					buildTestTiKV("2", 1, true),
					buildTestTiKV("3", 1, true),
				}
				objs = buildObjects(update...)
				return
			},
			desired: 1,
			expectedActions: []action{
				actionScaleInUpdate,
				actionScaleInUpdate,
			},
			expectedTotal:   3,
			expectedOffline: 2,
			expectedWait:    false,
		},
		{
			name: "when scale in tikv from 3 to 1, wait for offline complete",
			setupStates: func() (update, outdated, beingOffline, deleted []*v1alpha1.TiKV, objs []client.Object) {
				t1 := buildTestTiKV("1", 1, false, offline())
				t2 := buildTestTiKV("2", 1, false, offline())
				t3 := buildTestTiKV("3", 1, true)
				update = []*v1alpha1.TiKV{t3}
				beingOffline = []*v1alpha1.TiKV{t1, t2}
				deleted = []*v1alpha1.TiKV{}
				objs = buildObjects(t1, t2, t3)
				return
			},
			desired:         1,
			expectedActions: []action{},
			expectedTotal:   3,
			expectedOffline: 2,
		},
		{
			name: "one completes offline, the other is still being offline",
			setupStates: func() (update, outdated, beingOffline, deleted []*v1alpha1.TiKV, objs []client.Object) {
				// Being offline
				t1 := buildTestTiKV("1", 1, false, offline())
				// Complete offline
				t2 := buildTestTiKV("2", 1, false, offline())
				t3 := buildTestTiKV("3", 1, true)
				update = []*v1alpha1.TiKV{t3}
				beingOffline = []*v1alpha1.TiKV{t1}
				deleted = []*v1alpha1.TiKV{t2}
				objs = buildObjects(t1, t2, t3)
				return
			},
			desired:         1,
			expectedActions: []action{actionCleanup},
			expectedTotal:   2,
			expectedOffline: 1,
		},
		{
			name: "both complete offline, one is deleted",
			setupStates: func() (update, outdated, beingOffline, deleted []*v1alpha1.TiKV, objs []client.Object) {
				t1 := buildTestTiKV("1", 1, false, offline())
				t3 := buildTestTiKV("3", 1, true)
				update = []*v1alpha1.TiKV{t3}
				deleted = []*v1alpha1.TiKV{t1}
				objs = buildObjects(t1, t3)
				return
			},
			desired:         1,
			expectedActions: []action{actionCleanup},
			expectedTotal:   1,
			expectedOffline: 0,
			expectedWait:    false,
		},
		{
			name: "both complete offline and deleted",
			setupStates: func() (update, outdated, beingOffline, deleted []*v1alpha1.TiKV, objs []client.Object) {
				t3 := buildTestTiKV("3", 1, true)
				update = []*v1alpha1.TiKV{t3}
				objs = buildObjects(t3)
				return
			},
			desired:         1,
			expectedActions: []action{},
			expectedTotal:   1,
			expectedOffline: 0,
			expectedWait:    false,
		},
		{
			name: "scale in when all instances unavailable",
			setupStates: func() (update, outdated, beingOffline, deleted []*v1alpha1.TiKV, objs []client.Object) {
				u1 := buildTestTiKV("u1", 2, false) // Unavailable updated instance
				u2 := buildTestTiKV("u2", 2, false)
				u3 := buildTestTiKV("u3", 2, false)
				update = []*v1alpha1.TiKV{u1, u2, u3}
				objs = buildObjects(u1, u2, u3)
				return
			},
			desired:           2,
			unavailableUpdate: 3,
			expectedActions:   []action{actionScaleInUpdate},
			expectedOffline:   1,
			expectedTotal:     3,
			expectedWait:      true,
		},
		// Scale in and update scenarios
		{
			name: "scale in and rolling update tikv at same time (0)",
			setupStates: func() (update, outdated, beingOffline, deleted []*v1alpha1.TiKV, objs []client.Object) {
				outdated = []*v1alpha1.TiKV{
					buildTestTiKV("1", 1, true),
					buildTestTiKV("2", 1, true),
					buildTestTiKV("3", 1, true),
				}
				objs = buildObjects(outdated...)
				return
			},
			desired: 1,
			expectedActions: []action{
				actionDeferDelete,
				actionDeferDelete,
				actionUpdate,
			},
			expectedTotal:   3,
			expectedOffline: 0,
			expectedWait:    true,
		},
		// Cancel scale in scenarios
		{
			name: "scale in from 3 to 1, cancel it by increasing desired to 3",
			setupStates: func() (update, outdated, beingOffline, deleted []*v1alpha1.TiKV, objs []client.Object) {
				t1 := buildTestTiKV("1", 1, false, offline())
				t2 := buildTestTiKV("2", 1, false, offline())
				t3 := buildTestTiKV("3", 1, true)
				update = []*v1alpha1.TiKV{t3}
				beingOffline = []*v1alpha1.TiKV{t1, t2}
				objs = buildObjects(t1, t2, t3)
				return
			},
			desired: 3,
			expectedActions: []action{
				actionCancelOffline,
				actionCancelOffline,
			},
			expectedTotal:   3,
			expectedOffline: 0,
			expectedWait:    true,
		},
		{
			name: "cancel scale in from 3 to 1, one is canceled successfully, the other is offline completed",
			setupStates: func() (update, outdated, beingOffline, deleted []*v1alpha1.TiKV, objs []client.Object) {
				t1 := buildTestTiKV("1", 1, false)
				t2 := buildTestTiKV("2", 1, false, offline())
				t3 := buildTestTiKV("3", 1, true)
				update = []*v1alpha1.TiKV{t1, t3}
				deleted = []*v1alpha1.TiKV{t2}
				objs = buildObjects(t1, t2, t3)
				return
			},
			desired:           3,
			unavailableUpdate: 1,
			expectedActions: []action{
				actionScaleOut,
			},
			expectedTotal:   4,
			expectedOffline: 1,
			expectedWait:    true,
		},
		{
			name: "scale in from 3 to 1, cancel partially it by increasing desired to 2",
			setupStates: func() (update, outdated, beingOffline, deleted []*v1alpha1.TiKV, objs []client.Object) {
				t1 := buildTestTiKV("1", 1, false, offline())
				t2 := buildTestTiKV("2", 1, false, offline())
				t3 := buildTestTiKV("3", 1, true)
				update = []*v1alpha1.TiKV{t3}
				beingOffline = []*v1alpha1.TiKV{t1, t2}
				objs = buildObjects(t1, t2, t3)
				return
			},
			desired: 2,
			expectedActions: []action{
				actionCancelOffline,
			},
			expectedTotal:   3,
			expectedOffline: 1,
			expectedWait:    true,
		},
		{
			name: "scale in from 3 to 1, cancel partially it by increasing desired to 2 (2)",
			setupStates: func() (update, outdated, beingOffline, deleted []*v1alpha1.TiKV, objs []client.Object) {
				t1 := buildTestTiKV("1", 1, false)
				t2 := buildTestTiKV("2", 1, false, offline())
				t3 := buildTestTiKV("3", 1, true)
				update = []*v1alpha1.TiKV{t1, t3}
				deleted = []*v1alpha1.TiKV{t2}
				objs = buildObjects(t1, t2, t3)
				return
			},
			desired: 2,
			expectedActions: []action{
				actionCleanup,
			},
			expectedTotal:   2,
			expectedOffline: 0,
			expectedWait:    false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			update, outdated, beingOffline, deleted, objs := tt.setupStates()
			fakeCli := client.NewFakeClient(objs...)
			act := &actor[scope.TiKV, *v1alpha1.TiKV, *runtime.TiKV]{
				f:                     testTiKVNewer(),
				c:                     fakeCli,
				update:                NewState[scope.TiKV](update),
				outdated:              NewState[scope.TiKV](outdated),
				beingOffline:          NewState[scope.TiKV](beingOffline),
				deleted:               NewState[scope.TiKV](deleted),
				scaleInSelector:       NewSelector[scope.TiKV](newMockPreferPolicy(update)),
				updateSelector:        NewSelector[scope.TiKV](newMockPreferPolicy(outdated)),
				cancelOfflineSelector: NewSelector[scope.TiKV](PreferPriority[scope.TiKV]()),
				updateHooks:           []UpdateHook[*v1alpha1.TiKV]{KeepName[scope.TiKV]()},
				actions:               make([]action, 0),
			}
			e := NewExecutor(act, len(update), len(outdated), tt.desired,
				tt.unavailableUpdate, tt.unavailableOutdated, 0, 1)

			wait, err := e.Do(context.TODO())
			if tt.expectedError {
				require.Error(t, err, "expected error but got none")
			} else {
				require.NoError(t, err, "unexpected error: %w", err)
				assert.Equal(t, tt.expectedWait, wait, "wait result mismatch")
			}
			assert.Equal(t, tt.expectedActions, act.RecordedActions(), "actions mismatch")

			assertTiKVState(t, fakeCli, tt.expectedTotal, tt.expectedOffline)
		})
	}
}
