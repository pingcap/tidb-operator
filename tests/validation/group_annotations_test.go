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

package validation

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

func TestPropagatedMetadata(t *testing.T) {
	files, err := filepath.Glob("crd/*.yaml")
	require.NoError(t, err)
	require.NotEmpty(t, files)
	for _, file := range files {
		t.Run(filepath.Base(file), func(t *testing.T) {
			spec := structuralSchemaFromCRD(t, file, "v1alpha1").Properties["spec"]
			path := "spec"
			if strings.HasSuffix(file, "groups.yaml") {
				template := spec.Properties["template"]
				path += ".template"
				metadata := template.Properties["metadata"]
				checkLabels(t, &metadata, path+".metadata", file, 1)
				validateCELStaticCosts(t, file, "spec", "template", "metadata", "annotations")
				target := "template"
				if strings.HasSuffix(file, "_tiproxygroups.yaml") {
					target = "tiproxy"
				}
				checkAnnotations(t, &metadata, path+".metadata", target)
				spec = template.Properties["spec"]
				path += ".spec"
			}
			overlay := spec.Properties["overlay"]
			cardinality := uint64(1)
			if pods, ok := overlay.Properties["pods"]; ok {
				// The API server charges the rule once per possible TiBRGC Pod overlay.
				require.NotNil(t, pods.ValueValidation.MaxItems)
				const maxPodOverlays = 2
				require.EqualValues(t, maxPodOverlays, *pods.ValueValidation.MaxItems)
				cardinality = maxPodOverlays
				overlay = pods.Items.Properties["overlay"]
				path += ".overlay.pods[0]"
			}
			if claims, ok := overlay.Properties["volumeClaims"]; ok {
				const maxClaims = 256
				require.NotNil(t, claims.ValueValidation.MaxItems)
				require.EqualValues(t, maxClaims, *claims.ValueValidation.MaxItems)
				metadata := claims.Items.Properties["volumeClaim"].Properties["metadata"]
				claimPath := path + ".overlay.volumeClaims[0].volumeClaim.metadata"
				checkLabels(t, &metadata, claimPath, file, cardinality*maxClaims)
				annotations := metadata.Properties["annotations"]
				validateRuleCosts(t, file, &annotations, cardinality*maxClaims)
				checkAnnotations(t, &metadata, claimPath, "pvc")
			}
			pod, ok := overlay.Properties["pod"]
			if !ok {
				return
			}
			metadata := pod.Properties["metadata"]
			checkLabels(t, &metadata, path+".overlay.pod.metadata", file, cardinality)
			annotations := metadata.Properties["annotations"]
			validateRuleCosts(t, file, &annotations, cardinality)
			checkAnnotations(t, &metadata, path+".overlay.pod.metadata", "pod")
		})
	}
}

func checkAnnotations(t *testing.T, metadata *schema.Structural, path, target string) {
	t.Helper()
	validate := validateFunc(metadata)
	p := field.NewPath(path)
	empty := map[string]any{}
	custom := map[string]any{"annotations": map[string]any{"example.com/custom": "value", "notpingcap.com/custom": "value", "pingcap.com.example/custom": "value"}}
	require.Empty(t, validate(t.Context(), p, empty, nil))
	require.Empty(t, validate(t.Context(), p, custom, nil))
	for _, tc := range []struct {
		key, value string
		allowed    bool
	}{
		{"tidb.pingcap.com/custom", "value", true},
		{"sub.tidb.pingcap.com/custom", "value", false},
		{"nottidb.pingcap.com/custom", "value", false},
		{"infra.pingcap.com/custom", "value", true},
		{"sub.infra.pingcap.com/custom", "value", false},
		{"infra.pingcap.com.fake.pingcap.com/custom", "value", false},
		{"pingcap.com/restartedAt", "2026-12-23T00:00:00Z", target == "template" || target == "tiproxy"},
		{"pingcap.com/restartedat", "", false},
		{"core.pingcap.com/restartedAt", "", false},
		{"pingcap.com/custom", "", false},
		{"core.pingcap.com/custom", "", false},
		{"pd.core.pingcap.com/custom", "", false},
		{"other.pingcap.com/ignore-diff", "", false},
		{"core.pingcap.com/defer-delete", "true", false},
		{"pd.core.pingcap.com/initial-cluster-num", "3", false},
		{"core.pingcap.com/selected-to-delete", "", false},
		{"core.pingcap.com/store-limits", "{}", false},
		{"core.pingcap.com/last-instance-template", "{}", false},
		{"core.pingcap.com/features", "", false},
		{"core.pingcap.com/tiproxy-graceful-shutdown-begin-time", "0", false},
		{"core.pingcap.com/tiproxy-hpa-scale-in", "true", false},
		{"core.pingcap.com/tiproxy-revive-abandoned", "true", false},
		{"core.pingcap.com/priority", "0", false},
		{"core.pingcap.com/tiproxy-graceful-shutdown-delete-delay-seconds", "30", target == "tiproxy"},
		{"pingcap.com/ignore-diff", "spec.dnsPolicy", target == "pod"},
	} {
		values := map[string]any{tc.key: tc.value, "example.com/custom": "keep"}
		current := map[string]any{"annotations": values}
		for _, old := range []any{nil, empty, custom} {
			errs := validate(t.Context(), p, current, old)
			if tc.allowed {
				require.Empty(t, errs, tc.key)
				continue
			}
			require.Len(t, errs, 1, tc.key)
			require.Equal(t, path+".annotations", errs[0].Field)
			require.Contains(t, errs[0].Detail, "pingcap.com and its subdomains", tc.key)
		}
		// Upgraded objects can change unrelated fields or remove a legacy key.
		updated := map[string]any{"annotations": values, "labels": map[string]any{"example.com/key": "value"}}
		require.Empty(t, validate(t.Context(), p, updated, current), tc.key)
		require.Empty(t, validate(t.Context(), p, custom, current), tc.key)
		if !tc.allowed {
			changed := map[string]any{"annotations": map[string]any{tc.key: "changed"}}
			require.Len(t, validate(t.Context(), p, changed, current), 1, tc.key)
		}
	}
}

func checkLabels(t *testing.T, metadata *schema.Structural, path, file string, cardinality uint64) {
	t.Helper()
	labels := metadata.Properties["labels"]
	validateRuleCosts(t, file, &labels, cardinality)
	validate := validateFunc(metadata)
	p := field.NewPath(path)
	custom := map[string]any{"labels": map[string]any{
		"component":                   "db",
		"example.com/key":             "value",
		"tidb.pingcap.com/cluster-id": "123",
		"infra.pingcap.com/key":       "value",
		"notpingcap.com/key":          "value",
		"pingcap.com.example/key":     "value",
	}}
	require.Empty(t, validate(t.Context(), p, custom, nil))
	for _, key := range []string{
		"sub.tidb.pingcap.com/key",
		"nottidb.pingcap.com/key",
		"sub.infra.pingcap.com/key",
		"notinfra.pingcap.com/key",
		"pingcap.com/component",
		"pingcap.com/managed-by",
		"pingcap.com/volume-name",
		"pingcap.com/restartedAt",
		"core.pingcap.com/custom",
		"pd.core.pingcap.com/custom",
		"pingcap.com/ignore-diff",
		"core.pingcap.com/tiproxy-graceful-shutdown-delete-delay-seconds",
	} {
		values := map[string]any{key: "value", "component": "db"}
		current := map[string]any{"labels": values}
		for _, old := range []any{nil, custom} {
			errs := validate(t.Context(), p, current, old)
			require.Len(t, errs, 1, key)
			require.Equal(t, path+".labels", errs[0].Field)
		}
		updated := map[string]any{"labels": values, "annotations": map[string]any{"example.com/key": "value"}}
		require.Empty(t, validate(t.Context(), p, updated, current), key)
		require.Empty(t, validate(t.Context(), p, custom, current), key)
	}
}
