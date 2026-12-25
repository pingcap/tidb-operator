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
	"k8s.io/apimachinery/pkg/api/meta"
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

// DrainingTiKVWorkerGroups returns the drain tokens of the groups whose routes must be removed, keyed by group name.
func DrainingTiKVWorkerGroups(groups []*v1alpha1.TiKVWorkerGroup) map[string]string {
	draining := map[string]string{}
	for _, wg := range groups {
		if token := wg.Annotations[v1alpha1.AnnoKeyTiKVWorkerRouteDrain]; token != "" {
			draining[wg.Name] = token
		}
	}
	return draining
}
