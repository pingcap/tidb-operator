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
	"fmt"

	metav1alpha1 "github.com/pingcap/tidb-operator/api/v2/meta/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/apicall"
	coreutil "github.com/pingcap/tidb-operator/v2/pkg/apiutil/core/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/client"
	tikvcfg "github.com/pingcap/tidb-operator/v2/pkg/configs/tikv"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
)

type ReconcileContext struct {
	State
	drainingWorkerGroups []string
}

// ResolveInstanceSpec snapshots the same worker routes for revision hashing and TiKVNewer.
func (s *ReconcileContext) ResolveInstanceSpec(ctx context.Context, c client.Client) (map[string]any, error) {
	s.drainingWorkerGroups = nil
	group := s.Object()
	refs := group.Spec.Template.Spec.RemoteWorkers
	if !s.FeatureGates().Enabled(metav1alpha1.TiKVWorkerScaleToZero) || refs == nil {
		return nil, nil
	}
	workers, err := apicall.ListGroups[scope.TiKVWorkerGroup](ctx, c, group.Namespace, group.Spec.Cluster.Name)
	if err != nil {
		return nil, fmt.Errorf("cannot list TiKV worker groups: %w", err)
	}
	routes := tikvcfg.ResolveWorkerGroups(refs, s.FeatureGates())
	// ListGroups returns groups in name order, keeping the revision deterministic.
	for _, wg := range workers {
		if routes.Has(wg.Name) && coreutil.Replicas[scope.TiKVWorkerGroup](wg) == 0 {
			s.drainingWorkerGroups = append(s.drainingWorkerGroups, wg.Name)
		}
	}
	if len(s.drainingWorkerGroups) == 0 {
		return nil, nil
	}
	return map[string]any{"drainingWorkerGroups": s.drainingWorkerGroups}, nil
}
