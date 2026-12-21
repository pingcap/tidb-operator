// Copyright 2019 PingCAP, Inc.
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

package backupschedule

import (
	"cmp"
	"fmt"
	"path"
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"

	perrors "github.com/pingcap/errors"
	"github.com/pingcap/tidb-operator/pkg/apis/label"
	"github.com/pingcap/tidb-operator/pkg/apis/pingcap/v1alpha1"
	"github.com/pingcap/tidb-operator/pkg/apis/util/config"
	"github.com/pingcap/tidb-operator/pkg/backup"
	"github.com/pingcap/tidb-operator/pkg/backup/constants"
	"github.com/pingcap/tidb-operator/pkg/controller"
	"github.com/pingcap/tidb-operator/pkg/util"
	"github.com/robfig/cron"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/klog/v2"
)

type nowFn func() time.Time

type backupScheduleManager struct {
	deps *controller.Dependencies
	now  nowFn
}

// NewBackupScheduleManager return a *backupScheduleManager
func NewBackupScheduleManager(deps *controller.Dependencies) backup.BackupScheduleManager {
	return &backupScheduleManager{
		deps: deps,
		now:  time.Now,
	}
}

func (bm *backupScheduleManager) doCompact(bs *v1alpha1.BackupSchedule, startTime, endTime, now time.Time) error {
	compact := buildCompactBackup(bs, startTime, endTime, now)
	_, err := bm.deps.CompactControl.CreateCompactBackup(compact)
	bs.Status.LastCompact = compact.Name
	bs.Status.LastCompactExecutionTs = &metav1.Time{Time: now}
	return err
}

func calEndTs(startTs time.Time, span time.Duration, checkpoint time.Time) time.Time {
	if checkpoint.Sub(startTs) < 3*span {
		return checkpoint
	} else {
		return startTs.Add(3 * span)
	}
}

func (bm *backupScheduleManager) createCompact(bs *v1alpha1.BackupSchedule, checkpoint *time.Time, nowFn nowFn) error {
	if bs.Spec.CompactInterval == nil || bs.Status.LogBackup == nil || checkpoint == nil {
		return nil
	}

	var startTs, endTs time.Time
	switch {
	case bs.Status.LogBackupStartTs == nil:
		return fmt.Errorf("compact failed: %s/%s, please start a log backup before compact it", bs.GetNamespace(), bs.GetName())
	case bs.Status.LastCompactProgress == nil:
		startTs = bs.Status.LogBackupStartTs.Time
	default:
		startTs = bs.Status.LastCompactProgress.Time
	}

	if !startTs.Before(*checkpoint) {
		klog.Infof("backupSchedule %s/%s compact: startTs %v is after checkpoint %v, skip compact", bs.GetNamespace(), bs.GetName(), startTs, checkpoint)
		return nil
	}

	span, err := time.ParseDuration(*bs.Spec.CompactInterval)
	if err != nil {
		return fmt.Errorf("failed to parse compact interval: %w", err)
	}

	// Check and adjust startTs based on MinCompactStartTs if specified
	if bs.Spec.MinCompactStartTs != nil && *bs.Spec.MinCompactStartTs != "" {
		minStartTime, err := config.ParseTSStringToGoTime(*bs.Spec.MinCompactStartTs)
		if err != nil {
			return fmt.Errorf("failed to parse MinCompactStartTs %s: %w", *bs.Spec.MinCompactStartTs, err)
		}
		if startTs.Before(minStartTime) {
			klog.Infof("backupSchedule %s/%s adjusting startTs from %v to minCompactStartTs %v",
				bs.GetNamespace(), bs.GetName(), startTs, minStartTime)
			startTs = minStartTime
		}
	}

	endTs = calEndTs(startTs, span, *checkpoint)
	klog.Infof("backupSchedule %s/%s expected startTs is %v, endTs is %v", bs.GetNamespace(), bs.GetName(), startTs, endTs)

	if endTs.After(*checkpoint) {
		return fmt.Errorf("compact should never exceed checkpoint %v, endTs: %v", checkpoint, endTs)
	}
	// skip compact if log backup just started
	if endTs.Sub(bs.Status.LogBackupStartTs.Time) < span {
		return nil
	}
	// skip compact if not reach compact interval
	if bs.Status.LastCompactExecutionTs != nil && nowFn().Sub(bs.Status.LastCompactExecutionTs.Time) < span {
		return nil
	}

	klog.Infof("backupSchedule %s/%s compact: from %v to %v",
		bs.GetNamespace(),
		bs.GetName(),
		startTs.Format(v1alpha1.BackupTimestampFormat),
		endTs.Format(v1alpha1.BackupTimestampFormat),
	)
	if err := bm.doCompact(bs, startTs, endTs, nowFn()); err != nil {
		return err
	}

	return nil
}

func (bm *backupScheduleManager) Sync(bs *v1alpha1.BackupSchedule) (err error) {
	defer bm.backupGC(bs)

	if bs.Spec.Pause {
		return controller.IgnoreErrorf("backupSchedule %s/%s has been paused", bs.GetNamespace(), bs.GetName())
	}

	// log backup
	var checkpoint *time.Time
	switch {
	case bs.Spec.LogBackupTemplate == nil:
		break

	case bs.Status.LogBackup == nil:
		if err = bm.createLogBackup(bs); err != nil {
			return err
		}

	default:
		checkpoint, err = bm.getLogBackupCheckpoint(bs)
		if err != nil {
			return err
		}
	}

	// compact
	defer func() {
		if bs.Spec.LogBackupTemplate == nil || bs.Spec.CompactBackupTemplate == nil || bs.Status.LogBackupStartTs == nil || checkpoint == nil {
			return
		}
		if err := bm.canPerformNextCompact(bs); err != nil {
			klog.Errorf("backupSchedule %s/%s can not perform next compact, err: %v", bs.GetNamespace(), bs.GetName(), err)
		} else if err := bm.createCompact(bs, checkpoint, bm.now); err != nil {
			klog.Errorf("backupSchedule %s/%s perform compact failed, err: %v", bs.GetNamespace(), bs.GetName(), err)
		}
	}()

	// snapshot backup
	if err := bm.canPerformNextBackup(bs); err != nil {
		return err
	}

	scheduledTime, err := getLastScheduledTime(bs, bm.now)
	if err != nil {
		return err
	}

	klog.Infof("backupSchedule %s/%s next scheduled time is %v", bs.GetNamespace(), bs.GetName(), scheduledTime)

	if scheduledTime == nil {
		return nil
	}
	*scheduledTime = bm.now()

	// Delete the last backup job for releasing the backup PVC
	if err := bm.deleteLastBackupJob(bs); err != nil {
		return err
	}

	backup, err := createBackup(bm.deps.BackupControl, bs, *scheduledTime)
	if err != nil {
		return err
	}

	bs.Status.LastBackup = backup.GetName()
	bs.Status.LastBackupTime = &metav1.Time{Time: *scheduledTime}
	bs.Status.AllBackupCleanTime = nil
	return nil
}

func (bm *backupScheduleManager) deleteLastBackupJob(bs *v1alpha1.BackupSchedule) error {
	ns := bs.GetNamespace()
	bsName := bs.GetName()

	backup, err := bm.deps.BackupLister.Backups(ns).Get(bs.Status.LastBackup)
	if err != nil {
		if errors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("backup schedule %s/%s, get backup %s failed, err: %v", ns, bsName, bs.Status.LastBackup, err)
	}

	jobName := backup.GetBackupJobName()
	job, err := bm.deps.JobLister.Jobs(ns).Get(jobName)
	if err != nil {
		if errors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("backup schedule %s/%s, get backup %s job %s failed, err: %v", ns, bsName, backup.GetName(), jobName, err)
	}

	// Either name may have been reused while the schedule was waiting.
	if !metav1.IsControlledBy(backup, bs) || !metav1.IsControlledBy(job, backup) {
		klog.Warningf("backup schedule %s/%s: skipping cleanup of job %s with mismatched ownership", ns, bsName, jobName)
		return nil
	}
	// Keep the only evidence of failure if creating the successor or persisting
	// LastBackup fails. This terminal Job is collected with its owning Backup.
	if failedBeforePrepare(backup) {
		return nil
	}
	backup = backup.DeepCopy()
	backup.SetGroupVersionKind(controller.BackupControllerKind)
	return bm.deps.JobControl.DeleteJob(backup, job)
}

// Older BR snapshots may omit the mode.
func failedBRSnapshot(backup *v1alpha1.Backup) bool {
	return (backup.Spec.Mode == "" || backup.Spec.Mode == v1alpha1.BackupModeSnapshot) &&
		backup.Spec.BR != nil && backup.Status.Phase == v1alpha1.BackupFailed && v1alpha1.IsBackupFailed(backup)
}

func failedBeforePrepare(backup *v1alpha1.Backup) bool {
	return failedBRSnapshot(backup) && !v1alpha1.IsBackupScheduled(backup) &&
		!v1alpha1.IsBackupPrepared(backup) && !v1alpha1.IsBackupRunning(backup)
}

func (bm *backupScheduleManager) failedBackupAllowsNextRun(bs *v1alpha1.BackupSchedule, backup *v1alpha1.Backup) bool {
	if v1alpha1.IsBackupScheduled(backup) {
		return v1alpha1.IsBackupFailed(backup)
	}
	if !failedBRSnapshot(backup) {
		return false
	}
	if v1alpha1.IsBackupPrepared(backup) || v1alpha1.IsBackupRunning(backup) {
		return true
	}

	// The Job may fail connecting to TiDB before Prepare, even if the
	// controller failed to persist Scheduled. A failed Pod alone can retry.
	if !metav1.IsControlledBy(backup, bs) {
		return false
	}
	job, err := bm.deps.JobLister.Jobs(backup.Namespace).Get(backup.GetBackupJobName())
	if err != nil {
		if !errors.IsNotFound(err) {
			klog.Errorf("get job for failed backup %s/%s: %v", backup.Namespace, backup.Name, err)
		}
		return false
	}
	if !metav1.IsControlledBy(job, backup) {
		return false
	}
	for _, condition := range job.Status.Conditions {
		if condition.Type == batchv1.JobFailed && condition.Status == corev1.ConditionTrue {
			return true
		}
	}
	return false
}

func (bm *backupScheduleManager) canPerformNextBackup(bs *v1alpha1.BackupSchedule) error {
	ns := bs.GetNamespace()
	bsName := bs.GetName()

	// If this backup schedule has specified label of backup schedule group, then we need to check the last backup of the group.
	// Otherwise, check its own last backup.
	bsGroupName := bs.GetLabels()[label.BackupScheduleGroupLabelKey]

	if bsGroupName == "" {
		backup, err := bm.deps.BackupLister.Backups(ns).Get(bs.Status.LastBackup)
		if err != nil {
			if errors.IsNotFound(err) {
				return nil
			}
			return fmt.Errorf("backup schedule %s/%s, get backup %s failed, err: %v", ns, bsName, bs.Status.LastBackup, err)
		}

		if v1alpha1.IsBackupComplete(backup) || bm.failedBackupAllowsNextRun(bs, backup) || v1alpha1.IsBackupInvalid(backup) {
			return nil
		}
		// skip this sync round of the backup schedule and waiting the last backup.
		return controller.RequeueErrorf("backup schedule %s/%s, the last backup %s is still running", ns, bsName, bs.Status.LastBackup)
	}

	// Check the last backup of the group
	backupScheduleGroupLabels := label.NewBackupScheduleGroup(bsGroupName)
	selector, err := backupScheduleGroupLabels.Selector()
	if err != nil {
		return fmt.Errorf("generate backup schedule group %s label selector failed, err: %v", bsGroupName, err)
	}

	bss, err := bm.deps.BackupScheduleLister.BackupSchedules(ns).List(selector)
	if err != nil {
		return fmt.Errorf("backup schedule %s/%s, list backup schedules failed, err: %v", ns, bsName, err)
	}

	for _, bsMember := range bss {
		// The check is not safe in fact since we don't have strict serialization
		backup, err := bm.deps.BackupLister.Backups(ns).Get(bsMember.Status.LastBackup)
		if err != nil {
			if errors.IsNotFound(err) {
				continue
			}
			return fmt.Errorf("backup schedule %s/%s, get backup %s failed, err: %v", ns, bsName, bsMember.Status.LastBackup, err)
		}

		if v1alpha1.IsBackupComplete(backup) || bm.failedBackupAllowsNextRun(bsMember, backup) {
			continue
		}
		// skip this sync round of the backup schedule and waiting the last backup.
		return controller.RequeueErrorf("backup schedule %s/%s, the last backup %s is still running", ns, bsName, bsMember.Status.LastBackup)
	}

	return nil
}

// canPerformNextCompact handles the compact backup processing logic.
// It returns a controller.RequeueError if the backup is still running,
// otherwise it updates the LastCompactProgress or returns any encountered error.
func (bm *backupScheduleManager) canPerformNextCompact(bs *v1alpha1.BackupSchedule) error {
	if bs.Spec.CompactBackupTemplate == nil || bs.Status.LogBackupStartTs == nil {
		return fmt.Errorf("backup schedule %s/%s: compact backup is not enabled", bs.GetNamespace(), bs.GetName())
	}
	if bs.Status.LastCompact == "" {
		return nil
	}

	lastCompact := bs.Status.LastCompact
	ns := bs.GetNamespace()
	bsName := bs.GetName()

	compact, err := bm.deps.CompactBackupLister.CompactBackups(ns).Get(lastCompact)
	if err != nil {
		if errors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("backup schedule %s/%s: get compact backup %s failed: %w", ns, bsName, lastCompact, err)
	}

	var currentCompactProgress string
	switch compact.Status.State {
	case string(v1alpha1.BackupComplete):
		currentCompactProgress = compact.Status.EndTs
	case string(v1alpha1.BackupFailed):
		currentCompactProgress = compact.Spec.StartTs
	default:
		return controller.RequeueErrorf("backup schedule %s/%s: compact backup %s is still running", ns, bsName, lastCompact)
	}

	compactProgress, err := config.ParseTSStringToGoTime(currentCompactProgress)
	if err != nil {
		return perrors.AddStack(err)
	}

	if compactProgress.IsZero() || compactProgress.Before(bs.Status.LogBackupStartTs.Time) {
		klog.Errorf("backupSchedule %s/%s last compact time can't rollback (from %v to %v)", bs.GetNamespace(), bs.GetName(), bs.Status.LogBackupStartTs, compactProgress)
		return nil
	}
	if bs.Status.LastCompactProgress != nil && compactProgress.Before(bs.Status.LastCompactProgress.Time) {
		klog.Errorf("backupSchedule %s/%s last compact time can't rollback (from %v to %v)", bs.GetNamespace(), bs.GetName(), bs.Status.LastCompactProgress, compactProgress)
		return nil
	}
	bs.Status.LastCompactProgress = &metav1.Time{Time: compactProgress}
	return nil
}

func (bm *backupScheduleManager) createLogBackup(bs *v1alpha1.BackupSchedule) error {
	if bs.Spec.LogBackupTemplate == nil || bs.Status.LogBackup != nil {
		return nil
	}

	ns := bs.GetNamespace()
	bsName := bs.GetName()
	startTs := bm.now()
	logBackup := buildLogBackup(bs, startTs)

	// Check if the log backup already exists
	_, err := bm.deps.BackupControl.GetBackup(logBackup)
	if err == nil {
		return fmt.Errorf("backup schedule %s/%s, log backup %s already exists", ns, bsName, logBackup.Name)
	}
	if !errors.IsNotFound(err) {
		klog.Errorf("backup schedule %s/%s, get log backup %s failed, err: %v", ns, bsName, logBackup.Name, err)
		return err
	}

	_, err = bm.deps.BackupControl.CreateBackup(logBackup)
	if err != nil {
		return fmt.Errorf("backup schedule %s/%s, create log backup %s failed, err: %v", ns, bsName, logBackup.Name, err)
	}

	klog.Infof("backup schedule %s/%s, create log backup %s successfully", ns, bsName, logBackup.Name)

	bs.Status.LogBackup = &logBackup.Name
	bs.Status.LogBackupStartTs = &metav1.Time{Time: startTs}
	return nil
}

func (bm *backupScheduleManager) getLogBackupCheckpoint(bs *v1alpha1.BackupSchedule) (*time.Time, error) {
	if bs.Spec.LogBackupTemplate == nil || bs.Status.LogBackup == nil {
		return nil, nil
	}

	ns := bs.GetNamespace()
	bsName := bs.GetName()

	logBackupName := *bs.Status.LogBackup
	logBackup := &v1alpha1.Backup{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: ns,
			Name:      logBackupName,
		},
	}

	existedLog, err := bm.deps.BackupControl.GetBackup(logBackup)
	if err != nil {
		if errors.IsNotFound(err) {
			return nil, fmt.Errorf("backup schedule %s/%s, log backup %s not found", ns, bsName, logBackupName)
		}
		klog.Errorf("backup schedule %s/%s, get log backup %s failed, err: %v", ns, bsName, logBackupName, err)
		return nil, err
	}

	checkpoint, err := config.ParseTSStringToGoTime(existedLog.Status.LogCheckpointTs)
	if err != nil {
		return nil, err
	}
	if checkpoint.IsZero() {
		return nil, nil
	}

	// If LogBackupStartTs is nil, it means the log backup is created in a older version (before V1.6.3)
	// It's real commit ts maybe very old and hard to catch up, so we set LogBackupStartTs to checkpoint.
	// The LogBackupStartTs will be used to determine the start time of compact.
	if bs.Status.LogBackupStartTs == nil {
		bs.Status.LogBackupStartTs = &metav1.Time{Time: checkpoint}
	}

	if checkpoint.Before(bs.Status.LogBackupStartTs.Time) {
		return nil, nil
	}

	return &checkpoint, nil
}

// getLastScheduledTime return the newest time need to be scheduled according last backup time.
// the return time is not before now and return nil if there's no such time.
func getLastScheduledTime(bs *v1alpha1.BackupSchedule, nowFn nowFn) (*time.Time, error) {
	ns := bs.GetNamespace()
	bsName := bs.GetName()

	sched, err := cron.ParseStandard(bs.Spec.Schedule)
	if err != nil {
		return nil, fmt.Errorf("parse backup schedule %s/%s cron format %s failed, err: %v", ns, bsName, bs.Spec.Schedule, err)
	}

	var earliestTime time.Time
	if bs.Status.LastBackupTime != nil {
		earliestTime = bs.Status.LastBackupTime.Time
	} else if bs.Status.AllBackupCleanTime != nil {
		// Recovery from a long paused backup schedule may cause problem like "incorrect clock",
		// so we introduce AllBackupCleanTime field to solve this problem.
		earliestTime = bs.Status.AllBackupCleanTime.Time
	} else {
		// If none found, then this is either a recently created backupSchedule,
		// or the backupSchedule status info was somehow lost,
		// or that we have started a backup, but have not update backupSchedule status yet
		// (distributed systems can have arbitrary delays).
		// In any case, use the creation time of the backupSchedule as last known start time.
		earliestTime = bs.CreationTimestamp.Time
	}

	now := nowFn()
	if earliestTime.After(now) {
		// timestamp fallback, waiting for the next backup schedule period
		klog.Errorf("backup schedule %s/%s timestamp fallback, lastBackupTime: %s, now: %s",
			ns, bsName, earliestTime.Format(time.RFC3339), now.Format(time.RFC3339))
		return nil, nil
	}

	var scheduledTimes []time.Time
	for t := sched.Next(earliestTime); !t.After(now); t = sched.Next(t) {
		scheduledTimes = append(scheduledTimes, t)
		// If there is a bug somewhere, or incorrect clock
		// on controller's server or apiservers (for setting creationTimestamp)
		// then there could be so many missed start times (it could be off
		// by decades or more). So, we need to set LastBackupTime to now() in order to let
		// next reconcile succeed.
		if len(scheduledTimes) > 1000 {
			// We can't get the last backup schedule time
			if bs.Status.LastBackupTime == nil && bs.Status.AllBackupCleanTime != nil {
				// Recovery backup schedule from pause status, should refresh AllBackupCleanTime to avoid unschedulable problem
				bs.Status.AllBackupCleanTime = &metav1.Time{Time: nowFn()}
				return nil, controller.RequeueErrorf("recovery backup schedule %s/%s from pause status, refresh AllBackupCleanTime.", ns, bsName)
			}
			klog.Warning("Too many missed start backup schedule time (> 1000). Fail current one.")
			offset := sched.Next(t).Sub(t)
			bs.Status.LastBackupTime = &metav1.Time{Time: time.Now().Add(-offset)}
			return nil, nil
		}
	}

	if len(scheduledTimes) == 0 {
		klog.V(4).Infof("unmet backup schedule %s/%s start time, waiting for the next backup schedule period", ns, bsName)
		return nil, nil
	}
	scheduledTime := scheduledTimes[len(scheduledTimes)-1]
	return &scheduledTime, nil
}

func buildBackup(bs *v1alpha1.BackupSchedule, timestamp time.Time) *v1alpha1.Backup {
	ns := bs.GetNamespace()
	bsName := bs.GetName()

	backupSpec := *bs.Spec.BackupTemplate.DeepCopy()
	if backupSpec.BR == nil {
		if backupSpec.StorageClassName == nil || *backupSpec.StorageClassName == "" {
			backupSpec.StorageClassName = bs.Spec.StorageClassName
		}
		if backupSpec.VolumeAttributesClassName == nil || *backupSpec.VolumeAttributesClassName == "" {
			backupSpec.VolumeAttributesClassName = bs.Spec.VolumeAttributesClassName
		}

		if backupSpec.StorageSize == "" {
			if bs.Spec.StorageSize != "" {
				backupSpec.StorageSize = bs.Spec.StorageSize
			} else {
				backupSpec.StorageSize = constants.DefaultStorageSize
			}
		}
	} else {
		var pdAddress, clusterNamespace string
		clusterNamespace = backupSpec.BR.ClusterNamespace
		if backupSpec.BR.ClusterNamespace == "" {
			clusterNamespace = ns
		}
		pdAddress = fmt.Sprintf("%s-pd.%s:%d", backupSpec.BR.Cluster, clusterNamespace, v1alpha1.DefaultPDClientPort)

		backupPrefix := strings.ReplaceAll(pdAddress, ":", "-") + "-" + timestamp.UTC().Format(v1alpha1.BackupNameTimeFormat)
		if backupSpec.S3 != nil {
			backupSpec.S3.Prefix = path.Join(backupSpec.S3.Prefix, backupPrefix)
		} else if backupSpec.Gcs != nil {
			backupSpec.Gcs.Prefix = path.Join(backupSpec.Gcs.Prefix, backupPrefix)
		} else if backupSpec.Azblob != nil {
			backupSpec.Azblob.Prefix = path.Join(backupSpec.Azblob.Prefix, backupPrefix)
		} else if backupSpec.Local != nil {
			backupSpec.Local.Prefix = path.Join(backupSpec.Local.Prefix, backupPrefix)
		}
	}

	if bs.Spec.ImagePullSecrets != nil {
		backupSpec.ImagePullSecrets = bs.Spec.ImagePullSecrets
	}

	bsLabel := util.CombineStringMap(label.NewBackupSchedule().Instance(bsName).BackupSchedule(bsName), bs.Labels)
	backup := &v1alpha1.Backup{
		Spec: backupSpec,
		ObjectMeta: metav1.ObjectMeta{
			Namespace:   ns,
			Name:        bs.GetBackupCRDName(timestamp),
			Labels:      bsLabel,
			Annotations: bs.Annotations,
			OwnerReferences: []metav1.OwnerReference{
				controller.GetBackupScheduleOwnerRef(bs),
			},
		},
	}

	return backup
}

func buildLogBackup(bs *v1alpha1.BackupSchedule, timestamp time.Time) *v1alpha1.Backup {
	ns := bs.GetNamespace()
	bsName := bs.GetName()

	if bs.Spec.LogBackupTemplate == nil {
		return nil
	}

	logBackupSpec := *bs.Spec.LogBackupTemplate.DeepCopy()

	logBackupPrefix := "log" + "-" + timestamp.UTC().Format(v1alpha1.BackupNameTimeFormat)
	if logBackupSpec.S3 != nil {
		logBackupSpec.S3.Prefix = path.Join(logBackupSpec.S3.Prefix, logBackupPrefix)
	} else if logBackupSpec.Gcs != nil {
		logBackupSpec.Gcs.Prefix = path.Join(logBackupSpec.Gcs.Prefix, logBackupPrefix)
	} else if logBackupSpec.Azblob != nil {
		logBackupSpec.Azblob.Prefix = path.Join(logBackupSpec.Azblob.Prefix, logBackupPrefix)
	} else if logBackupSpec.Local != nil {
		logBackupSpec.Local.Prefix = path.Join(logBackupSpec.Local.Prefix, logBackupPrefix)
	}

	if bs.Spec.ImagePullSecrets != nil {
		logBackupSpec.ImagePullSecrets = bs.Spec.ImagePullSecrets
	}

	bsLabel := util.CombineStringMap(label.NewBackupSchedule().Instance(bsName).BackupSchedule(bsName), bs.Labels)
	logBackup := &v1alpha1.Backup{
		Spec: logBackupSpec,
		ObjectMeta: metav1.ObjectMeta{
			Namespace:   ns,
			Name:        bs.GetLogBackupCRDName(),
			Labels:      bsLabel,
			Annotations: bs.Annotations,
			OwnerReferences: []metav1.OwnerReference{
				controller.GetBackupScheduleOwnerRef(bs),
			},
		},
	}

	return logBackup
}

func buildCompactBackup(bs *v1alpha1.BackupSchedule, startTs, endTs, now time.Time) *v1alpha1.CompactBackup {
	ns := bs.GetNamespace()
	bsName := bs.GetName()

	if bs.Spec.CompactBackupTemplate == nil {
		return nil
	}

	compactSpec := *bs.Spec.CompactBackupTemplate.DeepCopy()
	compactSpec.StartTs = startTs.UTC().Format(v1alpha1.BackupTimestampFormat)
	compactSpec.EndTs = endTs.UTC().Format(v1alpha1.BackupTimestampFormat)

	logBackupPrefix := "log" + "-" + bs.Status.LogBackupStartTs.UTC().Format(v1alpha1.BackupNameTimeFormat)
	if compactSpec.S3 != nil {
		compactSpec.S3.Prefix = path.Join(compactSpec.S3.Prefix, logBackupPrefix)
	} else if compactSpec.Gcs != nil {
		compactSpec.Gcs.Prefix = path.Join(compactSpec.Gcs.Prefix, logBackupPrefix)
	} else if compactSpec.Azblob != nil {
		compactSpec.Azblob.Prefix = path.Join(compactSpec.Azblob.Prefix, logBackupPrefix)
	} else if compactSpec.Local != nil {
		compactSpec.Local.Prefix = path.Join(compactSpec.Local.Prefix, logBackupPrefix)
	}

	if bs.Spec.ImagePullSecrets != nil {
		compactSpec.ImagePullSecrets = bs.Spec.ImagePullSecrets
	}

	bsLabel := util.CombineStringMap(label.NewBackupSchedule().Instance(bsName).BackupSchedule(bsName), bs.Labels)
	compactBackup := &v1alpha1.CompactBackup{
		Spec: compactSpec,
		ObjectMeta: metav1.ObjectMeta{
			Namespace:   ns,
			Name:        bs.GetCompactBackupCRDName(now),
			Labels:      bsLabel,
			Annotations: bs.Annotations,
			OwnerReferences: []metav1.OwnerReference{
				controller.GetBackupScheduleOwnerRef(bs),
			},
		},
	}
	klog.Infof("build compact backup %s/%s", ns, bsName)
	return compactBackup
}

func createBackup(bkController controller.BackupControlInterface, bs *v1alpha1.BackupSchedule, timestamp time.Time) (*v1alpha1.Backup, error) {
	bk := buildBackup(bs, timestamp)
	return bkController.CreateBackup(bk)
}

func (bm *backupScheduleManager) backupGC(bs *v1alpha1.BackupSchedule) {
	// Time retention takes precedence when both policies are configured.
	switch {
	case bs.Spec.MaxReservedTime != nil:
		defer bm.compactGCByMaxReservedTime(bs)
	case bs.Spec.MaxBackups != nil && *bs.Spec.MaxBackups > 0:
		defer bm.compactGCByMaxBackups(bs)
	default:
		klog.Warningf("backup schedule %s/%s does not set backup gc policy", bs.Namespace, bs.Name)
		return
	}

	backups, err := bm.getBackupList(bs)
	if err != nil {
		klog.Errorf("list backups for GC: %v", err)
		return
	}
	history := classifyBackups(bs, backups)
	expired, truncateTSO, err := history.expired(bs, bm.now())
	if err != nil {
		klog.Errorf("backup schedule %s/%s: cannot calculate retention: %v", bs.Namespace, bs.Name, err)
		return
	}
	for _, b := range expired {
		if err := bm.deps.BackupControl.DeleteBackup(b); err != nil {
			klog.Errorf("backup schedule %s/%s gc backup %s failed: %v", bs.Namespace, bs.Name, b.Name, err)
			return
		}
		klog.Infof("backup schedule %s/%s gc backup %s success", bs.Namespace, bs.Name, b.Name)
	}
	// The informer may not have observed the successor just created by Sync.
	if len(expired) == len(backups) && slices.ContainsFunc(expired, func(b *v1alpha1.Backup) bool { return b.Name == bs.Status.LastBackup }) {
		bm.resetLastBackup(bs)
	}

	if bs.Spec.CompactBackupTemplate != nil {
		if bs.Status.LastCompactProgress == nil {
			return
		}
		truncateTSO = min(truncateTSO, config.GoTimeToTS(bs.Status.LastCompactProgress.Time))
	}
	if truncateTSO > 0 {
		// TruncateLogBackup mutates the spec. Keep the informer object read-only.
		if err := bm.deps.BackupControl.TruncateLogBackup(history.stream.DeepCopy(), truncateTSO); err != nil {
			klog.Errorf("backup schedule %s/%s truncate log backup %s to %d failed: %v", bs.Namespace, bs.Name, history.stream.Name, truncateTSO, err)
			return
		}
		klog.Infof("backup schedule %s/%s truncate log backup %s to %d success", bs.Namespace, bs.Name, history.stream.Name, truncateTSO)
	}
}

func (bm *backupScheduleManager) compactGCByMaxReservedTime(bs *v1alpha1.BackupSchedule) {
	ns := bs.GetNamespace()
	bsName := bs.GetName()

	reservedTime, err := time.ParseDuration(*bs.Spec.MaxReservedTime)
	if err != nil {
		klog.Errorf("backup schedule %s/%s, invalid MaxReservedTime %s", ns, bsName, *bs.Spec.MaxReservedTime)
		return
	}

	compactList, err := bm.getCompactList(bs)
	if err != nil {
		klog.Errorf("compactGCByMaxReservedTime, err: %s", err)
		return
	}

	sort.Slice(compactList, func(i, j int) bool {
		return compactList[i].CreationTimestamp.Unix() < compactList[j].CreationTimestamp.Unix()
	})

	expired, err := calculateExpiredCompacts(compactList, reservedTime)
	if err != nil {
		klog.Errorf("caculate expired compact without log backup, err: %s", err)
		return
	}

	for _, compact := range expired {
		// delete the expired backup
		if err = bm.deps.CompactControl.DeleteCompactBackup(compact); err != nil {
			klog.Errorf("backup schedule %s/%s gc compact %s failed, err %v", ns, bsName, compact.GetName(), err)
			return
		}
		klog.Infof("backup schedule %s/%s gc compact %s success", ns, bsName, compact.GetName())
	}

	if len(expired) > 0 && len(expired) == len(compactList) {
		bs.Status.LastCompact = ""
	}
}

// A failed attempt is eligible for cleanup, but cannot replace a recovery point.
type snapshot struct {
	backup *v1alpha1.Backup
	ts     uint64
}

type backupHistory struct {
	snapshots []snapshot // oldest data first, regardless of CR creation order
	failed    []*v1alpha1.Backup
	stream    *v1alpha1.Backup
}

func classifyBackups(bs *v1alpha1.BackupSchedule, backups []*v1alpha1.Backup) backupHistory {
	var h backupHistory
	for _, b := range backups {
		if b.DeletionTimestamp != nil || !metav1.IsControlledBy(b, bs) {
			continue
		}
		if b.Spec.Mode == v1alpha1.BackupModeLog {
			if bs.Status.LogBackup != nil && b.Name == *bs.Status.LogBackup {
				h.stream = b
			}
			continue
		}
		if v1alpha1.IsBackupFailed(b) || v1alpha1.IsBackupInvalid(b) {
			if !v1alpha1.IsBackupComplete(b) {
				h.failed = append(h.failed, b)
			}
			continue
		}
		if !v1alpha1.IsBackupComplete(b) {
			continue
		}
		ts, err := config.ParseTSString(b.Status.CommitTs)
		if err != nil || ts == 0 {
			klog.Warningf("backup %s/%s has no valid commit timestamp, skipping GC for it", b.Namespace, b.Name)
			continue
		}
		h.snapshots = append(h.snapshots, snapshot{b, ts})
	}
	slices.SortFunc(h.snapshots, func(a, b snapshot) int {
		if a.ts == b.ts {
			return strings.Compare(a.backup.Name, b.backup.Name)
		}
		return cmp.Compare(a.ts, b.ts)
	})
	return h
}

func sameBRCluster(a, b *v1alpha1.Backup) bool {
	x, y := a.Spec.BR, b.Spec.BR
	return x != nil && y != nil && x.Cluster != "" && x.Cluster == y.Cluster &&
		cmp.Or(x.ClusterNamespace, a.Namespace) == cmp.Or(y.ClusterNamespace, b.Namespace)
}

func sameBackupScope(a, b *v1alpha1.Backup) bool {
	x, y := &a.Spec, &b.Spec
	if cmp.Or(x.Type, v1alpha1.BackupTypeFull) != cmp.Or(y.Type, v1alpha1.BackupTypeFull) ||
		cmp.Or(x.Mode, v1alpha1.BackupModeSnapshot) != cmp.Or(y.Mode, v1alpha1.BackupModeSnapshot) ||
		!slices.Equal(x.TableFilter, y.TableFilter) {
		return false
	}
	if x.BR == nil || y.BR == nil {
		return x.BR == y.BR && reflect.DeepEqual(x.From, y.From) && reflect.DeepEqual(x.Dumpling, y.Dumpling)
	}
	return sameBRCluster(a, b) && x.BR.DB == y.BR.DB && x.BR.Table == y.BR.Table && slices.Equal(x.BR.Options, y.BR.Options)
}

// Keep the last recovery point before each scope change. A template edit
// must not prevent subsequent snapshots of the new scope from aging out.
func expiredSnapshots(snaps []snapshot, keepFrom int) []*v1alpha1.Backup {
	var expired []*v1alpha1.Backup
	for i, s := range snaps[:keepFrom] {
		if keepFrom == len(snaps) || sameBackupScope(s.backup, snaps[i+1].backup) {
			expired = append(expired, s.backup)
		}
	}
	return expired
}

func (h backupHistory) expired(bs *v1alpha1.BackupSchedule, now time.Time) ([]*v1alpha1.Backup, uint64, error) {
	var expired []*v1alpha1.Backup
	var keepFrom int
	if bs.Spec.MaxReservedTime != nil {
		period, err := time.ParseDuration(*bs.Spec.MaxReservedTime)
		if err != nil {
			return nil, 0, err
		}
		cutoff := now.Add(-period)
		for _, b := range h.failed {
			if b.CreationTimestamp.Time.Before(cutoff) {
				expired = append(expired, b)
			}
		}
		if h.stream != nil {
			snapshots, truncate, err := calExpiredBackupsAndLogBackup(h.snapshots, h.stream, period)
			return append(expired, snapshots...), truncate, err
		}
		if bs.Spec.LogBackupTemplate == nil && bs.Status.LogBackup == nil {
			// A missing log backup must never turn PITR into snapshot-only GC.
			limit := config.GoTimeToTS(cutoff)
			keepFrom = sort.Search(len(h.snapshots), func(i int) bool { return h.snapshots[i].ts >= limit })
		}
	} else {
		n := int(*bs.Spec.MaxBackups)
		keepFrom = max(0, len(h.snapshots)-n)
		// Fill unused slots with recent failures. Preserve LastBackup until
		// scheduling has consumed its failure evidence.
		sort.Sort(byCreateTimeDesc(h.failed))
		for i, b := range h.failed {
			if i+len(h.snapshots) >= n && b.Name != bs.Status.LastBackup {
				expired = append(expired, b)
			}
		}
	}
	return append(expired, expiredSnapshots(h.snapshots, keepFrom)...), 0, nil
}

// Keep the snapshot at or before the start of each recovery window.
func windowBase(snaps []snapshot, end uint64, period time.Duration) int {
	cutoff := config.GoTimeToTS(config.TSToGoTime(end).Add(-period))
	return max(0, sort.Search(len(snaps), func(i int) bool { return snaps[i].ts > cutoff })-1)
}

func calExpiredBackupsAndLogBackup(snaps []snapshot, stream *v1alpha1.Backup, period time.Duration) ([]*v1alpha1.Backup, uint64, error) {
	if len(snaps) < 2 {
		return nil, 0, nil
	}
	checkpoint, err := config.ParseTSString(stream.Status.LogCheckpointTs)
	if err != nil {
		return nil, 0, err
	}
	if !sameBRCluster(snaps[len(snaps)-1].backup, stream) {
		return nil, 0, fmt.Errorf("log backup %s and snapshots have different source clusters", stream.Name)
	}
	// When a stream stalls, snapshots beyond its checkpoint can still age
	// out. They cannot replace the base of the recoverable log window.
	split := sort.Search(len(snaps), func(i int) bool { return snaps[i].ts > checkpoint })
	var expired []*v1alpha1.Backup
	if later := snaps[split:]; len(later) > 1 {
		expired = expiredSnapshots(later, windowBase(later, later[len(later)-1].ts, period))
	}
	if split < 2 {
		return expired, 0, nil
	}
	covered := snaps[:split]
	base := windowBase(covered, checkpoint, period)
	if base == 0 {
		return expired, 0, nil
	}
	start, err := config.ParseTSString(stream.Status.CommitTs)
	if err != nil {
		return nil, 0, err
	}
	older := expiredSnapshots(covered, base)
	expired = append(expired, older...)
	ts := covered[base].ts
	if start == 0 || ts <= start || len(older) != base || !sameBRCluster(covered[base].backup, stream) {
		return expired, 0, nil
	}
	return expired, ts, nil
}

// separateAllSnapshotBackupsAndLogBackup return all snapshot backups order by create time asc and log backup,
// this function is for test only
func separateAllSnapshotBackupsAndLogBackup(backupsList []*v1alpha1.Backup) ([]*v1alpha1.Backup, *v1alpha1.Backup) {
	var (
		ascBackupList = make([]*v1alpha1.Backup, 0)
		logBackup     *v1alpha1.Backup
	)

	for _, backup := range backupsList {
		if backup.Spec.Mode == v1alpha1.BackupModeLog {
			logBackup = backup
			continue
		}
		ascBackupList = append(ascBackupList, backup)
	}

	sort.Slice(ascBackupList, func(i, j int) bool {
		return ascBackupList[i].CreationTimestamp.Unix() < ascBackupList[j].CreationTimestamp.Unix()
	})
	return ascBackupList, logBackup
}

func calculateExpiredCompacts(compactsList []*v1alpha1.CompactBackup, reservedTime time.Duration) ([]*v1alpha1.CompactBackup, error) {
	expiredTS := config.TSToTSO(time.Now().Add(-1 * reservedTime).Unix())
	i := 0
	for ; i < len(compactsList); i++ {
		state := compactsList[i].Status.State
		if state != string(v1alpha1.BackupComplete) && state != string(v1alpha1.BackupFailed) {
			break
		}
		endTs, err := config.ParseTSString(compactsList[i].Spec.EndTs)
		if err != nil {
			return nil, perrors.Annotatef(err, "parse start tso: %s", compactsList[i].Spec.EndTs)
		}
		if endTs >= expiredTS {
			break
		}
	}
	return compactsList[:i], nil
}

func (bm *backupScheduleManager) compactGCByMaxBackups(bs *v1alpha1.BackupSchedule) {
	ns := bs.GetNamespace()
	bsName := bs.GetName()

	compactList, err := bm.getCompactList(bs)
	if err != nil {
		klog.Errorf("compactGCByMaxBackups failed, err: %s", err)
		return
	}

	// sort by creation time desc
	sort.Slice(compactList, func(i, j int) bool {
		return compactList[i].CreationTimestamp.Unix() > compactList[j].CreationTimestamp.Unix()
	})

	var deleteCount int
	for i, compact := range compactList {
		if i < int(*bs.Spec.MaxBackups) {
			continue
		}
		// delete the backup
		if err := bm.deps.CompactControl.DeleteCompactBackup(compact); err != nil {
			klog.Errorf("backup schedule %s/%s gc compact %s failed, err %v", ns, bsName, compact.GetName(), err)
			return
		}
		deleteCount += 1
		klog.Infof("backup schedule %s/%s gc compact %s success", ns, bsName, compact.GetName())
	}

	if deleteCount > 0 && deleteCount == len(compactList) {
		bs.Status.LastCompact = ""
	}
}

func (bm *backupScheduleManager) resetLastBackup(bs *v1alpha1.BackupSchedule) {
	bs.Status.LastBackupTime = nil
	bs.Status.LastBackup = ""
	bs.Status.AllBackupCleanTime = &metav1.Time{Time: bm.now()}
}

func (bm *backupScheduleManager) getBackupList(bs *v1alpha1.BackupSchedule) ([]*v1alpha1.Backup, error) {
	ns := bs.GetNamespace()
	bsName := bs.GetName()

	backupLabels := label.NewBackupSchedule().Instance(bsName).BackupSchedule(bsName)
	selector, err := backupLabels.Selector()
	if err != nil {
		return nil, fmt.Errorf("generate backup schedule %s/%s label selector failed, err: %v", ns, bsName, err)
	}
	backupsList, err := bm.deps.BackupLister.Backups(ns).List(selector)
	if err != nil {
		return nil, fmt.Errorf("get backup schedule %s/%s backup list failed, selector: %s, err: %v", ns, bsName, selector, err)
	}

	return backupsList, nil
}

func (bm *backupScheduleManager) getCompactList(bs *v1alpha1.BackupSchedule) ([]*v1alpha1.CompactBackup, error) {
	ns := bs.GetNamespace()
	bsName := bs.GetName()

	backupLabels := label.NewBackupSchedule().Instance(bsName).BackupSchedule(bsName)
	selector, err := backupLabels.Selector()
	if err != nil {
		return nil, fmt.Errorf("generate backup schedule %s/%s label selector failed, err: %v", ns, bsName, err)
	}
	compactList, err := bm.deps.CompactBackupLister.CompactBackups(ns).List(selector)
	if err != nil {
		return nil, fmt.Errorf("get backup schedule %s/%s backup list failed, selector: %s, err: %v", ns, bsName, selector, err)
	}

	return compactList, nil
}

type byCreateTimeDesc []*v1alpha1.Backup

func (b byCreateTimeDesc) Len() int      { return len(b) }
func (b byCreateTimeDesc) Swap(i, j int) { b[i], b[j] = b[j], b[i] }
func (b byCreateTimeDesc) Less(i, j int) bool {
	return b[j].CreationTimestamp.Before(&b[i].CreationTimestamp)
}

var _ backup.BackupScheduleManager = &backupScheduleManager{}

type FakeBackupScheduleManager struct {
	err error
}

func NewFakeBackupScheduleManager() *FakeBackupScheduleManager {
	return &FakeBackupScheduleManager{}
}

func (m *FakeBackupScheduleManager) SetSyncError(err error) {
	m.err = err
}

func (m *FakeBackupScheduleManager) Sync(bs *v1alpha1.BackupSchedule) error {
	if m.err != nil {
		return m.err
	}

	if bs.Status.LastBackupTime != nil {
		// simulate status update
		bs.Status.LastBackupTime = &metav1.Time{Time: bs.Status.LastBackupTime.Add(1 * time.Hour)}
	}
	return nil
}

var _ backup.BackupScheduleManager = &FakeBackupScheduleManager{}
