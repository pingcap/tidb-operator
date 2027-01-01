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

package features

import (
	"context"
	"errors"
	"fmt"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
)

// Precheck reads all Clusters before any controller can advance their checkpoints.
func Precheck(ctx context.Context, reader client.Reader) error {
	var problems []error
	var token string
	for {
		var list v1alpha1.ClusterList
		if err := reader.List(ctx, &list, client.Limit(500), client.Continue(token)); err != nil {
			return fmt.Errorf("list clusters for feature gate precheck: %w", err)
		}
		for i := range list.Items {
			c := &list.Items[i]
			if err := checkCluster(c); err != nil {
				problems = append(problems, fmt.Errorf("cluster %s/%s: %w", c.Namespace, c.Name, err))
			}
		}
		token = list.Continue
		if token == "" {
			return errors.Join(problems...)
		}
	}
}

func checkCluster(c *v1alpha1.Cluster) error {
	hash := c.Status.FeatureGatesHash
	if hash == CurrentFeatureGateDefinitionHash {
		return nil
	}
	// Before checkpoints, only explicitly configured features were enabled.
	previous := clusterGates{overrides: c.Spec.FeatureGates}
	if hash != "" {
		defs, err := DefinitionsAt(hash)
		if err != nil {
			return err
		}
		previous.defaults = defs
	}
	current := ForCluster(c)
	var changes []error
	// Only defaults enabled on one side can change a gate. Checking both
	// directions also covers features missing from one of the snapshots.
	for _, def := range logs[len(logs)-1] {
		if def.Default && current.IsEnabled(def.Name) && !previous.IsEnabled(def.Name) {
			changes = append(changes, fmt.Errorf("%s would change from false to true: explicitly enable it in spec.featureGates before upgrading", def.Name))
		}
	}
	for _, def := range previous.defaults {
		if def.Default && previous.IsEnabled(def.Name) && !current.IsEnabled(def.Name) {
			changes = append(changes, fmt.Errorf("%s would change from true to false: explicitly disable it in spec.featureGates before upgrading", def.Name))
		}
	}
	return errors.Join(changes...)
}
