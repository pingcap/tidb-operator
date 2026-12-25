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

package tasks

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	stderrors "errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/record"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	metav1alpha1 "github.com/pingcap/tidb-operator/api/v2/meta/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/client"
	tikvcfg "github.com/pingcap/tidb-operator/v2/pkg/configs/tikv"
	"github.com/pingcap/tidb-operator/v2/pkg/controllers/common"
	"github.com/pingcap/tidb-operator/v2/pkg/features"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
	tikvapi "github.com/pingcap/tidb-operator/v2/pkg/tikvapi/v1"
	"github.com/pingcap/tidb-operator/v2/pkg/timanager"
	tikvm "github.com/pingcap/tidb-operator/v2/pkg/timanager/tikv"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/fake"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/task/v3"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/toml"
)

const fakePDAddr = "any string, useless in test"

type fakeTiKVClient struct {
	called   int
	gotSHA   string
	onReload func(ctx context.Context, expectedSHA256 string) (*tikvapi.ReloadConfigResult, error)
}

func (*fakeTiKVClient) GetLeaderCount() (int, error) {
	return 0, nil
}

func (f *fakeTiKVClient) ReloadConfig(ctx context.Context, expectedSHA256 string) (*tikvapi.ReloadConfigResult, error) {
	f.called++
	f.gotSHA = expectedSHA256
	if f.onReload != nil {
		return f.onReload(ctx, expectedSHA256)
	}
	return nil, nil
}

func newFakeTiKVClientManager(cli tikvapi.TiKVClient, registerErr error) tikvm.TiKVClientManager {
	return timanager.NewManagerBuilder[*v1alpha1.TiKV, tikvapi.TiKVClient, tikvapi.TiKVClient]().
		WithLogger(logr.Discard()).
		WithNewUnderlayClientFunc(func(*v1alpha1.TiKV) (tikvapi.TiKVClient, error) {
			if registerErr != nil {
				return nil, registerErr
			}
			return cli, nil
		}).
		WithNewClientFunc(tikvm.NewClient).
		WithCacheKeysFunc(tikvm.CacheKeys).
		Build()
}

func readyPodForTiKV(cluster *v1alpha1.Cluster, tikv *v1alpha1.TiKV) *corev1.Pod {
	pod := newPod(cluster, tikv, nil, features.NewFromFeatures(tikv.Spec.Features))
	pod.Status.Phase = corev1.PodRunning
	pod.Status.Conditions = []corev1.PodCondition{
		{
			Type:   corev1.PodReady,
			Status: corev1.ConditionTrue,
		},
	}
	return pod
}

func newHotReloadTiKV(cfg string, strategy v1alpha1.ConfigUpdateStrategy, feats ...metav1alpha1.Feature) *v1alpha1.TiKV {
	return fake.FakeObj("aaa-xxx", func(obj *v1alpha1.TiKV) *v1alpha1.TiKV {
		obj.Generation = 2
		obj.Spec.Version = fakeVersion
		obj.Spec.Config = v1alpha1.ConfigFile(cfg)
		obj.Spec.UpdateStrategy.Config = strategy
		obj.Spec.Features = feats
		return obj
	})
}

func TestTaskConfigMap(t *testing.T) {
	cases := []struct {
		desc          string
		state         *ReconcileContext
		objs          []client.Object
		unexpectedErr bool

		expectedStatus task.Status
	}{
		{
			desc: "no config",
			state: &ReconcileContext{
				State: &state{
					tikv: fake.FakeObj[v1alpha1.TiKV]("aaa-xxx"),
					cluster: fake.FakeObj("cluster", func(obj *v1alpha1.Cluster) *v1alpha1.Cluster {
						obj.Status.PD = fakePDAddr
						return obj
					}),
				},
			},
			expectedStatus: task.SComplete,
		},
		{
			desc: "invalid config",
			state: &ReconcileContext{
				State: &state{
					tikv: fake.FakeObj("aaa-xxx", func(obj *v1alpha1.TiKV) *v1alpha1.TiKV {
						obj.Spec.Config = `invalid`
						return obj
					}),
					cluster: fake.FakeObj("cluster", func(obj *v1alpha1.Cluster) *v1alpha1.Cluster {
						obj.Status.PD = fakePDAddr
						return obj
					}),
				},
			},
			expectedStatus: task.SFail,
		},
		{
			desc: "with managed field",
			state: &ReconcileContext{
				State: &state{
					tikv: fake.FakeObj("aaa-xxx", func(obj *v1alpha1.TiKV) *v1alpha1.TiKV {
						obj.Spec.Config = `server.addr = 'xxx'`
						return obj
					}),
					cluster: fake.FakeObj("cluster", func(obj *v1alpha1.Cluster) *v1alpha1.Cluster {
						obj.Status.PD = fakePDAddr
						return obj
					}),
				},
			},
			expectedStatus: task.SFail,
		},
		{
			desc: "has config map",
			state: &ReconcileContext{
				State: &state{
					tikv: fake.FakeObj("aaa-xxx", func(obj *v1alpha1.TiKV) *v1alpha1.TiKV {
						return obj
					}),
					cluster: fake.FakeObj("cluster", func(obj *v1alpha1.Cluster) *v1alpha1.Cluster {
						obj.Status.PD = fakePDAddr
						return obj
					}),
				},
			},
			objs: []client.Object{
				&corev1.ConfigMap{
					ObjectMeta: metav1.ObjectMeta{
						Name: "aaa-tikv-xxx",
					},
				},
			},
			expectedStatus: task.SComplete,
		},
		{
			desc: "update config map failed",
			state: &ReconcileContext{
				State: &state{
					tikv: fake.FakeObj("aaa-xxx", func(obj *v1alpha1.TiKV) *v1alpha1.TiKV {
						return obj
					}),
					cluster: fake.FakeObj("cluster", func(obj *v1alpha1.Cluster) *v1alpha1.Cluster {
						obj.Status.PD = fakePDAddr
						return obj
					}),
				},
			},
			objs: []client.Object{
				&corev1.ConfigMap{
					ObjectMeta: metav1.ObjectMeta{
						Name: "aaa-tikv-xxx",
					},
				},
			},
			unexpectedErr: true,

			expectedStatus: task.SFail,
		},
	}

	for i := range cases {
		c := &cases[i]
		t.Run(c.desc, func(tt *testing.T) {
			tt.Parallel()

			ctx := context.Background()
			var objs []client.Object
			objs = append(objs, c.state.Object(), c.state.Cluster())
			fc := client.NewFakeClient(objs...)
			for _, obj := range c.objs {
				require.NoError(tt, fc.Apply(ctx, obj), c.desc)
			}

			if c.unexpectedErr {
				// cannot update cm
				fc.WithError("patch", "*", errors.NewInternalError(fmt.Errorf("fake internal err")))
			}

			task.RunTask(ctx, common.TaskContextFeatureGates(c.state))

			res, done := task.RunTask(ctx, TaskConfigMap(c.state, fc, nil, nil))
			assert.Equal(tt, c.expectedStatus.String(), res.Status().String(), res.Message())
			assert.False(tt, done, c.desc)

			if c.expectedStatus == task.SComplete {
				cm := corev1.ConfigMap{
					ObjectMeta: metav1.ObjectMeta{
						Name: "aaa-tikv-xxx",
					},
				}
				require.NoError(tt, fc.Get(ctx, client.ObjectKeyFromObject(&cm), &cm), c.desc)
				assert.NotEmpty(tt, cm.Data, c.desc)
			}
		})
	}
}

func renderedConfigSHA256(t *testing.T, cluster *v1alpha1.Cluster, tikv *v1alpha1.TiKV) string {
	t.Helper()
	st := &state{cluster: cluster, tikv: tikv}
	task.RunTask(context.Background(), common.TaskContextFeatureGates(st))
	cfg := tikvcfg.Config{}
	decoder, encoder := toml.Codec[tikvcfg.Config]()
	require.NoError(t, decoder.Decode([]byte(tikv.Spec.Config), &cfg))
	require.NoError(t, cfg.Overlay(cluster, tikv, st.FeatureGates(), nil, nil))
	data, err := encoder.Encode(&cfg)
	require.NoError(t, err)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func TestTaskConfigMapHotReload(t *testing.T) {
	otherSHA := strings.Repeat("1", 64)
	cluster := fake.FakeObj("aaa", func(obj *v1alpha1.Cluster) *v1alpha1.Cluster {
		obj.Spec.FeatureGates = []metav1alpha1.FeatureGate{
			{Name: metav1alpha1.TiKVConfigHotReload},
		}
		obj.Status.PD = fakePDAddr
		return obj
	})
	clusterWithoutFeat := fake.FakeObj("aaa", func(obj *v1alpha1.Cluster) *v1alpha1.Cluster {
		obj.Status.PD = fakePDAddr
		return obj
	})
	now := metav1.Now()
	emptyCfgSHA := renderedConfigSHA256(t, cluster, newHotReloadTiKV("", v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload))
	changedCfgSHA := renderedConfigSHA256(t, cluster, newHotReloadTiKV(changedConfig, v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload))

	cases := []struct {
		desc                 string
		cluster              *v1alpha1.Cluster
		tikv                 *v1alpha1.TiKV
		pod                  *corev1.Pod
		initialCache         *ConfigReloadEntry
		registerErr          error
		reloadResult         func(expectedSHA string) (*tikvapi.ReloadConfigResult, error)
		expectedStatus       task.Status
		expectedRequeueAfter time.Duration
		expectedCalled       int
		expectedCachedSHA    string
		expectedCondPresent  bool
		expectedCondStatus   metav1.ConditionStatus
		expectedCondReason   string
		expectedCondContains string
		expectedEventContain string
	}{
		{
			desc:    "feature gate disabled skips and clears stale condition and cache",
			cluster: clusterWithoutFeat,
			tikv: func() *v1alpha1.TiKV {
				kv := newHotReloadTiKV(changedConfig, v1alpha1.ConfigUpdateStrategyHotReload)
				setConfigReloadedCond(kv, metav1.ConditionFalse, v1alpha1.ReasonTiKVConfigRestartRequired, "stale")
				return kv
			}(),
			pod:                 readyPodForTiKV(clusterWithoutFeat, newHotReloadTiKV("", v1alpha1.ConfigUpdateStrategyHotReload)),
			initialCache:        &ConfigReloadEntry{SHA256: emptyCfgSHA},
			expectedStatus:      task.SComplete,
			expectedCalled:      0,
			expectedCachedSHA:   "",
			expectedCondPresent: false,
		},
		{
			desc: "restart with a config change skips reload and preserves the failure until replacement",
			tikv: func() *v1alpha1.TiKV {
				kv := newHotReloadTiKV(changedConfig, v1alpha1.ConfigUpdateStrategyRestart, metav1alpha1.TiKVConfigHotReload)
				setConfigReloadedCond(kv, metav1.ConditionFalse, v1alpha1.ReasonTiKVConfigRestartRequired, "stale")
				return kv
			}(),
			pod:                 readyPodForTiKV(cluster, newHotReloadTiKV("", v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)),
			initialCache:        &ConfigReloadEntry{SHA256: emptyCfgSHA},
			expectedStatus:      task.SComplete,
			expectedCalled:      0,
			expectedCachedSHA:   "",
			expectedCondPresent: true,
			expectedCondStatus:  metav1.ConditionFalse,
			expectedCondReason:  v1alpha1.ReasonTiKVConfigRestartRequired,
		},
		{
			desc: "ready replacement pod under restart confirms its config on cache miss",
			tikv: newHotReloadTiKV(changedConfig, v1alpha1.ConfigUpdateStrategyRestart, metav1alpha1.TiKVConfigHotReload),
			pod:  readyPodForTiKV(cluster, newHotReloadTiKV(changedConfig, v1alpha1.ConfigUpdateStrategyRestart, metav1alpha1.TiKVConfigHotReload)),
			reloadResult: func(expectedSHA string) (*tikvapi.ReloadConfigResult, error) {
				return &tikvapi.ReloadConfigResult{AppliedSHA256: expectedSHA}, nil
			},
			expectedStatus:      task.SComplete,
			expectedCalled:      1,
			expectedCachedSHA:   changedCfgSHA,
			expectedCondPresent: true,
			expectedCondStatus:  metav1.ConditionTrue,
			expectedCondReason:  v1alpha1.ReasonTiKVConfigReloaded,
		},
		{
			desc: "restart with matching config retries uncertain reload after strategy change",
			tikv: func() *v1alpha1.TiKV {
				kv := newHotReloadTiKV("", v1alpha1.ConfigUpdateStrategyRestart, metav1alpha1.TiKVConfigHotReload)
				setConfigReloadedCond(kv, metav1.ConditionFalse, v1alpha1.ReasonTiKVConfigRuntimeStateUncertain, "uncertain")
				return kv
			}(),
			pod: readyPodForTiKV(cluster, newHotReloadTiKV("", v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)),
			reloadResult: func(string) (*tikvapi.ReloadConfigResult, error) {
				return nil, tikvapi.ErrRuntimeStateUncertain
			},
			expectedStatus:       task.SRetry,
			expectedCalled:       1,
			expectedCondPresent:  true,
			expectedCondStatus:   metav1.ConditionFalse,
			expectedCondReason:   v1alpha1.ReasonTiKVConfigRuntimeStateUncertain,
			expectedEventContain: "Warning RuntimeStateUncertain",
		},
		{
			desc: "pod nil skips and clears stale condition and cache",
			tikv: func() *v1alpha1.TiKV {
				kv := newHotReloadTiKV(changedConfig, v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)
				setConfigReloadedCond(kv, metav1.ConditionFalse, v1alpha1.ReasonTiKVConfigRestartRequired, "stale")
				return kv
			}(),
			pod:                 nil,
			initialCache:        &ConfigReloadEntry{SHA256: emptyCfgSHA},
			expectedStatus:      task.SComplete,
			expectedCalled:      0,
			expectedCachedSHA:   "",
			expectedCondPresent: false,
		},
		{
			desc: "pod terminating skips without clearing condition and invalidates cache",
			tikv: func() *v1alpha1.TiKV {
				kv := newHotReloadTiKV(changedConfig, v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)
				setConfigReloadedCond(kv, metav1.ConditionFalse, v1alpha1.ReasonTiKVConfigRestartRequired, "stale")
				return kv
			}(),
			pod: func() *corev1.Pod {
				p := readyPodForTiKV(cluster, newHotReloadTiKV("", v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload))
				p.SetDeletionTimestamp(&now)
				return p
			}(),
			initialCache:        &ConfigReloadEntry{SHA256: emptyCfgSHA},
			expectedStatus:      task.SComplete,
			expectedCalled:      0,
			expectedCachedSHA:   "",
			expectedCondPresent: true,
			expectedCondStatus:  metav1.ConditionFalse,
			expectedCondReason:  v1alpha1.ReasonTiKVConfigRestartRequired,
		},
		{
			desc: "non-config unreloadable change skips without clearing condition and invalidates cache",
			tikv: func() *v1alpha1.TiKV {
				kv := newHotReloadTiKV(changedConfig, v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)
				kv.Spec.Version = fakeNewVersion
				setConfigReloadedCond(kv, metav1.ConditionFalse, v1alpha1.ReasonTiKVConfigRestartRequired, "stale")
				return kv
			}(),
			pod:                 readyPodForTiKV(cluster, newHotReloadTiKV("", v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)),
			initialCache:        &ConfigReloadEntry{SHA256: emptyCfgSHA},
			expectedStatus:      task.SComplete,
			expectedCalled:      0,
			expectedCachedSHA:   "",
			expectedCondPresent: true,
			expectedCondStatus:  metav1.ConditionFalse,
			expectedCondReason:  v1alpha1.ReasonTiKVConfigRestartRequired,
		},
		{
			desc: "cache hit refreshes stale successful condition with the confirmed digest",
			tikv: func() *v1alpha1.TiKV {
				kv := newHotReloadTiKV(changedConfig, v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)
				kv.Generation = 2
				kv.Status.Conditions = []metav1.Condition{
					{
						Type:               v1alpha1.CondConfigReloaded,
						Status:             metav1.ConditionTrue,
						ObservedGeneration: 1,
						Reason:             "Unchanged",
						Message:            "previously applied " + emptyCfgSHA,
					},
				}
				return kv
			}(),
			pod:                 readyPodForTiKV(cluster, newHotReloadTiKV("", v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)),
			initialCache:        &ConfigReloadEntry{SHA256: changedCfgSHA},
			expectedStatus:      task.SComplete,
			expectedCalled:      0,
			expectedCachedSHA:   changedCfgSHA,
			expectedCondPresent: true,
			expectedCondStatus:  metav1.ConditionTrue,
			expectedCondReason:  v1alpha1.ReasonTiKVConfigReloaded,
		},
		{
			desc:                "cache hit restores condition after previous status update conflict",
			tikv:                newHotReloadTiKV(changedConfig, v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload),
			pod:                 readyPodForTiKV(cluster, newHotReloadTiKV("", v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)),
			initialCache:        &ConfigReloadEntry{SHA256: changedCfgSHA},
			expectedStatus:      task.SComplete,
			expectedCalled:      0,
			expectedCachedSHA:   changedCfgSHA,
			expectedCondPresent: true,
			expectedCondStatus:  metav1.ConditionTrue,
			expectedCondReason:  v1alpha1.ReasonTiKVConfigReloaded,
		},
		{
			desc: "empty cache attempts reload even when spec config equals pod template config",
			tikv: newHotReloadTiKV("", v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload),
			pod:  readyPodForTiKV(cluster, newHotReloadTiKV("", v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)),
			reloadResult: func(expectedSHA string) (*tikvapi.ReloadConfigResult, error) {
				return &tikvapi.ReloadConfigResult{
					AppliedSHA256: expectedSHA,
				}, nil
			},
			expectedStatus:      task.SComplete,
			expectedCalled:      1,
			expectedCachedSHA:   emptyCfgSHA,
			expectedCondPresent: true,
			expectedCondStatus:  metav1.ConditionTrue,
			expectedCondReason:  v1alpha1.ReasonTiKVConfigReloaded,
		},
		{
			desc: "pod not ready invalidates stale cache and waits for pod ready event",
			tikv: newHotReloadTiKV(changedConfig, v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload),
			pod: func() *corev1.Pod {
				p := newPod(cluster, newHotReloadTiKV("", v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload), nil, features.NewFromFeatures([]metav1alpha1.Feature{metav1alpha1.TiKVConfigHotReload}))
				p.Status.Phase = corev1.PodPending
				return p
			}(),
			initialCache:        &ConfigReloadEntry{SHA256: emptyCfgSHA},
			expectedStatus:      task.SWait,
			expectedCalled:      0,
			expectedCachedSHA:   "",
			expectedCondPresent: true,
			expectedCondStatus:  metav1.ConditionFalse,
			expectedCondReason:  v1alpha1.ReasonTiKVConfigReloadPending,
		},
		{
			desc:         "reloaded succeeds and caches applied sha",
			tikv:         newHotReloadTiKV(changedConfig, v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload),
			pod:          readyPodForTiKV(cluster, newHotReloadTiKV("", v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)),
			initialCache: &ConfigReloadEntry{SHA256: emptyCfgSHA},
			reloadResult: func(expectedSHA string) (*tikvapi.ReloadConfigResult, error) {
				return &tikvapi.ReloadConfigResult{
					AppliedSHA256: expectedSHA,
					ChangedFields: []string{"log.level"},
					OverriddenFields: []tikvapi.OverriddenField{
						{Field: "server.addr", Source: "command_line"},
					},
				}, nil
			},
			expectedStatus:       task.SComplete,
			expectedCalled:       1,
			expectedCachedSHA:    changedCfgSHA,
			expectedCondPresent:  true,
			expectedCondStatus:   metav1.ConditionTrue,
			expectedCondReason:   v1alpha1.ReasonTiKVConfigReloaded,
			expectedEventContain: "changed_fields=[log.level]; overridden_fields=[server.addr(command_line)]",
		},
		{
			desc:         "successful confirmation without changed fields caches applied sha",
			tikv:         newHotReloadTiKV(changedConfig, v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload),
			pod:          readyPodForTiKV(cluster, newHotReloadTiKV("", v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)),
			initialCache: &ConfigReloadEntry{SHA256: emptyCfgSHA},
			reloadResult: func(expectedSHA string) (*tikvapi.ReloadConfigResult, error) {
				return &tikvapi.ReloadConfigResult{
					AppliedSHA256: expectedSHA,
				}, nil
			},
			expectedStatus:      task.SComplete,
			expectedCalled:      1,
			expectedCachedSHA:   changedCfgSHA,
			expectedCondPresent: true,
			expectedCondStatus:  metav1.ConditionTrue,
			expectedCondReason:  v1alpha1.ReasonTiKVConfigReloaded,
		},
		{
			desc:         "config content mismatch invalidates cache and retries after fixed interval",
			tikv:         newHotReloadTiKV(changedConfig, v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload),
			pod:          readyPodForTiKV(cluster, newHotReloadTiKV("", v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)),
			initialCache: &ConfigReloadEntry{SHA256: emptyCfgSHA},
			reloadResult: func(expectedSHA string) (*tikvapi.ReloadConfigResult, error) {
				return nil, &tikvapi.ConfigContentMismatchError{
					ExpectedSHA256: expectedSHA,
					ObservedSHA256: otherSHA,
				}
			},
			expectedStatus:       task.SRetry,
			expectedRequeueAfter: defaultTaskWaitDuration,
			expectedCalled:       1,
			expectedCachedSHA:    "",
			expectedCondPresent:  true,
			expectedCondStatus:   metav1.ConditionFalse,
			expectedCondReason:   v1alpha1.ReasonTiKVConfigContentMismatch,
			expectedCondContains: "observed_sha256=" + otherSHA,
		},
		{
			desc:         "invalid config invalidates cache and waits",
			tikv:         newHotReloadTiKV(changedConfig, v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload),
			pod:          readyPodForTiKV(cluster, newHotReloadTiKV("", v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)),
			initialCache: &ConfigReloadEntry{SHA256: emptyCfgSHA},
			reloadResult: func(string) (*tikvapi.ReloadConfigResult, error) {
				return nil, fmt.Errorf("%w: unknown field foo.bar", tikvapi.ErrInvalidConfig)
			},
			expectedStatus:       task.SWait,
			expectedCalled:       1,
			expectedCachedSHA:    "",
			expectedCondPresent:  true,
			expectedCondStatus:   metav1.ConditionFalse,
			expectedCondReason:   v1alpha1.ReasonTiKVConfigInvalid,
			expectedCondContains: "unknown field foo.bar",
			expectedEventContain: "Warning InvalidConfig",
		},
		{
			desc:         "invalid request invalidates cache and waits",
			tikv:         newHotReloadTiKV(changedConfig, v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload),
			pod:          readyPodForTiKV(cluster, newHotReloadTiKV("", v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)),
			initialCache: &ConfigReloadEntry{SHA256: emptyCfgSHA},
			reloadResult: func(string) (*tikvapi.ReloadConfigResult, error) {
				return nil, fmt.Errorf("%w: bad request", tikvapi.ErrInvalidRequest)
			},
			expectedStatus:       task.SWait,
			expectedCalled:       1,
			expectedCachedSHA:    "",
			expectedCondPresent:  true,
			expectedCondStatus:   metav1.ConditionFalse,
			expectedCondReason:   v1alpha1.ReasonTiKVConfigInvalidRequest,
			expectedEventContain: "Warning InvalidRequest",
		},
		{
			desc:         "restart required invalidates cache and waits without restart",
			tikv:         newHotReloadTiKV(changedConfig, v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload),
			pod:          readyPodForTiKV(cluster, newHotReloadTiKV("", v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)),
			initialCache: &ConfigReloadEntry{SHA256: emptyCfgSHA},
			reloadResult: func(string) (*tikvapi.ReloadConfigResult, error) {
				return nil, &tikvapi.RestartRequiredError{
					Fields: []string{"server.grpc-concurrency"},
				}
			},
			expectedStatus:       task.SWait,
			expectedCalled:       1,
			expectedCachedSHA:    "",
			expectedCondPresent:  true,
			expectedCondStatus:   metav1.ConditionFalse,
			expectedCondReason:   v1alpha1.ReasonTiKVConfigRestartRequired,
			expectedCondContains: "fields=[server.grpc-concurrency]",
			expectedEventContain: "Warning RestartRequired",
		},
		{
			desc:         "runtime state uncertain invalidates cache and retries with backoff",
			tikv:         newHotReloadTiKV(changedConfig, v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload),
			pod:          readyPodForTiKV(cluster, newHotReloadTiKV("", v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)),
			initialCache: &ConfigReloadEntry{SHA256: emptyCfgSHA},
			reloadResult: func(string) (*tikvapi.ReloadConfigResult, error) {
				return nil, fmt.Errorf("%w: previous apply failed", tikvapi.ErrRuntimeStateUncertain)
			},
			expectedStatus:       task.SRetry,
			expectedRequeueAfter: 0,
			expectedCalled:       1,
			expectedCachedSHA:    "",
			expectedCondPresent:  true,
			expectedCondStatus:   metav1.ConditionFalse,
			expectedCondReason:   v1alpha1.ReasonTiKVConfigRuntimeStateUncertain,
			expectedCondContains: "previous apply failed",
			expectedEventContain: "Warning RuntimeStateUncertain",
		},
		{
			desc:         "config read failed invalidates cache and retries with backoff",
			tikv:         newHotReloadTiKV(changedConfig, v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload),
			pod:          readyPodForTiKV(cluster, newHotReloadTiKV("", v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)),
			initialCache: &ConfigReloadEntry{SHA256: emptyCfgSHA},
			reloadResult: func(string) (*tikvapi.ReloadConfigResult, error) {
				return nil, fmt.Errorf("%w: file unavailable", tikvapi.ErrConfigReadFailed)
			},
			expectedStatus:       task.SRetry,
			expectedRequeueAfter: 0,
			expectedCalled:       1,
			expectedCachedSHA:    "",
			expectedCondPresent:  true,
			expectedCondStatus:   metav1.ConditionFalse,
			expectedCondReason:   v1alpha1.ReasonTiKVConfigReadFailed,
			expectedCondContains: "file unavailable",
			expectedEventContain: "Warning ConfigReadFailed",
		},
		{
			desc:         "apply failed invalidates cache and retries with backoff",
			tikv:         newHotReloadTiKV(changedConfig, v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload),
			pod:          readyPodForTiKV(cluster, newHotReloadTiKV("", v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)),
			initialCache: &ConfigReloadEntry{SHA256: emptyCfgSHA},
			reloadResult: func(string) (*tikvapi.ReloadConfigResult, error) {
				return nil, fmt.Errorf("%w: partial changes applied", tikvapi.ErrApplyFailed)
			},
			expectedStatus:       task.SRetry,
			expectedRequeueAfter: 0,
			expectedCalled:       1,
			expectedCachedSHA:    "",
			expectedCondPresent:  true,
			expectedCondStatus:   metav1.ConditionFalse,
			expectedCondReason:   v1alpha1.ReasonTiKVConfigApplyFailed,
			expectedCondContains: "partial changes applied",
			expectedEventContain: "Warning ApplyFailed",
		},
		{
			desc:         "unsupported invalidates cache and waits",
			tikv:         newHotReloadTiKV(changedConfig, v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload),
			pod:          readyPodForTiKV(cluster, newHotReloadTiKV("", v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)),
			initialCache: &ConfigReloadEntry{SHA256: emptyCfgSHA},
			reloadResult: func(string) (*tikvapi.ReloadConfigResult, error) {
				return nil, tikvapi.ErrReloadUnsupported
			},
			expectedStatus:       task.SWait,
			expectedCalled:       1,
			expectedCachedSHA:    "",
			expectedCondPresent:  true,
			expectedCondStatus:   metav1.ConditionFalse,
			expectedCondReason:   v1alpha1.ReasonTiKVConfigReloadUnsupported,
			expectedEventContain: "Warning Unsupported",
		},
		{
			desc:         "generic error invalidates cache and retries with backoff using stable message",
			tikv:         newHotReloadTiKV(changedConfig, v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload),
			pod:          readyPodForTiKV(cluster, newHotReloadTiKV("", v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)),
			initialCache: &ConfigReloadEntry{SHA256: emptyCfgSHA},
			reloadResult: func(string) (*tikvapi.ReloadConfigResult, error) {
				return nil, stderrors.New("read tcp 10.0.0.1:48312->10.0.0.2:20180: connection reset by peer")
			},
			expectedStatus:       task.SRetry,
			expectedRequeueAfter: 0,
			expectedCalled:       1,
			expectedCachedSHA:    "",
			expectedCondPresent:  true,
			expectedCondStatus:   metav1.ConditionFalse,
			expectedCondReason:   v1alpha1.ReasonTiKVConfigReloadFailed,
			expectedCondContains: "failed to reload tikv config; check operator logs for details",
			expectedEventContain: "Warning ReloadFailed",
		},
		{
			desc:                 "client manager register error invalidates cache and retries with backoff using stable message",
			tikv:                 newHotReloadTiKV(changedConfig, v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload),
			pod:                  readyPodForTiKV(cluster, newHotReloadTiKV("", v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)),
			initialCache:         &ConfigReloadEntry{SHA256: emptyCfgSHA},
			registerErr:          stderrors.New("missing tls secret"),
			expectedStatus:       task.SRetry,
			expectedRequeueAfter: 0,
			expectedCalled:       0,
			expectedCachedSHA:    "",
			expectedCondPresent:  true,
			expectedCondStatus:   metav1.ConditionFalse,
			expectedCondReason:   v1alpha1.ReasonTiKVConfigReloadFailed,
			expectedCondContains: "failed to get tikv client for config hot reload; check operator logs for details",
			expectedEventContain: "Warning ReloadFailed",
		},
	}

	for _, tc := range cases {
		t.Run(tc.desc, func(t *testing.T) {
			t.Parallel()

			cObj := tc.cluster
			if cObj == nil {
				cObj = cluster
			}
			st := &state{
				key:     client.ObjectKeyFromObject(tc.tikv),
				cluster: cObj.DeepCopy(),
				tikv:    tc.tikv.DeepCopy(),
				pod:     tc.pod.DeepCopy(),
			}
			task.RunTask(context.Background(), common.TaskContextFeatureGates(st))
			rtx := &ReconcileContext{
				State: st,
			}

			fakeCli := &fakeTiKVClient{
				onReload: func(_ context.Context, expectedSHA256 string) (*tikvapi.ReloadConfigResult, error) {
					if tc.reloadResult != nil {
						return tc.reloadResult(expectedSHA256)
					}
					return nil, nil
				},
			}
			kvcm := newFakeTiKVClientManager(fakeCli, tc.registerErr)
			cache := NewConfigReloadCache()
			if tc.initialCache != nil {
				cache.Set(st.Key(), *tc.initialCache)
			}
			rec := record.NewFakeRecorder(10)
			fc := client.NewFakeClient(st.cluster, st.tikv)

			res, done := task.RunTask(context.Background(), TaskConfigMap(rtx, fc, kvcm, cache, rec))
			assert.False(t, done)
			assert.Equal(t, tc.expectedStatus.String(), res.Status().String(), res.Message())
			if tc.expectedStatus == task.SRetry {
				assert.Equal(t, tc.expectedRequeueAfter, res.RequeueAfter())
			}
			assert.Equal(t, tc.expectedCalled, fakeCli.called)
			cachedEntry, cached := cache.Get(st.Key())
			if tc.expectedCachedSHA == "" {
				assert.False(t, cached, "cache entry should be empty")
			} else {
				assert.True(t, cached, "cache entry should be present")
				assert.Equal(t, tc.expectedCachedSHA, cachedEntry.SHA256)
			}

			cm := corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Name: "aaa-tikv-xxx",
				},
			}
			require.NoError(t, fc.Get(context.Background(), client.ObjectKeyFromObject(&cm), &cm))
			sum := sha256.Sum256([]byte(cm.Data[v1alpha1.FileNameConfig]))
			expectedSHA := hex.EncodeToString(sum[:])
			if tc.expectedCalled > 0 {
				assert.Equal(t, expectedSHA, fakeCli.gotSHA)
			}

			cond := meta.FindStatusCondition(rtx.Object().Status.Conditions, v1alpha1.CondConfigReloaded)
			if !tc.expectedCondPresent {
				assert.Nil(t, cond)
			} else {
				require.NotNil(t, cond)
				assert.Equal(t, tc.expectedCondStatus, cond.Status)
				assert.Equal(t, tc.expectedCondReason, cond.Reason)
				assert.Equal(t, rtx.Object().Generation, cond.ObservedGeneration)
				if cond.Status == metav1.ConditionTrue {
					assert.Equal(t, "tikv config applied (applied_sha256="+expectedSHA+")", cond.Message)
				}
				if tc.expectedCondContains != "" {
					assert.Contains(t, cond.Message, tc.expectedCondContains)
				}
			}

			if tc.expectedEventContain != "" {
				select {
				case ev := <-rec.Events:
					assert.Contains(t, ev, tc.expectedEventContain)
				default:
					t.Fatalf("expected event containing %q, got none", tc.expectedEventContain)
				}
			} else {
				select {
				case ev := <-rec.Events:
					t.Fatalf("expected no event, got %q", ev)
				default:
				}
			}
		})
	}
}

func TestConfigReloadAfterRollbackAndContainerRestart(t *testing.T) {
	cluster := fake.FakeObj[v1alpha1.Cluster]("aaa")
	cluster.Status.PD = fakePDAddr
	cluster.Spec.FeatureGates = []metav1alpha1.FeatureGate{{Name: metav1alpha1.TiKVConfigHotReload}}
	kv := newHotReloadTiKV("", v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)
	pod := readyPodForTiKV(cluster, kv)
	pod.UID = "first"
	pod.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: v1alpha1.ContainerNameTiKV, ContainerID: "container-1"}}
	st := &state{key: client.ObjectKeyFromObject(kv), cluster: cluster, tikv: kv, pod: pod}
	task.RunTask(context.Background(), common.TaskContextFeatureGates(st))

	shaA := renderedConfigSHA256(t, cluster, kv)
	mounted, running := shaA, shaA
	cli := &fakeTiKVClient{
		onReload: func(_ context.Context, want string) (*tikvapi.ReloadConfigResult, error) {
			if mounted != want {
				return nil, &tikvapi.ConfigContentMismatchError{ExpectedSHA256: want, ObservedSHA256: mounted}
			}
			running = want
			return &tikvapi.ReloadConfigResult{AppliedSHA256: want}, nil
		},
	}
	cm := TaskConfigMap(&ReconcileContext{State: st}, client.NewFakeClient(cluster, kv),
		newFakeTiKVClientManager(cli, nil), NewConfigReloadCache())
	check := func(status task.Status, calls int) {
		t.Helper()
		res, _ := task.RunTask(t.Context(), cm)
		require.Equal(t, status, res.Status(), res.Message())
		require.Equal(t, calls, cli.called)
	}

	// Roll back B before kubelet projects it. The original process confirms A.
	check(task.SComplete, 1)
	kv.Spec.Config = changedConfig
	shaB := renderedConfigSHA256(t, cluster, kv)
	check(task.SRetry, 2)
	kv.Spec.Config = ""
	check(task.SComplete, 3)
	check(task.SComplete, 3)

	// A new container starts from the delayed projection of B in the same Pod.
	pod.Status.ContainerStatuses[0].ContainerID = "container-2"
	mounted, running = shaB, shaB
	check(task.SRetry, 4)
	require.True(t, meta.IsStatusConditionFalse(kv.Status.Conditions, v1alpha1.CondConfigReloaded))
	mounted = shaA
	check(task.SComplete, 5)
	require.Equal(t, shaA, running)
	require.True(t, meta.IsStatusConditionTrue(kv.Status.Conditions, v1alpha1.CondConfigReloaded))

	// A replacement Pod must also confirm A even if we missed the deletion.
	pod.UID = "replacement"
	check(task.SComplete, 6)
	check(task.SComplete, 6)
}

func TestTaskConfigMapHotReloadStableTransportErrorMessage(t *testing.T) {
	cluster := fake.FakeObj("aaa", func(obj *v1alpha1.Cluster) *v1alpha1.Cluster {
		obj.Spec.FeatureGates = []metav1alpha1.FeatureGate{
			{Name: metav1alpha1.TiKVConfigHotReload},
		}
		obj.Status.PD = fakePDAddr
		return obj
	})
	tikv := newHotReloadTiKV(changedConfig, v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)
	pod := readyPodForTiKV(cluster, newHotReloadTiKV("", v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload))

	transportErrs := []error{
		stderrors.New("read tcp 10.0.0.1:41001->10.0.0.2:20180: connection reset by peer"),
		stderrors.New("read tcp 10.0.0.1:41002->10.0.0.2:20180: connection reset by peer"),
	}
	attempt := 0
	fakeCli := &fakeTiKVClient{
		onReload: func(context.Context, string) (*tikvapi.ReloadConfigResult, error) {
			err := transportErrs[attempt]
			attempt++
			return nil, err
		},
	}
	kvcm := newFakeTiKVClientManager(fakeCli, nil)
	cache := NewConfigReloadCache()
	rec := record.NewFakeRecorder(10)
	fc := client.NewFakeClient(cluster, tikv)

	// First attempt records stable condition message and emits one Warning event.
	st1 := &state{
		key:     client.ObjectKeyFromObject(tikv),
		cluster: cluster.DeepCopy(),
		tikv:    tikv.DeepCopy(),
		pod:     pod.DeepCopy(),
	}
	task.RunTask(context.Background(), common.TaskContextFeatureGates(st1))
	rtx1 := &ReconcileContext{State: st1}
	res1, _ := task.RunTask(context.Background(), TaskConfigMap(rtx1, fc, kvcm, cache, rec))
	assert.Equal(t, task.SRetry, res1.Status())
	assert.True(t, rtx1.IsStatusChanged())
	cond1 := meta.FindStatusCondition(rtx1.Object().Status.Conditions, v1alpha1.CondConfigReloaded)
	require.NotNil(t, cond1)
	assert.NotContains(t, cond1.Message, "41001")
	require.Len(t, rec.Events, 1)
	<-rec.Events

	// Second attempt with a different ephemeral port must keep the exact same condition message
	// and not churn status updates or emit duplicate Warning events.
	st2 := &state{
		key:     client.ObjectKeyFromObject(tikv),
		cluster: cluster.DeepCopy(),
		tikv:    rtx1.Object().DeepCopy(),
		pod:     pod.DeepCopy(),
	}
	task.RunTask(context.Background(), common.TaskContextFeatureGates(st2))
	rtx2 := &ReconcileContext{State: st2}
	res2, _ := task.RunTask(context.Background(), TaskConfigMap(rtx2, fc, kvcm, cache, rec))
	assert.Equal(t, task.SRetry, res2.Status())
	assert.False(t, rtx2.IsStatusChanged(), "stable transport error message must not churn status updates")
	cond2 := meta.FindStatusCondition(rtx2.Object().Status.Conditions, v1alpha1.CondConfigReloaded)
	require.NotNil(t, cond2)
	assert.Equal(t, cond1.Message, cond2.Message)
	assert.Empty(t, rec.Events)
}

func TestSetConfigReloadedCondTruncatesOversizedMessage(t *testing.T) {
	tikv := newHotReloadTiKV(changedConfig, v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)

	// Short message stays intact.
	shortMsg := "short diagnostic message"
	assert.True(t, setConfigReloadedCond(tikv, metav1.ConditionFalse, v1alpha1.ReasonTiKVConfigInvalid, shortMsg))
	cond := meta.FindStatusCondition(tikv.Status.Conditions, v1alpha1.CondConfigReloaded)
	require.NotNil(t, cond)
	assert.Equal(t, shortMsg, cond.Message)

	// Oversized multibyte UTF-8 message is safely bounded to the CRD limit.
	oversized := strings.Repeat("错", maxConfigReloadConditionMessageLen+500)
	assert.True(t, setConfigReloadedCond(tikv, metav1.ConditionFalse, v1alpha1.ReasonTiKVConfigInvalid, oversized))
	cond = meta.FindStatusCondition(tikv.Status.Conditions, v1alpha1.CondConfigReloaded)
	require.NotNil(t, cond)
	assert.True(t, utf8.ValidString(cond.Message))
	assert.Equal(t, maxConfigReloadConditionMessageLen, utf8.RuneCountInString(cond.Message))
	assert.True(t, strings.HasSuffix(cond.Message, "..."))
}

func TestWorkerAvailabilityReload(t *testing.T) {
	cluster := fake.FakeObj[v1alpha1.Cluster]("aaa")
	cluster.Status.PD = fakePDAddr
	cluster.Spec.FeatureGates = []metav1alpha1.FeatureGate{
		{Name: metav1alpha1.TiKVConfigHotReload},
		{Name: metav1alpha1.TiKVWorkerScaleToZero},
		{Name: metav1alpha1.IndependentKVEngineWorker},
	}
	kv := newHotReloadTiKV(`[kvengine]
remote-worker-addr = "old"
remote-coprocessor-addr = "old"
other = 1
[dfs]
remote-compactor-addr = "old"
prefix = "data"
`, v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload, metav1alpha1.TiKVWorkerScaleToZero, metav1alpha1.IndependentKVEngineWorker)
	kv.Spec.Cluster.Name = cluster.Name
	kv.Spec.RemoteWorkers = &v1alpha1.TiKVRemoteWorkers{
		Worker:      v1alpha1.WorkerReference{Name: "default"},
		Coprocessor: &v1alpha1.CoprocessorReference{Name: "copr"},
		Compactor:   &v1alpha1.CompactorReference{Name: "compact"},
	}
	pod := readyPodForTiKV(cluster, kv)
	st := &state{key: client.ObjectKeyFromObject(kv), cluster: cluster, tikv: kv, pod: pod}
	task.RunTask(t.Context(), common.TaskContextFeatureGates(st))
	cli := &fakeTiKVClient{onReload: func(_ context.Context, want string) (*tikvapi.ReloadConfigResult, error) {
		return &tikvapi.ReloadConfigResult{AppliedSHA256: want}, nil
	}}
	cache := NewConfigReloadCache()
	manager := newFakeTiKVClientManager(cli, nil)
	worker := func(name, group string) *v1alpha1.TiKVWorker {
		w := fake.FakeObj[v1alpha1.TiKVWorker](name)
		w.Labels = map[string]string{
			v1alpha1.LabelKeyManagedBy: v1alpha1.LabelValManagedByOperator,
			v1alpha1.LabelKeyComponent: v1alpha1.LabelValComponentTiKVWorker,
			v1alpha1.LabelKeyCluster:   cluster.Name,
			v1alpha1.LabelKeyGroup:     group,
		}
		w.Status.Conditions = []metav1.Condition{{Type: v1alpha1.CondReady, Status: metav1.ConditionTrue}}
		return w
	}
	check := func(calls int, roles []string, workers ...client.Object) {
		t.Helper()
		fc := client.NewFakeClient(append([]client.Object{cluster, kv}, workers...)...)
		rc := &ReconcileContext{State: st}
		require.True(t, CondNeedsTiKVWorkers(rc).Satisfy())
		res, _ := task.RunTask(t.Context(), common.TaskContextClusterInstanceSlice[scope.TiKVWorker](rc.TiKVWorker(), fc))
		require.Equal(t, task.SComplete, res.Status(), res.Message())

		// Rendering must use the snapshot from the context task.
		fc.WithError("list", "tikvworkers", stderrors.New("unexpected second list"))
		res, _ = task.RunTask(t.Context(), TaskConfigMap(rc, fc, manager, cache))
		require.Equal(t, task.SComplete, res.Status(), res.Message())
		require.Equal(t, calls, cli.called)
		var cm corev1.ConfigMap
		require.NoError(t, fc.Get(t.Context(), client.ObjectKeyFromObject(pod), &cm))
		config := cm.Data[v1alpha1.FileNameConfig]
		require.Contains(t, config, "other = 1")
		require.Contains(t, config, "prefix = 'data'")
		require.NotContains(t, config, "old")
		for _, role := range []string{"worker", "coprocessor", "compactor"} {
			require.Equal(t, slices.Contains(roles, role), strings.Contains(config, "remote-"+role+"-addr"), config)
		}
	}
	a, b := worker("a", "default"), worker("b", "default")
	copr, compact := worker("c", "copr"), worker("d", "compact")
	check(1, nil)
	check(2, []string{"worker"}, a)
	check(2, []string{"worker"}, a, b)
	now := metav1.Now()
	a.DeletionTimestamp = &now
	check(2, []string{"worker"}, a, b)
	b.Status.Conditions[0].Status = metav1.ConditionFalse
	check(3, nil, a, b)
	b.Status.Conditions[0].Status = metav1.ConditionUnknown
	check(3, nil, b)
	check(3, nil)
	check(4, []string{"coprocessor", "compactor"}, copr, compact)
	b.Status.Conditions[0].Status = metav1.ConditionTrue
	check(5, []string{"worker", "coprocessor", "compactor"}, b, copr, compact)
	compact.DeletionTimestamp = &now
	check(6, []string{"worker", "coprocessor"}, b, copr, compact)
	check(6, []string{"worker", "coprocessor"}, b, copr)

	fc := client.NewFakeClient(cluster, kv)
	fc.WithError("list", "tikvworkers", stderrors.New("list failed"))
	run := func() task.Result {
		rc := &ReconcileContext{State: st}
		res, _ := task.RunTask(t.Context(), task.Block(
			task.If(CondNeedsTiKVWorkers(rc), common.TaskContextClusterInstanceSlice[scope.TiKVWorker](rc.TiKVWorker(), fc)),
			TaskConfigMap(rc, fc, manager, cache),
		))
		return res
	}
	res := run()
	require.Equal(t, task.SFail, res.Status())
	require.Contains(t, res.Message(), "list failed")
	require.Equal(t, 6, cli.called)

	// TiKV instances without worker references do not need a worker list.
	refs := kv.Spec.RemoteWorkers
	kv.Spec.RemoteWorkers = nil
	require.False(t, CondNeedsTiKVWorkers(st).Satisfy())
	kv.Spec.RemoteWorkers = refs

	// A disabled gate must preserve static addresses without listing workers.
	cluster.Spec.FeatureGates = []metav1alpha1.FeatureGate{{Name: metav1alpha1.TiKVConfigHotReload}}
	task.RunTask(t.Context(), common.TaskContextFeatureGates(st))
	res = run()
	require.Equal(t, task.SComplete, res.Status(), res.Message())
	var cm corev1.ConfigMap
	require.NoError(t, fc.Get(t.Context(), client.ObjectKeyFromObject(pod), &cm))
	for _, role := range []string{"worker", "coprocessor", "compactor"} {
		require.Contains(t, cm.Data[v1alpha1.FileNameConfig], "remote-"+role+"-addr")
	}
}

// routeDrainEnv is a ready TiKV whose compactor and worker routes use group "default".
func routeDrainEnv(t *testing.T) (*state, *v1alpha1.TiKVWorkerGroup) {
	t.Helper()
	cluster := fake.FakeObj[v1alpha1.Cluster]("aaa")
	cluster.Status.PD = fakePDAddr
	fs := []metav1alpha1.Feature{metav1alpha1.TiKVConfigHotReload, metav1alpha1.TiKVWorkerRouteDrain, metav1alpha1.IndependentKVEngineWorker}
	for _, f := range fs {
		cluster.Spec.FeatureGates = append(cluster.Spec.FeatureGates, metav1alpha1.FeatureGate{Name: f})
	}
	kv := newHotReloadTiKV("", v1alpha1.ConfigUpdateStrategyHotReload, fs...)
	kv.Spec.Cluster.Name = cluster.Name
	kv.Spec.RemoteWorkers = &v1alpha1.TiKVRemoteWorkers{
		Worker:      v1alpha1.WorkerReference{Name: "default"},
		Coprocessor: &v1alpha1.CoprocessorReference{Name: "copr"},
	}
	st := &state{key: client.ObjectKeyFromObject(kv), cluster: cluster, tikv: kv, pod: readyPodForTiKV(cluster, kv)}
	task.RunTask(t.Context(), common.TaskContextFeatureGates(st))
	wg := fake.FakeObj[v1alpha1.TiKVWorkerGroup]("default")
	wg.Spec.Cluster.Name = cluster.Name
	return st, wg
}

func TestRemoteWorkerDrains(t *testing.T) {
	st, wg := routeDrainEnv(t)
	kv := st.tikv
	other := wg.DeepCopy()
	other.Name = "unused"
	other.Annotations = map[string]string{v1alpha1.AnnoKeyTiKVWorkerRouteDrain: "x"}
	foreign := wg.DeepCopy()
	foreign.Name = "copr"
	foreign.Spec.Cluster.Name = "another-cluster"
	foreign.Annotations = other.Annotations

	var reloadErr error
	cli := &fakeTiKVClient{onReload: func(_ context.Context, want string) (*tikvapi.ReloadConfigResult, error) {
		return &tikvapi.ReloadConfigResult{AppliedSHA256: want}, reloadErr
	}}
	cache := NewConfigReloadCache()
	manager := newFakeTiKVClientManager(cli, nil)
	// run reconciles once and returns the rendered config and whether the status must be written.
	run := func(token string) (config string, changed bool) {
		t.Helper()
		wg.Annotations = map[string]string{v1alpha1.AnnoKeyTiKVWorkerRouteDrain: token}
		st.statusChanged = false
		rc := &ReconcileContext{State: st}
		fc := client.NewFakeClient(st.cluster, kv, wg, other, foreign)
		res, _ := task.RunTask(t.Context(), task.Block(
			task.If(CondNeedsTiKVWorkerGroups(rc), TaskContextDrainingWorkerGroups(rc, fc)),
			TaskConfigMap(rc, fc, manager, cache),
		))
		require.NotEqual(t, task.SFail, res.Status(), res.Message())
		var cm corev1.ConfigMap
		require.NoError(t, fc.Get(t.Context(), client.ObjectKeyFromObject(st.pod), &cm))
		return cm.Data[v1alpha1.FileNameConfig], rc.IsStatusChanged()
	}
	drained := func(token, config string) []v1alpha1.RemoteWorkerDrain {
		sum := sha256.Sum256([]byte(config))
		return []v1alpha1.RemoteWorkerDrain{{
			Group: "default", Token: token, AppliedSHA256: hex.EncodeToString(sum[:]), ObservedGeneration: kv.Generation,
		}}
	}

	// No intent: every address is rendered, nothing is confirmed. An empty token is no intent.
	routed, _ := run("")
	assert.Contains(t, routed, "remote-compactor-addr")
	assert.Contains(t, routed, "remote-worker-addr")
	assert.Empty(t, kv.Status.RemoteWorkerDrains)

	// TiKV has not loaded the drained config yet.
	reloadErr = tikvapi.ErrConfigContentMismatch
	config, _ := run("a")
	assert.NotContains(t, config, "remote-compactor-addr")
	assert.NotContains(t, config, "remote-worker-addr")
	assert.Contains(t, config, "remote-coprocessor-addr", "a group of another cluster must not drain this one")
	assert.Empty(t, kv.Status.RemoteWorkerDrains)

	// Confirmed: only the group this TiKV uses is reported.
	reloadErr = nil
	config, changed := run("a")
	assert.True(t, changed)
	assert.Equal(t, drained("a", config), kv.Status.RemoteWorkerDrains)
	calls := cli.called

	// A cache hit keeps the same confirmation without another status write.
	config, changed = run("a")
	assert.False(t, changed)
	assert.Equal(t, drained("a", config), kv.Status.RemoteWorkerDrains)

	// A new token or generation with the same content is confirmed from the cache.
	kv.Generation++
	config, changed = run("b")
	assert.True(t, changed)
	assert.Equal(t, drained("b", config), kv.Status.RemoteWorkerDrains)
	assert.Equal(t, calls, cli.called)

	// Removing the intent restores the routes and drops the confirmation at once, even if the reload is pending.
	reloadErr = tikvapi.ErrConfigContentMismatch
	config, changed = run("")
	assert.True(t, changed)
	assert.Equal(t, routed, config)
	assert.Empty(t, kv.Status.RemoteWorkerDrains)

	// With the gate off the annotation is ignored and a leftover confirmation is dropped.
	reloadErr = nil
	kv.Status.RemoteWorkerDrains = drained("a", config)
	st.cluster.Spec.FeatureGates = []metav1alpha1.FeatureGate{
		{Name: metav1alpha1.TiKVConfigHotReload}, {Name: metav1alpha1.IndependentKVEngineWorker},
	}
	task.RunTask(t.Context(), common.TaskContextFeatureGates(st))
	require.False(t, CondNeedsTiKVWorkerGroups(st).Satisfy())
	config, changed = run("a")
	assert.True(t, changed)
	assert.Equal(t, routed, config)
	assert.Empty(t, kv.Status.RemoteWorkerDrains)
}

func TestRemoteWorkerDrainsClearedWhenUnconfirmed(t *testing.T) {
	now := metav1.Now()
	reloadFails := func(err error) func(*state, *error) {
		return func(_ *state, reloadErr *error) { *reloadErr = err }
	}
	for name, mutate := range map[string]func(*state, *error){
		"content mismatch": reloadFails(tikvapi.ErrConfigContentMismatch),
		"invalid config":   reloadFails(tikvapi.ErrInvalidConfig),
		"restart required": reloadFails(tikvapi.ErrRestartRequired),
		"uncertain state":  reloadFails(tikvapi.ErrRuntimeStateUncertain),
		"apply failed":     reloadFails(tikvapi.ErrApplyFailed),
		"unsupported":      reloadFails(tikvapi.ErrReloadUnsupported),
		"transport error":  reloadFails(stderrors.New("connection reset")),
		"no pod":           func(st *state, _ *error) { st.pod = nil },
		"pod not ready":    func(st *state, _ *error) { st.pod.Status.Conditions = nil },
		"pod terminating":  func(st *state, _ *error) { st.pod.DeletionTimestamp = &now },
		"pod recreation":   func(st *state, _ *error) { st.tikv.Spec.Version = fakeNewVersion },
	} {
		t.Run(name, func(t *testing.T) {
			st, wg := routeDrainEnv(t)
			var reloadErr error
			mutate(st, &reloadErr)
			wg.Annotations = map[string]string{v1alpha1.AnnoKeyTiKVWorkerRouteDrain: "a"}
			st.tikv.Status.RemoteWorkerDrains = []v1alpha1.RemoteWorkerDrain{{Group: "default", Token: "a", AppliedSHA256: "stale", ObservedGeneration: 1}}
			cli := &fakeTiKVClient{onReload: func(_ context.Context, want string) (*tikvapi.ReloadConfigResult, error) {
				return &tikvapi.ReloadConfigResult{AppliedSHA256: want}, reloadErr
			}}
			rc := &ReconcileContext{State: st}
			fc := client.NewFakeClient(st.cluster, st.tikv, wg)
			res, _ := task.RunTask(t.Context(), task.Block(
				TaskContextDrainingWorkerGroups(rc, fc),
				TaskConfigMap(rc, fc, newFakeTiKVClientManager(cli, nil), NewConfigReloadCache()),
			))
			require.NotEqual(t, task.SFail, res.Status(), res.Message())
			assert.Empty(t, st.tikv.Status.RemoteWorkerDrains)
			assert.True(t, rc.IsStatusChanged())
		})
	}
}

func TestDrainingWorkerGroupsListFailure(t *testing.T) {
	st, wg := routeDrainEnv(t)
	rc := &ReconcileContext{State: st}
	fc := client.NewFakeClient(st.cluster, st.tikv, wg)
	fc.WithError("list", "tikvworkergroups", stderrors.New("list failed"))
	res, _ := task.RunTask(t.Context(), task.Block(
		TaskContextDrainingWorkerGroups(rc, fc),
		TaskConfigMap(rc, fc, nil, NewConfigReloadCache()),
	))
	require.Equal(t, task.SFail, res.Status())
	require.Contains(t, res.Message(), "list failed")
	// Rendering without knowing the intents would restore the routes of a draining group.
	var cm corev1.ConfigMap
	require.True(t, errors.IsNotFound(fc.Get(t.Context(), client.ObjectKeyFromObject(st.pod), &cm)))
}
