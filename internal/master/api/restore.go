package api

import (
	"errors"
	"net/http"
	"regexp"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"github.com/J2026-dev/auto_backup/internal/master/commands"
	"github.com/J2026-dev/auto_backup/internal/master/db"
	"github.com/J2026-dev/auto_backup/pkg/protocol"
)

type RestoreHandler struct {
	DB       *db.Database
	Hub      RestoreHub
	Commands *commands.Service
}

type RestoreHub interface {
	IsOnline(agentID string) bool
	Send(agentID string, msg interface{}) error
}

type restoreRequest struct {
	SnapshotID   string   `json:"snapshot_id" binding:"required"`
	TargetPath   string   `json:"target_path"`
	Target       string   `json:"target"`
	IncludePaths []string `json:"include_paths"`
}

func NewRestoreHandler(database *db.Database, hub RestoreHub) *RestoreHandler {
	return &RestoreHandler{DB: database, Hub: hub}
}

func RegisterRestoreRoutes(rg *gin.RouterGroup, h *RestoreHandler) {
	rg.POST("/agents/:id/restore", h.Restore)
}

func (h *RestoreHandler) Restore(c *gin.Context) {
	agentID := c.Param("id")
	if !agentExistsByID(c, h.DB, agentID) {
		return
	}

	var request restoreRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		writeErrorResponse(c, http.StatusBadRequest, "invalid request")
		return
	}
	targetPath := request.TargetPath
	if targetPath == "" {
		targetPath = request.Target
	}
	if err := protocol.ValidateRestorePaths(targetPath, request.IncludePaths); err != nil {
		writeErrorResponse(c, http.StatusBadRequest, err.Error())
		return
	}
	snapshotID, ok := resolveSnapshotID(c, h.DB, agentID, request.SnapshotID)
	if !ok {
		return
	}
	msgType := protocol.TypeRestoreReq
	if len(request.IncludePaths) > 0 {
		supportsSelectiveRestore, err := agentHasCapability(h.DB, agentID, protocol.CapabilityRestoreIncludePaths)
		if err != nil {
			writeErrorResponse(c, http.StatusInternalServerError, "database error")
			return
		}
		if !supportsSelectiveRestore {
			writeErrorResponse(c, http.StatusBadRequest, "agent does not support selective restore")
			return
		}
		msgType = protocol.TypeSelectiveRestoreReq
	}

	msg, err := protocol.NewMessage(msgType, protocol.RestoreReqPayload{
		SnapshotID:   snapshotID,
		Target:       targetPath,
		IncludePaths: request.IncludePaths,
	})
	if err != nil {
		writeErrorResponse(c, http.StatusInternalServerError, "encode restore request")
		return
	}

	var timeoutHours int
	var policyID, storageID string
	var policy db.BackupPolicy
	if err := h.DB.DB.Where("agent_id = ?", agentID).First(&policy).Error; err == nil {
		timeoutHours = normalizedPolicyTimeoutHours(policy.TimeoutHours)
		policyID = policy.ID
		storageID = policy.StorageID
	}

	commandService := h.commandService()
	command, err := commandService.CreateCommand(contextFromGin(c), commands.CreateCommandInput{
		AgentID:      agentID,
		Type:         msgType,
		Message:      *msg,
		TaskType:     "restore",
		TaskState:    commands.TaskStatusPending,
		SnapshotID:   snapshotID,
		PolicyID:     policyID,
		StorageID:    storageID,
		TimeoutHours: timeoutHours,
	})
	if err != nil {
		writeErrorResponse(c, http.StatusInternalServerError, "database error")
		return
	}

	responseMessage := "restore queued"
	if h.Hub != nil && h.Hub.IsOnline(agentID) {
		if err := commandService.DispatchNewPendingForAgent(contextFromGin(c), agentID, 100); err != nil {
			writeErrorResponse(c, http.StatusInternalServerError, "database error")
			return
		}
		var dispatchedCommand db.AgentCommand
		if err := h.DB.DB.WithContext(contextFromGin(c)).First(&dispatchedCommand, "id = ?", command.ID).Error; err != nil {
			writeErrorResponse(c, http.StatusInternalServerError, "database error")
			return
		}
		if dispatchedCommand.Status == commands.CommandStatusRunning {
			responseMessage = "restore started"
		}
	}

	writeDataResponse(c, http.StatusAccepted, gin.H{
		"message":    responseMessage,
		"command_id": command.ID,
		"message_id": msg.ID,
	})
}

// Snapshot rows normally use UUIDs. Allow older opaque row keys only for
// lookup, never as a fallback selector for the agent.
var snapshotRowKey = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,127}$`)

func resolveSnapshotID(c *gin.Context, database *db.Database, agentID, requestedID string) (string, bool) {
	if protocol.ValidateSnapshotID(requestedID) == nil {
		return requestedID, true
	}
	if snapshotRowKey.MatchString(requestedID) {
		var snapshot db.Snapshot
		err := database.DB.WithContext(contextFromGin(c)).
			Select("snapshot_id").Where("agent_id = ? AND id = ?", agentID, requestedID).
			Take(&snapshot).Error
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			writeErrorResponse(c, http.StatusInternalServerError, "database error")
			return "", false
		}
		if err == nil && protocol.ValidateSnapshotID(snapshot.SnapshotID) == nil {
			return snapshot.SnapshotID, true
		}
	}
	writeErrorResponse(c, http.StatusBadRequest, "invalid snapshot ID")
	return "", false
}

func (h *RestoreHandler) commandService() *commands.Service {
	if h.Commands != nil {
		return h.Commands
	}
	return commands.NewService(h.DB, h.Hub)
}
