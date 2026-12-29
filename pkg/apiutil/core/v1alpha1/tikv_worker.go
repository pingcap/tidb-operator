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

package coreutil

import (
	"encoding/json"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/sets"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
)

func TiKVWorkerAPIPort(w *v1alpha1.TiKVWorker) int32 {
	if w.Spec.Server.Ports.API != nil {
		return w.Spec.Server.Ports.API.Port
	}
	return v1alpha1.DefaultTiKVWorkerPortAPI
}

func TiKVWorkerGroupAPIPort(wg *v1alpha1.TiKVWorkerGroup) int32 {
	if wg.Spec.Template.Spec.Server.Ports.API != nil {
		return wg.Spec.Template.Spec.Server.Ports.API.Port
	}
	return v1alpha1.DefaultTiKVWorkerPortAPI
}

func tikvWorkerServiceURLFromRef(c *v1alpha1.Cluster, name string) string {
	svc := internalServiceName(name, scope.Component[scope.TiKVWorkerGroup]())
	host := ServiceHost(c, svc)
	url := hostToURL(host, v1alpha1.DefaultTiKVWorkerPortAPI, IsTLSClusterEnabled(c))
	return url
}

func TiKVWorkerCoprocessorURLFromRef(c *v1alpha1.Cluster, name string) string {
	return tikvWorkerServiceURLFromRef(c, name) + "/coprocessor"
}

func TiKVWorkerCompactorURLFromRef(c *v1alpha1.Cluster, name string) string {
	return tikvWorkerServiceURLFromRef(c, name) + "/compact"
}

// AnnoKeyWorkerGroupAttachments is absent until TiKV confirms its first configuration.
// An empty JSON object means that TiKV has confirmed it uses no worker groups.
const AnnoKeyWorkerGroupAttachments = v1alpha1.AnnoKeyPrefix + "worker-group-attachments"

type WorkerGroupAttachment struct {
	UID        types.UID `json:"uid"`
	Generation int64     `json:"generation"`
	// An omitted field must never be interpreted as an acknowledgment.
	Attached *bool `json:"attached"`
}

type WorkerGroupAttachments map[string]WorkerGroupAttachment

// ReadWorkerGroupAttachments treats malformed records as uninitialized.
func ReadWorkerGroupAttachments(kv *v1alpha1.TiKV) WorkerGroupAttachments {
	var groups WorkerGroupAttachments
	raw := kv.Annotations[AnnoKeyWorkerGroupAttachments]
	if raw == "" || json.Unmarshal([]byte(raw), &groups) != nil {
		return nil
	}
	for name, group := range groups {
		if name == "" || group.UID == "" || group.Generation < 1 || group.Attached == nil {
			return nil
		}
	}
	return groups
}

// TiKVWorkerAvailable excludes terminating workers even if their last Ready condition is still true.
func TiKVWorkerAvailable(w *v1alpha1.TiKVWorker) bool {
	return w.DeletionTimestamp.IsZero() && meta.IsStatusConditionTrue(w.Status.Conditions, v1alpha1.CondReady)
}

// ReadyTiKVWorkerGroups returns groups with at least one available worker.
func ReadyTiKVWorkerGroups(workers []*v1alpha1.TiKVWorker) sets.Set[string] {
	ready := sets.New[string]()
	for _, worker := range workers {
		if TiKVWorkerAvailable(worker) {
			ready.Insert(worker.Labels[v1alpha1.LabelKeyGroup])
		}
	}
	return ready
}
