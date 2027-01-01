package backup

import (
	"archive/zip"
	"bytes"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testBackupFiles(t *testing.T) map[string]string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "vaultfleet.db")
	database, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	_, err = database.Exec("CREATE TABLE users(id TEXT PRIMARY KEY, username TEXT)")
	require.NoError(t, err)
	require.NoError(t, database.Close())
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	return map[string]string{"vaultfleet.db": string(data), "master.key": "0123456789abcdef0123456789abcdef"}
}

func createZipBytes(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for name, content := range files {
		f, err := w.Create(name)
		require.NoError(t, err)
		_, err = f.Write([]byte(content))
		require.NoError(t, err)
	}
	require.NoError(t, w.Close())
	return buf.Bytes()
}

func TestValidateBackupZip_Valid(t *testing.T) {
	data := createZipBytes(t, testBackupFiles(t))
	result := ValidateBackupZip(data)
	assert.True(t, result.Valid)
	assert.Empty(t, result.Errors)
	assert.Contains(t, result.Files, "vaultfleet.db")
	assert.Contains(t, result.Files, "master.key")
}

func TestValidateBackupZip_MissingDB(t *testing.T) {
	data := createZipBytes(t, map[string]string{
		"master.key": "key data",
	})
	result := ValidateBackupZip(data)
	assert.False(t, result.Valid)
	assert.Contains(t, result.Errors, "缺少必需文件: vaultfleet.db")
}

func TestValidateBackupZip_MissingKey(t *testing.T) {
	data := createZipBytes(t, map[string]string{
		"vaultfleet.db": "db data",
	})
	result := ValidateBackupZip(data)
	assert.False(t, result.Valid)
	assert.Contains(t, result.Errors, "缺少必需文件: master.key")
}

func TestValidateBackupZip_InvalidZip(t *testing.T) {
	result := ValidateBackupZip([]byte("not a zip"))
	assert.False(t, result.Valid)
	assert.NotEmpty(t, result.Errors)
}

func TestValidateBackupZip_PathTraversal(t *testing.T) {
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	f, _ := w.Create("../escape.txt")
	f.Write([]byte("bad"))
	f2, _ := w.Create("vaultfleet.db")
	f2.Write([]byte("db"))
	f3, _ := w.Create("master.key")
	f3.Write([]byte("key"))
	w.Close()

	result := ValidateBackupZip(buf.Bytes())
	assert.False(t, result.Valid)
}

func TestValidateBackupZip_Empty(t *testing.T) {
	result := ValidateBackupZip(nil)
	assert.False(t, result.Valid)
}

func TestValidateBackupFile_SizeLimit(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "big.zip")
	require.NoError(t, os.WriteFile(path, []byte("large"), 0600))
	result, err := ValidateBackupFile(path, 1)
	require.NoError(t, err)
	assert.False(t, result.Valid)
}

func TestValidateBackupZip_VerifiesPayloadCRC(t *testing.T) {
	files := testBackupFiles(t)
	files["config"] = "settings"
	data := createZipBytes(t, files)
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	require.NoError(t, err)
	for _, f := range reader.File {
		if f.Name == "config" {
			offset, err := f.DataOffset()
			require.NoError(t, err)
			data[offset+1] ^= 0x80
		}
	}
	result := ValidateBackupZip(data)
	require.False(t, result.Valid)
	require.Contains(t, result.Errors[0], "config")
}

func TestValidateBackupZip_BoundsTotalExpansion(t *testing.T) {
	reader := &zip.Reader{File: []*zip.File{
		{FileHeader: zip.FileHeader{Name: "vaultfleet.db", UncompressedSize64: maxExpandedImportSize}},
		{FileHeader: zip.FileHeader{Name: "master.key", UncompressedSize64: 32}},
	}}
	result := validateInTemp(reader)
	require.False(t, result.Valid)
	require.Contains(t, result.Errors[0], "解压")
}

func TestStartupImportLimitsBeforeLiveDataChanges(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "existing")
	require.NoError(t, os.WriteFile(marker, []byte("intact"), 0600))
	file, err := os.Create(filepath.Join(dir, "backup.zip"))
	require.NoError(t, err)
	require.NoError(t, file.Truncate(MaxImportSize+1))
	require.NoError(t, file.Close())
	restored, err := CheckAndRestore(dir)
	require.ErrorContains(t, err, "exceeds")
	require.False(t, restored)
	require.FileExists(t, marker)
	for _, r := range []*zip.Reader{
		{File: make([]*zip.File, maxImportEntries+1)},
		{File: []*zip.File{{FileHeader: zip.FileHeader{Name: "large", UncompressedSize64: maxExpandedImportSize + 1}}}},
	} {
		files, err := unpackBackup(r, dir)
		require.Error(t, err)
		require.Nil(t, files)
	}
	require.NoFileExists(t, filepath.Join(dir, "large"))
	require.True(t, reservedName("bootstrap.token"))
	require.True(t, reservedName(".bootstrap-tmp"))
}
