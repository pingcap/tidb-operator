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
	"encoding/json"

	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	meta "github.com/pingcap/tidb-operator/api/v2/meta/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/features"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
)

// CheckTiKV returns whether changes are reloadable. No change also means reloadable.
// We assume that only when the instance template is changed, the pod spec will change.
// Instance copies the template spec from group directly,
// so we can use the template of instance directly as the last template.
// This function is used in the group controller.
func CheckTiKV(cluster *v1alpha1.Cluster, group *v1alpha1.TiKVGroup, instance *v1alpha1.TiKV) bool {
	groupTmpl := &group.Spec.Template
	instanceTmpl := templateFromTiKV(instance)

	return equalTiKVTemplate(groupTmpl, instanceTmpl, features.ForObject[scope.TiKVGroup](cluster, group)) &&
		features.Reloadable(meta.ComponentTiKV, group.Spec.Features, instance.Spec.Features)
}

// CheckTiKVPod returns whether changes are reloadable. No change also means reloadable.
// Pod records the last template in annotation.
// We use a same way to check whether changes are reloadable.
// This function is used in the instance controller.
func CheckTiKVPod(cluster *v1alpha1.Cluster, instance *v1alpha1.TiKV, pod *corev1.Pod) bool {
	tmpl, ok := LastTiKVTemplate(pod)
	if !ok {
		// last template is not found or unexpectedly changed
		return true
	}

	lastFeatures := pod.Annotations[v1alpha1.AnnoKeyFeatures]
	instanceTmpl := templateFromTiKV(instance)

	return equalTiKVTemplate(instanceTmpl, tmpl, features.ForObject[scope.TiKV](cluster, instance)) &&
		features.Reloadable(meta.ComponentTiKV, instance.Spec.Features, decodeFeatures(lastFeatures))
}

// LastTiKVTemplate returns the instance template recorded on the Pod.
func LastTiKVTemplate(pod *corev1.Pod) (*v1alpha1.TiKVTemplate, bool) {
	tmpl := &v1alpha1.TiKVTemplate{}
	if err := json.Unmarshal([]byte(pod.Annotations[v1alpha1.AnnoKeyLastInstanceTemplate]), tmpl); err != nil {
		return nil, false
	}
	return tmpl, true
}

func EncodeLastTiKVTemplate(instance *v1alpha1.TiKV, pod *corev1.Pod) error {
	if pod.Annotations == nil {
		pod.Annotations = map[string]string{}
	}
	instanceTmpl := templateFromTiKV(instance)

	data, err := json.Marshal(instanceTmpl)
	if err != nil {
		return err
	}
	pod.Annotations[v1alpha1.AnnoKeyLastInstanceTemplate] = string(data)
	pod.Annotations[v1alpha1.AnnoKeyFeatures] = encodeFeatures(instance.Spec.Features)

	return nil
}

func MustEncodeLastTiKVTemplate(instance *v1alpha1.TiKV, pod *corev1.Pod) {
	if err := EncodeLastTiKVTemplate(instance, pod); err != nil {
		panic("cannot encode tikv template: " + err.Error())
	}
}

// TODO: ignore inherited labels and annotations
func templateFromTiKV(kv *v1alpha1.TiKV) *v1alpha1.TiKVTemplate {
	return &v1alpha1.TiKVTemplate{
		ObjectMeta: v1alpha1.ObjectMeta{
			Labels:      kv.Labels,
			Annotations: kv.Annotations,
		},
		Spec: kv.Spec.TiKVTemplateSpec,
	}
}

// convertTiKVTemplate will ignore some fields
// TODO: set default for some empty fields
func convertTiKVTemplate(tmpl *v1alpha1.TiKVTemplate, reloadWorkers bool) *v1alpha1.TiKVTemplate {
	newTmpl := tmpl.DeepCopy()

	newTmpl.Labels = convertLabels(newTmpl.Labels)
	newTmpl.Annotations = convertAnnotations(newTmpl.Annotations)

	// Unset and true are equivalent. Only ignore false when routing changes
	// are handled by config hot reload. Reference names still require restart.
	if rw := newTmpl.Spec.RemoteWorkers; rw != nil {
		normalize := func(enabled *bool) *bool {
			if reloadWorkers || enabled == nil || *enabled {
				return nil
			}
			return enabled
		}
		rw.Worker.Enabled = normalize(rw.Worker.Enabled)
		if rw.Coprocessor != nil {
			rw.Coprocessor.Enabled = normalize(rw.Coprocessor.Enabled)
		}
		if rw.Compactor != nil {
			rw.Compactor.Enabled = normalize(rw.Compactor.Enabled)
		}
	}

	if newTmpl.Spec.PreStop != nil {
		newTmpl.Spec.PreStop.Image = nil
	}

	// server labels can be updated dynamically
	newTmpl.Spec.Server.Labels = nil

	// placement labels are reconciled to PD dynamically
	newTmpl.Spec.Placement = nil
	// cache TTL only delays TiKV restart after leader eviction; it does not change the pod.
	newTmpl.Spec.CacheTTLSeconds = nil
	// min-ready-for-leader only delays removing the evict leader scheduler; it does not change the pod.
	newTmpl.Spec.MinReadyForLeaderSeconds = nil

	newTmpl.Spec.Volumes = convertVolumes(newTmpl.Spec.Volumes)
	newTmpl.Spec.Overlay = convertOverlay(newTmpl.Spec.Overlay)

	return newTmpl
}

func equalTiKVTemplate(c, p *v1alpha1.TiKVTemplate, fg features.Gates) bool {
	reloadWorkers := fg.Enabled(meta.TiKVWorkerScaleToZero) && fg.Enabled(meta.TiKVConfigHotReload)
	p = convertTiKVTemplate(p, reloadWorkers)
	c = convertTiKVTemplate(c, reloadWorkers)
	// Under Restart, compare against the config recorded at creation or after a successful reload.
	if c.Spec.UpdateStrategy.Config == v1alpha1.ConfigUpdateStrategyRestart && p.Spec.Config != c.Spec.Config {
		return false
	}

	// ignore these fields
	p.Spec.Config = ""
	c.Spec.Config = ""
	p.Spec.UpdateStrategy.Config = ""
	c.Spec.UpdateStrategy.Config = ""

	return apiequality.Semantic.DeepEqual(p, c)
}
