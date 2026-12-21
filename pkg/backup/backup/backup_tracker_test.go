// Copyright 2025 PingCAP, Inc.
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
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pingcap/tidb-operator/pkg/apis/pingcap/v1alpha1"
	"github.com/pingcap/tidb-operator/pkg/client/clientset/versioned/fake"
	listers "github.com/pingcap/tidb-operator/pkg/client/listers/pingcap/v1alpha1"
	"github.com/pingcap/tidb-operator/pkg/controller"
	"github.com/pingcap/tidb-operator/pkg/pdapi"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clienttesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/cache"
)

func TestQueryAllLogBackupKeys(t *testing.T) {
	bt := &backupTracker{}

	t.Run("all keys exist", func(t *testing.T) {
		// Create mock etcd client
		mockClient := &mockPDEtcdClient{
			getResponse: map[string][]*pdapi.KeyValue{
				"/tidb/br-stream/checkpoint/test-backup": {
					{Value: encodeUint64(123456789)},
				},
				"/tidb/br-stream/info/test-backup": {
					{Value: []byte("info")},
				},
				"/tidb/br-stream/pause/test-backup": {
					{Value: []byte("")}, // V1 pause format (manual)
				},
				"/tidb/br-stream/last-error/test-backup": {},
			},
		}

		// Test batch query
		state, err := bt.queryAllLogBackupKeys(mockClient, "test-backup")
		if err != nil {
			t.Fatalf("queryAllLogBackupKeys failed: %v", err)
		}

		// Verify results
		if state.CheckpointTS != 123456789 {
			t.Errorf("expected CheckpointTS 123456789, got %d", state.CheckpointTS)
		}

		if !state.InfoExists {
			t.Error("expected InfoExists to be true")
		}

		if !state.IsPaused {
			t.Error("expected IsPaused to be true")
		}

		if state.PauseReason != "manual" {
			t.Errorf("expected PauseReason 'manual', got %s", state.PauseReason)
		}

		if state.KernelState != LogBackupKernelPaused {
			t.Errorf("expected KernelState paused, got %s", state.KernelState)
		}
	})

	t.Run("no keys exist", func(t *testing.T) {
		// All keys return empty
		mockClient := &mockPDEtcdClient{
			getResponse: map[string][]*pdapi.KeyValue{
				"/tidb/br-stream/checkpoint/test-backup": {},
				"/tidb/br-stream/info/test-backup":       {},
				"/tidb/br-stream/pause/test-backup":      {},
				"/tidb/br-stream/last-error/test-backup": {},
			},
		}

		state, err := bt.queryAllLogBackupKeys(mockClient, "test-backup")
		if err != nil {
			t.Fatalf("queryAllLogBackupKeys failed: %v", err)
		}

		// Verify defaults
		if state.CheckpointTS != 0 {
			t.Errorf("expected CheckpointTS 0, got %d", state.CheckpointTS)
		}

		if state.InfoExists {
			t.Error("expected InfoExists to be false")
		}

		if state.IsPaused {
			t.Error("expected IsPaused to be false")
		}

		if state.PauseReason != "" {
			t.Errorf("expected empty PauseReason, got %s", state.PauseReason)
		}

		if state.KernelState != LogBackupKernelRunning {
			t.Errorf("expected KernelState running, got %s", state.KernelState)
		}
	})

	t.Run("partial keys missing", func(t *testing.T) {
		// Only checkpoint and info exist
		mockClient := &mockPDEtcdClient{
			getResponse: map[string][]*pdapi.KeyValue{
				"/tidb/br-stream/checkpoint/test-backup": {
					{Value: encodeUint64(999999)},
				},
				"/tidb/br-stream/info/test-backup": {
					{Value: []byte("info")},
				},
				"/tidb/br-stream/pause/test-backup":      {},
				"/tidb/br-stream/last-error/test-backup": {},
			},
		}

		state, err := bt.queryAllLogBackupKeys(mockClient, "test-backup")
		if err != nil {
			t.Fatalf("queryAllLogBackupKeys failed: %v", err)
		}

		if state.CheckpointTS != 999999 {
			t.Errorf("expected CheckpointTS 999999, got %d", state.CheckpointTS)
		}

		if !state.InfoExists {
			t.Error("expected InfoExists to be true")
		}

		if state.IsPaused {
			t.Error("expected IsPaused to be false when pause key missing")
		}

		if state.KernelState != LogBackupKernelRunning {
			t.Errorf("expected KernelState running when not paused, got %s", state.KernelState)
		}
	})

	t.Run("checkpoint zero value", func(t *testing.T) {
		mockClient := &mockPDEtcdClient{
			getResponse: map[string][]*pdapi.KeyValue{
				"/tidb/br-stream/checkpoint/test-backup": {
					{Value: encodeUint64(0)},
				},
				"/tidb/br-stream/info/test-backup": {
					{Value: []byte("info")},
				},
			},
		}

		state, err := bt.queryAllLogBackupKeys(mockClient, "test-backup")
		if err != nil {
			t.Fatalf("queryAllLogBackupKeys failed: %v", err)
		}

		if state.CheckpointTS != 0 {
			t.Errorf("expected CheckpointTS 0, got %d", state.CheckpointTS)
		}
	})

	t.Run("checkpoint max value", func(t *testing.T) {
		maxUint64 := uint64(^uint64(0))
		mockClient := &mockPDEtcdClient{
			getResponse: map[string][]*pdapi.KeyValue{
				"/tidb/br-stream/checkpoint/test-backup": {
					{Value: encodeUint64(maxUint64)},
				},
			},
		}

		state, err := bt.queryAllLogBackupKeys(mockClient, "test-backup")
		if err != nil {
			t.Fatalf("queryAllLogBackupKeys failed: %v", err)
		}

		if state.CheckpointTS != maxUint64 {
			t.Errorf("expected CheckpointTS %d, got %d", maxUint64, state.CheckpointTS)
		}
	})

	t.Run("invalid checkpoint data", func(t *testing.T) {
		mockClient := &mockPDEtcdClient{
			getResponse: map[string][]*pdapi.KeyValue{
				"/tidb/br-stream/checkpoint/test-backup": {
					{Value: []byte("invalid")}, // Not 8 bytes
				},
			},
		}

		state, err := bt.queryAllLogBackupKeys(mockClient, "test-backup")
		if err != nil {
			t.Fatalf("queryAllLogBackupKeys failed: %v", err)
		}

		// Should handle gracefully, checkpoint stays 0
		if state.CheckpointTS != 0 {
			t.Errorf("expected CheckpointTS 0 for invalid data, got %d", state.CheckpointTS)
		}
	})

	t.Run("concurrent queries simulation", func(t *testing.T) {
		// Track query order to verify concurrency
		var queriedKeys []string
		var mu sync.Mutex

		mockClient := &mockPDEtcdClientWithTracking{
			getResponse: map[string][]*pdapi.KeyValue{
				"/tidb/br-stream/checkpoint/test-backup": {
					{Value: encodeUint64(123)},
				},
				"/tidb/br-stream/info/test-backup": {
					{Value: []byte("info")},
				},
				"/tidb/br-stream/pause/test-backup":      {},
				"/tidb/br-stream/last-error/test-backup": {},
			},
			onGet: func(key string) {
				mu.Lock()
				queriedKeys = append(queriedKeys, key)
				mu.Unlock()
				// Simulate some processing time
				time.Sleep(10 * time.Millisecond)
			},
		}

		state, err := bt.queryAllLogBackupKeys(mockClient, "test-backup")
		if err != nil {
			t.Fatalf("queryAllLogBackupKeys failed: %v", err)
		}

		// Verify all keys were queried
		if len(queriedKeys) != 4 {
			t.Errorf("expected 4 queries, got %d", len(queriedKeys))
		}

		// Verify state is correct despite concurrent queries
		if state.CheckpointTS != 123 {
			t.Errorf("expected CheckpointTS 123, got %d", state.CheckpointTS)
		}

		if !state.InfoExists {
			t.Error("expected InfoExists to be true")
		}
	})
}

func TestQueryAllLogBackupKeysReturnsErrorWhenInfoQueryFails(t *testing.T) {
	bt := &backupTracker{}
	mockClient := &mockPDEtcdClient{
		getResponse: map[string][]*pdapi.KeyValue{
			"/tidb/br-stream/checkpoint/test-backup": {
				{Value: encodeUint64(123)},
			},
			"/tidb/br-stream/pause/test-backup":      {},
			"/tidb/br-stream/last-error/test-backup": {},
		},
		getErrors: map[string]error{
			"/tidb/br-stream/info/test-backup": errors.New("pd etcd unavailable"),
		},
	}

	state, err := bt.queryAllLogBackupKeys(mockClient, "test-backup")
	if err == nil {
		t.Fatal("expected info key query error, got nil")
	}
	if state != nil {
		t.Fatalf("expected no state on info key query error, got %#v", state)
	}
}

func TestQueryAllLogBackupKeysReturnsPartialStateWhenPauseQueryFails(t *testing.T) {
	bt := &backupTracker{}
	mockClient := &mockPDEtcdClient{
		getResponse: map[string][]*pdapi.KeyValue{
			"/tidb/br-stream/checkpoint/test-backup": {
				{Value: encodeUint64(123)},
			},
			"/tidb/br-stream/info/test-backup": {
				{Value: []byte("info")},
			},
			"/tidb/br-stream/last-error/test-backup": {},
		},
		getErrors: map[string]error{
			"/tidb/br-stream/pause/test-backup": errors.New("pd etcd unavailable"),
		},
	}

	state, err := bt.queryAllLogBackupKeys(mockClient, "test-backup")
	if err != nil {
		t.Fatalf("expected pause key query failure to return partial state, got error %v", err)
	}
	if state == nil {
		t.Fatal("expected partial state on pause key query error, got nil")
	}
	if !state.InfoExists {
		t.Error("expected InfoExists to be true from successful info query")
	}
	if state.CheckpointTS != 123 {
		t.Errorf("expected CheckpointTS 123 from successful checkpoint query, got %d", state.CheckpointTS)
	}
	if !errors.Is(state.QueryError, errLogBackupPauseKeyQueryFailed) {
		t.Fatalf("expected pause query error in partial state, got %v", state.QueryError)
	}
	if state.KernelState != "" {
		t.Fatalf("expected no kernel state when pause state is unknown, got %s", state.KernelState)
	}
}

func TestPauseQueryFailureSkipsKernelSyncButKeepsCheckpointUpdate(t *testing.T) {
	queryErr := errors.New("pd etcd unavailable")
	backup := &v1alpha1.Backup{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-backup",
			Namespace: "default",
		},
		Spec: v1alpha1.BackupSpec{
			Mode:          v1alpha1.BackupModeLog,
			LogSubcommand: v1alpha1.LogStartCommand,
		},
		Status: v1alpha1.BackupStatus{
			Phase: v1alpha1.BackupRunning,
		},
	}

	t.Run("sync skips kernel state update", func(t *testing.T) {
		bt := &backupTracker{
			logBackups: make(map[string]*trackDepends),
		}

		logkey := genLogBackupKey("default", "test-backup")
		bt.logBackups[logkey] = &trackDepends{
			tc: &v1alpha1.TidbCluster{},
			etcdClient: &mockPDEtcdClient{
				getResponse: map[string][]*pdapi.KeyValue{
					"/tidb/br-stream/info/test-backup": {
						{Value: []byte("info")},
					},
					"/tidb/br-stream/checkpoint/test-backup": {
						{Value: encodeUint64(123)},
					},
				},
				getErrors: map[string]error{
					"/tidb/br-stream/pause/test-backup": queryErr,
				},
			},
		}

		var updatedCondition *v1alpha1.BackupCondition
		bt.statusUpdater = &mockStatusUpdater{
			updateFunc: func(backup *v1alpha1.Backup, condition *v1alpha1.BackupCondition, status *controller.BackupUpdateStatus) error {
				updatedCondition = condition
				return nil
			},
		}

		canSkip, err := bt.SyncLogBackupState(backup)
		if err != nil {
			t.Fatalf("expected pause query failure to skip sync without error, got %v", err)
		}
		if !canSkip {
			t.Error("expected sync to skip when pause state is unknown")
		}
		if updatedCondition != nil {
			t.Fatalf("expected no status update for pause query failure, got %#v", updatedCondition)
		}

		dep := bt.logBackups[logkey]
		dep.mutex.RLock()
		failureStart := dep.stateQueryFailureStartTime
		dep.mutex.RUnlock()
		if !failureStart.IsZero() {
			t.Fatalf("expected pause query failure not to start failure countdown, got %v", failureStart)
		}
	})

	t.Run("refresh keeps checkpoint update", func(t *testing.T) {
		bt := &backupTracker{}
		dep := &trackDepends{
			tc: &v1alpha1.TidbCluster{},
			etcdClient: &mockPDEtcdClient{
				getResponse: map[string][]*pdapi.KeyValue{
					"/tidb/br-stream/info/test-backup": {
						{Value: []byte("info")},
					},
					"/tidb/br-stream/checkpoint/test-backup": {
						{Value: encodeUint64(123)},
					},
					"/tidb/br-stream/last-error/test-backup": {},
				},
				getErrors: map[string]error{
					"/tidb/br-stream/pause/test-backup": queryErr,
				},
			},
		}

		var updatedStatus *controller.BackupUpdateStatus
		bt.statusUpdater = &mockStatusUpdater{
			updateFunc: func(backup *v1alpha1.Backup, condition *v1alpha1.BackupCondition, status *controller.BackupUpdateStatus) error {
				updatedStatus = status
				return nil
			},
		}

		bt.doRefreshLogBackupState(backup, dep)
		if updatedStatus == nil || updatedStatus.LogCheckpointTs == nil {
			t.Fatal("expected checkpoint status update")
		}
		if *updatedStatus.LogCheckpointTs != "123" {
			t.Errorf("expected checkpoint 123, got %s", *updatedStatus.LogCheckpointTs)
		}
	})
}

func TestGetLogBackupKernelState(t *testing.T) {
	tests := []struct {
		paused   bool
		expected LogBackupKernelState
	}{
		{true, LogBackupKernelPaused},
		{false, LogBackupKernelRunning},
	}

	for _, tt := range tests {
		result := getLogBackupKernelState(tt.paused)
		if result != tt.expected {
			t.Errorf("getLogBackupKernelState(%v) = %s, want %s", tt.paused, result, tt.expected)
		}
	}
}

func TestSyncLogBackupStateReportsPersistentQueryFailureWithRetryAndLatch(t *testing.T) {
	queryErr := errors.New("pd etcd unavailable")
	bt := &backupTracker{
		logBackups: make(map[string]*trackDepends),
	}

	backup := &v1alpha1.Backup{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-backup",
			Namespace: "default",
		},
		Spec: v1alpha1.BackupSpec{
			Mode:          v1alpha1.BackupModeLog,
			LogSubcommand: v1alpha1.LogStartCommand,
		},
		Status: v1alpha1.BackupStatus{
			Phase: v1alpha1.BackupRunning,
		},
	}

	logkey := genLogBackupKey("default", "test-backup")
	bt.logBackups[logkey] = &trackDepends{
		tc: &v1alpha1.TidbCluster{},
		etcdClient: &mockPDEtcdClient{
			getErrors: map[string]error{
				"/tidb/br-stream/info/test-backup": queryErr,
			},
		},
		stateQueryFailureStartTime: time.Now().Add(-logBackupStateQueryFailureGracePeriod - time.Minute),
	}

	var updatedCondition *v1alpha1.BackupCondition
	updateCalls := 0
	bt.statusUpdater = &mockStatusUpdater{
		updateFunc: func(backup *v1alpha1.Backup, condition *v1alpha1.BackupCondition, status *controller.BackupUpdateStatus) error {
			updateCalls++
			if updateCalls == 1 {
				return errors.New("update status failed")
			}
			updatedCondition = condition
			return nil
		},
	}

	for i := 0; i < 2; i++ {
		canSkip, err := bt.SyncLogBackupState(backup)
		if err == nil {
			t.Fatal("expected query failure error, got nil")
		}
		if canSkip {
			t.Error("expected sync not to skip when query failure is confirmed")
		}
	}
	if updateCalls != 2 {
		t.Fatalf("expected failed status update to be retried, got %d calls", updateCalls)
	}
	if updatedCondition == nil {
		t.Fatal("expected successful retry to update status")
	}
	if updatedCondition.Type != v1alpha1.BackupFailed {
		t.Errorf("expected condition type %s, got %s", v1alpha1.BackupFailed, updatedCondition.Type)
	}
	if updatedCondition.Reason != "LogBackupStateQueryFailed" {
		t.Errorf("expected reason LogBackupStateQueryFailed, got %s", updatedCondition.Reason)
	}

	canSkip, err := bt.SyncLogBackupState(backup)
	if err == nil {
		t.Fatal("expected query failure error, got nil")
	}
	if canSkip {
		t.Error("expected sync not to skip when query failure is confirmed")
	}
	if updateCalls != 2 {
		t.Fatalf("expected successful query failure report to be latched, got %d calls", updateCalls)
	}
}

func TestRefreshLogBackupStateClearsQueryFailureReportAfterSuccessfulQuery(t *testing.T) {
	bt := &backupTracker{
		logBackups: make(map[string]*trackDepends),
	}

	backup := &v1alpha1.Backup{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-backup",
			Namespace: "default",
		},
		Spec: v1alpha1.BackupSpec{
			Mode: v1alpha1.BackupModeLog,
		},
	}

	logkey := genLogBackupKey("default", "test-backup")
	bt.logBackups[logkey] = &trackDepends{
		tc: &v1alpha1.TidbCluster{},
		etcdClient: &mockPDEtcdClient{
			getResponse: map[string][]*pdapi.KeyValue{
				"/tidb/br-stream/info/test-backup": {
					{Value: []byte("info")},
				},
				"/tidb/br-stream/checkpoint/test-backup": {
					{Value: encodeUint64(123)},
				},
				"/tidb/br-stream/pause/test-backup":      {},
				"/tidb/br-stream/last-error/test-backup": {},
			},
		},
		stateQueryFailureStartTime: time.Now().Add(-logBackupStateQueryFailureGracePeriod - time.Minute),
		stateQueryFailureReported:  true,
	}

	if _, err := bt.RefreshLogBackupState(backup); err != nil {
		t.Fatalf("RefreshLogBackupState failed: %v", err)
	}

	dep := bt.logBackups[logkey]
	dep.mutex.RLock()
	failureStart := dep.stateQueryFailureStartTime
	failureReported := dep.stateQueryFailureReported
	dep.mutex.RUnlock()
	if !failureStart.IsZero() {
		t.Fatalf("expected successful query to clear failure start time, got %v", failureStart)
	}
	if failureReported {
		t.Fatal("expected successful query to clear failure reported latch")
	}
}

func TestSyncLogBackupStateStartsQueryFailureCountdownBeforeGracePeriod(t *testing.T) {
	queryErr := errors.New("pd etcd unavailable")
	bt := &backupTracker{
		logBackups: make(map[string]*trackDepends),
	}

	backup := &v1alpha1.Backup{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-backup",
			Namespace: "default",
		},
		Spec: v1alpha1.BackupSpec{
			Mode:          v1alpha1.BackupModeLog,
			LogSubcommand: v1alpha1.LogStartCommand,
		},
		Status: v1alpha1.BackupStatus{
			Phase: v1alpha1.BackupRunning,
		},
	}

	logkey := genLogBackupKey("default", "test-backup")
	bt.logBackups[logkey] = &trackDepends{
		tc: &v1alpha1.TidbCluster{},
		etcdClient: &mockPDEtcdClient{
			getErrors: map[string]error{
				"/tidb/br-stream/info/test-backup": queryErr,
			},
		},
	}

	var updatedCondition *v1alpha1.BackupCondition
	bt.statusUpdater = &mockStatusUpdater{
		updateFunc: func(backup *v1alpha1.Backup, condition *v1alpha1.BackupCondition, status *controller.BackupUpdateStatus) error {
			updatedCondition = condition
			return nil
		},
	}

	canSkip, err := bt.SyncLogBackupState(backup)
	if err == nil {
		t.Fatal("expected query failure error, got nil")
	}
	if canSkip {
		t.Error("expected sync not to skip when query fails")
	}
	if updatedCondition != nil {
		t.Fatalf("expected no status update before grace period, got %#v", updatedCondition)
	}

	dep := bt.logBackups[logkey]
	dep.mutex.RLock()
	failureStart := dep.stateQueryFailureStartTime
	dep.mutex.RUnlock()
	if failureStart.IsZero() {
		t.Fatal("expected query failure countdown to start")
	}
}

func TestLogBackupStateQueryFailureGracePeriodUsesAnnotation(t *testing.T) {
	backup := &v1alpha1.Backup{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-backup",
			Namespace: "default",
			Annotations: map[string]string{
				v1alpha1.AnnoKeyLogBackupStateQueryFailureGracePeriod: "30m",
			},
		},
	}

	gracePeriod := getLogBackupStateQueryFailureGracePeriod(backup)
	if gracePeriod != 30*time.Minute {
		t.Fatalf("expected annotation grace period 30m, got %s", gracePeriod)
	}
}

func TestSyncLogBackupStateUsesAnnotatedQueryFailureGracePeriod(t *testing.T) {
	queryErr := errors.New("pd etcd unavailable")
	bt := &backupTracker{
		logBackups: make(map[string]*trackDepends),
	}

	backup := &v1alpha1.Backup{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-backup",
			Namespace: "default",
			Annotations: map[string]string{
				v1alpha1.AnnoKeyLogBackupStateQueryFailureGracePeriod: "336h",
			},
		},
		Spec: v1alpha1.BackupSpec{
			Mode:          v1alpha1.BackupModeLog,
			LogSubcommand: v1alpha1.LogStartCommand,
		},
		Status: v1alpha1.BackupStatus{
			Phase: v1alpha1.BackupRunning,
		},
	}

	logkey := genLogBackupKey("default", "test-backup")
	bt.logBackups[logkey] = &trackDepends{
		tc: &v1alpha1.TidbCluster{},
		etcdClient: &mockPDEtcdClient{
			getErrors: map[string]error{
				"/tidb/br-stream/info/test-backup": queryErr,
			},
		},
		stateQueryFailureStartTime: time.Now().Add(-logBackupStateQueryFailureGracePeriod - time.Hour),
	}

	var updatedCondition *v1alpha1.BackupCondition
	bt.statusUpdater = &mockStatusUpdater{
		updateFunc: func(backup *v1alpha1.Backup, condition *v1alpha1.BackupCondition, status *controller.BackupUpdateStatus) error {
			updatedCondition = condition
			return nil
		},
	}

	canSkip, err := bt.SyncLogBackupState(backup)
	if err == nil {
		t.Fatal("expected query failure error, got nil")
	}
	if canSkip {
		t.Error("expected sync not to skip when query fails")
	}
	if updatedCondition != nil {
		t.Fatalf("expected no status update before annotated grace period, got %#v", updatedCondition)
	}
}

func TestSyncLogBackupStateMarksInfoMissingAsTaskNotFound(t *testing.T) {
	bt := &backupTracker{
		logBackups: make(map[string]*trackDepends),
	}

	backup := &v1alpha1.Backup{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-backup",
			Namespace: "default",
		},
		Spec: v1alpha1.BackupSpec{
			Mode:          v1alpha1.BackupModeLog,
			LogSubcommand: v1alpha1.LogStartCommand,
		},
		Status: v1alpha1.BackupStatus{
			Phase: v1alpha1.BackupRunning,
		},
	}

	logkey := genLogBackupKey("default", "test-backup")
	bt.logBackups[logkey] = &trackDepends{
		tc: &v1alpha1.TidbCluster{},
		state: &LogBackupState{
			InfoExists:  false,
			KernelState: LogBackupKernelRunning,
		},
		lastRefresh: time.Now(),
	}

	var updatedCondition *v1alpha1.BackupCondition
	bt.statusUpdater = &mockStatusUpdater{
		updateFunc: func(backup *v1alpha1.Backup, condition *v1alpha1.BackupCondition, status *controller.BackupUpdateStatus) error {
			updatedCondition = condition
			return nil
		},
	}

	canSkip, err := bt.SyncLogBackupState(backup)
	if err == nil {
		t.Fatal("expected task not found error, got nil")
	}
	if canSkip {
		t.Error("expected sync not to skip when task is missing")
	}
	if updatedCondition == nil {
		t.Fatal("expected status update for missing info key")
	}
	if updatedCondition.Reason != "LogBackupTaskNotFound" {
		t.Errorf("expected reason LogBackupTaskNotFound, got %s", updatedCondition.Reason)
	}
}

func TestDoRefreshLogBackupStateRecordsEtcdClientFailure(t *testing.T) {
	queryErr := errors.New("pd etcd unavailable")
	bt := &backupTracker{
		deps: &controller.Dependencies{
			Controls: controller.Controls{
				PDControl: &mockPDControl{
					getPDEtcdClientErr: queryErr,
				},
			},
		},
	}

	backup := &v1alpha1.Backup{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-backup",
			Namespace: "default",
		},
		Spec: v1alpha1.BackupSpec{
			Mode:          v1alpha1.BackupModeLog,
			LogSubcommand: v1alpha1.LogStartCommand,
		},
		Status: v1alpha1.BackupStatus{
			Phase: v1alpha1.BackupRunning,
		},
	}

	dep := &trackDepends{
		tc: &v1alpha1.TidbCluster{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "tc",
				Namespace: "default",
			},
		},
	}

	var updatedCondition *v1alpha1.BackupCondition
	bt.statusUpdater = &mockStatusUpdater{
		updateFunc: func(backup *v1alpha1.Backup, condition *v1alpha1.BackupCondition, status *controller.BackupUpdateStatus) error {
			updatedCondition = condition
			return nil
		},
	}

	bt.doRefreshLogBackupState(backup, dep)
	if updatedCondition != nil {
		t.Fatalf("expected no status update before grace period, got %#v", updatedCondition)
	}

	dep.mutex.RLock()
	failureStart := dep.stateQueryFailureStartTime
	dep.mutex.RUnlock()
	if failureStart.IsZero() {
		t.Fatal("expected etcd client failure to start query failure countdown")
	}
}

func TestIsCommandConsistentWithKernelState(t *testing.T) {
	tests := []struct {
		command     v1alpha1.LogSubCommandType
		kernelState LogBackupKernelState
		expected    bool
	}{
		{v1alpha1.LogStartCommand, LogBackupKernelRunning, true},
		{v1alpha1.LogResumeCommand, LogBackupKernelRunning, true},
		{v1alpha1.LogPauseCommand, LogBackupKernelPaused, true},
		{v1alpha1.LogStartCommand, LogBackupKernelPaused, false},
		{v1alpha1.LogPauseCommand, LogBackupKernelRunning, false},
	}

	for _, tt := range tests {
		result := isCommandConsistentWithKernelState(tt.command, tt.kernelState)
		if result != tt.expected {
			t.Errorf("isCommandConsistentWithKernelState(%s, %s) = %v, want %v",
				tt.command, tt.kernelState, result, tt.expected)
		}
	}
}

func TestParsePauseReason(t *testing.T) {
	bt := &backupTracker{}

	tests := []struct {
		name     string
		rawData  []byte
		expected string
	}{
		{
			name:     "V1 manual pause (empty data)",
			rawData:  []byte(""),
			expected: "manual",
		},
		{
			name: "V2 manual pause",
			rawData: func() []byte {
				pauseInfo := PauseV2Info{
					Severity:         SeverityManual,
					OperatorHostName: "test-host",
					OperatorPID:      1234,
					OperationTime:    time.Now(),
				}
				data, _ := json.Marshal(pauseInfo)
				return data
			}(),
			expected: "manual",
		},
		{
			name: "V2 error pause with text/plain",
			rawData: func() []byte {
				pauseInfo := PauseV2Info{
					Severity:      SeverityError,
					PayloadType:   "text/plain",
					Payload:       []byte("Storage connection failed"),
					OperationTime: time.Now(),
				}
				data, _ := json.Marshal(pauseInfo)
				return data
			}(),
			expected: "Storage connection failed",
		},
		{
			name: "V2 error pause with text/plain charset",
			rawData: func() []byte {
				pauseInfo := PauseV2Info{
					Severity:      SeverityError,
					PayloadType:   "text/plain; charset=utf-8",
					Payload:       []byte("Disk full error"),
					OperationTime: time.Now(),
				}
				data, _ := json.Marshal(pauseInfo)
				return data
			}(),
			expected: "Disk full error",
		},
		{
			name: "V2 error pause with protobuf",
			rawData: func() []byte {
				// Create a StreamBackupError
				errorData := StreamBackupError{
					HappenAt:     uint64(time.Now().Unix() * 1000),
					ErrorCode:    "BR_001",
					ErrorMessage: "Failed to backup: disk full",
					StoreId:      5,
				}
				errorBytes, _ := json.Marshal(errorData)

				pauseInfo := PauseV2Info{
					Severity:      SeverityError,
					PayloadType:   "application/x-protobuf; messagetype=brpb.StreamBackupError",
					Payload:       errorBytes,
					OperationTime: time.Now(),
				}
				data, _ := json.Marshal(pauseInfo)
				return data
			}(),
			expected: "Paused by error(store 5): Failed to backup: disk full",
		},
		{
			name:     "V2 invalid JSON",
			rawData:  []byte("{invalid json}"),
			expected: "unknown",
		},
		{
			name: "V2 error with unsupported payload type",
			rawData: func() []byte {
				pauseInfo := PauseV2Info{
					Severity:      SeverityError,
					PayloadType:   "application/xml",
					Payload:       []byte("<error>test</error>"),
					OperationTime: time.Now(),
				}
				data, _ := json.Marshal(pauseInfo)
				return data
			}(),
			expected: "error",
		},
		{
			name: "V2 protobuf without messagetype",
			rawData: func() []byte {
				pauseInfo := PauseV2Info{
					Severity:      SeverityError,
					PayloadType:   "application/x-protobuf",
					Payload:       []byte("some data"),
					OperationTime: time.Now(),
				}
				data, _ := json.Marshal(pauseInfo)
				return data
			}(),
			expected: "error",
		},
		{
			name: "V2 protobuf with wrong messagetype",
			rawData: func() []byte {
				pauseInfo := PauseV2Info{
					Severity:      SeverityError,
					PayloadType:   "application/x-protobuf; messagetype=other.Type",
					Payload:       []byte("some data"),
					OperationTime: time.Now(),
				}
				data, _ := json.Marshal(pauseInfo)
				return data
			}(),
			expected: "error",
		},
		{
			name: "V2 protobuf with invalid error data",
			rawData: func() []byte {
				pauseInfo := PauseV2Info{
					Severity:      SeverityError,
					PayloadType:   "application/x-protobuf; messagetype=brpb.StreamBackupError",
					Payload:       []byte("invalid protobuf data"),
					OperationTime: time.Now(),
				}
				data, _ := json.Marshal(pauseInfo)
				return data
			}(),
			expected: "error",
		},
		{
			name: "V2 error with empty payload",
			rawData: func() []byte {
				pauseInfo := PauseV2Info{
					Severity:      SeverityError,
					PayloadType:   "text/plain",
					Payload:       []byte(""),
					OperationTime: time.Now(),
				}
				data, _ := json.Marshal(pauseInfo)
				return data
			}(),
			expected: "",
		},
		{
			name: "V2 error with invalid mime type",
			rawData: func() []byte {
				pauseInfo := PauseV2Info{
					Severity:      SeverityError,
					PayloadType:   "not a valid mime type",
					Payload:       []byte("test"),
					OperationTime: time.Now(),
				}
				data, _ := json.Marshal(pauseInfo)
				return data
			}(),
			expected: "error",
		},
		{
			name: "V2 unknown severity",
			rawData: func() []byte {
				pauseInfo := PauseV2Info{
					Severity:      "UNKNOWN",
					PayloadType:   "text/plain",
					Payload:       []byte("test message"),
					OperationTime: time.Now(),
				}
				data, _ := json.Marshal(pauseInfo)
				return data
			}(),
			expected: "test message",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := bt.parsePauseReason(tt.rawData)
			if result != tt.expected {
				t.Errorf("expected %q, got %q", tt.expected, result)
			}
		})
	}
}

type mockPDEtcdClient struct {
	getCalls    int32
	getResponse map[string][]*pdapi.KeyValue
	getErrors   map[string]error
	getError    error
}

func (m *mockPDEtcdClient) Get(key string, recursive bool) ([]*pdapi.KeyValue, error) {
	atomic.AddInt32(&m.getCalls, 1)
	if err, exists := m.getErrors[key]; exists {
		return nil, err
	}

	if m.getError != nil {
		return nil, m.getError
	}

	if kvs, exists := m.getResponse[key]; exists {
		return kvs, nil
	}

	return []*pdapi.KeyValue{}, nil
}

func (m *mockPDEtcdClient) PutKey(key, value string) error {
	return nil
}

func (m *mockPDEtcdClient) PutTTLKey(key, value string, ttl int64) error {
	return nil
}

func (m *mockPDEtcdClient) DeleteKey(key string) error {
	return nil
}

func (m *mockPDEtcdClient) Close() error {
	return nil
}

// encodeUint64 encodes uint64 to big endian bytes
func encodeUint64(val uint64) []byte {
	buf := make([]byte, 8)
	binary.BigEndian.PutUint64(buf, val)
	return buf
}

// mockPDEtcdClientWithTracking is a mock client that tracks Get calls
type mockPDEtcdClientWithTracking struct {
	getResponse map[string][]*pdapi.KeyValue
	getError    error
	onGet       func(key string)
}

func (m *mockPDEtcdClientWithTracking) Get(key string, recursive bool) ([]*pdapi.KeyValue, error) {
	if m.onGet != nil {
		m.onGet(key)
	}

	if m.getError != nil {
		return nil, m.getError
	}

	if kvs, exists := m.getResponse[key]; exists {
		return kvs, nil
	}

	return []*pdapi.KeyValue{}, nil
}

func (m *mockPDEtcdClientWithTracking) PutKey(key, value string) error {
	return nil
}

func (m *mockPDEtcdClientWithTracking) PutTTLKey(key, value string, ttl int64) error {
	return nil
}

func (m *mockPDEtcdClientWithTracking) DeleteKey(key string) error {
	return nil
}

func (m *mockPDEtcdClientWithTracking) Close() error {
	return nil
}

func TestDoubleCheckInconsistencyMechanism(t *testing.T) {
	bt := &backupTracker{
		logBackups: make(map[string]*trackDepends),
	}

	// Create a test backup
	backup := &v1alpha1.Backup{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-backup",
			Namespace: "default",
		},
		Spec: v1alpha1.BackupSpec{
			Mode:          v1alpha1.BackupModeLog,
			LogSubcommand: v1alpha1.LogPauseCommand,
		},
		Status: v1alpha1.BackupStatus{
			Phase: v1alpha1.BackupPaused, // Command completed, status updated
		},
	}

	// Add dependency to tracker with pre-cached state to avoid etcd calls
	logkey := genLogBackupKey("default", "test-backup")
	bt.logBackups[logkey] = &trackDepends{
		tc: &v1alpha1.TidbCluster{}, // Mock TC to avoid nil pointer
		state: &LogBackupState{
			InfoExists:    true,
			IsPaused:      false, // Kernel state is still Running (old cache)
			KernelState:   LogBackupKernelRunning,
			LastQueryTime: time.Now(), // Fresh cache to avoid refresh
		},
		lastRefresh:           time.Now(), // Set fresh refresh time
		inconsistencyDetected: false,
	}

	// Mock statusUpdater that tracks calls
	updateCalls := 0
	mockStatusUpdater := &mockStatusUpdater{
		updateFunc: func(backup *v1alpha1.Backup, condition *v1alpha1.BackupCondition, status *controller.BackupUpdateStatus) error {
			updateCalls++
			return nil
		},
	}
	bt.statusUpdater = mockStatusUpdater

	// First call - should detect inconsistency but not correct
	canSkip, err := bt.SyncLogBackupState(backup)
	if err != nil {
		t.Fatalf("SyncLogBackupState failed: %v", err)
	}
	if !canSkip {
		t.Error("Expected to skip on first inconsistency detection")
	}
	if updateCalls != 0 {
		t.Errorf("Expected no status update on first detection, got %d calls", updateCalls)
	}

	// Check flag is set
	bt.operateLock.RLock()
	dep := bt.logBackups[logkey]
	bt.operateLock.RUnlock()
	if !dep.inconsistencyDetected {
		t.Error("Expected inconsistencyDetected to be true after first detection")
	}

	// Second call with same inconsistent state - should correct
	canSkip, err = bt.SyncLogBackupState(backup)
	if err != nil {
		t.Fatalf("SyncLogBackupState failed: %v", err)
	}
	if !canSkip {
		t.Error("Expected to skip after correction")
	}
	if updateCalls != 1 {
		t.Errorf("Expected 1 status update after correction, got %d calls", updateCalls)
	}

	// Check flag is cleared
	if dep.inconsistencyDetected {
		t.Error("Expected inconsistencyDetected to be false after correction")
	}
}

func TestDoubleCheckCacheDelayResolution(t *testing.T) {
	bt := &backupTracker{
		logBackups: make(map[string]*trackDepends),
	}

	backup := &v1alpha1.Backup{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-backup",
			Namespace: "default",
		},
		Spec: v1alpha1.BackupSpec{
			Mode:          v1alpha1.BackupModeLog,
			LogSubcommand: v1alpha1.LogPauseCommand,
		},
		Status: v1alpha1.BackupStatus{
			Phase: v1alpha1.BackupPaused, // Command completed, status updated
		},
	}

	// Add dependency with inconsistency flag already set
	logkey := genLogBackupKey("default", "test-backup")
	bt.logBackups[logkey] = &trackDepends{
		tc: &v1alpha1.TidbCluster{}, // Mock TC to avoid nil pointer
		state: &LogBackupState{
			InfoExists:    true,
			IsPaused:      true, // Cache refreshed, now consistent
			KernelState:   LogBackupKernelPaused,
			LastQueryTime: time.Now(), // Fresh cache to avoid refresh
		},
		lastRefresh:           time.Now(), // Set fresh refresh time
		inconsistencyDetected: true,       // Previously detected
	}

	updateCalls := 0
	mockStatusUpdater := &mockStatusUpdater{
		updateFunc: func(backup *v1alpha1.Backup, condition *v1alpha1.BackupCondition, status *controller.BackupUpdateStatus) error {
			updateCalls++
			return nil
		},
	}
	bt.statusUpdater = mockStatusUpdater

	// Call with consistent state - should resolve and clear flag
	canSkip, err := bt.SyncLogBackupState(backup)
	if err != nil {
		t.Fatalf("SyncLogBackupState failed: %v", err)
	}
	if !canSkip {
		t.Error("Expected to skip when state is consistent")
	}
	if updateCalls != 0 {
		t.Errorf("Expected no status update when resolving cache delay, got %d calls", updateCalls)
	}

	// Check flag is cleared
	bt.operateLock.RLock()
	dep := bt.logBackups[logkey]
	bt.operateLock.RUnlock()
	if dep.inconsistencyDetected {
		t.Error("Expected inconsistencyDetected to be false after resolution")
	}
}

type mockStatusUpdater struct {
	updateFunc func(backup *v1alpha1.Backup, condition *v1alpha1.BackupCondition, status *controller.BackupUpdateStatus) error
}

func (m *mockStatusUpdater) Update(backup *v1alpha1.Backup, condition *v1alpha1.BackupCondition, status *controller.BackupUpdateStatus) error {
	if m.updateFunc != nil {
		return m.updateFunc(backup, condition, status)
	}
	return nil
}

type mockPDControl struct {
	getPDEtcdClient    pdapi.PDEtcdClient
	getPDEtcdClientErr error
}

func (m *mockPDControl) GetPDClient(namespace pdapi.Namespace, tcName string, tlsEnabled bool, opts ...pdapi.Option) pdapi.PDClient {
	return nil
}

func (m *mockPDControl) GetPDEtcdClient(namespace pdapi.Namespace, tcName string, tlsEnabled bool, opts ...pdapi.Option) (pdapi.PDEtcdClient, error) {
	return m.getPDEtcdClient, m.getPDEtcdClientErr
}

func (m *mockPDControl) GetEndpoints(namespace pdapi.Namespace, tcName string, tlsEnabled bool, opts ...pdapi.Option) ([]string, *tls.Config, error) {
	return nil, nil, nil
}

func (m *mockPDControl) GetPDMSClient(namespace pdapi.Namespace, tcName, serviceName string, tlsEnabled bool, opts ...pdapi.Option) pdapi.PDMSClient {
	return nil
}

func TestTryParseCheckpoint(t *testing.T) {
	tests := []struct {
		name     string
		data     []byte
		expected uint64
	}{
		{
			name:     "valid 8-byte data",
			data:     encodeUint64(123456789),
			expected: 123456789,
		},
		{
			name:     "zero value",
			data:     encodeUint64(0),
			expected: 0,
		},
		{
			name:     "max uint64",
			data:     encodeUint64(^uint64(0)),
			expected: ^uint64(0),
		},
		{
			name:     "empty data",
			data:     []byte{},
			expected: 0,
		},
		{
			name:     "too short (7 bytes)",
			data:     []byte{1, 2, 3, 4, 5, 6, 7},
			expected: 0,
		},
		{
			name:     "too long (9 bytes)",
			data:     []byte{1, 2, 3, 4, 5, 6, 7, 8, 9},
			expected: 0,
		},
		{
			name:     "invalid string data",
			data:     []byte("invalid"),
			expected: 0,
		},
		{
			name:     "nil data",
			data:     nil,
			expected: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := tryParseCheckpoint(tt.data)
			if result != tt.expected {
				t.Errorf("tryParseCheckpoint(%v) = %d, want %d", tt.data, result, tt.expected)
			}
		})
	}
}

func TestDoubleCheckCommandChangeReset(t *testing.T) {
	bt := &backupTracker{
		logBackups: make(map[string]*trackDepends),
	}

	// Create a test backup with initial pause command
	backup := &v1alpha1.Backup{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-backup",
			Namespace: "default",
		},
		Spec: v1alpha1.BackupSpec{
			Mode:          v1alpha1.BackupModeLog,
			LogSubcommand: v1alpha1.LogPauseCommand,
		},
	}

	// Add dependency with cache showing running state (inconsistent with pause)
	logkey := genLogBackupKey("default", "test-backup")
	bt.logBackups[logkey] = &trackDepends{
		tc: &v1alpha1.TidbCluster{},
		state: &LogBackupState{
			InfoExists:    true,
			IsPaused:      false,
			KernelState:   LogBackupKernelRunning,
			LastQueryTime: time.Now(),
		},
		lastRefresh:           time.Now(),
		inconsistencyDetected: false,
		lastCommand:           "", // No previous command
	}

	updateCalls := 0
	mockStatusUpdater := &mockStatusUpdater{
		updateFunc: func(backup *v1alpha1.Backup, condition *v1alpha1.BackupCondition, status *controller.BackupUpdateStatus) error {
			updateCalls++
			return nil
		},
	}
	bt.statusUpdater = mockStatusUpdater

	// First call with pause command - should detect inconsistency
	canSkip, err := bt.SyncLogBackupState(backup)
	if err != nil {
		t.Fatalf("SyncLogBackupState failed: %v", err)
	}
	if !canSkip {
		t.Error("Expected to skip on first inconsistency detection")
	}
	if updateCalls != 0 {
		t.Errorf("Expected no status update on first detection, got %d calls", updateCalls)
	}

	// Check flag is set and command is recorded
	bt.operateLock.RLock()
	dep := bt.logBackups[logkey]
	bt.operateLock.RUnlock()
	if !dep.inconsistencyDetected {
		t.Error("Expected inconsistencyDetected to be true")
	}
	if dep.lastCommand != v1alpha1.LogPauseCommand {
		t.Errorf("Expected lastCommand to be %s, got %s", v1alpha1.LogPauseCommand, dep.lastCommand)
	}

	// Change command to resume (by setting start command but making backup appear paused)
	backup.Spec.LogSubcommand = v1alpha1.LogStartCommand
	backup.Status.Phase = v1alpha1.BackupPaused // This will make ParseLogBackupSubcommand return LogResumeCommand
	// Update state to show paused (still inconsistent with resume)
	dep.state = &LogBackupState{
		InfoExists:    true,
		IsPaused:      true,
		KernelState:   LogBackupKernelPaused,
		LastQueryTime: time.Now(),
	}
	dep.lastRefresh = time.Now()

	// Second call with resume command - should reset flag due to command change
	canSkip, err = bt.SyncLogBackupState(backup)
	if err != nil {
		t.Fatalf("SyncLogBackupState failed: %v", err)
	}
	if !canSkip {
		t.Error("Expected to skip on first inconsistency detection for new command")
	}
	if updateCalls != 0 {
		t.Errorf("Expected no status update on first detection of new command, got %d calls", updateCalls)
	}

	// Check that flag was reset and new command is recorded
	if !dep.inconsistencyDetected {
		t.Error("Expected inconsistencyDetected to be true for new command")
	}
	if dep.lastCommand != v1alpha1.LogResumeCommand {
		t.Errorf("Expected lastCommand to be %s, got %s", v1alpha1.LogResumeCommand, dep.lastCommand)
	}

	// Third call with same resume command - should now correct as second detection
	canSkip, err = bt.SyncLogBackupState(backup)
	if err != nil {
		t.Fatalf("SyncLogBackupState failed: %v", err)
	}
	if !canSkip {
		t.Error("Expected to skip after correction")
	}
	if updateCalls != 1 {
		t.Errorf("Expected 1 status update after second detection of same command, got %d calls", updateCalls)
	}

	// Check flag is cleared after correction
	if dep.inconsistencyDetected {
		t.Error("Expected inconsistencyDetected to be false after correction")
	}
}

func TestLogBackupTrackerKeyQueryFailures(t *testing.T) {
	const (
		infoKey       = "/tidb/br-stream/info/log-backup"
		pauseKey      = "/tidb/br-stream/pause/log-backup"
		checkpointKey = "/tidb/br-stream/checkpoint/log-backup"
		errorKey      = "/tidb/br-stream/last-error/log-backup"
	)
	infoErr := errors.New("info query unavailable")
	pauseErr := errors.New("pause query unavailable")
	newTracker := func(command v1alpha1.LogSubCommandType, client *mockPDEtcdClient) (*backupTracker, *v1alpha1.Backup, *trackDepends) {
		backup := &v1alpha1.Backup{
			ObjectMeta: metav1.ObjectMeta{Name: "log-backup", Namespace: "ns"},
			Spec:       v1alpha1.BackupSpec{Mode: v1alpha1.BackupModeLog, LogSubcommand: command},
		}
		dep := &trackDepends{etcdClient: client}
		tracker := &backupTracker{
			deps:       &controller.Dependencies{},
			logBackups: map[string]*trackDepends{genLogBackupKey(backup.Namespace, backup.Name): dep},
		}
		return tracker, backup, dep
	}

	for _, tc := range []struct {
		name      string
		keyErrors map[string]error
	}{
		{name: "info error", keyErrors: map[string]error{infoKey: infoErr}},
		{name: "info error takes precedence", keyErrors: map[string]error{infoKey: infoErr, pauseKey: pauseErr}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &mockPDEtcdClient{getErrors: tc.keyErrors}
			tracker, backup, _ := newTracker(v1alpha1.LogStartCommand, client)
			tracker.statusUpdater = &mockStatusUpdater{updateFunc: func(*v1alpha1.Backup, *v1alpha1.BackupCondition, *controller.BackupUpdateStatus) error {
				t.Fatal("query failure wrote backup status")
				return nil
			}}

			state, err := tracker.queryAllLogBackupKeys(client, backup.Name)
			require.Nil(t, state)
			require.ErrorContains(t, err, infoErr.Error())
			require.ErrorContains(t, err, "query log backup info key failed")
			require.False(t, errors.Is(err, errLogBackupPauseKeyQueryFailed))

			skip, err := tracker.SyncLogBackupState(backup)
			require.False(t, skip)
			require.ErrorContains(t, err, infoErr.Error())
		})
	}

	for _, command := range []v1alpha1.LogSubCommandType{v1alpha1.LogStopCommand, v1alpha1.LogStartCommand} {
		t.Run("missing info/"+string(command), func(t *testing.T) {
			client := &mockPDEtcdClient{getErrors: map[string]error{pauseKey: pauseErr}}
			tracker, backup, _ := newTracker(command, client)
			var conditions []*v1alpha1.BackupCondition
			tracker.statusUpdater = &mockStatusUpdater{updateFunc: func(_ *v1alpha1.Backup, cond *v1alpha1.BackupCondition, _ *controller.BackupUpdateStatus) error {
				conditions = append(conditions, cond)
				return nil
			}}

			skip, err := tracker.SyncLogBackupState(backup)
			if command == v1alpha1.LogStopCommand {
				require.NoError(t, err)
				require.True(t, skip)
				require.Empty(t, conditions)
				return
			}
			require.ErrorContains(t, err, "log backup key not found")
			require.False(t, skip)
			require.Len(t, conditions, 1)
			require.Equal(t, v1alpha1.BackupFailed, conditions[0].Type)
			require.Equal(t, corev1.ConditionTrue, conditions[0].Status)
			require.Equal(t, "LogBackupTaskNotFound", conditions[0].Reason)
		})
	}

	t.Run("pause error preserves checkpoint and double check", func(t *testing.T) {
		client := &mockPDEtcdClient{
			getResponse: map[string][]*pdapi.KeyValue{
				infoKey:       {{Key: infoKey, Value: []byte("task")}},
				checkpointKey: {{Key: checkpointKey, Value: encodeUint64(200)}},
				errorKey:      {{Key: errorKey, Value: []byte("previous error")}},
			},
		}
		tracker, backup, dep := newTracker(v1alpha1.LogPauseCommand, client)
		backup.Status.Phase = v1alpha1.BackupPaused
		var conditions []*v1alpha1.BackupCondition
		var checkpoints []string
		tracker.statusUpdater = &mockStatusUpdater{updateFunc: func(_ *v1alpha1.Backup, cond *v1alpha1.BackupCondition, status *controller.BackupUpdateStatus) error {
			if cond != nil {
				conditions = append(conditions, cond)
			}
			if status != nil && status.LogCheckpointTs != nil {
				checkpoints = append(checkpoints, *status.LogCheckpointTs)
			}
			return nil
		}}

		skip, err := tracker.SyncLogBackupState(backup)
		require.NoError(t, err)
		require.True(t, skip)
		require.True(t, dep.inconsistencyDetected)
		require.Equal(t, v1alpha1.LogPauseCommand, dep.lastCommand)
		require.Empty(t, conditions)

		client.getErrors = map[string]error{pauseKey: pauseErr}
		state, err := tracker.queryAllLogBackupKeys(client, backup.Name)
		require.NoError(t, err)
		require.ErrorIs(t, state.QueryError, errLogBackupPauseKeyQueryFailed)
		require.ErrorContains(t, state.QueryError, pauseErr.Error())
		require.True(t, state.InfoExists)
		require.Equal(t, uint64(200), state.CheckpointTS)
		require.Equal(t, "previous error", state.LastError)
		require.Empty(t, state.KernelState)

		skip, err = tracker.SyncLogBackupState(backup)
		require.NoError(t, err)
		require.True(t, skip)
		require.True(t, dep.inconsistencyDetected)
		require.Empty(t, conditions)

		// A default Running state could incorrectly clear a pending Start double check.
		dep.lastCommand = v1alpha1.LogStartCommand
		tracker.doRefreshLogBackupState(backup, dep)
		require.True(t, dep.inconsistencyDetected)
		require.Equal(t, []string{"200"}, checkpoints)
		require.Empty(t, conditions)

		dep.lastCommand = v1alpha1.LogPauseCommand
		client.getErrors = nil
		skip, err = tracker.SyncLogBackupState(backup)
		require.NoError(t, err)
		require.True(t, skip)
		require.False(t, dep.inconsistencyDetected)
		require.Len(t, conditions, 1)
		require.Equal(t, v1alpha1.BackupComplete, conditions[0].Type)
		require.Equal(t, corev1.ConditionTrue, conditions[0].Status)
		require.Equal(t, v1alpha1.LogResumeCommand, conditions[0].Command)
		require.Equal(t, "LogBackupKernelSync", conditions[0].Reason)
	})

	t.Run("cached pause error hits TTL and recovers", func(t *testing.T) {
		client := &mockPDEtcdClient{
			getResponse: map[string][]*pdapi.KeyValue{
				infoKey:       {{Key: infoKey, Value: []byte("task")}},
				checkpointKey: {{Key: checkpointKey, Value: encodeUint64(300)}},
			},
			getErrors: map[string]error{pauseKey: pauseErr},
		}
		tracker, backup, dep := newTracker(v1alpha1.LogStartCommand, client)
		backup.Status.Phase = v1alpha1.BackupRunning
		original := backup.DeepCopy()
		var conditions []*v1alpha1.BackupCondition
		var checkpoints []string
		tracker.statusUpdater = &mockStatusUpdater{updateFunc: func(target *v1alpha1.Backup, cond *v1alpha1.BackupCondition, status *controller.BackupUpdateStatus) error {
			// Simulate real BackupConditionUpdater mutating the passed Backup pointer.
			target.Status.LogCheckpointTs = "mutated"
			if cond != nil {
				conditions = append(conditions, cond)
			}
			if status != nil && status.LogCheckpointTs != nil {
				checkpoints = append(checkpoints, *status.LogCheckpointTs)
			}
			return nil
		}}

		tracker.doRefreshLogBackupState(backup, dep)
		require.Equal(t, original, backup)
		require.Equal(t, []string{"300"}, checkpoints)
		require.False(t, dep.inconsistencyDetected)
		callsAfterRefresh := atomic.LoadInt32(&client.getCalls)
		require.Equal(t, int32(4), callsAfterRefresh)

		// Within cache TTL, SyncLogBackupState should reuse cached pause error without new etcd queries.
		skip, err := tracker.SyncLogBackupState(backup)
		require.NoError(t, err)
		require.True(t, skip)
		require.Equal(t, callsAfterRefresh, atomic.LoadInt32(&client.getCalls))
		require.Empty(t, conditions)
		require.False(t, dep.inconsistencyDetected)

		// Expire cache and clear pause error; next sync refreshes and succeeds cleanly.
		dep.lastRefresh = time.Now().Add(-2 * time.Minute)
		client.getErrors = nil
		skip, err = tracker.SyncLogBackupState(backup)
		require.NoError(t, err)
		require.True(t, skip)
		require.Greater(t, atomic.LoadInt32(&client.getCalls), callsAfterRefresh)
		require.NoError(t, dep.state.QueryError)
		require.Equal(t, LogBackupKernelRunning, dep.state.KernelState)
		require.Empty(t, conditions)
		require.False(t, dep.inconsistencyDetected)
	})
}

func TestQueryFailureReportKeepsCachedBackup(t *testing.T) {
	original := &v1alpha1.Backup{
		ObjectMeta: metav1.ObjectMeta{Name: "stream", Namespace: "default"},
		Spec:       v1alpha1.BackupSpec{Mode: v1alpha1.BackupModeLog, LogSubcommand: v1alpha1.LogStartCommand},
		Status:     v1alpha1.BackupStatus{Phase: v1alpha1.BackupRunning},
	}
	// Keep the lister independent from the API until a watch event arrives.
	indexer := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{})
	require.NoError(t, indexer.Add(original.DeepCopy()))
	lister := listers.NewBackupLister(indexer)
	cached, err := lister.Backups(original.Namespace).Get(original.Name)
	require.NoError(t, err)

	client := fake.NewSimpleClientset(original.DeepCopy())
	rejectWrites := true
	attempts := 0
	client.PrependReactor("update", "backups", func(clienttesting.Action) (bool, runtime.Object, error) {
		attempts++
		if rejectWrites {
			return true, nil, errors.New("update rejected")
		}
		return false, nil, nil
	})
	tracker := &backupTracker{statusUpdater: controller.NewRealBackupConditionUpdater(client, lister, nil)}
	dep := &trackDepends{
		etcdClient:                 &mockPDEtcdClient{getError: errors.New("etcd unavailable")},
		stateQueryFailureStartTime: time.Now().Add(-getLogBackupStateQueryFailureGracePeriod(original) - time.Minute),
	}

	tracker.doRefreshLogBackupState(cached, dep)
	require.Equal(t, original, cached)
	require.Greater(t, attempts, 1)
	require.False(t, dep.stateQueryFailureReported)

	rejectWrites = false
	tracker.doRefreshLogBackupState(cached, dep)
	require.Equal(t, original, cached)
	require.True(t, dep.stateQueryFailureReported)
	stored, err := client.PingcapV1alpha1().Backups(original.Namespace).Get(context.Background(), original.Name, metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, v1alpha1.BackupFailed, stored.Status.Phase)
}

func TestQueryFailureReportRechecksBackupOnRetry(t *testing.T) {
	for _, name := range []string{"stopped", "stop-completed", "pause-completed", "command-changed", "truncate-changed", "replaced", "deleting", "start-failed", "still-paused", "still-running"} {
		t.Run(name, func(t *testing.T) {
			observed := &v1alpha1.Backup{
				ObjectMeta: metav1.ObjectMeta{Name: "stream", Namespace: "ns", UID: "original", ResourceVersion: "1"},
				Spec:       v1alpha1.BackupSpec{Mode: v1alpha1.BackupModeLog, LogSubcommand: v1alpha1.LogStartCommand},
				Status: v1alpha1.BackupStatus{
					Phase: v1alpha1.BackupRunning, CommitTs: "123",
					LogSubCommandStatuses: map[v1alpha1.LogSubCommandType]v1alpha1.LogSubCommandStatus{
						v1alpha1.LogStartCommand: {Phase: v1alpha1.BackupComplete},
					},
				},
			}
			switch name {
			case "start-failed":
				observed.Status.CommitTs = ""
				observed.Status.LogSubCommandStatuses[v1alpha1.LogStartCommand] = v1alpha1.LogSubCommandStatus{Phase: v1alpha1.BackupRunning}
			case "still-paused":
				observed.Spec.LogSubcommand = v1alpha1.LogPauseCommand
				observed.Status.Phase = v1alpha1.BackupPaused
				observed.Status.LogSubCommandStatuses[v1alpha1.LogPauseCommand] = v1alpha1.LogSubCommandStatus{Phase: v1alpha1.BackupComplete}
			case "stop-completed":
				observed.Spec.LogSubcommand = v1alpha1.LogStopCommand
			case "pause-completed":
				observed.Spec.LogSubcommand = v1alpha1.LogPauseCommand
			case "truncate-changed":
				observed.Spec.LogTruncateUntil = "456"
			}
			latest := observed.DeepCopy()
			latest.ResourceVersion = "2"
			switch name {
			case "start-failed":
				// Cleanup relies on BR's reason to avoid stopping another stream.
				failure := v1alpha1.BackupCondition{Type: v1alpha1.BackupFailed, Status: corev1.ConditionTrue, Reason: "LogBackupTaskAlreadyExists"}
				latest.Status.Phase = v1alpha1.BackupFailed
				latest.Status.Conditions = []v1alpha1.BackupCondition{failure}
				latest.Status.LogSubCommandStatuses[v1alpha1.LogStartCommand] = v1alpha1.LogSubCommandStatus{
					Phase: v1alpha1.BackupFailed, Conditions: []v1alpha1.BackupCondition{failure},
				}
			case "stopped", "stop-completed":
				latest.Spec.LogSubcommand = v1alpha1.LogStopCommand
				latest.Status.Phase = v1alpha1.BackupStopped
				latest.Status.Conditions = []v1alpha1.BackupCondition{{Type: v1alpha1.BackupStopped, Status: corev1.ConditionTrue}}
				latest.Status.LogSubCommandStatuses[v1alpha1.LogStopCommand] = v1alpha1.LogSubCommandStatus{Phase: v1alpha1.BackupComplete}
			case "pause-completed":
				latest.Status.Phase = v1alpha1.BackupPaused
				latest.Status.LogSubCommandStatuses[v1alpha1.LogPauseCommand] = v1alpha1.LogSubCommandStatus{Phase: v1alpha1.BackupComplete}
			case "truncate-changed":
				latest.Spec.LogTruncateUntil = "789"
			case "command-changed":
				latest.Spec.LogSubcommand = v1alpha1.LogPauseCommand
			case "replaced":
				latest.UID = "replacement"
			case "deleting":
				now := metav1.Now()
				latest.DeletionTimestamp = &now
			}
			indexer := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{})
			require.NoError(t, indexer.Add(observed))
			client := fake.NewSimpleClientset(latest.DeepCopy())
			attempts := 0
			client.PrependReactor("update", "backups", func(clienttesting.Action) (bool, runtime.Object, error) {
				attempts++
				if attempts == 1 {
					require.NoError(t, indexer.Update(latest))
					return true, nil, apierrors.NewConflict(v1alpha1.Resource("backups"), observed.Name, errors.New("stale version"))
				}
				return false, nil, nil
			})
			tracker := &backupTracker{statusUpdater: controller.NewRealBackupConditionUpdater(client, listers.NewBackupLister(indexer), nil)}
			dep := &trackDepends{stateQueryFailureStartTime: time.Now().Add(-logBackupStateQueryFailureGracePeriod - time.Minute)}
			tracker.recordLogBackupStateQueryFailure(observed, dep, errors.New("etcd unavailable"))
			stored, err := client.PingcapV1alpha1().Backups("ns").Get(context.TODO(), observed.Name, metav1.GetOptions{})
			require.NoError(t, err)
			if name == "still-paused" {
				require.Equal(t, 2, attempts)
				require.Equal(t, v1alpha1.BackupPaused, stored.Status.Phase)
				require.Equal(t, v1alpha1.BackupFailed, stored.Status.LogSubCommandStatuses[v1alpha1.LogPauseCommand].Phase)
				require.True(t, dep.stateQueryFailureReported)
				return
			}
			if name == "still-running" {
				require.Equal(t, 2, attempts)
				require.Equal(t, v1alpha1.BackupFailed, stored.Status.Phase)
				require.True(t, dep.stateQueryFailureReported)
				return
			}
			require.Equal(t, latest, stored)
			require.Equal(t, 1, attempts)
			require.False(t, dep.stateQueryFailureReported)
		})
	}
}

func TestLateLogCommandAfterStop(t *testing.T) {
	for _, cmd := range []v1alpha1.LogSubCommandType{v1alpha1.LogPauseCommand, v1alpha1.LogResumeCommand, v1alpha1.LogTruncateCommand} {
		t.Run(string(cmd), func(t *testing.T) {
			b := &v1alpha1.Backup{
				ObjectMeta: metav1.ObjectMeta{Name: "stream", Namespace: "ns", UID: "stream-uid", ResourceVersion: "1"},
				Spec:       v1alpha1.BackupSpec{Mode: v1alpha1.BackupModeLog, LogSubcommand: v1alpha1.LogStopCommand, LogTruncateUntil: "200"},
				Status:     v1alpha1.BackupStatus{Phase: v1alpha1.BackupRunning, CommitTs: "100"},
			}
			stopped := b.DeepCopy()
			stopped.ResourceVersion = "2"
			stopped.Status.Phase = v1alpha1.BackupStopped
			stopped.Status.LogSubCommandStatuses = map[v1alpha1.LogSubCommandType]v1alpha1.LogSubCommandStatus{
				v1alpha1.LogStopCommand: {Command: v1alpha1.LogStopCommand, Phase: v1alpha1.BackupComplete},
			}
			indexer := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{})
			require.NoError(t, indexer.Add(b.DeepCopy()))
			client := fake.NewSimpleClientset(stopped.DeepCopy())
			writes := 0
			client.PrependReactor("update", "backups", func(clienttesting.Action) (bool, runtime.Object, error) {
				writes++
				if writes == 1 {
					require.NoError(t, indexer.Update(stopped))
					return true, nil, apierrors.NewConflict(v1alpha1.Resource("backups"), b.Name, errors.New("stale version"))
				}
				return false, nil, nil
			})
			updater := controller.NewRealBackupConditionUpdater(client, listers.NewBackupLister(indexer), nil)
			status := &controller.BackupUpdateStatus{}
			if cmd == v1alpha1.LogTruncateCommand {
				cutoff := b.Spec.LogTruncateUntil
				status.LogSuccessTruncateUntil = &cutoff
			}
			require.NoError(t, updater.Update(b, &v1alpha1.BackupCondition{Command: cmd, Type: v1alpha1.BackupComplete, Status: corev1.ConditionTrue}, status))
			stored, err := client.PingcapV1alpha1().Backups("ns").Get(context.Background(), b.Name, metav1.GetOptions{})
			require.NoError(t, err)
			require.Equal(t, v1alpha1.BackupStopped, stored.Status.Phase)
			if cmd == v1alpha1.LogTruncateCommand {
				require.Equal(t, 2, writes)
				require.Equal(t, "200", stored.Status.LogSuccessTruncateUntil)
			} else {
				require.Equal(t, 1, writes)
				require.Equal(t, stopped.Status, stored.Status)
			}
		})
	}
}

func TestLateLogCommandDuringDeletion(t *testing.T) {
	now := metav1.Now()
	for _, stop := range []v1alpha1.BackupCondition{
		{Type: v1alpha1.BackupStopped, Status: corev1.ConditionTrue},
		{Type: v1alpha1.BackupComplete, Command: v1alpha1.LogStopCommand, Status: corev1.ConditionTrue},
	} {
		b := &v1alpha1.Backup{ObjectMeta: metav1.ObjectMeta{Name: "stream", Namespace: "ns", UID: "current", DeletionTimestamp: &now},
			Spec:   v1alpha1.BackupSpec{Mode: v1alpha1.BackupModeLog, CleanPolicy: v1alpha1.CleanPolicyTypeRetain},
			Status: v1alpha1.BackupStatus{Phase: stop.Type, Conditions: []v1alpha1.BackupCondition{stop}}}
		indexer := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{})
		require.NoError(t, indexer.Add(b.DeepCopy()))
		client := fake.NewSimpleClientset(b.DeepCopy())
		updater := controller.NewRealBackupConditionUpdater(client, listers.NewBackupLister(indexer), nil)
		err := updater.Update(b.DeepCopy(), &v1alpha1.BackupCondition{Command: v1alpha1.LogTruncateCommand, Type: v1alpha1.BackupRunning, Status: corev1.ConditionTrue}, nil)
		require.True(t, controller.IsIgnoreError(err))
		require.Empty(t, client.Actions())
	}
}

func TestLateLogCheckpointAfterReplacement(t *testing.T) {
	old := &v1alpha1.Backup{
		ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "stream", UID: "old"},
		Spec:       v1alpha1.BackupSpec{Mode: v1alpha1.BackupModeLog},
	}
	current := old.DeepCopy()
	current.UID = "new"
	indexer := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{})
	require.NoError(t, indexer.Add(current))
	client := fake.NewSimpleClientset(current.DeepCopy())
	updater := controller.NewRealBackupConditionUpdater(client, listers.NewBackupLister(indexer), nil)
	ts := "200"
	err := updater.Update(old, nil, &controller.BackupUpdateStatus{LogCheckpointTs: &ts})
	require.True(t, controller.IsIgnoreError(err))
	require.Empty(t, client.Actions())
}

func TestLogCommandAlreadyTruncatedAfterStop(t *testing.T) {
	b := &v1alpha1.Backup{
		ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "stream", UID: "stream-uid"},
		Spec:       v1alpha1.BackupSpec{Mode: v1alpha1.BackupModeLog, LogSubcommand: v1alpha1.LogStopCommand, LogTruncateUntil: "200"},
		Status:     v1alpha1.BackupStatus{Phase: v1alpha1.BackupStopped, CommitTs: "100", LogSuccessTruncateUntil: "300"},
	}
	indexer := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{})
	require.NoError(t, indexer.Add(b.DeepCopy()))
	client := fake.NewSimpleClientset(b.DeepCopy())
	bm := &backupManager{backupTracker: &backupTracker{}, statusUpdater: controller.NewRealBackupConditionUpdater(client, listers.NewBackupLister(indexer), nil)}
	for i := 0; i < 2; i++ {
		skip, err := bm.skipBackupSync(b)
		require.NoError(t, err)
		require.True(t, skip)
		require.True(t, v1alpha1.IsBackupComplete(b))
		require.Equal(t, "300", b.Status.LogSuccessTruncateUntil)
		require.NoError(t, indexer.Update(b.DeepCopy()))
	}
	require.Len(t, client.Actions(), 1, "do not rewrite completion on every reconcile")
}
