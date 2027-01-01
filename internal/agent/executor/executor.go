package executor

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/J2026-dev/auto_backup/pkg/protocol"
)

// pruneHardTimeout caps how long forget --prune may run. The prune phase uses
// an independent timeout to finish safely after ordinary task cancellation.
// Explicit policy revocation, unlike a user stop, also withdraws credentials.
const pruneHardTimeout = 2 * time.Hour

type policyLifetimeKey struct{}

// WithPolicyLifetime gives protected cleanup phases a separate revocation
// signal. Ordinary cancel_task still cannot interrupt an in-flight prune.
func WithPolicyLifetime(parent context.Context) (context.Context, context.CancelFunc) {
	lifetime, revoke := context.WithCancel(parent)
	return context.WithValue(lifetime, policyLifetimeKey{}, lifetime), revoke
}

func cleanupContext(ctx context.Context) (context.Context, context.CancelFunc) {
	lifetime, ok := ctx.Value(policyLifetimeKey{}).(context.Context)
	if !ok {
		lifetime = context.Background()
	}
	return context.WithTimeout(lifetime, pruneHardTimeout)
}

type TaskResult struct {
	Type       string         `json:"type"`
	Status     string         `json:"status"`
	DurationMs int64          `json:"duration_ms"`
	SnapshotID string         `json:"snapshot_id,omitempty"`
	RepoSize   int64          `json:"repo_size,omitempty"`
	Snapshots  []SnapshotInfo `json:"snapshots,omitempty"`
	ErrorLog   string         `json:"error_log,omitempty"`
	Output     string         `json:"output,omitempty"`
}

func (r TaskResult) ToProtocol(agentID string, startedAt time.Time) protocol.TaskResultPayload {
	snapshots := make([]protocol.SnapshotInfo, 0, len(r.Snapshots))
	for _, snapshot := range r.Snapshots {
		snapshots = append(snapshots, protocol.SnapshotInfo{
			ID:    snapshot.ID,
			Time:  snapshot.Time,
			Paths: append([]string(nil), snapshot.Paths...),
			Size:  snapshot.Size,
		})
	}

	return protocol.TaskResultPayload{
		AgentID:    agentID,
		TaskType:   r.Type,
		Status:     r.Status,
		SnapshotID: r.SnapshotID,
		DurationMs: r.DurationMs,
		RepoSize:   r.RepoSize,
		ErrorLog:   r.ErrorLog,
		Output:     r.Output,
		StartedAt:  startedAt,
		FinishedAt: startedAt.Add(time.Duration(r.DurationMs) * time.Millisecond),
		Snapshots:  snapshots,
	}
}

type ExecutorConfig struct {
	ConfigDir   string
	CacheDir    string
	RepoPath    string
	BackupDirs  []string
	Excludes    []string
	Retention   RetentionPolicy
	RcloneArgs  map[string]string
	PlainBackup bool
}

type BackupProgress struct {
	PercentDone float64
	TotalFiles  int64
	FilesDone   int64
	TotalBytes  int64
	BytesDone   int64
	CurrentFile string
}

type ProgressCallback func(phase string, progress *BackupProgress)

type resticExecutor interface {
	InitRepo(ctx context.Context) error
	Unlock(ctx context.Context) error
	RunBackup(ctx context.Context, dirs []string, excludes []string) (string, error)
	RunForget(ctx context.Context, retention RetentionPolicy) error
	ListSnapshots(ctx context.Context) ([]SnapshotInfo, error)
	RepositorySize(ctx context.Context) (int64, error)
	RestoreSnapshot(ctx context.Context, snapshotID, targetPath string, includePaths []string) error
	RunMaintenance(ctx context.Context, op MaintenanceOp) (string, error)
}

type resticExecutorWithProgress interface {
	RunBackupWithProgress(ctx context.Context, dirs []string, excludes []string, progressFn func(BackupProgress)) (string, error)
}

type Executor struct {
	restic     resticExecutor
	backupDirs []string
	excludes   []string
	retention  RetentionPolicy
}

func NewExecutor(cfg ExecutorConfig) *Executor {
	rcloneConfPath := filepath.Join(cfg.ConfigDir, "rclone.conf")
	passwordFile := filepath.Join(cfg.ConfigDir, ".restic-password")
	rcloneArgs := copyStringMap(cfg.RcloneArgs)

	// Plain rclone backup is used only when explicitly requested via the
	// policy's PlainBackup flag. An empty/missing password means no-password
	// restic (ResticRunner with --insecure-no-password), not plain.
	usePlain := cfg.PlainBackup

	var runner resticExecutor
	if usePlain {
		log.Printf("using plain rclone backup (no encryption)")
		runner = PlainRunner{
			RcloneConfPath:  rcloneConfPath,
			RepoPath:        cfg.RepoPath,
			RcloneExtraArgs: rcloneArgs,
		}
	} else {
		log.Printf("using encrypted restic backup")
		runner = ResticRunner{
			RcloneConfPath:  rcloneConfPath,
			PasswordFile:    passwordFile,
			CacheDir:        cfg.CacheDir,
			RepoPath:        cfg.RepoPath,
			RcloneExtraArgs: rcloneArgs,
		}
	}

	return &Executor{
		restic:     runner,
		backupDirs: append([]string(nil), cfg.BackupDirs...),
		excludes:   append([]string(nil), cfg.Excludes...),
		retention:  cfg.Retention,
	}
}

// HasPasswordFile reports whether a non-empty restic password is readable.
// It does not determine the backup mode; that is selected by PlainBackup.
func HasPasswordFile(path string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	return len(strings.TrimSpace(string(data))) > 0
}

func copyStringMap(values map[string]string) map[string]string {
	if len(values) == 0 {
		return nil
	}
	copied := make(map[string]string, len(values))
	for key, value := range values {
		copied[key] = value
	}
	return copied
}

func (e *Executor) RunBackupJob(ctx context.Context) TaskResult {
	// Use the same JSON summary even when the caller needs no progress events.
	return e.RunBackupJobWithProgress(ctx, nil)
}

func (e *Executor) RunBackupJobWithProgress(ctx context.Context, progressFn ProgressCallback) (result TaskResult) {
	start := time.Now()
	result = TaskResult{
		Type:   "backup",
		Status: "failed",
	}
	defer func() {
		result.DurationMs = time.Since(start).Milliseconds()
	}()

	emitProgress(progressFn, "init", nil)
	if err := e.restic.InitRepo(ctx); err != nil {
		result.ErrorLog = "init: " + err.Error()
		return result
	}
	// Preflight: clear stale locks before backup (non-fatal).
	if err := e.restic.Unlock(ctx); err != nil {
		log.Printf("pre-backup unlock failed (continuing): %v", err)
	}

	emitProgress(progressFn, "backup", nil)
	var snapshotID string
	if progressRunner, ok := e.restic.(resticExecutorWithProgress); ok {
		var resticProgressFn func(BackupProgress)
		if progressFn != nil {
			resticProgressFn = func(progress BackupProgress) {
				progressCopy := progress
				emitProgress(progressFn, "backup", &progressCopy)
			}
		}
		var err error
		snapshotID, err = progressRunner.RunBackupWithProgress(ctx, e.backupDirs, e.excludes, resticProgressFn)
		if err != nil {
			result.ErrorLog = "backup: " + err.Error()
			return result
		}
	} else if _, err := e.restic.RunBackup(ctx, e.backupDirs, e.excludes); err != nil {
		result.ErrorLog = "backup: " + err.Error()
		return result
	}

	emitProgress(progressFn, "forget", nil)
	// Do not start destructive cleanup on cancellation. Once started, prune
	// still uses its independent timeout so it can finish safely.
	if err := ctx.Err(); err != nil {
		result.ErrorLog = "backup: " + err.Error()
		return result
	}
	forgetCtx, cancelForget := cleanupContext(ctx)
	forgetErr := e.restic.RunForget(forgetCtx, e.retention)
	cancelForget()
	if forgetErr != nil {
		result.ErrorLog = "forget: " + forgetErr.Error()
		return result
	}

	emitProgress(progressFn, "stats", nil)
	snapshots, err := e.restic.ListSnapshots(ctx)
	if err != nil {
		result.ErrorLog = "snapshots: " + err.Error()
		return result
	}

	snapshotID, err = backedUpSnapshotID(snapshotID, snapshots)
	if err != nil {
		result.ErrorLog = "snapshots: " + err.Error()
		return result
	}

	repoSize, err := e.restic.RepositorySize(ctx)
	if err != nil {
		result.ErrorLog = "stats: " + err.Error()
		return result
	}

	result.Status = "success"
	result.ErrorLog = ""
	result.Snapshots = append([]SnapshotInfo(nil), snapshots...)
	result.RepoSize = repoSize
	result.SnapshotID = snapshotID
	return result
}

func backedUpSnapshotID(id string, snapshots []SnapshotInfo) (string, error) {
	if len(snapshots) == 0 {
		return "", fmt.Errorf("no snapshots found after backup")
	}
	if id == "" { // Legacy runners don't return an ID.
		latest := snapshots[0]
		for _, snapshot := range snapshots[1:] {
			if snapshot.Time.After(latest.Time) {
				latest = snapshot
			}
		}
		return latest.ID, nil
	}
	// Some restic versions return a short ID. Never substitute a different
	// client's newer snapshot or a stale marker for this run's snapshot.
	var match string
	for _, snapshot := range snapshots {
		if strings.HasPrefix(snapshot.ID, id) {
			if match != "" {
				return "", fmt.Errorf("ambiguous backup snapshot ID %q", id)
			}
			match = snapshot.ID
		}
	}
	if match == "" {
		return "", fmt.Errorf("created snapshot %q not found after backup", id)
	}
	return match, nil
}

func emitProgress(progressFn ProgressCallback, phase string, progress *BackupProgress) {
	if progressFn != nil {
		progressFn(phase, progress)
	}
}

func isDestructiveOp(op MaintenanceOp) bool {
	return op == OpRepairSnapshots || op == OpPrune
}

func (e *Executor) RunMaintenanceJob(ctx context.Context, op MaintenanceOp) (result TaskResult) {
	start := time.Now()
	result = TaskResult{Type: "maintenance", Status: "failed"}
	defer func() { result.DurationMs = time.Since(start).Milliseconds() }()

	if err := ctx.Err(); err != nil {
		result.ErrorLog = err.Error()
		return result
	}
	runCtx := ctx
	if isDestructiveOp(op) {
		// Destructive ops (repair snapshots / prune) finish on ordinary cancellation.
		var cancel context.CancelFunc
		runCtx, cancel = cleanupContext(ctx)
		defer cancel()
	}

	out, err := e.restic.RunMaintenance(runCtx, op)
	if err != nil {
		result.ErrorLog = string(op) + ": " + err.Error()
		result.Output = out
		return result
	}
	result.Status = "success"
	result.Output = out
	return result
}
