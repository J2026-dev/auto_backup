package api

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"github.com/J2026-dev/auto_backup/internal/master/db"
)

type enrollAgentRequest struct {
	EnrollToken string `json:"enroll_token" binding:"required"`
	SystemInfo  string `json:"system_info"`
}

func (h *AgentHandler) Enroll(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	var request enrollAgentRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": "invalid request"})
		return
	}

	enrollDigest := db.TokenDigest(request.EnrollToken)
	var agent db.Agent
	var agentToken string
	err := withGeneratedToken("ak_", func(token string) error {
		agentDigest := db.TokenDigest(token)
		return h.DB.DB.Transaction(func(tx *gorm.DB) error {
			result := tx.Model(&db.Agent{}).
				Where("enroll_token = ? AND agent_token = ?", enrollDigest, "").
				Select("agent_token", "enroll_token", "system_info").
				Updates(map[string]any{
					"agent_token":  agentDigest,
					"enroll_token": "",
					"system_info":  request.SystemInfo,
				})
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected == 0 {
				return gorm.ErrRecordNotFound
			}

			agentToken = token
			if err := tx.Select("id").First(&agent, "agent_token = ?", agentDigest).Error; err != nil {
				return err
			}
			// Re-enrollment can mean a replacement machine with no local policy.
			// Do not inherit the previous installation's synced flag.
			return tx.Model(&db.BackupPolicy{}).Where("agent_id = ?", agent.ID).Update("synced", false).Error
		})
	})
	if err != nil {
		switch {
		case errors.Is(err, gorm.ErrRecordNotFound):
			h.writeEnrollmentTokenRejected(c, enrollDigest)
		case isTokenGenerationError(err):
			c.JSON(http.StatusInternalServerError, gin.H{"ok": false, "error": "token generation failed"})
		default:
			c.JSON(http.StatusInternalServerError, gin.H{"ok": false, "error": "database error"})
		}
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"ok": true,
		"data": gin.H{
			"agent_id":    agent.ID,
			"agent_token": agentToken,
		},
	})
}

func (h *AgentHandler) writeEnrollmentTokenRejected(c *gin.Context, enrollDigest string) {
	var agent db.Agent
	err := h.DB.DB.Select("agent_token").First(&agent, "enroll_token = ?", enrollDigest).Error
	if err == nil && agent.AgentToken != "" {
		c.JSON(http.StatusConflict, gin.H{"ok": false, "error": "agent already enrolled"})
		return
	}
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		c.JSON(http.StatusInternalServerError, gin.H{"ok": false, "error": "database error"})
		return
	}

	c.JSON(http.StatusUnauthorized, gin.H{"ok": false, "error": "invalid enrollment token"})
}
