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
	"github.com/pingcap/tidb-operator/v2/pkg/pdapi/v1"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
	stateutil "github.com/pingcap/tidb-operator/v2/pkg/state"
	pdm "github.com/pingcap/tidb-operator/v2/pkg/timanager/pd"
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

type fakeRevisionState struct {
	updateRevision  string
	currentRevision string
	collisionCount  int32
}

func (f *fakeRevisionState) Set(update, current string, collisionCount int32) {
	f.updateRevision = update
	f.currentRevision = current
	f.collisionCount = collisionCount
}

func (f *fakeRevisionState) Revision() (update, current string, collisionCount int32) {
	return f.updateRevision, f.currentRevision, f.collisionCount
}

func FakeRevisionState(update, current string, collisionCount int32) stateutil.Revision {
	return &fakeRevisionState{
		updateRevision:  update,
		currentRevision: current,
		collisionCount:  collisionCount,
	}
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

func newFakeObjectState[
	S scope.Scheme,
	F client.Object,
](f F) *fakeObjectState[S, F] {
	return &fakeObjectState[S, F]{
		obj: f,
	}
}

type fakePDClientWrapper struct {
	underlay pdapi.PDClient
}

func (f *fakePDClientWrapper) HasSynced() bool {
	return true
}

func (f *fakePDClientWrapper) MembersSynced() bool {
	return true
}

func (f *fakePDClientWrapper) Stores() pdm.StoreCache {
	return nil
}

func (f *fakePDClientWrapper) Members() pdm.MemberCache {
	return nil
}

func (f *fakePDClientWrapper) TSOMembers() pdm.TSOMemberCache {
	return nil
}

func (f *fakePDClientWrapper) Underlay() pdapi.PDClient {
	return f.underlay
}

type fakeServerLabelsState struct {
	stateutil.WithScope[scope.TiDB]
	obj          *v1alpha1.TiDB
	healthy      bool
	pod          *corev1.Pod
	serverLabels map[string]string
	pdClient     pdm.PDClient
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

func (s *fakeServerLabelsState) GetPDClient(m pdm.PDClientManager) (pdm.PDClient, bool) {
	if s.pdClient != nil {
		return s.pdClient, true
	}
	return nil, false
}

func (s *fakeServerLabelsState) SetPDClient(pdClient pdapi.PDClient) {
	s.pdClient = &fakePDClientWrapper{underlay: pdClient}
}

type ClusterStateFunc func() *v1alpha1.Cluster

func (f ClusterStateFunc) Cluster() *v1alpha1.Cluster {
	return f()
}

type ObjectStateFunc[T client.Object] func() T

func (f ObjectStateFunc[T]) Object() T {
	return f()
}
