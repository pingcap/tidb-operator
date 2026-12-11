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
	"github.com/pingcap/tidb-operator/pkg/apis/pingcap/v1alpha1"
	utiltidbcluster "github.com/pingcap/tidb-operator/pkg/util/tidbcluster"
	appsv1 "k8s.io/api/apps/v1"
	v1 "k8s.io/api/core/v1"
)

// TidbClusterConditionUpdater interface that translates cluster state into
// into tidb cluster status conditions.
type TidbClusterConditionUpdater interface {
	Update(*v1alpha1.TidbCluster) error
}

type tidbClusterConditionUpdater struct {
}

var _ TidbClusterConditionUpdater = &tidbClusterConditionUpdater{}

// NewTidbClusterConditionUpdater creates an updater for the cluster's status conditions.
func NewTidbClusterConditionUpdater() TidbClusterConditionUpdater {
	return &tidbClusterConditionUpdater{}
}

func (u *tidbClusterConditionUpdater) Update(tc *v1alpha1.TidbCluster) error {
	prevReady := isReady(tc.Status)
	u.updateReadyCondition(tc)
	u.updateInitializedCondition(tc, prevReady)
	// in the future, we may return error when we need to Kubernetes API, etc.
	return nil
}

func isReady(status v1alpha1.TidbClusterStatus) bool {
	cond := utiltidbcluster.GetTidbClusterReadyCondition(status)
	return cond != nil && cond.Status == v1.ConditionTrue
}

func (u *tidbClusterConditionUpdater) updateInitializedCondition(tc *v1alpha1.TidbCluster, prevReady bool) {
	if cond := utiltidbcluster.GetTidbClusterInitializedCondition(tc.Status); cond != nil && cond.Status == v1.ConditionTrue {
		return
	}
	if prevReady || isReady(tc.Status) {
		cond := utiltidbcluster.NewTidbClusterCondition(v1alpha1.TidbClusterInitialized, v1.ConditionTrue,
			utiltidbcluster.ClusterWasReady, "TiDB cluster has been ready at least once")
		utiltidbcluster.SetTidbClusterCondition(&tc.Status, *cond)
	}
}

func allStatefulSetsAreUpToDate(tc *v1alpha1.TidbCluster) bool {
	isUpToDate := func(status *appsv1.StatefulSetStatus, requireExist bool) bool {
		if status == nil {
			return !requireExist
		}
		return status.CurrentRevision == status.UpdateRevision
	}
	return (isUpToDate(tc.Status.PD.StatefulSet, false)) &&
		(isUpToDate(tc.Status.TiKV.StatefulSet, false)) &&
		(isUpToDate(tc.Status.TiDB.StatefulSet, false)) &&
		isUpToDate(tc.Status.TiFlash.StatefulSet, false) &&
		isUpToDate(tc.Status.TiCIMeta.StatefulSet, false) &&
		isUpToDate(tc.Status.TiCIWorker.StatefulSet, false)
}

func (u *tidbClusterConditionUpdater) updateReadyCondition(tc *v1alpha1.TidbCluster) {
	status := v1.ConditionFalse
	reason := ""
	message := ""

	switch {
	case !allStatefulSetsAreUpToDate(tc):
		reason = utiltidbcluster.StatfulSetNotUpToDate
		message = "Statefulset(s) are in progress"
	case tc.Spec.PD != nil && !tc.PDAllMembersReady():
		reason = utiltidbcluster.PDUnhealthy
		message = "PD(s) are not healthy"
	case tc.Spec.TiKV != nil && !tc.TiKVAllStoresReady():
		reason = utiltidbcluster.TiKVStoreNotUp
		message = "TiKV store(s) are not up"
	case tc.Spec.TiDB != nil && !tc.TiDBAllMembersReady():
		reason = utiltidbcluster.TiDBUnhealthy
		message = "TiDB(s) are not healthy"
	case tc.Spec.TiFlash != nil && !tc.TiFlashAllStoresReady():
		reason = utiltidbcluster.TiFlashStoreNotUp
		message = "TiFlash store(s) are not up"
	case tc.Spec.TiCDC != nil && !tc.TiCDCAllCapturesReady():
		reason = utiltidbcluster.TiCDCCaptureNotReady
		message = "TiCDC capture(s) are not up"
	case tc.Spec.TiCI != nil && tc.Spec.TiCI.Meta != nil &&
		(tc.Status.TiCIMeta.StatefulSet == nil || tc.Status.TiCIMeta.StatefulSet.ReadyReplicas != tc.Spec.TiCI.Meta.Replicas):
		reason = utiltidbcluster.TiCIMetaUnhealthy
		message = "TiCI meta is not ready"
	case tc.Spec.TiCI != nil && tc.Spec.TiCI.Worker != nil &&
		(tc.Status.TiCIWorker.StatefulSet == nil || tc.Status.TiCIWorker.StatefulSet.ReadyReplicas != tc.Spec.TiCI.Worker.Replicas):
		reason = utiltidbcluster.TiCIWorkerUnhealthy
		message = "TiCI worker is not ready"
	case tc.Spec.TiProxy != nil && !tc.TiProxyAllMembersReady():
		reason = utiltidbcluster.TiProxyUnhealthy
		message = "TiProxy(s) are not healthy"
	default:
		status = v1.ConditionTrue
		reason = utiltidbcluster.Ready
		message = "TiDB cluster is fully up and running"
	}
	cond := utiltidbcluster.NewTidbClusterCondition(v1alpha1.TidbClusterReady, status, reason, message)
	utiltidbcluster.SetTidbClusterCondition(&tc.Status, *cond)
}
