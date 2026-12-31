package api

import (
	"net/http"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/J2026-dev/auto_backup/internal/master/db"
)

func TestWebDAVEditorTestAndSecretReuse(t *testing.T) {
	setup := setupTestConfigAPI(t)
	tester := &fakeStorageTester{}
	handler := NewConfigHandler(setup.database)
	handler.StorageTester = tester
	router := gin.New()
	RegisterStorageRoutes(router.Group("/api"), handler)
	config := map[string]any{"url": "https://dav.example.test/dav/", "user": "backup", "pass": "secret-123"}
	draft := map[string]any{"name": "Cloud", "rclone_type": "webdav", "rclone_config": config}
	w := postAnyJSON(t, router, "/api/storage", draft)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	id := parseJSON(t, w)["id"].(string)
	path := "/api/storage/" + id
	assert.NotContains(t, w.Body.String(), "secret-123")
	config["pass"] = redactedSecretValue
	config["url"] = "https://dav.example.test/dav/other/"
	draft["verify_write"] = true
	w = postAnyJSON(t, router, path+"/test", draft)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Len(t, tester.requests, 1)
	req := tester.requests[0]
	assert.True(t, req.VerifyWrite)
	assert.Equal(t, "secret-123", req.RcloneConfig["pass"])
	assert.Equal(t, config["url"], req.RcloneConfig["url"])
	w = postAnyJSON(t, router, path+"/test", nil)
	require.Equal(t, http.StatusOK, w.Code)
	require.Len(t, tester.requests, 2)
	assert.False(t, tester.requests[1].VerifyWrite)
	assert.Equal(t, "https://dav.example.test/dav/", tester.requests[1].RcloneConfig["url"])
	w = postAnyJSON(t, router, "/api/storage/test", draft)
	require.Equal(t, http.StatusBadRequest, w.Code)
	for _, endpoint := range []string{"https://other.example.test/dav/", "http://dav.example.test/dav/", "https://dav.example.test:9443/dav/"} {
		config["url"] = endpoint
		w = postAnyJSON(t, router, path+"/test", draft)
		require.Equal(t, http.StatusBadRequest, w.Code)
		w = putJSON(t, router, path, draft)
		require.Equal(t, http.StatusBadRequest, w.Code)
	}
	require.Len(t, tester.requests, 2)
	config["pass"] = "new-secret"
	w = putJSON(t, router, path, draft)
	require.Equal(t, http.StatusOK, w.Code)
	require.NotContains(t, w.Body.String(), "new-secret")
}

func TestWebDAVPolicyDefaultsAndValidation(t *testing.T) {
	setup := setupTestPolicyAPI(t)
	agent := createPolicyTestAgent(t, setup.database)
	storage := db.StorageConfig{Name: "WebDAV", RcloneType: "webdav", RcloneConfig: mustEncryptMap(t, setup.database, map[string]any{"url": "https://example.org/dav"})}
	require.NoError(t, setup.database.DB.Create(&storage).Error)
	body := map[string]any{"agent_id": agent.ID, "storage_id": storage.ID, "backup_dirs": []string{"/srv/data"}, "schedule": "0 2 * * *", "retention": map[string]int{"keep_last": 3}}
	for _, repo := range []string{"../x", "a/../b", "/", "x//y", ".", "/var/backups", "a\\b", "https://example.org"} {
		body["repo_path"] = repo
		w := postAnyJSON(t, setup.router, "/api/policies", body)
		require.Equal(t, http.StatusBadRequest, w.Code, repo)
	}
	delete(body, "repo_path")
	w := postAnyJSON(t, setup.router, "/api/policies", body)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	created := parseJSON(t, w)
	id := created["id"].(string)
	assert.Equal(t, "auto_backup/"+agent.ID, created["repo_path"])
	var policy db.BackupPolicy
	require.NoError(t, setup.database.DB.First(&policy, "id = ?", id).Error)
	pushed, err := policyPushPayload(setup.database, policy, storage)
	require.NoError(t, err)
	assert.Equal(t, "other", pushed.Storage.RcloneConfig["vendor"])
	assert.Equal(t, webDAVDefaults(), pushed.Storage.RcloneArgs)
	w = postAnyJSON(t, setup.router, "/api/policies", body)
	require.Equal(t, http.StatusConflict, w.Code)
	for _, invalid := range []map[string]any{{"schedule": "bad-cron"}, {"schedule": "TZ=UTC"}, {"backup_dirs": []string{}}, {"backup_dirs": []string{"relative"}}, {"retention": map[string]any{"keep_last": 1.5}}, {"retention": map[string]int{"keep_daily": 0}}, {"rclone_args": map[string]string{"tpslimit": "Inf"}}} {
		w = putJSON(t, setup.router, "/api/policies/"+id, invalid)
		require.Equal(t, http.StatusBadRequest, w.Code, invalid)
	}
	w = putJSON(t, setup.router, "/api/policies/"+id, map[string]any{"schedule": "0 0 2 * * *", "rclone_args": map[string]string{}})
	require.Equal(t, http.StatusOK, w.Code)
	require.Empty(t, parseJSON(t, w)["rclone_args"])
}
