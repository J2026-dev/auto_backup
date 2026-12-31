package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/J2026-dev/auto_backup/internal/agent/executor"
	"github.com/J2026-dev/auto_backup/internal/agent/policy"
	"github.com/J2026-dev/auto_backup/pkg/protocol"
)

func revocationTestPolicy(id string, revision int64) protocol.PolicyPushPayload {
	return protocol.PolicyPushPayload{
		AgentID: "node", PolicyID: id, Revision: revision, Schedule: "0 3 * * *",
		BackupDirs: []string{"/srv"}, ResticPassword: "secret",
		Storage: protocol.StorageConfig{RcloneType: "s3", RepoPath: "bucket/node"},
	}
}

func revocationTestClear(id string, revision int64) protocol.PolicyPushPayload {
	return protocol.PolicyPushPayload{
		AgentID: "node", PolicyID: id, Revision: revision, Revoked: true,
		PlainBackup: true, Storage: protocol.StorageConfig{RcloneType: protocol.RevokedRcloneType},
	}
}

func sendTestPolicy(t *testing.T, h *Handler, sent *sentMessages, p protocol.PolicyPushPayload, success bool) {
	t.Helper()
	msg, err := protocol.NewMessage(protocol.TypePolicyPush, p)
	require.NoError(t, err)
	h.Handle(*msg)
	for _, reply := range sent.snapshot() {
		if reply.ID != msg.ID || reply.Type != protocol.TypePolicyAck {
			continue
		}
		ack, err := protocol.ParsePayload[protocol.PolicyAckPayload](&reply)
		require.NoError(t, err)
		require.Equal(t, success, ack.Success, ack.Error)
		if !success {
			require.NotEmpty(t, ack.Error)
		}
		return
	}
	t.Fatal("missing correlated policy_ack")
}

func TestPolicyRevokeCleansBothSchedulesAndSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	store := policy.NewStore(dir)
	sent := &sentMessages{}
	scheduler := &recordingScheduler{}
	cfg := HandlerConfig{AgentID: "node", ConfigDir: dir, PolicyStore: store, Scheduler: scheduler, SendFunc: sent.send}
	old := revocationTestPolicy("", 0) // policy saved by an old master
	require.NoError(t, store.SavePolicy(&old))
	require.NoError(t, store.SavePendingResults([]policy.PendingTaskResult{{MessageID: "keep-me"}}))
	h := NewHandler(cfg)
	require.Len(t, scheduler.updates, 2)
	staleJobs := append([]scheduledUpdate(nil), scheduler.updates...)
	clear := revocationTestClear("A", 2)
	sendTestPolicy(t, h, sent, clear, true)
	require.ElementsMatch(t, []string{"node", "node:check"}, scheduler.removed)
	sendTestPolicy(t, h, sent, clear, true)
	for _, name := range []string{policy.PolicyFileName, "rclone.conf", ".restic-password"} {
		require.NoFileExists(t, filepath.Join(dir, name))
	}
	_, err := store.LoadPolicy()
	require.ErrorIs(t, err, os.ErrNotExist)
	pending, err := store.LoadPendingResults()
	require.NoError(t, err)
	require.Len(t, pending, 1)
	require.Equal(t, "keep-me", pending[0].MessageID)
	for _, job := range staleJobs {
		job.fn() // cron handed out the callback before RemoveJob
	}
	require.Len(t, sent.snapshot(), 2)
	require.Error(t, h.ensurePolicyFiles(&old))
	require.NoFileExists(t, filepath.Join(dir, "rclone.conf"))

	cfg.PolicyStore = policy.NewStore(dir)
	restarted := &recordingScheduler{}
	cfg.Scheduler = restarted
	h = NewHandler(cfg)
	require.Empty(t, restarted.updates)
	sendTestPolicy(t, h, sent, old, false)
	sendTestPolicy(t, h, sent, revocationTestPolicy("A", 1), false)
	sendTestPolicy(t, h, sent, revocationTestPolicy("A", 2), false)
	sendTestPolicy(t, h, sent, clear, true)
	require.Empty(t, restarted.updates)

	replacement := revocationTestPolicy("B", 3)
	sendTestPolicy(t, h, sent, replacement, true)
	sendTestPolicy(t, h, sent, replacement, true)
	require.Len(t, restarted.updates, 2)
	sendTestPolicy(t, h, sent, clear, false)
	sendTestPolicy(t, h, sent, revocationTestClear("A", 3), false)
	conflict := replacement
	conflict.Schedule = "0 5 * * *"
	sendTestPolicy(t, h, sent, conflict, false)
	active, err := store.LoadPolicy()
	require.NoError(t, err)
	require.Equal(t, &replacement, active)
	require.FileExists(t, filepath.Join(dir, ".restic-password"))
	require.Error(t, h.ensurePolicyFiles(&old), "identical credentials must not bypass revision validation")
	// An intermediate policy C may have been created and deleted offline.
	sendTestPolicy(t, h, sent, revocationTestClear("C", 5), true)
	_, err = store.LoadPolicy()
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestPolicyRevokeRejectsInvalidTargetsAndPreservesManualPolicy(t *testing.T) {
	dir := t.TempDir()
	store := policy.NewStore(dir)
	sent := &sentMessages{}
	scheduler := &recordingScheduler{}
	h := NewHandler(HandlerConfig{AgentID: "node", ConfigDir: dir, PolicyStore: store, Scheduler: scheduler, SendFunc: sent.send})
	manual := revocationTestPolicy("", 0)
	manual.Schedule = ""
	sendTestPolicy(t, h, sent, manual, true)
	require.Empty(t, scheduler.updates)
	require.ElementsMatch(t, []string{"node", "node:check"}, scheduler.removed)
	bad := revocationTestClear("A", 2)
	bad.AgentID = "someone-else"
	sendTestPolicy(t, h, sent, bad, false)
	sendTestPolicy(t, h, sent, revocationTestClear("", 2), false)
	sendTestPolicy(t, h, sent, revocationTestClear("A", 0), false)
	bad = revocationTestClear("A", 2)
	bad.Schedule = "0 4 * * *"
	sendTestPolicy(t, h, sent, bad, false)
	active, err := store.LoadPolicy()
	require.NoError(t, err)
	require.Equal(t, &manual, active)
}

func TestPolicyRevokePartialCleanupRetryAndReplacementRollback(t *testing.T) {
	dir := t.TempDir()
	store := policy.NewStore(dir)
	sent := &sentMessages{}
	scheduler := &recordingScheduler{}
	h := NewHandler(HandlerConfig{AgentID: "node", ConfigDir: dir, PolicyStore: store, Scheduler: scheduler, SendFunc: sent.send})
	sendTestPolicy(t, h, sent, revocationTestPolicy("A", 1), true)
	path := filepath.Join(dir, "rclone.conf")
	require.NoError(t, os.Remove(path))
	require.NoError(t, os.Mkdir(path, 0o700))
	clear := revocationTestClear("A", 2)
	sendTestPolicy(t, h, sent, clear, false)
	require.DirExists(t, path)
	require.NoFileExists(t, filepath.Join(dir, ".restic-password"))
	_, err := store.LoadPolicy()
	require.ErrorIs(t, err, os.ErrNotExist)
	require.NoError(t, os.Remove(path))
	sendTestPolicy(t, h, sent, clear, true)
	scheduler.updateErr = errors.New("scheduler unavailable")
	sendTestPolicy(t, h, sent, revocationTestPolicy("B", 3), false)
	scheduler.updateErr = nil
	sendTestPolicy(t, h, sent, revocationTestPolicy("A", 1), false)
	require.NoFileExists(t, path)
	sendTestPolicy(t, h, sent, revocationTestPolicy("B", 3), true)
}

func TestPolicyRevokeCancelsOnlyScheduledWork(t *testing.T) {
	for _, check := range []bool{false, true} {
		name := "backup"
		if check {
			name = "check"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			sent := &sentMessages{}
			scheduler := &recordingScheduler{}
			started := make(chan struct{})
			stopped := make(chan struct{})
			run := func(ctx context.Context) executor.TaskResult {
				close(started)
				<-ctx.Done()
				close(stopped)
				return executor.TaskResult{Status: "cancelled"}
			}
			h := NewHandler(HandlerConfig{
				AgentID: "node", ConfigDir: dir, PolicyStore: policy.NewStore(dir), Scheduler: scheduler, SendFunc: sent.send,
				BackupRunner: func(ctx context.Context, _ executor.ExecutorConfig) executor.TaskResult { return run(ctx) },
				MaintenanceRunner: func(ctx context.Context, _ executor.ExecutorConfig, _ executor.MaintenanceOp) executor.TaskResult {
					return run(ctx)
				},
			})
			sendTestPolicy(t, h, sent, revocationTestPolicy("A", 1), true)
			require.Len(t, scheduler.updates, 2)
			index := 0
			if check {
				index = 1
			}
			scheduler.updates[index].fn()
			defer h.tasks.Cancel("")
			select {
			case <-started:
			case <-time.After(2 * time.Second):
				t.Fatal("job did not start")
			}
			sendTestPolicy(t, h, sent, revocationTestClear("A", 2), true)
			select {
			case <-stopped:
			case <-time.After(2 * time.Second):
				t.Fatal("scheduled job not cancelled")
			}
			waitForMessageType(t, sent, protocol.TypeTaskResult, 2*time.Second)
		})
	}
}

func TestPolicyRevokeConcurrentDeliveryNewestRevisionWins(t *testing.T) {
	dir := t.TempDir()
	store := policy.NewStore(dir)
	sent := &sentMessages{}
	h := NewHandler(HandlerConfig{AgentID: "node", ConfigDir: dir, PolicyStore: store, Scheduler: &recordingScheduler{}, SendFunc: sent.send})
	var wg sync.WaitGroup
	start := make(chan struct{})
	latest := revocationTestPolicy("B", 3)
	for _, payload := range []protocol.PolicyPushPayload{revocationTestPolicy("A", 1), revocationTestClear("A", 2), latest, revocationTestClear("A", 2), latest} {
		msg, err := protocol.NewMessage(protocol.TypePolicyPush, payload)
		require.NoError(t, err)
		wg.Add(1)
		go func() { defer wg.Done(); <-start; h.Handle(*msg) }()
	}
	close(start)
	wg.Wait()
	active, err := store.LoadPolicy()
	require.NoError(t, err)
	require.Equal(t, &latest, active)
	require.Len(t, sent.snapshot(), 5)
}
