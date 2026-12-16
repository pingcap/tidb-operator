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
	"fmt"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/updater"
)

func InternalServiceName(groupName string) string {
	return fmt.Sprintf("%s-pd", groupName)
}

func NotLeaderPolicy() updater.PreferPolicy[*v1alpha1.PD] {
	return updater.PreferPolicyFunc[*v1alpha1.PD](func(pds []*v1alpha1.PD) []*v1alpha1.PD {
		var notLeader []*v1alpha1.PD
		for _, pd := range pds {
			if !pd.Status.IsLeader {
				notLeader = append(notLeader, pd)
			}
		}
		return notLeader
	})
}
