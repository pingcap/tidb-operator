// Copyright 2020 PingCAP, Inc.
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

package backup

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	. "github.com/onsi/gomega"
	"github.com/pingcap/tidb-operator/pkg/apis/label"
	"github.com/pingcap/tidb-operator/pkg/apis/pingcap/v1alpha1"
	backupapi "github.com/pingcap/tidb-operator/pkg/backup"
	"github.com/pingcap/tidb-operator/pkg/backup/backupschedule"
	"github.com/pingcap/tidb-operator/pkg/backup/constants"
	"github.com/pingcap/tidb-operator/pkg/backup/testutils"
	listers "github.com/pingcap/tidb-operator/pkg/client/listers/pingcap/v1alpha1"
	"github.com/pingcap/tidb-operator/pkg/controller"
	tidbclustercontroller "github.com/pingcap/tidb-operator/pkg/controller/tidbcluster"
	"github.com/pingcap/tidb-operator/pkg/pdapi"
	"github.com/pingcap/tidb-operator/pkg/util/tidbcluster"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	batchlisters "k8s.io/client-go/listers/batch/v1"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/pointer"
)

type helper struct {
	testutils.Helper
}

func newHelper(t *testing.T) *helper {
	h := testutils.NewHelper(t)
	return &helper{*h}
}

func (h *helper) createJob(job *batchv1.Job) {
	g := NewGomegaWithT(h.T)
	deps := h.Deps
	_, err := deps.KubeClientset.BatchV1().Jobs(job.GetNamespace()).Create(context.TODO(), job, metav1.CreateOptions{})
	g.Expect(err).Should(BeNil())

	g.Eventually(func() error {
		_, err := deps.JobLister.Jobs(job.GetNamespace()).Get(job.GetName())
		return err
	}, time.Second*10).Should(BeNil())
}

func (h *helper) deleteJob(job *batchv1.Job) {
	g := NewGomegaWithT(h.T)
	deps := h.Deps
	err := deps.KubeClientset.BatchV1().Jobs(job.GetNamespace()).Delete(context.TODO(), job.GetName(), metav1.DeleteOptions{})
	g.Expect(err).Should(BeNil())

	g.Eventually(func() error {
		_, err := deps.JobLister.Jobs(job.GetNamespace()).Get(job.GetName())
		if errors.IsNotFound(err) {
			return nil
		} else {
			return fmt.Errorf("err: %v", err)
		}
	}, time.Second*10).Should(BeNil())
}

func (h *helper) getJob(namespace, name string) *batchv1.Job {
	g := NewGomegaWithT(h.T)
	deps := h.Deps
	var job *batchv1.Job
	var err error

	g.Eventually(func() error {
		job, err = deps.JobLister.Jobs(namespace).Get(name)
		return err
	}, time.Second*5).Should(BeNil())
	return job
}

func (h *helper) updateJob(job *batchv1.Job, compare func(old, new *batchv1.Job) bool) {
	g := NewGomegaWithT(h.T)
	deps := h.Deps
	_, err := deps.KubeClientset.BatchV1().Jobs(job.GetNamespace()).Update(context.TODO(), job, metav1.UpdateOptions{})
	g.Expect(err).Should(BeNil())

	g.Eventually(func() error {
		newJob, err := deps.JobLister.Jobs(job.GetNamespace()).Get(job.GetName())
		if err != nil {
			return err
		}
		if compare(job, newJob) {
			return nil
		} else {
			return fmt.Errorf("compare failed")
		}
	}, time.Second*10).Should(BeNil())
}

// TODO: refactor to reduce duplicated code with restore tests
func (h *helper) hasCondition(ns string, name string, tp v1alpha1.BackupConditionType, reasonSub string) {
	h.T.Helper()
	g := NewGomegaWithT(h.T)
	get, err := h.Deps.Clientset.PingcapV1alpha1().Backups(ns).Get(context.TODO(), name, metav1.GetOptions{})
	g.Expect(err).Should(BeNil())
	for _, c := range get.Status.Conditions {
		if c.Type == tp {
			if reasonSub == "" || strings.Contains(c.Reason, reasonSub) {
				return
			}
			h.T.Fatalf("%s do not match reason %s", reasonSub, c.Reason)
		}
	}
	h.T.Fatalf("%s/%s do not has condition type: %s, cur conds: %v", ns, name, tp, get.Status.Conditions)
}

func (h *helper) hasTrueCondition(ns string, name string, tp v1alpha1.BackupConditionType, reasonSub string) {
	h.T.Helper()
	g := NewGomegaWithT(h.T)
	get, err := h.Deps.Clientset.PingcapV1alpha1().Backups(ns).Get(context.TODO(), name, metav1.GetOptions{})
	g.Expect(err).Should(BeNil())
	for _, c := range get.Status.Conditions {
		if c.Type == tp {
			if c.Status != corev1.ConditionTrue {
				h.T.Fatalf("%s/%s condition %s status is %s, want %s", ns, name, tp, c.Status, corev1.ConditionTrue)
			}
			if reasonSub == "" || strings.Contains(c.Reason, reasonSub) {
				return
			}
			h.T.Fatalf("%s do not match reason %s", reasonSub, c.Reason)
		}
	}
	h.T.Fatalf("%s/%s do not has condition type: %s, cur conds: %v", ns, name, tp, get.Status.Conditions)
}

func invalidBackup() *v1alpha1.Backup {
	b := &v1alpha1.Backup{}
	b.Namespace = "ns"
	b.Name = "invalid_name"
	return b
}

func validDumplingBackup() *v1alpha1.Backup {
	b := &v1alpha1.Backup{
		Spec: v1alpha1.BackupSpec{
			From: &v1alpha1.TiDBAccessConfig{
				Host:                "localhost",
				SecretName:          "secretName",
				TLSClientSecretName: pointer.StringPtr("secretName"),
			},
			StorageSize: "1G",
			StorageProvider: v1alpha1.StorageProvider{
				S3: &v1alpha1.S3StorageProvider{
					Bucket: "s3",
					Prefix: "prefix-",
				},
			},
			Env: []corev1.EnvVar{
				{
					Name:  "env_name",
					Value: "env_value",
				},
				// existing env name will be overwritten for backup
				{
					Name:  "S3_PROVIDER",
					Value: "fake_provider",
				},
			},
		},
	}

	b.Namespace = "ns"
	b.Name = "dump_name"

	return b
}

func genValidBRBackups() []*v1alpha1.Backup {
	var bs []*v1alpha1.Backup

	for i, sp := range testutils.GenValidStorageProviders() {
		b := &v1alpha1.Backup{
			Spec: v1alpha1.BackupSpec{
				From: &v1alpha1.TiDBAccessConfig{
					Host:       "localhost",
					SecretName: fmt.Sprintf("backup_secret_%d", i),
				},
				StorageSize:     "1G",
				StorageProvider: sp,
				Type:            v1alpha1.BackupTypeDB,
				BR: &v1alpha1.BRConfig{
					ClusterNamespace: "ns",
					Cluster:          fmt.Sprintf("tidb_%d", i),
					DB:               "dbName",
				},
				Env: []corev1.EnvVar{
					{
						Name:  fmt.Sprintf("env_name_%d", i),
						Value: fmt.Sprintf("env_value_%d", i),
					},
					// existing env name will be overwritten for backup
					{
						Name:  "BR_LOG_TO_TERM",
						Value: "value",
					},
					// existing env name will be overwritten for cleaner
					{
						Name:  "S3_PROVIDER",
						Value: "value",
					},
				},
			},
		}
		b.Namespace = "ns"
		b.Name = fmt.Sprintf("backup_name_%d", i)
		bs = append(bs, b)
	}

	return bs
}

func TestBackupManagerDumpling(t *testing.T) {
	g := NewGomegaWithT(t)

	helper := newHelper(t)
	defer helper.Close()
	deps := helper.Deps
	var err error

	bm := NewBackupManager(deps).(*backupManager)

	// create backup
	backup := validDumplingBackup()
	_, err = deps.Clientset.PingcapV1alpha1().Backups(backup.Namespace).Create(context.TODO(), backup, metav1.CreateOptions{})
	g.Expect(err).Should(BeNil())

	// create relate secret
	helper.CreateSecret(backup)

	err = bm.syncBackupJob(backup)
	g.Expect(err).Should(BeNil())
	helper.hasCondition(backup.Namespace, backup.Name, v1alpha1.BackupScheduled, "")
	job, err := deps.KubeClientset.BatchV1().Jobs(backup.Namespace).Get(context.TODO(), backup.GetBackupJobName(), metav1.GetOptions{})
	g.Expect(err).Should(BeNil())

	// check pod env are set correctly
	env1 := corev1.EnvVar{
		Name:  "env_name",
		Value: "env_value",
	}
	env2Yes := corev1.EnvVar{
		Name:  "S3_PROVIDER",
		Value: "fake_provider",
	}
	env2No := corev1.EnvVar{
		Name:  "S3_PROVIDER",
		Value: "",
	}
	g.Expect(job.Spec.Template.Spec.Containers[0].Env).To(ContainElement(env1))
	g.Expect(job.Spec.Template.Spec.Containers[0].Env).To(ContainElement(env2Yes))
	g.Expect(job.Spec.Template.Spec.Containers[0].Env).NotTo(ContainElement(env2No))
}

func TestBackupManagerBR(t *testing.T) {
	g := NewGomegaWithT(t)
	helper := newHelper(t)
	defer helper.Close()
	deps := helper.Deps
	var err error

	bm := NewBackupManager(deps).(*backupManager)

	// test invalid Backup spec
	backup := invalidBackup()
	_, err = deps.Clientset.PingcapV1alpha1().Backups(backup.Namespace).Create(context.TODO(), backup, metav1.CreateOptions{})
	g.Expect(err).Should(BeNil())
	err = bm.syncBackupJob(backup)
	g.Expect(err).ShouldNot(BeNil())
	helper.hasCondition(backup.Namespace, backup.Name, v1alpha1.BackupInvalid, "")

	// test valid backups
	for i, backup := range genValidBRBackups() {
		_, err := deps.Clientset.PingcapV1alpha1().Backups(backup.Namespace).Create(context.TODO(), backup, metav1.CreateOptions{})
		g.Expect(err).Should(BeNil())

		// create relate secret
		helper.CreateSecret(backup)

		// failed to get relate tc
		err = bm.syncBackupJob(backup)
		g.Expect(err).ShouldNot(BeNil())
		helper.hasCondition(backup.Namespace, backup.Name, v1alpha1.BackupRetryTheFailed, "failed to fetch tidbcluster")

		// create relate tc and try again should success and job created.
		helper.CreateTC(backup.Spec.BR.ClusterNamespace, backup.Spec.BR.Cluster, false, false)
		err = bm.syncBackupJob(backup)
		g.Expect(err).Should(BeNil())
		helper.hasCondition(backup.Namespace, backup.Name, v1alpha1.BackupScheduled, "")
		job, err := deps.KubeClientset.BatchV1().Jobs(backup.Namespace).Get(context.TODO(), backup.GetBackupJobName(), metav1.GetOptions{})
		g.Expect(err).Should(BeNil())

		// check pod env are set correctly
		env1 := corev1.EnvVar{
			Name:  fmt.Sprintf("env_name_%d", i),
			Value: fmt.Sprintf("env_value_%d", i),
		}
		env2Yes := corev1.EnvVar{
			Name:  "BR_LOG_TO_TERM",
			Value: "value",
		}
		env2No := corev1.EnvVar{
			Name:  "BR_LOG_TO_TERM",
			Value: string(rune(1)),
		}
		g.Expect(job.Spec.Template.Spec.Containers[0].Env).To(ContainElement(env1))
		g.Expect(job.Spec.Template.Spec.Containers[0].Env).To(ContainElement(env2Yes))
		g.Expect(job.Spec.Template.Spec.Containers[0].Env).NotTo(ContainElement(env2No))
	}
}

func backupReadinessCluster(namespace string) *v1alpha1.TidbCluster {
	statefulSet := &appsv1.StatefulSetStatus{
		Replicas: 1, ReadyReplicas: 1, CurrentReplicas: 1, UpdatedReplicas: 1,
		CurrentRevision: "stable", UpdateRevision: "stable",
	}
	return &v1alpha1.TidbCluster{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "db", UID: types.UID(namespace + "-db")},
		Spec: v1alpha1.TidbClusterSpec{
			Version: "v8.5.0",
			PD:      &v1alpha1.PDSpec{Replicas: 1},
			TiKV:    &v1alpha1.TiKVSpec{Replicas: 1, BaseImage: "pingcap/tikv"},
			TiDB:    &v1alpha1.TiDBSpec{Replicas: 1},
		},
		Status: v1alpha1.TidbClusterStatus{
			PD: v1alpha1.PDStatus{
				StatefulSet: statefulSet.DeepCopy(),
				Members:     map[string]v1alpha1.PDMember{"db-pd-0": {Name: "db-pd-0", Health: true}},
			},
			TiKV: v1alpha1.TiKVStatus{
				StatefulSet: statefulSet.DeepCopy(),
				Stores:      map[string]v1alpha1.TiKVStore{"1": {ID: "1", PodName: "db-tikv-0", State: v1alpha1.TiKVStateUp}},
			},
			TiDB: v1alpha1.TiDBStatus{
				StatefulSet: statefulSet.DeepCopy(),
				Members:     map[string]v1alpha1.TiDBMember{"db-tidb-0": {Name: "db-tidb-0", Health: true}},
			},
		},
	}
}

func backupForReadinessTest(tc *v1alpha1.TidbCluster, mode v1alpha1.BackupMode) *v1alpha1.Backup {
	return &v1alpha1.Backup{
		ObjectMeta: metav1.ObjectMeta{Namespace: "backups", Name: "test-backup", UID: "test-backup-uid"},
		Spec: v1alpha1.BackupSpec{
			Mode:            mode,
			BR:              &v1alpha1.BRConfig{Cluster: tc.Name, ClusterNamespace: tc.Namespace},
			StorageProvider: testutils.GenValidStorageProviders()[0],
		},
	}
}

func (h *helper) createReadinessCluster(tc *v1alpha1.TidbCluster) {
	h.T.Helper()
	_, err := h.Deps.Clientset.PingcapV1alpha1().TidbClusters(tc.Namespace).Create(context.Background(), tc, metav1.CreateOptions{})
	require.NoError(h.T, err)
	require.Eventually(h.T, func() bool {
		_, err := h.Deps.TiDBClusterLister.TidbClusters(tc.Namespace).Get(tc.Name)
		return err == nil
	}, 5*time.Second, 10*time.Millisecond)
}

func (h *helper) createBackup(backup *v1alpha1.Backup) {
	h.T.Helper()
	_, err := h.Deps.Clientset.PingcapV1alpha1().Backups(backup.Namespace).Create(context.Background(), backup, metav1.CreateOptions{})
	require.NoError(h.T, err)
	require.Eventually(h.T, func() bool {
		_, err := h.Deps.BackupLister.Backups(backup.Namespace).Get(backup.Name)
		return err == nil
	}, 5*time.Second, 10*time.Millisecond)
}

func (h *helper) requireNoBackupJobs(backup *v1alpha1.Backup) {
	h.T.Helper()
	jobs, err := h.Deps.KubeClientset.BatchV1().Jobs(backup.Namespace).List(context.Background(), metav1.ListOptions{})
	require.NoError(h.T, err)
	require.Empty(h.T, jobs.Items)
}

func (h *helper) requireWaitingForCluster(bm backupapi.BackupManager, backup *v1alpha1.Backup, tc *v1alpha1.TidbCluster) {
	h.T.Helper()
	before := backup.Status.DeepCopy()
	err := bm.Sync(backup)
	require.True(h.T, controller.IsRequeueError(err), "got %v", err)
	require.Equal(h.T, fmt.Sprintf("backup %s/%s: waiting for TidbCluster %s/%s to be initialized",
		backup.Namespace, backup.Name, tc.Namespace, tc.Name), err.Error())
	h.requireNoBackupJobs(backup)
	stored, err := h.Deps.Clientset.PingcapV1alpha1().Backups(backup.Namespace).Get(context.Background(), backup.Name, metav1.GetOptions{})
	require.NoError(h.T, err)
	require.Equal(h.T, *before, stored.Status)
	select {
	case event := <-h.Deps.Recorder.(*record.FakeRecorder).Events:
		require.Equal(h.T, fmt.Sprintf("Normal BackupWaitingForCluster Waiting for TidbCluster %s/%s to be initialized", tc.Namespace, tc.Name), event)
	default:
		h.T.Fatal("missing BackupWaitingForCluster event")
	}
}

func TestBackupWaitsForNewClusterInitialization(t *testing.T) {
	tests := []struct {
		name        string
		mode        v1alpha1.BackupMode
		command     v1alpha1.LogSubCommandType
		readyReason string
		configure   func(*v1alpha1.TidbCluster)
	}{
		{"snapshot with TiProxy unavailable", v1alpha1.BackupModeSnapshot, "", tidbcluster.TiProxyUnhealthy, func(tc *v1alpha1.TidbCluster) {
			tc.Spec.TiProxy = &v1alpha1.TiProxySpec{Replicas: 1}
		}},
		{"default snapshot without PD", "", "", tidbcluster.PDUnhealthy, func(tc *v1alpha1.TidbCluster) {
			tc.Status.PD.Members = nil
			tc.Status.PD.StatefulSet.ReadyReplicas = 0
		}},
		{"unknown mode with TiKV down", "unknown-mode", "", tidbcluster.TiKVStoreNotUp, func(tc *v1alpha1.TidbCluster) {
			tc.Status.TiKV.Stores["1"] = v1alpha1.TiKVStore{ID: "1", PodName: "db-tikv-0", State: "Down"}
			tc.Status.TiKV.StatefulSet.ReadyReplicas = 0
		}},
		{"log start", v1alpha1.BackupModeLog, v1alpha1.LogStartCommand, tidbcluster.PDUnhealthy, func(tc *v1alpha1.TidbCluster) {
			tc.Status.PD.Members = nil
			tc.Status.PD.StatefulSet.ReadyReplicas = 0
		}},
		{"log resume", v1alpha1.BackupModeLog, v1alpha1.LogResumeCommand, tidbcluster.StatfulSetNotUpToDate, func(tc *v1alpha1.TidbCluster) {
			tc.Status.TiKV.StatefulSet.UpdateRevision = "rolling"
			tc.Status.TiKV.StatefulSet.UpdatedReplicas = 0
		}},
		{"paused new cluster", v1alpha1.BackupModeSnapshot, "", tidbcluster.PDUnhealthy, func(tc *v1alpha1.TidbCluster) {
			tc.Spec.Paused = true
			tc.Status = v1alpha1.TidbClusterStatus{}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHelper(t)
			t.Cleanup(h.Close)
			tc := backupReadinessCluster("clusters")
			tt.configure(tc)
			require.NoError(t, tidbclustercontroller.NewTidbClusterConditionUpdater().Update(tc))
			ready := tidbcluster.GetTidbClusterReadyCondition(tc.Status)
			require.NotNil(t, ready)
			require.Equal(t, corev1.ConditionFalse, ready.Status)
			require.Equal(t, tt.readyReason, ready.Reason)
			require.Nil(t, tidbcluster.GetTidbClusterInitializedCondition(tc.Status))
			h.createReadinessCluster(tc)

			backup := backupForReadinessTest(tc, tt.mode)
			if tt.mode == v1alpha1.BackupModeLog {
				backup.Spec.LogSubcommand = v1alpha1.LogStartCommand
				if tt.command == v1alpha1.LogResumeCommand {
					backup.Status.CommitTs = "100"
					backup.Status.Phase = v1alpha1.BackupPaused
				}
				require.Equal(t, tt.command, v1alpha1.ParseLogBackupSubcommand(backup))
			}
			h.createBackup(backup)
			bm := NewBackupManager(h.Deps)
			h.requireWaitingForCluster(bm, backup, tc)
		})
	}
}

func TestBackupValidationErrorsBeforeInitializationGate(t *testing.T) {
	for _, scenario := range []string{"invalid spec", "unknown log command", "cluster missing"} {
		t.Run(scenario, func(t *testing.T) {
			h := newHelper(t)
			t.Cleanup(h.Close)
			tc := backupReadinessCluster("clusters")
			tc.Status.TiKV.Stores = nil
			tc.Status.TiKV.StatefulSet.ReadyReplicas = 0
			require.NoError(t, tidbclustercontroller.NewTidbClusterConditionUpdater().Update(tc))
			require.Equal(t, corev1.ConditionFalse, tidbcluster.GetTidbClusterReadyCondition(tc.Status).Status)
			require.Nil(t, tidbcluster.GetTidbClusterInitializedCondition(tc.Status))
			h.createReadinessCluster(tc)
			backup := backupForReadinessTest(tc, v1alpha1.BackupModeSnapshot)
			switch scenario {
			case "invalid spec":
				backup.Spec.Type = "invalid"
			case "unknown log command":
				backup.Spec.Mode = v1alpha1.BackupModeLog
				backup.Spec.LogSubcommand = "invalid"
			case "cluster missing":
				backup.Spec.BR.Cluster = "missing"
			}
			h.createBackup(backup)
			err := NewBackupManager(h.Deps).Sync(backup)
			require.Error(t, err)
			require.False(t, controller.IsRequeueError(err))
			switch scenario {
			case "invalid spec":
				require.True(t, controller.IsIgnoreError(err), "got %v", err)
				h.hasTrueCondition(backup.Namespace, backup.Name, v1alpha1.BackupInvalid, "InvalidSpec")
			case "unknown log command":
				stored, err := h.Deps.Clientset.PingcapV1alpha1().Backups(backup.Namespace).Get(context.Background(), backup.Name, metav1.GetOptions{})
				require.NoError(t, err)
				unknown := stored.Status.LogSubCommandStatuses[v1alpha1.LogUnknownCommand]
				require.Equal(t, v1alpha1.BackupRetryTheFailed, unknown.Phase)
				require.Len(t, unknown.Conditions, 1)
				require.Contains(t, unknown.Conditions[0].Reason, "subcommand `invalid` is not supported")
			case "cluster missing":
				require.True(t, errors.IsNotFound(err))
				h.hasTrueCondition(backup.Namespace, backup.Name, v1alpha1.BackupRetryTheFailed, "failed to fetch tidbcluster clusters/missing")
			}
			h.requireNoBackupJobs(backup)
		})
	}
}

func TestBackupWaitsForExplicitlyUninitializedCluster(t *testing.T) {
	for _, status := range []corev1.ConditionStatus{corev1.ConditionFalse, corev1.ConditionUnknown} {
		t.Run(string(status), func(t *testing.T) {
			h := newHelper(t)
			t.Cleanup(h.Close)
			tc := backupReadinessCluster("clusters")
			require.NoError(t, tidbclustercontroller.NewTidbClusterConditionUpdater().Update(tc))
			require.Equal(t, corev1.ConditionTrue, tidbcluster.GetTidbClusterReadyCondition(tc.Status).Status)
			tidbcluster.SetTidbClusterCondition(&tc.Status, *tidbcluster.NewTidbClusterCondition(
				v1alpha1.TidbClusterInitialized, status, "UnexpectedStatus", ""))
			h.createReadinessCluster(tc)
			backup := backupForReadinessTest(tc, v1alpha1.BackupModeSnapshot)
			h.createBackup(backup)
			h.requireWaitingForCluster(NewBackupManager(h.Deps), backup, tc)
		})
	}
}

func TestLogBackupWaitingForClusterPreservesForeignJob(t *testing.T) {
	h := newHelper(t)
	t.Cleanup(h.Close)
	tc := backupReadinessCluster("clusters")
	tc.Status.PD.Members = nil
	tc.Status.PD.StatefulSet.ReadyReplicas = 0
	require.NoError(t, tidbclustercontroller.NewTidbClusterConditionUpdater().Update(tc))
	h.createReadinessCluster(tc)

	backup := backupForReadinessTest(tc, v1alpha1.BackupModeLog)
	backup.UID = "new-log-backup-uid"
	backup.Spec.LogSubcommand = v1alpha1.LogStartCommand
	h.createBackup(backup)

	foreignJob := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: backup.Namespace,
			Name:      backup.GetBackupJobName(),
			UID:       "foreign-job-uid",
		},
		Status: batchv1.JobStatus{
			Conditions: []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}},
		},
	}
	h.createJob(foreignJob)

	err := NewBackupManager(h.Deps).Sync(backup)
	require.True(t, controller.IsRequeueError(err), "expected requeue error, got %v", err)
	select {
	case event := <-h.Deps.Recorder.(*record.FakeRecorder).Events:
		require.Equal(t, fmt.Sprintf("Normal BackupWaitingForCluster Waiting for TidbCluster %s/%s to be initialized", tc.Namespace, tc.Name), event)
	default:
		t.Fatal("expected BackupWaitingForCluster event")
	}

	gotJob, err := h.Deps.KubeClientset.BatchV1().Jobs(backup.Namespace).Get(context.Background(), foreignJob.Name, metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, foreignJob.UID, gotJob.UID)
}

type clusterListerOnGet struct {
	listers.TidbClusterLister
	onGet func(namespace, name string, tc *v1alpha1.TidbCluster)
}

func (l clusterListerOnGet) TidbClusters(namespace string) listers.TidbClusterNamespaceLister {
	return clusterNamespaceListerOnGet{l.TidbClusterLister.TidbClusters(namespace), namespace, l.onGet}
}

type clusterNamespaceListerOnGet struct {
	listers.TidbClusterNamespaceLister
	namespace string
	onGet     func(namespace, name string, tc *v1alpha1.TidbCluster)
}

func (l clusterNamespaceListerOnGet) Get(name string) (*v1alpha1.TidbCluster, error) {
	tc, err := l.TidbClusterNamespaceLister.Get(name)
	if err == nil {
		l.onGet(l.namespace, name, tc)
	}
	return tc, err
}

func TestBackupUsesOneClusterFromTargetNamespace(t *testing.T) {
	h := newHelper(t)
	t.Cleanup(h.Close)
	bm := NewBackupManager(h.Deps)
	target := backupReadinessCluster("clusters")
	backup := backupForReadinessTest(target, v1alpha1.BackupModeSnapshot)
	local := backupReadinessCluster(backup.Namespace)
	updater := tidbclustercontroller.NewTidbClusterConditionUpdater()
	require.NoError(t, updater.Update(local))
	target.Status.PD.Members = nil
	target.Status.PD.StatefulSet.ReadyReplicas = 0
	require.NoError(t, updater.Update(target))
	h.createBackup(backup)

	indexer := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{cache.NamespaceIndex: cache.MetaNamespaceIndexFunc})
	require.NoError(t, indexer.Add(local))
	require.NoError(t, indexer.Add(target))
	clusterLister := listers.NewTidbClusterLister(indexer)
	h.Deps.TiDBClusterLister = clusterLister
	h.requireWaitingForCluster(bm, backup, target)

	// The same target becomes ready between reconciles. During the next one, replace
	// its cache entry after the first read to model a same-name cluster recreation.
	readyTarget := backupReadinessCluster(target.Namespace)
	require.NoError(t, updater.Update(readyTarget))
	require.NoError(t, indexer.Update(readyTarget))
	replacement := target.DeepCopy()
	replacement.UID = "recreated-db"
	replacement.Spec.Version = "v8.5.1"
	reads := 0
	h.Deps.TiDBClusterLister = clusterListerOnGet{clusterLister, func(namespace, name string, tc *v1alpha1.TidbCluster) {
		require.Equal(t, target.Namespace, namespace)
		require.Equal(t, target.Name, name)
		require.Same(t, readyTarget, tc)
		reads++
		require.NoError(t, indexer.Update(replacement))
	}}
	require.NoError(t, bm.Sync(backup))
	require.Equal(t, 1, reads)
	job := h.getJob(backup.Namespace, backup.GetBackupJobName())
	require.Contains(t, job.Spec.Template.Spec.Containers[0].Args, "--tikvVersion=v8.5.0")
}

func TestInitializedClusterAllowsSnapshotsDuringRollout(t *testing.T) {
	for _, tt := range []struct {
		name      string
		mode      v1alpha1.BackupMode
		scheduled bool
	}{
		{name: "scheduled snapshot", mode: v1alpha1.BackupModeSnapshot, scheduled: true},
		{name: "ad hoc snapshot", mode: v1alpha1.BackupModeSnapshot},
		{name: "default mode"},
		{name: "unknown mode", mode: "unknown-mode"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := newHelper(t)
			t.Cleanup(h.Close)
			tc := backupReadinessCluster("clusters")
			updater := tidbclustercontroller.NewTidbClusterConditionUpdater()
			require.NoError(t, updater.Update(tc))
			require.Equal(t, corev1.ConditionTrue, tidbcluster.GetTidbClusterReadyCondition(tc.Status).Status)
			initialized := tidbcluster.GetTidbClusterInitializedCondition(tc.Status)
			require.NotNil(t, initialized)
			require.Equal(t, corev1.ConditionTrue, initialized.Status)
			h.createReadinessCluster(tc)
			clusters := h.Deps.Clientset.PingcapV1alpha1().TidbClusters(tc.Namespace)
			tc, err := clusters.Get(context.Background(), tc.Name, metav1.GetOptions{})
			require.NoError(t, err)
			tc.Status.TiKV.StatefulSet.UpdateRevision = "rolling"
			tc.Status.TiKV.StatefulSet.UpdatedReplicas = 0
			require.NoError(t, updater.Update(tc))
			require.Equal(t, corev1.ConditionFalse, tidbcluster.GetTidbClusterReadyCondition(tc.Status).Status)
			require.Equal(t, initialized, tidbcluster.GetTidbClusterInitializedCondition(tc.Status))
			_, err = clusters.Update(context.Background(), tc, metav1.UpdateOptions{})
			require.NoError(t, err)
			require.Eventually(t, func() bool {
				stored, err := h.Deps.TiDBClusterLister.TidbClusters(tc.Namespace).Get(tc.Name)
				return err == nil && tidbcluster.GetTidbClusterReadyCondition(stored.Status).Status == corev1.ConditionFalse
			}, 5*time.Second, 10*time.Millisecond)

			backup := backupForReadinessTest(tc, tt.mode)
			if tt.scheduled {
				schedule := &v1alpha1.BackupSchedule{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: backup.Namespace, Name: "test-schedule", UID: "test-schedule-uid",
						CreationTimestamp: metav1.NewTime(time.Now().Add(-2 * time.Hour)),
					},
					Spec: v1alpha1.BackupScheduleSpec{Schedule: "0 * * * *", BackupTemplate: backup.Spec},
				}
				require.NoError(t, backupschedule.NewBackupScheduleManager(h.Deps).Sync(schedule))
				backup, err = h.Deps.Clientset.PingcapV1alpha1().Backups(schedule.Namespace).Get(context.Background(), schedule.Status.LastBackup, metav1.GetOptions{})
				require.NoError(t, err)
				require.True(t, metav1.IsControlledBy(backup, schedule))
			} else {
				h.createBackup(backup)
			}
			require.NoError(t, NewBackupManager(h.Deps).Sync(backup))
			h.hasCondition(backup.Namespace, backup.Name, v1alpha1.BackupScheduled, "")
			job := h.getJob(backup.Namespace, backup.GetBackupJobName())
			require.Contains(t, job.Spec.Template.Spec.Containers[0].Args, "--mode=snapshot")
		})
	}
}

func TestLogBackupCommandsDuringRollout(t *testing.T) {
	for _, tt := range []struct {
		command     v1alpha1.LogSubCommandType
		specCommand v1alpha1.LogSubCommandType
		phase       v1alpha1.BackupConditionType
		initialized bool
	}{
		{v1alpha1.LogStartCommand, v1alpha1.LogStartCommand, "", true},
		{v1alpha1.LogResumeCommand, v1alpha1.LogStartCommand, v1alpha1.BackupPaused, true},
		{v1alpha1.LogPauseCommand, v1alpha1.LogPauseCommand, v1alpha1.BackupRunning, false},
		{v1alpha1.LogStopCommand, v1alpha1.LogStopCommand, v1alpha1.BackupRunning, false},
		{v1alpha1.LogTruncateCommand, v1alpha1.LogStopCommand, v1alpha1.BackupStopped, false},
	} {
		t.Run(string(tt.command), func(t *testing.T) {
			h := newHelper(t)
			t.Cleanup(h.Close)
			bm := NewBackupManager(h.Deps).(*backupManager)
			tc := backupReadinessCluster("clusters")
			updater := tidbclustercontroller.NewTidbClusterConditionUpdater()
			if tt.initialized {
				require.NoError(t, updater.Update(tc))
			}
			tc.Status.PD.StatefulSet.UpdateRevision = "rolling"
			tc.Status.PD.StatefulSet.UpdatedReplicas = 0
			require.NoError(t, updater.Update(tc))
			require.Equal(t, corev1.ConditionFalse, tidbcluster.GetTidbClusterReadyCondition(tc.Status).Status)
			require.Equal(t, tt.initialized, isTidbClusterInitializedForBackup(tc))
			h.createReadinessCluster(tc)

			backup := backupForReadinessTest(tc, v1alpha1.BackupModeLog)
			backup.Spec.LogSubcommand = tt.specCommand
			backup.Status.Phase = tt.phase
			if tt.phase != "" {
				backup.Status.CommitTs = "100"
			}
			if tt.command == v1alpha1.LogTruncateCommand {
				backup.Spec.LogTruncateUntil = "200"
			}
			require.Equal(t, tt.command, v1alpha1.ParseLogBackupSubcommand(backup))
			h.createBackup(backup)
			t.Cleanup(func() { bm.backupTracker.StopTrackLogBackupProgress(backup) })
			require.NoError(t, bm.Sync(backup))

			job := h.getJob(backup.Namespace, backup.GetBackupJobName())
			args := job.Spec.Template.Spec.Containers[0].Args
			require.Contains(t, args, "--mode=log")
			require.Contains(t, args, "--subcommand="+string(tt.command))
			stored, err := h.Deps.Clientset.PingcapV1alpha1().Backups(backup.Namespace).Get(context.Background(), backup.Name, metav1.GetOptions{})
			require.NoError(t, err)
			require.Equal(t, v1alpha1.BackupScheduled, stored.Status.LogSubCommandStatuses[tt.command].Phase)
		})
	}
}

func TestLogBackupSyncsStateDuringRollout(t *testing.T) {
	h := newHelper(t)
	t.Cleanup(h.Close)
	bm := NewBackupManager(h.Deps).(*backupManager)
	tc := backupReadinessCluster("clusters")
	updater := tidbclustercontroller.NewTidbClusterConditionUpdater()
	require.NoError(t, updater.Update(tc))
	tc.Status.TiKV.StatefulSet.UpdateRevision = "rolling"
	tc.Status.TiKV.StatefulSet.UpdatedReplicas = 0
	require.NoError(t, updater.Update(tc))
	require.Equal(t, corev1.ConditionFalse, tidbcluster.GetTidbClusterReadyCondition(tc.Status).Status)
	// An older cluster may have no initialization history while a log task is already running.
	tc.Status.Conditions = []v1alpha1.TidbClusterCondition{*tidbcluster.GetTidbClusterReadyCondition(tc.Status)}
	require.False(t, isTidbClusterInitializedForBackup(tc))
	h.createReadinessCluster(tc)
	backup := backupForReadinessTest(tc, v1alpha1.BackupModeLog)
	backup.Spec.LogSubcommand = v1alpha1.LogStartCommand
	backup.Status.CommitTs = "100"
	backup.Status.Phase = v1alpha1.BackupRunning
	h.createBackup(backup)

	dep := &trackDepends{
		tc: tc,
		etcdClient: &mockPDEtcdClient{
			getResponse: map[string][]*pdapi.KeyValue{
				"/tidb/br-stream/info/" + backup.Name:       {{Value: []byte("info")}},
				"/tidb/br-stream/checkpoint/" + backup.Name: {{Value: encodeUint64(200)}},
			},
		},
	}
	bm.backupTracker = &backupTracker{
		deps: h.Deps, statusUpdater: bm.statusUpdater,
		logBackups: map[string]*trackDepends{genLogBackupKey(backup.Namespace, backup.Name): dep},
	}
	require.NoError(t, bm.Sync(backup))
	h.requireNoBackupJobs(backup)
	require.NotNil(t, dep.state)
	require.True(t, dep.state.InfoExists)
	require.Equal(t, uint64(200), dep.state.CheckpointTS)
}

func TestBackupFallsBackToLegacyReadyCondition(t *testing.T) {
	for _, tt := range []struct {
		name   string
		paused bool
	}{
		{name: "existing cluster"},
		{name: "paused existing cluster", paused: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := newHelper(t)
			t.Cleanup(h.Close)
			tc := backupReadinessCluster("clusters")
			updater := tidbclustercontroller.NewTidbClusterConditionUpdater()
			require.NoError(t, updater.Update(tc))
			ready := tidbcluster.GetTidbClusterReadyCondition(tc.Status)
			require.Equal(t, corev1.ConditionTrue, ready.Status)
			tc.Status.Conditions = []v1alpha1.TidbClusterCondition{*ready}
			tc.Spec.Paused = tt.paused
			h.createReadinessCluster(tc)

			backup := backupForReadinessTest(tc, v1alpha1.BackupModeSnapshot)
			h.createBackup(backup)
			require.NoError(t, NewBackupManager(h.Deps).Sync(backup))
			h.hasCondition(backup.Namespace, backup.Name, v1alpha1.BackupScheduled, "")
			h.getJob(backup.Namespace, backup.GetBackupJobName())

			// Reconcile the legacy status to record the initialization history.
			tc = tc.DeepCopy()
			require.NoError(t, updater.Update(tc))
			initialized := tidbcluster.GetTidbClusterInitializedCondition(tc.Status)
			require.NotNil(t, initialized)
			require.Equal(t, corev1.ConditionTrue, initialized.Status)
		})
	}
}

func TestVolumeBackupBypassesInitializationGate(t *testing.T) {
	h := newHelper(t)
	t.Cleanup(h.Close)
	tc := backupReadinessCluster("clusters")
	tc.Spec.AcrossK8s = true
	tc.Status.PD.Members = nil
	tc.Status.PD.StatefulSet.ReadyReplicas = 0
	require.NoError(t, tidbclustercontroller.NewTidbClusterConditionUpdater().Update(tc))
	require.False(t, isTidbClusterInitializedForBackup(tc))
	h.createReadinessCluster(tc)

	backup := backupForReadinessTest(tc, v1alpha1.BackupModeVolumeSnapshot)
	backup.Spec.FederalVolumeBackupPhase = v1alpha1.FederalVolumeBackupInitialize
	h.createBackup(backup)
	require.NoError(t, NewBackupManager(h.Deps).Sync(backup))
	h.hasCondition(backup.Namespace, backup.Name, v1alpha1.BackupScheduled, "")
	job := h.getJob(backup.Namespace, backup.GetVolumeBackupInitializeJobName())
	require.Contains(t, job.Spec.Template.Spec.Containers[0].Args, "--initialize=true")
}

func TestDeleteLogBackupWaitingForCluster(t *testing.T) {
	h := newHelper(t)
	t.Cleanup(h.Close)
	bm := NewBackupManager(h.Deps)
	tc := backupReadinessCluster("clusters")
	tc.Status.PD.Members = nil
	tc.Status.PD.StatefulSet.ReadyReplicas = 0
	require.NoError(t, tidbclustercontroller.NewTidbClusterConditionUpdater().Update(tc))
	h.createReadinessCluster(tc)
	backup := backupForReadinessTest(tc, v1alpha1.BackupModeLog)
	backup.Spec.LogSubcommand = v1alpha1.LogStartCommand
	h.createBackup(backup)
	h.requireWaitingForCluster(bm, backup, tc)

	deleting := backup.DeepCopy()
	now := metav1.Now()
	deleting.DeletionTimestamp = &now
	_, err := h.Deps.Clientset.PingcapV1alpha1().Backups(deleting.Namespace).Update(context.Background(), deleting, metav1.UpdateOptions{})
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		stored, err := h.Deps.BackupLister.Backups(deleting.Namespace).Get(deleting.Name)
		return err == nil && stored.DeletionTimestamp != nil
	}, 5*time.Second, 10*time.Millisecond)
	require.NoError(t, bm.Sync(deleting))
	h.requireNoBackupJobs(deleting)
	stored, err := h.Deps.Clientset.PingcapV1alpha1().Backups(deleting.Namespace).Get(context.Background(), deleting.Name, metav1.GetOptions{})
	require.NoError(t, err)
	require.True(t, IsLogBackupStoppedForCleanup(stored))

	require.Eventually(t, func() bool {
		cached, err := h.Deps.BackupLister.Backups(deleting.Namespace).Get(deleting.Name)
		return err == nil && IsLogBackupStoppedForCleanup(cached)
	}, 5*time.Second, 10*time.Millisecond)
	require.NoError(t, bm.Sync(stored))
	h.hasCondition(deleting.Namespace, deleting.Name, v1alpha1.BackupClean, "")
	h.requireNoBackupJobs(deleting)
}

func TestClean(t *testing.T) {
	g := NewGomegaWithT(t)
	helper := newHelper(t)
	defer helper.Close()
	deps := helper.Deps

	for _, backup := range genValidBRBackups() {
		// make the backup need to be clean
		backup.DeletionTimestamp = &metav1.Time{Time: time.Now()}
		backup.Spec.CleanPolicy = v1alpha1.CleanPolicyTypeDelete

		_, err := deps.Clientset.PingcapV1alpha1().Backups(backup.Namespace).Create(context.TODO(), backup, metav1.CreateOptions{})
		g.Expect(err).Should(BeNil())
		helper.CreateSecret(backup)
		helper.CreateTC(backup.Spec.BR.ClusterNamespace, backup.Spec.BR.Cluster, false, false)

		statusUpdater := controller.NewRealBackupConditionUpdater(deps.Clientset, deps.BackupLister, deps.Recorder)
		bc := NewBackupCleaner(deps, statusUpdater)

		// test empty backup.Status.BackupPath
		backup.Status.BackupPath = ""
		err = bc.Clean(backup)
		g.Expect(err).Should(BeNil())
		helper.hasCondition(backup.Namespace, backup.Name, v1alpha1.BackupClean, "")

		// test clean job created
		backup.Status.BackupPath = "/path"
		err = bc.Clean(backup)
		g.Expect(err).Should(BeNil())
		helper.hasCondition(backup.Namespace, backup.Name, v1alpha1.BackupClean, "")
		_, err = deps.KubeClientset.BatchV1().Jobs(backup.Namespace).Get(context.TODO(), backup.GetCleanJobName(), metav1.GetOptions{})
		g.Expect(err).Should(BeNil())

		// test already have a clean job running
		g.Eventually(func() error {
			_, err := deps.JobLister.Jobs(backup.Namespace).Get(backup.GetCleanJobName())
			return err
		}, time.Second*10).Should(BeNil())
		err = bc.Clean(backup)
		g.Expect(err).Should(BeNil())

		// test have a backup job completed
		completedJob := &batchv1.Job{
			ObjectMeta: metav1.ObjectMeta{
				Name:      backup.GetBackupJobName(),
				Namespace: backup.Namespace,
			},
			Status: batchv1.JobStatus{
				CompletionTime: &metav1.Time{},
				Conditions: []batchv1.JobCondition{
					{
						Type:   batchv1.JobComplete,
						Status: corev1.ConditionTrue,
					},
				},
			},
		}
		helper.createJob(completedJob)
		err = bc.Clean(backup)
		g.Expect(err).Should(BeNil())
		helper.hasCondition(backup.Namespace, backup.Name, v1alpha1.BackupClean, "")
		_, err = deps.KubeClientset.BatchV1().Jobs(backup.Namespace).Get(context.TODO(), backup.GetCleanJobName(), metav1.GetOptions{})
		g.Expect(err).Should(BeNil())  // job shouldn't be deleted
		helper.deleteJob(completedJob) // clean job after test

		// test have a backup job running
		runningJob := &batchv1.Job{
			ObjectMeta: metav1.ObjectMeta{
				Name:      backup.GetBackupJobName(),
				Namespace: backup.Namespace,
			},
			Status: batchv1.JobStatus{},
		}
		helper.createJob(runningJob)
		err = bc.Clean(backup)
		g.Expect(err).Should(BeNil())
		g.Eventually(func() bool {
			_, err = deps.KubeClientset.BatchV1().Jobs(backup.Namespace).Get(context.TODO(), backup.GetBackupJobName(), metav1.GetOptions{})
			return errors.IsNotFound(err)
		}, time.Second*10).Should(BeTrue()) // job should be deleted

		// test have a backup job deleting
		deletingJob := &batchv1.Job{
			ObjectMeta: metav1.ObjectMeta{
				Name:              backup.GetBackupJobName(),
				Namespace:         backup.Namespace,
				DeletionTimestamp: &metav1.Time{},
			},
		}
		helper.createJob(deletingJob)
		err = bc.Clean(backup)
		g.Expect(err).Should(BeNil())
	}

}

func TestCleanLogBackupWaitsForStop(t *testing.T) {
	for _, tc := range []struct {
		name, startFailure, commitTS, region                  string
		startPhase, historicalPhase                           v1alpha1.BackupConditionType
		clusterExists, wantStop, alreadyStopped               bool
		startInFlight, startJobFailed, stopSubcommandComplete bool
		invalidImage, runningDuringCancel                     bool
	}{
		{name: "never started"},
		{name: "start metadata failed", startPhase: v1alpha1.BackupFailed, startFailure: "GetLogBackupMetadataFailed", clusterExists: true, wantStop: true},
		{name: "start metadata failed and cluster deleted", startPhase: v1alpha1.BackupFailed, startFailure: "GetLogBackupMetadataFailed"},
		{name: "start reached prepare", startPhase: v1alpha1.BackupPrepare, clusterExists: true, wantStop: true},
		{name: "start reached running", startPhase: v1alpha1.BackupRetryTheFailed, historicalPhase: v1alpha1.BackupRunning, clusterExists: true, wantStop: true},
		{name: "start reached complete", startPhase: v1alpha1.BackupComplete, clusterExists: true, wantStop: true},
		{name: "start job exists before status was written", startInFlight: true, clusterExists: true, wantStop: true},
		{name: "scheduled start cannot pull BR image", startPhase: v1alpha1.BackupScheduled, startInFlight: true, clusterExists: true, invalidImage: true},
		{name: "scheduled start reports running during cancellation", startPhase: v1alpha1.BackupScheduled, startInFlight: true, clusterExists: true, runningDuringCancel: true, wantStop: true},
		{name: "scheduled start job already failed", startPhase: v1alpha1.BackupScheduled, startJobFailed: true, clusterExists: true, wantStop: true},
		{name: "start job finished without start status", startJobFailed: true, clusterExists: true, wantStop: true},
		{name: "missing secret before start job creation", startPhase: v1alpha1.BackupRetryTheFailed, startFailure: "SecretNotExist", clusterExists: true},
		{name: "BR rejected start and no job remains", startPhase: v1alpha1.BackupFailed, historicalPhase: v1alpha1.BackupRunning, startFailure: "StartLogBackupFailed", clusterExists: true},
		{name: "BR rejected start and job is terminal", startPhase: v1alpha1.BackupFailed, historicalPhase: v1alpha1.BackupRunning, startFailure: "StartLogBackupFailed", startJobFailed: true, clusterExists: true},
		{name: "BR rejected start before the job became terminal", startPhase: v1alpha1.BackupFailed, historicalPhase: v1alpha1.BackupRunning, startFailure: "StartLogBackupFailed", startInFlight: true, clusterExists: true},
		{name: "started", clusterExists: true, wantStop: true, commitTS: "100", region: "us-west-2"},
		{name: "started with an earlier conflict condition", clusterExists: true, wantStop: true, commitTS: "100", startPhase: v1alpha1.BackupFailed, startFailure: "LogBackupTaskAlreadyExists"},
		{name: "already stopped", commitTS: "100", alreadyStopped: true},
		{name: "truncate replaced top-level stop completion", commitTS: "100", stopSubcommandComplete: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			helper := newHelper(t)
			defer helper.Close()
			deps := helper.Deps
			backup := genValidBRBackups()[0]
			backup.UID = "log-backup"
			backup.Spec.BR.ClusterNamespace = "cluster-ns"
			backup.Spec.Mode = v1alpha1.BackupModeLog
			backup.Spec.CleanPolicy = v1alpha1.CleanPolicyTypeDelete
			backup.Spec.From = nil
			deletionTime := metav1.Now()
			backup.DeletionTimestamp = &deletionTime
			backup.Status.BackupPath = "s3://s3/prefix-"
			backup.Status.CommitTs = tc.commitTS
			backup.Spec.S3.Region = tc.region
			if tc.invalidImage {
				backup.Spec.ToolImage = "null:invalid"
				backup.Spec.CleanPolicy = v1alpha1.CleanPolicyTypeRetain
			}
			if tc.startFailure == "SecretNotExist" {
				backup.Spec.S3.SecretName = "missing-s3-secret"
				backup.Status.BackupPath = ""
			}
			if tc.alreadyStopped {
				backup.Status.Phase = v1alpha1.BackupStopped
				backup.Status.Conditions = []v1alpha1.BackupCondition{{Type: v1alpha1.BackupStopped, Status: corev1.ConditionTrue}}
			}
			if tc.startPhase != "" {
				conditions := []v1alpha1.BackupCondition{{Type: tc.startPhase, Reason: tc.startFailure, Status: corev1.ConditionTrue}}
				if tc.historicalPhase != "" {
					conditions = append(conditions, v1alpha1.BackupCondition{Type: tc.historicalPhase, Status: corev1.ConditionTrue})
				}
				backup.Status.LogSubCommandStatuses = map[v1alpha1.LogSubCommandType]v1alpha1.LogSubCommandStatus{
					v1alpha1.LogStartCommand: {Phase: tc.startPhase, Conditions: conditions},
				}
			}
			if tc.stopSubcommandComplete {
				backup.Status.Phase = v1alpha1.BackupComplete
				backup.Status.Conditions = []v1alpha1.BackupCondition{
					{Command: v1alpha1.LogTruncateCommand, Type: v1alpha1.BackupComplete, Status: corev1.ConditionTrue},
				}
				backup.Status.LogSubCommandStatuses = map[v1alpha1.LogSubCommandType]v1alpha1.LogSubCommandStatus{
					v1alpha1.LogStopCommand: {Phase: v1alpha1.BackupComplete},
				}
			}
			ctx := context.Background()
			backups := deps.Clientset.PingcapV1alpha1().Backups(backup.Namespace)
			_, err := backups.Create(ctx, backup, metav1.CreateOptions{})
			require.NoError(t, err)
			require.Eventually(t, func() bool {
				_, err := deps.BackupLister.Backups(backup.Namespace).Get(backup.Name)
				return err == nil
			}, time.Second*10, time.Millisecond*10)
			if tc.clusterExists {
				helper.CreateTC(backup.Spec.BR.ClusterNamespace, backup.Spec.BR.Cluster, false, false)
			}
			statusUpdater := controller.NewRealBackupConditionUpdater(deps.Clientset, deps.BackupLister, deps.Recorder)
			cleaner := NewBackupCleaner(deps, statusUpdater)
			jobs := deps.KubeClientset.BatchV1().Jobs(backup.Namespace)
			stopName := backup.GetStopLogBackupJobName()
			startJobMeta := metav1.ObjectMeta{
				Name:            backup.GetBackupJobName(),
				Namespace:       backup.Namespace,
				OwnerReferences: []metav1.OwnerReference{controller.GetBackupOwnerRef(backup)},
			}
			if tc.startJobFailed {
				helper.createJob(&batchv1.Job{
					ObjectMeta: startJobMeta,
					Status:     batchv1.JobStatus{Conditions: []batchv1.JobCondition{{Type: batchv1.JobFailed, Status: corev1.ConditionTrue}}},
				})
			}
			if tc.startInFlight {
				startJob := &batchv1.Job{ObjectMeta: startJobMeta}
				// Reconcile against the API without waiting for the informer or a Scheduled status.
				_, err := jobs.Create(ctx, startJob, metav1.CreateOptions{})
				require.NoError(t, err)
			}
			if (tc.startInFlight && tc.startPhase == "") || (tc.startJobFailed && tc.startFailure == "") {
				err = cleaner.Clean(backup)
				require.True(t, controller.IsRequeueError(err), "observed start Job should be recorded before proceeding: %v", err)
				require.Eventually(t, func() bool {
					current, err := deps.BackupLister.Backups(backup.Namespace).Get(backup.Name)
					if err != nil {
						return false
					}
					start := current.Status.LogSubCommandStatuses[v1alpha1.LogStartCommand]
					if len(start.Conditions) != 1 || start.Conditions[0].Reason != startLogBackupJobObserved {
						return false
					}
					backup = current.DeepCopy()
					return true
				}, time.Second*10, time.Millisecond*10)
			}
			if tc.startInFlight {
				err = cleaner.Clean(backup)
				require.True(t, controller.IsRequeueError(err), "stop should wait for start Job deletion: %v", err)
				_, err = jobs.Get(ctx, backup.GetBackupJobName(), metav1.GetOptions{})
				require.True(t, errors.IsNotFound(err), "the running start Job should be deleted: %v", err)
				_, err = jobs.Get(ctx, stopName, metav1.GetOptions{})
				require.True(t, errors.IsNotFound(err), "stop should wait for start Job deletion: %v", err)
				if tc.runningDuringCancel {
					// Keep the caller's copy stale to exercise the fresh read after deletion.
					require.NoError(t, statusUpdater.Update(backup.DeepCopy(), &v1alpha1.BackupCondition{
						Command: v1alpha1.LogStartCommand, Type: v1alpha1.BackupRunning, Status: corev1.ConditionTrue,
					}, nil))
					// The fake client does not reject stale writes by the stop status updater.
					require.Eventually(t, func() bool {
						current, err := deps.BackupLister.Backups(backup.Namespace).Get(backup.Name)
						return err == nil && current.Status.LogSubCommandStatuses[v1alpha1.LogStartCommand].Phase == v1alpha1.BackupRunning
					}, time.Second*10, time.Millisecond*10)
				}
				// The replacement cleaner should continue from the persisted status after the Job is gone.
				cleaner = NewBackupCleaner(deps, statusUpdater)
			}

			err = cleaner.Clean(backup)
			if tc.wantStop {
				require.True(t, controller.IsRequeueError(err), "stop Job should be monitored after creation: %v", err)
				stopJob, err := jobs.Get(ctx, stopName, metav1.GetOptions{})
				require.NoError(t, err)
				require.EqualValues(t, constants.DefaultBackoffLimit, *stopJob.Spec.BackoffLimit)
				podEnv := stopJob.Spec.Template.Spec.Containers[0].Env
				if tc.region == "" {
					for _, env := range podEnv {
						require.NotEqual(t, constants.AWSRegionEnv, env.Name)
					}
				} else {
					require.Contains(t, podEnv, corev1.EnvVar{Name: constants.AWSRegionEnv, Value: tc.region})
				}
				err = cleaner.Clean(backup)
				require.True(t, controller.IsRequeueError(err), "nonterminal stop Job should remain monitored: %v", err)
				_, err = jobs.Get(ctx, backup.GetCleanJobName(), metav1.GetOptions{})
				require.True(t, errors.IsNotFound(err), "clean Job was created before stop completed: %v", err)
				stopJob.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobFailed, Status: corev1.ConditionTrue}}
				helper.updateJob(stopJob, func(_, updated *batchv1.Job) bool {
					return len(updated.Status.Conditions) == 1 && updated.Status.Conditions[0].Type == batchv1.JobFailed
				})
				err = cleaner.Clean(backup)
				require.True(t, controller.IsRequeueError(err), "failed stop Job should be deleted and retried: %v", err)
				_, err = jobs.Get(ctx, stopName, metav1.GetOptions{})
				require.True(t, errors.IsNotFound(err), "failed stop Job should be deleted: %v", err)
				_, err = jobs.Get(ctx, backup.GetCleanJobName(), metav1.GetOptions{})
				require.True(t, errors.IsNotFound(err), "clean Job was created after a failed stop: %v", err)
				require.Eventually(t, func() bool {
					_, err := deps.JobLister.Jobs(backup.Namespace).Get(stopName)
					return errors.IsNotFound(err)
				}, time.Second*10, time.Millisecond*10)
				err = cleaner.Clean(backup)
				require.True(t, controller.IsRequeueError(err), "stop Job should be recreated and monitored: %v", err)
				stopJob, err = jobs.Get(ctx, stopName, metav1.GetOptions{})
				require.NoError(t, err)
				require.Empty(t, stopJob.Status.Conditions)
				require.NoError(t, statusUpdater.Update(backup, &v1alpha1.BackupCondition{
					Command: v1alpha1.LogStopCommand, Type: v1alpha1.BackupComplete, Status: corev1.ConditionTrue,
				}, nil))
				if tc.startInFlight {
					require.Eventually(t, func() bool {
						current, err := deps.BackupLister.Backups(backup.Namespace).Get(backup.Name)
						return err == nil && current.Status.LogSubCommandStatuses[v1alpha1.LogStopCommand].Phase == v1alpha1.BackupComplete
					}, time.Second*10, time.Millisecond*10)
					truncatedUntil := "42"
					require.NoError(t, statusUpdater.Update(backup, &v1alpha1.BackupCondition{
						Command: v1alpha1.LogTruncateCommand, Type: v1alpha1.BackupComplete, Status: corev1.ConditionTrue,
					}, &controller.BackupUpdateStatus{LogSuccessTruncateUntil: &truncatedUntil}))
					current, err := backups.Get(ctx, backup.Name, metav1.GetOptions{})
					require.NoError(t, err)
					_, complete := v1alpha1.GetBackupCondition(&current.Status, v1alpha1.BackupComplete)
					require.NotNil(t, complete)
					// During deletion a late truncate must preserve the stop evidence.
					require.Equal(t, v1alpha1.LogStopCommand, complete.Command)
					require.NotEqual(t, truncatedUntil, current.Status.LogSuccessTruncateUntil)
					require.True(t, IsLogBackupStoppedForCleanup(current))
				}
			} else {
				require.NoError(t, err)
				_, err = jobs.Get(ctx, stopName, metav1.GetOptions{})
				require.True(t, errors.IsNotFound(err), "unexpected stop Job: %v", err)
			}
			var stoppedBackup *v1alpha1.Backup
			require.Eventually(t, func() bool {
				current, err := deps.BackupLister.Backups(backup.Namespace).Get(backup.Name)
				if err != nil || !IsLogBackupStoppedForCleanup(current) {
					return false
				}
				stoppedBackup = current.DeepCopy()
				return true
			}, time.Second*10, time.Millisecond*10)
			if !tc.alreadyStopped && !tc.stopSubcommandComplete {
				require.NoError(t, cleaner.Clean(stoppedBackup))
			}
			stored, err := backups.Get(ctx, backup.Name, metav1.GetOptions{})
			require.NoError(t, err)
			require.True(t, IsLogBackupStoppedForCleanup(stored))
			if tc.startFailure == "SecretNotExist" || v1alpha1.NeedRetainData(stored) {
				require.True(t, v1alpha1.IsBackupClean(stored))
			} else {
				_, err = jobs.Get(ctx, backup.GetCleanJobName(), metav1.GetOptions{})
				require.NoError(t, err)
			}
		})
	}
}

func TestCleanLogBackupRejectsForeignStopJob(t *testing.T) {
	for _, tc := range []struct {
		name      string
		condition batchv1.JobConditionType
		apiLookup bool
	}{
		{name: "failed job in informer", condition: batchv1.JobFailed},
		{name: "completed job from API", condition: batchv1.JobComplete, apiLookup: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			helper := newHelper(t)
			defer helper.Close()
			deps := *helper.Deps
			backup := genValidBRBackups()[0]
			backup.UID = "log-backup"
			backup.Spec.Mode = v1alpha1.BackupModeLog
			backup.Spec.CleanPolicy = v1alpha1.CleanPolicyTypeDelete
			backup.Spec.From = nil
			backup.Status.BackupPath = "s3://s3/logs"
			backup.Status.CommitTs = "100"
			deletionTime := metav1.Now()
			backup.DeletionTimestamp = &deletionTime
			helper.CreateTC(backup.Spec.BR.ClusterNamespace, backup.Spec.BR.Cluster, false, false)

			ctx := context.Background()
			backups := deps.Clientset.PingcapV1alpha1().Backups(backup.Namespace)
			_, err := backups.Create(ctx, backup, metav1.CreateOptions{})
			require.NoError(t, err)
			require.Eventually(t, func() bool {
				_, err := deps.BackupLister.Backups(backup.Namespace).Get(backup.Name)
				return err == nil
			}, time.Second*10, time.Millisecond*10)

			previousBackup := backup.DeepCopy()
			previousBackup.UID = "previous-log-backup"
			stopName := backup.GetStopLogBackupJobName()
			job := &batchv1.Job{
				ObjectMeta: metav1.ObjectMeta{
					Name:            stopName,
					Namespace:       backup.Namespace,
					OwnerReferences: []metav1.OwnerReference{controller.GetBackupOwnerRef(previousBackup)},
				},
				Status: batchv1.JobStatus{
					Conditions: []batchv1.JobCondition{{Type: tc.condition, Status: corev1.ConditionTrue}},
				},
			}
			helper.createJob(job)
			if tc.apiLookup {
				deps.JobLister = batchlisters.NewJobLister(cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{}))
			}

			updater := controller.NewRealBackupConditionUpdater(deps.Clientset, deps.BackupLister, deps.Recorder)
			cleaner := NewBackupCleaner(&deps, updater)
			require.EqualError(t, cleaner.Clean(backup),
				fmt.Sprintf("stop log backup job %s/%s is not controlled by backup %s/%s", backup.Namespace, stopName, backup.Namespace, backup.Name))

			jobs := deps.KubeClientset.BatchV1().Jobs(backup.Namespace)
			remainingJob, err := jobs.Get(ctx, stopName, metav1.GetOptions{})
			require.NoError(t, err)
			require.True(t, metav1.IsControlledBy(remainingJob, previousBackup))
			require.Nil(t, remainingJob.DeletionTimestamp)
			stored, err := backups.Get(ctx, backup.Name, metav1.GetOptions{})
			require.NoError(t, err)
			require.False(t, IsLogBackupStoppedForCleanup(stored))
			_, err = jobs.Get(ctx, backup.GetCleanJobName(), metav1.GetOptions{})
			require.True(t, errors.IsNotFound(err), "unexpected clean Job: %v", err)
		})
	}
}

func TestCleanLogBackupWithExistingTask(t *testing.T) {
	for _, policy := range []v1alpha1.CleanPolicyType{v1alpha1.CleanPolicyTypeDelete, v1alpha1.CleanPolicyTypeOnFailure} {
		for _, tc := range []struct {
			name, reason, message string
			topLevel, stale       bool
		}{
			{name: "start subcommand", reason: "LogBackupTaskAlreadyExists"},
			{name: "legacy top-level condition", reason: "StartLogBackupFailed", message: "Error: [BR:Stream:ErrStreamLogTaskExist]stream task already exists", topLevel: true},
			{name: "stale running cache", reason: "LogBackupTaskAlreadyExists", stale: true},
		} {
			t.Run(string(policy)+"/"+tc.name, func(t *testing.T) {
				helper := newHelper(t)
				defer helper.Close()
				deps := helper.Deps
				backup := genValidBRBackups()[0]
				backup.UID = "log-backup"
				backup.Spec.Mode = v1alpha1.BackupModeLog
				backup.Spec.CleanPolicy = policy
				backup.Finalizers = []string{label.BackupProtectionFinalizer}
				deletionTime := metav1.Now()
				backup.DeletionTimestamp = &deletionTime
				backup.Status.BackupPath = "s3://s3/shared-prefix"
				backup.Status.Phase = v1alpha1.BackupFailed
				failure := v1alpha1.BackupCondition{
					Type: v1alpha1.BackupFailed, Status: corev1.ConditionTrue, Reason: tc.reason, Message: tc.message,
				}
				if tc.topLevel {
					backup.Status.Conditions = []v1alpha1.BackupCondition{failure}
				} else {
					backup.Status.LogSubCommandStatuses = map[v1alpha1.LogSubCommandType]v1alpha1.LogSubCommandStatus{
						v1alpha1.LogStartCommand: {Phase: v1alpha1.BackupFailed, Conditions: []v1alpha1.BackupCondition{failure}},
					}
				}

				cached := backup.DeepCopy()
				if tc.stale {
					cached.Status.Phase = v1alpha1.BackupRunning
					cached.Status.LogSubCommandStatuses[v1alpha1.LogStartCommand] = v1alpha1.LogSubCommandStatus{Phase: v1alpha1.BackupRunning}
				}
				ctx := context.Background()
				backups := deps.Clientset.PingcapV1alpha1().Backups(backup.Namespace)
				_, err := backups.Create(ctx, cached, metav1.CreateOptions{})
				require.NoError(t, err)
				liveLister := deps.BackupLister
				require.Eventually(t, func() bool {
					_, err := liveLister.Backups(backup.Namespace).Get(backup.Name)
					return err == nil
				}, time.Second*10, time.Millisecond*10)
				helper.CreateTC(backup.Spec.BR.ClusterNamespace, backup.Spec.BR.Cluster, false, false)
				startJob := &batchv1.Job{
					ObjectMeta: metav1.ObjectMeta{
						Name: backup.GetBackupJobName(), Namespace: backup.Namespace,
						OwnerReferences: []metav1.OwnerReference{controller.GetBackupOwnerRef(backup)},
					},
				}
				jobFailed := []batchv1.JobCondition{{Type: batchv1.JobFailed, Status: corev1.ConditionTrue}}
				if !tc.topLevel {
					if !tc.stale {
						startJob.Status.Conditions = jobFailed
					}
					helper.createJob(startJob)
				}

				if tc.stale {
					staleCache := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{cache.NamespaceIndex: cache.MetaNamespaceIndexFunc})
					require.NoError(t, staleCache.Add(cached.DeepCopy()))
					deps.BackupLister = listers.NewBackupLister(staleCache)
				}
				// Let the updater observe persistence while the cleaner reconciles the deliberately stale state.
				updater := controller.NewRealBackupConditionUpdater(deps.Clientset, liveLister, deps.Recorder)
				cleaner := NewBackupCleaner(deps, updater)
				jobs := deps.KubeClientset.BatchV1().Jobs(backup.Namespace)
				if tc.stale {
					err := cleaner.Clean(cached)
					require.True(t, controller.IsRequeueError(err), "cleanup should wait for BR to report its start result: %v", err)
					_, err = jobs.Get(ctx, startJob.Name, metav1.GetOptions{})
					require.NoError(t, err)
					_, err = backups.Update(ctx, backup, metav1.UpdateOptions{})
					require.NoError(t, err)
					require.Eventually(t, func() bool {
						current, err := liveLister.Backups(backup.Namespace).Get(backup.Name)
						return err == nil && isLogBackupTaskAlreadyExists(current)
					}, time.Second*10, time.Millisecond*10)
					startJob.Status.Conditions = jobFailed
					helper.updateJob(startJob, func(_, updated *batchv1.Job) bool {
						return len(updated.Status.Conditions) == 1 && updated.Status.Conditions[0].Type == batchv1.JobFailed
					})
				}
				require.NoError(t, cleaner.Clean(cached))
				_, err = jobs.Get(ctx, backup.GetStopLogBackupJobName(), metav1.GetOptions{})
				require.True(t, errors.IsNotFound(err), "unexpected stop Job: %v", err)

				require.Eventually(t, func() bool {
					current, err := liveLister.Backups(backup.Namespace).Get(backup.Name)
					return err == nil && IsLogBackupStoppedForCleanup(current)
				}, time.Second*10, time.Millisecond*10)
				stored, err := backups.Get(ctx, backup.Name, metav1.GetOptions{})
				require.NoError(t, err)
				stop := stored.Status.LogSubCommandStatuses[v1alpha1.LogStopCommand]
				require.Equal(t, v1alpha1.BackupComplete, stop.Phase)
				if tc.stale {
					// The clean reconcile has seen the stop marker but still lacks the start failure.
					cached.Status.LogSubCommandStatuses[v1alpha1.LogStopCommand] = stop
					stored = cached
				}
				require.NoError(t, cleaner.Clean(stored))
				_, err = jobs.Get(ctx, backup.GetCleanJobName(), metav1.GetOptions{})
				require.True(t, errors.IsNotFound(err), "unexpected clean Job: %v", err)
				stored, err = backups.Get(ctx, backup.Name, metav1.GetOptions{})
				require.NoError(t, err)
				require.True(t, IsLogBackupStoppedForCleanup(stored))
				require.True(t, v1alpha1.IsBackupClean(stored))
			})
		}
	}
}

func TestCleanLogBackupIgnoresForeignStartJob(t *testing.T) {
	helper := newHelper(t)
	defer helper.Close()
	deps := helper.Deps
	backup := genValidBRBackups()[0]
	backup.Name = "foo"
	backup.UID = "log-backup"
	backup.Spec.Mode = v1alpha1.BackupModeLog
	backup.Spec.CleanPolicy = v1alpha1.CleanPolicyTypeDelete
	backup.Status.BackupPath = "s3://s3/logs"
	deletionTime := metav1.Now()
	backup.DeletionTimestamp = &deletionTime

	snapshot := genValidBRBackups()[0]
	snapshot.Name = "foo-log-start"
	snapshot.UID = "snapshot-backup"
	job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{
		Name: snapshot.GetBackupJobName(), Namespace: snapshot.Namespace,
		OwnerReferences: []metav1.OwnerReference{controller.GetBackupOwnerRef(snapshot)},
	}}
	require.Equal(t, backup.GetBackupJobName(), job.Name)
	helper.createJob(job)

	ctx := context.Background()
	backups := deps.Clientset.PingcapV1alpha1().Backups(backup.Namespace)
	_, err := backups.Create(ctx, backup, metav1.CreateOptions{})
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		_, err := deps.BackupLister.Backups(backup.Namespace).Get(backup.Name)
		return err == nil
	}, time.Second*10, time.Millisecond*10)

	updater := controller.NewRealBackupConditionUpdater(deps.Clientset, deps.BackupLister, deps.Recorder)
	cleaner := NewBackupCleaner(deps, updater)
	require.NoError(t, cleaner.Clean(backup))
	stored, err := backups.Get(ctx, backup.Name, metav1.GetOptions{})
	require.NoError(t, err)
	require.True(t, IsLogBackupStoppedForCleanup(stored))
	require.NotContains(t, stored.Status.LogSubCommandStatuses, v1alpha1.LogStartCommand)
	require.NoError(t, cleaner.Clean(stored))
	jobs := deps.KubeClientset.BatchV1().Jobs(backup.Namespace)
	_, err = jobs.Get(ctx, backup.GetStopLogBackupJobName(), metav1.GetOptions{})
	require.True(t, errors.IsNotFound(err), "unexpected stop Job: %v", err)
	_, err = jobs.Get(ctx, backup.GetCleanJobName(), metav1.GetOptions{})
	require.NoError(t, err)
	remainingJob, err := jobs.Get(ctx, job.Name, metav1.GetOptions{})
	require.NoError(t, err)
	require.True(t, metav1.IsControlledBy(remainingJob, snapshot))
	require.Nil(t, remainingJob.DeletionTimestamp)
}

func genVolumeBackup() *v1alpha1.Backup {
	b := &v1alpha1.Backup{
		Spec: v1alpha1.BackupSpec{
			FederalVolumeBackupPhase: v1alpha1.FederalVolumeBackupInitialize,
			BR: &v1alpha1.BRConfig{
				ClusterNamespace: "ns",
				Cluster:          "tidb-test",
			},
			Mode: v1alpha1.BackupModeVolumeSnapshot,
			StorageProvider: v1alpha1.StorageProvider{
				S3: &v1alpha1.S3StorageProvider{
					Bucket:   "s3",
					Prefix:   "prefix-",
					Endpoint: "s3://localhost:80",
				},
			},
		},
	}
	b.Namespace = "ns"
	b.Name = "test-volume-backup"
	return b
}

func TestVolumeBackupInitFailed(t *testing.T) {
	g := NewGomegaWithT(t)
	helper := newHelper(t)
	defer helper.Close()
	deps := helper.Deps
	var err error

	bm := NewBackupManager(deps).(*backupManager)
	backup := genVolumeBackup()
	_, err = deps.Clientset.PingcapV1alpha1().Backups(backup.Namespace).Create(context.TODO(), backup, metav1.CreateOptions{})
	g.Expect(err).Should(BeNil())
	helper.CreateTC(backup.Spec.BR.ClusterNamespace, backup.Spec.BR.Cluster, true, false)

	err = bm.syncBackupJob(backup)
	g.Expect(err).Should(BeNil())

	backup, err = deps.Clientset.PingcapV1alpha1().Backups(backup.Namespace).Get(context.TODO(), backup.Name, metav1.GetOptions{})
	g.Expect(err).Should(BeNil())
	g.Expect(backup.Status.Phase).ShouldNot(Equal(v1alpha1.VolumeBackupInitializeFailed))

	job := helper.getJob(backup.Namespace, backup.GetVolumeBackupInitializeJobName())
	job.Status.Conditions = append(job.Status.Conditions, batchv1.JobCondition{
		Type:   batchv1.JobFailed,
		Status: corev1.ConditionTrue,
	})
	helper.updateJob(job, func(old, new *batchv1.Job) bool {
		for _, condition := range new.Status.Conditions {
			if condition.Type == batchv1.JobFailed {
				return true
			}
		}
		return false
	})

	err = bm.syncBackupJob(backup)
	g.Expect(err).ShouldNot(BeNil())

	backup, err = deps.Clientset.PingcapV1alpha1().Backups(backup.Namespace).Get(context.TODO(), backup.Name, metav1.GetOptions{})
	g.Expect(err).Should(BeNil())
	g.Expect(backup.Status.Phase).Should(Equal(v1alpha1.VolumeBackupInitializeFailed))
}

func TestVolumeBackupAgainstInvalidTC(t *testing.T) {
	g := NewGomegaWithT(t)
	helper := newHelper(t)
	defer helper.Close()
	deps := helper.Deps
	var err error

	bm := NewBackupManager(deps).(*backupManager)
	backup := genVolumeBackup()
	_, err = deps.Clientset.PingcapV1alpha1().Backups(backup.Namespace).Create(context.TODO(), backup, metav1.CreateOptions{})
	g.Expect(err).Should(BeNil())
	helper.CreateTC(backup.Spec.BR.ClusterNamespace, backup.Spec.BR.Cluster, false, false)

	err = bm.syncBackupJob(backup)
	g.Expect(err.Error()).Should(MatchRegexp("only support volume snapshot backup across k8s clusters"))
}

func TestVolumeBackupAgainstTCWithNoTiKV(t *testing.T) {
	g := NewGomegaWithT(t)
	helper := newHelper(t)
	defer helper.Close()
	deps := helper.Deps
	var err error

	bm := NewBackupManager(deps).(*backupManager)
	backup := genVolumeBackup()
	_, err = deps.Clientset.PingcapV1alpha1().Backups(backup.Namespace).Create(context.TODO(), backup, metav1.CreateOptions{})
	g.Expect(err).Should(BeNil())
	helper.CreateTCWithNoTiKV(backup.Spec.BR.ClusterNamespace, backup.Spec.BR.Cluster, true, false)

	err = bm.syncBackupJob(backup)
	g.Expect(err.Error()).Should(MatchRegexp("not support backup TiDB cluster with no tikv replica"))
}

func TestUnmarshalPauseV2Info(t *testing.T) {
	input := `{
        "severity": "manual",
        "operation_hostname": "host-01",
        "operation_pid": 1234,
        "operation_time": "2023-10-05T15:04:05Z",
        "payload_type": "text/plain",
        "payload": "SGVsbG8="
    }`
	var info PauseV2Info
	err := json.Unmarshal([]byte(input), &info)
	require.NoError(t, err)
}

func TestLogCommandWaitsForPauseDuringRollout(t *testing.T) {
	h := newHelper(t)
	t.Cleanup(h.Close)
	tc := backupReadinessCluster("clusters")
	tc.Status.PD.StatefulSet.UpdateRevision = "rolling"
	tc.Status.PD.StatefulSet.UpdatedReplicas = 0
	require.NoError(t, tidbclustercontroller.NewTidbClusterConditionUpdater().Update(tc))
	require.Equal(t, corev1.ConditionFalse, tidbcluster.GetTidbClusterReadyCondition(tc.Status).Status)
	h.createReadinessCluster(tc)
	b := backupForReadinessTest(tc, v1alpha1.BackupModeLog)
	b.Status.CommitTs = "100"
	b.Status.Phase = v1alpha1.BackupRunning
	b.Spec.LogSubcommand = v1alpha1.LogPauseCommand
	b.Status.LogSubCommandStatuses = map[v1alpha1.LogSubCommandType]v1alpha1.LogSubCommandStatus{
		v1alpha1.LogStartCommand: {Command: v1alpha1.LogStartCommand, Phase: v1alpha1.BackupComplete},
		v1alpha1.LogPauseCommand: {Command: v1alpha1.LogPauseCommand, Phase: v1alpha1.BackupRunning},
	}
	pause := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Namespace: b.Namespace, Name: b.GetBackupJobName(), UID: "pause-job", OwnerReferences: []metav1.OwnerReference{controller.GetBackupOwnerRef(b)}}, Status: batchv1.JobStatus{Active: 1}}
	b.Spec.LogSubcommand = v1alpha1.LogStopCommand
	bm := NewBackupManager(h.Deps)
	h.createBackup(b)
	h.createJob(pause)
	ctx := context.Background()
	jobs := h.Deps.KubeClientset.BatchV1().Jobs(b.Namespace)
	err := bm.Sync(b.DeepCopy())
	require.True(t, controller.IsRequeueError(err), "stop should wait for pause: %v", err)
	_, err = jobs.Get(ctx, b.GetBackupJobName(), metav1.GetOptions{})
	require.True(t, errors.IsNotFound(err))
	current, err := jobs.Get(ctx, pause.Name, metav1.GetOptions{})
	require.NoError(t, err)
	require.Nil(t, current.DeletionTimestamp)
	// A late pause completion is still valid while stop is waiting.
	require.NoError(t, bm.UpdateStatus(b, &v1alpha1.BackupCondition{Command: v1alpha1.LogPauseCommand, Type: v1alpha1.BackupComplete, Status: corev1.ConditionTrue}, nil))
	require.Equal(t, v1alpha1.BackupPaused, b.Status.Phase)
	current.Status.Active = 0
	current.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}}
	_, err = jobs.UpdateStatus(ctx, current, metav1.UpdateOptions{})
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		cached, e := h.Deps.BackupLister.Backups(b.Namespace).Get(b.Name)
		return e == nil && cached.Status.Phase == v1alpha1.BackupPaused
	}, 5*time.Second, 10*time.Millisecond)
	require.NoError(t, bm.Sync(b.DeepCopy()))
	stop, err := jobs.Get(ctx, b.GetBackupJobName(), metav1.GetOptions{})
	require.NoError(t, err)
	require.True(t, metav1.IsControlledBy(stop, b))
	require.Contains(t, stop.Spec.Template.Spec.Containers[0].Args, "--subcommand=log-stop")
	_, err = jobs.Get(ctx, pause.Name, metav1.GetOptions{})
	require.NoError(t, err)
}

func TestLogCommandJobBoundaries(t *testing.T) {
	for _, tt := range []struct {
		name                    string
		previous, next          v1alpha1.LogSubCommandType
		terminal                batchv1.JobConditionType
		foreign, deleting, wait bool
	}{
		{name: "pause before stop", previous: v1alpha1.LogPauseCommand, next: v1alpha1.LogStopCommand, wait: true},
		{name: "resume before pause", previous: v1alpha1.LogResumeCommand, next: v1alpha1.LogPauseCommand, wait: true},
		{name: "truncate before stop", previous: v1alpha1.LogTruncateCommand, next: v1alpha1.LogStopCommand, wait: true},
		{name: "start before truncate", previous: v1alpha1.LogStartCommand, next: v1alpha1.LogTruncateCommand, wait: true},
		{name: "stop before truncate", previous: v1alpha1.LogStopCommand, next: v1alpha1.LogTruncateCommand, wait: true},
		{name: "deleting", previous: v1alpha1.LogPauseCommand, next: v1alpha1.LogStopCommand, deleting: true, terminal: batchv1.JobComplete, wait: true},
		{name: "failed", previous: v1alpha1.LogPauseCommand, next: v1alpha1.LogStopCommand, terminal: batchv1.JobFailed},
		{name: "foreign", previous: v1alpha1.LogPauseCommand, next: v1alpha1.LogStopCommand, foreign: true},
		{name: "foreign target", previous: v1alpha1.LogStopCommand, next: v1alpha1.LogStopCommand, foreign: true, terminal: batchv1.JobComplete, wait: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := newHelper(t)
			t.Cleanup(h.Close)
			b := backupForReadinessTest(backupReadinessCluster("clusters"), v1alpha1.BackupModeLog)
			b.Status.CommitTs = "100"
			b.Status.Phase = v1alpha1.BackupRunning
			b.Spec.LogSubcommand = tt.next
			if tt.next == v1alpha1.LogTruncateCommand {
				b.Spec.LogSubcommand = v1alpha1.LogStartCommand
				b.Spec.LogTruncateUntil = "200"
			}
			require.Equal(t, tt.next, v1alpha1.ParseLogBackupSubcommand(b))
			owner := b.DeepCopy()
			if tt.foreign {
				owner.UID = "another-backup"
			}
			job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Namespace: b.Namespace, Name: fmt.Sprintf("backup-%s-%s", b.Name, tt.previous), OwnerReferences: []metav1.OwnerReference{controller.GetBackupOwnerRef(owner)}}}
			job.Status.Failed = 1
			job.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobFailed, Status: corev1.ConditionFalse}}
			if tt.terminal != "" {
				job.Status.Conditions = []batchv1.JobCondition{{Type: tt.terminal, Status: corev1.ConditionTrue}}
			}
			if tt.deleting {
				now := metav1.Now()
				job.DeletionTimestamp = &now
			}
			h.createJob(job)
			// Keep the local Job cache empty, as it can be just after a creation.
			deps := *h.Deps
			deps.JobLister = batchlisters.NewJobLister(cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{}))
			bm := &backupManager{deps: &deps}
			err := bm.waitPreTaskDone(b)
			if tt.wait {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			_, err = h.Deps.KubeClientset.BatchV1().Jobs(b.Namespace).Get(context.Background(), job.Name, metav1.GetOptions{})
			require.NoError(t, err)
		})
	}
}

func TestLogCommandReuseAndCleanup(t *testing.T) {
	h := newHelper(t)
	t.Cleanup(h.Close)
	tc := backupReadinessCluster("clusters")
	require.NoError(t, tidbclustercontroller.NewTidbClusterConditionUpdater().Update(tc))
	h.createReadinessCluster(tc)
	b := backupForReadinessTest(tc, v1alpha1.BackupModeLog)
	b.Status.CommitTs = "100"
	b.Status.Phase = v1alpha1.BackupRunning
	b.Spec.LogSubcommand = v1alpha1.LogStartCommand
	b.Spec.LogTruncateUntil = "300"
	b.Status.LogSuccessTruncateUntil = "200"
	b.Status.LogSubCommandStatuses = map[v1alpha1.LogSubCommandType]v1alpha1.LogSubCommandStatus{
		v1alpha1.LogTruncateCommand: {Command: v1alpha1.LogTruncateCommand, Phase: v1alpha1.BackupComplete, LogTruncatingUntil: "200"},
	}
	bm := NewBackupManager(h.Deps)
	h.createBackup(b)
	old := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: b.GetBackupJobName(), Namespace: b.Namespace, UID: "first", OwnerReferences: []metav1.OwnerReference{controller.GetBackupOwnerRef(b)}},
		Status: batchv1.JobStatus{Conditions: []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}}}}
	h.createJob(old)
	jobs := h.Deps.KubeClientset.BatchV1().Jobs(b.Namespace)
	ctx := context.Background()
	err := bm.Sync(b.DeepCopy())
	require.True(t, controller.IsRequeueError(err), "must retry even if the Job deletion event is lost: %v", err)
	_, err = jobs.Get(ctx, old.Name, metav1.GetOptions{})
	require.True(t, errors.IsNotFound(err))
	require.NoError(t, bm.Sync(b.DeepCopy()))
	next, err := jobs.Get(ctx, old.Name, metav1.GetOptions{})
	require.NoError(t, err)
	require.Contains(t, next.Spec.Template.Spec.Containers[0].Args, "--truncate-until=300")
}

func TestLogCommandStopIsTerminal(t *testing.T) {
	h := newHelper(t)
	t.Cleanup(h.Close)
	tc := backupReadinessCluster("clusters")
	require.NoError(t, tidbclustercontroller.NewTidbClusterConditionUpdater().Update(tc))
	h.createReadinessCluster(tc)
	b := backupForReadinessTest(tc, v1alpha1.BackupModeLog)
	b.Status.CommitTs = "100"
	b.Status.Phase = v1alpha1.BackupStopped
	b.Spec.LogSubcommand = v1alpha1.LogPauseCommand
	bm := NewBackupManager(h.Deps)
	h.createBackup(b)
	require.NoError(t, bm.Sync(b.DeepCopy()))
	list, err := h.Deps.KubeClientset.BatchV1().Jobs(b.Namespace).List(context.Background(), metav1.ListOptions{})
	require.NoError(t, err)
	require.Len(t, list.Items, 0)
}

func TestLogCommandDeleteWhilePausing(t *testing.T) {
	h := newHelper(t)
	t.Cleanup(h.Close)
	tc := backupReadinessCluster("clusters")
	require.NoError(t, tidbclustercontroller.NewTidbClusterConditionUpdater().Update(tc))
	h.createReadinessCluster(tc)
	b := backupForReadinessTest(tc, v1alpha1.BackupModeLog)
	b.Status.CommitTs = "100"
	b.Status.Phase = v1alpha1.BackupRunning
	b.Spec.LogSubcommand = v1alpha1.LogPauseCommand
	b.Spec.CleanPolicy = v1alpha1.CleanPolicyTypeRetain
	now := metav1.Now()
	b.DeletionTimestamp = &now
	h.createBackup(b)
	h.createJob(&batchv1.Job{ObjectMeta: metav1.ObjectMeta{Namespace: b.Namespace, Name: b.GetBackupJobName(), UID: "pending", OwnerReferences: []metav1.OwnerReference{controller.GetBackupOwnerRef(b)}}})
	cleaner := NewBackupCleaner(h.Deps, controller.NewRealBackupConditionUpdater(h.Deps.Clientset, h.Deps.BackupLister, h.Deps.Recorder))
	jobs := h.Deps.KubeClientset.BatchV1().Jobs(b.Namespace)
	ctx := context.Background()
	require.True(t, controller.IsRequeueError(cleaner.Clean(b)))
	_, err := jobs.Get(ctx, b.GetStopLogBackupJobName(), metav1.GetOptions{})
	require.True(t, errors.IsNotFound(err))
	_, err = jobs.Get(ctx, b.GetBackupJobName(), metav1.GetOptions{})
	require.True(t, errors.IsNotFound(err))
	require.True(t, controller.IsRequeueError(cleaner.Clean(b)))
	_, err = jobs.Get(ctx, b.GetStopLogBackupJobName(), metav1.GetOptions{})
	require.NoError(t, err)
}

func TestLogCommandKeepsScheduledCutoff(t *testing.T) {
	h := newHelper(t)
	t.Cleanup(h.Close)
	tc := backupReadinessCluster("clusters")
	b := backupForReadinessTest(tc, v1alpha1.BackupModeLog)
	b.Status.CommitTs = "100"
	b.Status.Phase = v1alpha1.BackupRunning
	b.Spec.LogSubcommand = v1alpha1.LogStartCommand
	b.Spec.LogTruncateUntil = "200"
	bm := NewBackupManager(h.Deps).(*backupManager)
	job, update, _, err := bm.makeBackupJob(b, tc)
	require.NoError(t, err)
	require.Contains(t, job.Spec.Template.Spec.Containers[0].Args, "--truncate-until=200")
	latest := b.DeepCopy()
	latest.Spec.LogTruncateUntil = "300"
	h.createBackup(latest)
	require.NoError(t, bm.UpdateStatus(b, &v1alpha1.BackupCondition{Command: v1alpha1.LogTruncateCommand, Type: v1alpha1.BackupScheduled, Status: corev1.ConditionTrue}, update))
	require.Equal(t, "300", b.Spec.LogTruncateUntil)
	require.Equal(t, "200", b.Status.LogSubCommandStatuses[v1alpha1.LogTruncateCommand].LogTruncatingUntil)
}
