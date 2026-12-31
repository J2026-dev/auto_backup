package api

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/J2026-dev/auto_backup/internal/master/commands"
	"github.com/J2026-dev/auto_backup/internal/master/db"
	"github.com/J2026-dev/auto_backup/internal/master/events"
	"github.com/J2026-dev/auto_backup/pkg/protocol"
	"github.com/J2026-dev/auto_backup/pkg/rcloneconfig"
)

func policyDeliveryEvent(agentID, action string) events.Event {
	return events.Event{Type: events.PolicyChanged, Payload: map[string]any{"agent_id": agentID, "action": action}}
}

func policyDeliveryPayload(t *testing.T, msg protocol.Message) protocol.PolicyPushPayload {
	t.Helper()
	require.Equal(t, protocol.TypePolicyPush, msg.Type)
	p, err := protocol.ParsePayload[protocol.PolicyPushPayload](&msg)
	require.NoError(t, err)
	return *p
}

func TestPolicyRevocationOfflineReconnectSingleWriterAndAck(t *testing.T) {
	s := setupTestPolicyAPI(t)
	a := createPolicyTestAgent(t, s.database)
	storage := createPolicyTestStorage(t, s.database)
	id := createPolicy(t, s.router, a.ID, storage.ID)["id"].(string)
	hub := &fakeCommandHub{online: map[string]bool{}}
	sqlDB, err := s.database.DB.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	p := NewPolicyChangedPusher(s.database, hub, nil)
	p.Commands = commands.NewService(s.database, hub)
	require.True(t, p.EnsureDurableCommand(ctx, a.ID))
	var push db.AgentCommand
	require.NoError(t, s.database.DB.First(&push, "policy_id = ?", id).Error)
	require.NotContains(t, push.Payload, "backup_dirs")
	s.bus.Subscribe(events.PolicyChanged, p.Handle)
	require.Equal(t, http.StatusNoContent, deleteJSON(t, s.router, "/api/policies/"+id).Code)
	require.Empty(t, hub.sent)
	var retired db.AgentCommand
	require.NoError(t, s.database.DB.First(&retired, "id = ?", push.ID).Error)
	require.Equal(t, commands.CommandStatusFailed, retired.Status)

	// A new master, no in-memory tracker or event replay. The original push
	// may have expired long before the agent comes back online.
	require.NoError(t, sqlDB.Close())
	reopened, err := db.New(s.database.DataDir)
	require.NoError(t, err)
	sqlDB, err = reopened.DB.DB()
	require.NoError(t, err)
	defer sqlDB.Close()
	sqlDB.SetMaxOpenConns(1)
	hub.online[a.ID] = true
	p = NewPolicyChangedPusher(reopened, hub, nil)
	p.Commands = commands.NewService(reopened, hub)
	require.True(t, p.EnsureDurableCommand(ctx, a.ID))
	require.True(t, p.EnsureDurableCommand(ctx, a.ID))
	require.NoError(t, p.Commands.DispatchPendingForAgent(ctx, a.ID, 20))
	require.Len(t, hub.sent, 1)
	msg := hub.sent[0].message
	revoke := policyDeliveryPayload(t, msg)
	require.True(t, revoke.Revoked)
	require.Equal(t, id, revoke.PolicyID)
	require.Equal(t, a.ID, revoke.AgentID)
	require.Greater(t, revoke.Revision, int64(1))
	// An old agent ignores the three new fields. Its original push handler
	// must still be able to render the inert remote and remove BOTH jobs.
	require.Empty(t, revoke.Schedule)
	require.True(t, revoke.PlainBackup)
	require.Empty(t, revoke.BackupDirs)
	require.Empty(t, revoke.ResticPassword)
	require.Empty(t, revoke.Storage.RcloneConfig)
	require.Equal(t, protocol.RevokedRcloneType, revoke.Storage.RcloneType)
	_, err = rcloneconfig.Render(revoke.Storage.RcloneType, revoke.Storage.RcloneConfig, false)
	require.NoError(t, err)
	var cmd db.AgentCommand
	require.NoError(t, reopened.DB.First(&cmd, "message_id = ?", msg.ID).Error)
	require.Nil(t, cmd.PolicyUpdatedAt)
	require.NotContains(t, cmd.Payload, "revoked")
	require.NoError(t, p.Commands.DispatchPendingForAgent(ctx, a.ID, 20))
	require.Len(t, hub.sent, 2)
	require.Equal(t, msg.ID, hub.sent[1].message.ID)
	ack := NewPolicyAckProcessorWithTracker(reopened, NewPolicyPushTracker(), p.Commands)
	ok := policyAckMessageWithID(t, msg.ID, protocol.PolicyAckPayload{AgentID: a.ID, Success: true})
	require.NoError(t, ack(a.ID, *ok))
	require.NoError(t, ack(a.ID, *ok))
	require.False(t, p.EnsureDurableCommand(ctx, a.ID))
	require.False(t, p.needsReconcile(a.ID))
}

func TestPolicyRevocationRetryFailuresTimeoutAndRecreation(t *testing.T) {
	s := setupTestPolicyAPI(t)
	a := createPolicyTestAgent(t, s.database)
	storage := createPolicyTestStorage(t, s.database)
	hub := &fakeCommandHub{online: map[string]bool{a.ID: true}}
	p := NewPolicyChangedPusher(s.database, hub, nil)
	p.Commands = commands.NewService(s.database, hub)
	now := time.Now()
	p.Commands.Now = func() time.Time { return now }
	s.bus.Subscribe(events.PolicyChanged, p.Handle)
	ack := NewPolicyAckProcessorWithTracker(s.database, NewPolicyPushTracker(), p.Commands)
	id := createPolicy(t, s.router, a.ID, storage.ID)["id"].(string)
	require.Len(t, hub.sent, 1)
	old := hub.sent[0].message
	hub.sendErr = errors.New("connection lost")
	require.Equal(t, http.StatusNoContent, deleteJSON(t, s.router, "/api/policies/"+id).Code)
	hub.sendErr = nil
	tick := policyDeliveryEvent(a.ID, "reconcile")
	p.Handle(tick)
	p.Handle(tick)
	require.Len(t, hub.sent, 2)
	first := hub.sent[1].message
	revoke := policyDeliveryPayload(t, first)
	require.True(t, revoke.Revoked)
	require.Greater(t, revoke.Revision, policyDeliveryPayload(t, old).Revision)
	require.NoError(t, ack(a.ID, *policyAckMessageWithID(t, first.ID, protocol.PolicyAckPayload{Error: "cleanup failed"})))
	p.Handle(tick)
	require.Len(t, hub.sent, 3)
	second := hub.sent[2].message
	require.NotEqual(t, first.ID, second.ID)
	require.Equal(t, revoke, policyDeliveryPayload(t, second))
	now = commands.DeadlineForType(protocol.TypePolicyPush, now).Add(time.Second)
	p.Handle(tick)
	require.Len(t, hub.sent, 4)
	third := hub.sent[3].message
	require.NotEqual(t, second.ID, third.ID)
	require.Equal(t, revoke, policyDeliveryPayload(t, third))

	newID := createPolicy(t, s.router, a.ID, storage.ID)["id"].(string)
	require.Len(t, hub.sent, 5)
	replacement := hub.sent[4].message
	payload := policyDeliveryPayload(t, replacement)
	require.False(t, payload.Revoked)
	require.Equal(t, newID, payload.PolicyID)
	require.Greater(t, payload.Revision, revoke.Revision)
	for _, stale := range []protocol.Message{old, first, second, third} {
		require.NoError(t, ack(a.ID, *policyAckMessageWithID(t, stale.ID, protocol.PolicyAckPayload{Success: true})))
	}
	var live db.BackupPolicy
	require.NoError(t, s.database.DB.First(&live, "id = ?", newID).Error)
	require.False(t, live.Synced)
	require.NoError(t, ack(a.ID, *policyAckMessageWithID(t, replacement.ID, protocol.PolicyAckPayload{Success: true})))
	p.Handle(policyDeliveryEvent(a.ID, "deleted")) // old event, not authority
	require.False(t, p.EnsureDurableCommand(context.Background(), a.ID))
	require.NoError(t, p.Commands.DispatchPendingForAgent(context.Background(), a.ID, 20))
	require.Len(t, hub.sent, 5)
}

func TestPolicyRevocationRequiresCommittedDeleteAndCurrentLookup(t *testing.T) {
	s := setupTestPolicyAPI(t)
	a := createPolicyTestAgent(t, s.database)
	storage := createPolicyTestStorage(t, s.database)
	hub := &fakeCommandHub{online: map[string]bool{a.ID: true}}
	p := NewPolicyChangedPusher(s.database, hub, nil)
	p.Commands = commands.NewService(s.database, hub)
	p.Handle(policyDeliveryEvent(a.ID, "deleted"))
	require.Empty(t, hub.sent)
	id := createPolicy(t, s.router, a.ID, storage.ID)["id"].(string)
	lookup := p.CommandLookup
	p.CommandLookup = func(string) (*CurrentPolicyCommand, bool) { return nil, false }
	p.Handle(policyDeliveryEvent(a.ID, "deleted"))
	require.Empty(t, hub.sent)
	// Simulate an old lookup completing after DELETE and replacement commit.
	stale, ok := lookup(a.ID)
	require.True(t, ok)
	require.Equal(t, http.StatusNoContent, deleteJSON(t, s.router, "/api/policies/"+id).Code)
	newID := createPolicy(t, s.router, a.ID, storage.ID)["id"].(string)
	p.CommandLookup = func(string) (*CurrentPolicyCommand, bool) { return stale, true }
	p.Handle(policyDeliveryEvent(a.ID, "updated"))
	require.Empty(t, hub.sent)
	p.CommandLookup = lookup
	p.Handle(policyDeliveryEvent(a.ID, "deleted"))
	require.Len(t, hub.sent, 1)
	require.Equal(t, newID, policyDeliveryPayload(t, hub.sent[0].message).PolicyID)
}

func TestPolicyRevocationAtomicRollback(t *testing.T) {
	s := setupTestPolicyAPI(t)
	a := createPolicyTestAgent(t, s.database)
	storage := createPolicyTestStorage(t, s.database)
	id := createPolicy(t, s.router, a.ID, storage.ID)["id"].(string)
	p := NewPolicyChangedPusher(s.database, &fakeCommandHub{}, nil)
	p.Commands = commands.NewService(s.database, p.Hub)
	require.True(t, p.EnsureDurableCommand(context.Background(), a.ID))
	require.NoError(t, s.database.DB.Exec(`CREATE TRIGGER reject_marker BEFORE UPDATE ON policy_deliveries
		BEGIN SELECT RAISE(ABORT,'simulated failed tombstone write'); END`).Error)
	require.Equal(t, http.StatusInternalServerError, deleteJSON(t, s.router, "/api/policies/"+id).Code)
	var live db.BackupPolicy
	require.NoError(t, s.database.DB.First(&live, "id = ?", id).Error)
	var cmd db.AgentCommand
	require.NoError(t, s.database.DB.First(&cmd, "policy_id = ?", id).Error)
	require.Equal(t, commands.CommandStatusPending, cmd.Status)
}

// Delete after the successful preflight query, before the mutation starts.
// The hook uses the same DB connection pool and no timing-dependent sleeps.
func deleteAfterPolicyPreflight(t *testing.T, database *db.Database, table string, model any, id string) {
	t.Helper()
	fired := false
	require.NoError(t, database.DB.Callback().Query().After("gorm:query").Register("test:delete_reference", func(tx *gorm.DB) {
		if fired || tx.Statement.Table != table || tx.Error != nil {
			return
		}
		fired = true
		require.NoError(t, tx.Session(&gorm.Session{NewDB: true}).Delete(model, "id = ?", id).Error)
	}))
	t.Cleanup(func() { require.True(t, fired) })
}

func TestPolicyRechecksReferencesInsideWriteTransaction(t *testing.T) {
	for _, which := range []string{"agent", "storage", "switch", "unchanged", "policy"} {
		t.Run(which, func(t *testing.T) {
			s := setupTestPolicyAPI(t)
			a := createPolicyTestAgent(t, s.database)
			storage := createPolicyTestStorage(t, s.database)
			if which == "agent" || which == "storage" {
				if which == "agent" {
					deleteAfterPolicyPreflight(t, s.database, "storage_configs", &db.Agent{}, a.ID)
				} else {
					deleteAfterPolicyPreflight(t, s.database, "storage_configs", &db.StorageConfig{}, storage.ID)
				}
				w := postAnyJSON(t, s.router, "/api/policies", map[string]any{
					"agent_id": a.ID, "storage_id": storage.ID, "backup_dirs": []string{"/etc"},
					"schedule": "0 3 * * *", "retention": map[string]any{"keep_last": 3},
				})
				require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
				require.Empty(t, getPolicyRows(t, s.database))
				return
			}
			id := createPolicy(t, s.router, a.ID, storage.ID)["id"].(string)
			changes := map[string]any{"schedule": "0 4 * * *"}
			switch which {
			case "switch":
				target := createPolicyTestStorage(t, s.database)
				changes["storage_id"] = target.ID
				deleteAfterPolicyPreflight(t, s.database, "storage_configs", &db.StorageConfig{}, target.ID)
			case "unchanged":
				deleteAfterPolicyPreflight(t, s.database, "backup_policies", &db.StorageConfig{}, storage.ID)
			case "policy":
				deleteAfterPolicyPreflight(t, s.database, "backup_policies", &db.BackupPolicy{}, id)
			}
			w := putJSON(t, s.router, "/api/policies/"+id, changes)
			rows := getPolicyRows(t, s.database)
			if which == "policy" {
				require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
				require.Empty(t, rows)
				return
			}
			require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
			require.Len(t, rows, 1)
			require.Equal(t, storage.ID, rows[0].StorageID)
			require.Equal(t, "0 3 * * *", rows[0].Schedule)
		})
	}
}

func getPolicyRows(t *testing.T, database *db.Database) []db.BackupPolicy {
	t.Helper()
	var rows []db.BackupPolicy
	require.NoError(t, database.DB.Find(&rows).Error)
	return rows
}
