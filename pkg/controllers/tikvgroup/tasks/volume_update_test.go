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
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	metav1alpha1 "github.com/pingcap/tidb-operator/api/v2/meta/v1alpha1"
	coreutil "github.com/pingcap/tidb-operator/v2/pkg/apiutil/core/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/client"
	"github.com/pingcap/tidb-operator/v2/pkg/controllers/common"
	"github.com/pingcap/tidb-operator/v2/pkg/features"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/fake"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/task/v3"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/tracker"
)

var vacEnabledGates = features.NewFromFeatures([]metav1alpha1.Feature{metav1alpha1.VolumeAttributesClass})

func volumeTestGroup(storage string, vac *string) *v1alpha1.TiKVGroup {
	return fake.FakeObj("aaa", func(obj *v1alpha1.TiKVGroup) *v1alpha1.TiKVGroup {
		obj.Spec.Cluster.Name = "cluster"
		obj.Spec.Replicas = ptr.To[int32](3)
		obj.Spec.Template.Spec.Version = "v8.1.0"
		obj.Spec.Template.Spec.Volumes = []v1alpha1.Volume{
			{
				Name: "data",
				Mounts: []v1alpha1.VolumeMount{
					{Type: v1alpha1.VolumeMountTypeTiKVData, MountPath: "/var/lib/tikv"},
				},
				Storage:                   resource.MustParse(storage),
				VolumeAttributesClassName: vac,
			},
		}
		return obj
	})
}

func volumeTestKV(
	name string,
	kvg *v1alpha1.TiKVGroup,
	rev string,
	changes ...func(*v1alpha1.TiKV),
) *v1alpha1.TiKV {
	kv := TiKVNewer(kvg, rev, vacEnabledGates).New()
	kv.Name = name
	kv.Status.CurrentRevision = rev
	kv.Status.ObservedGeneration = kv.Generation
	setVolumeTestReady(kv, true, true)
	for _, change := range changes {
		change(kv)
	}
	return kv
}

func setVolumeTestReady(kv *v1alpha1.TiKV, ready, running bool) {
	readyStatus := metav1.ConditionTrue
	if !ready {
		readyStatus = metav1.ConditionFalse
	}
	runningStatus := metav1.ConditionTrue
	if !running {
		runningStatus = metav1.ConditionFalse
	}
	meta.SetStatusCondition(&kv.Status.Conditions, metav1.Condition{
		Type: v1alpha1.CondReady, Status: readyStatus,
		ObservedGeneration: kv.Generation, LastTransitionTime: metav1.Unix(0, 0),
	})
	meta.SetStatusCondition(&kv.Status.Conditions, metav1.Condition{
		Type: v1alpha1.CondRunning, Status: runningStatus,
		ObservedGeneration: kv.Generation, LastTransitionTime: metav1.Unix(0, 0),
	})
	meta.SetStatusCondition(&kv.Status.Conditions, metav1.Condition{
		Type: v1alpha1.TiKVCondLeadersEvicted, Status: metav1.ConditionFalse,
		Reason: v1alpha1.ReasonNotEvicted, ObservedGeneration: kv.Generation,
		LastTransitionTime: metav1.Unix(0, 0),
	})
}

func volumeTestInstances(kvg *v1alpha1.TiKVGroup) []*v1alpha1.TiKV {
	return []*v1alpha1.TiKV{
		volumeTestKV("aaa-1", kvg, oldRevision),
		volumeTestKV("aaa-2", kvg, oldRevision),
		volumeTestKV("aaa-3", kvg, oldRevision),
	}
}

func TestCanParallelVolumeUpdate(t *testing.T) {
	type arrangeFunc func(kvg *v1alpha1.TiKVGroup, kvs []*v1alpha1.TiKV) (*v1alpha1.TiKVGroup, []*v1alpha1.TiKV)
	keep := func(kvg *v1alpha1.TiKVGroup, kvs []*v1alpha1.TiKV) (*v1alpha1.TiKVGroup, []*v1alpha1.TiKV) {
		return kvg, kvs
	}
	onGroup := func(mutate func(*v1alpha1.TiKVGroup)) arrangeFunc {
		return func(kvg *v1alpha1.TiKVGroup, kvs []*v1alpha1.TiKV) (*v1alpha1.TiKVGroup, []*v1alpha1.TiKV) {
			mutate(kvg)
			return kvg, kvs
		}
	}
	onKV := func(idx int, mutate func(*v1alpha1.TiKV)) arrangeFunc {
		return func(kvg *v1alpha1.TiKVGroup, kvs []*v1alpha1.TiKV) (*v1alpha1.TiKVGroup, []*v1alpha1.TiKV) {
			mutate(kvs[idx])
			return kvg, kvs
		}
	}
	setReady := func(ready, running bool) func(*v1alpha1.TiKV) {
		return func(kv *v1alpha1.TiKV) { setVolumeTestReady(kv, ready, running) }
	}
	logVolume := v1alpha1.Volume{
		Name: "log",
		Mounts: []v1alpha1.VolumeMount{
			{MountPath: "/var/log/tikv"},
		},
		Storage: resource.MustParse("10Gi"),
	}

	cases := []struct {
		desc    string
		want    bool
		fg      features.Gates
		arrange arrangeFunc
		// allReady opts out of the runner's default of marking the
		// first instance not ready (see the runner below).
		allReady bool
	}{
		{
			desc: "storage expansion only with one not ready instance",
			want: true,
			arrange: onKV(0, func(kv *v1alpha1.TiKV) {
				setVolumeTestReady(kv, false, true)
			}),
		},
		{
			desc: "storage expansion and VAC set with one pending instance",
			want: true,
			arrange: func(kvg *v1alpha1.TiKVGroup, kvs []*v1alpha1.TiKV) (*v1alpha1.TiKVGroup, []*v1alpha1.TiKV) {
				kvg.Spec.Template.Spec.Volumes[0].VolumeAttributesClassName = ptr.To("vac1")
				setVolumeTestReady(kvs[0], false, false)
				return kvg, kvs
			},
		},
		{
			desc: "storage expansion with two not ready instances",
			want: true,
			arrange: func(kvg *v1alpha1.TiKVGroup, kvs []*v1alpha1.TiKV) (*v1alpha1.TiKVGroup, []*v1alpha1.TiKV) {
				setVolumeTestReady(kvs[0], false, true)
				setVolumeTestReady(kvs[1], false, false)
				return kvg, kvs
			},
		},
		{
			desc: "VAC change only with one not ready instance",
			want: true,
			arrange: func(kvg *v1alpha1.TiKVGroup, kvs []*v1alpha1.TiKV) (*v1alpha1.TiKVGroup, []*v1alpha1.TiKV) {
				// base actual VAC is nil; desired keeps the same size.
				kvg.Spec.Template.Spec.Volumes[0].Storage = resource.MustParse("100Gi")
				kvg.Spec.Template.Spec.Volumes[0].VolumeAttributesClassName = ptr.To("vac1")
				return kvg, kvs
			},
		},
		{
			desc: "same storage but VAC changed on one volume with one not ready instance",
			want: true,
			arrange: func(kvg *v1alpha1.TiKVGroup, _ []*v1alpha1.TiKV) (*v1alpha1.TiKVGroup, []*v1alpha1.TiKV) {
				old := volumeTestGroup("100Gi", ptr.To("vac0"))
				instances := volumeTestInstances(old)
				setVolumeTestReady(instances[0], false, true)
				kvg.Spec.Template.Spec.Volumes[0].Storage = resource.MustParse("100Gi")
				kvg.Spec.Template.Spec.Volumes[0].VolumeAttributesClassName = ptr.To("vac1")
				return kvg, instances
			},
		},
		{
			desc: "one instance already updated to the new revision, others outdated",
			want: true,
			arrange: func(kvg *v1alpha1.TiKVGroup, kvs []*v1alpha1.TiKV) (*v1alpha1.TiKVGroup, []*v1alpha1.TiKV) {
				kvs[0] = volumeTestKV("aaa-1", kvg, newRevision, setReady(false, true))
				return kvg, kvs
			},
		},
		{
			desc: "operator bookkeeping annotations on the instance are tolerated with one not ready instance",
			want: true,
			arrange: onKV(0, func(kv *v1alpha1.TiKV) {
				kv.Annotations = map[string]string{
					v1alpha1.AnnoKeyStoreLimits:      "add-peer:15,transfer-leader-in:100",
					v1alpha1.AnnoKeySelectedToDelete: v1alpha1.AnnoValTrue,
				}
			}),
		},
		{
			desc: "nil offline on the instance matches desired false with one not ready instance",
			want: true,
			arrange: onKV(0, func(kv *v1alpha1.TiKV) {
				kv.Spec.Offline = nil
			}),
		},
		{
			desc: "apiserver-defaulted instance replicas 1 matches unset desired with one not ready instance",
			want: true,
			arrange: onKV(0, func(kv *v1alpha1.TiKV) {
				kv.Spec.Replicas = ptr.To[int32](1)
			}),
		},
		{
			// Option A: a fully ready group never parallelizes, even
			// for a pure storage expansion. The serial path completes
			// it in seconds with no pod restarts.
			desc:     "storage expansion only with all instances ready stays serial",
			want:     false,
			allReady: true,
			arrange:  keep,
		},
		{
			// Regression test for the stale-ObservedGeneration trap:
			// aaa-1 was already updated to the new revision by a
			// serial first reconcile on an otherwise healthy group
			// whose PVC update the apiserver rejected (its
			// Generation bumped to 2, and TaskPVC failed before
			// TaskStatus refreshed CondReady). CondReady is still
			// True (with stale ObservedGeneration=1), so this must
			// NOT count as unready — coreutil.IsReady would.
			desc:     "instance updated by failed serial attempt with stale observedGeneration stays serial",
			want:     false,
			allReady: true,
			arrange: func(kvg *v1alpha1.TiKVGroup, kvs []*v1alpha1.TiKV) (*v1alpha1.TiKVGroup, []*v1alpha1.TiKV) {
				kvs[0] = volumeTestKV("aaa-1", kvg, newRevision, func(kv *v1alpha1.TiKV) {
					kv.Generation = 2
					meta.SetStatusCondition(&kv.Status.Conditions, metav1.Condition{
						Type: v1alpha1.CondReady, Status: metav1.ConditionTrue,
						ObservedGeneration: 1, LastTransitionTime: metav1.Unix(0, 0),
					})
				})
				return kvg, kvs
			},
		},
		{
			// No Ready condition at all (e.g. a freshly created
			// instance before its first status): IsStatusConditionTrue
			// is false, so this counts as unready and parallel is
			// allowed.
			desc: "storage expansion with missing Ready condition is allowed",
			want: true,
			arrange: onKV(0, func(kv *v1alpha1.TiKV) {
				kv.Status.Conditions = nil
			}),
		},
		{
			// CondReady=False with a stale ObservedGeneration is
			// genuinely unready (unlike CondReady=True above):
			// parallel is allowed.
			desc: "storage expansion with not-ready instance with stale observedGeneration is allowed",
			want: true,
			arrange: onKV(0, func(kv *v1alpha1.TiKV) {
				kv.Generation = 2
				meta.SetStatusCondition(&kv.Status.Conditions, metav1.Condition{
					Type: v1alpha1.CondReady, Status: metav1.ConditionFalse,
					ObservedGeneration: 1, LastTransitionTime: metav1.Unix(0, 0),
				})
			}),
		},
		{
			desc:    "feature gate disabled falls back to serial",
			want:    false,
			fg:      features.NewFromFeatures(nil),
			arrange: keep,
		},
		{
			desc: "expansion plus version change falls back to serial",
			want: false,
			arrange: onGroup(func(kvg *v1alpha1.TiKVGroup) {
				kvg.Spec.Template.Spec.Version = "v8.5.0"
			}),
		},
		{
			desc: "expansion plus config change falls back to serial",
			want: false,
			arrange: onGroup(func(kvg *v1alpha1.TiKVGroup) {
				kvg.Spec.Template.Spec.Config = "storage.block-cache.capacity = \"1GiB\"\n"
			}),
		},
		{
			desc: "expansion plus hot-reload strategy change falls back to serial",
			want: false,
			arrange: onGroup(func(kvg *v1alpha1.TiKVGroup) {
				kvg.Spec.Template.Spec.UpdateStrategy.Config = v1alpha1.ConfigUpdateStrategyHotReload
			}),
		},
		{
			// Raw YAML may omit updateStrategy ("") while the persisted
			// TiKV CR carries the CRD default "Restart".
			desc: "omitted group update strategy matches CRD-defaulted instance strategy with one not ready instance",
			want: true,
			arrange: func(kvg *v1alpha1.TiKVGroup, kvs []*v1alpha1.TiKV) (*v1alpha1.TiKVGroup, []*v1alpha1.TiKV) {
				kvg.Spec.Template.Spec.UpdateStrategy.Config = ""
				for _, kv := range kvs {
					kv.Spec.UpdateStrategy.Config = v1alpha1.ConfigUpdateStrategyRestart
				}
				return kvg, kvs
			},
		},
		{
			desc: "omitted group update strategy vs hot-reload instance falls back to serial",
			want: false,
			arrange: func(kvg *v1alpha1.TiKVGroup, kvs []*v1alpha1.TiKV) (*v1alpha1.TiKVGroup, []*v1alpha1.TiKV) {
				kvg.Spec.Template.Spec.UpdateStrategy.Config = ""
				for _, kv := range kvs {
					kv.Spec.UpdateStrategy.Config = v1alpha1.ConfigUpdateStrategyHotReload
				}
				return kvg, kvs
			},
		},
		{
			desc: "restart group update strategy vs hot-reload instance falls back to serial",
			want: false,
			arrange: func(kvg *v1alpha1.TiKVGroup, kvs []*v1alpha1.TiKV) (*v1alpha1.TiKVGroup, []*v1alpha1.TiKV) {
				kvg.Spec.Template.Spec.UpdateStrategy.Config = v1alpha1.ConfigUpdateStrategyRestart
				for _, kv := range kvs {
					kv.Spec.UpdateStrategy.Config = v1alpha1.ConfigUpdateStrategyHotReload
				}
				return kvg, kvs
			},
		},
		{
			desc: "expansion plus CPU change falls back to serial",
			want: false,
			arrange: onGroup(func(kvg *v1alpha1.TiKVGroup) {
				kvg.Spec.Template.Spec.Resources.CPU = ptr.To(resource.MustParse("2"))
			}),
		},
		{
			desc: "expansion plus memory change falls back to serial",
			want: false,
			arrange: onGroup(func(kvg *v1alpha1.TiKVGroup) {
				kvg.Spec.Template.Spec.Resources.Memory = ptr.To(resource.MustParse("8Gi"))
			}),
		},
		{
			desc: "expansion plus added volume falls back to serial",
			want: false,
			arrange: onGroup(func(kvg *v1alpha1.TiKVGroup) {
				kvg.Spec.Template.Spec.Volumes = append(kvg.Spec.Template.Spec.Volumes, logVolume)
			}),
		},
		{
			desc: "expansion plus removed volume falls back to serial",
			want: false,
			arrange: func(kvg *v1alpha1.TiKVGroup, _ []*v1alpha1.TiKV) (*v1alpha1.TiKVGroup, []*v1alpha1.TiKV) {
				old := volumeTestGroup("100Gi", nil)
				old.Spec.Template.Spec.Volumes = append(old.Spec.Template.Spec.Volumes, logVolume)
				instances := volumeTestInstances(old)
				setVolumeTestReady(instances[0], false, true)
				return kvg, instances
			},
		},
		{
			desc: "expansion plus reordered volumes falls back to serial",
			want: false,
			arrange: func(kvg *v1alpha1.TiKVGroup, _ []*v1alpha1.TiKV) (*v1alpha1.TiKVGroup, []*v1alpha1.TiKV) {
				old := volumeTestGroup("100Gi", nil)
				old.Spec.Template.Spec.Volumes = append(old.Spec.Template.Spec.Volumes, logVolume)
				kvg.Spec.Template.Spec.Volumes = []v1alpha1.Volume{logVolume, kvg.Spec.Template.Spec.Volumes[0]}
				instances := volumeTestInstances(old)
				setVolumeTestReady(instances[0], false, true)
				return kvg, instances
			},
		},
		{
			desc: "expansion plus mount path change falls back to serial",
			want: false,
			arrange: onGroup(func(kvg *v1alpha1.TiKVGroup) {
				kvg.Spec.Template.Spec.Volumes[0].Mounts[0].MountPath = "/data/tikv"
			}),
		},
		{
			desc: "expansion plus storageClassName change falls back to serial",
			want: false,
			arrange: onGroup(func(kvg *v1alpha1.TiKVGroup) {
				kvg.Spec.Template.Spec.Volumes[0].StorageClassName = ptr.To("fast")
			}),
		},
		{
			desc: "expansion plus template label change falls back to serial",
			want: false,
			arrange: onGroup(func(kvg *v1alpha1.TiKVGroup) {
				kvg.Spec.Template.Labels = map[string]string{"team": "storage"}
			}),
		},
		{
			desc: "expansion plus removed template label falls back to serial",
			want: false,
			arrange: func(kvg *v1alpha1.TiKVGroup, _ []*v1alpha1.TiKV) (*v1alpha1.TiKVGroup, []*v1alpha1.TiKV) {
				old := volumeTestGroup("100Gi", nil)
				old.Spec.Template.Labels = map[string]string{"team": "storage"}
				instances := volumeTestInstances(old)
				setVolumeTestReady(instances[0], false, true)
				return kvg, instances
			},
		},
		{
			desc: "expansion plus template annotation change falls back to serial",
			want: false,
			arrange: onGroup(func(kvg *v1alpha1.TiKVGroup) {
				kvg.Spec.Template.Annotations = map[string]string{"example.com/owner": "team"}
			}),
		},
		{
			desc: "expansion plus template store-limits annotation falls back to serial",
			want: false,
			arrange: onGroup(func(kvg *v1alpha1.TiKVGroup) {
				kvg.Spec.Template.Annotations = map[string]string{v1alpha1.AnnoKeyStoreLimits: "add-peer:1,transfer-leader-in:1"}
			}),
		},
		{
			desc: "expansion plus features change falls back to serial",
			want: false,
			arrange: onGroup(func(kvg *v1alpha1.TiKVGroup) {
				kvg.Spec.Features = []metav1alpha1.Feature{metav1alpha1.FeatureModification}
			}),
		},
		{
			desc: "expansion plus subdomain drift falls back to serial",
			want: false,
			arrange: onKV(0, func(kv *v1alpha1.TiKV) {
				kv.Spec.Subdomain = "other-peer"
			}),
		},
		{
			desc: "expansion plus cluster drift falls back to serial",
			want: false,
			arrange: onKV(0, func(kv *v1alpha1.TiKV) {
				kv.Spec.Cluster.Name = "other"
			}),
		},
		{
			desc: "storage shrink falls back to serial",
			want: false,
			arrange: onGroup(func(kvg *v1alpha1.TiKVGroup) {
				kvg.Spec.Template.Spec.Volumes[0].Storage = resource.MustParse("50Gi")
			}),
		},
		{
			desc: "VAC cleared from non-empty falls back to serial",
			want: false,
			arrange: func(kvg *v1alpha1.TiKVGroup, _ []*v1alpha1.TiKV) (*v1alpha1.TiKVGroup, []*v1alpha1.TiKV) {
				old := volumeTestGroup("100Gi", ptr.To("vac1"))
				instances := volumeTestInstances(old)
				setVolumeTestReady(instances[0], false, true)
				return kvg, instances
			},
		},
		{
			desc: "identical spec with only revision change falls back to serial",
			want: false,
			arrange: onGroup(func(kvg *v1alpha1.TiKVGroup) {
				kvg.Spec.Template.Spec.Volumes[0].Storage = resource.MustParse("100Gi")
			}),
		},
		{
			desc: "no outdated instance falls back to serial",
			want: false,
			arrange: func(kvg *v1alpha1.TiKVGroup, kvs []*v1alpha1.TiKV) (*v1alpha1.TiKVGroup, []*v1alpha1.TiKV) {
				for i := range kvs {
					kvs[i] = volumeTestKV(kvs[i].Name, kvg, newRevision)
				}
				setVolumeTestReady(kvs[0], false, true)
				return kvg, kvs
			},
		},
		{
			desc: "third-party annotation on the instance falls back to serial",
			want: false,
			arrange: onKV(0, func(kv *v1alpha1.TiKV) {
				kv.Annotations = map[string]string{"example.com/external": "true"}
			}),
		},
		{
			desc: "scale-in falls back to serial",
			want: false,
			arrange: onGroup(func(kvg *v1alpha1.TiKVGroup) {
				kvg.Spec.Replicas = ptr.To[int32](2)
			}),
		},
		{
			desc: "scale-out falls back to serial",
			want: false,
			arrange: func(kvg *v1alpha1.TiKVGroup, kvs []*v1alpha1.TiKV) (*v1alpha1.TiKVGroup, []*v1alpha1.TiKV) {
				return kvg, kvs[:2]
			},
		},
		{
			desc: "stuck version upgrade plus expansion falls back to serial",
			want: false,
			arrange: func(kvg *v1alpha1.TiKVGroup, kvs []*v1alpha1.TiKV) (*v1alpha1.TiKVGroup, []*v1alpha1.TiKV) {
				// aaa-1 already moved to version v8.5.0 at rev2 (stuck
				// NotReady); aaa-2/aaa-3 are still on v8.1.0. The group
				// now wants rev3 = v8.5.0 + expanded storage. The
				// not-yet-upgraded instances must not be pushed to the
				// new version in parallel.
				v2 := volumeTestGroup("100Gi", nil)
				v2.Spec.Template.Spec.Version = "v8.5.0"
				kvs[0] = volumeTestKV("aaa-1", v2, "rev2", setReady(false, true))
				kvg.Spec.Template.Spec.Version = "v8.5.0"
				return kvg, kvs
			},
		},
		{
			desc: "offline instance falls back to serial",
			want: false,
			arrange: onKV(0, func(kv *v1alpha1.TiKV) {
				kv.Spec.Offline = ptr.To(true)
			}),
		},
		{
			desc: "deleting instance falls back to serial",
			want: false,
			arrange: onKV(0, func(kv *v1alpha1.TiKV) {
				kv.DeletionTimestamp = ptr.To(metav1.Now())
			}),
		},
		{
			desc: "defer-delete instance falls back to serial",
			want: false,
			arrange: onKV(0, func(kv *v1alpha1.TiKV) {
				kv.Annotations = map[string]string{v1alpha1.AnnoKeyDeferDelete: v1alpha1.AnnoValTrue}
			}),
		},
		{
			desc: "offlined instance falls back to serial",
			want: false,
			arrange: onKV(0, func(kv *v1alpha1.TiKV) {
				meta.SetStatusCondition(&kv.Status.Conditions, metav1.Condition{
					Type: v1alpha1.StoreOfflinedConditionType, Status: metav1.ConditionTrue,
					ObservedGeneration: kv.Generation,
				})
			}),
		},
	}

	for _, c := range cases {
		t.Run(c.desc, func(tt *testing.T) {
			tt.Parallel()

			old := volumeTestGroup("100Gi", nil)
			kvg := volumeTestGroup("200Gi", nil)
			kvs := volumeTestInstances(old)

			// Option A: parallel update requires at least one
			// genuinely unready instance (CondReady != True). Mark
			// the first instance not ready by default BEFORE arrange,
			// so every case exercises its specific fail-closed guard
			// in the context where parallel update could actually
			// fire, and arrange can customize or override the
			// conditions cleanly (e.g. the pending case sets
			// Running=False on top). Cases that replace kvs
			// wholesale set unready themselves; allReady cases opt
			// out explicitly.
			if !c.allReady && len(kvs) > 0 {
				setVolumeTestReady(kvs[0], false, true)
			}
			kvg, kvs = c.arrange(kvg, kvs)

			fg := c.fg
			if fg == nil {
				fg = vacEnabledGates
			}
			assert.Equal(tt, c.want, canParallelVolumeUpdate(kvg, kvs, newRevision, fg), c.desc)
		})
	}
}

func TestCanParallelVolumeUpdateNilGates(t *testing.T) {
	old := volumeTestGroup("100Gi", nil)
	kvs := volumeTestInstances(old)
	kvg := volumeTestGroup("200Gi", nil)
	assert.False(t, canParallelVolumeUpdate(kvg, kvs, newRevision, nil))
	assert.False(t, canParallelVolumeUpdate(nil, kvs, newRevision, vacEnabledGates))
	assert.False(t, canParallelVolumeUpdate(kvg, kvs, "", vacEnabledGates))
	// a nil instance inside a slice of the desired length fails closed
	withNil := []*v1alpha1.TiKV{kvs[0], nil, kvs[2]}
	assert.False(t, canParallelVolumeUpdate(kvg, withNil, newRevision, vacEnabledGates))
}

// runVolumeUpdaterTask wires a TiKVGroup state through the same
// TaskContextFeatureGates step production uses, then runs TaskUpdater.
func runVolumeUpdaterTask(
	t *testing.T,
	kvg *v1alpha1.TiKVGroup,
	kvs []*v1alpha1.TiKV,
) (task.Status, []*v1alpha1.TiKV) {
	t.Helper()

	ctx := context.Background()
	cluster := fake.FakeObj("cluster", func(obj *v1alpha1.Cluster) *v1alpha1.Cluster {
		obj.Spec.FeatureGates = []metav1alpha1.FeatureGate{
			{Name: metav1alpha1.VolumeAttributesClass, Enabled: ptr.To(true)},
		}
		return obj
	})

	st := &ReconcileContext{State: &state{
		kvg:            kvg,
		cluster:        cluster,
		kvs:            kvs,
		updateRevision: newRevision,
	}}
	task.RunTask(ctx, common.TaskContextFeatureGates(st))

	objs := []client.Object{kvg, cluster}
	fc := client.NewFakeClient(objs...)
	for _, obj := range kvs {
		require.NoError(t, fc.Apply(ctx, obj.DeepCopy()))
		require.NoError(t, fc.Status().Update(ctx, obj.DeepCopy()))
	}

	af := tracker.New().AllocateFactory("tikv")
	res, _ := task.RunTask(ctx, TaskUpdater(st, fc, af))

	list := v1alpha1.TiKVList{}
	require.NoError(t, fc.List(ctx, &list))
	out := make([]*v1alpha1.TiKV, len(list.Items))
	for i := range list.Items {
		out[i] = &list.Items[i]
	}
	return res.Status(), out
}

func updatedVolumeInstances(kvs []*v1alpha1.TiKV) int {
	n := 0
	for _, kv := range kvs {
		if kv.Labels[v1alpha1.LabelKeyInstanceRevisionHash] == newRevision {
			n++
		}
	}
	return n
}

func TestTaskUpdaterParallelVolumeUpdate(t *testing.T) {
	cases := []struct {
		desc            string
		desiredVAC      *string
		notReady        []bool // per instance: [ready, running]
		pendingFirst    bool
		expectedUpdated int
		expectedStorage string
		expectedVAC     string
	}{
		{
			desc:            "storage expansion is not blocked by one not-ready instance",
			notReady:        []bool{true, false, false},
			expectedUpdated: 3,
			expectedStorage: "200Gi",
		},
		{
			desc:            "storage expansion and VAC change is not blocked by one pending instance",
			notReady:        []bool{true, false, false},
			desiredVAC:      ptr.To("vac1"),
			pendingFirst:    true,
			expectedUpdated: 3,
			expectedStorage: "200Gi",
			expectedVAC:     "vac1",
		},
		{
			desc:            "storage expansion is not blocked by two not-ready instances",
			notReady:        []bool{true, true, false},
			expectedUpdated: 3,
			expectedStorage: "200Gi",
		},
	}

	for _, c := range cases {
		t.Run(c.desc, func(tt *testing.T) {
			tt.Parallel()

			old := volumeTestGroup("100Gi", nil)
			kvg := volumeTestGroup(c.expectedStorage, c.desiredVAC)
			kvs := volumeTestInstances(old)
			for i, notReady := range c.notReady {
				if !notReady {
					continue
				}
				if c.pendingFirst {
					setVolumeTestReady(kvs[i], false, false)
				} else {
					setVolumeTestReady(kvs[i], false, true)
				}
			}

			status, out := runVolumeUpdaterTask(tt, kvg, kvs)
			assert.Equal(tt, task.SWait, status, c.desc)
			assert.Len(tt, out, 3)
			assert.Equal(t, c.expectedUpdated, updatedVolumeInstances(out), c.desc)
			for _, kv := range out {
				require.Len(tt, kv.Spec.Volumes, 1)
				expectedStorage := resource.MustParse(c.expectedStorage)
				assert.Zero(t, expectedStorage.Cmp(kv.Spec.Volumes[0].Storage),
					"instance %s storage", kv.Name)
				assert.Equal(t, c.expectedVAC,
					ptr.Deref(kv.Spec.Volumes[0].VolumeAttributesClassName, ""), "instance %s VAC", kv.Name)
			}
		})
	}
}

func TestTaskUpdaterVolumeUpdateSerialFallbacks(t *testing.T) {
	t.Run("version change plus expansion stays serial", func(tt *testing.T) {
		tt.Parallel()

		old := volumeTestGroup("100Gi", nil)
		kvg := volumeTestGroup("200Gi", nil)
		kvg.Spec.Template.Spec.Version = "v8.5.0"
		kvs := volumeTestInstances(old)
		setVolumeTestReady(kvs[0], false, true)

		status, out := runVolumeUpdaterTask(tt, kvg, kvs)
		assert.Equal(tt, task.SWait, status)
		assert.Len(tt, out, 3)
		// Serial maxUnavailable=1: only the preferred (unready)
		// instance is updated in this run.
		assert.Equal(t, 1, updatedVolumeInstances(out))
	})

	t.Run("scale-in plus expansion does not delete in parallel", func(tt *testing.T) {
		tt.Parallel()

		old := volumeTestGroup("100Gi", nil)
		kvg := volumeTestGroup("200Gi", nil)
		kvg.Spec.Replicas = ptr.To[int32](2)
		kvs := volumeTestInstances(old)
		setVolumeTestReady(kvs[0], false, false)

		status, out := runVolumeUpdaterTask(tt, kvg, kvs)
		assert.Equal(tt, task.SWait, status)
		assert.Len(tt, out, 3, "no instance may be removed outright in one run")

		deferred := 0
		for _, kv := range out {
			if _, ok := kv.Annotations[v1alpha1.AnnoKeyDeferDelete]; ok {
				deferred++
			}
		}
		assert.Equal(t, 1, deferred, "at most one instance may be marked for deletion")
		assert.Equal(t, 1, updatedVolumeInstances(out))
	})

	t.Run("feature gate disabled stays serial", func(tt *testing.T) {
		tt.Parallel()

		// Same setup as the parallel case but through a cluster
		// without the VAC gate: run the task with gates resolved
		// from an empty cluster feature-gate list.
		ctx := context.Background()
		old := volumeTestGroup("100Gi", nil)
		kvg := volumeTestGroup("200Gi", nil)
		kvs := volumeTestInstances(old)
		setVolumeTestReady(kvs[0], false, true)

		cluster := fake.FakeObj[v1alpha1.Cluster]("cluster")
		st := &ReconcileContext{State: &state{
			kvg:            kvg,
			cluster:        cluster,
			kvs:            kvs,
			updateRevision: newRevision,
		}}
		task.RunTask(ctx, common.TaskContextFeatureGates(st))
		require.False(t, st.FeatureGates().Enabled(metav1alpha1.VolumeAttributesClass))

		fc := client.NewFakeClient(kvg, cluster)
		for _, obj := range kvs {
			require.NoError(t, fc.Apply(ctx, obj.DeepCopy()))
			require.NoError(t, fc.Status().Update(ctx, obj.DeepCopy()))
		}
		res, _ := task.RunTask(ctx, TaskUpdater(st, fc, tracker.New().AllocateFactory("tikv")))
		assert.Equal(tt, task.SWait, res.Status())

		list := v1alpha1.TiKVList{}
		require.NoError(t, fc.List(ctx, &list))
		out := make([]*v1alpha1.TiKV, len(list.Items))
		for i := range list.Items {
			out[i] = &list.Items[i]
		}
		assert.Equal(t, 1, updatedVolumeInstances(out))
	})

	t.Run("all-ready healthy group stays serial", func(tt *testing.T) {
		tt.Parallel()

		// Option A: with every instance CondReady=True there is
		// no unready instance to unblock, so even a pure storage
		// expansion must use the serial maxUnavailable=1 path:
		// exactly one instance is updated in this run.
		old := volumeTestGroup("100Gi", nil)
		kvg := volumeTestGroup("200Gi", nil)
		kvs := volumeTestInstances(old)

		assert.False(tt, canParallelVolumeUpdate(kvg, kvs, newRevision, vacEnabledGates))

		status, out := runVolumeUpdaterTask(tt, kvg, kvs)
		assert.Equal(tt, task.SWait, status)
		assert.Len(tt, out, 3)
		assert.Equal(tt, 1, updatedVolumeInstances(out))
	})

	t.Run("stale observedGeneration after a failed serial attempt stays serial", func(tt *testing.T) {
		tt.Parallel()

		// Healthy group, PVC update rejected by the apiserver
		// (e.g. a StorageClass that forbids expansion): serial
		// reconcile #1 updated aaa-1 (Generation 1 -> 2) and
		// TaskPVC failed before TaskStatus, leaving CondReady=True
		// with stale ObservedGeneration=1. coreutil.IsReady reports
		// this instance not ready, but the Option A gate must not:
		// the rejected change stays contained to aaa-1. (A
		// non-existent VAC is not such a case: Kubernetes accepts
		// it as a pending modification and TaskPVC does not fail.)
		old := volumeTestGroup("100Gi", nil)
		kvg := volumeTestGroup("200Gi", nil)
		kvs := volumeTestInstances(old)
		kvs[0] = volumeTestKV("aaa-1", kvg, newRevision, func(kv *v1alpha1.TiKV) {
			kv.Generation = 2
			meta.SetStatusCondition(&kv.Status.Conditions, metav1.Condition{
				Type: v1alpha1.CondReady, Status: metav1.ConditionTrue,
				ObservedGeneration: 1, LastTransitionTime: metav1.Unix(0, 0),
			})
		})

		require.False(tt, coreutil.IsReady[scope.TiKV](kvs[0]),
			"precondition: IsReady misclassifies the stale-observedGeneration instance")
		for _, kv := range kvs {
			require.True(tt, meta.IsStatusConditionTrue(kv.Status.Conditions, v1alpha1.CondReady),
				"precondition: every instance reads CondReady=True for %s", kv.Name)
		}
		assert.False(tt, canParallelVolumeUpdate(kvg, kvs, newRevision, vacEnabledGates))

		status, out := runVolumeUpdaterTask(tt, kvg, kvs)
		assert.Equal(tt, task.SWait, status)
		assert.Len(tt, out, 3)
		// Only the seeded aaa-1 carries the new revision;
		// aaa-2/aaa-3 must be untouched.
		assert.Equal(tt, 1, updatedVolumeInstances(out))
		byName := make(map[string]*v1alpha1.TiKV, len(out))
		for _, kv := range out {
			byName[kv.Name] = kv
		}
		for _, name := range []string{"aaa-2", "aaa-3"} {
			kv := byName[name]
			require.NotNil(tt, kv, name)
			assert.Equal(tt, oldRevision, kv.Labels[v1alpha1.LabelKeyInstanceRevisionHash], name)
			expected := resource.MustParse("100Gi")
			assert.Zero(tt, expected.Cmp(kv.Spec.Volumes[0].Storage), "instance %s storage", name)
		}
	})
}

// failApplyClient fails the failAt-th Apply call (1-based) made through it
// when failAt > 0, simulating a transient API failure in the middle of a
// parallel update loop. All other calls delegate to the wrapped client.
type failApplyClient struct {
	client.Client

	applyCalls int
	failAt     int
}

func (c *failApplyClient) Apply(ctx context.Context, obj client.Object, opts ...client.ApplyOption) error {
	c.applyCalls++
	if c.failAt > 0 && c.applyCalls == c.failAt {
		return fmt.Errorf("injected apply failure for %s", obj.GetName())
	}
	return c.Client.Apply(ctx, obj, opts...)
}

func listVolumeTestInstances(t *testing.T, c client.Client) []*v1alpha1.TiKV {
	t.Helper()
	list := v1alpha1.TiKVList{}
	require.NoError(t, c.List(context.Background(), &list))
	out := make([]*v1alpha1.TiKV, len(list.Items))
	for i := range list.Items {
		out[i] = &list.Items[i]
	}
	return out
}

func runVolumeUpdaterOnce(
	t *testing.T,
	c client.Client,
	kvg *v1alpha1.TiKVGroup,
	cluster *v1alpha1.Cluster,
	kvs []*v1alpha1.TiKV,
) task.Status {
	t.Helper()
	ctx := context.Background()
	st := &ReconcileContext{State: &state{
		kvg:            kvg,
		cluster:        cluster,
		kvs:            kvs,
		updateRevision: newRevision,
	}}
	task.RunTask(ctx, common.TaskContextFeatureGates(st))
	res, _ := task.RunTask(ctx, TaskUpdater(st, c, tracker.New().AllocateFactory("tikv")))
	return res.Status()
}

func volumeTestCluster() *v1alpha1.Cluster {
	return fake.FakeObj("cluster", func(obj *v1alpha1.Cluster) *v1alpha1.Cluster {
		obj.Spec.FeatureGates = []metav1alpha1.FeatureGate{
			{Name: metav1alpha1.VolumeAttributesClass, Enabled: ptr.To(true)},
		}
		return obj
	})
}

func TestTaskUpdaterParallelVolumeUpdateRecoversFromMidLoopFailure(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	old := volumeTestGroup("100Gi", nil)
	kvg := volumeTestGroup("200Gi", nil)
	cluster := volumeTestCluster()
	kvs := volumeTestInstances(old)
	setVolumeTestReady(kvs[0], false, true)

	fc := client.NewFakeClient(kvg, cluster)
	for _, obj := range kvs {
		require.NoError(t, fc.Apply(ctx, obj.DeepCopy()))
		require.NoError(t, fc.Status().Update(ctx, obj.DeepCopy()))
	}

	flaky := &failApplyClient{Client: fc, failAt: 2}

	// First reconcile: the second in-place update fails mid-loop.
	status := runVolumeUpdaterOnce(t, flaky, kvg, cluster, kvs)
	assert.Equal(t, task.SFail, status)
	// Exactly one instance (the preferred, not-ready one) was updated
	// before the failure; the rest still carry the old revision.
	assert.Equal(t, 1, updatedVolumeInstances(listVolumeTestInstances(t, fc)))

	// Second reconcile (fresh instance list, as a real reconcile would
	// read from the API): the remaining instances converge in parallel.
	flaky.failAt = 0
	flaky.applyCalls = 0
	status = runVolumeUpdaterOnce(t, flaky, kvg, cluster, listVolumeTestInstances(t, fc))
	assert.Equal(t, task.SWait, status)
	out := listVolumeTestInstances(t, fc)
	assert.Equal(t, 3, updatedVolumeInstances(out))
	for _, kv := range out {
		expected := resource.MustParse("200Gi")
		assert.Zero(t, expected.Cmp(kv.Spec.Volumes[0].Storage), "instance %s storage", kv.Name)
	}

	// Third reconcile: everything is already at the new revision, so
	// the updater must not write anything.
	flaky.applyCalls = 0
	_ = runVolumeUpdaterOnce(t, flaky, kvg, cluster, listVolumeTestInstances(t, fc))
	assert.Zero(t, flaky.applyCalls, "steady-state reconcile must not apply any instance")
	assert.Equal(t, 3, updatedVolumeInstances(listVolumeTestInstances(t, fc)))
}

func TestTaskUpdaterSecondExpansionDuringFirst(t *testing.T) {
	t.Parallel()

	// Expansion 1 (100Gi -> 200Gi at rev2) is partially applied:
	// aaa-1/aaa-2 already carry rev2/200Gi (aaa-1 stuck NotReady),
	// aaa-3 is still at rev1/100Gi. The group then moves to rev3
	// (300Gi, here newRevision) before expansion 1 finishes.
	group200 := volumeTestGroup("200Gi", nil)
	kvs := []*v1alpha1.TiKV{
		volumeTestKV("aaa-1", group200, "rev2", func(kv *v1alpha1.TiKV) {
			setVolumeTestReady(kv, false, true)
		}),
		volumeTestKV("aaa-2", group200, "rev2"),
		volumeTestKV("aaa-3", volumeTestGroup("100Gi", nil), oldRevision),
	}
	kvg := volumeTestGroup("300Gi", nil)

	// Every outdated instance differs from the 300Gi desired spec only
	// by (monotonic) storage, from either 100Gi or 200Gi.
	assert.True(t, canParallelVolumeUpdate(kvg, kvs, newRevision, vacEnabledGates))

	status, out := runVolumeUpdaterTask(t, kvg, kvs)
	assert.Equal(t, task.SWait, status)
	assert.Len(t, out, 3)
	assert.Equal(t, 3, updatedVolumeInstances(out))
	for _, kv := range out {
		assert.Equal(t, newRevision, kv.Labels[v1alpha1.LabelKeyInstanceRevisionHash], kv.Name)
		expected := resource.MustParse("300Gi")
		assert.Zero(t, expected.Cmp(kv.Spec.Volumes[0].Storage), "instance %s storage", kv.Name)
	}
}
