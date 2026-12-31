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
	meta "github.com/pingcap/tidb-operator/api/v2/meta/v1alpha1"
	coreutil "github.com/pingcap/tidb-operator/v2/pkg/apiutil/core/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/client"
	"github.com/pingcap/tidb-operator/v2/pkg/controllers/common"
	"github.com/pingcap/tidb-operator/v2/pkg/features"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/task/v3"
)

func TaskContextTiKVs(state State, c client.Client) task.Task {
	return task.If(task.CondFunc(func() bool {
		return features.ForObject[scope.TiKVWorkerGroup](state.Cluster(), state.Object()).IsEnabled(meta.TiKVWorkerScaleToZero) &&
			coreutil.Replicas[scope.TiKVWorkerGroup](state.Object()) == 0 && len(state.InstanceSlice()) > 0
	}), common.TaskContextClusterInstanceSlice[scope.TiKV](state.TiKV(), c))
}
