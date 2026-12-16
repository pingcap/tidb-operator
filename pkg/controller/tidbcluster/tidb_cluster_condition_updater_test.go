// Copyright 2020 PingCAP, Inc.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// See the License for the specific language governing permissions and
// limitations under the License.

package tidbcluster

import (
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/pingcap/tidb-operator/pkg/apis/pingcap/v1alpha1"
	utiltidbcluster "github.com/pingcap/tidb-operator/pkg/util/tidbcluster"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestTidbClusterConditionUpdater_Ready(t *testing.T) {
	tests := []struct {
		name        string
		tc          *v1alpha1.TidbCluster
		wantStatus  v1.ConditionStatus
		wantReason  string
		wantMessage string
	}{
		{
			name: "statfulset(s) not up to date",
			tc: &v1alpha1.TidbCluster{
				Spec: v1alpha1.TidbClusterSpec{
					PD:   &v1alpha1.PDSpec{},
					TiKV: &v1alpha1.TiKVSpec{},
					TiDB: &v1alpha1.TiDBSpec{},
				},
				Status: v1alpha1.TidbClusterStatus{
					PD: v1alpha1.PDStatus{
						StatefulSet: &appsv1.StatefulSetStatus{
							CurrentRevision: "1",
							UpdateRevision:  "2",
						},
					},
					TiDB: v1alpha1.TiDBStatus{
						StatefulSet: &appsv1.StatefulSetStatus{
							CurrentRevision: "1",
							UpdateRevision:  "2",
						},
					},
					TiKV: v1alpha1.TiKVStatus{
						StatefulSet: &appsv1.StatefulSetStatus{
							CurrentRevision: "1",
							UpdateRevision:  "2",
						},
					},
				},
			},
			wantStatus:  v1.ConditionFalse,
			wantReason:  utiltidbcluster.StatfulSetNotUpToDate,
			wantMessage: "Statefulset(s) are in progress",
		},
		{
			name: "pd(s) not healthy",
			tc: &v1alpha1.TidbCluster{
				Spec: v1alpha1.TidbClusterSpec{
					PD: &v1alpha1.PDSpec{
						Replicas: 1,
					},
					TiKV: &v1alpha1.TiKVSpec{},
					TiDB: &v1alpha1.TiDBSpec{},
				},
				Status: v1alpha1.TidbClusterStatus{
					PD: v1alpha1.PDStatus{
						Members: map[string]v1alpha1.PDMember{
							"pd-1": {
								Health: false,
							},
						},
						StatefulSet: &appsv1.StatefulSetStatus{
							CurrentRevision: "2",
							UpdateRevision:  "2",
						},
					},
					TiDB: v1alpha1.TiDBStatus{
						StatefulSet: &appsv1.StatefulSetStatus{
							CurrentRevision: "2",
							UpdateRevision:  "2",
						},
					},
					TiKV: v1alpha1.TiKVStatus{
						StatefulSet: &appsv1.StatefulSetStatus{
							CurrentRevision: "2",
							UpdateRevision:  "2",
						},
					},
				},
			},
			wantStatus:  v1.ConditionFalse,
			wantReason:  utiltidbcluster.PDUnhealthy,
			wantMessage: "PD(s) are not healthy",
		},
		{
			name: "tikv(s) not healthy",
			tc: &v1alpha1.TidbCluster{
				Spec: v1alpha1.TidbClusterSpec{
					PD: &v1alpha1.PDSpec{
						Replicas: 1,
					},
					TiKV: &v1alpha1.TiKVSpec{
						Replicas: 1,
					},
					TiDB: &v1alpha1.TiDBSpec{},
				},
				Status: v1alpha1.TidbClusterStatus{
					PD: v1alpha1.PDStatus{
						Members: map[string]v1alpha1.PDMember{
							"pd-0": {
								Health: true,
							},
						},
						StatefulSet: &appsv1.StatefulSetStatus{
							CurrentRevision: "2",
							UpdateRevision:  "2",
						},
					},
					TiDB: v1alpha1.TiDBStatus{
						StatefulSet: &appsv1.StatefulSetStatus{
							CurrentRevision: "2",
							UpdateRevision:  "2",
						},
					},
					TiKV: v1alpha1.TiKVStatus{
						Stores: map[string]v1alpha1.TiKVStore{
							"tikv-0": {
								State: "Down",
							},
						},
						StatefulSet: &appsv1.StatefulSetStatus{
							CurrentRevision: "2",
							UpdateRevision:  "2",
						},
					},
				},
			},
			wantStatus:  v1.ConditionFalse,
			wantReason:  utiltidbcluster.TiKVStoreNotUp,
			wantMessage: "TiKV store(s) are not up",
		},
		{
			name: "tidb(s) not healthy",
			tc: &v1alpha1.TidbCluster{
				Spec: v1alpha1.TidbClusterSpec{
					PD: &v1alpha1.PDSpec{
						Replicas: 1,
					},
					TiKV: &v1alpha1.TiKVSpec{
						Replicas: 1,
					},
					TiDB: &v1alpha1.TiDBSpec{
						Replicas: 1,
					},
				},
				Status: v1alpha1.TidbClusterStatus{
					PD: v1alpha1.PDStatus{
						Members: map[string]v1alpha1.PDMember{
							"pd-0": {
								Health: true,
							},
						},
						StatefulSet: &appsv1.StatefulSetStatus{
							CurrentRevision: "2",
							UpdateRevision:  "2",
						},
					},
					TiDB: v1alpha1.TiDBStatus{
						Members: map[string]v1alpha1.TiDBMember{
							"tidb-0": {
								Health: false,
							},
						},
						StatefulSet: &appsv1.StatefulSetStatus{
							CurrentRevision: "2",
							UpdateRevision:  "2",
						},
					},
					TiKV: v1alpha1.TiKVStatus{
						Stores: map[string]v1alpha1.TiKVStore{
							"tikv-0": {
								State: "Up",
							},
						},
						StatefulSet: &appsv1.StatefulSetStatus{
							CurrentRevision: "2",
							UpdateRevision:  "2",
						},
					},
				},
			},
			wantStatus:  v1.ConditionFalse,
			wantReason:  utiltidbcluster.TiDBUnhealthy,
			wantMessage: "TiDB(s) are not healthy",
		},
		{
			name: "tiproxy(s) not healthy",
			tc: &v1alpha1.TidbCluster{
				Spec: v1alpha1.TidbClusterSpec{
					PD: &v1alpha1.PDSpec{
						Replicas: 1,
					},
					TiKV: &v1alpha1.TiKVSpec{
						Replicas: 1,
					},
					TiDB: &v1alpha1.TiDBSpec{
						Replicas: 1,
					},
					TiProxy: &v1alpha1.TiProxySpec{
						Replicas: 1,
					},
				},
				Status: v1alpha1.TidbClusterStatus{
					PD: v1alpha1.PDStatus{
						Members: map[string]v1alpha1.PDMember{
							"pd-0": {
								Health: true,
							},
						},
						StatefulSet: &appsv1.StatefulSetStatus{
							CurrentRevision: "2",
							UpdateRevision:  "2",
						},
					},
					TiDB: v1alpha1.TiDBStatus{
						Members: map[string]v1alpha1.TiDBMember{
							"tidb-0": {
								Health: true,
							},
						},
						StatefulSet: &appsv1.StatefulSetStatus{
							CurrentRevision: "2",
							UpdateRevision:  "2",
						},
					},
					TiProxy: v1alpha1.TiProxyStatus{
						Members: map[string]v1alpha1.TiProxyMember{
							"tiproxy-0": {
								Health: false,
							},
						},
						StatefulSet: &appsv1.StatefulSetStatus{
							CurrentRevision: "2",
							UpdateRevision:  "2",
						},
					},
					TiKV: v1alpha1.TiKVStatus{
						Stores: map[string]v1alpha1.TiKVStore{
							"tikv-0": {
								State: "Up",
							},
						},
						StatefulSet: &appsv1.StatefulSetStatus{
							CurrentRevision: "2",
							UpdateRevision:  "2",
						},
					},
				},
			},
			wantStatus:  v1.ConditionFalse,
			wantReason:  utiltidbcluster.TiProxyUnhealthy,
			wantMessage: "TiProxy(s) are not healthy",
		},
		{
			name: "tiflash(s) not healthy",
			tc: &v1alpha1.TidbCluster{
				Spec: v1alpha1.TidbClusterSpec{
					PD: &v1alpha1.PDSpec{
						Replicas: 1,
					},
					TiKV: &v1alpha1.TiKVSpec{
						Replicas: 1,
					},
					TiDB: &v1alpha1.TiDBSpec{
						Replicas: 1,
					},
					TiFlash: &v1alpha1.TiFlashSpec{
						Replicas: 1,
					},
				},
				Status: v1alpha1.TidbClusterStatus{
					PD: v1alpha1.PDStatus{
						Members: map[string]v1alpha1.PDMember{
							"pd-0": {
								Health: true,
							},
						},
						StatefulSet: &appsv1.StatefulSetStatus{
							CurrentRevision: "2",
							UpdateRevision:  "2",
						},
					},
					TiDB: v1alpha1.TiDBStatus{
						Members: map[string]v1alpha1.TiDBMember{
							"tidb-0": {
								Health: true,
							},
						},
						StatefulSet: &appsv1.StatefulSetStatus{
							CurrentRevision: "2",
							UpdateRevision:  "2",
						},
					},
					TiKV: v1alpha1.TiKVStatus{
						Stores: map[string]v1alpha1.TiKVStore{
							"tikv-0": {
								State: "Up",
							},
						},
						StatefulSet: &appsv1.StatefulSetStatus{
							CurrentRevision: "2",
							UpdateRevision:  "2",
						},
					},
					TiFlash: v1alpha1.TiFlashStatus{
						Stores: map[string]v1alpha1.TiKVStore{
							"flash-0": {
								State: "Down",
							},
						},
						StatefulSet: &appsv1.StatefulSetStatus{
							CurrentRevision: "2",
							UpdateRevision:  "2",
						},
					},
				},
			},
			wantStatus:  v1.ConditionFalse,
			wantReason:  utiltidbcluster.TiFlashStoreNotUp,
			wantMessage: "TiFlash store(s) are not up",
		},
		{
			name: "ticdc(s) not ready",
			tc: &v1alpha1.TidbCluster{
				Spec: v1alpha1.TidbClusterSpec{
					PD: &v1alpha1.PDSpec{
						Replicas: 1,
					},
					TiKV: &v1alpha1.TiKVSpec{
						Replicas: 1,
					},
					TiDB: &v1alpha1.TiDBSpec{
						Replicas: 1,
					},
					TiCDC: &v1alpha1.TiCDCSpec{
						Replicas: 1,
					},
				},
				Status: v1alpha1.TidbClusterStatus{
					PD: v1alpha1.PDStatus{
						Members: map[string]v1alpha1.PDMember{
							"pd-0": {
								Health: true,
							},
						},
						StatefulSet: &appsv1.StatefulSetStatus{
							CurrentRevision: "2",
							UpdateRevision:  "2",
						},
					},
					TiDB: v1alpha1.TiDBStatus{
						Members: map[string]v1alpha1.TiDBMember{
							"tidb-0": {
								Health: true,
							},
						},
						StatefulSet: &appsv1.StatefulSetStatus{
							CurrentRevision: "2",
							UpdateRevision:  "2",
						},
					},
					TiKV: v1alpha1.TiKVStatus{
						Stores: map[string]v1alpha1.TiKVStore{
							"tikv-0": {
								State: "Up",
							},
						},
						StatefulSet: &appsv1.StatefulSetStatus{
							CurrentRevision: "2",
							UpdateRevision:  "2",
						},
					},
					TiCDC: v1alpha1.TiCDCStatus{
						Captures: map[string]v1alpha1.TiCDCCapture{
							"cdc-0": {
								Ready: false,
							},
						},
						StatefulSet: &appsv1.StatefulSetStatus{
							CurrentRevision: "2",
							UpdateRevision:  "2",
						},
					},
				},
			},
			wantStatus:  v1.ConditionFalse,
			wantReason:  utiltidbcluster.TiCDCCaptureNotReady,
			wantMessage: "TiCDC capture(s) are not up",
		},
		{
			name: "all ready",
			tc: &v1alpha1.TidbCluster{
				Spec: v1alpha1.TidbClusterSpec{
					PD: &v1alpha1.PDSpec{
						Replicas: 1,
					},
					TiKV: &v1alpha1.TiKVSpec{
						Replicas: 1,
					},
					TiDB: &v1alpha1.TiDBSpec{
						Replicas: 1,
					},
					TiFlash: &v1alpha1.TiFlashSpec{
						Replicas: 1,
					},
				},
				Status: v1alpha1.TidbClusterStatus{
					PD: v1alpha1.PDStatus{
						Members: map[string]v1alpha1.PDMember{
							"pd-0": {
								Health: true,
							},
						},
						StatefulSet: &appsv1.StatefulSetStatus{
							CurrentRevision: "2",
							UpdateRevision:  "2",
						},
					},
					TiDB: v1alpha1.TiDBStatus{
						Members: map[string]v1alpha1.TiDBMember{
							"tidb-0": {
								Health: true,
							},
						},
						StatefulSet: &appsv1.StatefulSetStatus{
							CurrentRevision: "2",
							UpdateRevision:  "2",
						},
					},
					TiKV: v1alpha1.TiKVStatus{
						Stores: map[string]v1alpha1.TiKVStore{
							"tikv-0": {
								State: "Up",
							},
						},
						StatefulSet: &appsv1.StatefulSetStatus{
							CurrentRevision: "2",
							UpdateRevision:  "2",
						},
					},
					TiFlash: v1alpha1.TiFlashStatus{
						Stores: map[string]v1alpha1.TiKVStore{
							"flash-0": {
								State: "Up",
							},
						},
						StatefulSet: &appsv1.StatefulSetStatus{
							CurrentRevision: "2",
							UpdateRevision:  "2",
						},
					},
				},
			},
			wantStatus:  v1.ConditionTrue,
			wantReason:  utiltidbcluster.Ready,
			wantMessage: "TiDB cluster is fully up and running",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			conditionUpdater := &tidbClusterConditionUpdater{}
			conditionUpdater.Update(tt.tc)
			cond := utiltidbcluster.GetTidbClusterCondition(tt.tc.Status, v1alpha1.TidbClusterReady)
			if diff := cmp.Diff(tt.wantStatus, cond.Status); diff != "" {
				t.Errorf("unexpected status (-want, +got): %s", diff)
			}
			if diff := cmp.Diff(tt.wantReason, cond.Reason); diff != "" {
				t.Errorf("unexpected reason (-want, +got): %s", diff)
			}
			if diff := cmp.Diff(tt.wantMessage, cond.Message); diff != "" {
				t.Errorf("unexpected message (-want, +got): %s", diff)
			}
			initialized := utiltidbcluster.GetTidbClusterInitializedCondition(tt.tc.Status)
			if tt.wantStatus == v1.ConditionTrue {
				require.NotNil(t, initialized)
				require.Equal(t, v1.ConditionTrue, initialized.Status)
				require.Equal(t, utiltidbcluster.ClusterWasReady, initialized.Reason)
				require.Empty(t, initialized.Message)
			} else {
				require.Nil(t, initialized)
			}
		})
	}
}

func TestTidbClusterConditionUpdater_Initialized(t *testing.T) {
	for _, scenario := range []string{"upgrade while rolling", "preserve initialized", "repair False", "repair Unknown"} {
		t.Run(scenario, func(t *testing.T) {
			sts := &appsv1.StatefulSetStatus{
				Replicas: 1, ReadyReplicas: 1, CurrentReplicas: 1, UpdatedReplicas: 1,
				CurrentRevision: "stable", UpdateRevision: "stable",
			}
			tc := &v1alpha1.TidbCluster{
				ObjectMeta: metav1.ObjectMeta{UID: "test-uid"},
				Spec: v1alpha1.TidbClusterSpec{
					PD:   &v1alpha1.PDSpec{Replicas: 1},
					TiKV: &v1alpha1.TiKVSpec{Replicas: 1},
				},
				Status: v1alpha1.TidbClusterStatus{
					PD: v1alpha1.PDStatus{
						StatefulSet: sts.DeepCopy(),
						Members:     map[string]v1alpha1.PDMember{"pd-0": {Name: "pd-0", Health: true}},
					},
					TiKV: v1alpha1.TiKVStatus{
						StatefulSet: sts.DeepCopy(),
						Stores:      map[string]v1alpha1.TiKVStore{"1": {ID: "1", State: v1alpha1.TiKVStateUp}},
					},
				},
			}
			updater := &tidbClusterConditionUpdater{}
			wantReady := v1.ConditionTrue
			var original *v1alpha1.TidbClusterCondition
			switch scenario {
			case "upgrade while rolling":
				// Persist just Ready, as an older Operator would.
				updater.updateReadyCondition(tc)
				require.Equal(t, v1.ConditionTrue, utiltidbcluster.GetTidbClusterReadyCondition(tc.Status).Status)
				require.Nil(t, utiltidbcluster.GetTidbClusterInitializedCondition(tc.Status))
				tc.Status.TiKV.StatefulSet.UpdateRevision = "rolling"
				tc.Status.TiKV.StatefulSet.UpdatedReplicas = 0
				wantReady = v1.ConditionFalse
			case "preserve initialized":
				require.NoError(t, updater.Update(tc))
				original = utiltidbcluster.GetTidbClusterInitializedCondition(tc.Status)
				require.NotNil(t, original)
				original.LastTransitionTime = metav1.Unix(100, 0)
				original.LastUpdateTime = metav1.Unix(110, 0)
				tc.Status.Conditions[1] = *original
				// An already unready cluster remains unready on the following reconcile.
				tc.Status.PD.Members = nil
				tc.Status.PD.StatefulSet.ReadyReplicas = 0
				updater.updateReadyCondition(tc)
				wantReady = v1.ConditionFalse
			case "repair False", "repair Unknown":
				status := v1.ConditionFalse
				if scenario == "repair Unknown" {
					status = v1.ConditionUnknown
				}
				utiltidbcluster.SetTidbClusterCondition(&tc.Status, v1alpha1.TidbClusterCondition{
					Type:               v1alpha1.TidbClusterInitialized,
					Status:             status,
					LastTransitionTime: metav1.Unix(100, 0),
					LastUpdateTime:     metav1.Unix(110, 0),
				})
			}

			require.NoError(t, updater.Update(tc))
			require.Equal(t, wantReady, utiltidbcluster.GetTidbClusterReadyCondition(tc.Status).Status)
			initialized := utiltidbcluster.GetTidbClusterInitializedCondition(tc.Status)
			require.NotNil(t, initialized)
			require.Equal(t, v1.ConditionTrue, initialized.Status)
			require.Equal(t, utiltidbcluster.ClusterWasReady, initialized.Reason)
			require.False(t, initialized.LastTransitionTime.IsZero())
			require.False(t, initialized.LastUpdateTime.IsZero())
			if original != nil {
				require.Equal(t, original, initialized)
			}
		})
	}
}
