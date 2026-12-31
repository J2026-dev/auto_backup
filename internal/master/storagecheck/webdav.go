package storagecheck

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// probeWebDAV runs only on explicit request. Operate on a single, fresh file
// at the configured DAV root, never a repository, directory or wildcard.
func probeWebDAV(ctx context.Context, runner Runner, configPath string) (result error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	remote := "vaultfleet:auto-backup-check-" + rand.Text() + ".txt"
	data := []byte(rand.Text() + "\n")
	upload := filepath.Join(filepath.Dir(configPath), "upload.txt")
	download := filepath.Join(filepath.Dir(configPath), "download.txt")
	if err := os.WriteFile(upload, data, 0o600); err != nil {
		return err
	}

	// A timed-out PUT may already have reached the server. Always try to
	// remove this exact object, even when the request has been cancelled.
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if err := runner.Run(cleanupCtx, configPath, "deletefile", remote, "--retries", "1"); err != nil {
			result = errors.Join(result, fmt.Errorf("WebDAV cleanup failed (%s): %w", remote, err))
		}
	}()
	if err := runner.Run(ctx, configPath, "copyto", upload, remote, "--immutable", "--retries", "1"); err != nil {
		return fmt.Errorf("WebDAV upload failed: %w", err)
	}
	if err := runner.Run(ctx, configPath, "copyto", remote, download, "--max-transfer", "1k", "--retries", "1"); err != nil {
		return fmt.Errorf("WebDAV download failed: %w", err)
	}
	got, err := os.ReadFile(download)
	if err != nil || !bytes.Equal(got, data) {
		return errors.New("WebDAV verification failed: downloaded data is missing or differs from the upload")
	}
	return nil
}
