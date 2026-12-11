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
	"strings"
	"testing"
	"time"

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
	"github.com/pingcap/tidb-operator/v2/pkg/features"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
	stateutil "github.com/pingcap/tidb-operator/v2/pkg/state"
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
			objs = append(objs, c.state.TiKV(), c.state.Cluster())
			fc := client.NewFakeClient(objs...)
			for _, obj := range c.objs {
				require.NoError(tt, fc.Apply(ctx, obj), c.desc)
			}

			if c.unexpectedErr {
				// cannot update cm
				fc.WithError("patch", "*", errors.NewInternalError(fmt.Errorf("fake internal err")))
			}

			if s, ok := c.state.State.(*state); ok && s.IFeatureGates == nil {
				s.IFeatureGates = stateutil.NewFeatureGates[scope.TiKV](s)
			}

			res, done := task.RunTask(ctx, TaskConfigMap(c.state, fc, nil))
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
	st.IFeatureGates = stateutil.NewFeatureGates[scope.TiKV](st)
	cfg := tikvcfg.Config{}
	decoder, encoder := toml.Codec[tikvcfg.Config]()
	require.NoError(t, decoder.Decode([]byte(tikv.Spec.Config), &cfg))
	require.NoError(t, cfg.Overlay(cluster, tikv, st.FeatureGates()))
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
		registerErr          error
		reloadResult         func(expectedSHA string) (*tikvapi.ReloadConfigResult, error)
		expectedStatus       task.Status
		expectedRequeueAfter time.Duration
		expectedCalled       int
		expectedAppliedSHA   string
		expectedCondPresent  bool
		expectedCondStatus   metav1.ConditionStatus
		expectedCondReason   string
		expectedCondContains string
		expectedEventContain string
	}{
		{
			desc:    "feature gate disabled skips and clears stale condition and applied sha",
			cluster: clusterWithoutFeat,
			tikv: func() *v1alpha1.TiKV {
				kv := newHotReloadTiKV(changedConfig, v1alpha1.ConfigUpdateStrategyHotReload)
				kv.Status.AppliedConfigSHA256 = emptyCfgSHA
				setConfigReloadedCond(kv, metav1.ConditionFalse, v1alpha1.ReasonTiKVConfigRestartRequired, "stale")
				return kv
			}(),
			pod:                 readyPodForTiKV(clusterWithoutFeat, newHotReloadTiKV("", v1alpha1.ConfigUpdateStrategyHotReload)),
			expectedStatus:      task.SComplete,
			expectedCalled:      0,
			expectedAppliedSHA:  "",
			expectedCondPresent: false,
		},
		{
			desc: "restart strategy skips and clears stale condition and applied sha",
			tikv: func() *v1alpha1.TiKV {
				kv := newHotReloadTiKV(changedConfig, v1alpha1.ConfigUpdateStrategyRestart, metav1alpha1.TiKVConfigHotReload)
				kv.Status.AppliedConfigSHA256 = emptyCfgSHA
				setConfigReloadedCond(kv, metav1.ConditionFalse, v1alpha1.ReasonTiKVConfigRestartRequired, "stale")
				return kv
			}(),
			pod:                 readyPodForTiKV(cluster, newHotReloadTiKV("", v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)),
			expectedStatus:      task.SComplete,
			expectedCalled:      0,
			expectedAppliedSHA:  "",
			expectedCondPresent: false,
		},
		{
			desc: "pod nil skips and clears stale condition and applied sha",
			tikv: func() *v1alpha1.TiKV {
				kv := newHotReloadTiKV(changedConfig, v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)
				kv.Status.AppliedConfigSHA256 = emptyCfgSHA
				setConfigReloadedCond(kv, metav1.ConditionFalse, v1alpha1.ReasonTiKVConfigRestartRequired, "stale")
				return kv
			}(),
			pod:                 nil,
			expectedStatus:      task.SComplete,
			expectedCalled:      0,
			expectedAppliedSHA:  "",
			expectedCondPresent: false,
		},
		{
			desc: "pod terminating skips without clearing condition",
			tikv: func() *v1alpha1.TiKV {
				kv := newHotReloadTiKV(changedConfig, v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)
				kv.Status.AppliedConfigSHA256 = emptyCfgSHA
				setConfigReloadedCond(kv, metav1.ConditionFalse, v1alpha1.ReasonTiKVConfigRestartRequired, "stale")
				return kv
			}(),
			pod: func() *corev1.Pod {
				p := readyPodForTiKV(cluster, newHotReloadTiKV("", v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload))
				p.SetDeletionTimestamp(&now)
				return p
			}(),
			expectedStatus:      task.SComplete,
			expectedCalled:      0,
			expectedAppliedSHA:  emptyCfgSHA,
			expectedCondPresent: true,
			expectedCondStatus:  metav1.ConditionFalse,
			expectedCondReason:  v1alpha1.ReasonTiKVConfigRestartRequired,
		},
		{
			desc: "non-config unreloadable change skips without clearing condition so TaskPod can recreate pod",
			tikv: func() *v1alpha1.TiKV {
				kv := newHotReloadTiKV(changedConfig, v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)
				kv.Spec.Version = fakeNewVersion
				kv.Status.AppliedConfigSHA256 = emptyCfgSHA
				setConfigReloadedCond(kv, metav1.ConditionFalse, v1alpha1.ReasonTiKVConfigRestartRequired, "stale")
				return kv
			}(),
			pod:                 readyPodForTiKV(cluster, newHotReloadTiKV("", v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)),
			expectedStatus:      task.SComplete,
			expectedCalled:      0,
			expectedAppliedSHA:  emptyCfgSHA,
			expectedCondPresent: true,
			expectedCondStatus:  metav1.ConditionFalse,
			expectedCondReason:  v1alpha1.ReasonTiKVConfigRestartRequired,
		},
		{
			desc: "matching applied sha skips api call even if pod template config differs",
			tikv: func() *v1alpha1.TiKV {
				kv := newHotReloadTiKV(changedConfig, v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)
				kv.Status.AppliedConfigSHA256 = changedCfgSHA
				return kv
			}(),
			pod:                 readyPodForTiKV(cluster, newHotReloadTiKV("", v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)),
			expectedStatus:      task.SComplete,
			expectedCalled:      0,
			expectedAppliedSHA:  changedCfgSHA,
			expectedCondPresent: false,
		},
		{
			desc: "empty applied sha attempts reload even when spec config equals pod template config",
			tikv: newHotReloadTiKV("", v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload),
			pod:  readyPodForTiKV(cluster, newHotReloadTiKV("", v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)),
			reloadResult: func(expectedSHA string) (*tikvapi.ReloadConfigResult, error) {
				return &tikvapi.ReloadConfigResult{
					Unchanged:     true,
					AppliedSHA256: expectedSHA,
				}, nil
			},
			expectedStatus:      task.SComplete,
			expectedCalled:      1,
			expectedAppliedSHA:  emptyCfgSHA,
			expectedCondPresent: true,
			expectedCondStatus:  metav1.ConditionTrue,
			expectedCondReason:  v1alpha1.ReasonTiKVConfigUnchanged,
		},
		{
			desc: "reverted back to applied config clears previous RestartRequired condition",
			tikv: func() *v1alpha1.TiKV {
				kv := newHotReloadTiKV("", v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)
				kv.Status.AppliedConfigSHA256 = emptyCfgSHA
				setConfigReloadedCond(kv, metav1.ConditionFalse, v1alpha1.ReasonTiKVConfigRestartRequired, "restart required")
				return kv
			}(),
			pod:                 readyPodForTiKV(cluster, newHotReloadTiKV("", v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)),
			expectedStatus:      task.SComplete,
			expectedCalled:      0,
			expectedAppliedSHA:  emptyCfgSHA,
			expectedCondPresent: true,
			expectedCondStatus:  metav1.ConditionTrue,
			expectedCondReason:  v1alpha1.ReasonTiKVConfigUnchanged,
		},
		{
			desc: "reverted back to applied config after RuntimeStateUncertain still probes TiKV and retries with backoff",
			tikv: func() *v1alpha1.TiKV {
				kv := newHotReloadTiKV("", v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)
				kv.Status.AppliedConfigSHA256 = emptyCfgSHA
				setConfigReloadedCond(kv, metav1.ConditionFalse, v1alpha1.ReasonTiKVConfigRuntimeStateUncertain, "uncertain")
				return kv
			}(),
			pod: readyPodForTiKV(cluster, newHotReloadTiKV("", v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)),
			reloadResult: func(string) (*tikvapi.ReloadConfigResult, error) {
				return nil, fmt.Errorf("%w: still uncertain", tikvapi.ErrRuntimeStateUncertain)
			},
			expectedStatus:       task.SRetry,
			expectedRequeueAfter: 0,
			expectedCalled:       1,
			expectedAppliedSHA:   "",
			expectedCondPresent:  true,
			expectedCondStatus:   metav1.ConditionFalse,
			expectedCondReason:   v1alpha1.ReasonTiKVConfigRuntimeStateUncertain,
			expectedCondContains: "still uncertain",
			expectedEventContain: "Warning RuntimeStateUncertain",
		},
		{
			desc: "pod not ready waits for pod ready event",
			tikv: newHotReloadTiKV(changedConfig, v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload),
			pod: func() *corev1.Pod {
				p := newPod(cluster, newHotReloadTiKV("", v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload), nil, features.NewFromFeatures([]metav1alpha1.Feature{metav1alpha1.TiKVConfigHotReload}))
				p.Status.Phase = corev1.PodPending
				return p
			}(),
			expectedStatus:      task.SWait,
			expectedCalled:      0,
			expectedAppliedSHA:  "",
			expectedCondPresent: true,
			expectedCondStatus:  metav1.ConditionFalse,
			expectedCondReason:  v1alpha1.ReasonTiKVConfigReloadPending,
		},
		{
			desc: "reloaded succeeds",
			tikv: func() *v1alpha1.TiKV {
				kv := newHotReloadTiKV(changedConfig, v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)
				kv.Status.AppliedConfigSHA256 = emptyCfgSHA
				return kv
			}(),
			pod: readyPodForTiKV(cluster, newHotReloadTiKV("", v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)),
			reloadResult: func(expectedSHA string) (*tikvapi.ReloadConfigResult, error) {
				return &tikvapi.ReloadConfigResult{
					Unchanged:     false,
					AppliedSHA256: expectedSHA,
					ChangedFields: []string{"log.level"},
					OverriddenFields: []tikvapi.OverriddenField{
						{Field: "server.addr", Source: "command_line"},
					},
				}, nil
			},
			expectedStatus:       task.SComplete,
			expectedCalled:       1,
			expectedAppliedSHA:   changedCfgSHA,
			expectedCondPresent:  true,
			expectedCondStatus:   metav1.ConditionTrue,
			expectedCondReason:   v1alpha1.ReasonTiKVConfigReloaded,
			expectedCondContains: "changed_fields=[log.level]; overridden_fields=[server.addr(command_line)]",
			expectedEventContain: "Normal Reloaded",
		},
		{
			desc: "unchanged succeeds",
			tikv: func() *v1alpha1.TiKV {
				kv := newHotReloadTiKV(changedConfig, v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)
				kv.Status.AppliedConfigSHA256 = emptyCfgSHA
				return kv
			}(),
			pod: readyPodForTiKV(cluster, newHotReloadTiKV("", v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)),
			reloadResult: func(expectedSHA string) (*tikvapi.ReloadConfigResult, error) {
				return &tikvapi.ReloadConfigResult{
					Unchanged:     true,
					AppliedSHA256: expectedSHA,
				}, nil
			},
			expectedStatus:      task.SComplete,
			expectedCalled:      1,
			expectedAppliedSHA:  changedCfgSHA,
			expectedCondPresent: true,
			expectedCondStatus:  metav1.ConditionTrue,
			expectedCondReason:  v1alpha1.ReasonTiKVConfigUnchanged,
		},
		{
			desc: "config content mismatch retries after fixed interval without warning event and keeps applied sha",
			tikv: func() *v1alpha1.TiKV {
				kv := newHotReloadTiKV(changedConfig, v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)
				kv.Status.AppliedConfigSHA256 = emptyCfgSHA
				return kv
			}(),
			pod: readyPodForTiKV(cluster, newHotReloadTiKV("", v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)),
			reloadResult: func(expectedSHA string) (*tikvapi.ReloadConfigResult, error) {
				return nil, &tikvapi.ConfigContentMismatchError{
					ExpectedSHA256: expectedSHA,
					ObservedSHA256: otherSHA,
				}
			},
			expectedStatus:       task.SRetry,
			expectedRequeueAfter: defaultTaskWaitDuration,
			expectedCalled:       1,
			expectedAppliedSHA:   emptyCfgSHA,
			expectedCondPresent:  true,
			expectedCondStatus:   metav1.ConditionFalse,
			expectedCondReason:   v1alpha1.ReasonTiKVConfigContentMismatch,
			expectedCondContains: "observed_sha256=" + otherSHA,
		},
		{
			desc: "invalid config waits keeping applied sha",
			tikv: func() *v1alpha1.TiKV {
				kv := newHotReloadTiKV(changedConfig, v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)
				kv.Status.AppliedConfigSHA256 = emptyCfgSHA
				return kv
			}(),
			pod: readyPodForTiKV(cluster, newHotReloadTiKV("", v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)),
			reloadResult: func(string) (*tikvapi.ReloadConfigResult, error) {
				return nil, fmt.Errorf("%w: unknown field foo.bar", tikvapi.ErrInvalidConfig)
			},
			expectedStatus:       task.SWait,
			expectedCalled:       1,
			expectedAppliedSHA:   emptyCfgSHA,
			expectedCondPresent:  true,
			expectedCondStatus:   metav1.ConditionFalse,
			expectedCondReason:   v1alpha1.ReasonTiKVConfigInvalid,
			expectedCondContains: "unknown field foo.bar",
			expectedEventContain: "Warning InvalidConfig",
		},
		{
			desc: "invalid request waits",
			tikv: func() *v1alpha1.TiKV {
				kv := newHotReloadTiKV(changedConfig, v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)
				kv.Status.AppliedConfigSHA256 = emptyCfgSHA
				return kv
			}(),
			pod: readyPodForTiKV(cluster, newHotReloadTiKV("", v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)),
			reloadResult: func(string) (*tikvapi.ReloadConfigResult, error) {
				return nil, fmt.Errorf("%w: bad request", tikvapi.ErrInvalidRequest)
			},
			expectedStatus:       task.SWait,
			expectedCalled:       1,
			expectedAppliedSHA:   emptyCfgSHA,
			expectedCondPresent:  true,
			expectedCondStatus:   metav1.ConditionFalse,
			expectedCondReason:   v1alpha1.ReasonTiKVConfigInvalidRequest,
			expectedEventContain: "Warning InvalidRequest",
		},
		{
			desc: "restart required waits without restart keeping applied sha",
			tikv: func() *v1alpha1.TiKV {
				kv := newHotReloadTiKV(changedConfig, v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)
				kv.Status.AppliedConfigSHA256 = emptyCfgSHA
				return kv
			}(),
			pod: readyPodForTiKV(cluster, newHotReloadTiKV("", v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)),
			reloadResult: func(string) (*tikvapi.ReloadConfigResult, error) {
				return nil, &tikvapi.RestartRequiredError{
					Fields: []string{"server.grpc-concurrency"},
				}
			},
			expectedStatus:       task.SWait,
			expectedCalled:       1,
			expectedAppliedSHA:   emptyCfgSHA,
			expectedCondPresent:  true,
			expectedCondStatus:   metav1.ConditionFalse,
			expectedCondReason:   v1alpha1.ReasonTiKVConfigRestartRequired,
			expectedCondContains: "fields=[server.grpc-concurrency]",
			expectedEventContain: "Warning RestartRequired",
		},
		{
			desc: "runtime state uncertain retries with backoff and clears applied sha",
			tikv: func() *v1alpha1.TiKV {
				kv := newHotReloadTiKV(changedConfig, v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)
				kv.Status.AppliedConfigSHA256 = emptyCfgSHA
				return kv
			}(),
			pod: readyPodForTiKV(cluster, newHotReloadTiKV("", v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)),
			reloadResult: func(string) (*tikvapi.ReloadConfigResult, error) {
				return nil, fmt.Errorf("%w: previous apply failed", tikvapi.ErrRuntimeStateUncertain)
			},
			expectedStatus:       task.SRetry,
			expectedRequeueAfter: 0,
			expectedCalled:       1,
			expectedAppliedSHA:   "",
			expectedCondPresent:  true,
			expectedCondStatus:   metav1.ConditionFalse,
			expectedCondReason:   v1alpha1.ReasonTiKVConfigRuntimeStateUncertain,
			expectedCondContains: "previous apply failed",
			expectedEventContain: "Warning RuntimeStateUncertain",
		},
		{
			desc: "config read failed retries with backoff",
			tikv: func() *v1alpha1.TiKV {
				kv := newHotReloadTiKV(changedConfig, v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)
				kv.Status.AppliedConfigSHA256 = emptyCfgSHA
				return kv
			}(),
			pod: readyPodForTiKV(cluster, newHotReloadTiKV("", v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)),
			reloadResult: func(string) (*tikvapi.ReloadConfigResult, error) {
				return nil, fmt.Errorf("%w: file unavailable", tikvapi.ErrConfigReadFailed)
			},
			expectedStatus:       task.SRetry,
			expectedRequeueAfter: 0,
			expectedCalled:       1,
			expectedAppliedSHA:   emptyCfgSHA,
			expectedCondPresent:  true,
			expectedCondStatus:   metav1.ConditionFalse,
			expectedCondReason:   v1alpha1.ReasonTiKVConfigReadFailed,
			expectedCondContains: "file unavailable",
			expectedEventContain: "Warning ConfigReadFailed",
		},
		{
			desc: "apply failed retries with backoff and clears applied sha",
			tikv: func() *v1alpha1.TiKV {
				kv := newHotReloadTiKV(changedConfig, v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)
				kv.Status.AppliedConfigSHA256 = emptyCfgSHA
				return kv
			}(),
			pod: readyPodForTiKV(cluster, newHotReloadTiKV("", v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)),
			reloadResult: func(string) (*tikvapi.ReloadConfigResult, error) {
				return nil, fmt.Errorf("%w: partial changes applied", tikvapi.ErrApplyFailed)
			},
			expectedStatus:       task.SRetry,
			expectedRequeueAfter: 0,
			expectedCalled:       1,
			expectedAppliedSHA:   "",
			expectedCondPresent:  true,
			expectedCondStatus:   metav1.ConditionFalse,
			expectedCondReason:   v1alpha1.ReasonTiKVConfigApplyFailed,
			expectedCondContains: "partial changes applied",
			expectedEventContain: "Warning ApplyFailed",
		},
		{
			desc: "unsupported waits",
			tikv: func() *v1alpha1.TiKV {
				kv := newHotReloadTiKV(changedConfig, v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)
				kv.Status.AppliedConfigSHA256 = emptyCfgSHA
				return kv
			}(),
			pod: readyPodForTiKV(cluster, newHotReloadTiKV("", v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)),
			reloadResult: func(string) (*tikvapi.ReloadConfigResult, error) {
				return nil, tikvapi.ErrReloadUnsupported
			},
			expectedStatus:       task.SWait,
			expectedCalled:       1,
			expectedAppliedSHA:   emptyCfgSHA,
			expectedCondPresent:  true,
			expectedCondStatus:   metav1.ConditionFalse,
			expectedCondReason:   v1alpha1.ReasonTiKVConfigReloadUnsupported,
			expectedEventContain: "Warning Unsupported",
		},
		{
			desc: "generic error retries with backoff",
			tikv: func() *v1alpha1.TiKV {
				kv := newHotReloadTiKV(changedConfig, v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)
				kv.Status.AppliedConfigSHA256 = emptyCfgSHA
				return kv
			}(),
			pod: readyPodForTiKV(cluster, newHotReloadTiKV("", v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)),
			reloadResult: func(string) (*tikvapi.ReloadConfigResult, error) {
				return nil, stderrors.New("connection refused")
			},
			expectedStatus:       task.SRetry,
			expectedRequeueAfter: 0,
			expectedCalled:       1,
			expectedAppliedSHA:   emptyCfgSHA,
			expectedCondPresent:  true,
			expectedCondStatus:   metav1.ConditionFalse,
			expectedCondReason:   v1alpha1.ReasonTiKVConfigReloadFailed,
			expectedCondContains: "connection refused",
			expectedEventContain: "Warning ReloadFailed",
		},
		{
			desc: "client manager register error retries with backoff",
			tikv: func() *v1alpha1.TiKV {
				kv := newHotReloadTiKV(changedConfig, v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)
				kv.Status.AppliedConfigSHA256 = emptyCfgSHA
				return kv
			}(),
			pod:                  readyPodForTiKV(cluster, newHotReloadTiKV("", v1alpha1.ConfigUpdateStrategyHotReload, metav1alpha1.TiKVConfigHotReload)),
			registerErr:          stderrors.New("missing tls secret"),
			expectedStatus:       task.SRetry,
			expectedRequeueAfter: 0,
			expectedCalled:       0,
			expectedAppliedSHA:   emptyCfgSHA,
			expectedCondPresent:  true,
			expectedCondStatus:   metav1.ConditionFalse,
			expectedCondReason:   v1alpha1.ReasonTiKVConfigReloadFailed,
			expectedCondContains: "missing tls secret",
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
				cluster: cObj.DeepCopy(),
				tikv:    tc.tikv.DeepCopy(),
				pod:     tc.pod.DeepCopy(),
			}
			st.IFeatureGates = stateutil.NewFeatureGates[scope.TiKV](st)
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
			rec := record.NewFakeRecorder(10)
			fc := client.NewFakeClient(st.cluster, st.tikv)

			res, done := task.RunTask(context.Background(), TaskConfigMap(rtx, fc, kvcm, rec))
			assert.False(t, done)
			assert.Equal(t, tc.expectedStatus.String(), res.Status().String(), res.Message())
			if tc.expectedStatus == task.SRetry {
				assert.Equal(t, tc.expectedRequeueAfter, res.RequeueAfter())
			}
			assert.Equal(t, tc.expectedCalled, fakeCli.called)
			assert.Equal(t, tc.expectedAppliedSHA, rtx.TiKV().Status.AppliedConfigSHA256)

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

			cond := meta.FindStatusCondition(rtx.TiKV().Status.Conditions, v1alpha1.CondConfigReloaded)
			if !tc.expectedCondPresent {
				assert.Nil(t, cond)
			} else {
				require.NotNil(t, cond)
				assert.Equal(t, tc.expectedCondStatus, cond.Status)
				assert.Equal(t, tc.expectedCondReason, cond.Reason)
				assert.Equal(t, rtx.TiKV().Generation, cond.ObservedGeneration)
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
