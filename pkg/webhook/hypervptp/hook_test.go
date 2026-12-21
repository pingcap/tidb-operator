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
	"testing"

	jsonpatch "github.com/evanphx/json-patch"
	admissionv1 "k8s.io/api/admission/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestPodCreate(t *testing.T) {
	for _, tc := range []struct{ name, resources, want string }{
		{"absent resources", "", "1"},
		{"empty resources", `,"resources":{}`, "1"},
		{"preserve CPU", `,"resources":{"limits":{"cpu":"2"}}`, "1"},
		{"explicit request", `,"resources":{"requests":{"devices.pingcap.com/hyperv-ptp":"2"}}`, "2"},
		{"explicit limit", `,"resources":{"limits":{"devices.pingcap.com/hyperv-ptp":"3"}}`, "3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := admissionv1.AdmissionRequest{Operation: admissionv1.Create, Resource: metav1.GroupVersionResource{Version: "v1", Resource: "pods"}}
			r.Object.Raw = []byte(`{"metadata":{"labels":{"app.kubernetes.io/managed-by":"tidb-operator","app.kubernetes.io/component":"tikv"}},"spec":{"containers":[{"name":"sidecar"},{"name":"tikv"` + tc.resources + `}]}}`)
			out := Hook{}.Admit(&r)
			if !out.Allowed {
				t.Fatal(out.Result)
			}
			if len(out.Patch) > 0 {
				p, err := jsonpatch.DecodePatch(out.Patch)
				if err != nil {
					t.Fatal(err)
				}
				r.Object.Raw, err = p.Apply(r.Object.Raw)
				if err != nil {
					t.Fatal(err)
				}
			}
			var pod corev1.Pod
			if err := json.Unmarshal(r.Object.Raw, &pod); err != nil {
				t.Fatal(err)
			}
			c := pod.Spec.Containers
			limit := c[1].Resources.Limits[device]
			if len(c[0].Resources.Limits) != 0 || limit.String() != tc.want {
				t.Fatalf("unexpected resources: %+v", c)
			}
			if tc.name == "preserve CPU" && c[1].Resources.Limits.Cpu().String() != "2" {
				t.Fatal("lost CPU limit")
			}
			if again := (Hook{}).Admit(&r); !again.Allowed || len(again.Patch) != 0 {
				t.Fatal("second invocation changed pod")
			}
		})
	}
}
