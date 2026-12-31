package backup

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/J2026-dev/auto_backup/internal/master/db"
)

// ExportSnapshot includes committed WAL transactions without racing concurrent
// writes or checkpoints while the data directory is being archived.
func ExportSnapshot(ctx context.Context, database *db.Database) (*bytes.Buffer, error) {
	dir, err := os.MkdirTemp("", "auto_backup-export-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)

	if err := database.DB.WithContext(ctx).Exec("VACUUM INTO ?", filepath.Join(dir, "vaultfleet.db")).Error; err != nil {
		return nil, fmt.Errorf("snapshot database: %w", err)
	}
	if len(database.MasterKey) != masterKeySize {
		return nil, fmt.Errorf("invalid master.key length")
	}
	if err := os.WriteFile(filepath.Join(dir, "master.key"), database.MasterKey, 0600); err != nil {
		return nil, err
	}
	return exportDataDir(database.DataDir, dir)
}

// ExportDataDir archives an offline data directory. Keep its WAL for rollback.
func ExportDataDir(dataDir string) (*bytes.Buffer, error) {
	return exportDataDir(dataDir, "")
}

func exportDataDir(dataDir, snapshotDir string) (*bytes.Buffer, error) {
	// WalkDir does not follow even the root symlink. Resolve the configured
	// directory once so a linked data volume cannot yield an empty rollback.
	root, err := filepath.EvalSymlinks(dataDir)
	if err != nil {
		return nil, err
	}
	dataDir = root
	var buf bytes.Buffer
	archive := zip.NewWriter(&buf)
	if snapshotDir != "" {
		for _, name := range requiredFiles {
			if err := addFileToZip(archive, filepath.Join(snapshotDir, name), name); err != nil {
				_ = archive.Close()
				return nil, err
			}
		}
	}

	if err := filepath.WalkDir(dataDir, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return fmt.Errorf("walk %s: %w", path, walkErr)
		}
		if path == dataDir {
			return nil
		}

		relPath, err := filepath.Rel(dataDir, path)
		if err != nil {
			return fmt.Errorf("relative path for %s: %w", path, err)
		}
		zipName := filepath.ToSlash(relPath)

		if reservedName(zipName) {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.IsDir() || entry.Type()&os.ModeType != 0 {
			return nil
		}
		if snapshotDir != "" {
			switch strings.ToLower(zipName) {
			case "vaultfleet.db", "vaultfleet.db-wal", "vaultfleet.db-shm", "vaultfleet.db-journal", "master.key":
				return nil
			}
		}

		if err := addFileToZip(archive, path, zipName); err != nil {
			return err
		}
		return nil
	}); err != nil {
		_ = archive.Close()
		return nil, fmt.Errorf("export data dir %s: %w", dataDir, err)
	}

	if err := archive.Close(); err != nil {
		return nil, fmt.Errorf("close export zip: %w", err)
	}

	return &buf, nil
}

func addFileToZip(archive *zip.Writer, path, zipName string) error {
	fileInfo, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("stat %s: %w", path, err)
	}

	header, err := zip.FileInfoHeader(fileInfo)
	if err != nil {
		return fmt.Errorf("create zip header for %s: %w", path, err)
	}
	header.Name = zipName
	header.Method = zip.Deflate

	writer, err := archive.CreateHeader(header)
	if err != nil {
		return fmt.Errorf("create zip entry %s: %w", zipName, err)
	}

	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open %s: %w", path, err)
	}
	defer file.Close()

	if _, err := io.Copy(writer, file); err != nil {
		return fmt.Errorf("write zip entry %s: %w", zipName, err)
	}
	return nil
}
