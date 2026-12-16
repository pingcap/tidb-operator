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

package waiter

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	kuberuntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/tools/cache"
	watchtools "k8s.io/client-go/tools/watch"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/apicall"
	coreutil "github.com/pingcap/tidb-operator/v2/pkg/apiutil/core/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/client"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
	"github.com/pingcap/tidb-operator/v2/third_party/kubernetes/pkg/controller/statefulset"
)

type podInfo struct {
	name         string
	uid          string
	creationTime metav1.Time
	deletionTime metav1.Time
	terminating  bool
}

// WaitPodsRollingUpdateOnce observes pods until the context ends or timeout expires.
// If noRestart is true, only scaling is expected; retained pods must not be
// recreated during observation.
// nolint: gocyclo // optimize later
func WaitPodsRollingUpdateOnce[
	S scope.Group[F, T],
	F client.Object,
	T runtime.Group,
](
	ctx context.Context,
	c client.Client,
	g F,
	to int,
	surge int,
	noRestart bool,
	timeout time.Duration,
	synced chan struct{},
) error {
	ctx, cancel := watchtools.ContextWithOptionalTimeout(ctx, timeout)
	defer cancel()

	podMap, err := generatePodInfoMapByWatch[S](ctx, c, g, synced)
	if err != nil {
		return err
	}

	infos := []podInfo{}
	for _, v := range podMap {
		infos = append(infos, v)
	}
	return checkPodsRollingUpdateOnce(infos, int(coreutil.Replicas[S](g)), to, surge, noRestart)
}

func checkPodsRollingUpdateOnce(infos []podInfo, from, to, surge int, noRestart bool) error {
	sortPodInfos(infos)
	detail := strings.Builder{}
	for _, info := range infos {
		if info.deletionTime.IsZero() {
			detail.WriteString(fmt.Sprintf("%v(%v) created at %s\n", info.name, info.uid, info.creationTime))
		} else {
			detail.WriteString(fmt.Sprintf("%v(%v) created at %s, deleted at %s\n", info.name, info.uid, info.creationTime, info.deletionTime))
		}
	}

	var scaleOut, scaleIn, rollingUpdateTimes int

	delta := to - from

	if delta > 0 {
		scaleOut = delta + surge
		scaleIn = surge
		rollingUpdateTimes = from - scaleIn
	}
	if delta == 0 {
		scaleOut = surge
		scaleIn = surge
		rollingUpdateTimes = from - scaleIn
	}

	if delta < 0 {
		scaleOut = 0
		scaleIn = -delta
		rollingUpdateTimes = from - scaleIn
	}

	unchanged := 0
	if noRestart {
		scaleOut = max(to-from, 0)
		scaleIn = max(from-to, 0)
		rollingUpdateTimes = 0
		unchanged = min(from, to)
	}
	expected := scaleOut + scaleIn + 2*rollingUpdateTimes + unchanged
	if scaleOut < 0 || scaleIn < 0 || rollingUpdateTimes < 0 || unchanged < 0 || len(infos) != expected {
		return fmt.Errorf("expect %v pods info, now only %v, detail:\n%v", expected, len(infos), detail.String())
	}

	for i := range scaleOut {
		if !infos[i].deletionTime.IsZero() || (noRestart && infos[i].terminating) {
			return fmt.Errorf("expect scale out %v pods before rolling update, detail:\n%v", scaleOut, detail.String())
		}
	}

	infos = infos[scaleOut:]

	for i := range scaleIn {
		if infos[len(infos)-1-i].deletionTime.IsZero() {
			return fmt.Errorf("expect scale in %v pods after rolling update, detail:\n%v", scaleIn, detail.String())
		}
	}
	infos = infos[:len(infos)-scaleIn]

	for i := range unchanged {
		if !infos[i].deletionTime.IsZero() || infos[i].terminating {
			return fmt.Errorf("pod %s(%s) should not be deleted, detail:\n%v", infos[i].name, infos[i].uid, detail.String())
		}
	}

	for i := range rollingUpdateTimes {
		// skip if surge > 0 (no in place update) is larger than 0 (e.g. TiDB)
		// NOTE: add new opt(no in place update) if some workloads support surge > 0 and in place update at the same time
		if surge == 0 {
			if infos[2*i].name != infos[2*i+1].name {
				return fmt.Errorf("pod may be restarted at same time, detail:\n%v", detail.String())
			}
		}

		if infos[2*i].deletionTime.IsZero() {
			return fmt.Errorf("pod should be deleted, detail:\n%v", detail.String())
		}
		if !infos[2*i+1].deletionTime.IsZero() {
			return fmt.Errorf("pod should not be deleted, detail:\n%v", detail.String())
		}
	}

	return nil
}

func generatePodInfoMapByWatch[
	S scope.Group[F, T],
	F client.Object,
	T runtime.Group,
](ctx context.Context, c client.Client, g F, synced chan struct{}) (map[string]podInfo, error) {
	podMap := map[string]podInfo{}
	lw := newListWatch[S](ctx, c, g)
	initialized := false
	_, err := watchtools.UntilWithSync(ctx, lw, &corev1.Pod{}, func(store cache.Store) (bool, error) {
		for _, obj := range store.List() {
			pod := obj.(*corev1.Pod)
			podMap[string(pod.UID)] = podInfo{
				name: pod.Name, uid: string(pod.UID), creationTime: pod.CreationTimestamp,
				terminating: !pod.DeletionTimestamp.IsZero(),
			}
		}
		initialized = true
		if synced != nil {
			close(synced)
		}
		return false, nil
	}, func(event watch.Event) (bool, error) {
		pod, ok := event.Object.(*corev1.Pod)
		if !ok {
			// ignore events without pod
			return false, nil
		}

		info, ok := podMap[string(pod.UID)]
		if !ok {
			info = podInfo{
				name:         pod.Name,
				uid:          string(pod.UID),
				creationTime: pod.CreationTimestamp,
			}
		}
		info.terminating = info.terminating || !pod.DeletionTimestamp.IsZero()

		// Use DeletionTimestamp can only get the deleting time.
		// If the new pod is created immediately after the old one is deleted, the test is also passed
		//
		// NOTE: It may be fixed by https://github.com/kubernetes/kubernetes/pull/122646
		// Keep this code to use DeletionTimestamp after the previous PR is released
		//
		// if !pod.DeletionTimestamp.IsZero() && pod.DeletionGracePeriodSeconds != nil && *pod.DeletionGracePeriodSeconds == 0 {
		// 	info.deletionTime = *pod.DeletionTimestamp
		// }
		if event.Type == watch.Deleted {
			info.deletionTime = metav1.Now()
		}

		podMap[string(pod.UID)] = info

		return false, nil
	})

	if !wait.Interrupted(err) {
		return nil, fmt.Errorf("watch stopped unexpected: %w", err)
	}

	if !initialized {
		return nil, fmt.Errorf("pod watch stopped before initial synchronization: %w", err)
	}
	return podMap, nil
}

func newListWatch[
	S scope.Group[F, T],
	F client.Object,
	T runtime.Group,
](ctx context.Context, c client.Client, g F) cache.ListerWatcher {
	lw := &cache.ListWatch{
		ListFunc: func(options metav1.ListOptions) (kuberuntime.Object, error) {
			list := &corev1.PodList{}
			if err := c.List(ctx, list, &client.ListOptions{
				Namespace: g.GetNamespace(),
				LabelSelector: labels.SelectorFromSet(labels.Set{
					v1alpha1.LabelKeyCluster:   coreutil.Cluster[S](g),
					v1alpha1.LabelKeyGroup:     g.GetName(),
					v1alpha1.LabelKeyComponent: scope.Component[S](),
				}),
				Raw: &options,
			}); err != nil {
				return nil, err
			}
			return list, nil
		},
		WatchFunc: func(options metav1.ListOptions) (watch.Interface, error) {
			list := &corev1.PodList{}
			return c.Watch(ctx, list, &client.ListOptions{
				Namespace: g.GetNamespace(),
				LabelSelector: labels.SelectorFromSet(labels.Set{
					v1alpha1.LabelKeyCluster:   coreutil.Cluster[S](g),
					v1alpha1.LabelKeyGroup:     g.GetName(),
					v1alpha1.LabelKeyComponent: scope.Component[S](),
				}),
				Raw: &options,
			})
		},
	}

	return lw
}

func sortPodInfos(infos []podInfo) {
	slices.SortFunc(infos, func(a podInfo, b podInfo) int {
		if a.deletionTime.IsZero() && b.deletionTime.IsZero() {
			return a.creationTime.Compare(b.creationTime.Time)
		}
		if a.deletionTime.IsZero() {
			if a.creationTime.Before(&b.deletionTime) {
				return -1
			} else {
				return 1
			}
		}
		if b.deletionTime.IsZero() {
			if a.deletionTime.After(b.creationTime.Time) {
				return 1
			} else {
				return -1
			}
		}
		return a.deletionTime.Compare(b.deletionTime.Time)
	})
}

func WaitForPodsReady[
	S scope.Group[F, T],
	F client.Object,
	T runtime.Group,
](ctx context.Context, c client.Client, g F, timeout time.Duration) error {
	return WaitForPodsCondition[S](ctx, c, g, func(pod *corev1.Pod) error {
		if pod.Status.Phase != corev1.PodRunning {
			return fmt.Errorf("%s/%s pod %s is not running, current phase: %s", g.GetNamespace(), g.GetName(), pod.Name, pod.Status.Phase)
		}
		for i := range pod.Status.Conditions {
			cond := &pod.Status.Conditions[i]
			if cond.Type != corev1.PodReady {
				continue
			}
			if cond.Status != corev1.ConditionTrue {
				return fmt.Errorf("%s/%s pod %s is not ready, current status: %s, reason: %v, message: %v",
					g.GetNamespace(),
					g.GetName(),
					pod.Name,
					cond.Status,
					cond.Reason,
					cond.Message,
				)
			}
		}
		return nil
	}, timeout)
}

// WaitForPodsRecreated check all pods are created after change time
// TODO(liubo02): changeTime should be changed to pods, check all input pods not exist
func WaitForPodsRecreated[
	S scope.Group[F, T],
	F client.Object,
	T runtime.Group,
](
	ctx context.Context,
	c client.Client,
	g F,
	changeTime time.Time,
	timeout time.Duration,
) error {
	return WaitForPodsCondition[S](ctx, c, g, func(pod *corev1.Pod) error {
		if pod.CreationTimestamp.Time.Before(changeTime) {
			return fmt.Errorf("pod %s/%s is created at %v before change time %v", pod.Namespace, pod.Name, pod.CreationTimestamp, changeTime)
		}
		return nil
	}, timeout)
}

func WaitForPodsCondition[
	S scope.Group[F, T],
	F client.Object,
	T runtime.Group,
](
	ctx context.Context,
	c client.Client,
	obj F,
	cond func(pod *corev1.Pod) error,
	timeout time.Duration,
) error {
	g := scope.From[S](obj)
	list := corev1.PodList{}
	return WaitForList(ctx, c, &list, func() error {
		if len(list.Items) != int(g.Replicas()) {
			return fmt.Errorf("%s/%s replicas %d not equal to %d", g.GetNamespace(), g.GetName(), len(list.Items), g.Replicas())
		}
		for i := range list.Items {
			pod := &list.Items[i]
			if err := cond(pod); err != nil {
				return err
			}
		}

		return nil
	}, timeout, client.InNamespace(g.GetNamespace()), client.MatchingLabels{
		v1alpha1.LabelKeyCluster:   g.Cluster(),
		v1alpha1.LabelKeyGroup:     g.GetName(),
		v1alpha1.LabelKeyComponent: g.Component(),
	})
}

func WaitForPodsDeleted[
	S scope.Group[F, T],
	F client.Object,
	T runtime.Group,
](ctx context.Context, c client.Client, g F, timeout time.Duration) error {
	var lastErr error
	if err := wait.PollUntilContextTimeout(ctx, Poll, timeout, true, func(ctx context.Context) (bool, error) {
		list, err := apicall.ListPods[S](ctx, c, g)
		if err != nil {
			return false, fmt.Errorf("can't list pods for group %s/%s: %w", g.GetNamespace(), g.GetName(), err)
		}
		if len(list) != 0 {
			lastErr = fmt.Errorf("group %s/%s still has %d pods", g.GetNamespace(), g.GetName(), len(list))
			return false, nil
		}

		return true, nil
	}); err != nil {
		if wait.Interrupted(err) {
			return fmt.Errorf("wait for group %s/%s pods deleted timeout: %w", g.GetNamespace(), g.GetName(), lastErr)
		}

		return fmt.Errorf("can't wait for group %s/%s pods deleted, error: %w", g.GetNamespace(), g.GetName(), err)
	}

	return nil
}

func MaxPodsCreateTimestamp[
	S scope.Group[F, T],
	F client.Object,
	T runtime.Group,
](
	ctx context.Context,
	c client.Client,
	g F,
) (*time.Time, error) {
	list, err := apicall.ListPods[S](ctx, c, g)
	if err != nil {
		return nil, err
	}
	maxTime := &time.Time{}
	for _, pod := range list {
		if pod.CreationTimestamp.After(*maxTime) {
			maxTime = &pod.CreationTimestamp.Time
		}
	}

	m := maxTime.Add(time.Second)
	return &m, nil
}

// WaitForPodReadyInNamespace waits the given timeout duration for the
// specified pod to be ready and running.
func WaitForPodReadyInNamespace(ctx context.Context, c client.Client, pod *corev1.Pod, timeout time.Duration) error {
	return WaitForObjectV2(ctx, c, pod, func() (bool, error) {
		switch pod.Status.Phase {
		case corev1.PodFailed, corev1.PodSucceeded:
			return true, fmt.Errorf("pod is %v", pod.Status.Phase)
		case corev1.PodRunning:
			return statefulset.IsPodReady(pod), nil
		}
		return false, fmt.Errorf("pod is %v", pod.Status.Phase)
	}, timeout)
}
