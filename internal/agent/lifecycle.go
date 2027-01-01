package agent

import (
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/J2026-dev/auto_backup/internal/agent/executor"
	"github.com/J2026-dev/auto_backup/pkg/protocol"
)

// Shutdown is terminal. Cron callbacks already dispatched must pass both
// schedule ownership and task admission before they can start any work.
func (h *Handler) Shutdown(ctx context.Context) error {
	h.configMu.Lock()
	if !h.stopped {
		h.stopped = true
		if h.scheduledPolicy != nil {
			h.removeScheduleLocked(h.scheduledPolicy.AgentID)
		}
		if s, ok := h.scheduler.(interface{ Stop() }); ok {
			s.Stop()
		}
	}
	h.configMu.Unlock()
	return h.tasks.shutdown(ctx)
}

func (h *Handler) requestUpdate(version, repo string) {
	if !h.tasks.update(10*time.Minute, func() {
		if err := h.updater.Update(version, repo); err != nil {
			log.Printf("self-update to %s failed: %v", version, err)
		}
	}) {
		log.Printf("skipping update while updating or stopping")
	}
}

// The canonical files are still reconciled for installed agents. Never give
// their mutable paths to a runner: restic and rclone reopen them in later
// phases, potentially after a different policy has been installed.
func (h *Handler) prepareTask(ctx context.Context, p *protocol.PolicyPushPayload) (executor.ExecutorConfig, func(), error) {
	h.configMu.Lock()
	defer h.configMu.Unlock()
	var cfg executor.ExecutorConfig
	if err := ctx.Err(); err != nil {
		return cfg, nil, err
	}
	if h.stopped {
		return cfg, nil, errTaskDraining
	}
	if err := h.ensurePolicyFilesLocked(p); err != nil {
		return cfg, nil, err
	}
	dir, err := os.MkdirTemp(h.configDir, ".task-*")
	if err != nil {
		return cfg, nil, err
	}
	cleanup := func() {
		if err := os.RemoveAll(dir); err != nil {
			log.Printf("remove private task credentials: %v", err)
		}
	}
	staged, err := stagePolicyFilesIn(dir, p)
	if err == nil {
		err = staged.commit(dir)
	}
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		cleanup()
		return cfg, nil, err
	}
	cfg = executorConfigForPolicy(dir, p)
	cfg.CacheDir = filepath.Join(h.configDir, ".cache")
	return cfg, cleanup, nil
}

func (h *Handler) taskResult(ctx context.Context, id string, payload protocol.TaskResultPayload) {
	if err := ctx.Err(); err != nil {
		payload.Status = "cancelled"
		payload.Snapshots = nil
		if payload.ErrorLog == "" {
			payload.ErrorLog = err.Error()
		}
	}
	h.sendTaskResultWithID(id, payload)
}

func (h *Handler) runMaintenanceForPolicy(ctx context.Context, id, agentID string, p *protocol.PolicyPushPayload, op executor.MaintenanceOp) {
	started := time.Now()
	cfg, cleanup, err := h.prepareTask(ctx, p)
	if err != nil {
		h.taskResult(ctx, id, h.failedTypedTaskResult(agentID, "maintenance", "", "prepare policy files: "+err.Error(), started))
		return
	}
	result := h.maintenanceRunner(ctx, cfg, op)
	cleanup()
	h.taskResult(ctx, id, result.ToProtocol(agentID, started))
}

func (h *Handler) loadTaskPolicy(agentID string) (*protocol.PolicyPushPayload, error) {
	if agentID != "" && h.agentID != "" && agentID != h.agentID {
		return nil, errors.New("task agent mismatch")
	}
	p, err := h.policyStore.LoadPolicy()
	if err != nil {
		return nil, err
	}
	if p.AgentID != "" && ((agentID != "" && p.AgentID != agentID) || (h.agentID != "" && h.agentID != p.AgentID)) {
		return nil, errors.New("policy agent mismatch")
	}
	return p, nil
}
