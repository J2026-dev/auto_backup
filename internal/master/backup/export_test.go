package backup

import (
	"archive/zip"
	"bytes"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/J2026-dev/auto_backup/internal/master/db"
)

func setupTestDataDir(t *testing.T) string {
	t.Helper()

	dataDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dataDir, "vaultfleet.db"), []byte("db data"), 0644))
	require.NoError(t, os.WriteFile(filepath.Join(dataDir, "master.key"), []byte("master key"), 0600))

	rollbackDir := filepath.Join(dataDir, "rollback")
	require.NoError(t, os.MkdirAll(rollbackDir, 0755))
	require.NoError(t, os.WriteFile(filepath.Join(rollbackDir, "20260517-030000.zip"), []byte("rollback"), 0644))

	return dataDir
}

func TestExportDataDir(t *testing.T) {
	dataDir := setupTestDataDir(t)

	buf, err := ExportDataDir(dataDir)

	require.NoError(t, err)
	require.NotNil(t, buf)
	assert.NotZero(t, buf.Len())

	entries := readZipEntries(t, buf.Bytes())
	assert.Contains(t, entries, "vaultfleet.db")
	assert.Contains(t, entries, "master.key")
	assert.NotContains(t, entries, "rollback/20260517-030000.zip")
}

func TestExportDataDir_SkipsBackupZip(t *testing.T) {
	dataDir := setupTestDataDir(t)
	require.NoError(t, os.WriteFile(filepath.Join(dataDir, "backup.zip"), []byte("pending restore"), 0644))

	buf, err := ExportDataDir(dataDir)

	require.NoError(t, err)
	entries := readZipEntries(t, buf.Bytes())
	assert.NotContains(t, entries, "backup.zip")
}

func TestExportDataDir_EmptyDir(t *testing.T) {
	dataDir := t.TempDir()

	buf, err := ExportDataDir(dataDir)

	require.NoError(t, err)
	require.NotNil(t, buf)
	assert.NotZero(t, buf.Len())
	assert.Empty(t, readZipEntries(t, buf.Bytes()))
}

func TestExportDataDir_PreservesSubdirs(t *testing.T) {
	dataDir := setupTestDataDir(t)
	nestedPath := filepath.Join(dataDir, "configs", "rclone", "remote.conf")
	require.NoError(t, os.MkdirAll(filepath.Dir(nestedPath), 0755))
	require.NoError(t, os.WriteFile(nestedPath, []byte("remote config"), 0644))

	buf, err := ExportDataDir(dataDir)

	require.NoError(t, err)
	entries := readZipEntries(t, buf.Bytes())
	assert.Contains(t, entries, "configs/rclone/remote.conf")
}

func readZipEntries(t *testing.T, data []byte) map[string][]byte {
	t.Helper()

	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	require.NoError(t, err)

	entries := make(map[string][]byte, len(reader.File))
	for _, file := range reader.File {
		rc, err := file.Open()
		require.NoError(t, err)

		content, err := io.ReadAll(rc)
		require.NoError(t, err)
		require.NoError(t, rc.Close())

		entries[file.Name] = content
	}
	return entries
}

func TestExportDataDir_LinkedRootIncludesOriginalFiles(t *testing.T) {
	dir := setupTestDataDir(t)
	link := filepath.Join(t.TempDir(), "data")
	if err := os.Symlink(dir, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".import-staging.zip"), []byte("pending"), 0600))
	buf, err := ExportDataDir(link)
	require.NoError(t, err)
	entries := readZipEntries(t, buf.Bytes())
	assert.Equal(t, []byte("db data"), entries["vaultfleet.db"])
	assert.Equal(t, []byte("master key"), entries["master.key"])
	assert.NotContains(t, entries, ".import-staging.zip")
}

func TestOfflineRollbackIncludesUncheckpointedConfigAndChecksKey(t *testing.T) {
	source, err := db.New(t.TempDir())
	require.NoError(t, err)
	pool, err := source.DB.DB()
	require.NoError(t, err)
	defer pool.Close()
	require.NoError(t, source.DB.Exec("PRAGMA journal_mode=WAL").Error)
	ciphertext, err := db.Encrypt(`{"bucket":"archive"}`, source.MasterKey)
	require.NoError(t, err)
	config := db.StorageConfig{Name: "archive", RcloneConfig: ciphertext}
	require.NoError(t, source.DB.Create(&config).Error)

	// Capture the files while quiescent but before SQLite checkpoints on close.
	buf, err := ExportDataDir(source.DataDir)
	require.NoError(t, err)
	entries := readZipEntries(t, buf.Bytes())
	require.NotEmpty(t, entries["vaultfleet.db-wal"])
	target := setupTestDataDir(t)
	wrongKey := make(map[string]string)
	for name, data := range entries {
		wrongKey[name] = string(data)
	}
	wrongKey["master.key"] = string(make([]byte, 32))
	createTestBackupZip(t, target, wrongKey)
	result := ValidateBackupZip(createZipBytes(t, wrongKey))
	require.False(t, result.Valid)
	require.Contains(t, result.Errors[0], "master.key")
	restored, err := CheckAndRestore(target)
	require.ErrorContains(t, err, "master.key")
	require.False(t, restored)
	assertFileContent(t, filepath.Join(target, "master.key"), "master key")

	require.NoError(t, os.WriteFile(filepath.Join(target, "backup.zip"), buf.Bytes(), 0600))
	restored, err = CheckAndRestore(target)
	require.NoError(t, err)
	require.True(t, restored)
	other, err := db.New(target)
	require.NoError(t, err)
	otherPool, err := other.DB.DB()
	require.NoError(t, err)
	defer otherPool.Close()
	var got db.StorageConfig
	require.NoError(t, other.DB.First(&got, "id = ?", config.ID).Error)
	plaintext, err := db.Decrypt(got.RcloneConfig, other.MasterKey)
	require.NoError(t, err)
	assert.Equal(t, `{"bucket":"archive"}`, plaintext)
}
