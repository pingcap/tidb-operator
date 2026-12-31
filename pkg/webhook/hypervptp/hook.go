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
// See the License for the specific language governing permissions and
// limitations under the License.

package hypervptp

import (
	"encoding/json"
	"fmt"
	"strings"

	jsonpatch "gomodules.xyz/jsonpatch/v2"
	admissionv1 "k8s.io/api/admission/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"

	"github.com/pingcap/tidb-operator/pkg/apis/label"
	"github.com/pingcap/tidb-operator/pkg/webhook/util"
)

const device = "devices.pingcap.com/hyperv-ptp"

type Hook struct{}

func (Hook) MutatingResource() (schema.GroupVersionResource, string) {
	return schema.GroupVersionResource{Group: "admission.tidb.pingcap.com", Version: "v1alpha1", Resource: "hypervptpmutations"}, "hypervptpmutation"
}

func (Hook) Initialize(*rest.Config, <-chan struct{}) error { return nil }

func (Hook) Admit(request *admissionv1.AdmissionRequest) *admissionv1.AdmissionResponse {
	if request.Operation != admissionv1.Create || request.Resource != (metav1.GroupVersionResource{Version: "v1", Resource: "pods"}) || request.SubResource != "" {
		return util.ARSuccess()
	}
	// JSON Patch needs an existing parent. Distinguish missing resources from {}.
	var pod struct {
		Metadata struct{ Labels label.Label }
		Spec     struct {
			Containers []struct {
				Name      string
				Resources *corev1.ResourceRequirements
			}
		}
	}
	if err := json.Unmarshal(request.Object.Raw, &pod); err != nil {
		return util.ARFail(err)
	}
	if !pod.Metadata.Labels.IsTiKV() || !pod.Metadata.Labels.IsManagedByTiDBOperator() {
		return util.ARSuccess()
	}
	for i, c := range pod.Spec.Containers {
		if c.Name != label.TiKVLabelVal {
			continue
		}
		path := fmt.Sprintf("/spec/containers/%d/resources", i)
		amount := "1"
		if c.Resources != nil {
			if _, exists := c.Resources.Limits[device]; exists {
				return util.ARSuccess()
			}
			if requested, exists := c.Resources.Requests[device]; exists {
				amount = requested.String()
			}
		}
		var value any
		switch {
		case c.Resources == nil:
			value = map[string]map[string]string{"limits": {device: amount}}
		case c.Resources.Limits == nil:
			path += "/limits"
			value = map[string]string{device: amount}
		default:
			path += "/limits/" + strings.ReplaceAll(device, "/", "~1")
			value = amount
		}
		patch, err := json.Marshal([]jsonpatch.Operation{jsonpatch.NewOperation("add", path, value)})
		if err != nil {
			return util.ARFail(err)
		}
		return util.ARPatch(patch)
	}
	return util.ARSuccess()
}
