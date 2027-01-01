package api

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"github.com/J2026-dev/auto_backup/internal/master/db"
	"github.com/J2026-dev/auto_backup/internal/master/events"
	"github.com/J2026-dev/auto_backup/internal/master/storagecheck"
	"github.com/J2026-dev/auto_backup/pkg/rcloneconfig"
)

type ConfigHandler struct {
	DB             *db.Database
	EventBus       *events.Bus
	MasterKey      []byte
	StorageTester  StorageTester
	ProviderLoader *storagecheck.ProviderLoader

	markReferencedPoliciesUnsyncedFunc func(*gorm.DB, string) ([]string, error)
}

type StorageTester interface {
	Test(ctx context.Context, request storagecheck.Request) storagecheck.Result
}

func NewConfigHandler(database *db.Database) *ConfigHandler {
	return &ConfigHandler{
		DB:            database,
		MasterKey:     database.MasterKey,
		StorageTester: storagecheck.NewService(nil),
	}
}

type createStorageRequest struct {
	Name         string         `json:"name" binding:"required"`
	RcloneType   string         `json:"rclone_type" binding:"required"`
	RcloneConfig map[string]any `json:"rclone_config" binding:"required"`
}

type updateStorageRequest struct {
	Name         string         `json:"name"`
	RcloneType   string         `json:"rclone_type"`
	RcloneConfig map[string]any `json:"rclone_config"`
}

type testStorageRequest struct {
	RcloneType   string         `json:"rclone_type"`
	RcloneConfig map[string]any `json:"rclone_config"`
	VerifyWrite  bool           `json:"verify_write"`
}

type storageResponse struct {
	ID           string         `json:"id"`
	Name         string         `json:"name"`
	RcloneType   string         `json:"rclone_type"`
	RcloneConfig map[string]any `json:"rclone_config"`
	CreatedAt    time.Time      `json:"created_at"`
}

func RegisterStorageRoutes(rg *gin.RouterGroup, h *ConfigHandler) {
	rg.GET("/storage/providers", h.ListProviders)
	rg.POST("/storage", h.CreateStorage)
	rg.POST("/storage/test", h.TestUnsavedStorage)
	rg.GET("/storage", h.ListStorage)
	rg.GET("/storage/:id", h.GetStorage)
	rg.PUT("/storage/:id", h.UpdateStorage)
	rg.DELETE("/storage/:id", h.DeleteStorage)
	rg.POST("/storage/:id/test", h.TestSavedStorage)
}

func (h *ConfigHandler) CreateStorage(c *gin.Context) {
	var request createStorageRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request"})
		return
	}

	resolved, _, ok := h.resolveStorage(c, nil, testStorageRequest{
		RcloneType: request.RcloneType, RcloneConfig: request.RcloneConfig,
	}, writeBareErrorResponse)
	if !ok {
		return
	}
	encryptedConfig, ok := h.encryptStringMap(c, resolved.RcloneConfig)
	if !ok {
		return
	}

	storage := db.StorageConfig{
		Name:         request.Name,
		RcloneType:   request.RcloneType,
		RcloneConfig: encryptedConfig,
	}
	if err := h.DB.DB.Create(&storage).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}

	h.writeStorageResponse(c, http.StatusCreated, storage)
}

func (h *ConfigHandler) ListStorage(c *gin.Context) {
	var configs []db.StorageConfig
	if err := h.DB.DB.Order("created_at DESC").Find(&configs).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}

	responses := make([]storageResponse, 0, len(configs))
	for _, storage := range configs {
		response, err := h.newStorageResponse(storage)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "decrypt storage config"})
			return
		}
		responses = append(responses, response)
	}

	writeDataResponse(c, http.StatusOK, responses)
}

func (h *ConfigHandler) GetStorage(c *gin.Context) {
	storage, ok := h.findStorageByID(c, c.Param("id"))
	if !ok {
		return
	}

	h.writeStorageResponse(c, http.StatusOK, storage)
}

func (h *ConfigHandler) UpdateStorage(c *gin.Context) {
	storage, ok := h.findStorageByID(c, c.Param("id"))
	if !ok {
		return
	}
	configChanged := false

	var request updateStorageRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request"})
		return
	}

	if request.Name != "" {
		storage.Name = request.Name
	}
	if request.RcloneConfig != nil || request.RcloneType != "" {
		resolved, changed, ok := h.resolveStorage(c, &storage, testStorageRequest{
			RcloneType: request.RcloneType, RcloneConfig: request.RcloneConfig,
		}, writeBareErrorResponse)
		if !ok {
			return
		}
		if changed {
			encrypted, ok := h.encryptStringMap(c, resolved.RcloneConfig)
			if !ok {
				return
			}
			storage.RcloneType = resolved.RcloneType
			storage.RcloneConfig = encrypted
			configChanged = true
		}
	}

	agentIDs, err := h.saveStorageUpdate(storage, configChanged)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		c.JSON(http.StatusNotFound, gin.H{"error": "storage config not found"})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}

	h.publishStorageChanged(agentIDs)

	h.writeStorageResponse(c, http.StatusOK, storage)
}

func (h *ConfigHandler) DeleteStorage(c *gin.Context) {
	id := c.Param("id")
	referenced := errors.New("storage config is referenced by policies")
	err := h.DB.DB.Transaction(func(tx *gorm.DB) error {
		var count int64
		if err := tx.Model(&db.BackupPolicy{}).Where("storage_id = ?", id).Count(&count).Error; err != nil {
			return err
		}
		if count > 0 {
			return referenced
		}
		result := tx.Delete(&db.StorageConfig{}, "id = ?", id)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return gorm.ErrRecordNotFound
		}
		return nil
	})
	switch {
	case errors.Is(err, referenced):
		c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
		return
	case errors.Is(err, gorm.ErrRecordNotFound):
		c.JSON(http.StatusNotFound, gin.H{"error": "storage config not found"})
		return
	case err != nil:
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	c.Status(http.StatusNoContent)
}

func (h *ConfigHandler) TestUnsavedStorage(c *gin.Context) {
	var request testStorageRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		writeErrorResponse(c, http.StatusBadRequest, "invalid request")
		return
	}

	h.testStorage(c, nil, request)
}

func (h *ConfigHandler) TestSavedStorage(c *gin.Context) {
	storage, ok := h.findStorageByIDWithErrorWriter(c, c.Param("id"), writeErrorResponse)
	if !ok {
		return
	}
	// Accept a bodyless request from older clients. An editor can send its
	// unsaved draft here to resolve masked fields without ever storing it.
	var request testStorageRequest
	if c.Request.ContentLength != 0 {
		if err := c.ShouldBindJSON(&request); err != nil {
			writeErrorResponse(c, http.StatusBadRequest, "invalid request")
			return
		}
	}
	h.testStorage(c, &storage, request)
}

func (h *ConfigHandler) testStorage(c *gin.Context, storage *db.StorageConfig, request testStorageRequest) {
	resolved, _, ok := h.resolveStorage(c, storage, request, writeErrorResponse)
	if !ok {
		return
	}
	if err := storagecheck.ValidateTestRequest(resolved); err != nil {
		writeErrorResponse(c, http.StatusBadRequest, err.Error())
		return
	}
	result := h.storageTester().Test(c.Request.Context(), resolved)
	writeStorageTestResult(c, http.StatusOK, result)
}

func (h *ConfigHandler) ListProviders(c *gin.Context) {
	if h.ProviderLoader == nil {
		writeDataResponse(c, http.StatusOK, []storagecheck.S3Provider{})
		return
	}
	providers, err := h.ProviderLoader.Load()
	if err != nil {
		writeDataResponse(c, http.StatusOK, []storagecheck.S3Provider{})
		return
	}
	writeDataResponse(c, http.StatusOK, providers)
}

func writeStorageTestResult(c *gin.Context, status int, result storagecheck.Result) {
	c.JSON(status, gin.H{
		"ok":   true,
		"data": result,
	})
}

func (h *ConfigHandler) saveStorageUpdate(storage db.StorageConfig, configChanged bool) ([]string, error) {
	var agentIDs []string

	err := h.DB.DB.Transaction(func(tx *gorm.DB) error {
		// Never recreate a concurrently deleted store. A rename must not
		// restore credentials from an older read of this row.
		fields := []string{"name"}
		if configChanged {
			fields = append(fields, "rclone_type", "rclone_config")
		}
		result := tx.Model(&storage).Select(fields).Updates(&storage)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return gorm.ErrRecordNotFound
		}
		if !configChanged {
			return nil
		}

		mark := h.markReferencedPoliciesUnsynced
		if h.markReferencedPoliciesUnsyncedFunc != nil {
			mark = h.markReferencedPoliciesUnsyncedFunc
		}

		affectedAgentIDs, err := mark(tx, storage.ID)
		if err != nil {
			return err
		}
		agentIDs = affectedAgentIDs
		return nil
	})
	if err != nil {
		return nil, err
	}

	return agentIDs, nil
}

func (h *ConfigHandler) markReferencedPoliciesUnsynced(tx *gorm.DB, storageID string) ([]string, error) {
	var policies []db.BackupPolicy
	if err := tx.Where("storage_id = ?", storageID).Find(&policies).Error; err != nil {
		return nil, err
	}
	if len(policies) == 0 {
		return nil, nil
	}

	if err := tx.Model(&db.BackupPolicy{}).Where("storage_id = ?", storageID).Update("synced", false).Error; err != nil {
		return nil, err
	}

	seenAgents := make(map[string]bool, len(policies))
	agentIDs := make([]string, 0, len(policies))
	for _, policy := range policies {
		if seenAgents[policy.AgentID] {
			continue
		}
		seenAgents[policy.AgentID] = true
		agentIDs = append(agentIDs, policy.AgentID)
	}

	return agentIDs, nil
}

func (h *ConfigHandler) publishStorageChanged(agentIDs []string) {
	if h.EventBus == nil {
		return
	}

	for _, agentID := range agentIDs {
		h.EventBus.Publish(events.Event{
			Type: events.PolicyChanged,
			Payload: map[string]interface{}{
				"agent_id": agentID,
				"action":   "storage_updated",
			},
		})
	}
}

func (h *ConfigHandler) findStorageByID(c *gin.Context, id string) (db.StorageConfig, bool) {
	return h.findStorageByIDWithErrorWriter(c, id, writeBareErrorResponse)
}

func (h *ConfigHandler) findStorageByIDWithErrorWriter(c *gin.Context, id string, writeError func(*gin.Context, int, string)) (db.StorageConfig, bool) {
	var storage db.StorageConfig
	if err := h.DB.DB.First(&storage, "id = ?", id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			writeError(c, http.StatusNotFound, "storage config not found")
			return db.StorageConfig{}, false
		}

		writeError(c, http.StatusInternalServerError, "database error")
		return db.StorageConfig{}, false
	}

	return storage, true
}

func (h *ConfigHandler) writeStorageResponse(c *gin.Context, status int, storage db.StorageConfig) {
	response, err := h.newStorageResponse(storage)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "decrypt storage config"})
		return
	}

	writeDataResponse(c, status, response)
}

func (h *ConfigHandler) newStorageResponse(storage db.StorageConfig) (storageResponse, error) {
	config, err := h.decryptMap(storage.RcloneConfig)
	if err != nil {
		return storageResponse{}, err
	}

	return storageResponse{
		ID:           storage.ID,
		Name:         storage.Name,
		RcloneType:   storage.RcloneType,
		RcloneConfig: redactRcloneConfig(config),
		CreatedAt:    storage.CreatedAt,
	}, nil
}

func (h *ConfigHandler) encryptMap(c *gin.Context, value map[string]any) (string, bool) {
	return h.encryptJSON(c, value)
}

func (h *ConfigHandler) encryptStringMap(c *gin.Context, value map[string]string) (string, bool) {
	return h.encryptJSON(c, value)
}

func (h *ConfigHandler) encryptJSON(c *gin.Context, value any) (string, bool) {
	plaintext, err := json.Marshal(value)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request"})
		return "", false
	}

	ciphertext, err := db.Encrypt(string(plaintext), h.MasterKey)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "encryption failed"})
		return "", false
	}

	return ciphertext, true
}

func (h *ConfigHandler) decryptMap(ciphertext string) (map[string]any, error) {
	plaintext, err := db.Decrypt(ciphertext, h.MasterKey)
	if err != nil {
		return nil, err
	}

	var result map[string]any
	if err := json.Unmarshal([]byte(plaintext), &result); err != nil {
		return nil, err
	}

	return result, nil
}

// resolveStorage applies the same rules to saving and testing. In particular,
// a masked password must not become a literal password on a new remote.
func (h *ConfigHandler) resolveStorage(c *gin.Context, storage *db.StorageConfig, draft testStorageRequest, writeError func(*gin.Context, int, string)) (storagecheck.Request, bool, bool) {
	var empty storagecheck.Request
	var current map[string]string
	if storage != nil {
		raw, err := h.decryptMap(storage.RcloneConfig)
		if err != nil {
			writeError(c, http.StatusInternalServerError, "decrypt storage config")
			return empty, false, false
		}
		var ok bool
		current, ok = stringifyRcloneConfigWithErrorWriter(c, raw, writeError)
		if !ok {
			return empty, false, false
		}
		if draft.RcloneType == "" {
			draft.RcloneType = storage.RcloneType
		}
		if draft.RcloneConfig == nil && draft.RcloneType == storage.RcloneType {
			draft.RcloneConfig = raw
		}
	}
	if draft.RcloneType == "" || draft.RcloneConfig == nil {
		writeError(c, http.StatusBadRequest, "rclone_type and rclone_config are required")
		return empty, false, false
	}
	config, ok := stringifyRcloneConfigWithErrorWriter(c, draft.RcloneConfig, writeError)
	if !ok {
		return empty, false, false
	}
	reused := false
	for key, value := range config {
		if value != redactedSecretValue {
			continue
		}
		original, found := current[key]
		if !isRcloneSecretKey(key) || !found || original == redactedSecretValue || storage == nil || storage.RcloneType != draft.RcloneType {
			writeError(c, http.StatusBadRequest, "re-enter credentials for this storage endpoint")
			return empty, false, false
		}
		config[key] = original
		reused = true
	}
	// Resolve all placeholders first: the S3 access key ID is itself masked,
	// but it is also the account to which the secret key is bound.
	if reused && !sameStorageTarget(draft.RcloneType, current, config) {
		writeError(c, http.StatusBadRequest, "re-enter credentials for this storage endpoint")
		return empty, false, false
	}
	resolved := storagecheck.Request{RcloneType: draft.RcloneType, RcloneConfig: config, VerifyWrite: draft.VerifyWrite}
	if err := storagecheck.ValidateRequest(resolved); err != nil {
		writeError(c, http.StatusBadRequest, err.Error())
		return empty, false, false
	}
	changed := storage == nil || storage.RcloneType != draft.RcloneType || !maps.Equal(config, current)
	return resolved, changed, true
}

// Treat unrecognized options as part of the target, not as harmless metadata.
// Only ignore known credential rotations and same-origin WebDAV directory edits.
func sameStorageTarget(backend string, current, next map[string]string) bool {
	old, draft := maps.Clone(current), maps.Clone(next)
	if backend == "webdav" && !sameWebDAVOrigin(old["url"], draft["url"]) {
		return false
	}
	for _, cfg := range []map[string]string{old, draft} {
		for key := range cfg {
			if key != strings.ToLower(key) {
				return false
			}
		}
		switch backend {
		case "s3":
			delete(cfg, "secret_access_key")
		case "sftp":
			if cfg["port"] == "" {
				cfg["port"] = "22"
			}
			delete(cfg, "pass")
		case "webdav":
			delete(cfg, "url")
			delete(cfg, "pass")
			if cfg["vendor"] == "" {
				cfg["vendor"] = "other"
			}
		}
	}
	return maps.Equal(old, draft)
}

func sameWebDAVOrigin(a, b string) bool {
	oldURL, oldErr := rcloneconfig.WebDAVEndpoint(a)
	newURL, newErr := rcloneconfig.WebDAVEndpoint(b)
	return oldErr == nil && newErr == nil && oldURL.Scheme == newURL.Scheme && strings.EqualFold(oldURL.Host, newURL.Host)
}

func (h *ConfigHandler) storageTester() StorageTester {
	if h.StorageTester != nil {
		return h.StorageTester
	}
	return storagecheck.NewService(nil)
}

func stringifyRcloneConfigWithErrorWriter(c *gin.Context, config map[string]any, writeError func(*gin.Context, int, string)) (map[string]string, bool) {
	result := make(map[string]string, len(config))
	for key, value := range config {
		stringValue, ok := value.(string)
		if !ok {
			writeError(c, http.StatusBadRequest, "rclone config values must be strings")
			return nil, false
		}
		result[key] = stringValue
	}
	return result, true
}

func writeBareErrorResponse(c *gin.Context, status int, message string) {
	c.JSON(status, gin.H{"error": message})
}

const redactedSecretValue = "[redacted]"

func redactRcloneConfig(config map[string]any) map[string]any {
	redacted := make(map[string]any, len(config))
	for key, value := range config {
		if isRcloneSecretKey(key) {
			redacted[key] = redactedSecretValue
			continue
		}
		redacted[key] = value
	}

	return redacted
}

func isRcloneSecretKey(key string) bool {
	return storagecheck.IsSecretConfigKey(key)
}
