// Copyright 2018 PingCAP, Inc.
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

package controller

import (
	"errors"
	"testing"

	. "github.com/onsi/gomega"
	"github.com/pingcap/tidb-operator/pkg/apis/pingcap/v1alpha1"
	"github.com/pingcap/tidb-operator/pkg/client/clientset/versioned/fake"
	listers "github.com/pingcap/tidb-operator/pkg/client/listers/pingcap/v1alpha1"
	"github.com/pingcap/tidb-operator/pkg/util/tidbcluster"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	core "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/tools/record"
)

func TestTidbClusterControlUpdateTidbCluster(t *testing.T) {
	g := NewGomegaWithT(t)
	recorder := record.NewFakeRecorder(10)
	tc := newTidbCluster()
	tc.Spec.PD.Replicas = int32(5)
	fakeClient := &fake.Clientset{}
	control := NewRealTidbClusterControl(fakeClient, nil, recorder)
	fakeClient.AddReactor("update", "tidbclusters", func(action core.Action) (bool, runtime.Object, error) {
		update := action.(core.UpdateAction)
		return true, update.GetObject(), nil
	})
	updateTC, err := control.UpdateTidbCluster(tc, &v1alpha1.TidbClusterStatus{}, &v1alpha1.TidbClusterStatus{})
	g.Expect(err).To(Succeed())
	g.Expect(updateTC.Spec.PD.Replicas).To(Equal(int32(5)))

	updateTC1, err := control.Update(tc)
	g.Expect(err).To(Succeed())
	g.Expect(updateTC1.Spec.PD.Replicas).To(Equal(int32(5)))
}

func TestTidbClusterControlUpdateConflict(t *testing.T) {
	for _, path := range []string{"UpdateTidbCluster", "Update"} {
		t.Run(path, func(t *testing.T) {
			for _, scenario := range []string{"condition missing", "condition already true", "UID changed"} {
				t.Run(scenario, func(t *testing.T) {
					tc := newTidbCluster()
					tc.UID = "original-uid"
					tc.ResourceVersion = "1"
					tc.Status.Conditions = []v1alpha1.TidbClusterCondition{
						{Type: v1alpha1.TidbClusterReady, Status: corev1.ConditionFalse},
					}
					initialized := v1alpha1.TidbClusterCondition{
						Type:               v1alpha1.TidbClusterInitialized,
						Status:             corev1.ConditionTrue,
						Reason:             tidbcluster.ClusterWasReady,
						Message:            "persisted condition",
						LastTransitionTime: metav1.Unix(100, 0),
						LastUpdateTime:     metav1.Unix(110, 0),
					}
					latest := tc.DeepCopy()
					latest.ResourceVersion = "2"
					latest.Spec.PD.Replicas = 3
					latest.Status.Conditions[0].Reason = tidbcluster.StatfulSetNotUpToDate
					latest.Status.Conditions = append(latest.Status.Conditions, initialized)
					switch scenario {
					case "condition already true", "UID changed":
						local := initialized
						local.Reason = "LocalReason"
						local.LastTransitionTime = metav1.Unix(150, 0)
						local.LastUpdateTime = metav1.Unix(160, 0)
						tc.Status.Conditions = append(tc.Status.Conditions, local)
					}
					if scenario == "UID changed" {
						latest.UID = "replacement-uid"
						latest.Status.Conditions = nil
					}
					before := tc.DeepCopy()
					latestBefore := latest.DeepCopy()

					indexer := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{cache.NamespaceIndex: cache.MetaNamespaceIndexFunc})
					require.NoError(t, indexer.Add(tc.DeepCopy()))
					client := &fake.Clientset{}
					control := NewRealTidbClusterControl(client, listers.NewTidbClusterLister(indexer), record.NewFakeRecorder(10))
					var requests []*v1alpha1.TidbCluster
					client.PrependReactor("update", "tidbclusters", func(action core.Action) (bool, runtime.Object, error) {
						payload := action.(core.UpdateAction).GetObject().(*v1alpha1.TidbCluster)
						requests = append(requests, payload.DeepCopy())
						if len(requests) == 1 {
							require.NoError(t, indexer.Update(latest))
							return true, nil, apierrors.NewConflict(action.GetResource().GroupResource(), tc.Name, errors.New("stale resource version"))
						}
						return true, payload, nil
					})

					var err error
					if path == "UpdateTidbCluster" {
						_, err = control.UpdateTidbCluster(tc, &tc.Status, &before.Status)
					} else {
						_, err = control.Update(tc)
					}
					require.Equal(t, before, tc)
					require.Equal(t, latestBefore, latest)
					require.Equal(t, before, requests[0])
					if scenario == "UID changed" {
						require.ErrorContains(t, err, "UID changed")
						require.False(t, apierrors.IsConflict(err))
						require.Len(t, requests, 1)
						return
					}
					require.NoError(t, err)
					require.Len(t, requests, 2)
					retried := requests[1]
					require.Equal(t, latest.ResourceVersion, retried.ResourceVersion)
					require.Equal(t, tc.UID, retried.UID)
					require.Equal(t, &initialized, tidbcluster.GetTidbClusterInitializedCondition(retried.Status))
					require.Len(t, retried.Status.Conditions, 2)
					if path == "UpdateTidbCluster" {
						require.Equal(t, tc.Status.Conditions[0], retried.Status.Conditions[0])
						require.Equal(t, latest.Spec, retried.Spec)
					} else {
						require.Equal(t, latest.Status, retried.Status)
						require.Equal(t, tc.Spec, retried.Spec)
					}
				})
			}
		})
	}
}
