// Copyright 2023 PingCAP, Inc.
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
	"context"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	. "github.com/onsi/gomega"
	"github.com/pingcap/tidb-operator/pkg/apis/label"
	"github.com/pingcap/tidb-operator/pkg/apis/pingcap/v1alpha1"
	"github.com/pingcap/tidb-operator/pkg/backup/constants"
	listers "github.com/pingcap/tidb-operator/pkg/client/listers/pingcap/v1alpha1"
	"github.com/pingcap/tidb-operator/pkg/controller"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/tools/cache"
	"k8s.io/utils/pointer"
)

func TestManager(t *testing.T) {
	g := NewGomegaWithT(t)
	helper := newHelper(t)
	defer helper.close()
	deps := helper.deps
	m := NewBackupScheduleManager(deps).(*backupScheduleManager)
	var err error
	bs := &v1alpha1.BackupSchedule{}
	bs.Namespace = "ns"
	bs.Name = "bsname"
	bs.Spec.BackupTemplate.BR = &v1alpha1.BRConfig{Cluster: "db"}

	// test pause
	bs.Spec.Pause = true
	err = m.Sync(bs)
	g.Expect(err).Should(BeAssignableToTypeOf(&controller.IgnoreError{}))
	g.Expect(err.Error()).Should(MatchRegexp(".*has been paused.*"))

	// test canPerformNextBackup
	//
	// test not found last backup
	bs.Spec.Pause = false
	bs.Status.LastBackup = "backupname"
	err = m.canPerformNextBackup(bs)
	g.Expect(err).Should(BeNil())

	// test backup complete
	bk := &v1alpha1.Backup{}
	bk.Namespace = bs.Namespace
	bk.Name = bs.Status.LastBackup
	bk.Status.Conditions = append(bk.Status.Conditions, v1alpha1.BackupCondition{
		Type:   v1alpha1.BackupComplete,
		Status: v1.ConditionTrue,
	})
	helper.createBackup(bk)
	err = m.canPerformNextBackup(bs)
	g.Expect(err).Should(BeNil())
	helper.deleteBackup(bk)

	// test last backup invalid state
	bk.Status.Conditions = nil
	bk.Status.Conditions = append(bk.Status.Conditions, v1alpha1.BackupCondition{
		Type:   v1alpha1.BackupInvalid,
		Status: v1.ConditionTrue,
	})
	helper.createBackup(bk)
	err = m.canPerformNextBackup(bs)
	g.Expect(err).Should(BeNil())
	helper.deleteBackup(bk)

	// test last backup failed state and not scheduled yet
	bk.Status.Conditions = nil
	bk.Status.Conditions = append(bk.Status.Conditions, v1alpha1.BackupCondition{
		Type:   v1alpha1.BackupFailed,
		Status: v1.ConditionTrue,
	})
	helper.createBackup(bk)
	err = m.canPerformNextBackup(bs)
	g.Expect(err).Should(BeAssignableToTypeOf(&controller.RequeueError{}))
	helper.deleteBackup(bk)

	t.Log("start test normal Sync")
	bk.Status.Conditions = nil
	bs.Spec.Schedule = "0 0 * * *" // Run at midnight every day

	now := time.Now()
	m.now = func() time.Time { return now.AddDate(0, 0, -101) }
	m.resetLastBackup(bs)
	// 10 backup, one per day
	for i := -9; i <= 0; i++ {
		t.Log("loop id ", i)
		m.now = func() time.Time { return now.AddDate(0, 0, i) }
		err = m.Sync(bs)
		g.Expect(err).Should(BeNil())
		bks := helper.checkBacklist(bs.Namespace, i+10, false)
		// complete the backup created
		for i := range bks.Items {
			bk := bks.Items[i]
			changed := v1alpha1.UpdateBackupCondition(&bk.Status, &v1alpha1.BackupCondition{
				Type:   v1alpha1.BackupComplete,
				Status: v1.ConditionTrue,
			})
			if changed {
				bk.CreationTimestamp = metav1.Time{Time: m.now()}
				bk.Status.CommitTs = getTSOStr(m.now().Add(10 * time.Minute).Unix())
				t.Log("complete backup: ", bk.Name)
				helper.updateBackup(&bk)
			}
			g.Expect(err).Should(BeNil())
		}
	}

	t.Log("test setting MaxBackups")
	m.now = time.Now
	bs.Spec.MaxBackups = pointer.Int32Ptr(5)
	err = m.Sync(bs)
	g.Expect(err).Should(BeNil())
	helper.checkBacklist(bs.Namespace, 5, false)

	t.Log("test setting MaxReservedTime")
	bs.Spec.MaxBackups = nil
	bs.Spec.MaxReservedTime = pointer.StringPtr("71h")
	err = m.Sync(bs)
	g.Expect(err).Should(BeNil())
	helper.checkBacklist(bs.Namespace, 3, false)

	t.Log("test has log backup")
	bs.Spec.LogBackupTemplate = &v1alpha1.BackupSpec{Mode: v1alpha1.BackupModeLog, BR: bs.Spec.BackupTemplate.BR}
	logBackup := buildLogBackup(bs, now.Add(-72*time.Hour))
	logBackup.Status.CommitTs = getTSOStr(now.Add(-72 * time.Hour).Unix())
	logBackup.Status.LogCheckpointTs = getTSOStr(now.Unix())
	helper.createBackup(logBackup)
	bs.Status.LogBackup = &logBackup.Name
	bs.Status.LogBackupStartTs = &metav1.Time{Time: now.Add(-72 * time.Hour)}
	bs.Spec.MaxReservedTime = pointer.StringPtr("23h")
	err = m.Sync(bs)
	g.Expect(err).Should(BeNil())
	helper.checkBacklist(bs.Namespace, 2, true)
}

func TestScheduleWaitsForSameBackupAcrossCronTicks(t *testing.T) {
	h := newHelper(t)
	t.Cleanup(h.close)
	manager := NewBackupScheduleManager(h.deps).(*backupScheduleManager)
	now := time.Date(2026, 12, 7, 1, 0, 0, 0, time.UTC)
	manager.now = func() time.Time { return now }
	schedule := &v1alpha1.BackupSchedule{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "ns", Name: "readiness-schedule",
			CreationTimestamp: metav1.NewTime(now.Add(-time.Hour)),
		},
		Spec: v1alpha1.BackupScheduleSpec{
			Schedule: "0 * * * *",
			BackupTemplate: v1alpha1.BackupSpec{
				Mode: v1alpha1.BackupModeSnapshot,
				BR:   &v1alpha1.BRConfig{Cluster: "db"},
			},
		},
	}
	require.NoError(t, manager.Sync(schedule))
	backups := h.checkBacklist(schedule.Namespace, 1, false)
	waiting := backups.Items[0].DeepCopy()
	lastBackupTime := schedule.Status.LastBackupTime.DeepCopy()
	require.Equal(t, waiting.Name, schedule.Status.LastBackup)
	require.Empty(t, waiting.Status.Conditions)

	// A Backup waiting on initialization has neither a scheduled nor a terminal condition.
	for range 3 {
		now = now.Add(time.Hour)
		err := manager.Sync(schedule)
		require.True(t, controller.IsRequeueError(err), "got %v", err)
		require.Equal(t, waiting.Name, schedule.Status.LastBackup)
		require.Equal(t, lastBackupTime, schedule.Status.LastBackupTime)
		h.checkBacklist(schedule.Namespace, 1, false)
	}

	v1alpha1.UpdateBackupCondition(&waiting.Status, &v1alpha1.BackupCondition{
		Type: v1alpha1.BackupComplete, Status: v1.ConditionTrue,
	})
	h.updateBackup(waiting)
	require.NoError(t, manager.Sync(schedule))
	backups = h.checkBacklist(schedule.Namespace, 2, false)
	require.NotEqual(t, waiting.Name, schedule.Status.LastBackup)
	if backups.Items[0].Name == waiting.Name {
		waiting = backups.Items[1].DeepCopy()
	} else {
		waiting = backups.Items[0].DeepCopy()
	}
	require.Equal(t, waiting.Name, schedule.Status.LastBackup)

	for _, condition := range []v1alpha1.BackupConditionType{v1alpha1.BackupScheduled, v1alpha1.BackupFailed} {
		v1alpha1.UpdateBackupCondition(&waiting.Status, &v1alpha1.BackupCondition{
			Type: condition, Status: v1.ConditionTrue,
		})
	}
	h.updateBackup(waiting)
	now = now.Add(time.Hour)
	require.NoError(t, manager.Sync(schedule))
	require.NotEqual(t, waiting.Name, schedule.Status.LastBackup)
	h.checkBacklist(schedule.Namespace, 3, false)
}

func TestDeleteLastBackupJobChecksOwner(t *testing.T) {
	h := newHelper(t)
	defer h.close()
	manager := NewBackupScheduleManager(h.deps).(*backupScheduleManager)
	jobs := h.deps.KubeClientset.BatchV1().Jobs("ns")
	for _, name := range []string{"owned", "replaced", "unowned", "replaced-backup"} {
		t.Run(name, func(t *testing.T) {
			schedule := &v1alpha1.BackupSchedule{}
			schedule.Namespace, schedule.Name, schedule.UID = "ns", "schedule", "schedule-uid"
			schedule.Status.LastBackup = name
			backup := &v1alpha1.Backup{}
			backup.Namespace, backup.Name, backup.UID = "ns", name, "last-backup"
			backup.OwnerReferences = []metav1.OwnerReference{controller.GetBackupScheduleOwnerRef(schedule)}
			if name == "replaced-backup" {
				backup.OwnerReferences[0].UID = "other-schedule"
			}
			h.createBackup(backup)
			job := &batchv1.Job{}
			job.Namespace, job.Name = backup.Namespace, backup.GetBackupJobName()
			owner := controller.GetBackupOwnerRef(backup)
			if name == "replaced" {
				owner.UID = "different-backup"
			}
			if name != "unowned" {
				job.OwnerReferences = []metav1.OwnerReference{owner}
			}
			_, err := jobs.Create(context.TODO(), job, metav1.CreateOptions{})
			require.NoError(t, err)
			require.Eventually(t, func() bool {
				_, err := h.deps.JobLister.Jobs(job.Namespace).Get(job.Name)
				return err == nil
			}, 10*time.Second, 10*time.Millisecond)

			require.NoError(t, manager.deleteLastBackupJob(schedule))
			_, err = jobs.Get(context.TODO(), job.Name, metav1.GetOptions{})
			if name == "owned" {
				require.True(t, errors.IsNotFound(err))
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestScheduleAfterMissingScheduledCondition(t *testing.T) {
	h := newHelper(t)
	defer h.close()
	manager := NewBackupScheduleManager(h.deps).(*backupScheduleManager)
	br := &v1alpha1.BRConfig{Cluster: "db"}
	snapshot := v1alpha1.BackupSpec{Mode: v1alpha1.BackupModeSnapshot, BR: br}
	steps := func(types ...v1alpha1.BackupConditionType) []v1alpha1.BackupCondition {
		var conditions []v1alpha1.BackupCondition
		for _, typ := range types {
			conditions = append(conditions, v1alpha1.BackupCondition{Type: typ, Status: v1.ConditionTrue})
		}
		return conditions
	}
	prepare, running, failed := v1alpha1.BackupPrepare, v1alpha1.BackupRunning, v1alpha1.BackupFailed
	brFailure := steps(v1alpha1.BackupRestart, prepare, running, failed)
	unconfirmed := steps(prepare, failed)
	unconfirmed[1].Status = v1.ConditionUnknown
	for _, tc := range []struct {
		name       string
		spec       v1alpha1.BackupSpec
		conditions []v1alpha1.BackupCondition
		allow      bool
	}{
		{"prepare", snapshot, steps(prepare, failed), true},
		{"running", snapshot, steps(running, failed), true},
		{"br-failure", snapshot, brFailure, true},
		{"legacy", v1alpha1.BackupSpec{BR: br}, steps(prepare, running, failed), true},
		{"before-job", snapshot, steps(failed), false},
		{"before-prepare", snapshot, steps(v1alpha1.BackupRestart, failed), false},
		{"active", snapshot, steps(prepare, running), false},
		{"retry", snapshot, steps(prepare, running, v1alpha1.BackupRetryTheFailed), false},
		{"stale-failure", snapshot, steps(prepare, failed, running), false},
		{"unconfirmed", snapshot, unconfirmed, false},
		{"log", v1alpha1.BackupSpec{Mode: v1alpha1.BackupModeLog, BR: br}, steps(running, failed), false},
		{"export", v1alpha1.BackupSpec{Mode: v1alpha1.BackupModeSnapshot}, brFailure, false},
		{"volume", v1alpha1.BackupSpec{Mode: v1alpha1.BackupModeVolumeSnapshot, BR: br}, brFailure, false},
		{"unknown", v1alpha1.BackupSpec{Mode: "unknown", BR: br}, brFailure, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backup := &v1alpha1.Backup{Spec: tc.spec}
			backup.Namespace, backup.Name = "ns", tc.name
			for _, condition := range tc.conditions {
				v1alpha1.UpdateBackupCondition(&backup.Status, &condition)
			}
			if backup.Spec.Mode == v1alpha1.BackupModeLog {
				backup.Status.LogSubCommandStatuses = map[v1alpha1.LogSubCommandType]v1alpha1.LogSubCommandStatus{
					v1alpha1.LogStartCommand: {Phase: v1alpha1.BackupFailed},
				}
			}
			h.createBackup(backup)
			schedule := &v1alpha1.BackupSchedule{}
			schedule.Namespace, schedule.Name = backup.Namespace, tc.name
			schedule.Status.LastBackup = backup.Name
			singleErr := manager.canPerformNextBackup(schedule)

			// A different schedule in the group must observe the same failure.
			schedule.Labels = label.NewBackupScheduleGroup(tc.name)
			h.createBackupSchedule(schedule)
			peer := schedule.DeepCopy()
			peer.Name += "-peer"
			peer.UID = "peer"
			peer.Status.LastBackup = ""
			groupErr := manager.canPerformNextBackup(peer)
			if tc.allow {
				require.NoError(t, singleErr)
				require.NoError(t, groupErr)
			} else {
				require.True(t, controller.IsRequeueError(singleErr), "single: got %v", singleErr)
				require.True(t, controller.IsRequeueError(groupErr), "group: got %v", groupErr)
			}
		})
	}
}

func TestMultiSchedules(t *testing.T) {
	g := NewGomegaWithT(t)
	helper := newHelper(t)
	defer helper.close()
	deps := helper.deps
	m := NewBackupScheduleManager(deps).(*backupScheduleManager)
	var err error
	bs1 := &v1alpha1.BackupSchedule{}
	bs1.Namespace = "ns"
	bs1.Name = "bsname1"
	bs1.Status.LastBackup = "bs1_backupname"

	bk1 := &v1alpha1.Backup{}
	bk1.Namespace = bs1.Namespace
	bk1.Name = bs1.Status.LastBackup
	bk1.Status.Conditions = append(bk1.Status.Conditions, v1alpha1.BackupCondition{
		Type:   v1alpha1.BackupComplete,
		Status: v1.ConditionTrue,
	})
	helper.createBackup(bk1)
	helper.createBackupSchedule(bs1)

	err = m.canPerformNextBackup(bs1)
	g.Expect(err).Should(BeNil())

	// create another schedule, without the special label
	bs2 := &v1alpha1.BackupSchedule{}
	bs2.Namespace = "ns"
	bs2.Name = "bsname2"
	bs2.Status.LastBackup = "bs2_backupname"

	// test backup complete
	bk2 := &v1alpha1.Backup{}
	bk2.Namespace = bs2.Namespace
	bk2.Name = bs2.Status.LastBackup
	bk2.Status.Conditions = append(bk2.Status.Conditions, v1alpha1.BackupCondition{
		Type:   v1alpha1.BackupComplete,
		Status: v1.ConditionTrue,
	})
	helper.createBackup(bk2)
	helper.createBackupSchedule(bs2)
	err = m.canPerformNextBackup(bs2)
	g.Expect(err).Should(BeNil())
	helper.deleteBackup(bk1)
	helper.deleteBackup(bk2)
	helper.deleteBackupSchedule(bs1)
	helper.deleteBackupSchedule(bs2)

	// make 2 schedules in the same group, but neither has active backup
	bs11 := &v1alpha1.BackupSchedule{}
	bs11.Namespace = "ns"
	bs11.Name = "bsname11"
	bs11.Labels = label.NewBackupScheduleGroup("group1")
	bs11.Status.LastBackup = "bs11_backupname"

	bk11 := &v1alpha1.Backup{}
	bk11.Namespace = bs11.Namespace
	bk11.Name = bs11.Status.LastBackup
	bk11.Status.Conditions = append(bk11.Status.Conditions, v1alpha1.BackupCondition{
		Type:   v1alpha1.BackupComplete,
		Status: v1.ConditionTrue,
	})
	helper.createBackup(bk11)
	helper.createBackupSchedule(bs11)
	err = m.canPerformNextBackup(bs11)
	g.Expect(err).Should(BeNil())

	// create another schedule
	bs12 := &v1alpha1.BackupSchedule{}
	bs12.Namespace = "ns"
	bs12.Name = "bsname12"
	bs12.Labels = label.NewBackupScheduleGroup("group1")
	bs12.Status.LastBackup = "bs12_backupname"

	// test backup complete
	bk12 := &v1alpha1.Backup{}
	bk12.Namespace = bs12.Namespace
	bk12.Name = bs12.Status.LastBackup
	bk12.Status.Conditions = append(bk12.Status.Conditions, v1alpha1.BackupCondition{
		Type:   v1alpha1.BackupComplete,
		Status: v1.ConditionTrue,
	})
	helper.createBackup(bk12)
	helper.createBackupSchedule(bs12)
	err = m.canPerformNextBackup(bs12)
	g.Expect(err).Should(BeNil())
	helper.deleteBackup(bk11)
	helper.deleteBackup(bk12)
	helper.deleteBackupSchedule(bs11)
	helper.deleteBackupSchedule(bs12)

	// make 2 schedules in the same group, has conflicting backup
	bs21 := &v1alpha1.BackupSchedule{}
	bs21.Namespace = "ns"
	bs21.Name = "bsname21"
	bs21.Labels = label.NewBackupScheduleGroup("group2")
	bs21.Status.LastBackup = "bs21_backupname"

	bk21 := &v1alpha1.Backup{}
	bk21.Namespace = bs21.Namespace
	bk21.Name = bs21.Status.LastBackup
	bk21.Status.Conditions = append(bk21.Status.Conditions, v1alpha1.BackupCondition{
		Type:   v1alpha1.BackupRunning,
		Status: v1.ConditionTrue,
	})
	helper.createBackup(bk21)
	helper.createBackupSchedule(bs21)
	err = m.canPerformNextBackup(bs21)
	g.Expect(err.Error()).Should(MatchRegexp("backup schedule ns/bsname21, the last backup bs21_backupname is still running"))

	// create another schedule
	bs22 := &v1alpha1.BackupSchedule{}
	bs22.Namespace = "ns"
	bs22.Name = "bsname22"
	bs22.Labels = label.NewBackupScheduleGroup("group2")
	bs22.Status.LastBackup = "bs22_backupname"

	// test backup complete
	bk22 := &v1alpha1.Backup{}
	bk22.Namespace = bs22.Namespace
	bk22.Name = bs22.Status.LastBackup
	bk22.Status.Conditions = append(bk22.Status.Conditions, v1alpha1.BackupCondition{
		Type:   v1alpha1.BackupComplete,
		Status: v1.ConditionTrue,
	})
	helper.createBackup(bk22)
	helper.createBackupSchedule(bs22)
	err = m.canPerformNextBackup(bs22)
	g.Expect(err.Error()).Should(MatchRegexp("backup schedule ns/bsname22, the last backup bs21_backupname is still running"))
	helper.deleteBackup(bk21)
	helper.deleteBackup(bk22)
	helper.deleteBackupSchedule(bs21)
	helper.deleteBackupSchedule(bs22)
}

func TestGetLastScheduledTime(t *testing.T) {
	g := NewGomegaWithT(t)

	bs := &v1alpha1.BackupSchedule{
		Spec: v1alpha1.BackupScheduleSpec{},
		Status: v1alpha1.BackupScheduleStatus{
			LastBackupTime: &metav1.Time{},
		},
	}
	var getTime *time.Time
	var err error

	// test invalid format schedule
	bs.Spec.Schedule = "#$#$#$@"
	_, err = getLastScheduledTime(bs, time.Now)
	g.Expect(err).ShouldNot(BeNil())

	bs.Spec.Schedule = "0 0 * * *" // Run once a day at midnight
	now := time.Now()

	// test last backup time after now
	bs.Status.LastBackupTime.Time = now.AddDate(0, 0, 1)
	getTime, err = getLastScheduledTime(bs, time.Now)
	g.Expect(err).Should(BeNil())
	g.Expect(getTime).Should(BeNil())

	// test scheduled
	for i := 0; i < 10; i++ {
		bs.Status.LastBackupTime.Time = now.AddDate(0, 0, -i-1)
		getTime, err = getLastScheduledTime(bs, time.Now)
		g.Expect(err).Should(BeNil())
		g.Expect(getTime).ShouldNot(BeNil())
		expectTime := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.Local)
		g.Expect(*getTime).Should(Equal(expectTime))
	}

	// test too many miss
	bs.Status.LastBackupTime.Time = now.AddDate(-10, 0, 0)
	getTime, err = getLastScheduledTime(bs, time.Now)
	g.Expect(err).Should(BeNil())
	g.Expect(getTime).Should(BeNil())
	// next reconcile should succeed
	getTime, err = getLastScheduledTime(bs, time.Now)
	g.Expect(err).Should(BeNil())
	g.Expect(getTime).ShouldNot(BeNil())
}

func TestBuildBackup(t *testing.T) {
	now := time.Now()
	var get *v1alpha1.Backup

	// build BackupSchedule template
	bs := &v1alpha1.BackupSchedule{
		Spec: v1alpha1.BackupScheduleSpec{},
		Status: v1alpha1.BackupScheduleStatus{
			LastBackupTime: &metav1.Time{},
		},
	}
	bs.Namespace = "ns"
	bs.Name = "bsname"

	// build Backup template
	bk := &v1alpha1.Backup{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: bs.Namespace,
			Name:      bs.GetBackupCRDName(now),
			Labels:    label.NewBackupSchedule().Instance(bs.Name).BackupSchedule(bs.Name).Labels(),
			OwnerReferences: []metav1.OwnerReference{
				controller.GetBackupScheduleOwnerRef(bs),
			},
		},
		Spec: v1alpha1.BackupSpec{
			StorageSize: constants.DefaultStorageSize,
		},
	}

	// test BR == nil
	get = buildBackup(bs, now)
	if diff := cmp.Diff(bk, get); diff != "" {
		t.Errorf("unexpected (-want, +got): %s", diff)
	}
	// should keep StorageSize from BackupSchedule
	bs.Spec.StorageSize = "9527G"
	bk.Spec.StorageSize = bs.Spec.StorageSize
	bs.Spec.VolumeAttributesClassName = pointer.String("gold")
	bk.Spec.VolumeAttributesClassName = bs.Spec.VolumeAttributesClassName
	get = buildBackup(bs, now)
	if diff := cmp.Diff(bk, get); diff != "" {
		t.Errorf("unexpected (-want, +got): %s", diff)
	}

	// test BR != nil
	bs.Spec.BackupTemplate.BR = &v1alpha1.BRConfig{}
	bk.Spec.BR = bs.Spec.BackupTemplate.BR.DeepCopy()
	bk.Spec.StorageSize = "" // no use for BR
	bs.Spec.BackupTemplate.VolumeAttributesClassName = pointer.String("silver")
	bk.Spec.VolumeAttributesClassName = bs.Spec.BackupTemplate.VolumeAttributesClassName
	get = buildBackup(bs, now)
	if diff := cmp.Diff(bk, get); diff != "" {
		t.Errorf("unexpected (-want, +got): %s", diff)
	}
}

func TestSyncWithCompact(t *testing.T) {
	g := NewGomegaWithT(t)
	helper := newHelper(t)
	defer helper.close()
	deps := helper.deps
	m := NewBackupScheduleManager(deps).(*backupScheduleManager)
	var err error
	bs := &v1alpha1.BackupSchedule{}
	bs.Namespace = "ns"
	bs.Name = "bsname"
	bs.Spec.Schedule = "0 0 * * *" // Run at midnight every day
	bs.Spec.CompactInterval = pointer.StringPtr("30m")
	bs.Spec.MaxReservedTime = pointer.StringPtr("71h")

	now := time.Now()
	bs.Spec.CompactBackupTemplate = &v1alpha1.CompactSpec{Concurrency: 4}
	bs.Spec.LogBackupTemplate = &v1alpha1.BackupSpec{Mode: v1alpha1.BackupModeLog}
	logBackup := buildLogBackup(bs, now.Add(-1*time.Hour))
	logBackup.Status.CommitTs = getTSOStr(now.Add(-1 * time.Hour).Unix())
	logBackup.Status.LogCheckpointTs = getTSOStr(now.Unix())
	helper.createBackup(logBackup)
	bs.Status.LogBackup = &logBackup.Name
	bs.Status.LogBackupStartTs = &metav1.Time{Time: now.Add(-1 * time.Hour)}

	err = m.Sync(bs)
	g.Expect(err).Should(BeNil())
	_, err = deps.CompactBackupLister.CompactBackups(bs.Namespace).Get(bs.Status.LastCompact)
	g.Expect(err).Should(BeNil())
}

func TestSyncWithFastCompact(t *testing.T) {
	g := NewGomegaWithT(t)
	helper := newHelper(t)
	defer helper.close()
	deps := helper.deps
	m := NewBackupScheduleManager(deps).(*backupScheduleManager)
	var err error
	bs := &v1alpha1.BackupSchedule{}
	bs.Namespace = "ns"
	bs.Name = "bsname"
	bs.Spec.Schedule = "0/60 0 * * *" // Run every 60m
	bs.Spec.CompactInterval = pointer.StringPtr("5m")
	bs.Spec.MaxReservedTime = pointer.StringPtr("71h")

	now := time.Now()
	bs.Spec.CompactBackupTemplate = &v1alpha1.CompactSpec{Concurrency: 4}
	bs.Spec.LogBackupTemplate = &v1alpha1.BackupSpec{Mode: v1alpha1.BackupModeLog}
	logBackup := buildLogBackup(bs, now.Add(-1*time.Hour))
	logBackup.Status.CommitTs = getTSOStr(now.Add(-1 * time.Hour).Unix())
	logBackup.Status.LogCheckpointTs = getTSOStr(now.Unix())
	helper.createBackup(logBackup)
	bs.Status.LogBackup = &logBackup.Name
	bs.Status.LogBackupStartTs = &metav1.Time{Time: now.Add(-1 * time.Hour)}
	bs.Status.LastBackupTime = &metav1.Time{Time: now}

	err = m.Sync(bs)
	g.Expect(err).Should(BeNil())
	lastCompact, err := deps.CompactBackupLister.CompactBackups(bs.Namespace).Get(bs.Status.LastCompact)
	g.Expect(err).Should(BeNil())
	//expect to compact 3*5minutes
	expectEndTs := now.Add(-45 * time.Minute).UTC().Format(v1alpha1.BackupTimestampFormat)
	g.Expect(lastCompact.Spec.EndTs).Should(Equal(expectEndTs))
}

func TestSyncWithCompactRoutineCompact(t *testing.T) {
	g := NewGomegaWithT(t)
	helper := newHelper(t)
	defer helper.close()
	deps := helper.deps
	m := NewBackupScheduleManager(deps).(*backupScheduleManager)
	var err error
	bs := &v1alpha1.BackupSchedule{}
	bs.Namespace = "ns"
	bs.Name = "bsname"
	bs.Spec.Schedule = "0 0 * * *" // Run at midnight every day
	bs.Spec.CompactInterval = pointer.StringPtr("30m")
	bs.Spec.MaxReservedTime = pointer.StringPtr("71h")

	now := time.Now()
	bs.Spec.CompactBackupTemplate = &v1alpha1.CompactSpec{Concurrency: 4}
	bs.Spec.LogBackupTemplate = &v1alpha1.BackupSpec{Mode: v1alpha1.BackupModeLog}
	logBackup := buildLogBackup(bs, now.Add(-1*time.Hour))
	logBackup.Status.CommitTs = getTSOStr(now.Add(-1 * time.Hour).Unix())
	logBackup.Status.LogCheckpointTs = getTSOStr(now.Unix())
	helper.createBackup(logBackup)
	bs.Status.LogBackup = &logBackup.Name
	bs.Status.LogBackupStartTs = &metav1.Time{Time: now.Add(-1 * time.Hour)}
	logBackup.Status.LogCheckpointTs = getTSOStr(now.Unix())
	bs.Status.LastCompactProgress = &metav1.Time{Time: now.Add(-10 * time.Minute)}
	bs.Status.LastCompactExecutionTs = &metav1.Time{Time: now.Add(-20 * time.Minute)}

	err = m.Sync(bs)
	g.Expect(err).Should(BeNil())
	_, err = deps.CompactBackupLister.CompactBackups(bs.Namespace).Get(bs.Status.LastCompact)
	g.Expect(errors.IsNotFound(err)).Should(BeTrue())
}

func TestSyncWithMinCompactStartTs(t *testing.T) {
	g := NewGomegaWithT(t)
	helper := newHelper(t)
	defer helper.close()
	deps := helper.deps
	m := NewBackupScheduleManager(deps).(*backupScheduleManager)
	var err error
	bs := &v1alpha1.BackupSchedule{}
	bs.Namespace = "ns"
	bs.Name = "bsname"
	bs.Spec.Schedule = "0 0 * * *"
	bs.Spec.CompactInterval = pointer.StringPtr("30m")
	bs.Spec.MaxReservedTime = pointer.StringPtr("71h")

	now := time.Now()
	// Set MinCompactStartTs to be later than LogBackupStartTs
	minStartTime := now.Add(-30 * time.Minute)
	bs.Spec.MinCompactStartTs = pointer.StringPtr(minStartTime.Format(v1alpha1.BackupTimestampFormat))
	bs.Spec.CompactBackupTemplate = &v1alpha1.CompactSpec{Concurrency: 4}
	bs.Spec.LogBackupTemplate = &v1alpha1.BackupSpec{Mode: v1alpha1.BackupModeLog}

	logBackup := buildLogBackup(bs, now.Add(-1*time.Hour))
	logBackup.Status.CommitTs = getTSOStr(now.Add(-1 * time.Hour).Unix())
	logBackup.Status.LogCheckpointTs = getTSOStr(now.Unix())
	helper.createBackup(logBackup)
	bs.Status.LogBackup = &logBackup.Name
	// Set LogBackupStartTs to be earlier than MinCompactStartTs to trigger adjustment
	bs.Status.LogBackupStartTs = &metav1.Time{Time: now.Add(-1 * time.Hour)}

	// Set a fixed time function to ensure consistent behavior
	fixedNow := now
	m.now = func() time.Time { return fixedNow }

	err = m.Sync(bs)
	g.Expect(err).Should(BeNil())

	lastCompact, err := deps.CompactBackupLister.CompactBackups(bs.Namespace).Get(bs.Status.LastCompact)
	g.Expect(err).Should(BeNil())
	g.Expect(lastCompact.Spec.StartTs).Should(Equal(minStartTime.UTC().Format(v1alpha1.BackupTimestampFormat)))
}

func TestSyncWithMinCompactStartTsNoAdjustment(t *testing.T) {
	g := NewGomegaWithT(t)
	helper := newHelper(t)
	defer helper.close()
	deps := helper.deps
	m := NewBackupScheduleManager(deps).(*backupScheduleManager)
	var err error
	bs := &v1alpha1.BackupSchedule{}
	bs.Namespace = "ns"
	bs.Name = "bsname"
	bs.Spec.Schedule = "0 0 * * *"
	bs.Spec.CompactInterval = pointer.StringPtr("30m")
	bs.Spec.MaxReservedTime = pointer.StringPtr("71h")

	now := time.Now()
	minStartTime := now.Add(-2 * time.Hour)
	bs.Spec.MinCompactStartTs = pointer.StringPtr(minStartTime.UTC().Format(v1alpha1.BackupTimestampFormat))
	bs.Spec.CompactBackupTemplate = &v1alpha1.CompactSpec{Concurrency: 4}
	bs.Spec.LogBackupTemplate = &v1alpha1.BackupSpec{Mode: v1alpha1.BackupModeLog}

	logBackup := buildLogBackup(bs, now.Add(-1*time.Hour))
	logBackup.Status.CommitTs = getTSOStr(now.Add(-1 * time.Hour).Unix())
	logBackup.Status.LogCheckpointTs = getTSOStr(now.Unix())
	helper.createBackup(logBackup)
	bs.Status.LogBackup = &logBackup.Name
	bs.Status.LogBackupStartTs = &metav1.Time{Time: now.Add(-1 * time.Hour)}

	// Set a fixed time function to ensure consistent behavior
	fixedNow := now
	m.now = func() time.Time { return fixedNow }

	err = m.Sync(bs)
	g.Expect(err).Should(BeNil())

	lastCompact, err := deps.CompactBackupLister.CompactBackups(bs.Namespace).Get(bs.Status.LastCompact)
	g.Expect(err).Should(BeNil())
	expectedStartTs := bs.Status.LogBackupStartTs.Time.UTC().Format(v1alpha1.BackupTimestampFormat)
	g.Expect(lastCompact.Spec.StartTs).Should(Equal(expectedStartTs))
}

func TestSyncWithInvalidMinCompactStartTs(t *testing.T) {
	g := NewGomegaWithT(t)
	helper := newHelper(t)
	defer helper.close()
	deps := helper.deps
	m := NewBackupScheduleManager(deps).(*backupScheduleManager)
	var err error
	bs := &v1alpha1.BackupSchedule{}
	bs.Namespace = "ns"
	bs.Name = "bsname"
	bs.Spec.Schedule = "0 0 * * *"
	bs.Spec.CompactInterval = pointer.StringPtr("30m")
	bs.Spec.MaxReservedTime = pointer.StringPtr("71h")

	now := time.Now()
	bs.Spec.MinCompactStartTs = pointer.StringPtr("invalid-timestamp")
	bs.Spec.CompactBackupTemplate = &v1alpha1.CompactSpec{Concurrency: 4}
	bs.Spec.LogBackupTemplate = &v1alpha1.BackupSpec{Mode: v1alpha1.BackupModeLog}

	logBackup := buildLogBackup(bs, now.Add(-1*time.Hour))
	logBackup.Status.CommitTs = getTSOStr(now.Add(-1 * time.Hour).Unix())
	logBackup.Status.LogCheckpointTs = getTSOStr(now.Unix())
	helper.createBackup(logBackup)
	bs.Status.LogBackup = &logBackup.Name
	bs.Status.LogBackupStartTs = &metav1.Time{Time: now.Add(-1 * time.Hour)}

	// Set a fixed time function to ensure consistent behavior
	fixedNow := now
	m.now = func() time.Time { return fixedNow }

	err = m.Sync(bs)
	g.Expect(err).Should(BeNil())

	// Should not create compact backup due to invalid MinCompactStartTs
	_, err = deps.CompactBackupLister.CompactBackups(bs.Namespace).Get(bs.Status.LastCompact)
	g.Expect(errors.IsNotFound(err)).Should(BeTrue())
}

func TestSyncWithEmptyMinCompactStartTs(t *testing.T) {
	g := NewGomegaWithT(t)
	helper := newHelper(t)
	defer helper.close()
	deps := helper.deps
	m := NewBackupScheduleManager(deps).(*backupScheduleManager)
	var err error
	bs := &v1alpha1.BackupSchedule{}
	bs.Namespace = "ns"
	bs.Name = "bsname"
	bs.Spec.Schedule = "0 0 * * *"
	bs.Spec.CompactInterval = pointer.StringPtr("30m")
	bs.Spec.MaxReservedTime = pointer.StringPtr("71h")

	now := time.Now()
	bs.Spec.MinCompactStartTs = pointer.StringPtr("")
	bs.Spec.CompactBackupTemplate = &v1alpha1.CompactSpec{Concurrency: 4}
	bs.Spec.LogBackupTemplate = &v1alpha1.BackupSpec{Mode: v1alpha1.BackupModeLog}

	logBackup := buildLogBackup(bs, now.Add(-1*time.Hour))
	logBackup.Status.CommitTs = getTSOStr(now.Add(-1 * time.Hour).Unix())
	logBackup.Status.LogCheckpointTs = getTSOStr(now.Unix())
	helper.createBackup(logBackup)
	bs.Status.LogBackup = &logBackup.Name
	bs.Status.LogBackupStartTs = &metav1.Time{Time: now.Add(-1 * time.Hour)}

	// Set a fixed time function to ensure consistent behavior
	fixedNow := now
	m.now = func() time.Time { return fixedNow }

	err = m.Sync(bs)
	g.Expect(err).Should(BeNil())

	lastCompact, err := deps.CompactBackupLister.CompactBackups(bs.Namespace).Get(bs.Status.LastCompact)
	g.Expect(err).Should(BeNil())
	expectedStartTs := bs.Status.LogBackupStartTs.Time.UTC().Format(v1alpha1.BackupTimestampFormat)
	g.Expect(lastCompact.Spec.StartTs).Should(Equal(expectedStartTs))
}

func TestCalculateExpiredBackupsWithLogBackup(t *testing.T) {
	now := time.Now()
	recent := now.Add(-10 * time.Minute).Unix()
	day := func(days int) int64 { return now.Add(-time.Duration(days) * 24 * time.Hour).Unix() }
	one, two, three, four := day(1), day(2), day(3), day(4)
	for _, tc := range []struct {
		name              string
		timestamps        []int64
		start, checkpoint *int64
		deleted           int
		truncate          uint64
	}{
		{"starting", []int64{recent}, nil, nil, 0, 0},
		{"no checkpoint", []int64{three, two, one, recent}, &recent, nil, 1, 0},
		{"only base", []int64{three, one}, &four, &recent, 0, 0},
		{"before log start", []int64{three, two, one}, &one, &recent, 1, 0},
		{"two before log start", []int64{four, three, two, one}, &one, &recent, 2, 0},
		{"within log range", []int64{four, three, two, one}, &three, &recent, 2, getTSO(two)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bs := &v1alpha1.BackupSchedule{ObjectMeta: metav1.ObjectMeta{Name: "plan", UID: "schedule"}}
			bs.Spec.MaxReservedTime = pointer.StringPtr("24h")
			stream := fakeLogBackup(tc.start, tc.checkpoint)
			stream.Name = "stream"
			stream.Spec.Mode = v1alpha1.BackupModeLog
			bs.Status.LogBackup = &stream.Name
			backups := []*v1alpha1.Backup{stream}
			for _, ts := range tc.timestamps {
				backups = append(backups, fakeBackup(&ts))
			}
			for _, b := range backups {
				b.OwnerReferences = []metav1.OwnerReference{controller.GetBackupScheduleOwnerRef(bs)}
			}
			expired, truncate, err := classifyBackups(bs, backups).expired(bs, now)
			require.NoError(t, err)
			require.Len(t, expired, tc.deleted)
			require.Equal(t, tc.truncate, truncate)
		})
	}
}

type helper struct {
	t    *testing.T
	deps *controller.Dependencies
	stop chan struct{}
}

func newHelper(t *testing.T) *helper {
	deps := controller.NewSimpleClientDependencies()
	stop := make(chan struct{})
	deps.InformerFactory.Start(stop)
	deps.KubeInformerFactory.Start(stop)
	deps.InformerFactory.WaitForCacheSync(stop)
	deps.KubeInformerFactory.WaitForCacheSync(stop)

	return &helper{
		t:    t,
		deps: deps,
		stop: stop,
	}
}

func (h *helper) close() {
	close(h.stop)
}

// check for exists num Backup and return the exists backups "BackupList".
func (h *helper) checkBacklist(ns string, num int, checkLogBackupTruncate bool) (bks *v1alpha1.BackupList) {
	t := h.t
	deps := h.deps
	g := NewGomegaWithT(t)

	check := func(backups []*v1alpha1.Backup) error {
		snapshotBackups, logBackup := separateAllSnapshotBackupsAndLogBackup(backups)
		// check snapshot backup num
		if len(snapshotBackups) != num {
			var names []string
			for _, bk := range snapshotBackups {
				names = append(names, bk.Name)
			}
			return fmt.Errorf("there %d backup, but should be %d, cur backups: %v", len(snapshotBackups), num, names)
		}
		if !checkLogBackupTruncate {
			return nil
		}
		// check has log backup
		if logBackup == nil {
			return fmt.Errorf("there is no log backup, but should have")
		}
		// check truncateTSO, it should equal the earliest snapshot backup after gc
		if len(snapshotBackups) == 0 {
			return fmt.Errorf("there should have snapshot backup if need check log backup truncate tso")
		}
		if logBackup.Status.LogSuccessTruncateUntil != snapshotBackups[0].Spec.CommitTs {
			return fmt.Errorf("log backup truncate tso should be %s, but cur is %s", snapshotBackups[0].Spec.CommitTs, logBackup.Status.LogSuccessTruncateUntil)
		}
		return nil
	}

	t.Helper()
	g.Eventually(func() error {
		var err error
		bks, err = deps.Clientset.PingcapV1alpha1().Backups(ns).List(context.TODO(), metav1.ListOptions{})
		g.Expect(err).Should(BeNil())
		backups := convertToBackupPtrList(bks.Items)
		return check(backups)
	}, time.Second*30).Should(BeNil())

	g.Eventually(func() error {
		var err error
		backups, err := deps.BackupLister.Backups(ns).List(labels.Everything())
		g.Expect(err).Should(BeNil())
		return check(backups)
	}, time.Second*30).Should(BeNil())

	return
}

func convertToBackupPtrList(backups []v1alpha1.Backup) []*v1alpha1.Backup {
	backupPtrs := make([]*v1alpha1.Backup, 0)
	for i := 0; i < len(backups); i++ {
		backupPtrs = append(backupPtrs, &backups[i])
	}
	return backupPtrs
}

func (h *helper) updateBackup(bk *v1alpha1.Backup) {
	t := h.t
	deps := h.deps
	g := NewGomegaWithT(t)
	_, err := deps.Clientset.PingcapV1alpha1().Backups(bk.Namespace).Update(context.TODO(), bk, metav1.UpdateOptions{})
	g.Expect(err).Should(BeNil())

	g.Eventually(func() error {
		get, err := deps.BackupLister.Backups(bk.Namespace).Get(bk.Name)
		if err != nil {
			return err
		}

		diff := cmp.Diff(get, bk)
		if diff == "" {
			return nil
		}

		return fmt.Errorf("not synced yet: %s", diff)
	}, time.Second*10).Should(BeNil())
}

func (h *helper) createBackup(bk *v1alpha1.Backup) {
	t := h.t
	deps := h.deps
	g := NewGomegaWithT(t)
	_, err := deps.Clientset.PingcapV1alpha1().Backups(bk.Namespace).Create(context.TODO(), bk, metav1.CreateOptions{})
	g.Expect(err).Should(BeNil())
	g.Eventually(func() error {
		_, err := deps.BackupLister.Backups(bk.Namespace).Get(bk.Name)
		return err
	}, time.Second*10).Should(BeNil())
}

func (h *helper) deleteBackup(bk *v1alpha1.Backup) {
	t := h.t
	deps := h.deps
	g := NewGomegaWithT(t)
	err := deps.Clientset.PingcapV1alpha1().Backups(bk.Namespace).Delete(context.TODO(), bk.Name, metav1.DeleteOptions{})
	g.Expect(err).Should(BeNil())
	g.Eventually(func() error {
		_, err := deps.BackupLister.Backups(bk.Namespace).Get(bk.Name)
		return err
	}, time.Second*10).ShouldNot(BeNil())
}

func (h *helper) createBackupSchedule(bk *v1alpha1.BackupSchedule) {
	t := h.t
	deps := h.deps
	g := NewGomegaWithT(t)
	_, err := deps.Clientset.PingcapV1alpha1().BackupSchedules(bk.Namespace).Create(context.TODO(), bk, metav1.CreateOptions{})
	g.Expect(err).Should(BeNil())
	g.Eventually(func() error {
		_, err := deps.BackupScheduleLister.BackupSchedules(bk.Namespace).Get(bk.Name)
		return err
	}, time.Second*10).Should(BeNil())
}

func (h *helper) deleteBackupSchedule(bk *v1alpha1.BackupSchedule) {
	t := h.t
	deps := h.deps
	g := NewGomegaWithT(t)
	err := deps.Clientset.PingcapV1alpha1().BackupSchedules(bk.Namespace).Delete(context.TODO(), bk.Name, metav1.DeleteOptions{})
	g.Expect(err).Should(BeNil())
	g.Eventually(func() error {
		_, err := deps.BackupScheduleLister.BackupSchedules(bk.Namespace).Get(bk.Name)
		return err
	}, time.Second*10).ShouldNot(BeNil())
}

func fakeBackup(ts *int64) *v1alpha1.Backup {
	backup := &v1alpha1.Backup{}
	backup.Spec.BR = &v1alpha1.BRConfig{Cluster: "db"}
	if ts == nil {
		return backup
	}
	backup.Status.CommitTs = getTSOStr(*ts)
	v1alpha1.UpdateBackupCondition(&backup.Status, &v1alpha1.BackupCondition{Type: v1alpha1.BackupComplete, Status: v1.ConditionTrue})
	return backup
}

func fakeLogBackup(startTS, checkPointTS *int64) *v1alpha1.Backup {
	logBackup := &v1alpha1.Backup{}
	logBackup.Spec.BR = &v1alpha1.BRConfig{Cluster: "db"}
	if startTS == nil {
		return logBackup
	}
	logBackup.Status.CommitTs = getTSOStr(*startTS)
	if checkPointTS == nil {
		return logBackup
	}
	logBackup.Status.LogCheckpointTs = getTSOStr(*checkPointTS)
	return logBackup
}

func getTSOStr(ts int64) string {
	tso := getTSO(ts)
	return strconv.FormatUint(tso, 10)
}

func getTSO(ts int64) uint64 {
	return uint64((ts << 18) * 1000)
}

func TestScheduleFailureBeforePrepare(t *testing.T) {
	h := newHelper(t)
	defer h.close()
	manager := NewBackupScheduleManager(h.deps).(*backupScheduleManager)
	now := time.Date(2026, 12, 17, 1, 0, 0, 0, time.UTC)
	manager.now = func() time.Time { return now }
	for _, name := range []string{"active", "unknown", "foreign-job", "foreign-backup", "failed"} {
		t.Run(name, func(t *testing.T) {
			bs := &v1alpha1.BackupSchedule{
				ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: name, UID: "schedule"},
				Spec: v1alpha1.BackupScheduleSpec{
					Schedule: "0 * * * *",
					BackupTemplate: v1alpha1.BackupSpec{
						Mode: v1alpha1.BackupModeSnapshot, BR: &v1alpha1.BRConfig{Cluster: "db"},
						From: &v1alpha1.TiDBAccessConfig{Host: "db-tidb"},
					},
				},
			}
			last := metav1.NewTime(now.Add(-time.Hour))
			b := buildBackup(bs, last.Time)
			b.UID = "snapshot"
			bs.Status.LastBackup, bs.Status.LastBackupTime = b.Name, &last
			if name == "foreign-backup" {
				b.OwnerReferences[0].UID = "other-schedule"
			}
			v1alpha1.UpdateBackupCondition(&b.Status, &v1alpha1.BackupCondition{Type: v1alpha1.BackupRestart, Status: v1.ConditionTrue})
			v1alpha1.UpdateBackupCondition(&b.Status, &v1alpha1.BackupCondition{
				Type: v1alpha1.BackupFailed, Status: v1.ConditionTrue, Reason: "ConnectTidbFailed",
			})
			h.createBackup(b)
			job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{
				Name: b.GetBackupJobName(), Namespace: b.Namespace, OwnerReferences: []metav1.OwnerReference{controller.GetBackupOwnerRef(b)},
			}}
			job.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobFailed, Status: v1.ConditionTrue}}
			switch name {
			case "active":
				job.Status = batchv1.JobStatus{Active: 1, Failed: 1}
			case "unknown":
				job.Status.Conditions[0].Status = v1.ConditionUnknown
			case "foreign-job":
				job.OwnerReferences[0].UID = "other-backup"
			}
			jobs := h.deps.KubeClientset.BatchV1().Jobs(b.Namespace)
			_, err := jobs.Create(context.TODO(), job, metav1.CreateOptions{})
			require.NoError(t, err)
			require.Eventually(t, func() bool {
				_, err := h.deps.JobLister.Jobs(b.Namespace).Get(job.Name)
				return err == nil
			}, 10*time.Second, 10*time.Millisecond)

			single := manager.canPerformNextBackup(bs)
			bs.Labels = label.NewBackupScheduleGroup(name)
			h.createBackupSchedule(bs)
			peer := bs.DeepCopy()
			peer.Name += "-peer"
			peer.UID = "peer"
			peer.Status.LastBackup = ""
			group := manager.canPerformNextBackup(peer)
			if name != "failed" {
				require.True(t, controller.IsRequeueError(single))
				require.True(t, controller.IsRequeueError(group))
				return
			}
			require.NoError(t, single)
			require.NoError(t, group)
			// Simulate a failed successor creation after cleanup. Retrying must still work.
			require.NoError(t, manager.deleteLastBackupJob(bs))
			_, err = jobs.Get(context.TODO(), job.Name, metav1.GetOptions{})
			require.NoError(t, err)
			require.NoError(t, manager.Sync(bs))
			require.NotEqual(t, b.Name, bs.Status.LastBackup)
		})
	}
}

func TestLogCommandScheduledTruncateKeepsCacheReadOnly(t *testing.T) {
	h := newHelper(t)
	defer h.close()
	bs := &v1alpha1.BackupSchedule{ObjectMeta: metav1.ObjectMeta{Name: "schedule", Namespace: "ns", UID: "plan"}}
	bs.Spec.MaxReservedTime = pointer.StringPtr("24h")
	labels := label.NewBackupSchedule().Instance(bs.Name).BackupSchedule(bs.Name).Labels()
	now := time.Now()
	for _, days := range []int{4, 3, 2, 1} {
		created := now.AddDate(0, 0, -days)
		ts := created.Unix()
		b := fakeBackup(&ts)
		b.ObjectMeta = metav1.ObjectMeta{OwnerReferences: []metav1.OwnerReference{controller.GetBackupScheduleOwnerRef(bs)}, Namespace: bs.Namespace, Name: fmt.Sprintf("snap-%d", days), Labels: labels, CreationTimestamp: metav1.NewTime(created)}
		h.createBackup(b)
	}
	start, checkpoint := now.AddDate(0, 0, -3).Unix(), now.Add(-10*time.Minute).Unix()
	stream := fakeLogBackup(&start, &checkpoint)
	stream.ObjectMeta = metav1.ObjectMeta{OwnerReferences: []metav1.OwnerReference{controller.GetBackupScheduleOwnerRef(bs)}, Namespace: bs.Namespace, Name: "stream", Labels: labels}
	bs.Status.LogBackup = &stream.Name
	stream.Spec.Mode = v1alpha1.BackupModeLog
	stream.Status.Phase = v1alpha1.BackupRunning
	h.createBackup(stream)
	cached, err := h.deps.BackupLister.Backups(bs.Namespace).Get(stream.Name)
	require.NoError(t, err)
	NewBackupScheduleManager(h.deps).(*backupScheduleManager).backupGC(bs)
	updated, err := h.deps.Clientset.PingcapV1alpha1().Backups(bs.Namespace).Get(context.Background(), stream.Name, metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, getTSOStr(now.AddDate(0, 0, -2).Unix()), updated.Spec.LogTruncateUntil)
	require.Empty(t, cached.Spec.LogTruncateUntil)
}

// Exercise the real GC entry point. Assert deletion by name: the right count
// alone cannot distinguish a recovery point from a failed attempt.
func TestScheduleRetention(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	tsAgo := func(hours int) string { return getTSOStr(now.Add(-time.Duration(hours) * time.Hour).Unix()) }
	const (
		complete = v1alpha1.BackupComplete
		failed   = v1alpha1.BackupFailed
	)
	for _, tc := range []struct {
		name          string
		count         int32
		stream        bool
		phase         v1alpha1.BackupConditionType
		ts            string
		change        func(*v1alpha1.Backup)
		deleteOld     bool
		truncate      string
		missingStream bool
		deleteAttempt bool
		compact       *metav1.Time
	}{
		{name: "no replacement", phase: failed, deleteAttempt: true},
		{name: "invalid", phase: v1alpha1.BackupInvalid, deleteAttempt: true},
		{name: "failed with timestamp", phase: failed, deleteAttempt: true, ts: tsAgo(25)},
		{name: "missing timestamp", phase: complete},
		{name: "zero timestamp", phase: complete, ts: "0"},
		{name: "invalid timestamp", phase: complete, ts: "bad"},
		{name: "inside window", phase: complete, ts: getTSOStr(now.Add(-time.Hour).Unix())},
		{name: "at boundary", phase: complete, ts: tsAgo(24), deleteOld: true, truncate: tsAgo(24)},
		{name: "earlier data in newer object", phase: complete, ts: tsAgo(28), deleteAttempt: true, truncate: tsAgo(26)},
		{name: "deleting", phase: complete, ts: tsAgo(25), change: func(b *v1alpha1.Backup) {
			b.DeletionTimestamp = &metav1.Time{Time: now}
			b.Finalizers = []string{label.BackupProtectionFinalizer}
		}},
		{name: "other schedule", phase: complete, ts: tsAgo(25), change: func(b *v1alpha1.Backup) { b.OwnerReferences[0].UID = "other" }},
		{name: "narrower scope", phase: complete, ts: tsAgo(25), change: func(b *v1alpha1.Backup) {
			b.Spec.Type = v1alpha1.BackupTypeDB
			b.Spec.BR.DB = "single"
		}},
		{name: "different filter", phase: complete, ts: tsAgo(25), change: func(b *v1alpha1.Backup) { b.Spec.TableFilter = []string{"single.*"} }},
		{name: "missing stream", phase: failed, missingStream: true, deleteAttempt: true},
		{name: "compact limit", phase: complete, ts: tsAgo(24), deleteOld: true, truncate: tsAgo(25), compact: &metav1.Time{Time: now.Add(-25 * time.Hour)}},
		{name: "count pending", count: 1},
		{name: "count failed", count: 1, phase: failed},
		{name: "count invalid", count: 1, phase: v1alpha1.BackupInvalid},
		{name: "count log and pending", count: 2, stream: true},
		{name: "count unknown time", count: 1, phase: complete},
		{name: "count other cluster", count: 1, phase: complete, ts: getTSOStr(now.Unix()), change: func(b *v1alpha1.Backup) { b.Spec.BR.Cluster = "other" }},
		{name: "count replacement", count: 1, stream: true, phase: complete, ts: getTSOStr(now.Unix()), deleteOld: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHelper(t)
			defer h.close()
			bs := &v1alpha1.BackupSchedule{ObjectMeta: metav1.ObjectMeta{Name: "plan", Namespace: "ns", UID: "schedule"}}
			bs.Spec.BackupTemplate = v1alpha1.BackupSpec{BR: &v1alpha1.BRConfig{Cluster: "db"}, Mode: v1alpha1.BackupModeSnapshot, Type: v1alpha1.BackupTypeFull}
			bs.Spec.MaxBackups = pointer.Int32Ptr(1)
			if tc.count > 0 {
				bs.Spec.MaxBackups = &tc.count
			} else {
				bs.Spec.MaxReservedTime = pointer.StringPtr("24h")
			}
			if tc.compact != nil {
				bs.Spec.CompactBackupTemplate = &v1alpha1.CompactSpec{Concurrency: 4}
				bs.Status.LastCompactProgress = tc.compact
			}
			var stream *v1alpha1.Backup
			if tc.stream || tc.count == 0 {
				bs.Spec.LogBackupTemplate = bs.Spec.BackupTemplate.DeepCopy()
				bs.Spec.LogBackupTemplate.Mode = v1alpha1.BackupModeLog
				stream = buildLogBackup(bs, now.Add(-48*time.Hour))
				stream.CreationTimestamp = metav1.NewTime(now.Add(-48 * time.Hour))
				stream.Status.CommitTs = getTSOStr(stream.CreationTimestamp.Unix())
				stream.Status.LogCheckpointTs = getTSOStr(now.Unix())
				stream.Status.Phase = v1alpha1.BackupRunning
				bs.Status.LogBackup = &stream.Name
				if !tc.missingStream {
					h.createBackup(stream)
				}
			}
			create := func(name string, age time.Duration, phase v1alpha1.BackupConditionType, ts string, change func(*v1alpha1.Backup)) {
				b := buildBackup(bs, now.Add(-age))
				b.Name = name
				b.CreationTimestamp = metav1.NewTime(now.Add(-age))
				b.Status.CommitTs = ts
				if phase != "" {
					v1alpha1.UpdateBackupCondition(&b.Status, &v1alpha1.BackupCondition{Type: phase, Status: v1.ConditionTrue})
				}
				if change != nil {
					change(b)
				}
				h.createBackup(b)
			}
			create("old", 26*time.Hour, complete, getTSOStr(now.Add(-26*time.Hour).Unix()), nil)
			create("attempt", 25*time.Hour, tc.phase, tc.ts, tc.change)
			bs.Status.LastBackup = "attempt"
			m := NewBackupScheduleManager(h.deps).(*backupScheduleManager)
			m.now = func() time.Time { return now }
			m.backupGC(bs)
			get := func(name string) (*v1alpha1.Backup, error) {
				return h.deps.Clientset.PingcapV1alpha1().Backups(bs.Namespace).Get(context.Background(), name, metav1.GetOptions{})
			}
			for name, deleted := range map[string]bool{"old": tc.deleteOld, "attempt": tc.deleteAttempt} {
				_, err := get(name)
				if deleted {
					require.True(t, errors.IsNotFound(err), "%s should be deleted", name)
				} else {
					require.NoError(t, err, "%s should survive", name)
				}
			}
			if stream != nil && !tc.missingStream {
				after, err := get(stream.Name)
				require.NoError(t, err)
				require.Equal(t, tc.truncate, after.Spec.LogTruncateUntil)
			}
		})
	}
}

func TestScheduleRetentionAfterFailures(t *testing.T) {
	for _, byTime := range []bool{false, true} {
		t.Run(fmt.Sprintf("byTime=%v", byTime), func(t *testing.T) {
			h := newHelper(t)
			defer h.close()
			now := time.Now().UTC().Truncate(time.Second)
			bs := &v1alpha1.BackupSchedule{ObjectMeta: metav1.ObjectMeta{Name: "plan", Namespace: "ns", UID: "schedule"}}
			bs.Spec.BackupTemplate = v1alpha1.BackupSpec{BR: &v1alpha1.BRConfig{Cluster: "db"}, Mode: v1alpha1.BackupModeSnapshot}
			bs.Spec.MaxBackups = pointer.Int32Ptr(2)
			if byTime {
				bs.Spec.MaxReservedTime = pointer.StringPtr("24h")
			}
			for _, item := range []struct {
				name  string
				age   time.Duration
				phase v1alpha1.BackupConditionType
			}{
				{"good", 3 * time.Hour, v1alpha1.BackupComplete},
				{"expired", 48 * time.Hour, v1alpha1.BackupInvalid},
				{"recent", time.Hour, v1alpha1.BackupFailed},
				{"pending", 0, ""},
			} {
				when := now.Add(-item.age)
				b := buildBackup(bs, when)
				b.CreationTimestamp = metav1.NewTime(when)
				b.Name = item.name
				if item.phase == v1alpha1.BackupComplete {
					b.Status.CommitTs = getTSOStr(when.Unix())
				}
				if item.phase != "" {
					v1alpha1.UpdateBackupCondition(&b.Status, &v1alpha1.BackupCondition{Type: item.phase, Status: v1.ConditionTrue})
				}
				h.createBackup(b)
			}
			bs.Status.LastBackup = "pending"
			NewBackupScheduleManager(h.deps).(*backupScheduleManager).backupGC(bs)
			got, err := h.deps.Clientset.PingcapV1alpha1().Backups(bs.Namespace).List(context.Background(), metav1.ListOptions{})
			require.NoError(t, err)
			var names []string
			for _, b := range got.Items {
				names = append(names, b.Name)
			}
			require.ElementsMatch(t, []string{"good", "recent", "pending"}, names)
		})
	}
}

func TestScheduleRecoveryWindows(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	bs := &v1alpha1.BackupSchedule{ObjectMeta: metav1.ObjectMeta{Name: "plan", Namespace: "ns", UID: "plan"}}
	bs.Spec.BackupTemplate.BR = &v1alpha1.BRConfig{Cluster: "db"}
	var backups []*v1alpha1.Backup
	for _, hours := range []int{100, 72, 42, 24, 0} {
		at := now.Add(-time.Duration(hours) * time.Hour)
		b := buildBackup(bs, at)
		b.Status.CommitTs = getTSOStr(at.Unix())
		v1alpha1.UpdateBackupCondition(&b.Status, &v1alpha1.BackupCondition{Type: v1alpha1.BackupComplete, Status: v1.ConditionTrue})
		backups = append(backups, b)
		bs.Spec.BackupTemplate.Type = v1alpha1.BackupTypeFull
		bs.Spec.BackupTemplate.Mode = v1alpha1.BackupModeSnapshot
		bs.Spec.BackupTemplate.BR.ClusterNamespace = bs.Namespace
	}
	expect := func(t *testing.T, want []*v1alpha1.Backup, cut string) {
		t.Helper()
		expired, truncate, err := classifyBackups(bs, backups).expired(bs, now)
		require.NoError(t, err)
		require.ElementsMatch(t, want, expired)
		require.Equal(t, cut, strconv.FormatUint(truncate, 10))
	}
	bs.Spec.MaxBackups = pointer.Int32Ptr(1)
	t.Run("equivalent defaults", func(t *testing.T) { expect(t, backups[:4], "0") })
	backups[0].Spec = *backups[1].Spec.DeepCopy()
	backups[0].Spec.BR.Cluster = "other"
	t.Run("changed source", func(t *testing.T) { expect(t, backups[1:4], "0") })
	backups[0].Spec.BR.Cluster = "db"
	bs.Spec.MaxReservedTime = pointer.StringPtr("24h")
	bs.Spec.LogBackupTemplate = bs.Spec.BackupTemplate.DeepCopy()
	bs.Spec.LogBackupTemplate.Mode = v1alpha1.BackupModeLog
	stream := buildLogBackup(bs, now)
	stream.Status.CommitTs = getTSOStr(now.Add(-120 * time.Hour).Unix())
	bs.Status.LogBackup = &stream.Name
	backups = append(backups, stream)
	stream.Status.LogCheckpointTs = getTSOStr(now.Add(-48 * time.Hour).Unix())
	for _, phase := range []v1alpha1.BackupConditionType{v1alpha1.BackupPaused, v1alpha1.BackupStopped} {
		stream.Status.Phase = phase
		t.Run(string(phase), func(t *testing.T) { expect(t, []*v1alpha1.Backup{backups[0], backups[2]}, backups[1].Status.CommitTs) })
	}
	stream.Status.Phase = v1alpha1.BackupRunning
	stream.Status.LogCheckpointTs = getTSOStr(now.Unix())
	t.Run("caught up", func(t *testing.T) { expect(t, backups[:3], backups[3].Status.CommitTs) })
	stream.Spec.BR.ClusterNamespace = "other"
	expired, truncate, err := classifyBackups(bs, backups).expired(bs, now)
	require.ErrorContains(t, err, "different source clusters")
	require.Empty(t, expired)
	require.Zero(t, truncate)
}

func TestScheduleGCWithStaleList(t *testing.T) {
	h := newHelper(t)
	defer h.close()
	bs := &v1alpha1.BackupSchedule{ObjectMeta: metav1.ObjectMeta{Name: "plan", Namespace: "ns", UID: "plan"}}
	bs.Spec.MaxReservedTime = pointer.StringPtr("1h")
	bs.Spec.Schedule = "* * * * *"
	bs.Spec.BackupTemplate.BR = &v1alpha1.BRConfig{Cluster: "db"}
	now := time.Now()
	old := now.Add(-2 * time.Hour)
	b := buildBackup(bs, old)
	b.CreationTimestamp = metav1.NewTime(old)
	b.Status.CommitTs = getTSOStr(old.Unix())
	v1alpha1.UpdateBackupCondition(&b.Status, &v1alpha1.BackupCondition{Type: v1alpha1.BackupComplete, Status: v1.ConditionTrue})
	h.createBackup(b)
	bs.Status.LastBackup = b.Name
	bs.Status.LastBackupTime = &b.CreationTimestamp

	// Hold the informer at the previous generation while Sync creates the next one.
	live := h.deps.BackupLister
	index := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{cache.NamespaceIndex: cache.MetaNamespaceIndexFunc})
	require.NoError(t, index.Add(b))
	h.deps.BackupLister = listers.NewBackupLister(index)
	m := NewBackupScheduleManager(h.deps).(*backupScheduleManager)
	m.now = func() time.Time { return now }
	require.NoError(t, m.Sync(bs))
	h.deps.BackupLister = live
	successor := h.checkBacklist(bs.Namespace, 1, false).Items[0]
	require.NotEqual(t, b.Name, successor.Name)
	require.Equal(t, successor.Name, bs.Status.LastBackup)
	require.Equal(t, now, bs.Status.LastBackupTime.Time)
	now = now.Add(2 * time.Minute)
	require.True(t, controller.IsRequeueError(m.Sync(bs)))
	h.checkBacklist(bs.Namespace, 1, false)
}
