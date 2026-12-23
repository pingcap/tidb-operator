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

package tikv

import (
	"errors"
	"testing"

	"github.com/pingcap/kvproto/pkg/metapb"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	metav1alpha1 "github.com/pingcap/tidb-operator/api/v2/meta/v1alpha1"
	coreutil "github.com/pingcap/tidb-operator/v2/pkg/apiutil/core/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/client"
	pdapi "github.com/pingcap/tidb-operator/v2/pkg/pdapi/v1"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
	pdm "github.com/pingcap/tidb-operator/v2/pkg/timanager/pd"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/tracker"
)

func TestRemovalRequiresLiveConfirmation(t *testing.T) {
	for _, scenario := range []string{"serving", "removing", "canceled", "unavailable", "unknown ID", "missing", "removed", "never registered"} {
		t.Run(scenario, func(t *testing.T) {
			cluster := &v1alpha1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "test", Namespace: "default"}}
			cluster.Status.PD = "http://pd:2379"
			kv := &v1alpha1.TiKV{ObjectMeta: metav1.ObjectMeta{Name: "kv-abc", Namespace: cluster.Namespace, Finalizers: []string{metav1alpha1.Finalizer}}}
			kv.Spec.Cluster.Name = cluster.Name
			kv.Spec.Offline = ptr.To(scenario != "canceled")
			kv.Status.ID = "7"
			kv.Status.State = v1alpha1.StoreStateRemoved
			kv.Status.Conditions = []metav1.Condition{*coreutil.Offlined()}
			address := coreutil.InstanceAdvertiseAddress[scope.TiKV](cluster, kv, coreutil.TiKVClientPort(kv))
			store := &metapb.Store{Id: 7, Address: address, NodeState: metapb.NodeState_Removed, State: metapb.StoreState_Tombstone}
			stores := &pdapi.StoresInfo{Count: 1, Stores: []*pdapi.StoreInfo{{Store: &pdapi.MetaStore{Store: store}, Status: &pdapi.StoreStatus{}}}}
			var pdErr error
			switch scenario {
			case "serving", "canceled":
				store.NodeState, store.State = metapb.NodeState_Serving, metapb.StoreState_Up
			case "removing":
				store.NodeState, store.State = metapb.NodeState_Removing, metapb.StoreState_Offline
			case "unavailable":
				pdErr = errors.New("PD unavailable")
			case "unknown ID":
				store.Id = 8
			case "missing":
				stores = &pdapi.StoresInfo{}
			case "never registered":
				kv.Status.ID, kv.Status.State = "", ""
				stores = &pdapi.StoresInfo{}
			}
			pvc := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "data", Namespace: kv.Namespace, Labels: map[string]string{
				v1alpha1.LabelKeyManagedBy: v1alpha1.LabelValManagedByOperator, v1alpha1.LabelKeyInstance: kv.Name,
				v1alpha1.LabelKeyCluster: cluster.Name, v1alpha1.LabelKeyComponent: v1alpha1.LabelValComponentTiKV,
			}}}
			c := client.NewFakeClient(cluster, kv, pvc)
			mocks := gomock.NewController(t)
			pd := pdapi.NewMockPDClient(mocks)
			pc := pdm.NewMockPDClient(mocks)
			manager := pdm.NewMockPDClientManager[*v1alpha1.Cluster, pdm.PDClient](mocks)
			manager.EXPECT().Get(gomock.Any()).Return(pc, true).AnyTimes()
			pc.EXPECT().HasSynced().Return(true).AnyTimes()
			pc.EXPECT().Underlay().Return(pd).AnyTimes()
			pd.EXPECT().GetStores(gomock.Any()).Return(stores, pdErr)
			pd.EXPECT().GetEvictLeaderScheduler(gomock.Any(), "7").Return("", nil).AnyTimes()
			pd.EXPECT().EndEvictLeader(gomock.Any(), "7").Return(nil).AnyTimes()
			r := &Reconciler{Client: c, PDClientManager: manager, Tracker: tracker.New().Tracker("tikv")}
			req := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(kv)}
			ctx := t.Context()
			_, err := r.Reconcile(ctx, req)
			if scenario == "unavailable" || scenario == "unknown ID" || scenario == "missing" {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			got := &v1alpha1.TiKV{}
			getErr := c.Get(ctx, req.NamespacedName, got)
			key := client.ObjectKeyFromObject(pvc)
			require.NoError(t, c.Get(ctx, key, &corev1.PersistentVolumeClaim{}))
			if scenario != "removed" && scenario != "never registered" {
				require.NoError(t, getErr)
				require.True(t, got.DeletionTimestamp.IsZero())
				if err == nil {
					require.False(t, meta.IsStatusConditionTrue(got.Status.Conditions, v1alpha1.StoreOfflinedConditionType))
				}
				return
			}
			// The fake client removes finalized objects immediately. Simulate the
			// API server retaining the deleting instance for finalizer processing.
			require.True(t, apierrors.IsNotFound(getErr))
			kv.DeletionTimestamp = ptr.To(metav1.Now())
			require.NoError(t, c.Create(ctx, kv))
			pd.EXPECT().GetStores(gomock.Any()).Return(nil, errors.New("PD unavailable"))
			_, err = r.Reconcile(ctx, req)
			require.Error(t, err)
			require.NoError(t, c.Get(ctx, key, &corev1.PersistentVolumeClaim{}))
			pd.EXPECT().GetStores(gomock.Any()).Return(stores, nil).Times(2)

			for range 2 {
				_, err = r.Reconcile(ctx, req)
				require.NoError(t, err)
			}
			require.True(t, apierrors.IsNotFound(c.Get(ctx, key, &corev1.PersistentVolumeClaim{})))
			require.NoError(t, c.Get(ctx, req.NamespacedName, got))
			require.Empty(t, got.Finalizers)
		})
	}
}
