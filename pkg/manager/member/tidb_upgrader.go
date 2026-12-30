// Copyright 2018 PingCAP, Inc.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// See the License for the specific language governing permissions and
// limitations under the License.

package member

import (
	"context"
	"fmt"
	"strconv"

	"github.com/pingcap/tidb-operator/pkg/apis/pingcap/v1alpha1"
	"github.com/pingcap/tidb-operator/pkg/controller"
	mngerutils "github.com/pingcap/tidb-operator/pkg/manager/utils"
	"github.com/pingcap/tidb-operator/pkg/third_party/k8s"

	"github.com/pingcap/advanced-statefulset/client/apis/apps/v1/helper"
	apps "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/klog/v2"
)

const (
	// TODO: change to use minReadySeconds in sts spec
	// See https://kubernetes.io/blog/2021/08/27/minreadyseconds-statefulsets/
	annoKeyTiDBMinReadySeconds = "tidb.pingcap.com/tidb-min-ready-seconds"
)

type tidbUpgrader struct {
	deps *controller.Dependencies
}

// NewTiDBUpgrader returns a tidb Upgrader
func NewTiDBUpgrader(deps *controller.Dependencies) Upgrader {
	return &tidbUpgrader{
		deps: deps,
	}
}

func (u *tidbUpgrader) Upgrade(tc *v1alpha1.TidbCluster, oldSet *apps.StatefulSet, newSet *apps.StatefulSet) error {
	// when scale replica to 0 , all nodes crash and tidb is in upgrade phase, this method will throw error about pod is upgrade.
	// so  directly return nil when scale replica to 0.
	if tc.Spec.TiDB.Replicas == int32(0) {
		return nil
	}

	ns := tc.GetNamespace()
	tcName := tc.GetName()

	if tc.Status.PD.Phase == v1alpha1.UpgradePhase || tc.Status.PD.Phase == v1alpha1.ScalePhase ||
		tc.Status.TiKV.Phase == v1alpha1.UpgradePhase || tc.Status.TiKV.Phase == v1alpha1.ScalePhase ||
		tc.Status.TiFlash.Phase == v1alpha1.UpgradePhase || tc.Status.TiFlash.Phase == v1alpha1.ScalePhase ||
		tc.Status.Pump.Phase == v1alpha1.UpgradePhase || tc.Status.Pump.Phase == v1alpha1.ScalePhase ||
		tc.TiDBScaling() {
		klog.Infof("TidbCluster: [%s/%s]'s pd status is %s, "+
			"tikv status is %s, tiflash status is %s, pump status is %s, "+
			"tidb status is %s, can not upgrade tidb",
			ns, tcName,
			tc.Status.PD.Phase, tc.Status.TiKV.Phase, tc.Status.TiFlash.Phase,
			tc.Status.Pump.Phase, tc.Status.TiDB.Phase)
		_, podSpec, err := GetLastAppliedConfig(oldSet)
		if err != nil {
			return err
		}
		newSet.Spec.Template.Spec = *podSpec
		return nil
	}

	tc.Status.TiDB.Phase = v1alpha1.UpgradePhase
	if err := u.ensureSmoothUpgradeStarted(tc, oldSet, newSet); err != nil {
		return err
	}
	if !templateEqual(newSet, oldSet) {
		return nil
	}

	if oldSet.Spec.UpdateStrategy.Type == apps.OnDeleteStatefulSetStrategyType || oldSet.Spec.UpdateStrategy.RollingUpdate == nil {
		// Manually bypass tidb-operator to modify statefulset directly, such as modify tidb statefulset's RollingUpdate strategy to OnDelete strategy,
		// or set RollingUpdate to nil, skip tidb-operator's rolling update logic in order to speed up the upgrade in the test environment occasionally.
		// If we encounter this situation, we will let the native statefulset controller do the upgrade completely, which may be unsafe for upgrading tidb.
		// Therefore, in the production environment, we should try to avoid modifying the tidb statefulset update strategy directly.
		newSet.Spec.UpdateStrategy = oldSet.Spec.UpdateStrategy
		klog.Warningf("tidbcluster: [%s/%s] tidb statefulset %s UpdateStrategy has been modified manually", ns, tcName, oldSet.GetName())
		return nil
	}

	if newSet.Spec.UpdateStrategy.Type == apps.OnDeleteStatefulSetStrategyType {
		// The new statefulset asks for OnDelete (a volume replacement is in
		// progress, or the strategy is configured), which is written only
		// after this call. No pod is restarted for the update under OnDelete,
		// so there is nothing to do here: do not delete pods, and do not set
		// a partition, because the API server rejects a rollingUpdate block
		// together with OnDelete.
		return nil
	}

	minReadySeconds := 0
	s, ok := tc.Annotations[annoKeyTiDBMinReadySeconds]
	if ok {
		i, err := strconv.Atoi(s)
		if err != nil {
			klog.Warningf("tidbcluster: [%s/%s] annotation %s should be an integer: %v", ns, tcName, annoKeyTiDBMinReadySeconds, err)
		} else {
			minReadySeconds = i
		}
	}

	mngerutils.SetUpgradePartition(newSet, *oldSet.Spec.UpdateStrategy.RollingUpdate.Partition)
	podOrdinals := helper.GetPodOrdinals(*oldSet.Spec.Replicas, oldSet).List()

	// how many serving pods the rolling update may take out of service at the
	// same time; at least one pod is always kept out of the restart window.
	// The budget is based on the StatefulSet replica count, like the native
	// maxUnavailable, not on the number of ordinals (which delete-slots can
	// inflate).
	replicas := int(*oldSet.Spec.Replicas)
	maxUnavailable := 1
	if replicas > 1 {
		maxUnavailable = tc.Spec.TiDB.GetUpgradeMaxUnavailable(replicas)
		if maxUnavailable > replicas-1 {
			maxUnavailable = replicas - 1
		}
	}
	if maxUnavailable > 1 {
		return u.upgradeParallel(tc, oldSet, newSet, podOrdinals, minReadySeconds, maxUnavailable)
	}

	for _i := len(podOrdinals) - 1; _i >= 0; _i-- {
		i := podOrdinals[_i]
		podName := tidbPodName(tcName, i)
		pod, err := u.deps.PodLister.Pods(ns).Get(podName)
		if err != nil {
			return fmt.Errorf("tidbUpgrader.Upgrade: failed to get pods %s for cluster %s/%s, error: %s", podName, ns, tcName, err)
		}
		revision, exist := pod.Labels[apps.ControllerRevisionHashLabelKey]
		if !exist {
			return controller.RequeueErrorf("tidbcluster: [%s/%s]'s tidb pod: [%s] has no label: %s", ns, tcName, podName, apps.ControllerRevisionHashLabelKey)
		}

		if revision == tc.Status.TiDB.StatefulSet.UpdateRevision {
			if !k8s.IsPodAvailable(pod, int32(minReadySeconds), metav1.Now()) {
				readyCond := k8s.GetPodReadyCondition(pod.Status)
				if readyCond == nil || readyCond.Status != corev1.ConditionTrue {
					return controller.RequeueErrorf("tidbcluster: [%s/%s]'s upgraded tidb pod: [%s] is not ready", ns, tcName, podName)

				}
				return controller.RequeueErrorf("tidbcluster: [%s/%s]'s upgraded tidb pod: [%s] is not available, last transition time is %v", ns, tcName, podName, readyCond.LastTransitionTime)
			}
			if member, exist := tc.Status.TiDB.Members[podName]; !exist || !member.Health {
				return controller.RequeueErrorf("tidbcluster: [%s/%s]'s tidb upgraded pod: [%s] is not ready", ns, tcName, podName)
			}
			continue
		}
		return u.upgradeTiDBPod(tc, i, newSet)
	}

	return nil
}

func (u *tidbUpgrader) upgradeTiDBPod(tc *v1alpha1.TidbCluster, ordinal int32, newSet *apps.StatefulSet) error {
	mngerutils.SetUpgradePartition(newSet, ordinal)
	return nil
}

// upgradeParallel is the rolling update used when
// spec.tidb.upgradePolicy.maxUnavailable resolves to more than 1.
//
// The statefulset controllers delete only one outdated pod per sync, so a
// lower partition alone still restarts pods one at a time: the operator
// deletes the exposed outdated pods itself, and with the default Parallel pod
// management policy they are recreated concurrently. Pods of any revision
// that are not available count against maxUnavailable; restarting an outdated
// pod that is not ready consumes nothing extra, taking down a ready one always
// needs room in the budget.
func (u *tidbUpgrader) upgradeParallel(tc *v1alpha1.TidbCluster, oldSet *apps.StatefulSet, newSet *apps.StatefulSet, podOrdinals []int32, minReadySeconds int, maxUnavailable int) error {
	ns := tc.GetNamespace()
	tcName := tc.GetName()

	// pods that are not available, whatever their revision
	unavailable := 0
	// requeue message for the first (largest ordinal) pod found unavailable
	blocked := ""
	// outdated pods, largest ordinal first
	type candidate struct {
		ordinal int32
		pod     *corev1.Pod
		// ready: the pod serves SQL, so taking it down needs the budget
		ready bool
		// available: ready, past minReadySeconds and healthy in the status;
		// a pod that is not available is counted in unavailable
		available bool
	}
	var pending []candidate

	for _i := len(podOrdinals) - 1; _i >= 0; _i-- {
		i := podOrdinals[_i]
		podName := tidbPodName(tcName, i)
		pod, err := u.deps.PodLister.Pods(ns).Get(podName)
		if err != nil {
			if errors.IsNotFound(err) {
				// deleted for the upgrade and not recreated yet
				unavailable++
				if blocked == "" {
					blocked = fmt.Sprintf("tidbcluster: [%s/%s]'s tidb pod: [%s] is being recreated", ns, tcName, podName)
				}
				continue
			}
			return fmt.Errorf("tidbUpgrader.Upgrade: failed to get pods %s for cluster %s/%s, error: %s", podName, ns, tcName, err)
		}
		if pod.DeletionTimestamp != nil {
			unavailable++
			if blocked == "" {
				blocked = fmt.Sprintf("tidbcluster: [%s/%s]'s tidb pod: [%s] is terminating", ns, tcName, podName)
			}
			continue
		}
		revision, exist := pod.Labels[apps.ControllerRevisionHashLabelKey]
		if !exist {
			return controller.RequeueErrorf("tidbcluster: [%s/%s]'s tidb pod: [%s] has no label: %s", ns, tcName, podName, apps.ControllerRevisionHashLabelKey)
		}

		ready := k8s.IsPodReady(pod)
		available := k8s.IsPodAvailable(pod, int32(minReadySeconds), metav1.Now())
		if available {
			if member, exist := tc.Status.TiDB.Members[podName]; !exist || !member.Health {
				available = false
			}
		}
		if revision == tc.Status.TiDB.StatefulSet.UpdateRevision {
			if !available {
				unavailable++
				if blocked == "" {
					blocked = fmt.Sprintf("tidbcluster: [%s/%s]'s upgraded tidb pod: [%s] is not ready", ns, tcName, podName)
				}
			}
			continue
		}
		if !available {
			unavailable++
			if blocked == "" {
				state := "not ready"
				if ready {
					state = "ready but not available"
				}
				blocked = fmt.Sprintf("tidbcluster: [%s/%s]'s outdated tidb pod: [%s] is %s", ns, tcName, podName, state)
			}
		}
		pending = append(pending, candidate{ordinal: i, pod: pod, ready: ready, available: available})
	}

	if len(pending) == 0 {
		if blocked != "" {
			// all pods updated, some still not serving: keep requeueing
			return controller.RequeueErrorf("%s", blocked)
		}
		return nil
	}

	// Expose the largest outdated ordinals: a pod that is not ready is free,
	// even when more pods are down than the budget allows (otherwise pods
	// broken at the old revision at the top of the range could never
	// receive a fixed one). A ready pod serves SQL, so it is taken down only
	// while the unavailable pods, itself included, fit the budget. That
	// holds for a ready pod that is not available too (inside
	// minReadySeconds, or not healthy in the status): it is already counted
	// in unavailable and is not counted twice. The partition exposes a
	// contiguous range, so a down outdated pod below a ready one waits
	// until the budget has room for the ready pods above it.
	selected := 0
	for _, c := range pending {
		if c.ready {
			used := unavailable
			if c.available {
				used++
			}
			if used > maxUnavailable {
				break
			}
			unavailable = used
		}
		selected++
	}
	if selected == 0 {
		return controller.RequeueErrorf("%s", blocked)
	}
	mngerutils.SetUpgradePartition(newSet, pending[selected-1].ordinal)

	// The lowered partition is persisted only after this sync; a pod deleted
	// before that would be recreated at the OLD revision. Delete only what
	// the persisted partition already exposes, the rest on the next sync.
	persistedPartition := *oldSet.Spec.UpdateStrategy.RollingUpdate.Partition
	for _, c := range pending[:selected] {
		if c.ordinal < persistedPartition {
			continue
		}
		if !c.ready {
			// Selected for free because the cache showed it as not ready. It
			// may have turned ready since, and deleting it would then take a
			// serving pod down without charging the budget: read it from the
			// API server and leave a ready pod to the next sync, which
			// charges it.
			live, err := u.deps.KubeClientset.CoreV1().Pods(ns).Get(context.TODO(), c.pod.Name, metav1.GetOptions{})
			if err != nil {
				if errors.IsNotFound(err) {
					klog.Infof("tidbcluster: [%s/%s] tidb pod: [%s] is already gone, skipping its deletion", ns, tcName, c.pod.Name)
					continue
				}
				return fmt.Errorf("tidbUpgrader.Upgrade: failed to get pod %s for parallel upgrade of cluster %s/%s, error: %s", c.pod.Name, ns, tcName, err)
			}
			if live.UID == c.pod.UID && k8s.IsPodReady(live) {
				klog.Infof("tidbcluster: [%s/%s] tidb pod: [%s] became ready after it was selected as down, skipping its deletion", ns, tcName, c.pod.Name)
				continue
			}
		}
		// the UID precondition keeps a stale cache entry from deleting the
		// pod's replacement
		opts := metav1.DeleteOptions{Preconditions: metav1.NewUIDPreconditions(string(c.pod.UID))}
		if err := u.deps.KubeClientset.CoreV1().Pods(ns).Delete(context.TODO(), c.pod.Name, opts); err != nil {
			if errors.IsNotFound(err) || errors.IsConflict(err) {
				klog.Infof("tidbcluster: [%s/%s] tidb pod: [%s] is already gone or replaced, skipping its deletion", ns, tcName, c.pod.Name)
				continue
			}
			return fmt.Errorf("tidbUpgrader.Upgrade: failed to delete pod %s for parallel upgrade of cluster %s/%s, error: %s", c.pod.Name, ns, tcName, err)
		}
		klog.Infof("tidbcluster: [%s/%s] deleted tidb pod: [%s] for parallel rolling update (maxUnavailable=%d)", ns, tcName, c.pod.Name, maxUnavailable)
	}
	return nil
}

type fakeTiDBUpgrader struct{}

// NewFakeTiDBUpgrader returns a fake tidb upgrader
func NewFakeTiDBUpgrader() Upgrader {
	return &fakeTiDBUpgrader{}
}

func (u *fakeTiDBUpgrader) Upgrade(tc *v1alpha1.TidbCluster, _ *apps.StatefulSet, _ *apps.StatefulSet) error {
	tc.Status.TiDB.Phase = v1alpha1.UpgradePhase
	return nil
}
