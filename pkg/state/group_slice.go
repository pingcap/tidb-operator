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

package state

import "github.com/pingcap/tidb-operator/v2/pkg/client"

// WithGroupSlice stores one component's groups for a reconciliation.
type WithGroupSlice[G client.Object] struct {
	groups []G
}

func (s *WithGroupSlice[G]) GroupSlice() []G {
	return s.groups
}

func (s *WithGroupSlice[G]) SetGroupSlice(groups []G) {
	s.groups = groups
}
