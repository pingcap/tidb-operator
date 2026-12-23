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
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAzureSASSecret(t *testing.T) {
	for _, resource := range []string{"backups", "restores"} {
		crd := "crd/br.pingcap.com_" + resource + ".yaml"
		spec := structuralSchemaFromCRD(t, crd, "v1alpha1").Properties["spec"]
		for _, field := range []string{"azblob", "pitrFullBackupStorageProvider"} {
			az := spec.Properties["azblob"]
			if field != "azblob" {
				if resource != "restores" {
					continue
				}
				az = spec.Properties[field].Properties["azblob"]
			}
			validate := validateFunc(&az)
			legacy := map[string]any{"storageAccount": "account", "sasToken": "legacy"}
			current := map[string]any{"storageAccount": "account", "sasTokenSecretName": "cred"}
			require.Empty(t, validate(t.Context(), nil, legacy, nil))
			require.Empty(t, validate(t.Context(), nil, current, nil))
			require.Empty(t, validate(t.Context(), nil, current, legacy))
			for _, invalid := range []map[string]any{
				{"sasTokenSecretName": "cred"},
				{"sasTokenSecretName": "", "storageAccount": "account"},
				{"storageAccount": "account", "sasTokenSecretName": "cred", "sasToken": "legacy"},
				{"storageAccount": "account", "sasTokenSecretName": "cred", "secretName": "other"},
			} {
				require.NotEmpty(t, validate(t.Context(), nil, invalid, nil))
				require.NotEmpty(t, validate(t.Context(), nil, invalid, current))
			}
		}
	}
}
