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
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/client"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
	stateutil "github.com/pingcap/tidb-operator/v2/pkg/state"
)

type fakeState[T any] struct {
	ns   string
	name string
	obj  *T
}

func (f *fakeState[T]) Object() *T {
	return f.obj
}

func (f *fakeState[T]) SetObject(obj *T) {
	f.obj = obj
}

func (f *fakeState[T]) Key() types.NamespacedName {
	return types.NamespacedName{
		Namespace: f.ns,
		Name:      f.name,
	}
}

type fakeClusterState struct {
	s *fakeState[v1alpha1.Cluster]
}

func (f *fakeClusterState) Cluster() *v1alpha1.Cluster {
	return f.s.Object()
}

type fakePodState struct {
	s *fakeState[corev1.Pod]
}

func (f *fakePodState) Pod() *corev1.Pod {
	return f.s.Object()
}

func (f *fakePodState) IsPodTerminating() bool {
	return false
}

type fakeObjectState[
	S scope.Scheme,
	F client.Object,
] struct {
	stateutil.WithScope[S]
	obj     F
	cluster *v1alpha1.Cluster
	pod     *corev1.Pod
}

func (s *fakeObjectState[S, F]) Object() F {
	return s.obj
}

func (s *fakeObjectState[S, F]) SetCluster(c *v1alpha1.Cluster) {
	s.cluster = c
}

func (s *fakeObjectState[S, F]) Cluster() *v1alpha1.Cluster {
	return s.cluster
}

func (s *fakeObjectState[S, F]) SetPod(pod *corev1.Pod) {
	s.pod = pod
}

func (s *fakeObjectState[S, F]) DeletePod(*corev1.Pod) {
	panic("unexpected DeletePod in a context task")
}

func newFakeObjectState[
	S scope.Scheme,
	F client.Object,
](f F) *fakeObjectState[S, F] {
	return &fakeObjectState[S, F]{
		obj: f,
	}
}

type fakeServerLabelsState struct {
	stateutil.WithScope[scope.TiDB]
	obj          *v1alpha1.TiDB
	healthy      bool
	pod          *corev1.Pod
	serverLabels map[string]string
}

func (s *fakeServerLabelsState) Object() *v1alpha1.TiDB {
	return s.obj
}

func (s *fakeServerLabelsState) GetServerLabels() map[string]string {
	return s.serverLabels
}

func (s *fakeServerLabelsState) IsHealthy() bool {
	return s.healthy
}

func (s *fakeServerLabelsState) Pod() *corev1.Pod {
	return s.pod
}

func (s *fakeServerLabelsState) IsPodTerminating() bool {
	return s.pod != nil && s.pod.DeletionTimestamp != nil
}

func (s *fakeServerLabelsState) Cluster() *v1alpha1.Cluster {
	return &v1alpha1.Cluster{}
}

type ClusterStateFunc func() *v1alpha1.Cluster

func (f ClusterStateFunc) Cluster() *v1alpha1.Cluster {
	return f()
}

type ObjectStateFunc[T client.Object] func() T

func (f ObjectStateFunc[T]) Object() T {
	return f()
}
