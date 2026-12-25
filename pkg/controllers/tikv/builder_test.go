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
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	metav1alpha1 "github.com/pingcap/tidb-operator/api/v2/meta/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/client"
	"github.com/pingcap/tidb-operator/v2/pkg/controllers/tikv/tasks"
	"github.com/pingcap/tidb-operator/v2/pkg/reloadable"
	tikvapi "github.com/pingcap/tidb-operator/v2/pkg/tikvapi/v1"
	"github.com/pingcap/tidb-operator/v2/pkg/timanager"
	pdv1 "github.com/pingcap/tidb-operator/v2/pkg/timanager/apis/pd/v1"
	pdm "github.com/pingcap/tidb-operator/v2/pkg/timanager/pd"
	tikvm "github.com/pingcap/tidb-operator/v2/pkg/timanager/tikv"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/tracker"
	"github.com/pingcap/tidb-operator/v2/pkg/volumes"
)

func TestSuspendedWithoutPDClient(t *testing.T) {
	cluster := &v1alpha1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "test", Namespace: "default", Generation: 1}}
	cluster.Spec.SuspendAction = &v1alpha1.SuspendAction{SuspendCompute: true}
	cluster.Status.PD = "http://pd:2379"
	instance := &v1alpha1.TiKV{ObjectMeta: metav1.ObjectMeta{Name: "instance-abc", Namespace: "default", Generation: 1}}
	instance.OwnerReferences = []metav1.OwnerReference{{APIVersion: v1alpha1.SchemeGroupVersion.String(), Kind: "TiKVGroup", Name: "group", Controller: ptr.To(true)}}
	instance.Spec.Cluster.Name = cluster.Name
	instance.Spec.Offline = ptr.To(true)
	offline := metav1.Condition{
		Type: v1alpha1.StoreOfflinedConditionType, Status: metav1.ConditionFalse,
		Reason: v1alpha1.ReasonOfflineProcessing, ObservedGeneration: 1,
	}
	instance.Status.Conditions = []metav1.Condition{offline}
	instance.Status.State = v1alpha1.StoreStateRemoving
	instance.Status.RemoteWorkerDrains = []v1alpha1.RemoteWorkerDrain{{Group: "worker", Token: "a", AppliedSHA256: "sha", ObservedGeneration: 1}}
	c := client.NewFakeClient(cluster, instance)
	r := &Reconciler{Client: c, PDClientManager: pdm.NewPDClientManager(logr.Discard(), c), Tracker: tracker.New().Tracker("tikv")}
	key := client.ObjectKeyFromObject(instance)
	// A stopped client is absent from the manager. Reconcile twice to also catch
	// deletion driven by an incorrectly reported Offlined condition.
	for range 2 {
		result, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: key})
		require.NoError(t, err)
		assert.Zero(t, result.RequeueAfter, "completed suspension must not retry for a missing client")
		assert.False(t, result.Requeue)
		var got v1alpha1.TiKV
		require.NoError(t, c.Get(t.Context(), key, &got))
		assert.True(t, got.DeletionTimestamp.IsZero(), "missing PD state must not cause Instance deletion")
		assert.Equal(t, &offline, meta.FindStatusCondition(got.Status.Conditions, v1alpha1.StoreOfflinedConditionType))
		assert.True(t, meta.IsStatusConditionTrue(got.Status.Conditions, v1alpha1.CondSuspended))
		assert.Empty(t, got.Status.RemoteWorkerDrains, "a suspended TiKV confirms no drain")
	}
}

func TestObjectIsDeletingAndStoreIsOfflined(t *testing.T) {
	for _, tt := range []struct {
		name      string
		deleting  bool
		condition metav1.ConditionStatus
		removed   bool
		expected  bool
	}{
		{name: "not deleting", condition: metav1.ConditionTrue},
		{name: "removed without condition", deleting: true, removed: true},
		{name: "removed with false condition", deleting: true, removed: true, condition: metav1.ConditionFalse},
		{name: "persisted offlined", deleting: true, condition: metav1.ConditionTrue, expected: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			kv := &v1alpha1.TiKV{}
			if tt.deleting {
				kv.DeletionTimestamp = ptr.To(metav1.Now())
			}
			if tt.condition != "" {
				kv.Status.Conditions = []metav1.Condition{{Type: v1alpha1.StoreOfflinedConditionType, Status: tt.condition}}
			}
			st := tasks.NewState(client.ObjectKeyFromObject(kv))
			st.SetObject(kv)
			ctx := &tasks.ReconcileContext{State: st}
			if tt.removed {
				st.SetStoreState(pdv1.NodeStateRemoved)
				ctx.PDSynced = true
			}
			assert.Equal(t, tt.expected, ObjectIsDeletingAndStoreIsOfflined(ctx).Satisfy())
		})
	}
}

type stubReloadTiKVClient struct {
	fn func(ctx context.Context, expectedSHA256 string) (*tikvapi.ReloadConfigResult, error)
}

func (*stubReloadTiKVClient) GetLeaderCount() (int, error) {
	return 0, nil
}

func (s *stubReloadTiKVClient) ReloadConfig(ctx context.Context, expectedSHA256 string) (*tikvapi.ReloadConfigResult, error) {
	return s.fn(ctx, expectedSHA256)
}

func TestConfigHotReloadReconcileFlow(t *testing.T) {
	cluster := &v1alpha1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: "tc", Namespace: "default", Generation: 1},
		Spec: v1alpha1.ClusterSpec{
			FeatureGates: []metav1alpha1.FeatureGate{
				{Name: metav1alpha1.TiKVConfigHotReload},
			},
		},
		Status: v1alpha1.ClusterStatus{PD: "http://pd:2379"},
	}
	instance := &v1alpha1.TiKV{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "kvg-abc",
			Namespace:  "default",
			Generation: 1,
			Labels: map[string]string{
				v1alpha1.LabelKeyGroup:                "kvg",
				v1alpha1.LabelKeyInstanceRevisionHash: "rev1",
			},
			Finalizers: []string{metav1alpha1.Finalizer},
		},
		Spec: v1alpha1.TiKVSpec{
			Cluster:   v1alpha1.ClusterReference{Name: cluster.Name},
			Features:  []metav1alpha1.Feature{metav1alpha1.TiKVConfigHotReload},
			Subdomain: "kvg-tikv-peer",
			TiKVTemplateSpec: v1alpha1.TiKVTemplateSpec{
				Version: "v9.0.0",
				Config:  `log.level = "info"`,
				UpdateStrategy: v1alpha1.UpdateStrategy{
					Config: v1alpha1.ConfigUpdateStrategyHotReload,
				},
			},
		},
	}

	var reloadResult *tikvapi.ReloadConfigResult
	var reloadErr error
	var reloadCalls int
	var lastRequestedSHA string

	kvcm := timanager.NewManagerBuilder[*v1alpha1.TiKV, tikvapi.TiKVClient, tikvapi.TiKVClient]().
		WithLogger(logr.Discard()).
		WithNewUnderlayClientFunc(func(*v1alpha1.TiKV) (tikvapi.TiKVClient, error) {
			return &stubReloadTiKVClient{
				fn: func(_ context.Context, expectedSHA256 string) (*tikvapi.ReloadConfigResult, error) {
					reloadCalls++
					lastRequestedSHA = expectedSHA256
					return reloadResult, reloadErr
				},
			}, nil
		}).
		WithNewClientFunc(tikvm.NewClient).
		WithCacheKeysFunc(tikvm.CacheKeys).
		Build()

	c := client.NewFakeClient(cluster, instance)
	reloadCache := tasks.NewConfigReloadCache()
	r := &Reconciler{
		Client:                c,
		EventRecorder:         record.NewFakeRecorder(20),
		PDClientManager:       pdm.NewPDClientManager(logr.Discard(), c),
		TiKVClientManager:     kvcm,
		ConfigReloadCache:     reloadCache,
		VolumeModifierFactory: volumes.NewModifierFactory(logr.Discard(), c),
		Tracker:               tracker.New().Tracker("tikv"),
	}

	key := client.ObjectKeyFromObject(instance)
	// Step 1: initial reconcile creates ConfigMap and Pod without calling /config/reload.
	_, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: key})
	require.NoError(t, err)
	assert.Zero(t, reloadCalls, "initial pod creation should not call /config/reload")

	var cm corev1.ConfigMap
	podKey := client.ObjectKey{Namespace: "default", Name: "kvg-tikv-abc"}
	require.NoError(t, c.Get(t.Context(), podKey, &cm))
	sum1 := sha256.Sum256([]byte(cm.Data[v1alpha1.FileNameConfig]))
	sha1 := hex.EncodeToString(sum1[:])

	var pod corev1.Pod
	require.NoError(t, c.Get(t.Context(), podKey, &pod))
	assert.Equal(t, "rev1", pod.Labels[v1alpha1.LabelKeyInstanceRevisionHash])

	// Mark pod Running and Ready; first reconcile probes TiKV and records applied sha1.
	pod.Status.Phase = corev1.PodRunning
	pod.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	require.NoError(t, c.Status().Update(t.Context(), &pod))

	reloadResult = &tikvapi.ReloadConfigResult{
		AppliedSHA256: sha1,
	}
	reloadErr = nil
	_, err = r.Reconcile(t.Context(), ctrl.Request{NamespacedName: key})
	require.NoError(t, err)
	assert.Equal(t, 1, reloadCalls, "first ready reconcile must confirm applied sha1")
	assert.Equal(t, sha1, lastRequestedSHA)

	var latest v1alpha1.TiKV
	require.NoError(t, c.Get(t.Context(), key, &latest))
	cachedEntry, cached := reloadCache.Get(key)
	require.True(t, cached)
	assert.Equal(t, sha1, cachedEntry.SHA256)

	// Fake client's Apply clears Pod.Status; restore Running/Ready as kubelet preserves it in real clusters.
	require.NoError(t, c.Get(t.Context(), podKey, &pod))
	pod.Status.Phase = corev1.PodRunning
	pod.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	require.NoError(t, c.Status().Update(t.Context(), &pod))

	// Steady state after applied sha1 is recorded makes no extra HTTP call.
	_, err = r.Reconcile(t.Context(), ctrl.Request{NamespacedName: key})
	require.NoError(t, err)
	assert.Equal(t, 1, reloadCalls, "matching applied sha1 must not call /config/reload again")

	// Restore Running/Ready after in-place pod apply.
	require.NoError(t, c.Get(t.Context(), podKey, &pod))
	pod.Status.Phase = corev1.PodRunning
	pod.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	require.NoError(t, c.Status().Update(t.Context(), &pod))

	// Step 2: update config to rev2; TiKV initially returns config content mismatch (ConfigMap not synced yet).
	require.NoError(t, c.Get(t.Context(), key, &latest))
	latest.Generation = 2
	latest.Labels[v1alpha1.LabelKeyInstanceRevisionHash] = "rev2"
	latest.Spec.Config = `log.level = "debug"`
	require.NoError(t, c.Update(t.Context(), &latest))

	reloadResult = nil
	reloadErr = &tikvapi.ConfigContentMismatchError{
		ExpectedSHA256: "pending",
		ObservedSHA256: sha1,
	}
	res, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: key})
	require.NoError(t, err)
	assert.Positive(t, res.RequeueAfter, "content mismatch must trigger retry")
	assert.Equal(t, 2, reloadCalls)

	require.NoError(t, c.Get(t.Context(), podKey, &cm))
	sum2 := sha256.Sum256([]byte(cm.Data[v1alpha1.FileNameConfig]))
	sha2 := hex.EncodeToString(sum2[:])
	assert.Equal(t, sha2, lastRequestedSHA)

	require.NoError(t, c.Get(t.Context(), podKey, &pod))
	assert.Equal(t, "rev2", pod.Labels[v1alpha1.LabelKeyInstanceRevisionHash], "TaskPod still applies pod in place")
	last, ok := reloadable.LastTiKVTemplate(&pod)
	require.True(t, ok)
	assert.Equal(t, instance.Spec.Config, last.Spec.Config, "pending reload must preserve the previous config")

	require.NoError(t, c.Get(t.Context(), key, &latest))
	_, cached = reloadCache.Get(key)
	assert.False(t, cached, "cache must be invalidated before attempting reload")
	cond := meta.FindStatusCondition(latest.Status.Conditions, v1alpha1.CondConfigReloaded)
	require.NotNil(t, cond)
	assert.Equal(t, metav1.ConditionFalse, cond.Status)
	assert.Equal(t, v1alpha1.ReasonTiKVConfigContentMismatch, cond.Reason)
	synced := meta.FindStatusCondition(latest.Status.Conditions, v1alpha1.CondSynced)
	require.NotNil(t, synced)
	assert.Equal(t, metav1.ConditionFalse, synced.Status)
	assert.Equal(t, v1alpha1.ReasonConfigNotReloaded, synced.Reason)

	// Fake client's Apply clears Pod.Status; restore Running/Ready before Step 3.
	pod.Status.Phase = corev1.PodRunning
	pod.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	require.NoError(t, c.Status().Update(t.Context(), &pod))

	// Step 3: kubelet syncs ConfigMap; TiKV returns reloaded result.
	reloadResult = &tikvapi.ReloadConfigResult{
		AppliedSHA256: sha2,
		ChangedFields: []string{"log.level"},
	}
	reloadErr = nil
	res, err = r.Reconcile(t.Context(), ctrl.Request{NamespacedName: key})
	require.NoError(t, err)
	assert.Equal(t, 3, reloadCalls)

	require.NoError(t, c.Get(t.Context(), podKey, &pod))
	assert.Equal(t, "rev2", pod.Labels[v1alpha1.LabelKeyInstanceRevisionHash])
	last, ok = reloadable.LastTiKVTemplate(&pod)
	require.True(t, ok)
	assert.Equal(t, latest.Spec.Config, last.Spec.Config, "confirmed reload advances the config")

	require.NoError(t, c.Get(t.Context(), key, &latest))
	cachedEntry, cached = reloadCache.Get(key)
	require.True(t, cached)
	assert.Equal(t, sha2, cachedEntry.SHA256)
	cond = meta.FindStatusCondition(latest.Status.Conditions, v1alpha1.CondConfigReloaded)
	require.NotNil(t, cond)
	assert.Equal(t, metav1.ConditionTrue, cond.Status)
	assert.Equal(t, v1alpha1.ReasonTiKVConfigReloaded, cond.Reason)
	synced = meta.FindStatusCondition(latest.Status.Conditions, v1alpha1.CondSynced)
	require.NotNil(t, synced)
	assert.Equal(t, metav1.ConditionTrue, synced.Status)

	// Fake client's Apply clears Pod.Status; restore Running/Ready as kubelet preserves it in real clusters.
	pod.Status.Phase = corev1.PodRunning
	pod.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	require.NoError(t, c.Status().Update(t.Context(), &pod))

	// Step 4: another reconcile with same config makes no extra HTTP call.
	_, err = r.Reconcile(t.Context(), ctrl.Request{NamespacedName: key})
	require.NoError(t, err)
	assert.Equal(t, 3, reloadCalls, "steady state must not call /config/reload again")

	// Step 5: update to non-reloadable config -> restart required blocks without deleting pod.
	latest.Generation = 3
	latest.Labels[v1alpha1.LabelKeyInstanceRevisionHash] = "rev3"
	latest.Spec.Config = "[server]\ngrpc-concurrency = 8\n"
	require.NoError(t, c.Update(t.Context(), &latest))

	reloadResult = nil
	reloadErr = &tikvapi.RestartRequiredError{
		Fields: []string{"server.grpc-concurrency"},
	}
	res, err = r.Reconcile(t.Context(), ctrl.Request{NamespacedName: key})
	require.NoError(t, err)
	assert.Equal(t, 4, reloadCalls)

	require.NoError(t, c.Get(t.Context(), podKey, &pod))
	assert.True(t, pod.DeletionTimestamp.IsZero(), "restart required must NOT auto-restart pod")
	assert.Equal(t, "rev3", pod.Labels[v1alpha1.LabelKeyInstanceRevisionHash])
	last, ok = reloadable.LastTiKVTemplate(&pod)
	require.True(t, ok)
	assert.Equal(t, v1alpha1.ConfigFile(`log.level = "debug"`), last.Spec.Config)
	restart := latest.DeepCopy()
	restart.Spec.UpdateStrategy.Config = v1alpha1.ConfigUpdateStrategyRestart
	assert.False(t, reloadable.CheckTiKVPod(restart, &pod), "switching only the strategy must trigger recreation")

	require.NoError(t, c.Get(t.Context(), key, &latest))
	_, cached = reloadCache.Get(key)
	assert.False(t, cached, "restart required must leave cache invalidated")
	cond = meta.FindStatusCondition(latest.Status.Conditions, v1alpha1.CondConfigReloaded)
	require.NotNil(t, cond)
	assert.Equal(t, metav1.ConditionFalse, cond.Status)
	assert.Equal(t, v1alpha1.ReasonTiKVConfigRestartRequired, cond.Reason)
	assert.Contains(t, cond.Message, "server.grpc-concurrency")
	synced = meta.FindStatusCondition(latest.Status.Conditions, v1alpha1.CondSynced)
	require.NotNil(t, synced)
	assert.Equal(t, metav1.ConditionFalse, synced.Status)
	assert.Equal(t, v1alpha1.ReasonConfigNotReloaded, synced.Reason)
	_ = res

	// Restore Running/Ready after in-place pod apply before Step 5b.
	pod.Status.Phase = corev1.PodRunning
	pod.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	require.NoError(t, c.Status().Update(t.Context(), &pod))

	// Step 5b: runtime_state_uncertain clears applied sha and keeps Synced=False without restarting pod.
	reloadResult = nil
	reloadErr = tikvapi.ErrRuntimeStateUncertain
	_, err = r.Reconcile(t.Context(), ctrl.Request{NamespacedName: key})
	require.NoError(t, err)
	assert.Equal(t, 5, reloadCalls)

	require.NoError(t, c.Get(t.Context(), podKey, &pod))
	assert.True(t, pod.DeletionTimestamp.IsZero(), "runtime_state_uncertain must NOT auto-restart pod")

	require.NoError(t, c.Get(t.Context(), key, &latest))
	_, cached = reloadCache.Get(key)
	assert.False(t, cached, "runtime_state_uncertain must leave cache invalidated")
	cond = meta.FindStatusCondition(latest.Status.Conditions, v1alpha1.CondConfigReloaded)
	require.NotNil(t, cond)
	assert.Equal(t, metav1.ConditionFalse, cond.Status)
	assert.Equal(t, v1alpha1.ReasonTiKVConfigRuntimeStateUncertain, cond.Reason)
	synced = meta.FindStatusCondition(latest.Status.Conditions, v1alpha1.CondSynced)
	require.NotNil(t, synced)
	assert.Equal(t, metav1.ConditionFalse, synced.Status)
	assert.Equal(t, v1alpha1.ReasonConfigNotReloaded, synced.Reason)

	// Restore Running/Ready and verify reverting back to rev2 still probes TiKV (cache was invalidated).
	pod.Status.Phase = corev1.PodRunning
	pod.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	require.NoError(t, c.Status().Update(t.Context(), &pod))

	latest.Generation = 4
	latest.Labels[v1alpha1.LabelKeyInstanceRevisionHash] = "rev2"
	latest.Spec.Config = `log.level = "debug"`
	require.NoError(t, c.Update(t.Context(), &latest))

	reloadResult = &tikvapi.ReloadConfigResult{
		AppliedSHA256: sha2,
	}
	reloadErr = nil
	_, err = r.Reconcile(t.Context(), ctrl.Request{NamespacedName: key})
	require.NoError(t, err)
	assert.Equal(t, 6, reloadCalls, "reverting after failure must re-verify with TiKV")
	cachedEntry, cached = reloadCache.Get(key)
	require.True(t, cached)
	assert.Equal(t, sha2, cachedEntry.SHA256)

	// Step 6: deleting the TiKV instance deregisters its cached TiKV client and clears reload cache.
	_, ok = kvcm.Get(tikvm.Key(&latest))
	assert.True(t, ok, "client should be cached in manager before deletion")
	require.NoError(t, c.Get(t.Context(), key, &latest))
	latest.Finalizers = nil
	require.NoError(t, c.Update(t.Context(), &latest))
	require.NoError(t, c.Delete(t.Context(), &latest))
	_, err = r.Reconcile(t.Context(), ctrl.Request{NamespacedName: key})
	require.NoError(t, err)
	_, ok = kvcm.Get(tikvm.Key(&latest))
	assert.False(t, ok, "client must be deregistered after TiKV deletion")
	_, cached = reloadCache.Get(key)
	assert.False(t, cached, "reload cache entry must be removed after TiKV deletion")
}

func TestRouteDrainReconcileFlow(t *testing.T) {
	cluster := &v1alpha1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "tc", Namespace: "default", Generation: 1}}
	cluster.Spec.FeatureGates = []metav1alpha1.FeatureGate{
		{Name: metav1alpha1.TiKVConfigHotReload}, {Name: metav1alpha1.TiKVWorkerRouteDrain},
	}
	cluster.Status.PD = "http://pd:2379"
	instance := &v1alpha1.TiKV{ObjectMeta: metav1.ObjectMeta{
		Name: "kvg-abc", Namespace: "default", Generation: 3,
		Labels:     map[string]string{v1alpha1.LabelKeyGroup: "kvg", v1alpha1.LabelKeyInstanceRevisionHash: "rev1"},
		Finalizers: []string{metav1alpha1.Finalizer},
	}}
	instance.Spec.Cluster.Name = cluster.Name
	instance.Spec.Features = []metav1alpha1.Feature{metav1alpha1.TiKVConfigHotReload, metav1alpha1.TiKVWorkerRouteDrain}
	instance.Spec.Subdomain = "kvg-tikv-peer"
	instance.Spec.Version = "v9.0.0"
	instance.Spec.UpdateStrategy.Config = v1alpha1.ConfigUpdateStrategyHotReload
	instance.Spec.RemoteWorkers = &v1alpha1.TiKVRemoteWorkers{Worker: v1alpha1.WorkerReference{Name: "worker"}}
	wg := &v1alpha1.TiKVWorkerGroup{ObjectMeta: metav1.ObjectMeta{Name: "worker", Namespace: "default"}}
	wg.Spec.Cluster.Name = cluster.Name

	kvcm := timanager.NewManagerBuilder[*v1alpha1.TiKV, tikvapi.TiKVClient, tikvapi.TiKVClient]().
		WithLogger(logr.Discard()).
		WithNewUnderlayClientFunc(func(*v1alpha1.TiKV) (tikvapi.TiKVClient, error) {
			return &stubReloadTiKVClient{fn: func(_ context.Context, sha string) (*tikvapi.ReloadConfigResult, error) {
				return &tikvapi.ReloadConfigResult{AppliedSHA256: sha}, nil
			}}, nil
		}).
		WithNewClientFunc(tikvm.NewClient).
		WithCacheKeysFunc(tikvm.CacheKeys).
		Build()
	c := client.NewFakeClient(cluster, instance, wg)
	r := &Reconciler{
		Client: c, EventRecorder: record.NewFakeRecorder(20), PDClientManager: pdm.NewPDClientManager(logr.Discard(), c),
		TiKVClientManager: kvcm, ConfigReloadCache: tasks.NewConfigReloadCache(),
		VolumeModifierFactory: volumes.NewModifierFactory(logr.Discard(), c), Tracker: tracker.New().Tracker("tikv"),
	}
	key := client.ObjectKeyFromObject(instance)
	podKey := client.ObjectKey{Namespace: "default", Name: "kvg-tikv-abc"}
	// reconcile returns the persisted drains and the ConfigMap content, which is what an autoscaler reads.
	reconcile := func() ([]v1alpha1.RemoteWorkerDrain, string) {
		t.Helper()
		_, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: key})
		require.NoError(t, err)
		// The fake client's Apply clears the Pod status.
		var pod corev1.Pod
		require.NoError(t, c.Get(t.Context(), podKey, &pod))
		pod.Status.Phase = corev1.PodRunning
		pod.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
		require.NoError(t, c.Status().Update(t.Context(), &pod))
		var kv v1alpha1.TiKV
		require.NoError(t, c.Get(t.Context(), key, &kv))
		var cm corev1.ConfigMap
		require.NoError(t, c.Get(t.Context(), podKey, &cm))
		return kv.Status.RemoteWorkerDrains, cm.Data[v1alpha1.FileNameConfig]
	}
	setIntent := func(token string) {
		t.Helper()
		var latest v1alpha1.TiKVWorkerGroup
		require.NoError(t, c.Get(t.Context(), client.ObjectKeyFromObject(wg), &latest))
		latest.Annotations = map[string]string{v1alpha1.AnnoKeyTiKVWorkerRouteDrain: token}
		require.NoError(t, c.Update(t.Context(), &latest))
	}

	reconcile() // creates the Pod
	drains, config := reconcile()
	assert.Empty(t, drains)
	assert.Contains(t, config, "remote-compactor-addr")

	const token = "v1/1790000000/decision"
	setIntent(token)
	drains, config = reconcile()
	assert.NotContains(t, config, "remote-compactor-addr")
	assert.NotContains(t, config, "remote-worker-addr")
	sum := sha256.Sum256([]byte(config))
	assert.Equal(t, []v1alpha1.RemoteWorkerDrain{{
		Group: "worker", Token: token, AppliedSHA256: hex.EncodeToString(sum[:]), ObservedGeneration: 3,
	}}, drains)

	setIntent("")
	drains, config = reconcile()
	assert.Empty(t, drains)
	assert.Contains(t, config, "remote-compactor-addr")
}
