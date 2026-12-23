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
	"context"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apiextensions-apiserver/pkg/apis/apiextensions"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema/cel"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema/cel/model"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema/listtype"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/validation"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/apimachinery/pkg/util/yaml"
	celconfig "k8s.io/apiserver/pkg/apis/cel"
	"k8s.io/apiserver/pkg/cel/common"
	"k8s.io/apiserver/pkg/cel/environment"
)

type Case struct {
	mode         PatchMode
	desc         string
	isCreate     bool
	current, old any
	wantErrs     []string
}

func Validate(t *testing.T, path string, cases []Case) {
	s := structuralSchemaFromCRD(t, path, "v1alpha1")

	validate := validateFunc(s)

	for i := range cases {
		c := &cases[i]

		t.Run(c.desc, func(tt *testing.T) {
			tt.Parallel()
			ctx := context.Background()
			if c.isCreate {
				c.old = nil
			}
			errs := validate(ctx, nil, c.current, c.old)
			require.Equal(tt, len(c.wantErrs), len(errs), "%s: %v", c.desc, errs)
			for i, err := range errs {
				assert.EqualError(tt, err, c.wantErrs[i], c.desc)
			}
		})
	}
}

func validateFunc(s *schema.Structural) func(ctx context.Context, fieldPath *field.Path, obj, old any) field.ErrorList {
	schemaValidator := validation.NewSchemaValidatorFromOpenAPI(s.ToKubeOpenAPI())
	celValidator := cel.NewValidator(s, true, celconfig.RuntimeCELCostBudget)

	// validate openapi schema and cel
	return func(ctx context.Context, fieldPath *field.Path, obj, old any) field.ErrorList {
		var options []validation.ValidationOption
		var celOptions []cel.Option
		var correlatedObject *common.CorrelatedObject

		var errs field.ErrorList

		if old != nil {
			correlatedObject = common.NewCorrelatedObject(obj, old, &model.Structural{Structural: s})
			options = append(options, validation.WithRatcheting(correlatedObject))
			celOptions = append(celOptions, cel.WithRatcheting(correlatedObject))
			errs = append(errs, validation.ValidateCustomResourceUpdate(fieldPath, obj, old, schemaValidator, options...)...)
		} else {
			errs = append(errs, validation.ValidateCustomResource(fieldPath, obj, schemaValidator)...)
		}
		if objMap, ok := obj.(map[string]interface{}); ok {
			errs = append(errs, listtype.ValidateListSetsAndMaps(fieldPath, s, objMap)...)
		}

		if has := hasBlockingErr(errs); !has {
			err, _ := celValidator.Validate(ctx, fieldPath, s, obj, old, celconfig.RuntimeCELCostBudget, celOptions...)
			errs = append(errs, err...)
		}

		return errs
	}
}

// Copied from k8s.io/apiextensions-apiserver/pkg/registry/customresource/strategy.go
// NOTE: DO NOT depend on this function in test.
//
// OpenAPIv3 type/maxLength/maxItems/MaxProperties/required/enum violation/wrong type field validation failures are viewed as blocking err for CEL validation
func hasBlockingErr(errs field.ErrorList) bool {
	for _, err := range errs {
		if err.Type == field.ErrorTypeNotSupported || err.Type == field.ErrorTypeRequired || err.Type == field.ErrorTypeTooLong || err.Type == field.ErrorTypeTooMany || err.Type == field.ErrorTypeTypeInvalid {
			return true
		}
	}
	return false
}

func structuralSchemaFromCRD(t *testing.T, crdPath, version string) *schema.Structural {
	data, err := os.ReadFile(crdPath)
	require.NoError(t, err)

	var crd apiextensionsv1.CustomResourceDefinition
	err = yaml.Unmarshal(data, &crd)
	require.NoError(t, err)

	for _, v := range crd.Spec.Versions {
		if v.Name != version {
			continue
		}

		var internalSchema apiextensions.JSONSchemaProps
		err := apiextensionsv1.Convert_v1_JSONSchemaProps_To_apiextensions_JSONSchemaProps(v.Schema.OpenAPIV3Schema, &internalSchema, nil)
		require.NoError(t, err, "failed to convert JSONSchemaProps for crd %s version %s: %v", crdPath, v.Name, err)
		s, err := schema.NewStructural(&internalSchema)
		require.NoError(t, err, "failed to create StructuralSchema for crd %s version %s: %v", crdPath, v.Name, err)
		return s
	}

	require.FailNowf(t, "failed to find crd %s version %s", crdPath, version)

	return nil
}

func validateCELStaticCosts(t *testing.T, crdPath string, fields ...string) {
	t.Helper()

	s := structuralSchemaFromCRD(t, crdPath, "v1alpha1")
	for _, fieldName := range fields {
		property, ok := s.Properties[fieldName]
		require.True(t, ok, "field %s not found in %s", strings.Join(fields, "."), crdPath)
		s = &property
	}

	validateRuleCosts(t, crdPath, s, 1)
}

func validateRuleCosts(t *testing.T, crdPath string, s *schema.Structural, cardinality uint64) {
	t.Helper()

	results, err := cel.Compile(
		s,
		model.SchemaDeclType(s, false),
		celconfig.PerCallLimit,
		environment.MustBaseEnvSet(environment.DefaultCompatibilityVersion(), true),
		cel.NewExpressionsEnvLoader(),
	)
	require.NoError(t, err, crdPath)
	require.NotEmpty(t, results, "no CEL validation rules found in %s", crdPath)
	for i, result := range results {
		require.Nil(t, result.Error, "%s validation rule %d", crdPath, i)
		require.LessOrEqual(
			t,
			result.MaxCost*cardinality,
			uint64(celconfig.RuntimeCELCostBudget),
			"%s validation rule %d exceeds the static CEL cost budget",
			crdPath,
			i,
		)
	}
}

type PatchMode string

const (
	PatchModeSet   PatchMode = "set"
	PatchModeMerge PatchMode = "merge"
)

func Patch(t *testing.T, mode PatchMode, basic map[string]any, patch any, fields ...string) map[string]any {
	switch mode {
	case "", PatchModeSet:
		return patchBySet(t, basic, patch, fields...)
	case PatchModeMerge:
		return patchByMerge(t, basic, patch, fields...)
	}

	return basic
}

func patchBySet(t *testing.T, basic map[string]any, patch any, fields ...string) map[string]any {
	if patch == nil {
		unstructured.RemoveNestedField(basic, fields...)
	} else {
		require.NoError(t, unstructured.SetNestedField(basic, patch, fields...))
	}

	return basic
}

func patchByMerge(t *testing.T, basic map[string]any, patch any, fields ...string) map[string]any {
	if patch == nil {
		return basic
	}

	obj, ok := patch.(map[string]any)
	require.True(t, ok, "can only merge object")

	for k, v := range obj {
		keys := append(fields, k)
		require.NoError(t, unstructured.SetNestedField(basic, v, keys...))
	}

	return basic
}
