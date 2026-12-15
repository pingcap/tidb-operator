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

package member

import (
	"testing"

	"github.com/pingcap/tidb-operator/pkg/apis/pingcap/v1alpha1"

	. "github.com/onsi/gomega"
	apps "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/record"
)

func TestSmoothUpgradeMatrix(t *testing.T) {
	g := NewGomegaWithT(t)
	cases := []struct {
		source string
		target string
		want   smoothUpgradeSupport
	}{
		{"v7.0.9", "v7.1.0", smoothUpgradeUnsupported},
		{"v7.1.0", "v7.1.1", smoothUpgradeAutoSupported},
		{"v7.1.0", "v7.2.0", smoothUpgradeAutoSupported},
		{"v7.1.1", "v7.3.0", smoothUpgradeAutoSupported},
		{"v7.2.0", "v7.3.0", smoothUpgradeAutoSupported},
		{"v7.1.2", "v7.1.3", smoothUpgradeSwitchControlled},
		{"v7.1.9", "v7.4.0", smoothUpgradeSwitchControlled},
		{"v7.4.0", "v7.5.0", smoothUpgradeSwitchControlled},
		{"v7.3.0", "v7.4.0", smoothUpgradeUnsupported},
		{"nightly", "v7.4.0", smoothUpgradeUnsupported},
		// downgrade pairs must never trigger smooth upgrade
		{"v7.5.0", "v7.4.0", smoothUpgradeUnsupported},
		{"v7.1.3", "v7.1.2", smoothUpgradeUnsupported},
	}
	for _, c := range cases {
		g.Expect(classifySmoothUpgrade(c.source, c.target)).To(Equal(c.want), "%s -> %s", c.source, c.target)
	}
}

// TiDB image tags may carry a prerelease suffix (e.g. the hotfix builds like
// v8.5.2-20250702-376b603). The smooth upgrade matrix is defined on major.minor.patch only:
// two builds of the same version are not a version upgrade, whichever suffix order is used,
// while the suffix must not change how different versions are classified.
func TestSmoothUpgradeMatrixWithPrereleaseSuffix(t *testing.T) {
	cases := []struct {
		name   string
		source string
		target string
		want   smoothUpgradeSupport
	}{
		{"same version, hotfix to hotfix", "v8.5.2-20250627-2b1c0a9", "v8.5.2-20250702-376b603", smoothUpgradeNotVersionUpgrade},
		{"same version, hotfix to release", "v8.5.2-20250702-376b603", "v8.5.2", smoothUpgradeNotVersionUpgrade},
		{"same version, release to hotfix", "v8.5.2", "v8.5.2-20250702-376b603", smoothUpgradeNotVersionUpgrade},
		{"same version, hotfix rollback", "v8.5.2-20250702-376b603", "v8.5.2-20250627-2b1c0a9", smoothUpgradeNotVersionUpgrade},
		{"same version, build metadata only", "v8.5.2+abc", "v8.5.2+def", smoothUpgradeNotVersionUpgrade},
		{"same version, hotfix to hotfix in v7.1", "v7.1.2-rc1", "v7.1.2-rc2", smoothUpgradeNotVersionUpgrade},
		// A valid version does not have to be spelled as vX.Y.Z. No TiDB tag is spelled like
		// this, and such pairs must not pause user DDL either: they fall through to the check
		// that rejects a target which is not a higher version.
		{"same version, non-canonical spellings", "v7.4-a", "v7.4.0", smoothUpgradeUnsupported},
		{"downgrade to a hotfix", "v8.5.3", "v8.5.2-20251215-9c54bb7", smoothUpgradeUnsupported},
		{"downgrade between hotfixes", "v8.5.3-20250926-a37de88", "v8.5.2-20250702-376b603", smoothUpgradeUnsupported},
		{"cross version, hotfix to release", "v8.5.2-20250702-376b603", "v8.5.3", smoothUpgradeSwitchControlled},
		{"cross version, hotfix to hotfix", "v8.5.2-20250702-376b603", "v8.5.3-20250926-a37de88", smoothUpgradeSwitchControlled},
		{"cross version, release to hotfix", "v8.5.3", "v8.5.4-20251114-b91cd98", smoothUpgradeSwitchControlled},
		{"cross version in v7.1, hotfix to hotfix", "v7.1.2-20231107-a062330", "v7.1.3-20240320-5d20f4f", smoothUpgradeSwitchControlled},
		{"auto supported pair, suffixed source", "v7.1.0-rc1", "v7.1.1", smoothUpgradeAutoSupported},
		{"auto supported pair, suffixed target", "v7.1.0", "v7.1.1-rc1", smoothUpgradeAutoSupported},
		{"unsupported pair, suffixed source", "v7.1.1-rc1", "v7.4.0", smoothUpgradeUnsupported},
		{"before v7.1.0, suffixed source", "v7.0.9-rc1", "v7.1.3", smoothUpgradeUnsupported},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			g := NewGomegaWithT(t)
			g.Expect(classifySmoothUpgrade(c.source, c.target)).To(Equal(c.want), "%s -> %s", c.source, c.target)
		})
	}
}

func TestCoreTiDBVersion(t *testing.T) {
	g := NewGomegaWithT(t)
	cases := []struct {
		version string
		want    string
	}{
		{"v8.5.2", "v8.5.2"},
		{"v8.5.2-20250702-376b603", "v8.5.2"},
		{"v8.5.2+abc", "v8.5.2"},
		{"v9.0.0-beta.1", "v9.0.0"},
		{"v9.0.0-beta.1.pre+build.2", "v9.0.0"},
		{"v8.5.4-nextgen.202510.11", "v8.5.4"},
		{"v6.5.6-fips", "v6.5.6"},
		{"v3.0.17-20200805", "v3.0.17"},
		{"v7.4", "v7.4"},
		{"v08.5.02", "v08.5.02"},
	}
	for _, c := range cases {
		g.Expect(coreTiDBVersion(c.version)).To(Equal(c.want), "version=%q", c.version)
	}
}

func TestSmoothUpgradeWindowName(t *testing.T) {
	g := NewGomegaWithT(t)
	g.Expect(smoothUpgradeWindowName(&v1alpha1.TidbCluster{}, "TiDB smooth upgrade")).To(Equal("TiDB smooth upgrade"))

	tc := &v1alpha1.TidbCluster{ObjectMeta: metav1.ObjectMeta{Name: "tc"}}
	setSmoothUpgradeAnnotations(tc, "v7.4.0", "v7.5.0")
	g.Expect(smoothUpgradeWindowName(tc, "TiDB smooth upgrade")).To(Equal("TiDB smooth upgrade from v7.4.0 to v7.5.0"))

	delete(tc.Annotations, annSmoothUpgradeTargetVersion)
	g.Expect(smoothUpgradeWindowName(tc, "TiDB smooth upgrade")).To(Equal("TiDB smooth upgrade"))
}

// smoothUpgradeEvents returns the events recorded so far and empties the recorder.
func smoothUpgradeEvents(recorder record.EventRecorder) []string {
	fake, ok := recorder.(*record.FakeRecorder)
	if !ok {
		return nil
	}
	events := []string{}
	for {
		select {
		case e := <-fake.Events:
			events = append(events, e)
		default:
			return events
		}
	}
}

func TestDetectTiDBVersionUpgrade(t *testing.T) {
	g := NewGomegaWithT(t)
	oldSet := smoothUpgradeStatefulSet("pingcap/tidb:v7.4.0")
	newSet := smoothUpgradeStatefulSet("pingcap/tidb:v7.5.0")
	source, target, ok := detectTiDBVersionUpgrade(oldSet, newSet)
	g.Expect(ok).To(BeTrue())
	g.Expect(source).To(Equal("v7.4.0"))
	g.Expect(target).To(Equal("v7.5.0"))

	newSet = smoothUpgradeStatefulSet("pingcap/tidb:v7.4.0")
	newSet.Spec.Template.Annotations = map[string]string{"config": "changed"}
	_, _, ok = detectTiDBVersionUpgrade(oldSet, newSet)
	g.Expect(ok).To(BeFalse())

	newSet = smoothUpgradeStatefulSet("custom")
	_, _, ok = detectTiDBVersionUpgrade(oldSet, newSet)
	g.Expect(ok).To(BeFalse())
}

func TestSmoothUpgradeAnnotations(t *testing.T) {
	g := NewGomegaWithT(t)
	tc := &v1alpha1.TidbCluster{ObjectMeta: metav1.ObjectMeta{Name: "tc"}}
	g.Expect(isSmoothUpgradePaused(tc)).To(BeFalse())
	setSmoothUpgradeAnnotations(tc, "v7.4.0", "v7.5.0")
	g.Expect(isSmoothUpgradePaused(tc)).To(BeTrue())
	g.Expect(smoothUpgradeAnnotationsMatch(tc, "v7.4.0", "v7.5.0")).To(BeTrue())
	g.Expect(smoothUpgradeAnnotationsMatch(tc, "v7.4.0", "v7.6.0")).To(BeFalse())
	clearSmoothUpgradeAnnotations(tc)
	g.Expect(isSmoothUpgradePaused(tc)).To(BeFalse())
	g.Expect(tc.Annotations).NotTo(HaveKey(annSmoothUpgradeSourceVersion))
}

func TestImageTag(t *testing.T) {
	g := NewGomegaWithT(t)
	cases := []struct {
		image string
		want  string
	}{
		{"pingcap/tidb:v7.5.0", "v7.5.0"},
		{"pingcap/tidb@sha256:abc123", ""},
		{"pingcap/tidb", ""},
		{"pingcap/tidb:", ""},
		{"", ""},
	}
	for _, c := range cases {
		g.Expect(imageTag(c.image)).To(Equal(c.want), "image=%q", c.image)
	}
}

func smoothUpgradeStatefulSet(image string) *apps.StatefulSet {
	return &apps.StatefulSet{Spec: apps.StatefulSetSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: v1alpha1.TiDBMemberType.String(), Image: image}}}}}}
}
