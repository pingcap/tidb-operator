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

func TestTidbClusterControlConflict(t *testing.T) {
	for _, path := range []string{"reconcile", "restore"} {
		for _, scenario := range []string{"same UID with stale condition", "same UID without condition", "replacement UID"} {
			t.Run(path+"/"+scenario, func(t *testing.T) {
				tc := newTidbCluster()
				tc.UID = "original"
				tc.ResourceVersion = "1"
				tc.Status.Conditions = []v1alpha1.TidbClusterCondition{{Type: v1alpha1.TidbClusterReady, Status: corev1.ConditionFalse}}
				if scenario != "same UID without condition" {
					tc.Status.Conditions = append(tc.Status.Conditions, v1alpha1.TidbClusterCondition{
						Type: v1alpha1.TidbClusterInitialized, Status: corev1.ConditionTrue,
						Reason: tidbcluster.ClusterWasReady, LastTransitionTime: metav1.Unix(200, 0), LastUpdateTime: metav1.Unix(210, 0),
					})
				}
				original := tc.DeepCopy()
				latest := tc.DeepCopy()
				latest.ResourceVersion = "2"
				if scenario == "replacement UID" {
					latest.UID = "replacement"
				}
				persisted := v1alpha1.TidbClusterCondition{
					Type: v1alpha1.TidbClusterInitialized, Status: corev1.ConditionTrue,
					Reason: tidbcluster.ClusterWasReady, Message: "persisted",
					LastTransitionTime: metav1.Unix(100, 0), LastUpdateTime: metav1.Unix(110, 0),
				}
				latest.Status.Conditions = []v1alpha1.TidbClusterCondition{
					{Type: v1alpha1.TidbClusterReady, Status: corev1.ConditionTrue}, persisted,
				}

				indexer := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{cache.NamespaceIndex: cache.MetaNamespaceIndexFunc})
				require.NoError(t, indexer.Add(latest))
				client := &fake.Clientset{}
				control := NewRealTidbClusterControl(client, listers.NewTidbClusterLister(indexer), record.NewFakeRecorder(10))
				var writes []*v1alpha1.TidbCluster
				client.PrependReactor("update", "tidbclusters", func(action core.Action) (bool, runtime.Object, error) {
					payload := action.(core.UpdateAction).GetObject().(*v1alpha1.TidbCluster)
					writes = append(writes, payload.DeepCopy())
					if len(writes) == 1 {
						return true, nil, apierrors.NewConflict(action.GetResource().GroupResource(), tc.Name, errors.New("conflict"))
					}
					return true, payload, nil
				})

				var err error
				if path == "reconcile" {
					_, err = control.UpdateTidbCluster(tc, &tc.Status, &original.Status)
				} else {
					_, err = control.Update(tc)
				}
				require.Equal(t, original, tc)
				require.NotEmpty(t, writes)
				require.Equal(t, original, writes[0])
				if scenario == "replacement UID" {
					require.ErrorContains(t, err, "UID changed")
					require.False(t, apierrors.IsConflict(err))
					require.Len(t, writes, 1)
					return
				}
				require.NoError(t, err)
				require.Len(t, writes, 2)
				require.Equal(t, latest.ResourceVersion, writes[1].ResourceVersion)
				require.Equal(t, original.UID, writes[1].UID)
				require.Equal(t, &persisted, tidbcluster.GetTidbClusterInitializedCondition(writes[1].Status))
				require.Len(t, writes[1].Status.Conditions, 2)
				if path == "restore" {
					require.Equal(t, latest.Status, writes[1].Status)
				} else {
					require.Equal(t, corev1.ConditionFalse, tidbcluster.GetTidbClusterReadyCondition(writes[1].Status).Status)
				}
			})
		}
	}
}
