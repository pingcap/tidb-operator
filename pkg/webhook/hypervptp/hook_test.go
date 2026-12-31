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
	"github.com/stretchr/testify/require"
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
			require.True(t, out.Allowed, out.Result)
			if len(out.Patch) > 0 {
				p, err := jsonpatch.DecodePatch(out.Patch)
				require.NoError(t, err)
				r.Object.Raw, err = p.Apply(r.Object.Raw)
				require.NoError(t, err)
			}
			var pod corev1.Pod
			require.NoError(t, json.Unmarshal(r.Object.Raw, &pod))
			c := pod.Spec.Containers
			require.Empty(t, c[0].Resources.Limits)
			limit := c[1].Resources.Limits[device]
			require.Equal(t, tc.want, limit.String())
			if tc.name == "preserve CPU" {
				require.Equal(t, "2", c[1].Resources.Limits.Cpu().String())
			}
			again := (Hook{}).Admit(&r)
			require.True(t, again.Allowed)
			require.Empty(t, again.Patch)
		})
	}
}
