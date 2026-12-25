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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega"
	"github.com/pelletier/go-toml/v2"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	metav1alpha1 "github.com/pingcap/tidb-operator/api/v2/meta/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/apicall"
	coreutil "github.com/pingcap/tidb-operator/v2/pkg/apiutil/core/v1alpha1"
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
	KVEngine struct {
		Worker      string `json:"remote-worker-addr"`
		Coprocessor string `json:"remote-coprocessor-addr"`
	} `json:"kvengine"`
	DFS struct {
		Compactor string `json:"remote-compactor-addr"`
	} `json:"dfs"`
	Log struct {
		Level string `json:"level"`
	} `json:"log"`
	Server struct {
		GRPCConcurrency int `json:"grpc-concurrency"`
	} `json:"server"`
}

// TODO: switch from PDescribe to Describe once the default CI TiKV image
// (tikv:dedicated-next-gen) includes the PUT /config/reload endpoint.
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
					cfg, err := getTiKVRuntimeConfig(ctx, f, pod)
					f.Must(err)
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

				// Assert no TiKV pod is restarted across hot reload, invalid config, revert, and restart-required steps.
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
					v1alpha1.CondConfigReloaded, metav1.ConditionTrue, waiter.LongTaskTimeout,
					waiter.WithConditionReasons(v1alpha1.ReasonTiKVConfigReloaded),
				))

				reloadedPods, err := apicall.ListPods[scope.TiKVGroup](ctx, f.Client, kvg)
				f.Must(err)
				gomega.Expect(reloadedPods).To(gomega.HaveLen(replicas))
				for _, pod := range reloadedPods {
					cfg, err := getTiKVRuntimeConfig(ctx, f, pod)
					f.Must(err)
					gomega.Expect(cfg.Log.Level).To(gomega.Equal("debug"))
				}

				ginkgo.By("Updating to an invalid config and verifying operator blocks with InvalidConfig without restarting")
				action.MustUpdate[scope.TiKVGroup](ctx, f, kvg, data.WithTiKVConfig(invalidCfg))
				f.Must(waiter.WaitForAnyInstance[scope.TiKVGroup](
					ctx, f.Client, kvg, waiter.LongTaskTimeout,
					waiter.AssertInstanceCondition[scope.TiKV](
						v1alpha1.CondConfigReloaded, metav1.ConditionFalse,
						waiter.WithConditionReasons(v1alpha1.ReasonTiKVConfigInvalid),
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
					v1alpha1.CondConfigReloaded, metav1.ConditionTrue, waiter.LongTaskTimeout,
					waiter.WithConditionReasons(v1alpha1.ReasonTiKVConfigReloaded),
				))

				ginkgo.By("Updating to a restart-required config and verifying operator blocks with RestartRequired without restarting")
				action.MustUpdate[scope.TiKVGroup](ctx, f, kvg, data.WithTiKVConfig(restartRequiredCfg))
				f.Must(waiter.WaitForAnyInstance[scope.TiKVGroup](
					ctx, f.Client, kvg, waiter.LongTaskTimeout,
					waiter.AssertInstanceCondition[scope.TiKV](
						v1alpha1.CondConfigReloaded, metav1.ConditionFalse,
						waiter.WithConditionReasons(v1alpha1.ReasonTiKVConfigRestartRequired),
						waiter.WithConditionMessageContains("server.grpc-concurrency"),
					),
					waiter.AssertInstanceCondition[scope.TiKV](v1alpha1.CondSynced, metav1.ConditionFalse),
				))

				select {
				case <-noRestartDone:
					ginkgo.Fail("no-restart pod watcher exited before the protected phase completed")
				default:
				}
				noRestartCancel()
				<-noRestartDone

				ginkgo.By("Switching only updateStrategy.config to Restart and verifying graceful rolling restart")
				changeTime, err := waiter.MaxPodsCreateTimestamp[scope.TiKVGroup](ctx, f.Client, kvg)
				f.Must(err)

				action.MustUpdate[scope.TiKVGroup](ctx, f, kvg,
					data.WithTiKVConfigUpdateStrategy(v1alpha1.ConfigUpdateStrategyRestart),
				)

				f.Must(waiter.WaitForPodsRecreated[scope.TiKVGroup](ctx, f.Client, kvg, *changeTime, waiter.LongTaskTimeout))
				f.Must(waiter.WaitForObjectCondition[scope.TiKVGroup](
					ctx, f.Client, kvg, v1alpha1.CondSynced, metav1.ConditionTrue, waiter.LongTaskTimeout,
				))
				f.WaitForTiKVGroupReady(ctx, kvg)
				f.Must(waiter.WaitForInstanceListCondition[scope.TiKVGroup](
					ctx, f.Client, kvg,
					v1alpha1.CondConfigReloaded, metav1.ConditionTrue, waiter.LongTaskTimeout,
					waiter.WithConditionReasons(v1alpha1.ReasonTiKVConfigReloaded),
				))

				restartedPods, err := apicall.ListPods[scope.TiKVGroup](ctx, f.Client, kvg)
				f.Must(err)
				gomega.Expect(restartedPods).To(gomega.HaveLen(replicas))
				for _, pod := range restartedPods {
					cfg, err := getTiKVRuntimeConfig(ctx, f, pod)
					f.Must(err)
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

func getTiKVRuntimeConfig(ctx context.Context, f *framework.Framework, pod *corev1.Pod) (*tikvRuntimeConfig, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	ports, err := f.TryPortForwardPod(ctx, pod, []string{fmt.Sprintf(":%d", v1alpha1.DefaultTiKVPortStatus)})
	if err != nil {
		return nil, err
	}
	if len(ports) != 1 {
		return nil, fmt.Errorf("expected one forwarded port for %s, got %d", pod.Name, len(ports))
	}

	url := fmt.Sprintf("http://127.0.0.1:%d/config", ports[0].Local)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return nil, err
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET /config on %s returned %s", pod.Name, resp.Status)
	}
	var cfg tikvRuntimeConfig
	if err := json.NewDecoder(resp.Body).Decode(&cfg); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// The default next-gen image predates hot reload of dfs.remote-compactor-addr.
var _ = ginkgo.Describe("TiKV worker scale to zero", label.TiKV, label.P1, label.FeatureHotReload, label.KindNextGen, func() {
	image := os.Getenv(envTiKVImage)
	ginkgo.BeforeEach(func() {
		if image == "" {
			ginkgo.Skip("set E2E_TIKV_IMAGE to a next-gen image supporting remote compactor hot reload")
		}
	})
	f := framework.New()
	f.Setup()
	f.Describe(func(o *desc.Options) {
		f.SetupCluster(desc.ClusterPatches(o)...)
		ginkgo.It("removes and restores worker addresses without restarting TiKV", func(ctx context.Context) {
			f.MustCreateS3(ctx)
			pdPatches := []data.GroupPatch[*v1alpha1.PDGroup]{data.WithPDNextGen()}
			if img := os.Getenv(envPDImage); img != "" {
				pdPatches = append(pdPatches, data.WithImage[scope.PDGroup](img))
			}
			pdg := action.MustCreatePD(ctx, f, o, pdPatches...)
			f.WaitForPDGroupReady(ctx, pdg)
			wg := action.MustCreateTiKVWorker(ctx, f, o,
				data.WithTiKVWorkerNextGen(),
				data.WithImage[scope.TiKVWorkerGroup](image),
				data.WithReplicas[scope.TiKVWorkerGroup](0),
			)
			kvg := action.MustCreateTiKV(ctx, f, o,
				data.WithTiKVNextGen(),
				data.WithImage[scope.TiKVGroup](image),
				data.WithReplicas[scope.TiKVGroup](1),
				data.WithHotReloadPolicyForTiKV(),
				data.WithTiKVWorkers(),
			)
			f.WaitForTiKVGroupReady(ctx, kvg)
			pods, err := apicall.ListPods[scope.TiKVGroup](ctx, f.Client, kvg)
			f.Must(err)
			gomega.Expect(pods).To(gomega.HaveLen(1))
			pod := pods[0]
			copr := coreutil.TiKVWorkerCoprocessorURLFromRef(f.Cluster, wg.Name)
			compact := coreutil.TiKVWorkerCompactorURLFromRef(f.Cluster, wg.Name)
			check := func(available bool) {
				ginkgo.GinkgoHelper()
				wantWorker, wantCompactor := "", ""
				if available {
					wantWorker, wantCompactor = copr, compact
				}
				gomega.Eventually(func(g gomega.Gomega) {
					cm, err := apicall.Get[corev1.ConfigMap](ctx, f.Client, pod.Namespace, pod.Name)
					g.Expect(err).NotTo(gomega.HaveOccurred())
					var cfg map[string]map[string]any
					g.Expect(toml.Unmarshal([]byte(cm.Data[v1alpha1.FileNameConfig]), &cfg)).To(gomega.Succeed())
					if available {
						g.Expect(cfg["kvengine"]["remote-worker-addr"]).To(gomega.Equal(copr))
						g.Expect(cfg["kvengine"]["remote-coprocessor-addr"]).To(gomega.Equal(copr))
						g.Expect(cfg["dfs"]["remote-compactor-addr"]).To(gomega.Equal(compact))
					} else {
						g.Expect(cfg["kvengine"]).NotTo(gomega.HaveKey("remote-worker-addr"))
						g.Expect(cfg["kvengine"]).NotTo(gomega.HaveKey("remote-coprocessor-addr"))
						g.Expect(cfg["dfs"]).NotTo(gomega.HaveKey("remote-compactor-addr"))
					}
					runtimeCfg, err := getTiKVRuntimeConfig(ctx, f, pod)
					g.Expect(err).NotTo(gomega.HaveOccurred())
					g.Expect(runtimeCfg.KVEngine.Worker).To(gomega.Equal(wantWorker))
					g.Expect(runtimeCfg.KVEngine.Coprocessor).To(gomega.Equal(wantWorker))
					g.Expect(runtimeCfg.DFS.Compactor).To(gomega.Equal(wantCompactor))
				}).WithContext(ctx).WithTimeout(waiter.LongTaskTimeout).WithPolling(3 * time.Second).Should(gomega.Succeed())
				current, err := apicall.Get[corev1.Pod](ctx, f.Client, pod.Namespace, pod.Name)
				f.Must(err)
				gomega.Expect(current.UID).To(gomega.Equal(pod.UID))
				for _, status := range current.Status.ContainerStatuses {
					gomega.Expect(status.RestartCount).To(gomega.BeZero())
				}
			}
			ginkgo.By("Starting TiKV with no ready workers")
			check(false)
			for _, replicas := range []int32{1, 0, 1} {
				ginkgo.By(fmt.Sprintf("Scaling the worker group to %d", replicas))
				action.MustUpdate[scope.TiKVWorkerGroup](ctx, f, wg, data.WithReplicas[scope.TiKVWorkerGroup](replicas))
				f.Must(waiter.WaitForTiKVWorkersHealthy(ctx, f.Client, wg, waiter.LongTaskTimeout))
				check(replicas > 0)
			}
		})
	}, []desc.Option{desc.Features(metav1alpha1.TiKVConfigHotReload, metav1alpha1.TiKVWorkerScaleToZero, metav1alpha1.UseTiKVReadyAPI)})
})

var _ = ginkgo.Describe("TiKV worker route drain", label.TiKV, label.P1, label.FeatureHotReload, label.KindNextGen, func() {
	image := os.Getenv(envTiKVImage)
	ginkgo.BeforeEach(func() {
		if image == "" {
			ginkgo.Skip("set E2E_TIKV_IMAGE to a next-gen image supporting remote compactor hot reload")
		}
	})
	f := framework.New()
	f.Setup()
	f.Describe(func(o *desc.Options) {
		f.SetupCluster(desc.ClusterPatches(o)...)
		ginkgo.It("drains and confirms the routes before the workers are scaled to zero", func(ctx context.Context) {
			f.MustCreateS3(ctx)
			pdPatches := []data.GroupPatch[*v1alpha1.PDGroup]{data.WithPDNextGen()}
			if img := os.Getenv(envPDImage); img != "" {
				pdPatches = append(pdPatches, data.WithImage[scope.PDGroup](img))
			}
			pdg := action.MustCreatePD(ctx, f, o, pdPatches...)
			f.WaitForPDGroupReady(ctx, pdg)
			wg := action.MustCreateTiKVWorker(ctx, f, o,
				data.WithTiKVWorkerNextGen(),
				data.WithImage[scope.TiKVWorkerGroup](image),
				data.WithReplicas[scope.TiKVWorkerGroup](1),
			)
			kvg := action.MustCreateTiKV(ctx, f, o,
				data.WithTiKVNextGen(),
				data.WithImage[scope.TiKVGroup](image),
				data.WithReplicas[scope.TiKVGroup](1),
				data.WithHotReloadPolicyForTiKV(),
				data.WithTiKVWorkers(),
			)
			f.WaitForTiKVGroupReady(ctx, kvg)
			f.Must(waiter.WaitForTiKVWorkersHealthy(ctx, f.Client, wg, waiter.LongTaskTimeout))
			pods, err := apicall.ListPods[scope.TiKVGroup](ctx, f.Client, kvg)
			f.Must(err)
			gomega.Expect(pods).To(gomega.HaveLen(1))
			pod := pods[0]
			workers, err := apicall.ListPods[scope.TiKVWorkerGroup](ctx, f.Client, wg)
			f.Must(err)
			gomega.Expect(workers).To(gomega.HaveLen(1))
			worker := workers[0]

			// check waits until TiKV runs with the routes (empty token) or has confirmed the drain with the token.
			check := func(token string) {
				ginkgo.GinkgoHelper()
				wantWorker, wantCompactor := "", ""
				if token == "" {
					wantWorker = coreutil.TiKVWorkerCoprocessorURLFromRef(f.Cluster, wg.Name)
					wantCompactor = coreutil.TiKVWorkerCompactorURLFromRef(f.Cluster, wg.Name)
				}
				gomega.Eventually(func(g gomega.Gomega) {
					cm, err := apicall.Get[corev1.ConfigMap](ctx, f.Client, pod.Namespace, pod.Name)
					g.Expect(err).NotTo(gomega.HaveOccurred())
					instances, err := apicall.ListInstances[scope.TiKVGroup](ctx, f.Client, kvg)
					g.Expect(err).NotTo(gomega.HaveOccurred())
					g.Expect(instances).To(gomega.HaveLen(1))
					var want []v1alpha1.RemoteWorkerDrain
					if token != "" {
						sum := sha256.Sum256([]byte(cm.Data[v1alpha1.FileNameConfig]))
						want = []v1alpha1.RemoteWorkerDrain{{
							Group:              wg.Name,
							Token:              token,
							AppliedSHA256:      hex.EncodeToString(sum[:]),
							ObservedGeneration: instances[0].Generation,
						}}
					}
					g.Expect(instances[0].Status.RemoteWorkerDrains).To(gomega.Equal(want))
					runtimeCfg, err := getTiKVRuntimeConfig(ctx, f, pod)
					g.Expect(err).NotTo(gomega.HaveOccurred())
					g.Expect(runtimeCfg.KVEngine.Worker).To(gomega.Equal(wantWorker))
					g.Expect(runtimeCfg.KVEngine.Coprocessor).To(gomega.Equal(wantWorker))
					g.Expect(runtimeCfg.DFS.Compactor).To(gomega.Equal(wantCompactor))
				}).WithContext(ctx).WithTimeout(waiter.LongTaskTimeout).WithPolling(3 * time.Second).Should(gomega.Succeed())
				current, err := apicall.Get[corev1.Pod](ctx, f.Client, pod.Namespace, pod.Name)
				f.Must(err)
				gomega.Expect(current.UID).To(gomega.Equal(pod.UID))
				for _, status := range current.Status.ContainerStatuses {
					gomega.Expect(status.RestartCount).To(gomega.BeZero())
				}
			}
			setIntent := func(token string) {
				ginkgo.GinkgoHelper()
				action.MustUpdate[scope.TiKVWorkerGroup](ctx, f, wg, data.GroupPatchFunc[*v1alpha1.TiKVWorkerGroup](func(obj *v1alpha1.TiKVWorkerGroup) {
					if token == "" {
						delete(obj.Annotations, v1alpha1.AnnoKeyTiKVWorkerRouteDrain)
						return
					}
					if obj.Annotations == nil {
						obj.Annotations = map[string]string{}
					}
					obj.Annotations[v1alpha1.AnnoKeyTiKVWorkerRouteDrain] = token
				}))
			}
			scale := func(replicas int32) {
				ginkgo.GinkgoHelper()
				action.MustUpdate[scope.TiKVWorkerGroup](ctx, f, wg, data.WithReplicas[scope.TiKVWorkerGroup](replicas))
				f.Must(waiter.WaitForTiKVWorkersHealthy(ctx, f.Client, wg, waiter.LongTaskTimeout))
			}

			check("")
			ginkgo.By("Draining the routes while the worker is ready")
			setIntent("first")
			check("first")
			current, err := apicall.Get[corev1.Pod](ctx, f.Client, worker.Namespace, worker.Name)
			f.Must(err)
			gomega.Expect(current.UID).To(gomega.Equal(worker.UID), "the drain intent must not replace the workers")

			ginkgo.By("Aborting the drain")
			setIntent("")
			check("")

			ginkgo.By("Draining again and scaling to zero")
			setIntent("second")
			check("second")
			scale(0)
			check("second")

			ginkgo.By("Waking the workers, then restoring the routes")
			scale(1)
			check("second")
			setIntent("")
			check("")
		})
	}, []desc.Option{desc.Features(metav1alpha1.TiKVConfigHotReload, metav1alpha1.TiKVWorkerRouteDrain, metav1alpha1.UseTiKVReadyAPI)})
})
