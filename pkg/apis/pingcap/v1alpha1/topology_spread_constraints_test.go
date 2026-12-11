// Copyright 2026 PingCAP, Inc.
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

package v1alpha1

import (
	"testing"

	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/pointer"

	"github.com/pingcap/tidb-operator/pkg/apis/label"
)

// topologySpreadConstraintsForTest returns three constraints: one with defaults only, one hard
// constraint with every optional field set, and one soft constraint.
func topologySpreadConstraintsForTest() []TopologySpreadConstraint {
	return []TopologySpreadConstraint{
		{TopologyKey: "topology.kubernetes.io/zone"},
		{
			TopologyKey:        "kubernetes.io/hostname",
			MaxSkew:            2,
			MinDomains:         pointer.Int32Ptr(3),
			NodeAffinityPolicy: ptrNodeInclusionPolicy(corev1.NodeInclusionPolicyHonor),
			NodeTaintsPolicy:   ptrNodeInclusionPolicy(corev1.NodeInclusionPolicyHonor),
		},
		{
			TopologyKey:       "topology.kubernetes.io/rack",
			WhenUnsatisfiable: corev1.ScheduleAnyway,
			MaxSkew:           2,
			NodeTaintsPolicy:  ptrNodeInclusionPolicy(corev1.NodeInclusionPolicyIgnore),
			// minDomains is only valid for DoNotSchedule, so it must not be passed to the pod.
			MinDomains: pointer.Int32Ptr(3),
		},
	}
}

func TestTopologySpreadConstraints(t *testing.T) {
	g := NewGomegaWithT(t)

	type testcase struct {
		name      string
		accessor  func(tscs []TopologySpreadConstraint) ComponentAccessor
		podLabels func() label.Label
	}
	testFn := func(test *testcase, t *testing.T) {
		t.Log(test.name)

		ptscs := test.accessor(topologySpreadConstraintsForTest()).TopologySpreadConstraints()

		g.Expect(ptscs).To(HaveLen(3))
		// The label selector must match the labels the manager puts on the pods of this component.
		// Otherwise no pod is counted and the constraint takes no effect.
		for i := range ptscs {
			g.Expect(ptscs[i].LabelSelector.MatchLabels).To(Equal(map[string]string(test.podLabels())))
		}

		// An empty WhenUnsatisfiable means a hard constraint.
		g.Expect(ptscs[0].MaxSkew).To(Equal(int32(1)))
		g.Expect(ptscs[0].TopologyKey).To(Equal("topology.kubernetes.io/zone"))
		g.Expect(ptscs[0].WhenUnsatisfiable).To(Equal(corev1.DoNotSchedule))
		g.Expect(ptscs[0].MinDomains).To(BeNil())
		g.Expect(ptscs[0].NodeAffinityPolicy).To(BeNil())
		g.Expect(ptscs[0].NodeTaintsPolicy).To(BeNil())

		g.Expect(ptscs[1].MaxSkew).To(Equal(int32(2)))
		g.Expect(ptscs[1].TopologyKey).To(Equal("kubernetes.io/hostname"))
		g.Expect(ptscs[1].WhenUnsatisfiable).To(Equal(corev1.DoNotSchedule))
		g.Expect(ptscs[1].MinDomains).To(Equal(pointer.Int32Ptr(3)))
		g.Expect(ptscs[1].NodeAffinityPolicy).To(Equal(ptrNodeInclusionPolicy(corev1.NodeInclusionPolicyHonor)))
		g.Expect(ptscs[1].NodeTaintsPolicy).To(Equal(ptrNodeInclusionPolicy(corev1.NodeInclusionPolicyHonor)))

		// A soft constraint keeps maxSkew and nodeTaintsPolicy, but never minDomains.
		g.Expect(ptscs[2].MaxSkew).To(Equal(int32(2)))
		g.Expect(ptscs[2].TopologyKey).To(Equal("topology.kubernetes.io/rack"))
		g.Expect(ptscs[2].WhenUnsatisfiable).To(Equal(corev1.ScheduleAnyway))
		g.Expect(ptscs[2].MinDomains).To(BeNil())
		g.Expect(ptscs[2].NodeAffinityPolicy).To(BeNil())
		g.Expect(ptscs[2].NodeTaintsPolicy).To(Equal(ptrNodeInclusionPolicy(corev1.NodeInclusionPolicyIgnore)))
	}

	tests := []testcase{
		{
			name: "TidbCluster PD uses the cluster-level constraints when the component has none",
			accessor: func(tscs []TopologySpreadConstraint) ComponentAccessor {
				tc := &TidbCluster{
					ObjectMeta: metav1.ObjectMeta{Name: "tc"},
					Spec:       TidbClusterSpec{TopologySpreadConstraints: tscs, PD: &PDSpec{}},
				}
				return tc.BasePDSpec()
			},
			podLabels: func() label.Label {
				return label.New().Instance("tc").PD()
			},
		},
		{
			name: "TidbCluster PD: component-level constraints override the cluster-level ones",
			accessor: func(tscs []TopologySpreadConstraint) ComponentAccessor {
				tc := &TidbCluster{
					ObjectMeta: metav1.ObjectMeta{Name: "tc"},
					Spec: TidbClusterSpec{
						TopologySpreadConstraints: []TopologySpreadConstraint{{TopologyKey: "ignored"}},
						PD:                        &PDSpec{ComponentSpec: ComponentSpec{TopologySpreadConstraints: tscs}},
					},
				}
				return tc.BasePDSpec()
			},
			podLabels: func() label.Label {
				return label.New().Instance("tc").PD()
			},
		},
		{
			name: "DMCluster master",
			accessor: func(tscs []TopologySpreadConstraint) ComponentAccessor {
				dc := &DMCluster{
					ObjectMeta: metav1.ObjectMeta{Name: "dc"},
					Spec:       DMClusterSpec{TopologySpreadConstraints: tscs},
				}
				return dc.BaseMasterSpec()
			},
			podLabels: func() label.Label {
				return label.NewDM().Instance("dc").DMMaster()
			},
		},
		{
			name: "DMCluster discovery uses the -dm instance label",
			accessor: func(tscs []TopologySpreadConstraint) ComponentAccessor {
				dc := &DMCluster{
					ObjectMeta: metav1.ObjectMeta{Name: "dc"},
					Spec:       DMClusterSpec{TopologySpreadConstraints: tscs},
				}
				return dc.BaseDiscoverySpec()
			},
			podLabels: func() label.Label {
				return label.NewDM().Instance("dc-dm").Discovery()
			},
		},
		{
			name: "TidbNGMonitoring",
			accessor: func(tscs []TopologySpreadConstraint) ComponentAccessor {
				ngm := &TidbNGMonitoring{
					ObjectMeta: metav1.ObjectMeta{Name: "ngm"},
					Spec:       TidbNGMonitoringSpec{ComponentSpec: ComponentSpec{TopologySpreadConstraints: tscs}},
				}
				return ngm.BaseNGMonitoringSpec()
			},
			podLabels: func() label.Label {
				return label.NewTiDBNGMonitoring().Instance("ngm").NGMonitoring()
			},
		},
		{
			name: "TidbDashboard",
			accessor: func(tscs []TopologySpreadConstraint) ComponentAccessor {
				td := &TidbDashboard{
					ObjectMeta: metav1.ObjectMeta{Name: "td"},
					Spec:       TidbDashboardSpec{ComponentSpec: ComponentSpec{TopologySpreadConstraints: tscs}},
				}
				return td.BaseTidbDashboardSpec()
			},
			podLabels: func() label.Label {
				return label.NewTiDBDashboard().Instance("td").TiDBDashboard()
			},
		},
	}

	for i := range tests {
		testFn(&tests[i], t)
	}
}

func TestTopologySpreadConstraintsEmpty(t *testing.T) {
	g := NewGomegaWithT(t)

	tc := &TidbCluster{
		ObjectMeta: metav1.ObjectMeta{Name: "tc"},
		Spec:       TidbClusterSpec{PD: &PDSpec{}},
	}
	g.Expect(tc.BasePDSpec().TopologySpreadConstraints()).To(BeNil())
}

func TestTopologySpreadConstraintsMatchLabels(t *testing.T) {
	g := NewGomegaWithT(t)

	tscs := []TopologySpreadConstraint{
		{
			TopologyKey: "topology.kubernetes.io/zone",
			// Historically the generated selector of tiproxy had an empty component value.
			// MatchLabels keeps it for clusters created before that was fixed.
			MatchLabels: label.Label{label.ComponentLabelKey: ""},
		},
		{
			TopologyKey: "kubernetes.io/hostname",
			MatchLabels: label.Label{label.InstanceLabelKey: "other"},
		},
	}
	tc := &TidbCluster{
		ObjectMeta: metav1.ObjectMeta{Name: "tc"},
		Spec: TidbClusterSpec{
			TiProxy: &TiProxySpec{ComponentSpec: ComponentSpec{TopologySpreadConstraints: tscs}},
		},
	}

	ptscs := tc.BaseTiProxySpec().TopologySpreadConstraints()
	g.Expect(ptscs).To(HaveLen(2))
	// MatchLabels is applied per constraint and does not leak into the following ones.
	g.Expect(ptscs[0].LabelSelector.MatchLabels).To(Equal(map[string]string{
		label.ManagedByLabelKey: "tidb-operator",
		label.NameLabelKey:      "tidb-cluster",
		label.ComponentLabelKey: "",
		label.InstanceLabelKey:  "tc",
	}))
	g.Expect(ptscs[1].LabelSelector.MatchLabels).To(Equal(map[string]string{
		label.ManagedByLabelKey: "tidb-operator",
		label.NameLabelKey:      "tidb-cluster",
		label.ComponentLabelKey: label.TiProxyLabelVal,
		label.InstanceLabelKey:  "other",
	}))
}

func TestTidbMonitorPodTopologySpreadConstraints(t *testing.T) {
	g := NewGomegaWithT(t)

	empty := &TidbMonitor{ObjectMeta: metav1.ObjectMeta{Name: "tm"}}
	g.Expect(empty.PodTopologySpreadConstraints("tm")).To(BeNil())

	tm := &TidbMonitor{
		ObjectMeta: metav1.ObjectMeta{Name: "tm"},
		Spec: TidbMonitorSpec{
			TopologySpreadConstraints: topologySpreadConstraintsForTest(),
		},
	}

	// Shard 0 uses the monitor name; subsequent shards use "<name>-shard-N".
	for _, instanceName := range []string{"tm", "tm-shard-1"} {
		ptscs := tm.PodTopologySpreadConstraints(instanceName)
		expectedLabels := map[string]string(label.NewMonitor().Instance(instanceName).Monitor())

		g.Expect(ptscs).To(HaveLen(3))
		g.Expect(ptscs[0].MaxSkew).To(Equal(int32(1)))
		g.Expect(ptscs[0].TopologyKey).To(Equal("topology.kubernetes.io/zone"))
		g.Expect(ptscs[0].WhenUnsatisfiable).To(Equal(corev1.DoNotSchedule))
		g.Expect(ptscs[0].MinDomains).To(BeNil())
		g.Expect(ptscs[0].NodeAffinityPolicy).To(BeNil())
		g.Expect(ptscs[0].LabelSelector.MatchLabels).To(Equal(expectedLabels))

		g.Expect(ptscs[1].MaxSkew).To(Equal(int32(2)))
		g.Expect(ptscs[1].TopologyKey).To(Equal("kubernetes.io/hostname"))
		g.Expect(ptscs[1].WhenUnsatisfiable).To(Equal(corev1.DoNotSchedule))
		g.Expect(ptscs[1].MinDomains).To(Equal(pointer.Int32Ptr(3)))
		g.Expect(ptscs[1].NodeAffinityPolicy).To(Equal(ptrNodeInclusionPolicy(corev1.NodeInclusionPolicyHonor)))
		g.Expect(ptscs[1].NodeTaintsPolicy).To(Equal(ptrNodeInclusionPolicy(corev1.NodeInclusionPolicyHonor)))
		g.Expect(ptscs[1].LabelSelector.MatchLabels).To(Equal(expectedLabels))

		g.Expect(ptscs[2].MaxSkew).To(Equal(int32(2)))
		g.Expect(ptscs[2].TopologyKey).To(Equal("topology.kubernetes.io/rack"))
		g.Expect(ptscs[2].WhenUnsatisfiable).To(Equal(corev1.ScheduleAnyway))
		g.Expect(ptscs[2].MinDomains).To(BeNil())
		g.Expect(ptscs[2].NodeTaintsPolicy).To(Equal(ptrNodeInclusionPolicy(corev1.NodeInclusionPolicyIgnore)))
		g.Expect(ptscs[2].LabelSelector.MatchLabels).To(Equal(expectedLabels))
	}
}

func ptrNodeInclusionPolicy(p corev1.NodeInclusionPolicy) *corev1.NodeInclusionPolicy {
	return &p
}
