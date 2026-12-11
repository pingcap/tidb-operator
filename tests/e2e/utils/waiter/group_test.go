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

package waiter

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
)

func TestAssertInstanceCondition(t *testing.T) {
	kv := &v1alpha1.TiKV{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "kvg-0",
			Namespace:  "default",
			Generation: 2,
		},
		Status: v1alpha1.TiKVStatus{
			CommonStatus: v1alpha1.CommonStatus{
				ObservedGeneration: 2,
				Conditions: []metav1.Condition{
					{
						Type:               v1alpha1.TiKVCondConfigReloaded,
						Status:             metav1.ConditionFalse,
						ObservedGeneration: 2,
						Reason:             v1alpha1.ReasonConfigRestartRequired,
						Message:            "fields=[server.grpc-concurrency]",
					},
					{
						Type:               v1alpha1.CondSynced,
						Status:             metav1.ConditionFalse,
						ObservedGeneration: 2,
					},
				},
			},
		},
	}

	require.NoError(t, AssertInstanceCondition[scope.TiKV](
		v1alpha1.TiKVCondConfigReloaded,
		metav1.ConditionFalse,
		WithConditionReasons(v1alpha1.ReasonConfigRestartRequired),
		WithConditionMessageContains("server.grpc-concurrency"),
	)(kv))

	err := AssertInstanceCondition[scope.TiKV](
		v1alpha1.TiKVCondConfigReloaded,
		metav1.ConditionFalse,
		WithConditionReasons(v1alpha1.ReasonConfigInvalid),
	)(kv)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unexpected reason")

	err = AssertInstanceCondition[scope.TiKV](
		v1alpha1.TiKVCondConfigReloaded,
		metav1.ConditionFalse,
		WithConditionMessageContains("missing-field"),
	)(kv)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "does not contain")
}

func TestAssertInstanceConditionAbsent(t *testing.T) {
	kv := &v1alpha1.TiKV{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "kvg-0",
			Namespace:  "default",
			Generation: 3,
		},
		Status: v1alpha1.TiKVStatus{
			CommonStatus: v1alpha1.CommonStatus{
				ObservedGeneration: 3,
			},
		},
	}
	require.NoError(t, AssertInstanceConditionAbsent[scope.TiKV](v1alpha1.TiKVCondConfigReloaded)(kv))

	kvStale := kv.DeepCopy()
	kvStale.Status.ObservedGeneration = 2
	require.ErrorContains(t, AssertInstanceConditionAbsent[scope.TiKV](v1alpha1.TiKVCondConfigReloaded)(kvStale), "observedGeneration")

	kvPresent := kv.DeepCopy()
	kvPresent.Status.Conditions = []metav1.Condition{{Type: v1alpha1.TiKVCondConfigReloaded, Status: metav1.ConditionTrue}}
	require.ErrorContains(t, AssertInstanceConditionAbsent[scope.TiKV](v1alpha1.TiKVCondConfigReloaded)(kvPresent), "still has condition")
}

func TestAssertAnyInstance(t *testing.T) {
	ready := &v1alpha1.TiKV{
		ObjectMeta: metav1.ObjectMeta{Name: "kvg-0", Namespace: "default", Generation: 2},
		Status: v1alpha1.TiKVStatus{
			CommonStatus: v1alpha1.CommonStatus{
				ObservedGeneration: 2,
				Conditions: []metav1.Condition{
					{Type: v1alpha1.TiKVCondConfigReloaded, Status: metav1.ConditionTrue, ObservedGeneration: 2, Reason: v1alpha1.ReasonConfigReloaded},
					{Type: v1alpha1.CondSynced, Status: metav1.ConditionTrue, ObservedGeneration: 2},
				},
			},
		},
	}
	blocked := &v1alpha1.TiKV{
		ObjectMeta: metav1.ObjectMeta{Name: "kvg-1", Namespace: "default", Generation: 2},
		Status: v1alpha1.TiKVStatus{
			CommonStatus: v1alpha1.CommonStatus{
				ObservedGeneration: 2,
				Conditions: []metav1.Condition{
					{Type: v1alpha1.TiKVCondConfigReloaded, Status: metav1.ConditionFalse, ObservedGeneration: 2, Reason: v1alpha1.ReasonConfigInvalid},
					{Type: v1alpha1.CondSynced, Status: metav1.ConditionFalse, ObservedGeneration: 2},
				},
			},
		},
	}

	check := AssertAnyInstance(
		AssertInstanceCondition[scope.TiKV](
			v1alpha1.TiKVCondConfigReloaded, metav1.ConditionFalse,
			WithConditionReasons(v1alpha1.ReasonConfigInvalid),
		),
		AssertInstanceCondition[scope.TiKV](v1alpha1.CondSynced, metav1.ConditionFalse),
	)

	require.NoError(t, check([]*v1alpha1.TiKV{ready, blocked}))
	require.Error(t, check([]*v1alpha1.TiKV{ready}))
	require.ErrorContains(t, check(nil), "no instances found")
}
