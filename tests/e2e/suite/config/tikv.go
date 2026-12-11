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

package config

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	metav1alpha1 "github.com/pingcap/tidb-operator/api/v2/meta/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/apicall"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
	"github.com/pingcap/tidb-operator/v2/tests/e2e/data"
	"github.com/pingcap/tidb-operator/v2/tests/e2e/framework"
	"github.com/pingcap/tidb-operator/v2/tests/e2e/framework/action"
	"github.com/pingcap/tidb-operator/v2/tests/e2e/framework/desc"
	"github.com/pingcap/tidb-operator/v2/tests/e2e/label"
	"github.com/pingcap/tidb-operator/v2/tests/e2e/utils/waiter"
)

const (
	envPDImage   = "E2E_PD_IMAGE"
	envTiKVImage = "E2E_TIKV_IMAGE"

	tikvBaseNextGenConfig = `[storage]
api-version = 2
enable-ttl = true

[dfs]
prefix = "tikv"
s3-bucket = "local"
s3-endpoint = "http://minio:9000"
s3-key-id = "test12345678"
s3-secret-key = "test12345678"
s3-region = "local"
`
)

type tikvRuntimeConfig struct {
	Log struct {
		Level string `json:"level"`
	} `json:"log"`
	Server struct {
		GRPCConcurrency int `json:"grpc-concurrency"`
	} `json:"server"`
}

var _ = ginkgo.PDescribe("TiKV config hot reload",
	label.TiKV,
	label.P1,
	label.Update,
	label.FeatureHotReload,
	label.KindNextGen,
	func() {
		f := framework.New()
		f.Setup()

		f.Describe(func(o *desc.Options) {
			f.SetupCluster(desc.ClusterPatches(o)...)

			ginkgo.It("hot reloads supported config changes without restarting, blocks invalid and restart-required changes, and recovers by revert or Restart strategy", func(ctx context.Context) {
				const replicas = 3

				f.MustCreateS3(ctx)

				pdPatches := []data.GroupPatch[*v1alpha1.PDGroup]{
					data.WithPDNextGen(),
				}
				if img := os.Getenv(envPDImage); img != "" {
					pdPatches = append(pdPatches, data.WithImage[scope.PDGroup](img))
				}
				pdg := action.MustCreatePD(ctx, f, o, pdPatches...)

				infoCfg := v1alpha1.ConfigFile("log.level = \"info\"\n\n" + tikvBaseNextGenConfig)
				debugCfg := v1alpha1.ConfigFile("log.level = \"debug\"\n\n" + tikvBaseNextGenConfig)
				invalidCfg := v1alpha1.ConfigFile("log.level = \"debug\"\nunknown-field = 123\n\n" + tikvBaseNextGenConfig)

				tikvPatches := []data.GroupPatch[*v1alpha1.TiKVGroup]{
					data.WithTiKVNextGen(),
					data.WithReplicas[scope.TiKVGroup](replicas),
					data.WithHotReloadPolicyForTiKV(),
					data.WithTiKVConfig(infoCfg),
				}
				if img := os.Getenv(envTiKVImage); img != "" {
					tikvPatches = append(tikvPatches, data.WithImage[scope.TiKVGroup](img))
				}
				kvg := action.MustCreateTiKV(ctx, f, o, tikvPatches...)

				f.WaitForPDGroupReady(ctx, pdg)
				f.WaitForTiKVGroupReady(ctx, kvg)

				ginkgo.By("Verifying initial TiKV runtime config")
				initialPods, err := apicall.ListPods[scope.TiKVGroup](ctx, f.Client, kvg)
				f.Must(err)
				gomega.Expect(initialPods).To(gomega.HaveLen(replicas))

				var targetGRPCConcurrency int
				for _, pod := range initialPods {
					cfg := mustGetTiKVRuntimeConfig(ctx, f, pod)
					gomega.Expect(cfg.Log.Level).To(gomega.Equal("info"))
					if targetGRPCConcurrency == 0 {
						targetGRPCConcurrency = cfg.Server.GRPCConcurrency + 1
					}
				}
				gomega.Expect(targetGRPCConcurrency).To(gomega.BeNumerically(">", 0))

				restartRequiredCfg := v1alpha1.ConfigFile(fmt.Sprintf(
					"log.level = \"debug\"\n\n[server]\ngrpc-concurrency = %d\n\n%s",
					targetGRPCConcurrency,
					tikvBaseNextGenConfig,
				))

				// Assert no TiKV pod is restarted across hot reload, invalid config, restart-required, and revert steps.
				noRestartCtx, noRestartCancel := context.WithCancel(ctx)
				noRestartDone := framework.AsyncWaitPodsRollingUpdateOnce[scope.TiKVGroup](noRestartCtx, f, kvg, replicas, true)
				defer func() {
					noRestartCancel()
					<-noRestartDone
				}()

				ginkgo.By("Hot reloading log.level from info to debug without restarting pods")
				action.MustUpdate[scope.TiKVGroup](ctx, f, kvg, data.WithTiKVConfig(debugCfg))
				f.Must(waiter.WaitForObjectCondition[scope.TiKVGroup](
					ctx, f.Client, kvg, v1alpha1.CondSynced, metav1.ConditionTrue, waiter.LongTaskTimeout,
				))
				f.WaitForTiKVGroupReady(ctx, kvg)
				f.Must(waiter.WaitForInstanceListCondition[scope.TiKVGroup](
					ctx, f.Client, kvg,
					v1alpha1.TiKVCondConfigReloaded, metav1.ConditionTrue, waiter.LongTaskTimeout,
					waiter.WithConditionReasons(v1alpha1.ReasonConfigReloaded),
				))

				reloadedPods, err := apicall.ListPods[scope.TiKVGroup](ctx, f.Client, kvg)
				f.Must(err)
				gomega.Expect(reloadedPods).To(gomega.HaveLen(replicas))
				for _, pod := range reloadedPods {
					cfg := mustGetTiKVRuntimeConfig(ctx, f, pod)
					gomega.Expect(cfg.Log.Level).To(gomega.Equal("debug"))
				}

				ginkgo.By("Updating to an invalid config and verifying operator blocks with InvalidConfig without restarting")
				action.MustUpdate[scope.TiKVGroup](ctx, f, kvg, data.WithTiKVConfig(invalidCfg))
				f.Must(waiter.WaitForAnyInstance[scope.TiKVGroup](
					ctx, f.Client, kvg, waiter.LongTaskTimeout,
					waiter.AssertInstanceCondition[scope.TiKV](
						v1alpha1.TiKVCondConfigReloaded, metav1.ConditionFalse,
						waiter.WithConditionReasons(v1alpha1.ReasonConfigInvalid),
					),
					waiter.AssertInstanceCondition[scope.TiKV](v1alpha1.CondSynced, metav1.ConditionFalse),
				))

				ginkgo.By("Updating to a restart-required config and verifying operator blocks with RestartRequired without restarting")
				action.MustUpdate[scope.TiKVGroup](ctx, f, kvg, data.WithTiKVConfig(restartRequiredCfg))
				f.Must(waiter.WaitForAnyInstance[scope.TiKVGroup](
					ctx, f.Client, kvg, waiter.LongTaskTimeout,
					waiter.AssertInstanceCondition[scope.TiKV](
						v1alpha1.TiKVCondConfigReloaded, metav1.ConditionFalse,
						waiter.WithConditionReasons(v1alpha1.ReasonConfigRestartRequired),
						waiter.WithConditionMessageContains("server.grpc-concurrency"),
					),
					waiter.AssertInstanceCondition[scope.TiKV](v1alpha1.CondSynced, metav1.ConditionFalse),
				))

				ginkgo.By("Reverting config back to debugCfg and verifying recovery without restarting")
				action.MustUpdate[scope.TiKVGroup](ctx, f, kvg, data.WithTiKVConfig(debugCfg))
				f.Must(waiter.WaitForObjectCondition[scope.TiKVGroup](
					ctx, f.Client, kvg, v1alpha1.CondSynced, metav1.ConditionTrue, waiter.LongTaskTimeout,
				))
				f.WaitForTiKVGroupReady(ctx, kvg)
				f.Must(waiter.WaitForInstanceListCondition[scope.TiKVGroup](
					ctx, f.Client, kvg,
					v1alpha1.TiKVCondConfigReloaded, metav1.ConditionTrue, waiter.LongTaskTimeout,
					waiter.WithConditionReasons(v1alpha1.ReasonConfigReloaded, v1alpha1.ReasonConfigUnchanged),
				))

				noRestartCancel()
				<-noRestartDone

				ginkgo.By("Re-applying restart-required config, switching updateStrategy.config to Restart, and verifying graceful rolling restart")
				action.MustUpdate[scope.TiKVGroup](ctx, f, kvg, data.WithTiKVConfig(restartRequiredCfg))
				f.Must(waiter.WaitForAnyInstance[scope.TiKVGroup](
					ctx, f.Client, kvg, waiter.LongTaskTimeout,
					waiter.AssertInstanceCondition[scope.TiKV](
						v1alpha1.TiKVCondConfigReloaded, metav1.ConditionFalse,
						waiter.WithConditionReasons(v1alpha1.ReasonConfigRestartRequired),
						waiter.WithConditionMessageContains("server.grpc-concurrency"),
					),
					waiter.AssertInstanceCondition[scope.TiKV](v1alpha1.CondSynced, metav1.ConditionFalse),
				))

				changeTime, err := waiter.MaxPodsCreateTimestamp[scope.TiKVGroup](ctx, f.Client, kvg)
				f.Must(err)

				action.MustUpdate[scope.TiKVGroup](ctx, f, kvg, data.WithTiKVConfigUpdateStrategy(v1alpha1.ConfigUpdateStrategyRestart))

				f.Must(waiter.WaitForPodsRecreated(ctx, f.Client, runtime.FromTiKVGroup(kvg), *changeTime, waiter.LongTaskTimeout))
				f.Must(waiter.WaitForObjectCondition[scope.TiKVGroup](
					ctx, f.Client, kvg, v1alpha1.CondSynced, metav1.ConditionTrue, waiter.LongTaskTimeout,
				))
				f.WaitForTiKVGroupReady(ctx, kvg)
				f.Must(waiter.WaitForInstanceListConditionAbsent[scope.TiKVGroup](
					ctx, f.Client, kvg, v1alpha1.TiKVCondConfigReloaded, waiter.LongTaskTimeout,
				))

				restartedPods, err := apicall.ListPods[scope.TiKVGroup](ctx, f.Client, kvg)
				f.Must(err)
				gomega.Expect(restartedPods).To(gomega.HaveLen(replicas))
				for _, pod := range restartedPods {
					cfg := mustGetTiKVRuntimeConfig(ctx, f, pod)
					gomega.Expect(cfg.Server.GRPCConcurrency).To(gomega.Equal(targetGRPCConcurrency))
				}
			})
		},
			[]desc.Option{
				desc.Features(
					metav1alpha1.TiKVConfigHotReload,
					metav1alpha1.UseTiKVReadyAPI,
				),
			},
		)
	},
)

func mustGetTiKVRuntimeConfig(ctx context.Context, f *framework.Framework, pod *corev1.Pod) *tikvRuntimeConfig {
	ginkgo.GinkgoHelper()
	pfCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	ports := f.PortForwardPod(pfCtx, pod, []string{fmt.Sprintf(":%d", v1alpha1.DefaultTiKVPortStatus)})
	gomega.Expect(ports).To(gomega.HaveLen(1))

	url := fmt.Sprintf("http://127.0.0.1:%d/config", ports[0].Local)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	f.Must(err)

	httpClient := &http.Client{Timeout: 15 * time.Second}
	resp, err := httpClient.Do(req)
	f.Must(err)
	defer resp.Body.Close()

	gomega.Expect(resp.StatusCode).To(gomega.Equal(http.StatusOK))
	var cfg tikvRuntimeConfig
	f.Must(json.NewDecoder(resp.Body).Decode(&cfg))
	return &cfg
}
