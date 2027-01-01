package backup

import (
	"archive/zip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// CheckAndRestore restores dataDir from dataDir/backup.zip when it exists.
func CheckAndRestore(dataDir string) (bool, error) {
	backupPath := filepath.Join(dataDir, "backup.zip")
	info, err := os.Lstat(backupPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("stat backup zip %s: %w", backupPath, err)
	}

	if !info.Mode().IsRegular() {
		return false, fmt.Errorf("backup zip %s is not a regular file", backupPath)
	}

	if info.Size() > MaxImportSize {
		return false, fmt.Errorf("backup.zip exceeds %d bytes", MaxImportSize)
	}
	rollbackDir := restoreStagingParent(dataDir)
	if err := os.Mkdir(rollbackDir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return false, fmt.Errorf("create rollback dir: %w", err)
	}
	info, err = os.Lstat(rollbackDir)
	if err != nil || !info.IsDir() {
		return false, fmt.Errorf("invalid rollback directory %s", rollbackDir)
	}
	if err := os.Chmod(rollbackDir, 0700); err != nil {
		return false, fmt.Errorf("secure rollback dir %s: %w", rollbackDir, err)
	}
	stagingDir, err := os.MkdirTemp(rollbackDir, ".auto_backup-restore-*")
	if err != nil {
		return false, fmt.Errorf("create restore staging dir: %w", err)
	}
	defer os.RemoveAll(stagingDir)

	reader, err := zip.OpenReader(backupPath)
	if err != nil {
		return false, fmt.Errorf("open backup zip: %w", err)
	}
	_, err = unpackBackup(&reader.Reader, stagingDir)
	reader.Close() // Release backup.zip before committing the restore on Windows.
	if err != nil {
		return false, fmt.Errorf("check backup zip %s: %w", backupPath, err)
	}

	rollbackPath, err := createRollback(dataDir)
	if err != nil {
		return false, err
	}
	if err := replaceDataDirContents(dataDir, stagingDir); err != nil {
		return false, fmt.Errorf("replace data dir contents (rollback %s): %w", rollbackPath, err)
	}
	return true, nil
}

func restoreStagingParent(dataDir string) string {
	return filepath.Join(dataDir, "rollback")
}

func createRollback(dataDir string) (string, error) {
	rollbackZip, err := ExportDataDir(dataDir)
	if err != nil {
		return "", fmt.Errorf("create rollback archive: %w", err)
	}

	file, err := os.CreateTemp(restoreStagingParent(dataDir), time.Now().Format("20060102-150405")+"-*.zip")
	if err != nil {
		return "", fmt.Errorf("create rollback zip: %w", err)
	}
	if _, err = rollbackZip.WriteTo(file); err == nil {
		err = file.Sync()
	}
	if err = errors.Join(err, file.Close()); err != nil {
		_ = os.Remove(file.Name())
		return "", fmt.Errorf("write rollback zip %s: %w", file.Name(), err)
	}
	return file.Name(), nil
}

func replaceDataDirContents(dataDir, stagingDir string) error {
	entries, err := os.ReadDir(dataDir)
	if err != nil {
		return fmt.Errorf("read data dir %s: %w", dataDir, err)
	}
	stagedEntries, err := os.ReadDir(stagingDir)
	if err != nil {
		return fmt.Errorf("read restore staging dir %s: %w", stagingDir, err)
	}
	originals, err := os.MkdirTemp(restoreStagingParent(dataDir), ".auto_backup-original-*")
	if err != nil {
		return fmt.Errorf("prepare original data directory: %w", err)
	}

	// The data directory can be a mount point. Move individual top-level entries
	// on the same filesystem and undo in reverse order until backup.zip is gone.
	type move struct{ src, dst string }
	var done []move
	rename := func(from, to, name string) error {
		m := move{filepath.Join(from, name), filepath.Join(to, name)}
		if err := os.Rename(m.src, m.dst); err != nil {
			return err
		}
		done = append(done, m)
		return nil
	}
	undo := func(cause error) error {
		var undoErr error
		for i := len(done) - 1; i >= 0; i-- {
			m := done[i]
			undoErr = errors.Join(undoErr, os.Rename(m.dst, m.src))
		}
		if undoErr != nil {
			return errors.Join(cause, fmt.Errorf("incomplete rollback; original files retained in %s: %w", originals, undoErr))
		}
		_ = os.Remove(originals)
		return cause
	}
	for _, entry := range entries {
		if strings.EqualFold(entry.Name(), "rollback") || strings.EqualFold(entry.Name(), "backup.zip") {
			continue
		}
		if err := rename(dataDir, originals, entry.Name()); err != nil {
			return undo(fmt.Errorf("save original path %s: %w", entry.Name(), err))
		}
	}
	for _, entry := range stagedEntries {
		if err := rename(stagingDir, dataDir, entry.Name()); err != nil {
			return undo(fmt.Errorf("install restored path %s: %w", entry.Name(), err))
		}
	}
	if err := os.Remove(filepath.Join(dataDir, "backup.zip")); err != nil {
		return undo(fmt.Errorf("remove backup zip: %w", err))
	}
	_ = os.RemoveAll(originals)
	return nil
}

func extractFile(file *zip.File, targetPath string) error {
	rc, err := file.Open()
	if err != nil {
		return fmt.Errorf("open zip entry %s: %w", file.Name, err)
	}
	defer rc.Close()

	mode := file.Mode().Perm()
	if file.Name == "master.key" || file.Name == "vaultfleet.db" {
		mode = 0600
	} else if mode == 0 {
		mode = 0644
	}
	out, err := os.OpenFile(targetPath, os.O_CREATE|os.O_WRONLY|os.O_EXCL, mode)
	if err != nil {
		return fmt.Errorf("create restored file %s: %w", targetPath, err)
	}

	_, err = io.Copy(out, io.LimitReader(rc, int64(file.UncompressedSize64)+1))
	if err = errors.Join(err, out.Close()); err != nil {
		return fmt.Errorf("write restored file %s: %w", targetPath, err)
	}
	return nil
}
