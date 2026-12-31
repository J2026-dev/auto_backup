package api

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"sync"
	"time"

	"gorm.io/gorm"

	"github.com/J2026-dev/auto_backup/internal/master/commands"
	"github.com/J2026-dev/auto_backup/internal/master/db"
	"github.com/J2026-dev/auto_backup/internal/master/events"
	"github.com/J2026-dev/auto_backup/pkg/protocol"
)

type PolicyPusherHub interface {
	IsOnline(agentID string) bool
	Send(agentID string, msg interface{}) error
}

type PolicyLookupFunc func(agentID string) (*protocol.Message, bool)
type PolicyCommandLookupFunc func(agentID string) (*CurrentPolicyCommand, bool)

type PolicyChangedPusher struct {
	DB            *db.Database
	Hub           PolicyPusherHub
	Lookup        PolicyLookupFunc
	CommandLookup PolicyCommandLookupFunc
	Commands      *commands.Service
	mu            sync.Mutex
}

func NewPolicyChangedPusher(database *db.Database, hub PolicyPusherHub, lookup PolicyLookupFunc) *PolicyChangedPusher {
	return &PolicyChangedPusher{
		DB:            database,
		Hub:           hub,
		Lookup:        lookup,
		CommandLookup: CurrentPolicyCommandLookup(database),
	}
}

func (p *PolicyChangedPusher) Handle(event events.Event) {
	if p == nil || p.Hub == nil || eventAction(event.Payload) == "ack" {
		return
	}
	agentID := eventAgentID(event.Payload)
	if agentID == "" || !p.Hub.IsOnline(agentID) {
		return // DELETE already committed the tombstone, even without subscribers.
	}
	if eventAction(event.Payload) == "reconcile" && !p.needsReconcile(agentID) {
		return
	}
	ctx := context.Background()
	if p.Commands == nil {
		if msg, ok := p.preparePolicy(ctx, agentID); ok && msg != nil {
			if err := p.Hub.Send(agentID, *msg); err != nil {
				log.Printf("push policy to agent %s failed: %v", agentID, err)
			}
		}
		return
	}
	if p.EnsureDurableCommand(ctx, agentID) {
		if err := p.Commands.DispatchNewPendingForAgent(ctx, agentID, 10); err != nil {
			log.Printf("dispatch policy command for agent %s failed: %v", agentID, err)
		}
	}
}

// A failed send, negative ACK, or lost ACK must not require a disconnect.
// Check on heartbeat without replaying dispatched backup/restore commands.
func (p *PolicyChangedPusher) needsReconcile(agentID string) bool {
	if p.Commands == nil || p.DB == nil || p.DB.DB == nil {
		return false
	}
	var pending bool
	err := p.DB.DB.Raw(`SELECT EXISTS (
		SELECT 1 FROM policy_deliveries d WHERE d.agent_id = ? AND d.deleted_policy_id <> ''
		AND NOT EXISTS (SELECT 1 FROM agent_commands c WHERE c.agent_id = d.agent_id
			AND c.message_id = d.revoke_message_id AND c.status = ?)
	) OR EXISTS (SELECT 1 FROM backup_policies WHERE agent_id = ? AND synced = ?)`,
		agentID, commands.CommandStatusSucceeded, agentID, false).Scan(&pending).Error
	if err != nil {
		log.Printf("check policy reconciliation for agent %s failed: %v", agentID, err)
	}
	return err == nil && pending
}

func (p *PolicyChangedPusher) EnsureDurableCommand(ctx context.Context, agentID string) bool {
	if p == nil || p.Commands == nil || agentID == "" {
		return false
	}
	_, ready := p.preparePolicy(ctx, agentID)
	return ready
}

func (p *PolicyChangedPusher) preparePolicy(ctx context.Context, agentID string) (*protocol.Message, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.DB == nil || p.DB.DB == nil {
		if p.Commands == nil && p.Lookup != nil {
			return p.Lookup(agentID)
		}
		return nil, false
	}

	// Building the payload can read secrets and agent capabilities. Do it
	// outside the write transaction, then validate the exact source version
	// inside it. A delayed event/lookup is never authority to clear an agent.
	var current *CurrentPolicyCommand
	if p.Lookup != nil && (p.Commands == nil || p.CommandLookup == nil) {
		// Preserve the supplied direct lookup and its ACK tracker. Capture the
		// source before the callback and recheck it inside the transaction.
		var source db.BackupPolicy
		if err := p.DB.DB.WithContext(ctx).Select("id", "storage_id", "updated_at").
			Where("agent_id = ? AND synced = ?", agentID, false).Order("updated_at DESC").First(&source).Error; err == nil {
			if msg, ok := p.Lookup(agentID); ok {
				current = &CurrentPolicyCommand{AgentID: agentID, PolicyID: source.ID,
					StorageID: source.StorageID, PolicyUpdatedAt: source.UpdatedAt, Message: msg}
			}
		}
	} else if p.CommandLookup != nil {
		if cmd, ok := p.CommandLookup(agentID); ok {
			current = cmd
		}
	}
	var msg *protocol.Message
	var ready bool
	now := p.now()
	err := p.DB.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var live db.BackupPolicy
		err := tx.Select("id", "storage_id", "updated_at", "synced").Where("agent_id = ?", agentID).
			Order("synced ASC, updated_at DESC").First(&live).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			msg, ready, err = p.prepareRevocation(tx, agentID, now)
			return err
		}
		if err != nil {
			return err
		}
		if live.Synced {
			return retirePolicyCommands(tx, agentID, "no current policy; stale policy push command retired", now)
		}
		if p.Commands != nil {
			// Reconnect dispatches the queue even if lookup fails. Retire only
			// rows that cannot belong to the live version, never a newer lookup.
			stale := tx.Where(`(policy_id IS NULL OR policy_id <> ? OR storage_id IS NULL OR storage_id <> ?
				OR policy_updated_at IS NULL OR policy_updated_at <> ? OR deadline_at <= ?)`,
				live.ID, live.StorageID, live.UpdatedAt, now)
			if err := retirePolicyCommands(stale, agentID, "stale policy push command retired; superseded by current policy", now); err != nil {
				return err
			}
			var count int64
			if err := activePolicyCommands(tx, agentID).Count(&count).Error; err != nil {
				return err
			}
			if count > 0 {
				ready = true
				return nil
			}
		}
		if current == nil || current.Message == nil || current.AgentID != agentID ||
			current.PolicyID != live.ID || current.StorageID != live.StorageID || !current.PolicyUpdatedAt.Equal(live.UpdatedAt) {
			return nil
		}
		state, err := db.AdvancePolicyDelivery(tx, agentID, "")
		if err != nil {
			return err
		}
		payload, err := protocol.ParsePayload[protocol.PolicyPushPayload](current.Message)
		if err != nil {
			return err
		}
		if current.Message.Type != protocol.TypePolicyPush || payload.Revoked || payload.AgentID != agentID {
			return errors.New("policy lookup returned a mismatched message")
		}
		payload.PolicyID, payload.Revision = live.ID, state.Revision
		out := *current.Message // preserve the tracked message ID
		out.Payload, err = json.Marshal(payload)
		if err != nil {
			return err
		}
		msg, ready = &out, true
		return p.enqueue(tx, now, commands.CreateCommandInput{
			AgentID: agentID, Type: protocol.TypePolicyPush, Message: out,
			PolicyID: live.ID, PolicyUpdatedAt: &live.UpdatedAt, StorageID: live.StorageID,
		})
	})
	if current != nil && current.Message != nil && (err != nil || msg == nil || msg.ID != current.Message.ID) {
		defaultPolicyPushTracker.Delete(current.Message.ID)
	}
	if err != nil {
		log.Printf("prepare policy for agent %s failed: %v", agentID, err)
		return nil, false
	}
	return msg, ready
}

func (p *PolicyChangedPusher) prepareRevocation(tx *gorm.DB, agentID string, now time.Time) (*protocol.Message, bool, error) {
	var state db.PolicyDelivery
	err := tx.First(&state, "agent_id = ?", agentID).Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, false, err
	}
	if state.DeletedPolicyID == "" {
		return nil, false, retirePolicyCommands(tx, agentID, "no current policy; stale policy push command retired", now)
	}
	if state.RevokeMessageID != "" {
		// Only this exact revoke can be replayed in the absence of a live policy.
		if err := retirePolicyCommands(tx.Where("message_id <> ?", state.RevokeMessageID), agentID, "superseded by policy revocation", now); err != nil {
			return nil, false, err
		}
		var cmd db.AgentCommand
		err := tx.First(&cmd, "agent_id = ? AND message_id = ? AND type = ?", agentID, state.RevokeMessageID, protocol.TypePolicyPush).Error
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, false, err
		}
		switch cmd.Status {
		case commands.CommandStatusSucceeded:
			return nil, false, nil
		case commands.CommandStatusPending, commands.CommandStatusDispatched, commands.CommandStatusRunning:
			if cmd.DeadlineAt == nil || cmd.DeadlineAt.After(now) {
				return nil, true, nil
			}
		}
	}
	if err := retirePolicyCommands(tx, agentID, "superseded by policy revocation", now); err != nil {
		return nil, false, err
	}
	// Legacy agents understand policy_push: empty schedule disables backup,
	// plain mode disables check, and a syntactically valid but unusable remote
	// replaces credentials. Upgraded agents consume only the explicit revoke.
	msg, err := protocol.NewMessage(protocol.TypePolicyPush, protocol.PolicyPushPayload{
		AgentID: agentID, PolicyID: state.DeletedPolicyID, Revision: state.Revision, Revoked: true,
		PlainBackup: true, Storage: protocol.StorageConfig{RcloneType: protocol.RevokedRcloneType},
	})
	if err != nil || p.Commands == nil {
		return msg, err == nil, err
	}
	// A nil PolicyUpdatedAt lets CompletePolicyAck finish this command but
	// prevents durableTrackedPolicyPush from ever marking a policy synced.
	err = p.enqueue(tx, now, commands.CreateCommandInput{
		AgentID: agentID, Type: protocol.TypePolicyPush, Message: *msg, PolicyID: state.DeletedPolicyID,
	})
	if err != nil {
		return nil, false, err
	}
	err = tx.Model(&state).Update("revoke_message_id", msg.ID).Error
	return msg, true, err
}

// Use only the caller's transaction here: CreateCommand on the service would
// acquire another SQLite writer. Policy pushes have no TaskHistory row.
func (p *PolicyChangedPusher) enqueue(tx *gorm.DB, now time.Time, input commands.CreateCommandInput) error {
	if p.Commands == nil {
		return nil
	}
	if input.AgentID == "" || input.Message.ID == "" || input.Message.Type != protocol.TypePolicyPush {
		return errors.New("invalid policy command")
	}
	raw, err := json.Marshal(input.Message)
	if err != nil {
		return err
	}
	encrypted, err := db.Encrypt(string(raw), p.DB.MasterKey)
	if err != nil {
		return err
	}
	deadline := commands.DeadlineForType(protocol.TypePolicyPush, now)
	return tx.Create(&db.AgentCommand{
		AgentID: input.AgentID, Type: protocol.TypePolicyPush, Status: commands.CommandStatusPending,
		MessageID: input.Message.ID, Payload: encrypted, DeadlineAt: &deadline,
		PolicyID: input.PolicyID, StorageID: input.StorageID, PolicyUpdatedAt: input.PolicyUpdatedAt,
	}).Error
}

func activePolicyCommands(tx *gorm.DB, agentID string) *gorm.DB {
	return tx.Model(&db.AgentCommand{}).Where("agent_id = ? AND type = ? AND status IN ?", agentID, protocol.TypePolicyPush,
		[]string{commands.CommandStatusPending, commands.CommandStatusDispatched, commands.CommandStatusRunning})
}

func retirePolicyCommands(tx *gorm.DB, agentID, reason string, now time.Time) error {
	return activePolicyCommands(tx, agentID).Updates(map[string]any{
		"status": commands.CommandStatusFailed, "error_message": reason, "completed_at": now,
	}).Error
}

func (p *PolicyChangedPusher) now() time.Time {
	if p != nil && p.Commands != nil && p.Commands.Now != nil {
		return p.Commands.Now()
	}
	return time.Now()
}

func eventAction(payload any) string {
	switch value := payload.(type) {
	case map[string]any:
		if action, ok := value["action"].(string); ok {
			return action
		}
	}
	return ""
}
