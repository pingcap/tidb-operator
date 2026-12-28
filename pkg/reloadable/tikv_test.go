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

package reloadable

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/utils/ptr"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	meta "github.com/pingcap/tidb-operator/api/v2/meta/v1alpha1"
)

func TestCheckTiKVPlacementIsReloadable(t *testing.T) {
	group := &v1alpha1.TiKVGroup{
		Spec: v1alpha1.TiKVGroupSpec{
			Template: v1alpha1.TiKVTemplate{
				Spec: v1alpha1.TiKVTemplateSpec{
					Version: "v1.2.3",
					Placement: &v1alpha1.TiKVStorePlacement{
						Exclusive: ptr.To(true),
					},
				},
			},
		},
	}
	instance := &v1alpha1.TiKV{
		Spec: v1alpha1.TiKVSpec{
			TiKVTemplateSpec: v1alpha1.TiKVTemplateSpec{
				Version: "v1.2.3",
			},
		},
	}

	assert.True(t, CheckTiKV(&v1alpha1.Cluster{}, group, instance))
}

func TestCheckTiKVPodPlacementIsReloadable(t *testing.T) {
	pod := &corev1.Pod{}
	lastInstance := &v1alpha1.TiKV{
		Spec: v1alpha1.TiKVSpec{
			TiKVTemplateSpec: v1alpha1.TiKVTemplateSpec{
				Version: "v1.2.3",
			},
		},
	}
	require.NoError(t, EncodeLastTiKVTemplate(lastInstance, pod))

	currentInstance := lastInstance.DeepCopy()
	currentInstance.Spec.Placement = &v1alpha1.TiKVStorePlacement{
		Exclusive: ptr.To(true),
	}

	assert.True(t, CheckTiKVPod(&v1alpha1.Cluster{}, currentInstance, pod))
}

func TestCheckTiKVCacheTTLSecondsIsReloadable(t *testing.T) {
	group := &v1alpha1.TiKVGroup{
		Spec: v1alpha1.TiKVGroupSpec{
			Template: v1alpha1.TiKVTemplate{
				Spec: v1alpha1.TiKVTemplateSpec{
					Version:         "v1.2.3",
					CacheTTLSeconds: ptr.To[int64](600),
				},
			},
		},
	}
	instance := &v1alpha1.TiKV{
		Spec: v1alpha1.TiKVSpec{
			TiKVTemplateSpec: v1alpha1.TiKVTemplateSpec{
				Version: "v1.2.3",
			},
		},
	}

	assert.True(t, CheckTiKV(&v1alpha1.Cluster{}, group, instance))
}

func TestCheckTiKVPodCacheTTLSecondsIsReloadable(t *testing.T) {
	pod := &corev1.Pod{}
	lastInstance := &v1alpha1.TiKV{
		Spec: v1alpha1.TiKVSpec{
			TiKVTemplateSpec: v1alpha1.TiKVTemplateSpec{
				Version: "v1.2.3",
			},
		},
	}
	require.NoError(t, EncodeLastTiKVTemplate(lastInstance, pod))

	currentInstance := lastInstance.DeepCopy()
	currentInstance.Spec.CacheTTLSeconds = ptr.To[int64](600)

	assert.True(t, CheckTiKVPod(&v1alpha1.Cluster{}, currentInstance, pod))
}

func TestCheckTiKVMinReadyForLeaderSecondsIsReloadable(t *testing.T) {
	group := &v1alpha1.TiKVGroup{
		Spec: v1alpha1.TiKVGroupSpec{
			Template: v1alpha1.TiKVTemplate{
				Spec: v1alpha1.TiKVTemplateSpec{
					Version:                  "v1.2.3",
					MinReadyForLeaderSeconds: ptr.To[int64](60),
				},
			},
		},
	}
	instance := &v1alpha1.TiKV{
		Spec: v1alpha1.TiKVSpec{
			TiKVTemplateSpec: v1alpha1.TiKVTemplateSpec{
				Version: "v1.2.3",
			},
		},
	}

	assert.True(t, CheckTiKV(&v1alpha1.Cluster{}, group, instance))
}

func TestCheckTiKVPodMinReadyForLeaderSecondsIsReloadable(t *testing.T) {
	pod := &corev1.Pod{}
	lastInstance := &v1alpha1.TiKV{
		Spec: v1alpha1.TiKVSpec{
			TiKVTemplateSpec: v1alpha1.TiKVTemplateSpec{
				Version: "v1.2.3",
			},
		},
	}
	require.NoError(t, EncodeLastTiKVTemplate(lastInstance, pod))

	currentInstance := lastInstance.DeepCopy()
	currentInstance.Spec.MinReadyForLeaderSeconds = ptr.To[int64](60)

	assert.True(t, CheckTiKVPod(&v1alpha1.Cluster{}, currentInstance, pod))
}

func TestCheckTiKVRemoteCoprocessorChanges(t *testing.T) {
	var (
		enabled  = true
		disabled = false
	)

	newRemoteWorkers := func(enabled *bool) *v1alpha1.TiKVRemoteWorkers {
		return &v1alpha1.TiKVRemoteWorkers{
			Worker: v1alpha1.WorkerReference{Name: "worker"},
			Coprocessor: &v1alpha1.CoprocessorReference{
				Name:    "coprocessor",
				Enabled: enabled,
			},
		}
	}

	for name, tc := range map[string]struct {
		oldEnabled *bool
		newEnabled *bool
		reloadable bool
	}{
		"unset to enabled":    {nil, &enabled, true},
		"enabled to unset":    {&enabled, nil, true},
		"enabled to disabled": {&enabled, &disabled, false},
		"disabled to enabled": {&disabled, &enabled, false},
		"unset to disabled":   {nil, &disabled, false},
		"disabled to unset":   {&disabled, nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			lastInstance := &v1alpha1.TiKV{
				Spec: v1alpha1.TiKVSpec{
					TiKVTemplateSpec: v1alpha1.TiKVTemplateSpec{
						Version:       "v1.2.3",
						RemoteWorkers: newRemoteWorkers(tc.oldEnabled),
					},
				},
			}
			group := &v1alpha1.TiKVGroup{
				Spec: v1alpha1.TiKVGroupSpec{
					Template: v1alpha1.TiKVTemplate{
						Spec: v1alpha1.TiKVTemplateSpec{
							Version:       "v1.2.3",
							RemoteWorkers: newRemoteWorkers(tc.newEnabled),
						},
					},
				},
			}
			assert.Equal(t, tc.reloadable, CheckTiKV(&v1alpha1.Cluster{}, group, lastInstance))

			pod := &corev1.Pod{}
			require.NoError(t, EncodeLastTiKVTemplate(lastInstance, pod))
			currentInstance := lastInstance.DeepCopy()
			currentInstance.Spec.RemoteWorkers.Coprocessor.Enabled = tc.newEnabled
			assert.Equal(t, tc.reloadable, CheckTiKVPod(&v1alpha1.Cluster{}, currentInstance, pod))
		})
	}
}

func TestCheckTiKVPodVersionChangeIsNotReloadable(t *testing.T) {
	pod := &corev1.Pod{}
	lastInstance := &v1alpha1.TiKV{
		Spec: v1alpha1.TiKVSpec{
			TiKVTemplateSpec: v1alpha1.TiKVTemplateSpec{
				Version: "v1.2.3",
			},
		},
	}
	require.NoError(t, EncodeLastTiKVTemplate(lastInstance, pod))

	currentInstance := lastInstance.DeepCopy()
	currentInstance.Spec.Version = "v1.3.3"

	assert.False(t, CheckTiKVPod(&v1alpha1.Cluster{}, currentInstance, pod))
}

func TestVolumeRequestDecreaseIsReloadable(t *testing.T) {
	instance := &v1alpha1.TiKV{}
	instance.Spec.Volumes = []v1alpha1.Volume{{Name: "data", Storage: resource.MustParse("100Gi")}}
	pod := &corev1.Pod{}
	require.NoError(t, EncodeLastTiKVTemplate(instance, pod))
	group := &v1alpha1.TiKVGroup{}
	group.Spec.Template.Spec = *instance.Spec.TiKVTemplateSpec.DeepCopy()
	group.Spec.Template.Spec.Volumes[0].Storage = resource.MustParse("50Gi")
	require.True(t, CheckTiKV(&v1alpha1.Cluster{}, group, instance))
	instance.Spec.TiKVTemplateSpec = *group.Spec.Template.Spec.DeepCopy()
	require.True(t, CheckTiKVPod(&v1alpha1.Cluster{}, instance, pod))
	require.Zero(t, instance.Spec.Volumes[0].Storage.Cmp(resource.MustParse("50Gi")))
}

func TestTiKVScaleInAnnotationsAreReloadable(t *testing.T) {
	for _, annotation := range []struct {
		key, original, updated string
	}{
		{v1alpha1.AnnoKeyStoreLimits, "add-peer:10,transfer-leader-in:10", "add-peer:20,transfer-leader-in:20"},
		{v1alpha1.AnnoKeySelectedToDelete, "true", "false"},
	} {
		key := annotation.key
		for _, change := range []struct {
			name, before, after string
		}{
			{name: "add", after: annotation.original},
			{name: "update", before: annotation.original, after: annotation.updated},
			{name: "remove", before: annotation.original},
		} {
			t.Run(key+"/"+change.name, func(t *testing.T) {
				previous := &v1alpha1.TiKV{}
				if change.before != "" {
					previous.Annotations = map[string]string{key: change.before}
				}
				pod := &corev1.Pod{}
				require.NoError(t, EncodeLastTiKVTemplate(previous, pod))
				current := previous.DeepCopy()
				current.Annotations = map[string]string{}
				if change.after != "" {
					current.Annotations[key] = change.after
				}
				beforeCheck := current.DeepCopy()

				group := &v1alpha1.TiKVGroup{}
				assert.True(t, CheckTiKV(&v1alpha1.Cluster{}, group, current))
				assert.True(t, CheckTiKVPod(&v1alpha1.Cluster{}, current, pod))
				assert.Equal(t, beforeCheck, current, "comparison must not remove annotations from the instance")

				current.Annotations["example.com/restart"] = "changed"
				assert.False(t, CheckTiKV(&v1alpha1.Cluster{}, group, current))
				assert.False(t, CheckTiKVPod(&v1alpha1.Cluster{}, current, pod))
			})
		}
	}
}

func TestWorkerSwitchesAreReloadable(t *testing.T) {
	cluster := &v1alpha1.Cluster{}
	cluster.Spec.FeatureGates = []meta.FeatureGate{{Name: meta.TiKVWorkerScaleToZero}, {Name: meta.TiKVConfigHotReload}, {Name: meta.IndependentKVEngineWorker}}
	kv := &v1alpha1.TiKV{}
	kv.Spec.RemoteWorkers = &v1alpha1.TiKVRemoteWorkers{
		Worker:      v1alpha1.WorkerReference{Name: "worker"},
		Coprocessor: &v1alpha1.CoprocessorReference{Name: "copr"},
		Compactor:   &v1alpha1.CompactorReference{Name: "compact"},
	}
	group := &v1alpha1.TiKVGroup{}
	group.Spec.Template.Spec = *kv.Spec.TiKVTemplateSpec.DeepCopy()
	pod := &corev1.Pod{}
	require.NoError(t, EncodeLastTiKVTemplate(kv, pod))
	refs := kv.Spec.RemoteWorkers
	for _, enabled := range []**bool{&refs.Worker.Enabled, &refs.Coprocessor.Enabled, &refs.Compactor.Enabled} {
		*enabled = ptr.To(true)
		require.True(t, CheckTiKVPod(&v1alpha1.Cluster{}, kv, pod))
		*enabled = ptr.To(false)
		require.False(t, CheckTiKVPod(&v1alpha1.Cluster{}, kv, pod))
		require.True(t, CheckTiKV(cluster, group, kv))
		require.True(t, CheckTiKVPod(cluster, kv, pod))
		require.NoError(t, EncodeLastTiKVTemplate(kv, pod))
		*enabled = nil
		require.True(t, CheckTiKVPod(cluster, kv, pod))
		require.NoError(t, EncodeLastTiKVTemplate(kv, pod))
	}
	refs.Worker.Name = "other"
	require.False(t, CheckTiKVPod(cluster, kv, pod))
}

func TestWorkerReloadUsesTargetFeatures(t *testing.T) {
	cluster := &v1alpha1.Cluster{}
	group := &v1alpha1.TiKVGroup{}
	kv := &v1alpha1.TiKV{}
	kv.Spec.Features = []meta.Feature{meta.FeatureModification, meta.IndependentKVEngineWorker}
	kv.Spec.RemoteWorkers = &v1alpha1.TiKVRemoteWorkers{Worker: v1alpha1.WorkerReference{Name: "worker"}}
	pod := &corev1.Pod{}
	require.NoError(t, EncodeLastTiKVTemplate(kv, pod))

	group.Spec.Features = []meta.Feature{meta.FeatureModification, meta.IndependentKVEngineWorker, meta.TiKVConfigHotReload, meta.TiKVWorkerScaleToZero}
	group.Spec.Template.Spec = *kv.Spec.TiKVTemplateSpec.DeepCopy()
	group.Spec.Template.Spec.RemoteWorkers.Worker.Enabled = ptr.To(false)
	require.True(t, CheckTiKV(cluster, group, kv))

	// The Pod check follows the instance's own gates until it receives the new features.
	kv.Spec.TiKVTemplateSpec = *group.Spec.Template.Spec.DeepCopy()
	require.False(t, CheckTiKVPod(cluster, kv, pod))
	kv.Spec.Features = group.Spec.Features
	require.True(t, CheckTiKVPod(cluster, kv, pod))
}
