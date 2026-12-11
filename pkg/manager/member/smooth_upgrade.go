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
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/pingcap/tidb-operator/pkg/apis/pingcap/v1alpha1"
	"github.com/pingcap/tidb-operator/pkg/controller"
	"github.com/pingcap/tidb-operator/pkg/util/cmpver"

	apps "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/klog/v2"
)

// smoothUpgradeSupport is how a TiDB image version change is handled by the smooth upgrade
// version matrix of TiDB.
type smoothUpgradeSupport string

const (
	// smoothUpgradeUnsupported means the HTTP switch is not used, because a version cannot be
	// parsed, the source version is older than v7.1.0, the target is not a higher version, or
	// the pair is not covered by the matrix.
	smoothUpgradeUnsupported smoothUpgradeSupport = "Unsupported"
	// smoothUpgradeNotVersionUpgrade means the image tag changed but the TiDB version did not,
	// e.g. rolling from one build (such as a hotfix build) of a version to another.
	smoothUpgradeNotVersionUpgrade smoothUpgradeSupport = "NotVersionUpgrade"
	// smoothUpgradeAutoSupported means TiDB handles the upgrade by itself, no HTTP switch needed.
	smoothUpgradeAutoSupported smoothUpgradeSupport = "AutoSupportedNoop"
	// smoothUpgradeSwitchControlled means user DDL must be paused by POST /upgrade/start before
	// the rolling upgrade and resumed by POST /upgrade/finish after it.
	smoothUpgradeSwitchControlled smoothUpgradeSupport = "SwitchControlled"

	annSmoothUpgradeDDLPaused     = "tidb.pingcap.com/smooth-upgrade-ddl-paused"
	annSmoothUpgradeSourceVersion = "tidb.pingcap.com/smooth-upgrade-source-version"
	annSmoothUpgradeTargetVersion = "tidb.pingcap.com/smooth-upgrade-target-version"
	annSmoothUpgradeStartedAt     = "tidb.pingcap.com/smooth-upgrade-started-at"

	// Events that mark the start and the end of a DDL pause window.
	eventSmoothUpgradeStarted      = "SmoothUpgradeStarted"
	eventSmoothUpgradeFinished     = "SmoothUpgradeFinished"
	eventSmoothUpgradeStartFailed  = "SmoothUpgradeStartFailed"
	eventSmoothUpgradeFinishFailed = "SmoothUpgradeFinishFailed"
)

func detectTiDBVersionUpgrade(oldSet, newSet *apps.StatefulSet) (string, string, bool) {
	oldImage, ok := mainContainerImage(oldSet, v1alpha1.TiDBMemberType.String())
	if !ok {
		return "", "", false
	}
	newImage, ok := mainContainerImage(newSet, v1alpha1.TiDBMemberType.String())
	if !ok {
		return "", "", false
	}
	source := imageTag(oldImage)
	target := imageTag(newImage)
	return source, target, source != "" && target != "" && source != target
}

// classifySmoothUpgrade classifies a change of the TiDB image tag. Two builds of the same
// major.minor.patch version are not a version upgrade, whatever suffixes their tags carry.
func classifySmoothUpgrade(source, target string) smoothUpgradeSupport {
	if !validTiDBVersion(source) || !validTiDBVersion(target) {
		return smoothUpgradeUnsupported
	}
	// The version matrix is defined on major.minor.patch only, so compare the core versions.
	// The raw tags cannot be used for the "target <= source" check below: cmpver strips the
	// prerelease suffix from the left-hand side of a comparison but keeps it on the right-hand
	// side, and a version with a prerelease sorts before the same version without one, so the
	// check is false for any suffixed source, even when source and target are the same version.
	source, target = coreTiDBVersion(source), coreTiDBVersion(target)
	if source == target {
		return smoothUpgradeNotVersionUpgrade
	}

	sourceBefore710, _ := cmpver.Compare(source, cmpver.Less, "v7.1.0")
	if sourceBefore710 {
		return smoothUpgradeUnsupported
	}

	targetNotGreater, _ := cmpver.Compare(target, cmpver.LessOrEqual, source)
	if targetNotGreater {
		return smoothUpgradeUnsupported
	}

	if isAutoSmoothUpgradePair(source, target) {
		return smoothUpgradeAutoSupported
	}
	if isSwitchControlledSmoothUpgradePair(source, target) {
		return smoothUpgradeSwitchControlled
	}
	return smoothUpgradeUnsupported
}

func isAutoSmoothUpgradePair(source, target string) bool {
	return (versionEqual(source, "v7.1.0") && (versionEqual(target, "v7.1.1") || versionEqual(target, "v7.2.0") || versionEqual(target, "v7.3.0"))) ||
		(versionEqual(source, "v7.1.1") && (versionEqual(target, "v7.2.0") || versionEqual(target, "v7.3.0"))) ||
		(versionEqual(source, "v7.2.0") && versionEqual(target, "v7.3.0"))
}

func isSwitchControlledSmoothUpgradePair(source, target string) bool {
	sourceIn712To720 := versionGTE(source, "v7.1.2") && versionLT(source, "v7.2.0")
	targetIn712To720 := versionGTE(target, "v7.1.2") && versionLT(target, "v7.2.0")
	sourceGTE740 := versionGTE(source, "v7.4.0")
	targetGTE740 := versionGTE(target, "v7.4.0")
	return (sourceIn712To720 && targetIn712To720) || ((sourceIn712To720 || sourceGTE740) && targetGTE740)
}

func versionEqual(version, target string) bool {
	gte, err := cmpver.Compare(version, cmpver.GreaterOrEqual, target)
	if err != nil || !gte {
		return false
	}
	lte, err := cmpver.Compare(version, cmpver.LessOrEqual, target)
	return err == nil && lte
}

func versionGTE(version, target string) bool {
	ok, err := cmpver.Compare(version, cmpver.GreaterOrEqual, target)
	return err == nil && ok
}

func versionLT(version, target string) bool {
	ok, err := cmpver.Compare(version, cmpver.Less, target)
	return err == nil && ok
}

func validTiDBVersion(version string) bool {
	if !strings.HasPrefix(version, "v") {
		return false
	}
	_, err := cmpver.Compare(version, cmpver.GreaterOrEqual, "v0.0.0")
	return err == nil
}

// coreTiDBVersion removes the prerelease suffix and the build metadata from a valid TiDB version,
// e.g. "v8.5.2-20250702-376b603" -> "v8.5.2" and "v8.5.2+abc" -> "v8.5.2". The core of a valid
// version consists of digits and dots only, so the first "-" or "+" always starts the suffix.
func coreTiDBVersion(version string) string {
	if i := strings.IndexAny(version, "-+"); i >= 0 {
		return version[:i]
	}
	return version
}

func mainContainerImage(set *apps.StatefulSet, name string) (string, bool) {
	if set == nil {
		return "", false
	}
	for _, c := range set.Spec.Template.Spec.Containers {
		if c.Name == name {
			return c.Image, true
		}
	}
	return "", false
}

func imageTag(image string) string {
	if image == "" || strings.Contains(image, "@") {
		return ""
	}
	idx := strings.LastIndex(image, ":")
	if idx < 0 || idx == len(image)-1 {
		return ""
	}
	return image[idx+1:]
}

func isSmoothUpgradePaused(tc *v1alpha1.TidbCluster) bool {
	return tc.Annotations != nil && tc.Annotations[annSmoothUpgradeDDLPaused] == "true"
}

func setSmoothUpgradeAnnotations(tc *v1alpha1.TidbCluster, source, target string) {
	if tc.Annotations == nil {
		tc.Annotations = map[string]string{}
	}
	tc.Annotations[annSmoothUpgradeDDLPaused] = "true"
	tc.Annotations[annSmoothUpgradeSourceVersion] = source
	tc.Annotations[annSmoothUpgradeTargetVersion] = target
	tc.Annotations[annSmoothUpgradeStartedAt] = time.Now().UTC().Format(time.RFC3339)
}

func smoothUpgradeAnnotationKeys() []string {
	return []string{
		annSmoothUpgradeDDLPaused,
		annSmoothUpgradeSourceVersion,
		annSmoothUpgradeTargetVersion,
		annSmoothUpgradeStartedAt,
	}
}

func clearSmoothUpgradeAnnotations(tc *v1alpha1.TidbCluster) {
	if tc.Annotations == nil {
		return
	}
	delete(tc.Annotations, annSmoothUpgradeDDLPaused)
	delete(tc.Annotations, annSmoothUpgradeSourceVersion)
	delete(tc.Annotations, annSmoothUpgradeTargetVersion)
	delete(tc.Annotations, annSmoothUpgradeStartedAt)
}

func smoothUpgradeAnnotationsMatch(tc *v1alpha1.TidbCluster, source, target string) bool {
	if !isSmoothUpgradePaused(tc) {
		return false
	}
	return tc.Annotations[annSmoothUpgradeSourceVersion] == source && tc.Annotations[annSmoothUpgradeTargetVersion] == target
}

func (u *tidbUpgrader) ensureSmoothUpgradeStarted(tc *v1alpha1.TidbCluster, oldSet, newSet *apps.StatefulSet) error {
	source, target, versionUpgrade := detectTiDBVersionUpgrade(oldSet, newSet)
	if !versionUpgrade {
		return nil
	}
	if isSmoothUpgradePaused(tc) {
		if smoothUpgradeAnnotationsMatch(tc, source, target) {
			return nil
		}
		if err := finishSmoothUpgrade(u.deps, tc, smoothUpgradeWindowName(tc, "stale TiDB smooth upgrade")); err != nil {
			return err
		}
		if err := clearSmoothUpgradeAnnotationsPersisted(u.deps, tc); err != nil {
			return err
		}
		return controller.RequeueErrorf("tidbcluster: [%s/%s] cleared stale TiDB smooth upgrade annotations, retry upgrade start", tc.Namespace, tc.Name)
	}
	support := classifySmoothUpgrade(source, target)
	if support == smoothUpgradeNotVersionUpgrade {
		// e.g. rolling from one hotfix build of a version to another one
		klog.Infof("TidbCluster: [%s/%s] TiDB image tag changes from %s to %s within the same version, skip DDL pause API", tc.Namespace, tc.Name, source, target)
		return nil
	}
	if support != smoothUpgradeSwitchControlled {
		klog.Warningf("TidbCluster: [%s/%s] TiDB smooth upgrade is %s for version pair %s -> %s, skip DDL pause API", tc.Namespace, tc.Name, support, source, target)
		return nil
	}

	if err := u.startSmoothUpgrade(tc, source, target); err != nil {
		return err
	}
	setSmoothUpgradeAnnotations(tc, source, target)
	return patchTidbClusterAnnotations(u.deps, tc)
}

// startSmoothUpgrade pauses user DDL through POST /upgrade/start and records the start of the
// pause window, which lasts until finishSmoothUpgrade.
func (u *tidbUpgrader) startSmoothUpgrade(tc *v1alpha1.TidbCluster, source, target string) error {
	ordinal, err := chooseHealthyTiDBOrdinal(tc)
	if err != nil {
		return err
	}
	if err := u.deps.TiDBControl.StartUpgrade(tc, ordinal); err != nil {
		u.deps.Recorder.Eventf(tc, corev1.EventTypeWarning, eventSmoothUpgradeStartFailed,
			"failed to start TiDB smooth upgrade from %s to %s, the TiDB rolling upgrade is blocked until it succeeds: %v", source, target, err)
		return fmt.Errorf("start TiDB smooth upgrade for %s/%s from %s to %s failed: %v", tc.Namespace, tc.Name, source, target, err)
	}
	klog.Infof("TidbCluster: [%s/%s] TiDB smooth upgrade from %s to %s started, user DDL is paused until the TiDB rolling upgrade finishes", tc.Namespace, tc.Name, source, target)
	u.deps.Recorder.Eventf(tc, corev1.EventTypeNormal, eventSmoothUpgradeStarted,
		"user DDL is paused during the TiDB rolling upgrade from %s to %s", source, target)
	return nil
}

// finishSmoothUpgrade resumes the paused user DDL through POST /upgrade/finish and records the
// end of the pause window. name describes the pause window, see smoothUpgradeWindowName.
func finishSmoothUpgrade(deps *controller.Dependencies, tc *v1alpha1.TidbCluster, name string) error {
	ordinal, err := chooseHealthyTiDBOrdinal(tc)
	if err != nil {
		return err
	}
	if err := deps.TiDBControl.FinishUpgrade(tc, ordinal); err != nil {
		err = fmt.Errorf("finish %s for %s/%s failed: %v", name, tc.Namespace, tc.Name, err)
		deps.Recorder.Event(tc, corev1.EventTypeWarning, eventSmoothUpgradeFinishFailed,
			fmt.Sprintf("%v, the paused user DDL stays paused until it succeeds", err))
		return err
	}
	message := fmt.Sprintf("%s finished, the paused user DDL is resumed", name)
	klog.Infof("TidbCluster: [%s/%s] %s", tc.Namespace, tc.Name, message)
	deps.Recorder.Event(tc, corev1.EventTypeNormal, eventSmoothUpgradeFinished, message)
	return nil
}

// smoothUpgradeWindowName describes the current DDL pause window in logs and events, e.g.
// "TiDB smooth upgrade from v7.4.0 to v7.5.0", so that the finish of a pause window can be
// matched with its start. The source and target versions come from the annotations, which are
// kept until the pause window is finished. They are left out when the annotations are missing,
// e.g. removed manually.
func smoothUpgradeWindowName(tc *v1alpha1.TidbCluster, prefix string) string {
	source, target := tc.Annotations[annSmoothUpgradeSourceVersion], tc.Annotations[annSmoothUpgradeTargetVersion]
	if source == "" || target == "" {
		return prefix
	}
	return fmt.Sprintf("%s from %s to %s", prefix, source, target)
}

func (m *tidbMemberManager) maybeFinishSmoothUpgrade(tc *v1alpha1.TidbCluster) error {
	if !isSmoothUpgradePaused(tc) {
		return nil
	}
	if tc.Status.TiDB.StatefulSet == nil || tc.Status.TiDB.StatefulSet.UpdatedReplicas != tc.Status.TiDB.StatefulSet.Replicas || tc.Status.TiDB.Phase != v1alpha1.NormalPhase || !tc.TiDBAllMembersReady() {
		return nil
	}
	if err := finishSmoothUpgrade(m.deps, tc, smoothUpgradeWindowName(tc, "TiDB smooth upgrade")); err != nil {
		return err
	}
	return clearSmoothUpgradeAnnotationsPersisted(m.deps, tc)
}

func chooseHealthyTiDBOrdinal(tc *v1alpha1.TidbCluster) (int32, error) {
	if tc.Status.TiDB.StatefulSet == nil {
		return 0, controller.RequeueErrorf("tidbcluster: [%s/%s] has no TiDB StatefulSet status for smooth upgrade", tc.Namespace, tc.Name)
	}
	prefix := controller.TiDBMemberName(tc.Name) + "-"
	chosen := int32(-1)
	for name, member := range tc.Status.TiDB.Members {
		if !member.Health || !strings.HasPrefix(name, prefix) {
			continue
		}
		ord64, err := strconv.ParseInt(name[len(prefix):], 10, 32)
		if err != nil {
			continue
		}
		ord := int32(ord64)
		if chosen < 0 || ord < chosen {
			chosen = ord
		}
	}
	if chosen < 0 {
		return 0, controller.RequeueErrorf("tidbcluster: [%s/%s] has no healthy TiDB pod for smooth upgrade", tc.Namespace, tc.Name)
	}
	return chosen, nil
}

func patchTidbClusterAnnotations(deps *controller.Dependencies, tc *v1alpha1.TidbCluster) error {
	annotations := map[string]any{
		annSmoothUpgradeDDLPaused:     tc.Annotations[annSmoothUpgradeDDLPaused],
		annSmoothUpgradeSourceVersion: tc.Annotations[annSmoothUpgradeSourceVersion],
		annSmoothUpgradeTargetVersion: tc.Annotations[annSmoothUpgradeTargetVersion],
		annSmoothUpgradeStartedAt:     tc.Annotations[annSmoothUpgradeStartedAt],
	}
	patch, err := json.Marshal(map[string]any{
		"metadata": map[string]any{
			"annotations": annotations,
		},
	})
	if err != nil {
		return err
	}
	_, err = deps.TiDBClusterControl.Patch(tc, patch)
	return err
}

func clearSmoothUpgradeAnnotationsPersisted(deps *controller.Dependencies, tc *v1alpha1.TidbCluster) error {
	clearSmoothUpgradeAnnotations(tc)
	annotations := map[string]any{}
	for _, key := range smoothUpgradeAnnotationKeys() {
		annotations[key] = nil
	}
	patch, err := json.Marshal(map[string]any{
		"metadata": map[string]any{
			"annotations": annotations,
		},
	})
	if err != nil {
		return err
	}
	_, err = deps.TiDBClusterControl.Patch(tc, patch)
	return err
}
