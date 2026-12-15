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

import "github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"

// Component-specific getters expose named resources to component tasks.
// Generic tasks use Object and InstanceSlice.
type PDGroup interface {
	PDGroup() *v1alpha1.PDGroup
}

type PD interface {
	PD() *v1alpha1.PD
}

type PDSlice interface {
	PDSlice() []*v1alpha1.PD
}

type TiKVGroup interface {
	TiKVGroup() *v1alpha1.TiKVGroup
}

type TiKV interface {
	TiKV() *v1alpha1.TiKV
}

type TiKVSlice interface {
	TiKVSlice() []*v1alpha1.TiKV
}

type TiKVWorkerGroup interface {
	TiKVWorkerGroup() *v1alpha1.TiKVWorkerGroup
}

type TiKVWorker interface {
	TiKVWorker() *v1alpha1.TiKVWorker
}

type TiKVWorkerSlice interface {
	TiKVWorkerSlice() []*v1alpha1.TiKVWorker
}

type TiDBGroup interface {
	TiDBGroup() *v1alpha1.TiDBGroup
}

type TiDB interface {
	TiDB() *v1alpha1.TiDB
}

type TiDBSlice interface {
	TiDBSlice() []*v1alpha1.TiDB
}

type TiFlashGroup interface {
	TiFlashGroup() *v1alpha1.TiFlashGroup
}

type TiFlash interface {
	TiFlash() *v1alpha1.TiFlash
}

type TiFlashSlice interface {
	TiFlashSlice() []*v1alpha1.TiFlash
}

type TiCDCGroup interface {
	TiCDCGroup() *v1alpha1.TiCDCGroup
}

type TiCDC interface {
	TiCDC() *v1alpha1.TiCDC
}

type TiCDCSlice interface {
	TiCDCSlice() []*v1alpha1.TiCDC
}

type TiProxyGroup interface {
	TiProxyGroup() *v1alpha1.TiProxyGroup
}

type TiProxy interface {
	TiProxy() *v1alpha1.TiProxy
}

type TiProxySlice interface {
	TiProxySlice() []*v1alpha1.TiProxy
}

type DMGroup interface {
	DMGroup() *v1alpha1.DMGroup
}

type DM interface {
	DM() *v1alpha1.DM
}

type DMSlice interface {
	DMSlice() []*v1alpha1.DM
}

type DMWorkerGroup interface {
	DMWorkerGroup() *v1alpha1.DMWorkerGroup
}

type DMWorker interface {
	DMWorker() *v1alpha1.DMWorker
}

type DMWorkerSlice interface {
	DMWorkerSlice() []*v1alpha1.DMWorker
}
