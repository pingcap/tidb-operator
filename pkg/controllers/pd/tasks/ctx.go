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

	"github.com/Masterminds/semver/v3"
	"k8s.io/apimachinery/pkg/api/errors"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	metav1alpha1 "github.com/pingcap/tidb-operator/api/v2/meta/v1alpha1"
	coreutil "github.com/pingcap/tidb-operator/v2/pkg/apiutil/core/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/compatibility"
	"github.com/pingcap/tidb-operator/v2/pkg/features"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
	"github.com/pingcap/tidb-operator/v2/pkg/timanager"
	pdm "github.com/pingcap/tidb-operator/v2/pkg/timanager/pd"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/task/v3"
)

type ReconcileContext struct {
	// TODO: replace all fields in ReconcileContext by State
	State

	PDClient pdm.PDClient
	// This is single truth whether pd is initialized
	Initialized bool

	ClusterID string
	MemberID  string
	IsLeader  bool
}

func TaskContextInfoFromPD(state *ReconcileContext, cm pdm.PDClientManager) task.Task {
	return task.NameTaskFunc("ContextInfoFromPD", func(ctx context.Context) task.Result {
		ck := state.Cluster()
		pc, ok := cm.Get(timanager.PrimaryKey(ck.Namespace, ck.Name))
		if !ok {
			return task.Wait().With("pd client has not been registered yet")
		}

		state.PDClient = pc

		// PD status only needs the member cache here. Store and TSO member
		// caches can still be unavailable during topology or mode transitions.
		if !pc.MembersSynced() {
			return task.Complete().With("context without member info is completed, cache of pd info is not synced")
		}

		state.Initialized = true

		pd := state.Object()
		m, err := pc.Members().Get(pd.Name)
		if err != nil {
			if errors.IsNotFound(err) {
				return task.Complete().With("context without member info is completed, pd is not initialized")
			}
			return task.Fail().With("cannot get member: %v", err)
		}

		state.ClusterID = m.ClusterID
		state.MemberID = m.ID
		state.IsLeader = m.IsLeader

		ready := true // default to true for backward compatibility

		// Only call GetMemberReady if the feature gate is enabled and version supports it
		if features.ForObject[scope.PD](state.Cluster(), state.Object()).IsEnabled(metav1alpha1.UsePDReadyAPI) {
			version := semver.MustParse(pd.Spec.Version)
			if compatibility.Check(version, compatibility.PDReadyAPI) {
				if err := coreutil.ValidateInstanceName(pd.Name); err != nil {
					if !pd.DeletionTimestamp.IsZero() {
						return task.Complete().With("skip ready check for deleting instance with invalid name")
					}
					return task.Fail().With("invalid instance: %v", err)
				}
				var err error
				ready, err = state.PDClient.Underlay().GetMemberReady(ctx, getPDURL(ck, pd), pd.Spec.Version)
				if err != nil || !ready {
					return task.Retry(task.DefaultRequeueAfter).With("failed to get member ready (err: %v) or pd is not ready", err)
				}
			}
		}

		// set available and trust health info only when member info is valid
		if !m.Invalid && m.Health && ready {
			state.SetHealthy()
			return task.Complete().With("pd is ready")
		}

		return task.Wait().With("pd is unready, invalid: %v, health: %v, ready: %v", m.Invalid, m.Health, ready)
	})
}

func CondPDClientIsNotRegisterred(state *ReconcileContext) task.Condition {
	return task.CondFunc(func() bool {
		// TODO: do not use MembersSynced twice, it may return different results
		return state.PDClient == nil || !state.PDClient.MembersSynced()
	})
}

func getPDURL(cluster *v1alpha1.Cluster, pd *v1alpha1.PD) string {
	return coreutil.InstanceAdvertiseURL[scope.PD](cluster, pd, coreutil.PDClientPort(pd))
}
