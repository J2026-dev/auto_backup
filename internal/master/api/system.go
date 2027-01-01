package api

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"

	"github.com/J2026-dev/auto_backup/internal/master/backup"
	"github.com/J2026-dev/auto_backup/internal/master/db"
)

type SystemHandler struct {
	Sessions *SessionStore
	DB       *db.Database
	Version  string
	importMu sync.Mutex
}

func NewSystemHandler(database *db.Database) *SystemHandler {
	return &SystemHandler{DB: database}
}

func RegisterSystemRoutes(rg *gin.RouterGroup, h *SystemHandler) {
	rg.GET("/version", h.GetVersion)
	rg.GET("/export", h.Export)
	rg.POST("/import", h.Import)
	rg.POST("/import/confirm", h.ImportConfirm)
	rg.PUT("/password", h.ChangePassword)
}

func (h *SystemHandler) GetVersion(c *gin.Context) {
	v := h.Version
	if v == "" {
		v = "dev"
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "data": gin.H{"version": v}})
}

func (h *SystemHandler) Export(c *gin.Context) {
	buf, err := backup.ExportSnapshot(c.Request.Context(), h.DB)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "export data"})
		return
	}

	filename := "auto_backup-backup-" + time.Now().Format("20060102-150405") + ".zip"
	c.Header("Content-Disposition", `attachment; filename="`+filename+`"`)
	c.Data(http.StatusOK, "application/zip", buf.Bytes())
}

type changePasswordRequest struct {
	CurrentPassword string `json:"current_password" binding:"required"`
	NewPassword     string `json:"new_password" binding:"required"`
}

func (h *SystemHandler) ChangePassword(c *gin.Context) {
	var request changePasswordRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request"})
		return
	}

	if !validNewPassword(request.NewPassword) || len(request.CurrentPassword) > 72 {
		writeErrorResponse(c, http.StatusBadRequest, "new password must be 12 to 72 bytes")
		return
	}
	if h.Sessions != nil {
		h.Sessions.credentialsMu.Lock()
		defer h.Sessions.credentialsMu.Unlock()
	}
	var user db.User
	if err := h.findPasswordChangeUser(c, &user); err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "user not found"})
			return
		}
		if errors.Is(err, errPasswordUserAmbiguous) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "authenticated user required"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}

	if err := bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(request.CurrentPassword)); err != nil {
		writeErrorResponse(c, http.StatusForbidden, "invalid current password")
		return
	}

	passwordHash, err := bcrypt.GenerateFromPassword([]byte(request.NewPassword), bcrypt.DefaultCost)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "password hashing failed"})
		return
	}

	user.PasswordHash = string(passwordHash)
	if err := h.DB.DB.Save(&user).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}

	if h.Sessions != nil {
		h.Sessions.deleteForUser(user.ID)
		http.SetCookie(c.Writer, &http.Cookie{Name: sessionCookieName, Path: "/", MaxAge: -1, HttpOnly: true, Secure: requestIsSecure(c.Request), SameSite: http.SameSiteLaxMode})
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

var errPasswordUserAmbiguous = errors.New("password change user ambiguous")

func (h *SystemHandler) findPasswordChangeUser(c *gin.Context, user *db.User) error {
	if userID := c.GetString("user_id"); userID != "" {
		return h.DB.DB.First(user, "id = ?", userID).Error
	}
	if username := c.GetString("username"); username != "" {
		return h.DB.DB.First(user, "username = ?", username).Error
	}

	var count int64
	if err := h.DB.DB.Model(&db.User{}).Count(&count).Error; err != nil {
		return err
	}
	if count != 1 {
		return errPasswordUserAmbiguous
	}
	return h.DB.DB.First(user).Error
}

func (h *SystemHandler) Import(c *gin.Context) {
	_ = http.NewResponseController(c.Writer).SetReadDeadline(time.Now().Add(10 * time.Minute))
	// Bound multipart parsing too, before FormFile can spool a large body to disk.
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, backup.MaxImportSize+(1<<20))
	file, err := c.FormFile("file")
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": "请上传备份文件"})
		return
	}

	if file.Size > backup.MaxImportSize {
		c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": fmt.Sprintf("文件大小超过限制 (%d MB)", backup.MaxImportSize>>20)})
		return
	}

	f, err := file.Open()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"ok": false, "error": "无法读取上传文件"})
		return
	}
	defer f.Close()

	tmp, err := os.CreateTemp(h.DB.DataDir, ".import-staging.zip-*")
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"ok": false, "error": "创建临时文件失败"})
		return
	}
	defer os.Remove(tmp.Name())
	_, err = io.Copy(tmp, io.LimitReader(f, backup.MaxImportSize+1))
	if err = errors.Join(err, tmp.Close()); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"ok": false, "error": "保存临时文件失败"})
		return
	}
	result, err := backup.ValidateBackupFile(tmp.Name(), backup.MaxImportSize)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"ok": false, "error": "读取临时文件失败"})
		return
	}
	if result.Valid {
		h.importMu.Lock()
		defer h.importMu.Unlock()
		stagingPath := filepath.Join(h.DB.DataDir, ".import-staging.zip")
		if err := os.Rename(tmp.Name(), stagingPath); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"ok": false, "error": "保存临时文件失败"})
			return
		}
	}

	c.JSON(http.StatusOK, gin.H{"ok": true, "data": result})
}

func (h *SystemHandler) ImportConfirm(c *gin.Context) {
	h.importMu.Lock()
	defer h.importMu.Unlock()
	stagingPath := filepath.Join(h.DB.DataDir, ".import-staging.zip")
	result, err := backup.ValidateBackupFile(stagingPath, backup.MaxImportSize)
	if os.IsNotExist(err) {
		c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": "没有待导入的备份文件，请先上传"})
		return
	}
	if err != nil || !result.Valid {
		c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": "待导入文件校验失败，请重新上传"})
		return
	}

	backupPath := filepath.Join(h.DB.DataDir, "backup.zip")
	if _, err := os.Lstat(backupPath); !os.IsNotExist(err) {
		c.JSON(http.StatusConflict, gin.H{"ok": false, "error": "已有待恢复的备份文件，无法覆盖"})
		return
	}
	if err := os.Rename(stagingPath, backupPath); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"ok": false, "error": "准备导入文件失败"})
		return
	}

	c.JSON(http.StatusOK, gin.H{"ok": true, "data": gin.H{"message": "导入已确认，Master 即将重启"}})

	go func() {
		time.Sleep(500 * time.Millisecond)
		os.Exit(0)
	}()
}
