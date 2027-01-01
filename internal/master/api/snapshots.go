package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/J2026-dev/auto_backup/internal/master/commands"
	"github.com/J2026-dev/auto_backup/internal/master/db"
	"github.com/J2026-dev/auto_backup/pkg/protocol"
)

const snapshotRequestTimeout = 30 * time.Second

type SnapshotHandler struct {
	DB       *db.Database
	Hub      SnapshotHub
	Commands *commands.Service

	timeout     time.Duration
	sendAndWait func(agentID string, msg protocol.Message, timeout time.Duration) (<-chan protocol.Message, error)
}

type SnapshotHub interface {
	IsOnline(agentID string) bool
	SendAndWait(agentID string, msg protocol.Message, timeout time.Duration) (<-chan protocol.Message, error)
}

type TaskResultCommandCompleter interface {
	CompleteTaskResultWith(ctx context.Context, agentID string, messageID string, result protocol.TaskResultPayload, apply func(*gorm.DB) error) (bool, error)
}

type SnapshotListCommandCompleter interface {
	CompleteSnapshotListWith(ctx context.Context, agentID string, messageID string, result protocol.SnapshotListRespPayload, apply func(*gorm.DB) error) (bool, error)
	FailCommandOfType(ctx context.Context, agentID string, messageID string, commandType string, errorText string) error
}

type snapshotResponse struct {
	ID         string    `json:"id"`
	SnapshotID string    `json:"snapshot_id"`
	Timestamp  time.Time `json:"timestamp"`
	Time       time.Time `json:"time"`
	Paths      []string  `json:"paths"`
	Hostname   string    `json:"hostname"`
	Username   string    `json:"username"`
	Size       int64     `json:"size"`
}

type snapshotRefreshResponse struct {
	Count     int                `json:"count"`
	Snapshots []snapshotResponse `json:"snapshots"`
}

func NewSnapshotHandler(database *db.Database, hub SnapshotHub) *SnapshotHandler {
	handler := &SnapshotHandler{
		DB:      database,
		Hub:     hub,
		timeout: snapshotRequestTimeout,
	}
	handler.sendAndWait = func(agentID string, msg protocol.Message, timeout time.Duration) (<-chan protocol.Message, error) {
		return handler.Hub.SendAndWait(agentID, msg, timeout)
	}
	return handler
}

func RegisterSnapshotRoutes(rg *gin.RouterGroup, h *SnapshotHandler) {
	rg.GET("/agents/:id/snapshots", h.ListSnapshots)
	rg.POST("/agents/:id/snapshots/refresh", h.RefreshSnapshots)
}

func (h *SnapshotHandler) ListSnapshots(c *gin.Context) {
	agentID := c.Param("id")
	if !agentExistsByID(c, h.DB, agentID) {
		return
	}

	snapshots, ok := h.loadSnapshotResponses(c, agentID)
	if !ok {
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "data": snapshots})
}

func (h *SnapshotHandler) RefreshSnapshots(c *gin.Context) {
	agentID := c.Param("id")
	if !agentExistsByID(c, h.DB, agentID) {
		return
	}
	commandService := h.Commands
	if commandService == nil {
		writeErrorResponse(c, http.StatusInternalServerError, "command service not configured")
		return
	}

	msg, err := protocol.NewMessage(protocol.TypeSnapshotListReq, protocol.SnapshotListReqPayload{AgentID: agentID})
	if err != nil {
		writeErrorResponse(c, http.StatusInternalServerError, "encode snapshot list request")
		return
	}
	command, err := commandService.CreateCommand(contextFromGin(c), commands.CreateCommandInput{
		AgentID: agentID,
		Type:    protocol.TypeSnapshotListReq,
		Message: *msg,
	})
	if err != nil {
		writeErrorResponse(c, http.StatusInternalServerError, "database error")
		return
	}
	if h.Hub == nil || !h.Hub.IsOnline(agentID) {
		writeSnapshotQueued(c, command)
		return
	}

	wait := h.sendAndWait
	if wait == nil && h.Hub != nil {
		wait = h.Hub.SendAndWait
	}
	if wait == nil {
		writeSnapshotQueued(c, command)
		return
	}

	respCh, err := wait(agentID, *msg, h.timeout)
	if err != nil {
		_ = commandService.RecordDispatchFailure(context.Background(), command.ID, err)
		writeSnapshotQueued(c, command)
		return
	}
	if err := commandService.RecordDispatchSuccess(context.Background(), command.ID); err != nil {
		writeErrorResponse(c, http.StatusInternalServerError, "database error")
		return
	}

	select {
	case resp, ok := <-respCh:
		h.writeSnapshotRefreshResponse(c, commandService, agentID, msg.ID, resp, ok)
		return
	default:
	}

	select {
	case resp, ok := <-respCh:
		h.writeSnapshotRefreshResponse(c, commandService, agentID, msg.ID, resp, ok)
	case <-c.Request.Context().Done():
		go h.drainSnapshotRefreshResponse(respCh, commandService, agentID, msg.ID)
		writeErrorResponse(c, http.StatusGatewayTimeout, "request cancelled")
	}
}

func writeSnapshotQueued(c *gin.Context, command db.AgentCommand) {
	writeDataResponse(c, http.StatusAccepted, gin.H{
		"queued": true, "command_id": command.ID, "message_id": command.MessageID,
	})
}

func (h *SnapshotHandler) writeSnapshotRefreshResponse(c *gin.Context, commandService *commands.Service, agentID string, messageID string, resp protocol.Message, ok bool) {
	if !ok {
		_ = commandService.TimeoutCommand(context.Background(), agentID, messageID)
		writeErrorResponse(c, http.StatusGatewayTimeout, "timeout waiting for agent response")
		return
	}
	payload, status, message := h.completeSnapshotRefreshResponse(context.Background(), commandService, agentID, messageID, resp)
	if status != http.StatusOK {
		writeErrorResponse(c, status, message)
		return
	}
	snapshots, loaded := h.loadSnapshotResponses(c, agentID)
	if !loaded {
		return
	}
	writeDataResponse(c, http.StatusOK, snapshotRefreshResponse{Count: len(payload.Snapshots), Snapshots: snapshots})
}

func (h *SnapshotHandler) drainSnapshotRefreshResponse(respCh <-chan protocol.Message, commandService *commands.Service, agentID string, messageID string) {
	resp, ok := <-respCh
	if !ok {
		_ = commandService.TimeoutCommand(context.Background(), agentID, messageID)
		return
	}
	_, _, _ = h.completeSnapshotRefreshResponse(context.Background(), commandService, agentID, messageID, resp)
}

func (h *SnapshotHandler) completeSnapshotRefreshResponse(ctx context.Context, commandService *commands.Service, agentID string, messageID string, resp protocol.Message) (*protocol.SnapshotListRespPayload, int, string) {
	payload, err := parseSnapshotListResponse(agentID, messageID, resp)
	if err != nil {
		// An unrelated response has no authority to fail this command.
		if resp.ID == messageID && !errors.Is(err, errSnapshotAgentMismatch) {
			_ = commandService.FailCommandOfType(ctx, agentID, messageID, protocol.TypeSnapshotListReq, "invalid agent response")
		}
		return nil, http.StatusBadGateway, "invalid agent response"
	}
	completed, err := completeSnapshotList(ctx, commandService, agentID, messageID, *payload)
	if err != nil {
		_ = commandService.FailCommandOfType(ctx, agentID, messageID, protocol.TypeSnapshotListReq, "database error")
		return nil, http.StatusInternalServerError, "database error"
	}
	if !completed {
		return nil, http.StatusGatewayTimeout, "command is no longer active"
	}
	if payload.Error != "" {
		return nil, http.StatusBadGateway, payload.Error
	}
	return payload, http.StatusOK, ""
}

func (h *SnapshotHandler) loadSnapshotResponses(c *gin.Context, agentID string) ([]snapshotResponse, bool) {
	var snapshots []db.Snapshot
	if err := h.DB.DB.Where("agent_id = ?", agentID).Order("timestamp DESC").Find(&snapshots).Error; err != nil {
		writeErrorResponse(c, http.StatusInternalServerError, "database error")
		return nil, false
	}

	responses := make([]snapshotResponse, 0, len(snapshots))
	for _, snapshot := range snapshots {
		response, err := newSnapshotResponse(snapshot)
		if err != nil {
			writeErrorResponse(c, http.StatusInternalServerError, "decode snapshot")
			return nil, false
		}
		responses = append(responses, response)
	}
	return responses, true
}

func newSnapshotResponse(snapshot db.Snapshot) (snapshotResponse, error) {
	var paths []string
	if snapshot.Paths != "" {
		if err := json.Unmarshal([]byte(snapshot.Paths), &paths); err != nil {
			return snapshotResponse{}, err
		}
	}
	return snapshotResponse{
		ID:         snapshot.SnapshotID,
		SnapshotID: snapshot.SnapshotID,
		Timestamp:  snapshot.Timestamp,
		Time:       snapshot.Timestamp,
		Paths:      paths,
		Hostname:   snapshot.Hostname,
		Username:   snapshot.Username,
		Size:       snapshot.Size,
	}, nil
}

// Returning a non-nil error for ignored reports also prevents the WS caller
// from publishing duplicate or unbound task notifications.
var ErrTaskResultIgnored = errors.New("task result is invalid, duplicate or not active")

func NewTaskResultProcessor(database *db.Database, completer ...TaskResultCommandCompleter) func(agentID string, msg protocol.Message) error {
	var service TaskResultCommandCompleter = commands.NewService(database, nil)
	if len(completer) > 0 && completer[0] != nil {
		service = completer[0]
	}
	return func(agentID string, msg protocol.Message) error {
		if msg.Type != protocol.TypeTaskResult || msg.ID == "" || agentID == "" {
			return ErrTaskResultIgnored
		}
		result, err := protocol.ParsePayload[protocol.TaskResultPayload](&msg)
		if err != nil {
			return err
		}
		if !result.ValidForAgent(agentID) {
			return ErrTaskResultIgnored
		}
		completed, err := service.CompleteTaskResultWith(context.Background(), agentID, msg.ID, *result, func(tx *gorm.DB) error {
			return upsertBackupResult(tx, agentID, *result)
		})
		if err != nil || completed {
			return err
		}
		return recordTaskResult(database, agentID, msg.ID, *result)
	}
}

var errSnapshotAgentMismatch = errors.New("snapshot response agent mismatch")

func parseSnapshotListResponse(agentID, messageID string, msg protocol.Message) (*protocol.SnapshotListRespPayload, error) {
	if agentID == "" || messageID == "" || msg.ID != messageID || msg.Type != protocol.TypeSnapshotListResp {
		return nil, errors.New("invalid snapshot response envelope")
	}
	var payload *protocol.SnapshotListRespPayload
	if err := json.Unmarshal(msg.Payload, &payload); err != nil || payload == nil {
		return nil, errors.New("invalid snapshot response payload")
	}
	if payload.AgentID != "" && payload.AgentID != agentID {
		return nil, errSnapshotAgentMismatch
	}
	return payload, nil
}

func completeSnapshotList(ctx context.Context, service SnapshotListCommandCompleter, agentID, messageID string, payload protocol.SnapshotListRespPayload) (bool, error) {
	return service.CompleteSnapshotListWith(ctx, agentID, messageID, payload, func(tx *gorm.DB) error {
		return upsertSnapshotsDB(tx, agentID, payload.Snapshots)
	})
}

func NewSnapshotListResponseProcessor(database *db.Database, completer SnapshotListCommandCompleter) func(agentID string, msg protocol.Message) error {
	if completer == nil {
		completer = commands.NewService(database, nil)
	}
	return func(agentID string, msg protocol.Message) error {
		payload, err := parseSnapshotListResponse(agentID, msg.ID, msg)
		if err != nil {
			return err
		}
		_, err = completeSnapshotList(context.Background(), completer, agentID, msg.ID, *payload)
		if err != nil {
			_ = completer.FailCommandOfType(context.Background(), agentID, msg.ID, protocol.TypeSnapshotListReq, "database error")
		}
		return err
	}
}

func upsertBackupResult(tx *gorm.DB, agentID string, result protocol.TaskResultPayload) error {
	if result.TaskType != "backup" || result.Status != commands.TaskStatusSuccess {
		return nil
	}
	return upsertSnapshotsDB(tx, agentID, result.Snapshots)
}

// Cron backups and periodic checks are initiated by the Agent, without a
// command. Never reinterpret a command ID (even another agent's or an expired
// command's) as one of these jobs. The same applies to orphaned history.
func recordTaskResult(database *db.Database, agentID string, messageID string, result protocol.TaskResultPayload) error {
	if database == nil || database.DB == nil {
		return errors.New("database not configured")
	}
	if !result.ValidForAgent(agentID) {
		return ErrTaskResultIgnored
	}
	return database.DB.Transaction(func(tx *gorm.DB) error {
		if messageID != "" {
			var count int64
			if err := tx.Model(&db.AgentCommand{}).Where("message_id = ?", messageID).Count(&count).Error; err != nil {
				return err
			}
			if count != 0 {
				return ErrTaskResultIgnored
			}
			var history []db.TaskHistory
			if err := tx.Where("message_id = ?", messageID).Limit(2).Find(&history).Error; err != nil {
				return err
			}
			if len(history) != 0 {
				if len(history) != 1 {
					return ErrTaskResultIgnored
				}
				return completeLegacyRestore(tx, history[0], agentID, result)
			}
		}
		if result.TaskType != "backup" && result.TaskType != "maintenance" {
			return ErrTaskResultIgnored
		}
		if err := createTaskHistory(tx, agentID, messageID, result); err != nil {
			return err
		}
		return upsertBackupResult(tx, agentID, result)
	})
}

func createTaskHistory(gormDB *gorm.DB, agentID string, messageID string, result protocol.TaskResultPayload) error {
	startedAt := result.StartedAt
	finishedAt := result.FinishedAt
	history := db.TaskHistory{
		AgentID:    agentID,
		Type:       result.TaskType,
		Status:     result.Status,
		SnapshotID: result.SnapshotID,
		MessageID:  messageID,
		StartedAt:  &startedAt,
		FinishedAt: &finishedAt,
		DurationMs: result.DurationMs,
		RepoSize:   result.RepoSize,
		ErrorLog:   result.ErrorLog,
		Output:     result.Output,
	}
	if result.StartedAt.IsZero() {
		history.StartedAt = nil
	}
	if result.FinishedAt.IsZero() {
		history.FinishedAt = nil
	}
	return gormDB.Create(&history).Error
}

// Pre-command restores can only finish their own existing running row.
func completeLegacyRestore(tx *gorm.DB, history db.TaskHistory, agentID string, result protocol.TaskResultPayload) error {
	if result.TaskType != "restore" || history.Type != "restore" || history.AgentID != agentID ||
		history.CommandID != "" || history.Status != commands.TaskStatusRunning ||
		(result.SnapshotID != "" && result.SnapshotID != history.SnapshotID) {
		return ErrTaskResultIgnored
	}
	updates := map[string]any{
		"status": result.Status, "duration_ms": result.DurationMs, "repo_size": result.RepoSize,
		"error_log": result.ErrorLog, "finished_at": time.Now(),
	}
	if !result.StartedAt.IsZero() {
		updates["started_at"] = result.StartedAt
	}
	if !result.FinishedAt.IsZero() {
		updates["finished_at"] = result.FinishedAt
	}
	changed := tx.Model(&db.TaskHistory{}).Where("id = ? AND status = ?", history.ID, commands.TaskStatusRunning).Updates(updates)
	if changed.Error != nil {
		return changed.Error
	}
	if changed.RowsAffected != 1 {
		return ErrTaskResultIgnored
	}
	return nil
}

func upsertSnapshots(database *db.Database, agentID string, snapshots []protocol.SnapshotInfo) error {
	if database == nil || database.DB == nil {
		return errors.New("database not configured")
	}
	return upsertSnapshotsDB(database.DB, agentID, snapshots)
}

func upsertSnapshotsDB(gormDB *gorm.DB, agentID string, snapshots []protocol.SnapshotInfo) error {
	for _, snapshotInfo := range snapshots {
		if snapshotInfo.ID == "" {
			continue
		}
		paths, err := json.Marshal(snapshotInfo.Paths)
		if err != nil {
			return err
		}

		snapshot := db.Snapshot{
			AgentID:    agentID,
			SnapshotID: snapshotInfo.ID,
			Timestamp:  snapshotInfo.Time,
			Paths:      string(paths),
			Size:       snapshotInfo.Size,
			Hostname:   snapshotInfo.Hostname,
			Username:   snapshotInfo.Username,
		}
		// Legacy agents omit these fields. Do not erase metadata already
		// learned from a newer list response or backup.
		columns := []string{"timestamp", "paths", "size"}
		if snapshotInfo.Hostname != "" {
			columns = append(columns, "hostname")
		}
		if snapshotInfo.Username != "" {
			columns = append(columns, "username")
		}
		err = gormDB.Clauses(clause.OnConflict{
			Columns: []clause.Column{
				{Name: "agent_id"},
				{Name: "snapshot_id"},
			},
			DoUpdates: clause.AssignmentColumns(columns),
		}).Create(&snapshot).Error
		if err != nil {
			return err
		}
	}
	return nil
}

func agentExistsByID(c *gin.Context, database *db.Database, agentID string) bool {
	var agent db.Agent
	if err := database.DB.First(&agent, "id = ?", agentID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			writeErrorResponse(c, http.StatusNotFound, "agent not found")
			return false
		}
		writeErrorResponse(c, http.StatusInternalServerError, "database error")
		return false
	}
	return true
}
