package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/J2026-dev/auto_backup/internal/master/commands"
	"github.com/J2026-dev/auto_backup/internal/master/db"
	"github.com/J2026-dev/auto_backup/internal/master/events"
	"github.com/J2026-dev/auto_backup/pkg/protocol"
)

func newMasterTestDatabase(t *testing.T) *db.Database {
	t.Helper()
	return openMasterTestDatabase(t, t.TempDir())
}

func openMasterTestDatabase(t *testing.T, dir string) *db.Database {
	t.Helper()
	database, err := db.New(dir)
	require.NoError(t, err)
	pool, err := database.DB.DB()
	require.NoError(t, err)
	t.Cleanup(func() {
		// Closing prevents new checkouts, including late notification queries.
		assert.NoError(t, pool.Close())
		require.Eventually(t, func() bool { return pool.Stats().InUse == 0 }, 10*time.Second, 10*time.Millisecond)
	})
	return database
}

func newMasterTestRuntime(t *testing.T, database *db.Database, opts runtimeOptions) masterRuntime {
	t.Helper()
	// The test context is canceled before the first cleanup runs.
	rt := buildRuntimeWithOptions(t.Context(), database, opts, nil)
	t.Cleanup(func() { <-rt.scannerDone })
	return rt
}

func newMasterTestServer(t *testing.T, router http.Handler) *httptest.Server {
	t.Helper()
	// Server.Close does not wait for hijacked WebSockets. Track ServeHTTP
	// through the deferred offline event and its database writes.
	var handlers sync.WaitGroup
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handlers.Add(1)
		defer handlers.Done()
		router.ServeHTTP(w, r)
	}))
	t.Cleanup(func() {
		server.Close()
		handlers.Wait()
	})
	return server
}

func TestRuntimeLegacyAgentReconnectAfterTokenMigration(t *testing.T) {
	dir := t.TempDir()
	old, err := sql.Open("sqlite", filepath.Join(dir, "vaultfleet.db"))
	require.NoError(t, err)
	defer old.Close()
	_, err = old.Exec(`CREATE TABLE agents (id text PRIMARY KEY, name text, enroll_token text, agent_token text, status text, last_seen_at datetime, system_info text, created_at datetime, updated_at datetime)`)
	require.NoError(t, err)
	const token = "ak_legacy_runtime_test"
	_, err = old.Exec(`INSERT INTO agents (id, name, agent_token, status) VALUES ('old-agent', 'legacy node', ?, 'offline')`, token)
	require.NoError(t, err)
	require.NoError(t, old.Close())

	database := openMasterTestDatabase(t, dir)
	var agent db.Agent
	require.NoError(t, database.DB.First(&agent, "id = ?", "old-agent").Error)
	require.Equal(t, db.TokenDigest(token), agent.AgentToken)
	runtime := newMasterTestRuntime(t, database, runtimeOptions{})
	server := newMasterTestServer(t, runtime.router)
	baseURL := masterWebSocketURL(server.URL)
	for _, client := range []struct {
		name, endpoint string
		header         http.Header
	}{
		{"v0.1.0 query", baseURL + "?token=" + token, nil},
		{"v0.1.1 header", baseURL, http.Header{"Authorization": {"Bearer " + token}}},
	} {
		t.Run(client.name, func(t *testing.T) {
			conn, _, err := websocket.DefaultDialer.Dial(client.endpoint, client.header)
			require.NoError(t, err)
			defer conn.Close()
			require.Eventually(t, func() bool { return runtime.hub.IsOnline(agent.ID) }, 3*time.Second, 10*time.Millisecond)
			require.NoError(t, conn.Close())
			require.Eventually(t, func() bool { return !runtime.hub.IsOnline(agent.ID) }, 3*time.Second, 10*time.Millisecond)
		})
	}
}

func TestReleaseTagForAgentUpdates(t *testing.T) {
	for _, tag := range []string{"v0.1.0", "v1.2.3-rc.1"} {
		assert.True(t, releaseTag.MatchString(tag), tag)
	}
	for _, local := range []string{"", "dev", "d2ac04c", "v1.0", "v1.0.0/other"} {
		assert.False(t, releaseTag.MatchString(local), local)
	}
}

func TestBuildRuntimeWiresDurableCommandService(t *testing.T) {
	database := newMasterTestDatabase(t)
	agent := db.Agent{Name: "Runtime Agent", AgentToken: db.TokenDigest("runtime-token"), Status: "online"}
	require.NoError(t, database.DB.Create(&agent).Error)
	runtime := newMasterTestRuntime(t, database, runtimeOptions{})

	require.NotNil(t, runtime.commandService)
	require.NotNil(t, runtime.wsHandler.PendingCommandDispatcher)
	require.NotNil(t, runtime.wsHandler.PolicyAckProcessor)
	require.NotNil(t, runtime.policyPusher.Commands)
	assert.Same(t, runtime.commandService, runtime.policyPusher.Commands)

	// A policy_push without a corresponding live policy must be retired, not
	// replayed. An unrelated queued request should still be delivered.
	stale := createMasterTestPolicyPushCommand(t, runtime.commandService, agent.ID)
	list, err := protocol.NewMessage(protocol.TypeSnapshotListReq, protocol.SnapshotListReqPayload{AgentID: agent.ID})
	require.NoError(t, err)
	queued, err := runtime.commandService.CreateCommand(t.Context(), commands.CreateCommandInput{AgentID: agent.ID, Type: list.Type, Message: *list})
	require.NoError(t, err)
	server := newMasterTestServer(t, runtime.router)

	conn, _, err := websocket.DefaultDialer.Dial(masterWebSocketURL(server.URL), http.Header{"Authorization": {"Bearer " + "runtime-token"}})
	require.NoError(t, err)
	defer conn.Close()

	require.NoError(t, conn.SetReadDeadline(time.Now().Add(5*time.Second)))
	var queuedPush protocol.Message
	require.NoError(t, conn.ReadJSON(&queuedPush))
	require.Equal(t, queued.MessageID, queuedPush.ID)
	require.Equal(t, protocol.TypeSnapshotListReq, queuedPush.Type)
	var retired db.AgentCommand
	require.NoError(t, database.DB.First(&retired, "id = ?", stale.ID).Error)
	require.Equal(t, commands.CommandStatusFailed, retired.Status)

	require.Eventually(t, func() bool {
		var dispatched db.AgentCommand
		require.NoError(t, database.DB.First(&dispatched, "id = ?", queued.ID).Error)
		return dispatched.Status == commands.CommandStatusDispatched
	}, time.Second, 10*time.Millisecond)

	storage := db.StorageConfig{
		Name:         "Runtime Storage",
		RcloneType:   "s3",
		RcloneConfig: encryptMasterTestMap(t, database, `{"provider":"Cloudflare","access_key_id":"AKID","secret_access_key":"SECRET"}`),
	}
	require.NoError(t, database.DB.Create(&storage).Error)
	policy := createMasterTestPolicy(t, database, agent.ID, storage.ID)
	runtime.policyPusher.Handle(events.Event{
		Type: events.PolicyChanged,
		Payload: map[string]interface{}{
			"agent_id": agent.ID,
			"action":   "updated",
		},
	})

	var pushedMessage protocol.Message
	require.NoError(t, conn.ReadJSON(&pushedMessage))
	var pushed db.AgentCommand
	require.NoError(t, database.DB.First(&pushed, "agent_id = ? AND type = ? AND policy_id = ?", agent.ID, protocol.TypePolicyPush, policy.ID).Error)
	assert.Equal(t, commands.CommandStatusDispatched, pushed.Status)
	assert.Equal(t, storage.ID, pushed.StorageID)
	assert.Equal(t, pushed.MessageID, pushedMessage.ID)

	ack := masterPolicyAckMessage(t, pushed.MessageID, agent.ID)
	require.NoError(t, conn.WriteJSON(ack))
	require.Eventually(t, func() bool {
		var completed db.AgentCommand
		require.NoError(t, database.DB.First(&completed, "id = ?", pushed.ID).Error)
		return completed.Status == commands.CommandStatusSucceeded && completed.CompletedAt != nil
	}, time.Second, 10*time.Millisecond)
}

func TestRuntimeReconnectPolicyPushIsDurableAndNotDuplicated(t *testing.T) {
	database := newMasterTestDatabase(t)
	agent := db.Agent{Name: "Reconnect Agent", AgentToken: db.TokenDigest("reconnect-token"), Status: "offline"}
	require.NoError(t, database.DB.Create(&agent).Error)
	storage := db.StorageConfig{
		Name:         "Reconnect Storage",
		RcloneType:   "s3",
		RcloneConfig: encryptMasterTestMap(t, database, `{"provider":"Cloudflare","access_key_id":"AKID","secret_access_key":"SECRET"}`),
	}
	require.NoError(t, database.DB.Create(&storage).Error)
	policy := createMasterTestPolicy(t, database, agent.ID, storage.ID)
	runtime := newMasterTestRuntime(t, database, runtimeOptions{})
	server := newMasterTestServer(t, runtime.router)

	conn, _, err := websocket.DefaultDialer.Dial(masterWebSocketURL(server.URL), http.Header{"Authorization": {"Bearer " + "reconnect-token"}})
	require.NoError(t, err)
	defer conn.Close()

	var pushed protocol.Message
	require.NoError(t, conn.ReadJSON(&pushed))
	require.Equal(t, protocol.TypePolicyPush, pushed.Type)

	var command db.AgentCommand
	require.NoError(t, database.DB.First(&command, "agent_id = ? AND message_id = ?", agent.ID, pushed.ID).Error)
	assert.Equal(t, protocol.TypePolicyPush, command.Type)
	assert.Equal(t, policy.ID, command.PolicyID)
	assert.Equal(t, storage.ID, command.StorageID)
	require.Eventually(t, func() bool {
		var updated db.AgentCommand
		require.NoError(t, database.DB.First(&updated, "id = ?", command.ID).Error)
		return updated.Status == commands.CommandStatusDispatched
	}, time.Second, 10*time.Millisecond)

	require.NoError(t, conn.SetReadDeadline(time.Now().Add(100*time.Millisecond)))
	var duplicate protocol.Message
	err = conn.ReadJSON(&duplicate)
	require.Error(t, err)
	var netErr net.Error
	require.True(t, errors.As(err, &netErr) && netErr.Timeout(), "expected read timeout without duplicate policy_push, got %v", err)
}

func TestRuntimePolicyAckAfterTrackerRestartMarksPolicySynced(t *testing.T) {
	database := newMasterTestDatabase(t)
	agent := db.Agent{Name: "Restart Agent", AgentToken: db.TokenDigest("restart-token"), Status: "offline"}
	require.NoError(t, database.DB.Create(&agent).Error)
	storage := db.StorageConfig{
		Name:         "Restart Storage",
		RcloneType:   "s3",
		RcloneConfig: encryptMasterTestMap(t, database, `{"provider":"Cloudflare","access_key_id":"AKID","secret_access_key":"SECRET"}`),
	}
	require.NoError(t, database.DB.Create(&storage).Error)
	policy := createMasterTestPolicy(t, database, agent.ID, storage.ID)

	firstRuntime := newMasterTestRuntime(t, database, runtimeOptions{})
	require.True(t, firstRuntime.policyPusher.EnsureDurableCommand(context.Background(), agent.ID))

	var pending db.AgentCommand
	require.NoError(t, database.DB.First(&pending, "agent_id = ? AND type = ? AND policy_id = ?", agent.ID, protocol.TypePolicyPush, policy.ID).Error)
	require.Equal(t, commands.CommandStatusPending, pending.Status)

	restartedRuntime := newMasterTestRuntime(t, database, runtimeOptions{})
	server := newMasterTestServer(t, restartedRuntime.router)

	conn, _, err := websocket.DefaultDialer.Dial(masterWebSocketURL(server.URL), http.Header{"Authorization": {"Bearer " + "restart-token"}})
	require.NoError(t, err)
	defer conn.Close()

	var pushed protocol.Message
	require.NoError(t, conn.ReadJSON(&pushed))
	require.Equal(t, pending.MessageID, pushed.ID)
	require.NoError(t, conn.WriteJSON(masterPolicyAckMessage(t, pushed.ID, agent.ID)))

	require.Eventually(t, func() bool {
		var command db.AgentCommand
		require.NoError(t, database.DB.First(&command, "id = ?", pending.ID).Error)
		var storedPolicy db.BackupPolicy
		require.NoError(t, database.DB.First(&storedPolicy, "id = ?", policy.ID).Error)
		return command.Status == commands.CommandStatusSucceeded && storedPolicy.Synced
	}, time.Second, 10*time.Millisecond)
}

func TestRuntimeTaskResultCompletesDurableBackupCommand(t *testing.T) {
	database := newMasterTestDatabase(t)
	agent := db.Agent{Name: "Task Result Agent", AgentToken: db.TokenDigest("task-result-token"), Status: "offline"}
	require.NoError(t, database.DB.Create(&agent).Error)
	runtime := newMasterTestRuntime(t, database, runtimeOptions{})
	command := createMasterTestBackupCommand(t, runtime.commandService, agent.ID)
	server := newMasterTestServer(t, runtime.router)

	conn, _, err := websocket.DefaultDialer.Dial(masterWebSocketURL(server.URL), http.Header{"Authorization": {"Bearer " + "task-result-token"}})
	require.NoError(t, err)
	defer conn.Close()

	var dispatched protocol.Message
	require.NoError(t, conn.ReadJSON(&dispatched))
	require.Equal(t, command.MessageID, dispatched.ID)
	require.Equal(t, protocol.TypeBackupNow, dispatched.Type)

	finishedAt := time.Now().UTC()
	result, err := protocol.NewMessage(protocol.TypeTaskResult, protocol.TaskResultPayload{
		AgentID:    agent.ID,
		TaskType:   "backup",
		Status:     commands.TaskStatusSuccess,
		SnapshotID: "runtime-backup-snap",
		DurationMs: 1234,
		RepoSize:   4096,
		StartedAt:  finishedAt.Add(-time.Minute),
		FinishedAt: finishedAt,
		Snapshots: []protocol.SnapshotInfo{
			{ID: "runtime-backup-snap", Time: finishedAt, Paths: []string{"/etc"}, Size: 4096},
		},
	})
	require.NoError(t, err)
	result.ID = dispatched.ID
	require.NoError(t, conn.WriteJSON(result))

	require.Eventually(t, func() bool {
		var completed db.AgentCommand
		require.NoError(t, database.DB.First(&completed, "id = ?", command.ID).Error)
		return completed.Status == commands.CommandStatusSucceeded && completed.CompletedAt != nil && completed.Result != ""
	}, time.Second, 10*time.Millisecond)

	var histories []db.TaskHistory
	require.NoError(t, database.DB.Find(&histories, "agent_id = ? AND message_id = ?", agent.ID, dispatched.ID).Error)
	require.Len(t, histories, 1)
	assert.Equal(t, command.ID, histories[0].CommandID)
	assert.Equal(t, commands.TaskStatusSuccess, histories[0].Status)
	assert.Equal(t, "runtime-backup-snap", histories[0].SnapshotID)

	var snapshot db.Snapshot
	require.NoError(t, database.DB.First(&snapshot, "agent_id = ? AND snapshot_id = ?", agent.ID, "runtime-backup-snap").Error)
}

func TestRuntimeSnapshotListResponseCompletesDurableCommandWithoutWaiter(t *testing.T) {
	database := newMasterTestDatabase(t)
	agent := db.Agent{Name: "Snapshot Response Agent", AgentToken: db.TokenDigest("snapshot-response-token"), Status: "offline"}
	require.NoError(t, database.DB.Create(&agent).Error)
	runtime := newMasterTestRuntime(t, database, runtimeOptions{})
	command := createMasterTestSnapshotListCommand(t, runtime.commandService, agent.ID)
	server := newMasterTestServer(t, runtime.router)

	conn, _, err := websocket.DefaultDialer.Dial(masterWebSocketURL(server.URL), http.Header{"Authorization": {"Bearer " + "snapshot-response-token"}})
	require.NoError(t, err)
	defer conn.Close()

	var dispatched protocol.Message
	require.NoError(t, conn.ReadJSON(&dispatched))
	require.Equal(t, command.MessageID, dispatched.ID)
	require.Equal(t, protocol.TypeSnapshotListReq, dispatched.Type)

	snapshotTime := time.Date(2026, 5, 20, 16, 30, 0, 0, time.UTC)
	response, err := protocol.NewMessage(protocol.TypeSnapshotListResp, protocol.SnapshotListRespPayload{
		AgentID: agent.ID,
		Snapshots: []protocol.SnapshotInfo{
			{ID: "runtime-list-snap", Time: snapshotTime, Paths: []string{"/srv"}, Size: 8192},
		},
	})
	require.NoError(t, err)
	response.ID = dispatched.ID
	require.NoError(t, conn.WriteJSON(response))

	require.Eventually(t, func() bool {
		var completed db.AgentCommand
		require.NoError(t, database.DB.First(&completed, "id = ?", command.ID).Error)
		return completed.Status == commands.CommandStatusSucceeded && completed.CompletedAt != nil && completed.Result != ""
	}, time.Second, 10*time.Millisecond)

	var snapshot db.Snapshot
	require.NoError(t, database.DB.First(&snapshot, "agent_id = ? AND snapshot_id = ?", agent.ID, "runtime-list-snap").Error)
	assert.True(t, snapshot.Timestamp.Equal(snapshotTime))
	assert.Equal(t, int64(8192), snapshot.Size)
}

func TestBuildRuntimeSharesBackupProgressCacheWithTaskList(t *testing.T) {
	database := newMasterTestDatabase(t)
	agent := db.Agent{Name: "Progress Agent", AgentToken: db.TokenDigest("progress-token"), Status: "online"}
	require.NoError(t, database.DB.Create(&agent).Error)
	runtime := newMasterTestRuntime(t, database, runtimeOptions{})
	command := createMasterTestBackupCommand(t, runtime.commandService, agent.ID)
	cache := runtime.wsHandler.ProgressCache
	require.NotNil(t, cache)
	payload := &protocol.BackupProgressPayload{
		AgentID:     agent.ID,
		Phase:       "backup",
		PercentDone: 52.5,
		FilesDone:   21,
		TotalFiles:  40,
		BytesDone:   2048,
		TotalBytes:  4096,
		BytesPerSec: 1024,
		CurrentFile: "/srv/current.db",
	}
	cache.Set(agent.ID, command.MessageID, payload)
	require.Nil(t, cache.Get(agent.ID, command.MessageID), "queued command is not active")
	require.NoError(t, runtime.commandService.RecordDispatchSuccess(t.Context(), command.ID))
	cache.Set(agent.ID, "unrelated-message", payload)
	require.Nil(t, cache.Get(agent.ID, "unrelated-message"))
	cache.Set(agent.ID, command.MessageID, payload)
	require.NotNil(t, cache.Get(agent.ID, command.MessageID))

	cookie := initMasterRuntimeSession(t, runtime.router, database)
	req := httptest.NewRequest(http.MethodGet, "/api/tasks?agent_id="+agent.ID+"&limit=1", nil)
	req.AddCookie(cookie)
	w := httptest.NewRecorder()
	runtime.router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	body := parseMasterRuntimeJSON(t, w)
	data := requireMasterRuntimeList(t, body["data"])
	require.Len(t, data, 1)
	task := requireMasterRuntimeMap(t, data[0])
	progress := requireMasterRuntimeMap(t, task["progress"])
	assert.Equal(t, agent.ID, progress["agent_id"])
	assert.Equal(t, "backup", progress["phase"])
	assert.Equal(t, 52.5, progress["percent_done"])
	assert.Equal(t, float64(2048), progress["bytes_done"])
}

func TestRuntimeStartsCommandTimeoutScanner(t *testing.T) {
	database := newMasterTestDatabase(t)
	agent := db.Agent{Name: "Timeout Agent", AgentToken: db.TokenDigest("timeout-token"), Status: "offline"}
	require.NoError(t, database.DB.Create(&agent).Error)
	runtime := newMasterTestRuntime(t, database, runtimeOptions{
		commandTimeoutScanInterval: 5 * time.Millisecond,
	})
	command := createMasterTestBackupCommand(t, runtime.commandService, agent.ID)
	expiredAt := time.Now().Add(-time.Minute)
	require.NoError(t, database.DB.Model(&db.AgentCommand{}).
		Where("id = ?", command.ID).
		Updates(map[string]any{
			"status":      commands.CommandStatusPending,
			"deadline_at": &expiredAt,
		}).Error)

	require.Eventually(t, func() bool {
		var timedOut db.AgentCommand
		require.NoError(t, database.DB.First(&timedOut, "id = ?", command.ID).Error)
		return timedOut.Status == commands.CommandStatusTimeout && timedOut.CompletedAt != nil
	}, time.Second, 10*time.Millisecond)

	var history db.TaskHistory
	require.NoError(t, database.DB.First(&history, "command_id = ?", command.ID).Error)
	assert.Equal(t, commands.TaskStatusTimeout, history.Status)
	assert.NotNil(t, history.FinishedAt)
}

func masterWebSocketURL(serverURL string) string {
	u, err := url.Parse(serverURL)
	if err != nil {
		panic(err)
	}
	u.Scheme = "ws"
	u.Path = "/ws/agent"
	u.RawQuery = ""
	return u.String()
}

func encryptMasterTestMap(t *testing.T, database *db.Database, plaintext string) string {
	t.Helper()
	ciphertext, err := db.Encrypt(plaintext, database.MasterKey)
	require.NoError(t, err)
	return ciphertext
}

func createMasterTestPolicy(t *testing.T, database *db.Database, agentID string, storageID string) db.BackupPolicy {
	t.Helper()
	encryptedPassword, err := db.Encrypt("restic-password", database.MasterKey)
	require.NoError(t, err)
	policy := db.BackupPolicy{
		AgentID:         agentID,
		StorageID:       storageID,
		RepoPath:        "vaultfleet/" + agentID,
		ResticPassword:  encryptedPassword,
		BackupDirs:      `["/etc"]`,
		ExcludePatterns: `[]`,
		Schedule:        "0 3 * * *",
		Retention:       `{"keep_last":3}`,
		Synced:          false,
	}
	require.NoError(t, database.DB.Create(&policy).Error)
	return policy
}

func createMasterTestPolicyPushCommand(t *testing.T, service *commands.Service, agentID string) db.AgentCommand {
	t.Helper()
	msg, err := protocol.NewMessage(protocol.TypePolicyPush, protocol.PolicyPushPayload{AgentID: agentID})
	require.NoError(t, err)
	command, err := service.CreateCommand(context.Background(), commands.CreateCommandInput{
		AgentID: agentID,
		Type:    protocol.TypePolicyPush,
		Message: *msg,
	})
	require.NoError(t, err)
	return command
}

func createMasterTestBackupCommand(t *testing.T, service *commands.Service, agentID string) db.AgentCommand {
	t.Helper()

	msg, err := protocol.NewMessage(protocol.TypeBackupNow, protocol.BackupNowPayload{AgentID: agentID})
	require.NoError(t, err)
	command, err := service.CreateCommand(context.Background(), commands.CreateCommandInput{
		AgentID:   agentID,
		Type:      protocol.TypeBackupNow,
		Message:   *msg,
		TaskType:  "backup",
		TaskState: commands.TaskStatusPending,
	})
	require.NoError(t, err)
	return command
}

func createMasterTestSnapshotListCommand(t *testing.T, service *commands.Service, agentID string) db.AgentCommand {
	t.Helper()

	msg, err := protocol.NewMessage(protocol.TypeSnapshotListReq, protocol.SnapshotListReqPayload{AgentID: agentID})
	require.NoError(t, err)
	command, err := service.CreateCommand(context.Background(), commands.CreateCommandInput{
		AgentID: agentID,
		Type:    protocol.TypeSnapshotListReq,
		Message: *msg,
	})
	require.NoError(t, err)
	return command
}

func masterPolicyAckMessage(t *testing.T, messageID string, agentID string) *protocol.Message {
	t.Helper()
	msg, err := protocol.NewMessage(protocol.TypePolicyAck, protocol.PolicyAckPayload{
		AgentID: agentID,
		Success: true,
	})
	require.NoError(t, err)
	msg.ID = messageID
	return msg
}

func initMasterRuntimeSession(t *testing.T, router http.Handler, database *db.Database) *http.Cookie {
	t.Helper()

	token, err := os.ReadFile(filepath.Join(database.DataDir, "bootstrap.token"))
	require.NoError(t, err)
	w := postMasterRuntimeJSON(t, router, "/api/auth/init", map[string]string{
		"bootstrap_token": strings.TrimSpace(string(token)),
		"username":        "admin",
		"password":        "integration-secret",
	})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	for _, cookie := range w.Result().Cookies() {
		if cookie.Name == "session" {
			return cookie
		}
	}
	t.Fatalf("session cookie not found in response cookies: %v", w.Result().Cookies())
	return nil
}

func postMasterRuntimeJSON(t *testing.T, router http.Handler, path string, body map[string]string) *httptest.ResponseRecorder {
	t.Helper()

	payload, err := json.Marshal(body)
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func parseMasterRuntimeJSON(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()

	var body map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	return body
}

func requireMasterRuntimeMap(t *testing.T, value any) map[string]any {
	t.Helper()

	result, ok := value.(map[string]any)
	require.True(t, ok, "expected map, got %T", value)
	return result
}

func requireMasterRuntimeList(t *testing.T, value any) []any {
	t.Helper()

	result, ok := value.([]any)
	require.True(t, ok, "expected list, got %T", value)
	return result
}
