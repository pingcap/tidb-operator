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

package common

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	metav1alpha1 "github.com/pingcap/tidb-operator/api/v2/meta/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/apicall"
	coreutil "github.com/pingcap/tidb-operator/v2/pkg/apiutil/core/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/client"
	"github.com/pingcap/tidb-operator/v2/pkg/features"
	"github.com/pingcap/tidb-operator/v2/pkg/pdapi/v1"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
	stateutil "github.com/pingcap/tidb-operator/v2/pkg/state"
	pdm "github.com/pingcap/tidb-operator/v2/pkg/timanager/pd"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/k8s"
	maputil "github.com/pingcap/tidb-operator/v2/pkg/utils/map"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/task/v3"
	"github.com/pingcap/tidb-operator/v2/pkg/utils/tracker"
)

func TaskSuspendPod(state stateutil.Pod, c client.Client) task.Task {
	return task.NameTaskFunc("SuspendPod", func(ctx context.Context) task.Result {
		pod := state.Pod()
		if pod == nil {
			return task.Complete().With("pod has been deleted")
		}
		if !pod.GetDeletionTimestamp().IsZero() {
			return task.Complete().With("pod has been terminating")
		}
		if err := c.Delete(ctx, pod); err != nil {
			if errors.IsNotFound(err) {
				return task.Complete().With("pod is deleted")
			}
			return task.Fail().With("can't delete pod %s/%s: %v", pod.Namespace, pod.Name, err)
		}

		return task.Retry(task.DefaultRequeueAfter).With("pod is deleting")
	})
}

type taskContextObjectState[F client.Object] interface {
	stateutil.Key
	stateutil.WObject[F]
}

func TaskContextObject[F runtime.ClientObject[O], O any](state taskContextObjectState[F], c client.Client) task.Task {
	return task.NameTaskFunc("ContextObject", func(ctx context.Context) task.Result {
		key := state.Key()
		var obj F = new(O)
		if err := c.Get(ctx, key, obj); err != nil {
			if !errors.IsNotFound(err) {
				return task.Fail().With("can't get %s: %v", key, err)
			}

			return task.Complete().With("obj %s does not exist", key)
		}
		state.SetObject(obj)
		return task.Complete().With("object %s/%s(rv: %s) is set",
			obj.GetNamespace(),
			obj.GetName(),
			obj.GetResourceVersion(),
		)
	})
}

type InstanceSliceNewer[S scope.Scheme, F, I client.Object] interface {
	stateutil.ScopedObject[S, F]
	stateutil.WInstanceSlice[I]
}

// TaskContextSlice init instance slice in state by the group
func TaskContextSlice[
	S scope.GroupInstance[GF, GT, IS],
	IS scope.List[IL, I],
	GF client.Object,
	GT runtime.Group,
	IL client.ObjectList,
	I client.Object,
](state InstanceSliceNewer[S, GF, I], c client.Client) task.Task {
	return task.NameTaskFunc("ContextSlice", func(ctx context.Context) task.Result {
		g := state.Object()
		objs, err := apicall.ListInstances[S](ctx, c, g)
		if err != nil {
			return task.Fail().With("cannot get instance slice: %v", err)
		}

		state.SetInstanceSlice(objs)
		return task.Complete().With("instance slice is set")
	})
}

// TaskContextPeerSlice init peer instance slice in state by the instance
func TaskContextPeerSlice[
	S scope.InstanceList[F, T, L],
	F client.Object,
	T runtime.Instance,
	L client.ObjectList,
](state InstanceSliceNewer[S, F, F], c client.Client) task.Task {
	return task.NameTaskFunc("ContextPeerSlice", func(ctx context.Context) task.Result {
		in := state.Object()
		objs, err := apicall.ListPeerInstances[S](ctx, c, in)
		if err != nil {
			return task.Fail().With("cannot get peer instance slice: %v", err)
		}

		state.SetInstanceSlice(objs)
		return task.Complete().With("peer instance slice is set")
	})
}

type taskContextClusterInstanceSliceState[F client.Object] interface {
	stateutil.Cluster
	stateutil.WInstanceSlice[F]
}

// TaskContextClusterInstanceSlice lists instances of the requested component
// across all groups in the cluster, regardless of the reconciled object's type.
func TaskContextClusterInstanceSlice[
	S scope.InstanceList[F, T, L],
	F client.Object,
	T runtime.Instance,
	L client.ObjectList,
](state taskContextClusterInstanceSliceState[F], c client.Client) task.Task {
	return task.NameTaskFunc("ContextClusterInstanceSlice", func(ctx context.Context) task.Result {
		cluster := state.Cluster()
		instances, err := apicall.ListClusterInstances[S](ctx, c, cluster.Namespace, cluster.Name)
		if err != nil {
			return task.Fail().With("cannot list %s instances: %v", scope.Component[S](), err)
		}
		state.SetInstanceSlice(instances)
		return task.Complete().With("found %d %s instances", len(instances), scope.Component[S]())
	})
}

type taskContextClusterGroupSliceState[F client.Object] interface {
	stateutil.Cluster
	stateutil.WGroupSlice[F]
}

// TaskContextClusterGroupSlice lists all groups of a component in the cluster.
func TaskContextClusterGroupSlice[
	S scope.GroupList[F, T, L],
	F client.Object,
	T runtime.Group,
	L client.ObjectList,
](state taskContextClusterGroupSliceState[F], c client.Client) task.Task {
	return task.NameTaskFunc("ContextClusterGroupSlice", func(ctx context.Context) task.Result {
		cluster := state.Cluster()
		groups, err := apicall.ListGroups[S](ctx, c, cluster.Namespace, cluster.Name)
		if err != nil {
			return task.Fail().With("cannot list %s groups: %v", scope.Component[S](), err)
		}
		state.SetGroupSlice(groups)
		return task.Complete().With("found %d %s groups", len(groups), scope.Component[S]())
	})
}

type taskContextClusterState[S scope.Scheme, F client.Object] interface {
	stateutil.ScopedObject[S, F]
	stateutil.WCluster
}

func TaskContextCluster[
	S scope.Object[F, T],
	F client.Object,
	T runtime.Object,
](state taskContextClusterState[S, F], c client.Client) task.Task {
	return task.NameTaskFunc("ContextCluster", func(ctx context.Context) task.Result {
		cluster, err := apicall.GetCluster[S](ctx, c, state.Object())
		if err != nil {
			return task.Fail().With("cannot get cluster: %v", err)
		}
		state.SetCluster(cluster)
		return task.Complete().With("cluster is set")
	})
}

type taskContextFeatureGatesState[S scope.Scheme, F client.Object] interface {
	stateutil.ScopedObject[S, F]
	stateutil.Cluster
	stateutil.WFeatureGates
}

// TaskContextFeatureGates resolves the effective feature gates once the object and cluster are loaded.
func TaskContextFeatureGates[
	S scope.Object[F, T],
	F client.Object,
	T runtime.Object,
](state taskContextFeatureGatesState[S, F]) task.Task {
	return task.NameTaskFunc("ContextFeatureGates", func(context.Context) task.Result {
		gates := features.NewFromObject[S](state.Object())
		if !gates.Enabled(metav1alpha1.FeatureModification) {
			gates = features.NewFromCluster(state.Cluster().Spec.FeatureGates)
		}
		state.SetFeatureGates(gates)
		return task.Complete().With("feature gates are set")
	})
}

// TaskValidateInstanceName guards tasks that derive names or addresses from an instance name.
func TaskValidateInstanceName[F client.Object](state stateutil.Object[F]) task.Task {
	return task.NameTaskFunc("ValidateInstanceName", func(ctx context.Context) task.Result {
		if err := coreutil.ValidateInstanceName(state.Object().GetName()); err != nil {
			return task.Fail().With("invalid instance: %v", err)
		}
		return task.Complete().With("instance name is valid")
	})
}

type taskContextPodState[S scope.Scheme, F client.Object] interface {
	stateutil.ScopedObject[S, F]
	stateutil.WPod
}

func TaskContextPod[
	S scope.Instance[F, T],
	F client.Object,
	T runtime.Instance,
](state taskContextPodState[S, F], c client.Client) task.Task {
	return task.NameTaskFunc("ContextPod", func(ctx context.Context) task.Result {
		pod, err := apicall.GetPod[S](ctx, c, state.Object())
		if err != nil {
			if errors.IsNotFound(err) {
				return task.Complete().With("pod doesn't exist")
			}
			return task.Fail().With("cannot get pod: %v", err)
		}

		state.SetPod(pod)
		return task.Complete().With("pod is set")
	})
}

type taskServerLabelsState[S scope.Scheme, F client.Object] interface {
	stateutil.ScopedObject[S, F]
	stateutil.Pod
	stateutil.Cluster
}

func TaskServerLabels[
	S scope.Instance[F, T],
	F client.Object,
	T runtime.Instance,
](
	state taskServerLabelsState[S, F],
	c client.Client,
	m pdm.PDClientManager,
	setLabelsFunc func(context.Context, map[string]string) error,
) task.Task {
	return task.NameTaskFunc("ServerLabels", func(ctx context.Context) task.Result {
		pdc, ok := pdm.GetSyncedClient(m, state.Cluster())
		if !ok {
			// TiDB and TiProxy do not watch PD cache events, so sync completion
			// must not depend on another resource change to trigger reconciliation.
			return task.Retry(task.DefaultRequeueAfter).With("wait for pd client caches to sync")
		}

		pod := state.Pod()
		if pod == nil || state.IsPodTerminating() {
			return task.Wait().With("skip sync server labels as the pod is nil or terminating")
		}

		if pod.Spec.NodeName == "" {
			return task.Wait().With("skip sync server labels as the pod is not scheduled")
		}

		// TODO: too many API calls to PD?
		pdCfg, err := getPDConfig(ctx, pdc.Underlay())
		if err != nil {
			return task.Fail().With("%s", err.Error())
		}

		nodeLabels, err := getNodeLabels(ctx, c, pod, pdCfg.Replication.LocationLabels)
		if err != nil {
			return task.Fail().With("%s", err.Error())
		}

		obj := state.Object()
		serverLabels := maputil.Merge(coreutil.ServerLabels[S](obj), nodeLabels)
		// TODO: is there any way to avoid unnecessary update?
		if err := setLabelsFunc(ctx, serverLabels); err != nil {
			if task.IsWaitError(err) {
				return task.Wait().With("%s", err.Error())
			}
			return task.Fail().With("failed to set server labels %v: %s", serverLabels, err)
		}

		return task.Complete().With("server labels synced")
	})
}

// getNodeLabels retrieves node labels for the given pod
func getNodeLabels(ctx context.Context, c client.Client, pod *corev1.Pod, locationLabels []string) (map[string]string, error) {
	nodeName := pod.Spec.NodeName
	var node corev1.Node
	if err := c.Get(ctx, client.ObjectKey{Name: nodeName}, &node); err != nil {
		return nil, fmt.Errorf("failed to get node %s: %w", nodeName, err)
	}

	return k8s.GetNodeLabelsForKeys(&node, locationLabels), nil
}

// getPDConfig retrieves PD configuration
func getPDConfig(ctx context.Context, pdClient pdapi.PDClient) (*pdapi.PDConfigFromAPI, error) {
	pdCfg, err := pdClient.GetConfig(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to get pd config: %w", err)
	}

	if pdCfg == nil || pdCfg.Replication == nil {
		return nil, fmt.Errorf("invalid pd config: replication config is nil")
	}

	return pdCfg, nil
}

type taskTrackState[S scope.Scheme, F client.Object] interface {
	stateutil.ScopedObject[S, F]
	stateutil.Key
}

func TaskTrack[
	S scope.Instance[F, T],
	F runtime.ClientObject[P],
	T runtime.Instance,
	P any,
](state taskTrackState[S, F], t tracker.Tracker) task.Task {
	return task.NameTaskFunc("Track", func(context.Context) task.Result {
		obj := state.Object()
		if obj == nil {
			key := state.Key()
			t.Untrack(key.Namespace, key.Name)
			return task.Complete().With("untrack deleted instance")
		}
		var group string
		owner := coreutil.OwnerGroup[S](obj)
		if owner != nil {
			group = owner.Name
		}
		t.Track(obj.GetNamespace(), obj.GetName(), group)
		return task.Complete().With("track instance %s with group %v", state.Key(), group)
	})
}

func TaskDeleteOfflinedStore[
	S scope.Instance[F, T],
	F client.Object,
	T runtime.Instance,
](state stateutil.ScopedObject[S, F], c client.Client) task.Task {
	return task.NameTaskFunc("DeleteOfflinedStore", func(ctx context.Context) task.Result {
		obj := state.Object()
		if !obj.GetDeletionTimestamp().IsZero() {
			return task.Complete().With("store is deleting")
		}
		conds := coreutil.StatusConditions[S](state.Object())
		if !meta.IsStatusConditionTrue(conds, v1alpha1.StoreOfflinedConditionType) {
			return task.Complete().With("store is not offlined")
		}
		if err := c.Delete(ctx, obj); err != nil {
			return task.Fail().With("cannot delete store: %v", err)
		}

		return task.Wait().With("wait until store deletion is watched")
	})
}
