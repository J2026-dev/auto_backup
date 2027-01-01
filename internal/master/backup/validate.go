package backup

import (
	"archive/zip"
	"bytes"
	"database/sql"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/glebarez/sqlite"

	"github.com/J2026-dev/auto_backup/internal/master/db"
)

const (
	MaxImportSize         = 100 << 20 // 100 MB
	maxExpandedImportSize = 1 << 30
	maxImportEntries      = 10000
	maxImportPaths        = 20000
	masterKeySize         = 32
)

type ValidationResult struct {
	Valid  bool     `json:"valid"`
	Files  []string `json:"files"`
	Errors []string `json:"errors"`
}

var requiredFiles = []string{"vaultfleet.db", "master.key"}

func invalidBackup(err error) ValidationResult {
	return ValidationResult{Errors: []string{err.Error()}}
}

func ValidateBackupZip(data []byte) ValidationResult {
	if len(data) == 0 {
		return invalidBackup(fmt.Errorf("备份文件为空"))
	}
	if len(data) > MaxImportSize {
		return invalidBackup(fmt.Errorf("文件大小超过限制 %d 字节", MaxImportSize))
	}
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return invalidBackup(fmt.Errorf("无法解析 zip 文件: %w", err))
	}
	return validateInTemp(reader)
}

func ValidateBackupFile(path string, maxSize int64) (ValidationResult, error) {
	if maxSize <= 0 {
		maxSize = MaxImportSize
	}
	info, err := os.Lstat(path)
	if err != nil {
		return ValidationResult{}, err
	}
	if !info.Mode().IsRegular() {
		return invalidBackup(fmt.Errorf("备份必须是普通文件")), nil
	}
	if info.Size() > maxSize {
		return invalidBackup(fmt.Errorf("文件大小 %d 字节超过限制 %d 字节", info.Size(), maxSize)), nil
	}
	reader, err := zip.OpenReader(path)
	if err != nil {
		return invalidBackup(fmt.Errorf("无法解析 zip 文件: %w", err)), nil
	}
	defer reader.Close()
	return validateInTemp(&reader.Reader), nil
}

func validateInTemp(reader *zip.Reader) ValidationResult {
	dir, err := os.MkdirTemp("", "auto_backup-validate-*")
	if err != nil {
		return invalidBackup(err)
	}
	defer os.RemoveAll(dir)
	files, err := unpackBackup(reader, dir)
	if err != nil {
		return invalidBackup(err)
	}
	return ValidationResult{Valid: true, Files: files}
}

func reservedName(name string) bool {
	root, _, _ := strings.Cut(strings.ToLower(name), "/")
	return root == "bootstrap.token" || strings.HasPrefix(root, ".bootstrap-") || root == "rollback" || root == "backup.zip" || root == ".import-staging.zip" || strings.HasPrefix(root, ".import-staging.zip-")
}

// Upload validation and startup restore must accept the same paths and payloads.
// Always extract into a private, empty directory, never over live data.
func unpackBackup(reader *zip.Reader, dir string) ([]string, error) {
	if len(reader.File) > maxImportEntries {
		return nil, fmt.Errorf("备份条目超过限制 %d", maxImportEntries)
	}
	remaining := uint64(maxExpandedImportSize)
	paths := make(map[string]struct{})
	files := make([]string, 0, len(reader.File))
	seen := make(map[string]bool)
	for _, f := range reader.File {
		if f.UncompressedSize64 > remaining {
			return nil, fmt.Errorf("备份解压后超过大小限制 %d 字节", maxExpandedImportSize)
		}
		remaining -= f.UncompressedSize64
		name := strings.TrimSuffix(f.Name, "/")
		if len(name) > 4096 || strings.Count(name, "/") > 64 {
			return nil, fmt.Errorf("backup path too deep or long")
		}
		// Count implicit directories as well as explicit entries before writing anything.
		for prefix := name; prefix != ""; {
			if _, ok := paths[prefix]; ok {
				break
			}
			paths[prefix] = struct{}{}
			if len(paths) > maxImportPaths {
				return nil, fmt.Errorf("too many restored paths")
			}
			slash := strings.LastIndexByte(prefix, '/')
			if slash < 0 {
				break
			}
			prefix = prefix[:slash]
		}
		if name == "." || !fs.ValidPath(name) || !filepath.IsLocal(name) || strings.ContainsAny(name, `\:`) {
			return nil, fmt.Errorf("unsafe zip entry path %q", f.Name)
		}
		if reservedName(name) {
			return nil, fmt.Errorf("reserved zip entry path %q", f.Name)
		}
		if _, exists := seen[name]; exists {
			return nil, fmt.Errorf("duplicate zip entry %q", name)
		}
		if !f.Mode().IsRegular() && f.Mode().Type() != os.ModeDir {
			return nil, fmt.Errorf("unsupported zip entry %q", f.Name)
		}
		seen[name] = f.Mode().IsRegular()
		files = append(files, f.Name)
	}
	for _, name := range requiredFiles {
		if !seen[name] {
			return nil, fmt.Errorf("缺少必需文件: %s", name)
		}
	}
	for _, f := range reader.File {
		target := filepath.Join(dir, filepath.FromSlash(f.Name))
		if f.Mode().IsDir() {
			perm := f.Mode().Perm()
			if perm == 0 {
				perm = 0755
			}
			if err := os.MkdirAll(target, perm); err != nil {
				return nil, err
			}
			continue
		}
		if f.Name == "master.key" && f.UncompressedSize64 != masterKeySize {
			return nil, fmt.Errorf("master.key 必须为 %d 字节", masterKeySize)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
			return nil, err
		}
		if err := extractFile(f, target); err != nil {
			return nil, err
		}
	}
	if err := checkDatabase(dir); err != nil {
		return nil, fmt.Errorf("vaultfleet.db 校验失败: %w", err)
	}
	return files, nil
}

func checkDatabase(dir string) error {
	path := filepath.Join(dir, "vaultfleet.db")
	// SQLite must reconstruct its shared-memory index from the archived WAL.
	if err := os.Remove(path + "-shm"); err != nil && !os.IsNotExist(err) {
		return err
	}
	database, err := sql.Open(sqlite.DriverName, path)
	if err != nil {
		return err
	}
	defer database.Close()
	var result string
	if err := database.QueryRow("PRAGMA quick_check(1)").Scan(&result); err != nil {
		return err
	}
	if result != "ok" {
		return fmt.Errorf("SQLite quick_check: %s", result)
	}
	// SQLite reports an empty database as healthy. Require a Master table too.
	if err := database.QueryRow("SELECT name FROM sqlite_master WHERE type='table' AND name='users'").Scan(&result); err != nil {
		return fmt.Errorf("缺少 Master 用户表: %w", err)
	}

	// A key with the right length may still belong to another Master. Older
	// databases may not have both tables, or may have no encrypted data yet.
	key, err := os.ReadFile(filepath.Join(dir, "master.key"))
	if err != nil {
		return err
	}
	for _, sample := range []struct{ table, query string }{
		{"storage_configs", "SELECT rclone_config FROM storage_configs WHERE rclone_config <> '' LIMIT 1"},
		{"backup_policies", "SELECT restic_password FROM backup_policies WHERE restic_password <> '' LIMIT 1"},
	} {
		var exists bool
		if err := database.QueryRow("SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name=?)", sample.table).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			continue
		}
		var ciphertext string
		err := database.QueryRow(sample.query).Scan(&ciphertext)
		if err == sql.ErrNoRows {
			continue
		}
		if err != nil {
			return err
		}
		if _, err := db.Decrypt(ciphertext, key); err != nil {
			return fmt.Errorf("master.key 无法解密 %s 中的配置", sample.table)
		}
	}
	return nil
}
