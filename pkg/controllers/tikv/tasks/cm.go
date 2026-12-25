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
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/client-go/tools/record"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	metav1alpha1 "github.com/pingcap/tidb-operator/api/v2/meta/v1alpha1"
	coreutil "github.com/pingcap/tidb-operator/v2/pkg/apiutil/core/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/client"
	tikvcfg "github.com/pingcap/tidb-operator/v2/pkg/configs/tikv"
	"github.com/pingcap/tidb-operator/v2/pkg/reloadable"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
	tikvapi "github.com/pingcap/tidb-operator/v2/pkg/tikvapi/v1"
	tikvm "github.com/pingcap/tidb-operator/v2/pkg/timanager/tikv"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/task/v3"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/toml"
	"github.com/pingcap/tidb-operator/v2/third_party/kubernetes/pkg/controller/statefulset"
)

const (
	// maxConfigReloadConditionMessageLen matches the Kubernetes Condition.Message CRD maxLength (32768).
	maxConfigReloadConditionMessageLen = 32768
)

type ConfigReloadEntry struct {
	PodUID      types.UID
	ContainerID string
	SHA256      string
}

func tikvContainerID(pod *corev1.Pod) string {
	for i := range pod.Status.ContainerStatuses {
		status := &pod.Status.ContainerStatuses[i]
		if status.Name == v1alpha1.ContainerNameTiKV {
			return status.ContainerID
		}
	}
	return ""
}

// ConfigReloadCache stores the last confirmed hot-reloaded configuration per TiKV instance
// to avoid redundant PUT /config/reload requests across reconciles.
type ConfigReloadCache struct {
	mu      sync.RWMutex
	entries map[types.NamespacedName]ConfigReloadEntry
}

func NewConfigReloadCache() *ConfigReloadCache {
	return &ConfigReloadCache{
		entries: make(map[types.NamespacedName]ConfigReloadEntry),
	}
}

func (c *ConfigReloadCache) Get(key types.NamespacedName) (ConfigReloadEntry, bool) {
	if c == nil {
		return ConfigReloadEntry{}, false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	entry, ok := c.entries[key]
	return entry, ok
}

func (c *ConfigReloadCache) Set(key types.NamespacedName, entry ConfigReloadEntry) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[types.NamespacedName]ConfigReloadEntry)
	}
	c.entries[key] = entry
}

func (c *ConfigReloadCache) Delete(key types.NamespacedName) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries, key)
}

func TaskConfigMap(
	state *ReconcileContext,
	c client.Client,
	kvcm tikvm.TiKVClientManager,
	cache *ConfigReloadCache,
	recorder ...record.EventRecorder,
) task.Task {
	return task.NameTaskFunc("ConfigMap", func(ctx context.Context) task.Result {
		cfg := tikvcfg.Config{}
		decoder, encoder := toml.Codec[tikvcfg.Config]()
		if err := decoder.Decode([]byte(state.Object().Spec.Config), &cfg); err != nil {
			return task.Fail().With("tikv config cannot be decoded: %v", err)
		}
		ready := coreutil.ReadyTiKVWorkerGroups(state.TiKVWorker().InstanceSlice())
		if err := cfg.Overlay(state.Cluster(), state.Object(), state.FeatureGates(), ready, sets.KeySet(state.DrainingWorkerGroups)); err != nil {
			return task.Fail().With("cannot generate tikv config: %v", err)
		}

		data, err := encoder.Encode(&cfg)
		if err != nil {
			return task.Fail().With("tikv config cannot be encoded: %v", err)
		}

		sum := sha256.Sum256(data)
		expectedSHA256 := hex.EncodeToString(sum[:])

		// Invalidate any stale cached digest before applying ConfigMap so a subsequent
		// container restart or config rollback cannot match an outdated entry.
		if entry, ok := cache.Get(state.Key()); ok && entry.SHA256 != expectedSHA256 {
			cache.Delete(state.Key())
		}

		expected := newConfigMap(state.Object(), data)
		if e := c.Apply(ctx, expected); e != nil {
			return task.Fail().With("can't create/update cm of tikv: %v", e)
		}

		// The failures above keep the recorded drains: they leave the ConfigMap as it was, or change
		// it so that the recorded digest no longer matches.
		res, confirmed := syncConfigReload(ctx, state, expectedSHA256, kvcm, cache, recorder)
		var drains []v1alpha1.RemoteWorkerDrain
		if confirmed {
			drains = remoteWorkerDrains(state, expectedSHA256)
		}
		setRemoteWorkerDrains(state, drains)
		return res
	})
}

func newConfigMap(tikv *v1alpha1.TiKV, data []byte) *corev1.ConfigMap {
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      coreutil.PodName[scope.TiKV](tikv),
			Namespace: tikv.Namespace,
			Labels:    coreutil.ConfigMapLabels[scope.TiKV](tikv),
			OwnerReferences: []metav1.OwnerReference{
				*metav1.NewControllerRef(tikv, v1alpha1.SchemeGroupVersion.WithKind("TiKV")),
			},
		},
		Data: map[string]string{
			v1alpha1.FileNameConfig: string(data),
		},
	}
}

// TaskClearRemoteWorkerDrains drops all drain confirmations. Use it where TaskConfigMap is not reached.
func TaskClearRemoteWorkerDrains(state *ReconcileContext) task.Task {
	return task.NameTaskFunc("ClearRemoteWorkerDrains", func(context.Context) task.Result {
		setRemoteWorkerDrains(state, nil)
		return task.Complete().With("remote worker drains are cleared")
	})
}

// remoteWorkerDrains returns the drains proven by a confirmed config: the draining groups that
// this TiKV would use otherwise.
func remoteWorkerDrains(state *ReconcileContext, sha string) []v1alpha1.RemoteWorkerDrain {
	tikv := state.Object()
	if tikv.Spec.RemoteWorkers == nil || !state.FeatureGates().Enabled(metav1alpha1.TiKVWorkerRouteDrain) {
		return nil
	}
	groups := tikvcfg.ResolveWorkerGroups(tikv.Spec.RemoteWorkers, state.FeatureGates())
	var drains []v1alpha1.RemoteWorkerDrain
	for _, group := range sets.List(sets.KeySet(state.DrainingWorkerGroups)) {
		if !groups.Uses(group) {
			continue
		}
		drains = append(drains, v1alpha1.RemoteWorkerDrain{
			Group:              group,
			Token:              state.DrainingWorkerGroups[group],
			AppliedSHA256:      sha,
			ObservedGeneration: tikv.Generation,
		})
	}
	return drains
}

func setRemoteWorkerDrains(state *ReconcileContext, drains []v1alpha1.RemoteWorkerDrain) {
	status := &state.Object().Status
	if !slices.Equal(status.RemoteWorkerDrains, drains) {
		status.RemoteWorkerDrains = drains
		state.SetStatusChanged()
	}
}

// syncConfigReload also reports whether the running TiKV has confirmed the expected config.
func syncConfigReload(
	ctx context.Context,
	state *ReconcileContext,
	expectedSHA256 string,
	kvcm tikvm.TiKVClientManager,
	cache *ConfigReloadCache,
	recorder []record.EventRecorder,
) (task.Result, bool) {
	logger := logr.FromContextOrDiscard(ctx)
	tikv := state.Object()

	if skipRes, skip := checkConfigReloadPreconditions(state, tikv, cache); skip {
		return skipRes, false
	}

	// A replacement Pod or container must confirm its own configuration.
	expected := ConfigReloadEntry{
		PodUID:      state.Pod().UID,
		ContainerID: tikvContainerID(state.Pod()),
		SHA256:      expectedSHA256,
	}
	if entry, ok := cache.Get(state.Key()); ok && entry == expected {
		return configReloaded(state, expectedSHA256), true
	}

	// Invalidate cache before attempting reload; only a confirmed 200 response repopulates it.
	cache.Delete(state.Key())

	if !statefulset.IsPodRunningAndReady(state.Pod()) {
		msg := "waiting for tikv pod to be running and ready before hot reloading config"
		if setConfigReloadedCond(tikv, metav1.ConditionFalse, v1alpha1.ReasonTiKVConfigReloadPending, msg) {
			state.SetStatusChanged()
		}
		return task.Wait().With("%s", msg), false
	}

	tikvClient, err := getTiKVClient(kvcm, tikv)
	if err != nil {
		logger.Error(err, "failed to get tikv client for config hot reload")
		return recordConfigReloadFailure(state, tikv, recorder, v1alpha1.ReasonTiKVConfigReloadFailed,
			"failed to get tikv client for config hot reload; check operator logs for details", true), false
	}

	res, err := tikvClient.ReloadConfig(ctx, expectedSHA256)
	if err != nil {
		return handleConfigReloadError(logger, state, tikv, err, recorder), false
	}

	// ReloadConfig verifies the applied digest before returning success.
	cache.Set(state.Key(), expected)
	logger.Info("tikv config hot reload succeeded",
		"appliedSHA256", res.AppliedSHA256,
		"changedFields", res.ChangedFields,
		"overriddenFields", res.OverriddenFields,
	)
	if len(res.ChangedFields) > 0 || len(res.OverriddenFields) > 0 {
		recordConfigReloadEvent(recorder, tikv, corev1.EventTypeNormal, v1alpha1.ReasonTiKVConfigReloaded, formatReloadEvent(res))
	}
	return configReloaded(state, expectedSHA256), true
}

func getTiKVClient(kvcm tikvm.TiKVClientManager, tikv *v1alpha1.TiKV) (tikvapi.TiKVClient, error) {
	if kvcm == nil {
		return nil, errors.New("tikv client manager is not configured")
	}
	if err := kvcm.Register(tikv); err != nil {
		return nil, err
	}
	tikvClient, ok := kvcm.Get(tikvm.Key(tikv))
	if !ok {
		return nil, errors.New("tikv client is not registered")
	}
	return tikvClient, nil
}

func checkConfigReloadPreconditions(
	state *ReconcileContext,
	tikv *v1alpha1.TiKV,
	cache *ConfigReloadCache,
) (task.Result, bool) {
	if !state.FeatureGates().Enabled(metav1alpha1.TiKVConfigHotReload) {
		cache.Delete(state.Key())
		if clearConfigReloadCond(tikv) {
			state.SetStatusChanged()
		}
		return task.Complete().With("cm is synced"), true
	}

	pod := state.Pod()
	if pod == nil {
		cache.Delete(state.Key())
		if clearConfigReloadCond(tikv) {
			state.SetStatusChanged()
		}
		return task.Complete().With("cm is synced; pod does not exist yet"), true
	}

	if !pod.GetDeletionTimestamp().IsZero() || state.IsPodTerminating() {
		cache.Delete(state.Key())
		return task.Complete().With("cm is synced; pod is terminating, skip config reload"), true
	}

	// Use the same recreation decision as TaskPod. A switch to Restart alone
	// can leave the Pod running with a reload still awaiting confirmation.
	if !reloadable.CheckTiKVPod(tikv, pod) {
		cache.Delete(state.Key())
		return task.Complete().With("cm is synced; pod requires recreation, skip config reload"), true
	}

	return nil, false
}

func configReloaded(state *ReconcileContext, sha string) task.Result {
	msg := fmt.Sprintf("tikv config applied (applied_sha256=%s)", sha)
	if setConfigReloadedCond(state.Object(), metav1.ConditionTrue, v1alpha1.ReasonTiKVConfigReloaded, msg) {
		state.SetStatusChanged()
	}
	return task.Complete().With("%s", msg)
}

func handleConfigReloadError(
	logger logr.Logger,
	state *ReconcileContext,
	tikv *v1alpha1.TiKV,
	err error,
	recorder []record.EventRecorder,
) task.Result {
	switch {
	case errors.Is(err, tikvapi.ErrConfigContentMismatch):
		msg := fmt.Sprintf("waiting for mounted config to sync: %v", err)
		if setConfigReloadedCond(tikv, metav1.ConditionFalse, v1alpha1.ReasonTiKVConfigContentMismatch, msg) {
			state.SetStatusChanged()
		}
		return task.Retry(defaultTaskWaitDuration).With("%s", msg)
	case errors.Is(err, tikvapi.ErrInvalidConfig):
		return recordConfigReloadFailure(state, tikv, recorder, v1alpha1.ReasonTiKVConfigInvalid,
			fmt.Sprintf("tikv rejected invalid config: %v", err), false)
	case errors.Is(err, tikvapi.ErrInvalidRequest):
		return recordConfigReloadFailure(state, tikv, recorder, v1alpha1.ReasonTiKVConfigInvalidRequest,
			fmt.Sprintf("tikv rejected config reload request: %v", err), false)
	case errors.Is(err, tikvapi.ErrRestartRequired):
		return recordConfigReloadFailure(state, tikv, recorder, v1alpha1.ReasonTiKVConfigRestartRequired,
			fmt.Sprintf("config changes require restart; revert config or switch updateStrategy.config to Restart: %v", err), false)
	case errors.Is(err, tikvapi.ErrRuntimeStateUncertain):
		return recordConfigReloadFailure(state, tikv, recorder, v1alpha1.ReasonTiKVConfigRuntimeStateUncertain,
			fmt.Sprintf("tikv runtime state is uncertain; restart or proven reconciliation required: %v", err), true)
	case errors.Is(err, tikvapi.ErrConfigReadFailed):
		return recordConfigReloadFailure(state, tikv, recorder, v1alpha1.ReasonTiKVConfigReadFailed,
			fmt.Sprintf("tikv failed to read config file: %v", err), true)
	case errors.Is(err, tikvapi.ErrApplyFailed):
		return recordConfigReloadFailure(state, tikv, recorder, v1alpha1.ReasonTiKVConfigApplyFailed,
			fmt.Sprintf("tikv failed to apply config changes; partial changes are possible: %v", err), true)
	case errors.Is(err, tikvapi.ErrReloadUnsupported):
		return recordConfigReloadFailure(state, tikv, recorder, v1alpha1.ReasonTiKVConfigReloadUnsupported,
			fmt.Sprintf("tikv does not support config hot reload: %v", err), false)
	default:
		// Keep the condition message stable across retries so dynamic transport details
		// (e.g. ephemeral local ports) do not churn status updates and bypass rate-limit backoff.
		logger.Error(err, "failed to reload tikv config")
		return recordConfigReloadFailure(state, tikv, recorder, v1alpha1.ReasonTiKVConfigReloadFailed,
			"failed to reload tikv config; check operator logs for details", true)
	}
}

func recordConfigReloadFailure(
	state *ReconcileContext,
	tikv *v1alpha1.TiKV,
	recorder []record.EventRecorder,
	reason, msg string,
	retry bool,
) task.Result {
	if setConfigReloadedCond(tikv, metav1.ConditionFalse, reason, msg) {
		state.SetStatusChanged()
		recordConfigReloadEvent(recorder, tikv, corev1.EventTypeWarning, reason, msg)
	}
	if retry {
		return task.Retry(0).With("%s", msg)
	}
	return task.Wait().With("%s", msg)
}

func formatReloadEvent(res *tikvapi.ReloadConfigResult) string {
	parts := []string{fmt.Sprintf("tikv config applied (applied_sha256=%s)", res.AppliedSHA256)}
	if len(res.ChangedFields) > 0 {
		parts = append(parts, fmt.Sprintf("changed_fields=[%s]", strings.Join(res.ChangedFields, ", ")))
	}
	if len(res.OverriddenFields) > 0 {
		overridden := make([]string, 0, len(res.OverriddenFields))
		for _, f := range res.OverriddenFields {
			if f.Source != "" {
				overridden = append(overridden, fmt.Sprintf("%s(%s)", f.Field, f.Source))
			} else {
				overridden = append(overridden, f.Field)
			}
		}
		parts = append(parts, fmt.Sprintf("overridden_fields=[%s]", strings.Join(overridden, ", ")))
	}
	return strings.Join(parts, "; ")
}

func setConfigReloadedCond(tikv *v1alpha1.TiKV, status metav1.ConditionStatus, reason, msg string) bool {
	return meta.SetStatusCondition(&tikv.Status.Conditions, metav1.Condition{
		Type:               v1alpha1.CondConfigReloaded,
		Status:             status,
		ObservedGeneration: tikv.Generation,
		Reason:             reason,
		Message:            truncateConditionMessage(msg, maxConfigReloadConditionMessageLen),
	})
}

func truncateConditionMessage(msg string, maxRunes int) string {
	const suffix = "..."
	if utf8.RuneCountInString(msg) <= maxRunes {
		return msg
	}
	if maxRunes <= len(suffix) {
		return suffix[:maxRunes]
	}
	limit := maxRunes - len(suffix)
	count := 0
	for i := range msg {
		if count == limit {
			return msg[:i] + suffix
		}
		count++
	}
	return msg
}

func clearConfigReloadCond(tikv *v1alpha1.TiKV) bool {
	return meta.RemoveStatusCondition(&tikv.Status.Conditions, v1alpha1.CondConfigReloaded)
}

func recordConfigReloadEvent(recorders []record.EventRecorder, tikv *v1alpha1.TiKV, eventType, reason, msg string) {
	if len(recorders) == 0 || recorders[0] == nil {
		return
	}
	recorders[0].Event(tikv, eventType, reason, msg)
}
