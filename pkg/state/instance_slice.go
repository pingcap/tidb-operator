// Copyright 2026 PingCAP, Inc.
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

// WithInstanceSlice stores one component's instances for a reconciliation.
// Use a named field for another component to keep the peer slice independent.
type WithInstanceSlice[I client.Object] struct {
	instances []I
}

func (s *WithInstanceSlice[I]) InstanceSlice() []I {
	return s.instances
}

func (s *WithInstanceSlice[I]) SetInstanceSlice(instances []I) {
	s.instances = instances
}
