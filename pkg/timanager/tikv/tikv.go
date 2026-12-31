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

package tikv

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/go-logr/logr"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/apicall"
	coreutil "github.com/pingcap/tidb-operator/v2/pkg/apiutil/core/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/client"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
	tikvapi "github.com/pingcap/tidb-operator/v2/pkg/tikvapi/v1"
	"github.com/pingcap/tidb-operator/v2/pkg/timanager"
)

type TiKVClientManager = timanager.ClientManager[*v1alpha1.TiKV, tikvapi.TiKVClient]

const (
	defaultTimeout = 30 * time.Second
)

func NewClient(
	_ *v1alpha1.TiKV,
	underlay tikvapi.TiKVClient,
	_ timanager.SharedInformerFactory[tikvapi.TiKVClient],
) (tikvapi.TiKVClient, error) {
	return underlay, nil
}

func Key(kv *v1alpha1.TiKV) string {
	return timanager.PrimaryKey(kv.Namespace, kv.Name)
}

// CacheKeys returns the keys of the TiKV.
// If any keys are changed, client will be renewed.
// The first key is primary key to get client from manager.
func CacheKeys(kv *v1alpha1.TiKV) ([]string, error) {
	keys := []string{
		// instance name as primary key
		Key(kv),
		string(kv.GetUID()),
		kv.Spec.Subdomain,
		strconv.Itoa(int(coreutil.TiKVStatusPort(kv))),
	}
	// TODO: support reload tls config

	return keys, nil
}

func NewUnderlayClientFunc(c client.Client) timanager.NewUnderlayClientFunc[*v1alpha1.TiKV, tikvapi.TiKVClient] {
	return func(kv *v1alpha1.TiKV) (tikvapi.TiKVClient, error) {
		ctx, cancel := context.WithTimeout(context.Background(), defaultTimeout)
		defer cancel()

		var cluster v1alpha1.Cluster
		if err := c.Get(ctx, client.ObjectKey{
			Name:      kv.Spec.Cluster.Name,
			Namespace: kv.Namespace,
		}, &cluster); err != nil {
			return nil, fmt.Errorf("cannot find cluster %s: %w", kv.Spec.Cluster.Name, err)
		}

		if err := coreutil.ValidateInstanceName(kv.Name); err != nil {
			return nil, err
		}

		url := coreutil.InstanceAdvertiseURL[scope.TiKV](&cluster, kv, coreutil.TiKVStatusPort(kv))
		if coreutil.IsTLSClusterEnabled(&cluster) {
			tlsConfig, err := apicall.GetClientTLSConfig(ctx, c, &cluster)
			if err != nil {
				return nil, fmt.Errorf("cannot get tls config from secret: %w", err)
			}

			return tikvapi.NewTiKVClient(url, defaultTimeout, tlsConfig, true, apicall.TLSObserver(c, &cluster, "TiKV")), nil
		}

		return tikvapi.NewTiKVClient(url, defaultTimeout, nil, false), nil
	}
}

func NewTiKVClientManager(logger logr.Logger, c client.Client) TiKVClientManager {
	m := timanager.NewManagerBuilder[*v1alpha1.TiKV, tikvapi.TiKVClient, tikvapi.TiKVClient]().
		WithLogger(logger).
		WithNewUnderlayClientFunc(NewUnderlayClientFunc(c)).
		WithNewClientFunc(NewClient).
		WithCacheKeysFunc(CacheKeys).
		Build()

	return m
}
