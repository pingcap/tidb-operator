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
	"encoding/json"
	"errors"
	"fmt"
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
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	metav1alpha1 "github.com/pingcap/tidb-operator/api/v2/meta/v1alpha1"
	coreutil "github.com/pingcap/tidb-operator/v2/pkg/apiutil/core/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/client"
	tikvcfg "github.com/pingcap/tidb-operator/v2/pkg/configs/tikv"
	"github.com/pingcap/tidb-operator/v2/pkg/features"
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

func readyWorkerGroups(workers TiKVWorkerState) sets.Set[string] {
	available := coreutil.ReadyTiKVWorkerGroups(workers.InstanceSlice())
	ready := sets.New[string]()
	for _, wg := range workers.GroupSlice() {
		if wg.DeletionTimestamp.IsZero() && coreutil.Replicas[scope.TiKVWorkerGroup](wg) > 0 && available.Has(wg.Name) {
			ready.Insert(wg.Name)
		}
	}
	return ready
}

func desiredWorkerAttachments(state State, ready sets.Set[string]) coreutil.WorkerGroupAttachments {
	fg := features.ForObject[scope.TiKV](state.Cluster(), state.Object())
	if !fg.IsEnabled(metav1alpha1.TiKVWorkerScaleToZero) || !fg.IsEnabled(metav1alpha1.TiKVConfigHotReload) {
		return nil
	}
	desired := make(coreutil.WorkerGroupAttachments)
	if state.Object().Spec.RemoteWorkers == nil {
		return desired
	}
	refs := tikvcfg.ResolveWorkerGroups(state.Object().Spec.RemoteWorkers, fg)
	for _, wg := range state.TiKVWorker().GroupSlice() {
		if !refs.Has(wg.Name) {
			continue
		}
		desired[wg.Name] = coreutil.WorkerGroupAttachment{
			UID: wg.UID, Generation: wg.Generation, Attached: ptr.To(ready.Has(wg.Name)),
		}
	}
	return desired
}

// Before publishing routes, protect both the old and the new destinations.
// Until initialization completes, the missing annotation already blocks every drain.
func prepareWorkerAttachments(ctx context.Context, c client.Client, kv *v1alpha1.TiKV, desired coreutil.WorkerGroupAttachments) error {
	if desired == nil {
		return recordWorkerAttachments(ctx, c, kv, nil)
	}
	current := coreutil.ReadWorkerGroupAttachments(kv)
	if current == nil {
		return nil
	}
	for name, group := range desired {
		if *group.Attached {
			current[name] = group
		}
	}
	return recordWorkerAttachments(ctx, c, kv, current)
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
		ready := readyWorkerGroups(state.TiKVWorker())
		if err := cfg.Overlay(state.Cluster(), state.Object(), features.ForObject[scope.TiKV](state.Cluster(), state.Object()), ready); err != nil {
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

		attachments := desiredWorkerAttachments(state, ready)
		if err := prepareWorkerAttachments(ctx, c, state.Object(), attachments); err != nil {
			return task.Fail().With("cannot prepare worker attachments: %v", err)
		}

		expected := newConfigMap(state.Object(), data)
		if e := c.Apply(ctx, expected); e != nil {
			return task.Fail().With("can't create/update cm of tikv: %v", e)
		}

		return syncConfigReload(ctx, c, state, expectedSHA256, attachments, kvcm, cache, recorder)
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

func syncConfigReload(
	ctx context.Context,
	c client.Client,
	state *ReconcileContext,
	expectedSHA256 string,
	attachments coreutil.WorkerGroupAttachments,
	kvcm tikvm.TiKVClientManager,
	cache *ConfigReloadCache,
	recorder []record.EventRecorder,
) task.Result {
	logger := logr.FromContextOrDiscard(ctx)
	tikv := state.Object()

	if skipRes, skip := checkConfigReloadPreconditions(state, cache); skip {
		return skipRes
	}

	// A replacement Pod or container must confirm its own configuration.
	expected := ConfigReloadEntry{
		PodUID:      state.Pod().UID,
		ContainerID: tikvContainerID(state.Pod()),
		SHA256:      expectedSHA256,
	}
	if entry, ok := cache.Get(state.Key()); ok && entry == expected {
		return configReloaded(ctx, c, state, expectedSHA256, attachments)
	}

	// Invalidate cache before attempting reload; only a confirmed 200 response repopulates it.
	cache.Delete(state.Key())

	if !statefulset.IsPodRunningAndReady(state.Pod()) {
		msg := "waiting for tikv pod to be running and ready before hot reloading config"
		if setConfigReloadedCond(tikv, metav1.ConditionFalse, v1alpha1.ReasonTiKVConfigReloadPending, msg) {
			state.SetStatusChanged()
		}
		return task.Wait().With("%s", msg)
	}

	tikvClient, err := getTiKVClient(kvcm, tikv)
	if err != nil {
		logger.Error(err, "failed to get tikv client for config hot reload")
		return recordConfigReloadFailure(state, tikv, recorder, v1alpha1.ReasonTiKVConfigReloadFailed,
			"failed to get tikv client for config hot reload; check operator logs for details", true)
	}

	res, err := tikvClient.ReloadConfig(ctx, expectedSHA256)
	if err != nil {
		return handleConfigReloadError(logger, state, tikv, err, recorder)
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
	return configReloaded(ctx, c, state, expectedSHA256, attachments)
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
	cache *ConfigReloadCache,
) (task.Result, bool) {
	tikv := state.Object()
	if !features.ForObject[scope.TiKV](state.Cluster(), state.Object()).IsEnabled(metav1alpha1.TiKVConfigHotReload) {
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

// Only a confirmed reload (including a matching container and digest in the
// cache) can acknowledge a drain. A skipped reload cannot advance the record.
func configReloaded(
	ctx context.Context, c client.Client, state *ReconcileContext, sha string, attachments coreutil.WorkerGroupAttachments,
) task.Result {
	if err := recordWorkerAttachments(ctx, c, state.Object(), attachments); err != nil {
		return task.Fail().With("cannot record worker attachments: %v", err)
	}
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

func recordWorkerAttachments(
	ctx context.Context, c client.Client, kv *v1alpha1.TiKV, attachments coreutil.WorkerGroupAttachments,
) error {
	const key = coreutil.AnnoKeyWorkerGroupAttachments
	var value string
	if attachments != nil {
		data, err := json.Marshal(attachments)
		if err != nil {
			return err
		}
		value = string(data)
	}
	if kv.Annotations[key] == value {
		return nil
	}
	updated := kv.DeepCopy()
	if value == "" {
		delete(updated.Annotations, key)
	} else {
		metav1.SetMetaDataAnnotation(&updated.ObjectMeta, key, value)
	}
	patch := ctrlclient.MergeFromWithOptions(kv, ctrlclient.MergeFromWithOptimisticLock{})
	if err := c.Patch(ctx, updated, patch); err != nil {
		return err
	}
	// Preserve pending status changes for TaskStatus.
	kv.Annotations, kv.ResourceVersion = updated.Annotations, updated.ResourceVersion
	return nil
}
