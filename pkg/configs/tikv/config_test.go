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
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/utils/ptr"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	metav1alpha1 "github.com/pingcap/tidb-operator/api/v2/meta/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/features"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/toml"
)

func TestValidate(t *testing.T) {
	cfgValid := &Config{}
	err := cfgValid.Validate()
	require.NoError(t, err)

	cfgInvalid := &Config{
		Server: Server{
			Addr:                ":20160",
			AdvertiseAddr:       "advertise-addr",
			StatusAddr:          "status-addr",
			AdvertiseStatusAddr: "advertise-status-addr",
		},
		Storage: Storage{
			DataDir: "/var/lib/tikv",
		},
		PD: PD{
			Endpoints: []string{"pd-0", "pd-1", "pd-2"},
		},
		Security: Security{
			CAPath:   "/path/to/ca",
			CertPath: "/path/to/cert",
			KeyPath:  "/path/to/key",
		},
	}

	err = cfgInvalid.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "server.addr")
	assert.Contains(t, err.Error(), "server.advertise-addr")
	assert.Contains(t, err.Error(), "server.status-addr")
	assert.Contains(t, err.Error(), "server.advertise-status-addr")
	assert.Contains(t, err.Error(), "storage.data-dir")
	assert.Contains(t, err.Error(), "pd.endpoints")
	assert.Contains(t, err.Error(), "security.ca-path")
	assert.Contains(t, err.Error(), "security.cert-path")
	assert.Contains(t, err.Error(), "security.key-path")
}

func TestOverlay(t *testing.T) {
	cluster := &v1alpha1.Cluster{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "ns1",
			Name:      "cluster-1",
		},
		Spec: v1alpha1.ClusterSpec{
			TLSCluster: &v1alpha1.TLSCluster{Enabled: true},
		},
		Status: v1alpha1.ClusterStatus{
			PD: "https://basic-pd.ns1:2379",
		},
	}
	tikv := &v1alpha1.TiKV{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "ns1",
			Name:      "basic-0",
		},
		Spec: v1alpha1.TiKVSpec{
			Cluster: v1alpha1.ClusterReference{
				Name: "cluster-1",
			},
			Subdomain: "basic-tikv-peer",
			TiKVTemplateSpec: v1alpha1.TiKVTemplateSpec{
				Volumes: []v1alpha1.Volume{
					{
						Name: "data",
						Mounts: []v1alpha1.VolumeMount{
							{
								Type: v1alpha1.VolumeMountTypeTiKVData,
							},
						},
						Storage: resource.Quantity{
							Format: "1Gi",
						},
					},
				},
				Config: v1alpha1.ConfigFile(`[log]
level = "info"`),
			},
		},
	}

	cfg := &Config{}
	err := cfg.Overlay(cluster, tikv, features.NewFromFeatures(nil), nil, nil)
	require.NoError(t, err)
	assert.Equal(t, "[::]:20160", cfg.Server.Addr)
	assert.Equal(t, "basic-tikv-0.basic-tikv-peer.ns1:20160", cfg.Server.AdvertiseAddr)
	assert.Equal(t, "[::]:20180", cfg.Server.StatusAddr)
	assert.Equal(t, "basic-tikv-0.basic-tikv-peer.ns1:20180", cfg.Server.AdvertiseStatusAddr)
	assert.Equal(t, "/var/lib/tikv", cfg.Storage.DataDir)
	assert.Equal(t, []string{"https://basic-pd.ns1:2379"}, cfg.PD.Endpoints)
	assert.Equal(t, "/var/lib/tikv-tls/ca.crt", cfg.Security.CAPath)
	assert.Equal(t, "/var/lib/tikv-tls/tls.crt", cfg.Security.CertPath)
	assert.Equal(t, "/var/lib/tikv-tls/tls.key", cfg.Security.KeyPath)
}

func TestOverlayRemoteWorkers(t *testing.T) {
	const (
		workerCoprocessorURL = "http://worker-a-tikv-worker.ns1:19000/coprocessor"
		workerCompactorURL   = "http://worker-a-tikv-worker.ns1:19000/compact"
		coprocessorURL       = "http://copr-a-tikv-worker.ns1:19000/coprocessor"
		compactorURL         = "http://compactor-a-tikv-worker.ns1:19000/compact"
	)

	var (
		enabled  = true
		disabled = false
	)

	cases := []struct {
		name                      string
		independentKVEngineWorker bool
		coprocessorEnabled        *bool
		omitKVEngineSection       bool
		omitExistingCoprocessor   bool
		coprocessor               string
		compactor                 string
		wantRemoteCoprocessorAddr *string
		wantRemoteWorkerAddr      string
		wantRemoteCompactorAddr   string
	}{
		{
			name:                      "legacy default worker fallback",
			wantRemoteCoprocessorAddr: ptr.To(workerCoprocessorURL),
			wantRemoteWorkerAddr:      workerCoprocessorURL,
			wantRemoteCompactorAddr:   workerCompactorURL,
		},
		{
			name:                      "coprocessor ref defaults to enabled",
			coprocessor:               "copr-a",
			compactor:                 "compactor-a",
			wantRemoteCoprocessorAddr: ptr.To(coprocessorURL),
			wantRemoteWorkerAddr:      coprocessorURL,
			wantRemoteCompactorAddr:   compactorURL,
		},
		{
			name:                      "coprocessor ref explicitly enabled",
			coprocessor:               "copr-a",
			coprocessorEnabled:        &enabled,
			compactor:                 "compactor-a",
			wantRemoteCoprocessorAddr: ptr.To(coprocessorURL),
			wantRemoteWorkerAddr:      coprocessorURL,
			wantRemoteCompactorAddr:   compactorURL,
		},
		{
			name:                    "disabled coprocessor clears the address with independent worker disabled",
			coprocessor:             "copr-a",
			coprocessorEnabled:      &disabled,
			compactor:               "compactor-a",
			wantRemoteWorkerAddr:    coprocessorURL,
			wantRemoteCompactorAddr: compactorURL,
		},
		{
			name:                      "disabled coprocessor clears the address with independent worker enabled",
			independentKVEngineWorker: true,
			coprocessor:               "copr-a",
			coprocessorEnabled:        &disabled,
			compactor:                 "compactor-a",
			wantRemoteWorkerAddr:      workerCoprocessorURL,
			wantRemoteCompactorAddr:   compactorURL,
		},
		{
			name:                    "disabled coprocessor overrides original address",
			coprocessor:             "copr-a",
			coprocessorEnabled:      &disabled,
			omitExistingCoprocessor: true,
			compactor:               "compactor-a",
			wantRemoteWorkerAddr:    coprocessorURL,
			wantRemoteCompactorAddr: compactorURL,
		},
		{
			name:                    "disabled coprocessor when original kvengine section is absent",
			coprocessor:             "copr-a",
			coprocessorEnabled:      &disabled,
			omitKVEngineSection:     true,
			compactor:               "compactor-a",
			wantRemoteWorkerAddr:    coprocessorURL,
			wantRemoteCompactorAddr: compactorURL,
		},
	}

	cluster := &v1alpha1.Cluster{ObjectMeta: metav1.ObjectMeta{Namespace: "ns1"}}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			remoteWorkers := &v1alpha1.TiKVRemoteWorkers{
				Worker: v1alpha1.WorkerReference{Name: "worker-a"},
			}
			if tc.coprocessor != "" {
				remoteWorkers.Coprocessor = &v1alpha1.CoprocessorReference{Name: tc.coprocessor, Enabled: tc.coprocessorEnabled}
			}
			if tc.compactor != "" {
				remoteWorkers.Compactor = &v1alpha1.CompactorReference{Name: tc.compactor}
			}

			tikv := &v1alpha1.TiKV{
				ObjectMeta: metav1.ObjectMeta{
					Namespace: "ns1",
					Name:      "basic-0",
				},
				Spec: v1alpha1.TiKVSpec{
					Subdomain: "basic-tikv-peer",
					TiKVTemplateSpec: v1alpha1.TiKVTemplateSpec{
						RemoteWorkers: remoteWorkers,
					},
				},
			}

			decoder, encoder := toml.Codec[Config]()
			cfg := &Config{}
			input := ""
			if !tc.omitKVEngineSection {
				input = "[kvengine]\n"
				if !tc.omitExistingCoprocessor {
					input += "remote-coprocessor-addr = \"configured-coprocessor\"\n"
				}
				input += "remote-worker-addr = \"configured-worker\"\n\n"
			}
			input += "[dfs]\nremote-compactor-addr = \"configured-compactor\"\n"
			require.NoError(t, decoder.Decode([]byte(input), cfg))
			gateFeatures := []metav1alpha1.Feature(nil)
			if tc.independentKVEngineWorker {
				gateFeatures = []metav1alpha1.Feature{metav1alpha1.IndependentKVEngineWorker}
			}

			require.NoError(t, cfg.Overlay(cluster, tikv, features.NewFromFeatures(gateFeatures), nil, nil))
			assert.Equal(t, tc.wantRemoteCoprocessorAddr, cfg.KVEngine.RemoteCoprocessorAddr)
			assert.Equal(t, &tc.wantRemoteWorkerAddr, cfg.KVEngine.RemoteWorkerAddr)
			assert.Equal(t, &tc.wantRemoteCompactorAddr, cfg.DFS.RemoteCompactorAddr)

			data, err := encoder.Encode(cfg)
			require.NoError(t, err)
			if tc.wantRemoteCoprocessorAddr == nil {
				assert.NotContains(t, string(data), "remote-coprocessor-addr")
			} else {
				assert.Contains(t, string(data), "remote-coprocessor-addr = '"+*tc.wantRemoteCoprocessorAddr+"'")
			}
			assert.Contains(t, string(data), "remote-worker-addr = '"+tc.wantRemoteWorkerAddr+"'")
			assert.Contains(t, string(data), "remote-compactor-addr = '"+tc.wantRemoteCompactorAddr+"'")
		})
	}
}

func TestOverlayWithoutRemoteWorkersPreservesAbsentCoprocessorAddr(t *testing.T) {
	cluster := &v1alpha1.Cluster{ObjectMeta: metav1.ObjectMeta{Namespace: "ns1"}}
	tikv := &v1alpha1.TiKV{
		ObjectMeta: metav1.ObjectMeta{Namespace: "ns1", Name: "basic-0"},
		Spec: v1alpha1.TiKVSpec{
			Subdomain: "basic-tikv-peer",
		},
	}

	decoder, encoder := toml.Codec[Config]()
	cfg := &Config{}
	require.NoError(t, decoder.Decode([]byte(`[dfs]
remote-compactor-addr = "configured-compactor"
`), cfg))
	require.NoError(t, cfg.Overlay(cluster, tikv, features.NewFromFeatures(nil), nil, nil))

	data, err := encoder.Encode(cfg)
	require.NoError(t, err)
	assert.NotContains(t, string(data), "remote-coprocessor-addr")
}

func TestWorkerGroupRoutingWhenOnlyDefaultGroupIsReady(t *testing.T) {
	cluster := &v1alpha1.Cluster{ObjectMeta: metav1.ObjectMeta{Namespace: "ns"}}
	kv := &v1alpha1.TiKV{ObjectMeta: metav1.ObjectMeta{Name: "kv-0", Namespace: "ns"}}
	kv.Spec.RemoteWorkers = &v1alpha1.TiKVRemoteWorkers{
		Worker:      v1alpha1.WorkerReference{Name: "default"},
		Coprocessor: &v1alpha1.CoprocessorReference{Name: "copr"},
	}
	for _, independent := range []bool{false, true} {
		fs := []metav1alpha1.Feature{metav1alpha1.TiKVWorkerScaleToZero, metav1alpha1.TiKVConfigHotReload}
		if independent {
			fs = append(fs, metav1alpha1.IndependentKVEngineWorker)
		}
		fg := features.NewFromFeatures(fs)
		decoder, encoder := toml.Codec[Config]()
		cfg := &Config{}
		require.NoError(t, decoder.Decode(nil, cfg))
		require.NoError(t, cfg.Overlay(cluster, kv, fg, sets.New("default"), nil))
		data, err := encoder.Encode(cfg)
		require.NoError(t, err)
		assert.NotContains(t, string(data), "remote-coprocessor-addr")
		assert.Contains(t, string(data), "remote-compactor-addr")
		if independent {
			assert.Contains(t, string(data), "remote-worker-addr")
		} else {
			assert.NotContains(t, string(data), "remote-worker-addr")
		}
	}
}

func TestWorkerAddressesWhenCoprocessorDisabled(t *testing.T) {
	cluster := &v1alpha1.Cluster{ObjectMeta: metav1.ObjectMeta{Namespace: "ns"}}
	kv := &v1alpha1.TiKV{ObjectMeta: metav1.ObjectMeta{Name: "kv-0", Namespace: "ns"}}
	kv.Spec.RemoteWorkers = &v1alpha1.TiKVRemoteWorkers{
		Worker:      v1alpha1.WorkerReference{Name: "default"},
		Coprocessor: &v1alpha1.CoprocessorReference{Name: "copr", Enabled: ptr.To(false)},
	}
	fg := features.NewFromFeatures([]metav1alpha1.Feature{
		metav1alpha1.TiKVWorkerScaleToZero, metav1alpha1.TiKVConfigHotReload, metav1alpha1.IndependentKVEngineWorker,
	})
	for _, input := range []string{"", `[kvengine]
remote-worker-addr = "worker"
remote-coprocessor-addr = "copr"
[dfs]
remote-compactor-addr = "compactor"
`} {
		render := func(ready sets.Set[string]) string {
			t.Helper()
			decoder, encoder := toml.Codec[Config]()
			cfg := &Config{}
			require.NoError(t, decoder.Decode([]byte(input), cfg))
			require.NoError(t, cfg.Overlay(cluster, kv, fg, ready, nil))
			data, err := encoder.Encode(cfg)
			require.NoError(t, err)
			return string(data)
		}

		data := render(sets.New[string]())
		assert.Equal(t, data, render(sets.New("copr")))
		assert.Equal(t, render(sets.New("default")), render(sets.New("default", "copr")))
		assert.NotContains(t, data, "remote-coprocessor-addr")
		assert.NotContains(t, data, "[kvengine]")
		assert.NotContains(t, data, "[dfs]")
	}
}

func TestOverlayPreservesUnmanagedWorkerAddresses(t *testing.T) {
	cluster := &v1alpha1.Cluster{ObjectMeta: metav1.ObjectMeta{Namespace: "ns"}}
	kv := &v1alpha1.TiKV{ObjectMeta: metav1.ObjectMeta{Name: "kv-0", Namespace: "ns"}}
	fg := features.NewFromFeatures([]metav1alpha1.Feature{
		metav1alpha1.TiKVWorkerScaleToZero, metav1alpha1.TiKVConfigHotReload,
	})
	decoder, encoder := toml.Codec[Config]()
	cfg := &Config{}
	require.NoError(t, decoder.Decode([]byte(`[kvengine]
remote-worker-addr = "worker"
remote-coprocessor-addr = ""
[dfs]
remote-compactor-addr = "compactor"
`), cfg))
	require.NoError(t, cfg.Overlay(cluster, kv, fg, nil, nil))
	data, err := encoder.Encode(cfg)
	require.NoError(t, err)
	assert.Contains(t, string(data), "remote-worker-addr = 'worker'")
	assert.Contains(t, string(data), "remote-coprocessor-addr = ''")
	assert.Contains(t, string(data), "remote-compactor-addr = 'compactor'")
}

func TestOverlayWorkerScaleToZeroRequiresHotReload(t *testing.T) {
	cluster := &v1alpha1.Cluster{ObjectMeta: metav1.ObjectMeta{Namespace: "ns"}}
	kv := &v1alpha1.TiKV{ObjectMeta: metav1.ObjectMeta{Name: "kv-0", Namespace: "ns"}}
	kv.Spec.RemoteWorkers = &v1alpha1.TiKVRemoteWorkers{
		Worker: v1alpha1.WorkerReference{Name: "default"},
	}
	fg := features.NewFromFeatures([]metav1alpha1.Feature{metav1alpha1.TiKVWorkerScaleToZero})
	cfg := &Config{}
	require.ErrorContains(t, cfg.Overlay(cluster, kv, fg, nil, nil), "TiKVWorkerScaleToZero requires TiKVConfigHotReload")
}

func TestOverlayDrainingWorkerGroups(t *testing.T) {
	cluster := &v1alpha1.Cluster{ObjectMeta: metav1.ObjectMeta{Namespace: "ns"}}
	kv := &v1alpha1.TiKV{ObjectMeta: metav1.ObjectMeta{Name: "kv-0", Namespace: "ns"}}
	kv.Spec.RemoteWorkers = &v1alpha1.TiKVRemoteWorkers{
		Worker:      v1alpha1.WorkerReference{Name: "default"},
		Coprocessor: &v1alpha1.CoprocessorReference{Name: "copr"},
	}
	drain := []metav1alpha1.Feature{
		metav1alpha1.IndependentKVEngineWorker, metav1alpha1.TiKVConfigHotReload, metav1alpha1.TiKVWorkerRouteDrain,
	}
	both := append([]metav1alpha1.Feature{metav1alpha1.TiKVWorkerScaleToZero}, drain...)
	all := []string{"remote-worker-addr", "remote-coprocessor-addr", "remote-compactor-addr"}
	for _, tc := range []struct {
		name            string
		features        []metav1alpha1.Feature
		ready, draining sets.Set[string]
		want            []string
	}{
		{name: "gate off ignores the drain", features: drain[:2], draining: sets.New("default"), want: all},
		{name: "nothing drains", features: drain, want: all},
		{name: "unrelated group drains", features: drain, draining: sets.New("other"), want: all},
		{name: "only the draining group is removed", features: drain, draining: sets.New("default"), want: all[1:2]},
		{name: "every group drains", features: drain, draining: sets.New("default", "copr")},
		{
			name: "a ready group is removed when it drains", features: both,
			ready: sets.New("default", "copr"), draining: sets.New("default"), want: all[1:2],
		},
		{name: "a group without ready workers stays removed", features: both, ready: sets.New("copr"), want: all[1:2]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			decoder, encoder := toml.Codec[Config]()
			cfg := &Config{}
			// Addresses in the user config must not survive the drain.
			require.NoError(t, decoder.Decode([]byte(`[kvengine]
remote-worker-addr = "old"
remote-coprocessor-addr = "old"
[dfs]
remote-compactor-addr = "old"
`), cfg))
			require.NoError(t, cfg.Overlay(cluster, kv, features.NewFromFeatures(tc.features), tc.ready, tc.draining))
			data, err := encoder.Encode(cfg)
			require.NoError(t, err)
			assert.NotContains(t, string(data), "old")
			var got []string
			for _, key := range all {
				if strings.Contains(string(data), key) {
					got = append(got, key)
				}
			}
			assert.Equal(t, tc.want, got)
		})
	}

	fg := features.NewFromFeatures([]metav1alpha1.Feature{metav1alpha1.TiKVWorkerRouteDrain})
	require.ErrorContains(t, (&Config{}).Overlay(cluster, kv, fg, nil, nil), "TiKVWorkerRouteDrain requires TiKVConfigHotReload")
}
