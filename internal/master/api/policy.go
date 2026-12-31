package api

import (
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"github.com/J2026-dev/auto_backup/internal/master/db"
	"github.com/J2026-dev/auto_backup/internal/master/events"
	"github.com/J2026-dev/auto_backup/pkg/backupschedule"
)

type PolicyHandler struct {
	DB        *db.Database
	EventBus  *events.Bus
	MasterKey []byte
}

const (
	defaultPolicyTimeoutHours = 6
	minPolicyTimeoutHours     = 1
	maxPolicyTimeoutHours     = 72
)

func NewPolicyHandler(database *db.Database, eventBus *events.Bus) *PolicyHandler {
	return &PolicyHandler{
		DB:        database,
		EventBus:  eventBus,
		MasterKey: database.MasterKey,
	}
}

type createPolicyRequest struct {
	AgentID         string            `json:"agent_id" binding:"required"`
	StorageID       string            `json:"storage_id" binding:"required"`
	RepoPath        string            `json:"repo_path"`
	ResticPassword  string            `json:"restic_password"`
	BackupDirs      []string          `json:"backup_dirs" binding:"required"`
	ExcludePatterns []string          `json:"exclude_patterns"`
	Schedule        string            `json:"schedule" binding:"required"`
	Retention       map[string]any    `json:"retention" binding:"required"`
	RcloneArgs      map[string]string `json:"rclone_args"`
	TimeoutHours    *int              `json:"timeout_hours"`
}

type updatePolicyRequest struct {
	StorageID       string            `json:"storage_id"`
	BackupDirs      []string          `json:"backup_dirs"`
	ExcludePatterns []string          `json:"exclude_patterns"`
	Schedule        string            `json:"schedule"`
	Retention       map[string]any    `json:"retention"`
	RcloneArgs      map[string]string `json:"rclone_args"`
	TimeoutHours    *int              `json:"timeout_hours"`
}

type policyResponse struct {
	ID              string            `json:"id"`
	AgentID         string            `json:"agent_id"`
	StorageID       string            `json:"storage_id"`
	RepoPath        string            `json:"repo_path"`
	BackupDirs      []string          `json:"backup_dirs"`
	ExcludePatterns []string          `json:"exclude_patterns"`
	Schedule        string            `json:"schedule"`
	Retention       map[string]any    `json:"retention"`
	RcloneArgs      map[string]string `json:"rclone_args"`
	TimeoutHours    int               `json:"timeout_hours"`
	Synced          bool              `json:"synced"`
	CreatedAt       time.Time         `json:"created_at"`
	UpdatedAt       time.Time         `json:"updated_at"`
}

func RegisterPolicyRoutes(rg *gin.RouterGroup, h *PolicyHandler) {
	rg.POST("/policies", h.CreatePolicy)
	rg.GET("/policies", h.ListPolicies)
	rg.GET("/policies/:id", h.GetPolicy)
	rg.PUT("/policies/:id", h.UpdatePolicy)
	rg.DELETE("/policies/:id", h.DeletePolicy)
}

func (h *PolicyHandler) CreatePolicy(c *gin.Context) {
	var request createPolicyRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request"})
		return
	}

	if !h.agentExists(c, request.AgentID) {
		return
	}
	backend, ok := h.storageType(c, request.StorageID)
	if !ok {
		return
	}
	if !validatePolicyInput(c, request.BackupDirs, request.Schedule, request.Retention) {
		return
	}
	if strings.ContainsAny(request.ResticPassword, "\x00\r\n") || (request.ResticPassword != "" && strings.TrimSpace(request.ResticPassword) == "") {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid restic_password"})
		return
	}
	if backend == "webdav" && request.RcloneArgs == nil {
		request.RcloneArgs = webDAVDefaults()
	}

	repoPath := request.RepoPath
	if repoPath == "" {
		repoPath = "auto_backup/" + request.AgentID
	}

	if backend == "webdav" && !validateDAVRepo(c, repoPath) {
		return
	}

	encryptedPassword, err := db.Encrypt(request.ResticPassword, h.MasterKey)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "encryption failed"})
		return
	}

	backupDirs, ok := marshalPolicyJSON(c, request.BackupDirs)
	if !ok {
		return
	}
	excludePatterns, ok := marshalPolicyJSON(c, request.ExcludePatterns)
	if !ok {
		return
	}
	retention, ok := marshalPolicyJSON(c, request.Retention)
	if !ok {
		return
	}
	rcloneArgs := ""
	if len(request.RcloneArgs) > 0 {
		normalizedRcloneArgs, ok := validatePolicyRcloneArgs(c, request.RcloneArgs)
		if !ok {
			return
		}
		rcloneArgs, ok = marshalPolicyJSON(c, normalizedRcloneArgs)
		if !ok {
			return
		}
	}
	timeoutHours, ok := validatePolicyTimeoutHours(c, request.TimeoutHours)
	if !ok {
		return
	}

	policy := db.BackupPolicy{
		AgentID:         request.AgentID,
		StorageID:       request.StorageID,
		RepoPath:        repoPath,
		ResticPassword:  encryptedPassword,
		BackupDirs:      backupDirs,
		ExcludePatterns: excludePatterns,
		Schedule:        request.Schedule,
		Retention:       retention,
		RcloneArgs:      rcloneArgs,
		TimeoutHours:    timeoutHours,
		Synced:          false,
	}

	// An Agent has a single persisted policy and schedule. Do not accept a
	// second one that would silently replace the first on the node.
	err = h.DB.DB.Transaction(func(tx *gorm.DB) error {
		// Preflight validation is not a lock. Recheck references under the
		// same write transaction used by agent/storage deletion guards.
		if err := tx.Select("id").Take(&db.Agent{}, "id = ?", policy.AgentID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errPolicyAgentMissing
			}
			return err
		}
		if err := checkPolicyStorage(tx, policy.StorageID); err != nil {
			return err
		}
		var count int64
		if err := tx.Model(&db.BackupPolicy{}).Where("agent_id = ?", policy.AgentID).Count(&count).Error; err != nil {
			return err
		}
		if count != 0 {
			return errPolicyExists
		}
		if err := tx.Create(&policy).Error; err != nil {
			return err
		}
		// A queued revoke must not be dispatched after a replacement commits.
		if err := tx.Model(&db.PolicyDelivery{}).Where("agent_id = ?", policy.AgentID).
			Updates(map[string]any{"deleted_policy_id": "", "revoke_message_id": ""}).Error; err != nil {
			return err
		}
		return retirePolicyCommands(tx, policy.AgentID, "superseded by new policy", time.Now())
	})
	if errors.Is(err, errPolicyAgentMissing) || errors.Is(err, errPolicyStorageMissing) {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if errors.Is(err, errPolicyExists) {
		c.JSON(http.StatusConflict, gin.H{"error": "this agent already has a policy; edit it instead"})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}

	h.publishPolicyChanged(policy.AgentID, "created")
	h.writePolicyResponse(c, http.StatusCreated, policy)
}

func (h *PolicyHandler) ListPolicies(c *gin.Context) {
	var policies []db.BackupPolicy
	query := h.DB.DB.Order("created_at DESC")
	if agentID := c.Query("agent_id"); agentID != "" {
		query = query.Where("agent_id = ?", agentID)
	}

	if err := query.Find(&policies).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}

	responses := make([]policyResponse, 0, len(policies))
	for _, policy := range policies {
		response, err := newPolicyResponse(policy)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "decode policy"})
			return
		}
		responses = append(responses, response)
	}

	writeDataResponse(c, http.StatusOK, responses)
}

func (h *PolicyHandler) GetPolicy(c *gin.Context) {
	policy, ok := h.findPolicyByID(c, c.Param("id"))
	if !ok {
		return
	}

	h.writePolicyResponse(c, http.StatusOK, policy)
}

func (h *PolicyHandler) UpdatePolicy(c *gin.Context) {
	policy, ok := h.findPolicyByID(c, c.Param("id"))
	if !ok {
		return
	}

	var request updatePolicyRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request"})
		return
	}

	if !validatePolicyInput(c, request.BackupDirs, request.Schedule, request.Retention) {
		return
	}
	if request.StorageID != "" && request.StorageID != policy.StorageID {
		backend, ok := h.storageType(c, request.StorageID)
		if !ok {
			return
		}
		if backend == "webdav" {
			if !validateDAVRepo(c, policy.RepoPath) {
				return
			}
			if request.RcloneArgs == nil && policy.RcloneArgs == "" {
				request.RcloneArgs = webDAVDefaults()
			}
		}
		policy.StorageID = request.StorageID
	}
	if request.BackupDirs != nil {
		backupDirs, ok := marshalPolicyJSON(c, request.BackupDirs)
		if !ok {
			return
		}
		policy.BackupDirs = backupDirs
	}
	if request.ExcludePatterns != nil {
		excludePatterns, ok := marshalPolicyJSON(c, request.ExcludePatterns)
		if !ok {
			return
		}
		policy.ExcludePatterns = excludePatterns
	}
	if request.Schedule != "" {
		policy.Schedule = request.Schedule
	}
	if request.Retention != nil {
		retention, ok := marshalPolicyJSON(c, request.Retention)
		if !ok {
			return
		}
		policy.Retention = retention
	}
	if request.RcloneArgs != nil {
		normalizedRcloneArgs, ok := validatePolicyRcloneArgs(c, request.RcloneArgs)
		if !ok {
			return
		}
		rcloneArgs, ok := marshalPolicyJSON(c, normalizedRcloneArgs)
		if !ok {
			return
		}
		policy.RcloneArgs = rcloneArgs
	}
	if request.TimeoutHours != nil {
		timeoutHours, ok := validatePolicyTimeoutHours(c, request.TimeoutHours)
		if !ok {
			return
		}
		policy.TimeoutHours = timeoutHours
	}

	policy.Synced = false
	err := h.DB.DB.Transaction(func(tx *gorm.DB) error {
		// Check the effective target even when the request omitted storage_id.
		if err := checkPolicyStorage(tx, policy.StorageID); err != nil {
			return err
		}
		// Save falls back to INSERT when a concurrent DELETE wins. Never
		// recreate a deleted policy or supersede its pending revocation.
		result := tx.Model(&policy).Where("id = ?", policy.ID).
			Select("*").Omit("id", "created_at").Updates(&policy)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return gorm.ErrRecordNotFound
		}
		return retirePolicyCommands(tx, policy.AgentID, "superseded by updated policy", time.Now())
	})
	if errors.Is(err, errPolicyStorageMissing) {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		c.JSON(http.StatusNotFound, gin.H{"error": "policy not found"})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}

	h.publishPolicyChanged(policy.AgentID, "updated")

	h.writePolicyResponse(c, http.StatusOK, policy)
}

func (h *PolicyHandler) DeletePolicy(c *gin.Context) {
	policy, ok := h.findPolicyByID(c, c.Param("id"))
	if !ok {
		return
	}

	err := h.DB.DB.Transaction(func(tx *gorm.DB) error {
		result := tx.Delete(&policy)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return gorm.ErrRecordNotFound
		}
		if err := retirePolicyCommands(tx, policy.AgentID, "no current policy; stale policy push command retired", time.Now()); err != nil {
			return err
		}
		// Older databases could have multiple policies per agent. Reconcile
		// the survivor instead of clearing a live schedule.
		var survivor db.BackupPolicy
		err := tx.Where("agent_id = ?", policy.AgentID).Order("updated_at DESC").First(&survivor).Error
		if err == nil {
			return tx.Model(&survivor).Update("synced", false).Error
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		_, err = db.AdvancePolicyDelivery(tx, policy.AgentID, policy.ID)
		return err
	})
	if errors.Is(err, gorm.ErrRecordNotFound) {
		c.JSON(http.StatusNotFound, gin.H{"error": "policy not found"})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}

	h.publishPolicyChanged(policy.AgentID, "deleted")
	c.Status(http.StatusNoContent)
}

func (h *PolicyHandler) findPolicyByID(c *gin.Context, id string) (db.BackupPolicy, bool) {
	var policy db.BackupPolicy
	if err := h.DB.DB.First(&policy, "id = ?", id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "policy not found"})
			return db.BackupPolicy{}, false
		}

		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return db.BackupPolicy{}, false
	}

	return policy, true
}

func (h *PolicyHandler) agentExists(c *gin.Context, id string) bool {
	var count int64
	if err := h.DB.DB.Model(&db.Agent{}).Where("id = ?", id).Count(&count).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return false
	}
	if count == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "agent not found"})
		return false
	}

	return true
}

func (h *PolicyHandler) storageType(c *gin.Context, id string) (string, bool) {
	var storage db.StorageConfig
	if err := h.DB.DB.Select("rclone_type").First(&storage, "id = ?", id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "storage config not found"})
		} else {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		}
		return "", false
	}
	return storage.RcloneType, true
}

var (
	errPolicyExists         = errors.New("agent already has a policy")
	errPolicyAgentMissing   = errors.New("agent not found")
	errPolicyStorageMissing = errors.New("storage config not found")
)

func checkPolicyStorage(tx *gorm.DB, storageID string) error {
	err := tx.Select("id").Take(&db.StorageConfig{}, "id = ?", storageID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return errPolicyStorageMissing
	}
	return err
}

func webDAVDefaults() map[string]string {
	return map[string]string{"transfers": "2", "tpslimit": "4", "retries": "10", "retries-sleep": "10s", "low-level-retries": "20", "timeout": "10m0s"}
}

func validateDAVRepo(c *gin.Context, repo string) bool {
	if repo != "" && repo != "." && repo != ".." && !strings.HasPrefix(repo, "../") && !path.IsAbs(repo) &&
		path.Clean(repo) == repo && strings.TrimSpace(repo) == repo && !strings.ContainsAny(repo, "\\:\r\n\x00") {
		return true
	}
	c.JSON(http.StatusBadRequest, gin.H{"error": "WebDAV repo_path must be a relative directory below the configured URL"})
	return false
}

func validatePolicyInput(c *gin.Context, dirs []string, schedule string, retention map[string]any) bool {
	fail := func(message string) bool { c.JSON(http.StatusBadRequest, gin.H{"error": message}); return false }
	if dirs != nil && len(dirs) == 0 {
		return fail("backup_dirs must not be empty")
	}
	for _, dir := range dirs {
		if !path.IsAbs(dir) || strings.ContainsAny(dir, "\x00\r\n") {
			return fail("backup_dirs must be absolute paths")
		}
	}
	if schedule != "" {
		if _, err := backupschedule.Parse(schedule); err != nil {
			return fail("invalid schedule")
		}
	}
	if retention != nil {
		nonzero := false
		for k, v := range retention {
			switch k {
			case "keep_last", "keep_daily", "keep_weekly", "keep_monthly":
			default:
				return fail("unsupported retention field")
			}
			n, ok := v.(float64)
			if !ok || n < 0 || n > math.MaxInt32 || math.Trunc(n) != n {
				return fail("retention counts must be non-negative integers")
			}
			nonzero = nonzero || n > 0
		}
		if !nonzero {
			return fail("retention must keep at least one snapshot")
		}
	}
	return true
}

func (h *PolicyHandler) writePolicyResponse(c *gin.Context, status int, policy db.BackupPolicy) {
	response, err := newPolicyResponse(policy)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "decode policy"})
		return
	}

	writeDataResponse(c, status, response)
}

func (h *PolicyHandler) publishPolicyChanged(agentID string, action string) {
	if h.EventBus == nil {
		return
	}

	h.EventBus.Publish(events.Event{
		Type: events.PolicyChanged,
		Payload: map[string]interface{}{
			"agent_id": agentID,
			"action":   action,
		},
	})
}

func newPolicyResponse(policy db.BackupPolicy) (policyResponse, error) {
	var backupDirs []string
	if err := json.Unmarshal([]byte(policy.BackupDirs), &backupDirs); err != nil {
		return policyResponse{}, err
	}

	excludePatterns := []string{}
	if policy.ExcludePatterns != "" {
		if err := json.Unmarshal([]byte(policy.ExcludePatterns), &excludePatterns); err != nil {
			return policyResponse{}, err
		}
	}

	var retention map[string]any
	if err := json.Unmarshal([]byte(policy.Retention), &retention); err != nil {
		return policyResponse{}, err
	}

	rcloneArgs, err := unmarshalPolicyRcloneArgs(policy.RcloneArgs)
	if err != nil {
		return policyResponse{}, err
	}

	return policyResponse{
		ID:              policy.ID,
		AgentID:         policy.AgentID,
		StorageID:       policy.StorageID,
		RepoPath:        policy.RepoPath,
		BackupDirs:      backupDirs,
		ExcludePatterns: excludePatterns,
		Schedule:        policy.Schedule,
		Retention:       retention,
		RcloneArgs:      rcloneArgs,
		TimeoutHours:    normalizedPolicyTimeoutHours(policy.TimeoutHours),
		Synced:          policy.Synced,
		CreatedAt:       policy.CreatedAt,
		UpdatedAt:       policy.UpdatedAt,
	}, nil
}

func validatePolicyTimeoutHours(c *gin.Context, timeoutHours *int) (int, bool) {
	if timeoutHours == nil {
		return defaultPolicyTimeoutHours, true
	}
	if *timeoutHours < minPolicyTimeoutHours || *timeoutHours > maxPolicyTimeoutHours {
		c.JSON(http.StatusBadRequest, gin.H{"error": "timeout_hours must be between 1 and 72"})
		return 0, false
	}
	return *timeoutHours, true
}

func normalizedPolicyTimeoutHours(timeoutHours int) int {
	if timeoutHours < minPolicyTimeoutHours || timeoutHours > maxPolicyTimeoutHours {
		return defaultPolicyTimeoutHours
	}
	return timeoutHours
}

func unmarshalPolicyRcloneArgs(raw string) (map[string]string, error) {
	rcloneArgs := map[string]string{}
	if raw == "" {
		return rcloneArgs, nil
	}
	if err := json.Unmarshal([]byte(raw), &rcloneArgs); err != nil {
		return nil, err
	}
	if rcloneArgs == nil {
		return map[string]string{}, nil
	}
	return rcloneArgs, nil
}

func validatePolicyRcloneArgs(c *gin.Context, args map[string]string) (map[string]string, bool) {
	normalized := make(map[string]string, len(args))
	for key, value := range args {
		normalizedValue, ok := normalizePolicyRcloneArgValue(key, value)
		if !ok {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid rclone_args"})
			return nil, false
		}
		normalized[key] = normalizedValue
	}
	return normalized, true
}

func normalizePolicyRcloneArgValue(key string, value string) (string, bool) {
	if !isAllowedPolicyRcloneArg(key) {
		return "", false
	}

	normalized := strings.TrimSpace(value)
	if normalized == "" || strings.ContainsAny(normalized, " \t\r\n") {
		return "", false
	}

	switch key {
	case "transfers":
		parsed, err := strconv.Atoi(normalized)
		return normalized, err == nil && parsed > 0
	case "retries", "low-level-retries":
		parsed, err := strconv.Atoi(normalized)
		return normalized, err == nil && parsed >= 0
	case "tpslimit":
		parsed, err := strconv.ParseFloat(normalized, 64)
		return normalized, err == nil && parsed >= 0 && !math.IsInf(parsed, 0)
	case "retries-sleep", "timeout":
		if normalized == "0" {
			return normalized, true
		}
		parsed, err := time.ParseDuration(normalized)
		return normalized, err == nil && parsed >= 0
	default:
		return "", false
	}
}

func isAllowedPolicyRcloneArg(key string) bool {
	switch key {
	case "transfers", "tpslimit", "retries", "retries-sleep", "low-level-retries", "timeout":
		return true
	default:
		return false
	}
}

func marshalPolicyJSON(c *gin.Context, value any) (string, bool) {
	data, err := json.Marshal(value)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request"})
		return "", false
	}

	return string(data), true
}
