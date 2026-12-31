package agent

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/J2026-dev/auto_backup/internal/agent/executor"
	"github.com/J2026-dev/auto_backup/internal/agent/filebrowse"
	"github.com/J2026-dev/auto_backup/internal/agent/policy"
	"github.com/J2026-dev/auto_backup/internal/agent/scheduler"
	"github.com/J2026-dev/auto_backup/pkg/protocol"
	"github.com/J2026-dev/auto_backup/pkg/rcloneconfig"
	"github.com/J2026-dev/auto_backup/pkg/rcloneobscure"
)

const (
	maxSnapshotBrowseResponseBytes = 900 * 1024
	backupProgressThrottleInterval = 5 * time.Second
	periodicCheckSchedule          = "0 5 * * *"
)

type SendFunc func(protocol.Message) error

type BrowseFunc func(fsRoot string, scanPath string, maxDepth int) ([]protocol.DirEntry, error)

type DirSizeFunc func(fsRoot string, path string) (int64, error)

type AgentUpdater interface {
	Update(targetVersion, githubRepo string) error
}

type BackupRunnerFunc func(context.Context, executor.ExecutorConfig) executor.TaskResult
type BackupRunnerWithProgressFunc func(context.Context, executor.ExecutorConfig, executor.ProgressCallback) executor.TaskResult
type RestoreRunnerFunc func(context.Context, executor.ExecutorConfig, string, string, []string) error
type SnapshotListRunnerFunc func(context.Context, executor.ExecutorConfig) ([]executor.SnapshotInfo, error)
type SnapshotBrowseRunnerFunc func(context.Context, executor.ExecutorConfig, string, string) ([]executor.SnapshotFileEntry, error)
type MaintenanceRunnerFunc func(context.Context, executor.ExecutorConfig, executor.MaintenanceOp) executor.TaskResult

type policyScheduler interface {
	Validate(schedule string) error
	UpdateSchedule(agentID string, schedule string, fn func()) error
	RemoveJob(agentID string)
}

type HandlerConfig struct {
	PolicyStore              *policy.Store
	SendFunc                 SendFunc
	BrowseFunc               BrowseFunc
	ConfigDir                string
	AgentID                  string
	LogFile                  string
	Scheduler                policyScheduler
	BackupRunner             BackupRunnerFunc
	BackupRunnerWithProgress BackupRunnerWithProgressFunc
	RestoreRunner            RestoreRunnerFunc
	SnapshotListRunner       SnapshotListRunnerFunc
	SnapshotBrowseRunner     SnapshotBrowseRunnerFunc
	MaintenanceRunner        MaintenanceRunnerFunc
	DirSizeFunc              DirSizeFunc
	AgentVersion             string
	Updater                  AgentUpdater
}

type Handler struct {
	policyStore              *policy.Store
	send                     SendFunc
	browse                   BrowseFunc
	configDir                string
	agentID                  string
	logFile                  string
	scheduler                policyScheduler
	backupRunner             BackupRunnerFunc
	backupRunnerWithProgress BackupRunnerWithProgressFunc
	restoreRunner            RestoreRunnerFunc
	snapshotListRunner       SnapshotListRunnerFunc
	snapshotBrowseRunner     SnapshotBrowseRunnerFunc
	maintenanceRunner        MaintenanceRunnerFunc
	snapshotCache            *snapshotCache
	dirSizeFunc              DirSizeFunc
	agentVersion             string
	updater                  AgentUpdater
	tasks                    *taskManager
	pendingResultsMu         sync.Mutex
	configMu                 sync.Mutex
	scheduledPolicy          *protocol.PolicyPushPayload // protected by configMu
	cancelScheduled          context.CancelFunc
	pendingRevocation        *protocol.PolicyPushPayload
}

func NewHandler(config HandlerConfig) *Handler {
	browse := config.BrowseFunc
	if browse == nil {
		browse = filebrowse.Browse
	}
	configDir := config.ConfigDir
	if configDir == "" {
		configDir = policy.DefaultDir
	}
	runner := config.BackupRunner
	if runner == nil {
		runner = runBackup
	}
	progressRunner := config.BackupRunnerWithProgress
	if progressRunner == nil {
		if config.BackupRunner != nil {
			progressRunner = func(ctx context.Context, cfg executor.ExecutorConfig, _ executor.ProgressCallback) executor.TaskResult {
				return runner(ctx, cfg)
			}
		} else {
			progressRunner = runBackupWithProgress
		}
	}
	restoreRunner := config.RestoreRunner
	if restoreRunner == nil {
		restoreRunner = runRestore
	}
	snapshotListRunner := config.SnapshotListRunner
	if snapshotListRunner == nil {
		snapshotListRunner = runSnapshotList
	}
	snapshotBrowseRunner := config.SnapshotBrowseRunner
	if snapshotBrowseRunner == nil {
		snapshotBrowseRunner = runSnapshotBrowse
	}
	maintenanceRunner := config.MaintenanceRunner
	if maintenanceRunner == nil {
		maintenanceRunner = runMaintenance
	}
	dirSizeFunc := config.DirSizeFunc
	if dirSizeFunc == nil {
		dirSizeFunc = filebrowse.CalculateDirSize
	}
	policyScheduler := config.Scheduler
	if policyScheduler == nil {
		defaultScheduler := scheduler.New()
		if err := defaultScheduler.Start(); err != nil {
			log.Printf("start scheduler failed: %v", err)
		}
		policyScheduler = defaultScheduler
	}
	handler := &Handler{
		policyStore:              config.PolicyStore,
		send:                     config.SendFunc,
		browse:                   browse,
		configDir:                configDir,
		agentID:                  config.AgentID,
		logFile:                  config.LogFile,
		scheduler:                policyScheduler,
		backupRunner:             runner,
		backupRunnerWithProgress: progressRunner,
		restoreRunner:            restoreRunner,
		snapshotListRunner:       snapshotListRunner,
		snapshotBrowseRunner:     snapshotBrowseRunner,
		maintenanceRunner:        maintenanceRunner,
		snapshotCache:            newSnapshotCache(configDir),
		dirSizeFunc:              dirSizeFunc,
		agentVersion:             config.AgentVersion,
		updater:                  config.Updater,
		tasks:                    newTaskManager(),
	}
	handler.restoreSavedPolicySchedule()
	return handler
}

func (h *Handler) Handle(msg protocol.Message) {
	switch msg.Type {
	case protocol.TypePolicyPush:
		h.handlePolicyPush(msg)
	case protocol.TypeBackupNow:
		h.handleBackupNow(msg)
	case protocol.TypeMaintenance:
		h.handleMaintenance(msg)
	case protocol.TypeDirBrowseReq:
		h.handleDirBrowseReq(msg)
	case protocol.TypeDirSizeReq:
		h.handleDirSizeReq(msg)
	case protocol.TypeRestoreReq, protocol.TypeSelectiveRestoreReq:
		h.handleRestoreReq(msg)
	case protocol.TypeSnapshotListReq:
		h.handleSnapshotListReq(msg)
	case protocol.TypeSnapshotBrowseReq:
		h.handleSnapshotBrowseReq(msg)
	case protocol.TypeCollectLogsReq:
		h.handleCollectLogsReq(msg)
	case protocol.TypeVersionInfo:
		h.handleVersionInfo(msg)
	case protocol.TypeCancelTask:
		h.handleCancelTask(msg)
	case protocol.TypeUpdateAgent:
		h.handleUpdateAgent(msg)
	}
}

func (h *Handler) restoreSavedPolicySchedule() {
	if h.policyStore == nil || h.scheduler == nil {
		return
	}
	savedPolicy, err := h.policyStore.LoadPolicyState()
	if err != nil {
		if !os.IsNotExist(err) {
			log.Printf("load saved policy schedule failed: %v", err)
		}
		return
	}
	if h.agentID != "" && savedPolicy.AgentID != "" && savedPolicy.AgentID != h.agentID {
		log.Printf("ignoring saved policy for another agent")
		return
	}
	if savedPolicy.Revoked {
		h.configMu.Lock()
		defer h.configMu.Unlock()
		if err := h.revokePolicyLocked(savedPolicy, true); err != nil {
			log.Printf("finish saved policy revocation failed: %v", err)
		}
		return
	}
	if savedPolicy.Storage.RcloneType == protocol.RevokedRcloneType {
		// Upgraded from a legacy agent that saved the inert placeholder.
		return
	}
	if err := h.ensurePolicyFiles(savedPolicy); err != nil {
		// Keep the schedule: each task retries preparation before starting its runner.
		log.Printf("restore saved policy files failed: %v", err)
	}
	h.configMu.Lock()
	defer h.configMu.Unlock()
	if err := h.installScheduleLocked(savedPolicy); err != nil {
		log.Printf("restore saved policy schedule failed: %v", err)
	}
}

func checkJobKey(agentID string) string {
	return agentID + ":check"
}

func (h *Handler) updatePeriodicCheckSchedule(agentID string, policyPayload *protocol.PolicyPushPayload) {
	if h.scheduler == nil {
		return
	}
	if policyPayload != nil && policyPayload.PlainBackup {
		// Plain backups have no restic repository; check is not applicable.
		// Remove any previously registered check job and skip registration.
		h.scheduler.RemoveJob(checkJobKey(agentID))
		log.Printf("periodic check skipped for plain backup node %s", agentID)
		return
	}
	if err := h.scheduler.UpdateSchedule(checkJobKey(agentID), periodicCheckSchedule, h.scheduledJob(policyPayload, true)); err != nil {
		log.Printf("update periodic check schedule failed: %v", err)
	}
}

func (h *Handler) runCheckForPolicy(ctx context.Context, agentID string, policyPayload *protocol.PolicyPushPayload) {
	if policyPayload == nil {
		return
	}
	if agentID == "" {
		agentID = policyPayload.AgentID
	}
	startedAt := time.Now()
	if err := h.ensurePolicyFiles(policyPayload); err != nil {
		log.Printf("prepare policy files failed: %v", err)
		h.sendTaskResult(h.failedTypedTaskResult(agentID, "maintenance", "", "prepare policy files: "+err.Error(), startedAt))
		return
	}
	cfg := executorConfigForPolicy(h.configDir, policyPayload)
	if ctx.Err() != nil {
		return
	}
	result := h.maintenanceRunner(ctx, cfg, executor.OpCheck)
	h.sendTaskResult(result.ToProtocol(agentID, startedAt))
}

func (h *Handler) handlePolicyPush(msg protocol.Message) {
	pushedPolicy, err := protocol.ParsePayload[protocol.PolicyPushPayload](&msg)
	if err != nil {
		log.Printf("parse policy push failed: %v", err)
		h.sendPolicyAck(msg.ID, "", false, err.Error())
		return
	}
	if h.policyStore == nil {
		h.sendPolicyAck(msg.ID, pushedPolicy.AgentID, false, "policy store not configured")
		return
	}

	if h.scheduler != nil && pushedPolicy.Schedule != "" {
		if err := h.scheduler.Validate(pushedPolicy.Schedule); err != nil {
			log.Printf("validate backup schedule failed: %v", err)
			h.sendPolicyAck(msg.ID, pushedPolicy.AgentID, false, err.Error())
			return
		}
	}

	if err := h.applyPolicy(pushedPolicy); err != nil {
		log.Printf("apply policy failed: %v", err)
		h.sendPolicyAck(msg.ID, pushedPolicy.AgentID, false, err.Error())
		return
	}
	h.sendPolicyAck(msg.ID, pushedPolicy.AgentID, true, "")
}

func (h *Handler) applyPolicy(pushedPolicy *protocol.PolicyPushPayload) error {
	h.configMu.Lock()
	defer h.configMu.Unlock()

	current, err := h.policyStore.LoadPolicyState()
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := h.validatePolicyChange(current, pushedPolicy); err != nil {
		return err
	}
	if pushedPolicy.Revoked {
		alreadyPersisted := current != nil && current.Revoked && current.Revision == pushedPolicy.Revision
		return h.revokePolicyLocked(pushedPolicy, alreadyPersisted)
	}

	stagedFiles, err := h.stagePolicyFiles(pushedPolicy)
	if err != nil {
		return err
	}
	defer stagedFiles.cleanup()
	rollbackState, err := h.snapshotPolicyState(stagedFiles)
	if err != nil {
		return err
	}
	defer rollbackState.cleanup()

	if err := stagedFiles.commit(h.configDir); err != nil {
		rollbackState.restoreConfig()
		return err
	}
	policyChanged := !reflect.DeepEqual(rollbackState.oldPolicy, pushedPolicy)
	if policyChanged {
		if err := h.policyStore.SavePolicy(pushedPolicy); err != nil {
			rollbackState.restore()
			return err
		}
	}

	if policyChanged || h.scheduledPolicy == nil {
		if err := h.installScheduleLocked(pushedPolicy); err != nil {
			rollbackState.restoreConfig()
			if policyChanged {
				rollbackState.restorePolicy()
			}
			return err
		}
	}
	h.pendingRevocation = nil
	return nil
}

type stagedPolicyFiles struct {
	rclonePath     string
	passwordPath   string
	removePassword bool
}

type policyRollbackState struct {
	policyStore *policy.Store
	oldPolicy   *protocol.PolicyPushPayload
	rclone      fileSnapshot
	password    fileSnapshot
}

type fileSnapshot struct {
	target  string
	backup  string
	existed bool
}

func (h *Handler) snapshotPolicyState(staged *stagedPolicyFiles) (*policyRollbackState, error) {
	state := &policyRollbackState{policyStore: h.policyStore}
	oldPolicy, err := h.policyStore.LoadPolicy()
	if err == nil {
		state.oldPolicy = oldPolicy
	} else if !os.IsNotExist(err) {
		return nil, err
	}

	if staged.rclonePath != "" {
		state.rclone, err = snapshotFile(filepath.Join(h.configDir, "rclone.conf"), h.configDir, ".rclone.conf.rollback.*")
		if err != nil {
			return nil, err
		}
	}
	if staged.passwordPath != "" || staged.removePassword {
		state.password, err = snapshotFile(filepath.Join(h.configDir, ".restic-password"), h.configDir, ".restic-password.rollback.*")
		if err != nil {
			state.cleanup()
			return nil, err
		}
	}
	return state, nil
}

// A clear-text policy pass gets a fresh random obscuring IV on every render.
// Reuse the existing encoding only if it still represents this policy's pass.
func renderPolicyRemote(storage protocol.StorageConfig, current string) (string, error) {
	params := storage.RcloneConfig
	if pass := params["pass"]; pass != "" && !storage.RclonePassObscured && current != "" {
		if err := rcloneconfig.Validate(storage.RcloneType, params); err != nil {
			return "", err
		}
		for line := range strings.SplitSeq(current, "\n") {
			if encoded, ok := strings.CutPrefix(line, "pass = "); ok {
				if clear, err := rcloneobscure.RevealPass(encoded); err == nil && clear == pass {
					params = copyStringMap(params)
					params["pass"] = encoded
					storage.RclonePassObscured = true
				}
				break
			}
		}
	}
	return rcloneconfig.Render(storage.RcloneType, params, storage.RclonePassObscured)
}

func readPolicyFile(path string) (string, os.FileInfo, error) {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return "", nil, nil
	}
	if err != nil {
		return "", nil, err
	}
	if !info.Mode().IsRegular() {
		return "", nil, &os.PathError{Op: "read policy file", Path: path, Err: os.ErrInvalid}
	}
	data, err := os.ReadFile(path)
	return string(data), info, err
}

// Stage only missing, changed or insecure files. Neither an unchanged file
// nor the live password scheduled for removal may be deleted by cleanup.
func (h *Handler) stagePolicyFiles(p *protocol.PolicyPushPayload) (*stagedPolicyFiles, error) {
	if p == nil || h.configDir == "" {
		return nil, errors.New("policy or config directory not configured")
	}
	if !p.PlainBackup && p.ResticPassword != "" && strings.TrimSpace(p.ResticPassword) == "" {
		return nil, errors.New("configured restic password contains only whitespace")
	}
	if err := os.MkdirAll(h.configDir, 0o700); err != nil {
		return nil, err
	}
	current, confInfo, err := readPolicyFile(filepath.Join(h.configDir, "rclone.conf"))
	if err != nil {
		return nil, err
	}
	wanted, err := renderPolicyRemote(p.Storage, current)
	if err != nil {
		return nil, err
	}
	password, passInfo, err := readPolicyFile(filepath.Join(h.configDir, ".restic-password"))
	if err != nil {
		return nil, err
	}
	staged := &stagedPolicyFiles{}
	if confInfo == nil || confInfo.Mode().Perm() != 0o600 || current != wanted {
		staged.rclonePath, err = writeSecureTempFile(h.configDir, "rclone.conf.*", []byte(wanted))
		if err != nil {
			return nil, err
		}
	}
	if p.PlainBackup {
		staged.removePassword = passInfo != nil
	} else if passInfo == nil || passInfo.Mode().Perm() != 0o600 || password != p.ResticPassword {
		staged.passwordPath, err = writeSecureTempFile(h.configDir, ".restic-password.*", []byte(p.ResticPassword))
		if err != nil {
			staged.cleanup()
			return nil, err
		}
	}
	return staged, nil
}

func snapshotFile(target string, dir string, pattern string) (fileSnapshot, error) {
	snapshot := fileSnapshot{target: target}
	data, info, err := readPolicyFile(target)
	if err != nil || info == nil {
		return snapshot, err
	}
	backupPath, err := writeSecureTempFile(dir, pattern, []byte(data))
	if err != nil {
		return snapshot, err
	}
	snapshot.backup = backupPath
	snapshot.existed = true
	return snapshot, nil
}

func (s *stagedPolicyFiles) commit(configDir string) error {
	if s.rclonePath != "" {
		if err := os.Rename(s.rclonePath, filepath.Join(configDir, "rclone.conf")); err != nil {
			return err
		}
		s.rclonePath = ""
	}
	passwordTarget := filepath.Join(configDir, ".restic-password")
	if s.removePassword {
		if err := os.Remove(passwordTarget); err != nil && !os.IsNotExist(err) {
			return err
		}
		s.removePassword = false
	} else if s.passwordPath != "" {
		if err := os.Rename(s.passwordPath, passwordTarget); err != nil {
			return err
		}
		s.passwordPath = ""
	}
	return nil
}

func (s *stagedPolicyFiles) cleanup() {
	if s.rclonePath != "" {
		if err := os.Remove(s.rclonePath); err != nil && !os.IsNotExist(err) {
			log.Printf("remove staged rclone config failed: %v", err)
		}
	}
	if s.passwordPath != "" {
		if err := os.Remove(s.passwordPath); err != nil && !os.IsNotExist(err) {
			log.Printf("remove staged restic password failed: %v", err)
		}
	}
}

func (s *policyRollbackState) restore() {
	s.restoreConfig()
	s.restorePolicy()
}

func (s *policyRollbackState) restoreConfig() {
	s.rclone.restore()
	s.password.restore()
}

func (s *policyRollbackState) restorePolicy() {
	if s.oldPolicy == nil {
		if err := s.policyStore.DeletePolicy(); err != nil {
			log.Printf("remove new policy failed: %v", err)
		}
		return
	}
	if err := s.policyStore.SavePolicy(s.oldPolicy); err != nil {
		log.Printf("restore previous policy failed: %v", err)
	}
}

func (s *policyRollbackState) cleanup() {
	s.rclone.cleanup()
	s.password.cleanup()
}

func (s *fileSnapshot) restore() {
	if s.target == "" {
		return
	}
	if !s.existed {
		if err := os.Remove(s.target); err != nil && !os.IsNotExist(err) {
			log.Printf("remove new policy config file failed: %v", err)
		}
		return
	}
	if s.backup == "" {
		return
	}
	if err := os.Rename(s.backup, s.target); err != nil {
		log.Printf("restore previous policy config file failed: %v", err)
		return
	}
	s.backup = ""
}

func (s *fileSnapshot) cleanup() {
	if s.backup == "" {
		return
	}
	if err := os.Remove(s.backup); err != nil && !os.IsNotExist(err) {
		log.Printf("remove policy config rollback file failed: %v", err)
	}
	s.backup = ""
}

func writeSecureTempFile(dir string, pattern string, data []byte) (string, error) {
	file, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return "", err
	}
	path := file.Name()
	remove := true
	defer func() {
		if remove {
			_ = os.Remove(path)
		}
	}()

	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		return "", err
	}
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return "", err
	}
	if err := file.Close(); err != nil {
		return "", err
	}
	remove = false
	return path, nil
}

func (h *Handler) handleBackupNow(msg protocol.Message) {
	backupNow, err := protocol.ParsePayload[protocol.BackupNowPayload](&msg)
	if err != nil {
		log.Printf("parse backup_now failed: %v", err)
		h.sendTaskResultWithID(msg.ID, h.failedTaskResult(h.agentID, "parse backup_now: "+err.Error(), time.Now()))
		return
	}

	agentID := backupNow.AgentID
	if agentID == "" {
		agentID = h.agentID
	}
	if h.policyStore == nil {
		h.sendTaskResultWithID(msg.ID, h.failedTaskResult(agentID, "policy store not configured", time.Now()))
		return
	}

	policyPayload, err := h.policyStore.LoadPolicy()
	if err != nil {
		log.Printf("load policy failed: %v", err)
		h.sendTaskResultWithID(msg.ID, h.failedTaskResult(agentID, "load policy: "+err.Error(), time.Now()))
		return
	}
	if agentID == "" {
		agentID = policyPayload.AgentID
	}
	startErr := h.tasks.Start(msg.ID, taskTypeBackup, func(ctx context.Context) {
		h.runBackupForPolicy(ctx, msg.ID, agentID, policyPayload)
	})
	if startErr != nil {
		h.sendTaskResultWithID(msg.ID, h.failedTaskResult(agentID, startErr.Error(), time.Now()))
	}
}

func isValidMaintenanceOp(op string) bool {
	switch executor.MaintenanceOp(op) {
	case executor.OpUnlock, executor.OpCheck, executor.OpRepairIndex, executor.OpRepairSnapshots, executor.OpPrune:
		return true
	default:
		return false
	}
}

func (h *Handler) handleMaintenance(msg protocol.Message) {
	payload, err := protocol.ParsePayload[protocol.MaintenancePayload](&msg)
	if err != nil {
		log.Printf("parse maintenance failed: %v", err)
		h.sendTaskResultWithID(msg.ID, h.failedTypedTaskResult(h.agentID, "maintenance", "", "parse maintenance: "+err.Error(), time.Now()))
		return
	}

	agentID := payload.AgentID
	if agentID == "" {
		agentID = h.agentID
	}
	if !isValidMaintenanceOp(payload.Operation) {
		h.sendTaskResultWithID(msg.ID, h.failedTypedTaskResult(agentID, "maintenance", "", "invalid maintenance operation: "+payload.Operation, time.Now()))
		return
	}
	if h.policyStore == nil {
		h.sendTaskResultWithID(msg.ID, h.failedTypedTaskResult(agentID, "maintenance", "", "policy store not configured", time.Now()))
		return
	}

	policyPayload, err := h.policyStore.LoadPolicy()
	if err != nil {
		log.Printf("load policy failed: %v", err)
		h.sendTaskResultWithID(msg.ID, h.failedTypedTaskResult(agentID, "maintenance", "", "load policy: "+err.Error(), time.Now()))
		return
	}
	if agentID == "" {
		agentID = policyPayload.AgentID
	}

	op := executor.MaintenanceOp(payload.Operation)
	startErr := h.tasks.Start(msg.ID, taskTypeBackup, func(ctx context.Context) {
		startedAt := time.Now()
		if err := h.ensurePolicyFiles(policyPayload); err != nil {
			log.Printf("prepare policy files failed: %v", err)
			h.sendTaskResultWithID(msg.ID, h.failedTypedTaskResult(agentID, "maintenance", "", "prepare policy files: "+err.Error(), startedAt))
			return
		}
		cfg := executorConfigForPolicy(h.configDir, policyPayload)
		result := h.maintenanceRunner(ctx, cfg, op)
		h.sendTaskResultWithID(msg.ID, result.ToProtocol(agentID, startedAt))
	})
	if startErr != nil {
		h.sendTaskResultWithID(msg.ID, h.failedTypedTaskResult(agentID, "maintenance", "", startErr.Error(), time.Now()))
	}
}

func (h *Handler) runBackupForPolicy(ctx context.Context, messageID string, agentID string, policyPayload *protocol.PolicyPushPayload) {
	if policyPayload == nil {
		return
	}
	if agentID == "" {
		agentID = policyPayload.AgentID
	}

	startedAt := time.Now()
	if err := h.ensurePolicyFiles(policyPayload); err != nil {
		log.Printf("prepare policy files failed: %v", err)
		h.sendTaskResultWithID(messageID, h.failedTaskResult(agentID, "prepare policy files: "+err.Error(), startedAt))
		return
	}
	cfg := executorConfigForPolicy(h.configDir, policyPayload)
	if messageID == "" && ctx.Err() != nil {
		return
	}
	result := h.backupRunnerWithProgress(ctx, cfg, h.backupProgressCallback(messageID, agentID))
	if ctx.Err() == context.Canceled {
		result.Status = "cancelled"
		if result.ErrorLog == "" {
			result.ErrorLog = ctx.Err().Error()
		}
	}
	h.sendTaskResultWithID(messageID, result.ToProtocol(agentID, startedAt))

	if result.Status == "success" && len(result.Snapshots) > 0 {
		go h.warmSnapshotCache(context.Background(), cfg, result.Snapshots)
	}
}

func (h *Handler) warmSnapshotCache(ctx context.Context, cfg executor.ExecutorConfig, snapshots []executor.SnapshotInfo) {
	if h.snapshotCache == nil {
		return
	}

	liveSnapshotIDs := make([]string, 0, len(snapshots))
	for _, snapshot := range snapshots {
		if snapshot.ID != "" {
			liveSnapshotIDs = append(liveSnapshotIDs, snapshot.ID)
		}
	}
	if err := h.snapshotCache.Sync(liveSnapshotIDs); err != nil {
		log.Printf("sync snapshot cache failed: %v", err)
	}

	for _, snapshot := range snapshots {
		if snapshot.ID == "" || h.snapshotCache.Has(snapshot.ID) {
			continue
		}
		select {
		case <-ctx.Done():
			return
		default:
		}

		entries, err := h.snapshotBrowseRunner(ctx, cfg, snapshot.ID, "")
		if err != nil {
			log.Printf("warm snapshot cache %s failed: %v", snapshot.ID, err)
			continue
		}
		if err := h.snapshotCache.Put(snapshot.ID, entries); err != nil {
			log.Printf("write snapshot cache %s failed: %v", snapshot.ID, err)
		}
	}
}

func (h *Handler) backupProgressCallback(messageID string, agentID string) executor.ProgressCallback {
	var mu sync.Mutex
	var lastPhase string
	var lastSentAt time.Time
	var lastBytesDone int64
	var lastBytesAt time.Time
	var sentMeasuredProgress bool

	return func(phase string, progress *executor.BackupProgress) {
		now := time.Now()
		mu.Lock()
		hasMeasuredProgress := progress != nil
		if phase == lastPhase && !lastSentAt.IsZero() && now.Sub(lastSentAt) < backupProgressThrottleInterval && (!hasMeasuredProgress || sentMeasuredProgress) {
			mu.Unlock()
			return
		}

		payload := protocol.BackupProgressPayload{
			AgentID: agentID,
			Phase:   phase,
		}
		if progress != nil {
			payload.PercentDone = progress.PercentDone
			payload.TotalFiles = progress.TotalFiles
			payload.FilesDone = progress.FilesDone
			payload.TotalBytes = progress.TotalBytes
			payload.BytesDone = progress.BytesDone
			payload.CurrentFile = progress.CurrentFile
			if !lastBytesAt.IsZero() {
				bytesDelta := progress.BytesDone - lastBytesDone
				timeDelta := now.Sub(lastBytesAt)
				if bytesDelta > 0 && timeDelta > 0 {
					payload.BytesPerSec = int64(float64(bytesDelta) / timeDelta.Seconds())
				}
			}
		}

		h.sendBackupProgress(messageID, payload)
		lastPhase = phase
		lastSentAt = now
		if progress != nil {
			lastBytesDone = progress.BytesDone
			lastBytesAt = now
			sentMeasuredProgress = true
		}
		mu.Unlock()
	}
}

func (h *Handler) sendBackupProgress(messageID string, payload protocol.BackupProgressPayload) {
	msg, err := protocol.NewMessage(protocol.TypeBackupProgress, payload)
	if err != nil {
		log.Printf("create backup progress failed: %v", err)
		return
	}
	if messageID != "" {
		msg.ID = messageID
	}
	if err := h.sendMessage(*msg); err != nil {
		log.Printf("send backup progress failed: %v", err)
	}
}

func (h *Handler) sendPolicyAck(messageID string, agentID string, success bool, errorText string) {
	payload := protocol.PolicyAckPayload{
		AgentID: agentID,
		Success: success,
		Error:   errorText,
	}
	msg, err := protocol.NewMessage(protocol.TypePolicyAck, payload)
	if err != nil {
		log.Printf("create policy ack failed: %v", err)
		return
	}
	msg.ID = messageID
	h.sendMessage(*msg)
}

func (h *Handler) sendTaskResult(payload protocol.TaskResultPayload) {
	h.sendTaskResultWithID("", payload)
}

func (h *Handler) sendTaskResultWithID(messageID string, payload protocol.TaskResultPayload) {
	msg, err := protocol.NewMessage(protocol.TypeTaskResult, payload)
	if err != nil {
		log.Printf("create task result failed: %v", err)
		return
	}
	if messageID != "" {
		msg.ID = messageID
	}
	if err := h.sendMessage(*msg); err != nil {
		log.Printf("send task result failed: %v", err)
		h.persistPendingResult(messageID, payload)
	}
}

func (h *Handler) FlushPendingResults() {
	if h.policyStore == nil {
		return
	}
	h.pendingResultsMu.Lock()
	defer h.pendingResultsMu.Unlock()

	results, err := h.policyStore.LoadPendingResults()
	if err != nil {
		log.Printf("load pending results failed: %v", err)
		return
	}
	if len(results) == 0 {
		return
	}

	remaining := make([]policy.PendingTaskResult, 0)
	for _, result := range results {
		msg, err := protocol.NewMessage(protocol.TypeTaskResult, result.Payload)
		if err != nil {
			log.Printf("create pending task result failed: %v", err)
			remaining = append(remaining, result)
			continue
		}
		if result.MessageID != "" {
			msg.ID = result.MessageID
		}
		if err := h.sendMessage(*msg); err != nil {
			log.Printf("send pending task result failed: %v", err)
			remaining = append(remaining, result)
		}
	}

	if len(remaining) == 0 {
		if err := h.policyStore.ClearPendingResults(); err != nil {
			log.Printf("clear pending results failed: %v", err)
		}
		return
	}
	if err := h.policyStore.SavePendingResults(remaining); err != nil {
		log.Printf("save remaining pending results failed: %v", err)
	}
}

func (h *Handler) sendMessage(msg protocol.Message) error {
	if h.send == nil {
		return nil
	}
	return h.send(msg)
}

func (h *Handler) persistPendingResult(messageID string, result protocol.TaskResultPayload) {
	if h.policyStore == nil {
		return
	}
	h.pendingResultsMu.Lock()
	defer h.pendingResultsMu.Unlock()

	results, err := h.policyStore.LoadPendingResults()
	if err != nil {
		log.Printf("load pending results failed: %v", err)
		results = nil
	}
	results = append(results, policy.PendingTaskResult{MessageID: messageID, Payload: result})
	if err := h.policyStore.SavePendingResults(results); err != nil {
		log.Printf("save pending result failed: %v", err)
	}
}

func (h *Handler) failedTaskResult(agentID string, errorText string, startedAt time.Time) protocol.TaskResultPayload {
	return h.failedTypedTaskResult(agentID, "backup", "", errorText, startedAt)
}

func (h *Handler) failedTypedTaskResult(agentID string, taskType string, snapshotID string, errorText string, startedAt time.Time) protocol.TaskResultPayload {
	return executor.TaskResult{
		Type:       taskType,
		Status:     "failed",
		DurationMs: 0,
		SnapshotID: snapshotID,
		ErrorLog:   errorText,
	}.ToProtocol(agentID, startedAt)
}

func toExecutorRetention(retention protocol.RetentionPolicy) executor.RetentionPolicy {
	return executor.RetentionPolicy{
		KeepLast:    retention.KeepLast,
		KeepDaily:   retention.KeepDaily,
		KeepWeekly:  retention.KeepWeekly,
		KeepMonthly: retention.KeepMonthly,
	}
}

func executorConfigForPolicy(configDir string, policyPayload *protocol.PolicyPushPayload) executor.ExecutorConfig {
	return executor.ExecutorConfig{
		ConfigDir:   configDir,
		RepoPath:    policyPayload.Storage.RepoPath,
		BackupDirs:  append([]string(nil), policyPayload.BackupDirs...),
		Excludes:    append([]string(nil), policyPayload.ExcludePatterns...),
		Retention:   toExecutorRetention(policyPayload.Retention),
		RcloneArgs:  copyStringMap(policyPayload.Storage.RcloneArgs),
		PlainBackup: policyPayload.PlainBackup,
	}
}

// The saved policy, not the presence of a password file, is authoritative.
// Never enter a runner after a failed repair: restic treats a missing or empty
// password file as an explicit request for --insecure-no-password.
func (h *Handler) ensurePolicyFiles(p *protocol.PolicyPushPayload) error {
	h.configMu.Lock()
	defer h.configMu.Unlock()
	// Check even on the no-file-changes fast path: two policies can have
	// identical credentials but different revisions, schedules or directories.
	if h.pendingRevocation != nil || (p != nil && h.agentID != "" && p.AgentID != "" && p.AgentID != h.agentID) {
		return errors.New("policy no longer active for this agent")
	}
	if h.policyStore != nil {
		current, err := h.policyStore.LoadPolicy()
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(current, p) {
			return errors.New("policy changed before task start")
		}
	}
	staged, err := h.stagePolicyFiles(p)
	if err != nil {
		return err
	}
	defer staged.cleanup()
	return staged.commit(h.configDir)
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

func runBackup(ctx context.Context, cfg executor.ExecutorConfig) executor.TaskResult {
	return executor.NewExecutor(cfg).RunBackupJob(ctx)
}

func runBackupWithProgress(ctx context.Context, cfg executor.ExecutorConfig, progressFn executor.ProgressCallback) executor.TaskResult {
	return executor.NewExecutor(cfg).RunBackupJobWithProgress(ctx, progressFn)
}

func runMaintenance(ctx context.Context, cfg executor.ExecutorConfig, op executor.MaintenanceOp) executor.TaskResult {
	return executor.NewExecutor(cfg).RunMaintenanceJob(ctx, op)
}

type snapshotRunner interface {
	ListSnapshots(context.Context) ([]executor.SnapshotInfo, error)
	LsSnapshot(context.Context, string, ...string) ([]executor.SnapshotFileEntry, error)
	RestoreSnapshot(context.Context, string, string, []string) error
}

func snapshotRunnerForConfig(cfg executor.ExecutorConfig) snapshotRunner {
	conf := filepath.Join(cfg.ConfigDir, "rclone.conf")
	args := copyStringMap(cfg.RcloneArgs)
	if cfg.PlainBackup {
		return executor.PlainRunner{RcloneConfPath: conf, RepoPath: cfg.RepoPath, RcloneExtraArgs: args}
	}
	return executor.ResticRunner{
		RcloneConfPath:  conf,
		PasswordFile:    filepath.Join(cfg.ConfigDir, ".restic-password"),
		RepoPath:        cfg.RepoPath,
		RcloneExtraArgs: args,
	}
}

func runRestore(ctx context.Context, cfg executor.ExecutorConfig, snapshotID string, target string, includePaths []string) error {
	return snapshotRunnerForConfig(cfg).RestoreSnapshot(ctx, snapshotID, target, includePaths)
}

func runSnapshotList(ctx context.Context, cfg executor.ExecutorConfig) ([]executor.SnapshotInfo, error) {
	return snapshotRunnerForConfig(cfg).ListSnapshots(ctx)
}

func runSnapshotBrowse(ctx context.Context, cfg executor.ExecutorConfig, snapshotID string, path string) ([]executor.SnapshotFileEntry, error) {
	runner := snapshotRunnerForConfig(cfg)
	if path != "" {
		return runner.LsSnapshot(ctx, snapshotID, path)
	}
	return runner.LsSnapshot(ctx, snapshotID)
}

func (h *Handler) handleRestoreReq(msg protocol.Message) {
	req, err := protocol.ParsePayload[protocol.RestoreReqPayload](&msg)
	if err != nil {
		log.Printf("parse restore request failed: %v", err)
		h.sendTaskResultWithID(msg.ID, h.failedTypedTaskResult(h.agentID, "restore", "", "parse restore: "+err.Error(), time.Now()))
		return
	}
	if err := protocol.ValidateRestorePaths(req.Target, req.IncludePaths); err != nil {
		h.sendTaskResultWithID(msg.ID, h.failedTypedTaskResult(h.agentID, "restore", req.SnapshotID, err.Error(), time.Now()))
		return
	}
	if h.policyStore == nil {
		h.sendTaskResultWithID(msg.ID, h.failedTypedTaskResult(h.agentID, "restore", req.SnapshotID, "policy store not configured", time.Now()))
		return
	}

	policyPayload, err := h.policyStore.LoadPolicy()
	if err != nil {
		if os.IsNotExist(err) {
			h.sendTaskResultWithID(msg.ID, h.failedTypedTaskResult(h.agentID, "restore", req.SnapshotID, "no backup policy configured for this agent", time.Now()))
		} else {
			log.Printf("load policy failed: %v", err)
			h.sendTaskResultWithID(msg.ID, h.failedTypedTaskResult(h.agentID, "restore", req.SnapshotID, "load policy: "+err.Error(), time.Now()))
		}
		return
	}
	agentID := policyPayload.AgentID
	if agentID == "" {
		agentID = h.agentID
	}

	startErr := h.tasks.Start(msg.ID, taskTypeRestore, func(ctx context.Context) {
		startedAt := time.Now()
		if err := h.ensurePolicyFiles(policyPayload); err != nil {
			h.sendTaskResultWithID(msg.ID, h.failedTypedTaskResult(agentID, "restore", req.SnapshotID, "prepare policy files: "+err.Error(), startedAt))
			return
		}
		h.sendRestoreProgress(msg.ID, agentID, req.SnapshotID)
		err := h.restoreRunner(ctx, executorConfigForPolicy(h.configDir, policyPayload), req.SnapshotID, req.Target, req.IncludePaths)
		finishedAt := time.Now()
		result := protocol.TaskResultPayload{
			AgentID:    agentID,
			TaskType:   "restore",
			Status:     "success",
			SnapshotID: req.SnapshotID,
			DurationMs: finishedAt.Sub(startedAt).Milliseconds(),
			StartedAt:  startedAt,
			FinishedAt: finishedAt,
		}
		if err != nil {
			result.Status = "failed"
			result.ErrorLog = err.Error()
		}
		if ctx.Err() == context.Canceled {
			result.Status = "cancelled"
			if result.ErrorLog == "" {
				result.ErrorLog = ctx.Err().Error()
			}
		}
		h.sendTaskResultWithID(msg.ID, result)
	})
	if startErr != nil {
		h.sendTaskResultWithID(msg.ID, h.failedTypedTaskResult(agentID, "restore", req.SnapshotID, startErr.Error(), time.Now()))
	}
}

func (h *Handler) sendRestoreProgress(messageID string, agentID string, snapshotID string) {
	payload := protocol.RestoreProgressPayload{
		AgentID:    agentID,
		SnapshotID: snapshotID,
		Percent:    0,
	}
	msg, err := protocol.NewMessage(protocol.TypeRestoreProgress, payload)
	if err != nil {
		log.Printf("create restore progress failed: %v", err)
		return
	}
	msg.ID = messageID
	if err := h.sendMessage(*msg); err != nil {
		log.Printf("send restore progress failed: %v", err)
	}
}

func (h *Handler) handleSnapshotListReq(msg protocol.Message) {
	req, err := protocol.ParsePayload[protocol.SnapshotListReqPayload](&msg)
	agentID := h.agentID
	if err != nil {
		log.Printf("parse snapshot list request failed: %v", err)
		h.sendSnapshotListResp(msg.ID, agentID, nil, "parse snapshot list: "+err.Error())
		return
	}
	if req.AgentID != "" {
		agentID = req.AgentID
	}
	if h.policyStore == nil {
		h.sendSnapshotListResp(msg.ID, agentID, nil, "policy store not configured")
		return
	}

	policyPayload, err := h.policyStore.LoadPolicy()
	if err != nil {
		if os.IsNotExist(err) {
			h.sendSnapshotListResp(msg.ID, agentID, nil, "no backup policy configured for this agent")
		} else {
			log.Printf("load policy failed: %v", err)
			h.sendSnapshotListResp(msg.ID, agentID, nil, "load policy: "+err.Error())
		}
		return
	}
	if agentID == "" {
		agentID = policyPayload.AgentID
	}

	finalAgentID := agentID
	_ = h.tasks.Start(msg.ID, taskTypeQuery, func(ctx context.Context) {
		if err := h.ensurePolicyFiles(policyPayload); err != nil {
			h.sendSnapshotListResp(msg.ID, finalAgentID, nil, "prepare policy files: "+err.Error())
			return
		}
		snapshots, err := h.snapshotListRunner(ctx, executorConfigForPolicy(h.configDir, policyPayload))
		if err != nil {
			h.sendSnapshotListResp(msg.ID, finalAgentID, nil, err.Error())
			return
		}
		h.sendSnapshotListResp(msg.ID, finalAgentID, snapshotsToProtocol(snapshots), "")
	})
}

func (h *Handler) sendSnapshotListResp(messageID string, agentID string, snapshots []protocol.SnapshotInfo, errorText string) {
	payload := protocol.SnapshotListRespPayload{
		AgentID:   agentID,
		Snapshots: snapshots,
		Error:     errorText,
	}
	msg, err := protocol.NewMessage(protocol.TypeSnapshotListResp, payload)
	if err != nil {
		log.Printf("create snapshot list response failed: %v", err)
		return
	}
	msg.ID = messageID
	if err := h.sendMessage(*msg); err != nil {
		log.Printf("send snapshot list response failed: %v", err)
	}
}

func (h *Handler) snapshotEntriesForBrowse(ctx context.Context, cfg executor.ExecutorConfig, snapshotID string) ([]executor.SnapshotFileEntry, error) {
	useCache := h.snapshotCache != nil && snapshotID != "latest"
	if useCache {
		entries, ok, err := h.snapshotCache.Get(snapshotID)
		if err != nil {
			log.Printf("read snapshot cache %s failed: %v", snapshotID, err)
		} else if ok {
			// Plain backups mutate one mirror in place. A cached listing is
			// valid only while its completed marker is still current.
			if cfg.PlainBackup {
				snapshots, err := h.snapshotListRunner(ctx, cfg)
				if err != nil {
					return nil, err
				}
				if len(snapshots) != 1 || snapshots[0].ID != snapshotID {
					return nil, errors.New("plain snapshot is no longer available")
				}
			}
			return entries, nil
		}
	}

	entries, err := h.snapshotBrowseRunner(ctx, cfg, snapshotID, "")
	if err != nil {
		return nil, err
	}

	if useCache {
		if err := h.snapshotCache.Put(snapshotID, entries); err != nil {
			log.Printf("write snapshot cache %s failed: %v", snapshotID, err)
		}
	}
	return entries, nil
}

func (h *Handler) handleSnapshotBrowseReq(msg protocol.Message) {
	req, err := protocol.ParsePayload[protocol.SnapshotBrowseReqPayload](&msg)
	if err != nil {
		log.Printf("parse snapshot browse request failed: %v", err)
		h.sendSnapshotBrowseResp(msg.ID, "", nil, "parse snapshot browse: "+err.Error())
		return
	}
	if h.policyStore == nil {
		h.sendSnapshotBrowseResp(msg.ID, req.SnapshotID, nil, "policy store not configured")
		return
	}

	policyPayload, err := h.policyStore.LoadPolicy()
	if err != nil {
		if os.IsNotExist(err) {
			h.sendSnapshotBrowseResp(msg.ID, req.SnapshotID, nil, "no backup policy configured for this agent")
		} else {
			log.Printf("load policy failed: %v", err)
			h.sendSnapshotBrowseResp(msg.ID, req.SnapshotID, nil, "load policy: "+err.Error())
		}
		return
	}

	snapshotID := req.SnapshotID
	path := req.Path
	cfg := executorConfigForPolicy(h.configDir, policyPayload)
	_ = h.tasks.Start(msg.ID, taskTypeQuery, func(ctx context.Context) {
		if err := h.ensurePolicyFiles(policyPayload); err != nil {
			h.sendSnapshotBrowseResp(msg.ID, snapshotID, nil, "prepare policy files: "+err.Error())
			return
		}
		entries, err := h.snapshotEntriesForBrowse(ctx, cfg, snapshotID)
		if err != nil {
			h.sendSnapshotBrowseResp(msg.ID, snapshotID, nil, err.Error())
			return
		}

		if path != "" {
			entries = filterDirectChildren(entries, path)
		} else {
			entries = filterTopLevelEntries(entries)
		}

		protoEntries := make([]protocol.SnapshotFileEntry, len(entries))
		for i, entry := range entries {
			protoEntries[i] = protocol.SnapshotFileEntry{
				Path:  entry.Path,
				Type:  entry.Type,
				Size:  entry.Size,
				Mtime: entry.Mtime,
			}
		}
		h.sendSnapshotBrowseResp(msg.ID, snapshotID, protoEntries, "")
	})
}

func (h *Handler) sendSnapshotBrowseResp(messageID string, snapshotID string, entries []protocol.SnapshotFileEntry, errorText string) {
	payload := protocol.SnapshotBrowseRespPayload{
		SnapshotID: snapshotID,
		Entries:    entries,
		Error:      errorText,
	}
	if errorText == "" && len(entries) > 0 {
		raw, err := json.Marshal(payload)
		if err != nil {
			payload.Entries = nil
			payload.Error = "encode snapshot browse response: " + err.Error()
		} else if len(raw) > maxSnapshotBrowseResponseBytes {
			payload.Entries = nil
			payload.Error = "snapshot browse response too large; narrow the snapshot contents before browsing"
		}
	}
	msg, err := protocol.NewMessage(protocol.TypeSnapshotBrowseResp, payload)
	if err != nil {
		log.Printf("create snapshot browse response failed: %v", err)
		return
	}
	msg.ID = messageID
	if err := h.sendMessage(*msg); err != nil {
		log.Printf("send snapshot browse response failed: %v", err)
	}
}

func (h *Handler) handleCancelTask(msg protocol.Message) {
	payload, err := protocol.ParsePayload[protocol.CancelTaskPayload](&msg)
	if err != nil {
		log.Printf("parse cancel_task failed: %v", err)
		return
	}
	if payload.MessageID == "" {
		log.Printf("ignore cancel_task with empty message_id")
		return
	}
	if payload.AgentID != "" && h.agentID != "" && payload.AgentID != h.agentID {
		log.Printf("ignore cancel_task for agent %s on agent %s", payload.AgentID, h.agentID)
		return
	}
	if h.tasks.Cancel(payload.MessageID) {
		log.Printf("cancelled task %s", payload.MessageID)
	}
}

func filterDirectChildren(entries []executor.SnapshotFileEntry, parentPath string) []executor.SnapshotFileEntry {
	prefix := strings.TrimSuffix(parentPath, "/") + "/"
	var result []executor.SnapshotFileEntry
	for _, e := range entries {
		if !strings.HasPrefix(e.Path, prefix) {
			continue
		}
		rest := e.Path[len(prefix):]
		if rest == "" || strings.Contains(rest, "/") {
			continue
		}
		result = append(result, e)
	}
	return result
}

func filterTopLevelEntries(entries []executor.SnapshotFileEntry) []executor.SnapshotFileEntry {
	var result []executor.SnapshotFileEntry
	for _, e := range entries {
		path := strings.TrimPrefix(e.Path, "/")
		if path == "" || strings.Contains(path, "/") {
			continue
		}
		result = append(result, e)
	}
	return result
}

func (h *Handler) handleCollectLogsReq(msg protocol.Message) {
	req, err := protocol.ParsePayload[protocol.CollectLogsReqPayload](&msg)
	maxBytes := 5 * 1024 * 1024
	if err == nil && req.MaxBytes > 0 && req.MaxBytes < maxBytes {
		maxBytes = req.MaxBytes
	}

	logs := ""
	errorText := ""
	if h.logFile != "" {
		logs, err = collectLogsFromFile(h.logFile, maxBytes)
	} else {
		logs, err = collectLogs(defaultLogFile, maxBytes)
	}
	if err != nil {
		errorText = err.Error()
	}
	resp, err := protocol.NewMessage(protocol.TypeCollectLogsResp, protocol.CollectLogsRespPayload{
		Logs:  logs,
		Error: errorText,
	})
	if err != nil {
		log.Printf("create collect_logs response failed: %v", err)
		return
	}
	resp.ID = msg.ID
	if err := h.sendMessage(*resp); err != nil {
		log.Printf("send collect_logs response failed: %v", err)
	}
}

func snapshotsToProtocol(snapshots []executor.SnapshotInfo) []protocol.SnapshotInfo {
	result := make([]protocol.SnapshotInfo, 0, len(snapshots))
	for _, snapshot := range snapshots {
		result = append(result, protocol.SnapshotInfo{
			ID:    snapshot.ID,
			Time:  snapshot.Time,
			Paths: append([]string(nil), snapshot.Paths...),
			Size:  snapshot.Size,
		})
	}
	return result
}

func (h *Handler) handleDirBrowseReq(msg protocol.Message) {
	req, err := protocol.ParsePayload[protocol.DirBrowseReqPayload](&msg)
	if err != nil {
		log.Printf("parse directory browse request failed: %v", err)
		return
	}

	if req.Depth <= 0 || req.Depth > 3 {
		req.Depth = 2
	}

	entries, browseErr := h.browse("/", req.Path, req.Depth)
	payload := protocol.DirBrowseRespPayload{
		Path:    req.Path,
		Entries: entries,
	}
	if browseErr != nil {
		payload.Error = browseErr.Error()
		payload.Entries = nil
	}

	resp, err := protocol.NewMessage(protocol.TypeDirBrowseResp, payload)
	if err != nil {
		log.Printf("create directory browse response failed: %v", err)
		return
	}
	resp.ID = msg.ID

	if h.send == nil {
		return
	}
	if err := h.send(*resp); err != nil {
		log.Printf("send directory browse response failed: %v", err)
	}
}

func (h *Handler) handleDirSizeReq(msg protocol.Message) {
	req, err := protocol.ParsePayload[protocol.DirSizeReqPayload](&msg)
	if err != nil {
		log.Printf("parse directory size request failed: %v", err)
		return
	}

	size, sizeErr := h.dirSizeFunc("/", req.Path)
	payload := protocol.DirSizeRespPayload{
		Path: req.Path,
		Size: size,
	}
	if sizeErr != nil {
		payload.Error = sizeErr.Error()
	}

	resp, err := protocol.NewMessage(protocol.TypeDirSizeResp, payload)
	if err != nil {
		log.Printf("create directory size response failed: %v", err)
		return
	}
	resp.ID = msg.ID

	if h.send == nil {
		return
	}
	if err := h.send(*resp); err != nil {
		log.Printf("send directory size response failed: %v", err)
	}
}

func (h *Handler) handleVersionInfo(msg protocol.Message) {
	if h.updater == nil {
		return
	}
	info, err := protocol.ParsePayload[protocol.VersionInfoPayload](&msg)
	if err != nil {
		log.Printf("parse version info failed: %v", err)
		return
	}
	if info.Version == h.agentVersion {
		return
	}
	log.Printf("master version %s differs from agent version %s, starting update", info.Version, h.agentVersion)
	go func() {
		if err := h.updater.Update(info.Version, info.GitHubRepo); err != nil {
			log.Printf("self-update to %s failed: %v", info.Version, err)
		}
	}()
}

func (h *Handler) handleUpdateAgent(msg protocol.Message) {
	if h.updater == nil {
		return
	}
	info, err := protocol.ParsePayload[protocol.UpdateAgentPayload](&msg)
	if err != nil {
		log.Printf("parse update agent failed: %v", err)
		return
	}
	log.Printf("master requested update to %s", info.Version)
	go func() {
		if err := h.updater.Update(info.Version, info.GitHubRepo); err != nil {
			log.Printf("self-update to %s failed: %v", info.Version, err)
		}
	}()
}
