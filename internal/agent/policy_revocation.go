package agent

import (
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"reflect"

	"github.com/J2026-dev/auto_backup/pkg/protocol"
)

// All transitions (including retries) are serialized by configMu. Revisions
// are per agent, not per policy: an offline agent may miss a whole create/delete
// cycle and still have an older policy ID installed when the revoke arrives.
func (h *Handler) validatePolicyChange(current, next *protocol.PolicyPushPayload) error {
	if next == nil || next.AgentID == "" || (h.agentID != "" && next.AgentID != h.agentID) {
		return errors.New("policy agent mismatch")
	}
	if next.Revision < 0 || (next.Revision > 0 && next.PolicyID == "") {
		return errors.New("invalid policy revision")
	}
	if next.Revoked {
		if next.Revision == 0 || next.Schedule != "" || len(next.BackupDirs) != 0 || next.ResticPassword != "" {
			return errors.New("invalid policy revocation")
		}
	} else if next.Storage.RcloneType == protocol.RevokedRcloneType {
		return errors.New("reserved policy backend")
	}
	if h.pendingRevocation != nil {
		current = h.pendingRevocation
	}
	if current == nil {
		return nil
	}
	if current.AgentID != "" && current.AgentID != next.AgentID {
		// An explicitly re-enrolled agent may install its own policy. Never
		// allow a revoke to remove another agent's saved configuration.
		if next.Revoked || h.agentID == "" {
			return errors.New("saved policy agent mismatch")
		}
		return nil
	}
	if next.Revision < current.Revision {
		return errors.New("stale policy revision")
	}
	// Unversioned legacy masters may push multiple updates, but only until
	// this agent has accepted its first versioned policy or revocation.
	if next.Revision > 0 && next.Revision == current.Revision {
		if next.PolicyID != current.PolicyID || next.Revoked != current.Revoked ||
			(!next.Revoked && !reflect.DeepEqual(current, next)) {
			return errors.New("conflicting policy revision")
		}
	}
	return nil
}

func (h *Handler) revokePolicyLocked(p *protocol.PolicyPushPayload, persisted bool) error {
	// Stop first, even if the disk is temporarily unwritable. Until the fence
	// is durable, block queued tasks and reject old pushes in memory as well.
	h.pendingRevocation = p
	h.tasks.revokeAll()
	h.removeScheduleLocked(p.AgentID)
	var err error
	if persisted {
		err = h.policyStore.DeletePolicy()
	} else {
		err = h.policyStore.RevokePolicy(p)
	}
	if err != nil {
		return err
	}
	h.pendingRevocation = nil
	// These are the only two generated credential files. Never remove the
	// directory, agent enrollment, pending task results, or snapshot data.
	return errors.Join(removePolicyFile(h.configDir, "rclone.conf"), removePolicyFile(h.configDir, ".restic-password"))
}

func removePolicyFile(dir, name string) error {
	path := filepath.Join(dir, name)
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return &os.PathError{Op: "remove policy file", Path: path, Err: os.ErrInvalid}
	}
	return os.Remove(path)
}

func (h *Handler) removeScheduleLocked(agentID string) {
	h.scheduledPolicy = nil
	if h.cancelScheduled != nil {
		h.cancelScheduled()
	}
	if h.scheduler != nil {
		h.scheduler.RemoveJob(agentID)
		h.scheduler.RemoveJob(checkJobKey(agentID))
	}
}

func (h *Handler) installScheduleLocked(p *protocol.PolicyPushPayload) error {
	if h.scheduler == nil {
		return nil
	}
	if p.Schedule == "" {
		h.removeScheduleLocked(p.AgentID)
		return nil
	}
	if err := h.scheduler.UpdateSchedule(p.AgentID, p.Schedule, h.scheduledJob(p, false)); err != nil {
		return err
	}
	// Recreating while the agent was offline may deliver only the new policy.
	if h.scheduledPolicy != nil && h.scheduledPolicy.PolicyID != p.PolicyID && h.cancelScheduled != nil {
		h.cancelScheduled()
	}
	h.scheduledPolicy = p
	h.updatePeriodicCheckSchedule(p.AgentID, p)
	return nil
}

// cron.Remove cannot recall a callback it already handed to a goroutine.
// Check ownership before claiming the backup slot and once more in the worker.
// Only the scheduled task gets this cancellation handle, never a manual job.
func (h *Handler) scheduledJob(p *protocol.PolicyPushPayload, check bool) func() {
	return func() {
		h.configMu.Lock()
		defer h.configMu.Unlock()
		if p == nil || h.scheduledPolicy != p {
			return
		}
		kind := taskTypeBackup
		if check {
			kind = taskTypeMaintenance
		}
		err := h.tasks.start("", kind, p.PlainBackup, func(parent context.Context) {
			h.configMu.Lock()
			if h.scheduledPolicy != p {
				h.configMu.Unlock()
				return
			}
			ctx, cancel := context.WithCancel(parent)
			h.cancelScheduled = cancel
			h.configMu.Unlock()
			defer func() {
				cancel()
				h.configMu.Lock()
				h.cancelScheduled = nil
				h.configMu.Unlock()
			}()
			if check {
				h.runCheckForPolicy(ctx, p.AgentID, p)
			} else {
				h.runBackupForPolicy(ctx, "", p.AgentID, p)
			}
		})
		if err != nil {
			log.Printf("scheduled task skipped: %v", err)
		}
	}
}
