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
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/client"
)

func TestTiKVClientManager(t *testing.T) {
	cluster := &v1alpha1.Cluster{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "tc",
			Namespace: "default",
		},
	}
	kv := &v1alpha1.TiKV{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "kvg-abc",
			Namespace: "default",
			UID:       types.UID("uid-1"),
		},
		Spec: v1alpha1.TiKVSpec{
			Cluster:   v1alpha1.ClusterReference{Name: cluster.Name},
			Subdomain: "kvg-tikv-peer",
		},
	}

	c := client.NewFakeClient(cluster, kv)
	m := NewTiKVClientManager(logr.Discard(), c)

	require.NoError(t, m.Register(kv))
	cli1, ok := m.Get(Key(kv))
	require.True(t, ok)
	require.NotNil(t, cli1)

	// Re-registering with unchanged keys hits cache.
	require.NoError(t, m.Register(kv))
	cli2, ok := m.Get(Key(kv))
	require.True(t, ok)
	assert.Same(t, cli1, cli2)

	// Changing status port renews the cached client.
	kvUpdated := kv.DeepCopy()
	kvUpdated.Spec.Server.Ports = v1alpha1.TiKVPorts{
		Status: &v1alpha1.Port{Port: 20181},
	}
	require.NoError(t, m.Register(kvUpdated))
	cli3, ok := m.Get(Key(kvUpdated))
	require.True(t, ok)
	assert.NotSame(t, cli1, cli3)

	// Deregistering removes client from manager.
	m.Deregister(Key(kvUpdated))
	_, ok = m.Get(Key(kvUpdated))
	assert.False(t, ok)
}

func TestTiKVClientManager_RegisterErrors(t *testing.T) {
	t.Run("missing cluster", func(t *testing.T) {
		kv := &v1alpha1.TiKV{
			ObjectMeta: metav1.ObjectMeta{Name: "kvg-abc", Namespace: "default"},
			Spec:       v1alpha1.TiKVSpec{Cluster: v1alpha1.ClusterReference{Name: "missing"}},
		}
		m := NewTiKVClientManager(logr.Discard(), client.NewFakeClient(kv))
		err := m.Register(kv)
		require.ErrorContains(t, err, "cannot find cluster missing")
	})

	t.Run("invalid instance name", func(t *testing.T) {
		cluster := &v1alpha1.Cluster{
			ObjectMeta: metav1.ObjectMeta{Name: "tc", Namespace: "default"},
		}
		kv := &v1alpha1.TiKV{
			ObjectMeta: metav1.ObjectMeta{Name: "invalidname", Namespace: "default"},
			Spec:       v1alpha1.TiKVSpec{Cluster: v1alpha1.ClusterReference{Name: cluster.Name}},
		}
		m := NewTiKVClientManager(logr.Discard(), client.NewFakeClient(cluster, kv))
		err := m.Register(kv)
		require.Error(t, err)
	})

	t.Run("missing tls secret when tls enabled", func(t *testing.T) {
		cluster := &v1alpha1.Cluster{
			ObjectMeta: metav1.ObjectMeta{Name: "tc", Namespace: "default"},
			Spec: v1alpha1.ClusterSpec{
				TLSCluster: &v1alpha1.TLSCluster{Enabled: true},
			},
		}
		kv := &v1alpha1.TiKV{
			ObjectMeta: metav1.ObjectMeta{Name: "kvg-abc", Namespace: "default"},
			Spec:       v1alpha1.TiKVSpec{Cluster: v1alpha1.ClusterReference{Name: cluster.Name}},
		}
		m := NewTiKVClientManager(logr.Discard(), client.NewFakeClient(cluster, kv))
		err := m.Register(kv)
		require.ErrorContains(t, err, "cannot get tls config from secret")
	})
}
