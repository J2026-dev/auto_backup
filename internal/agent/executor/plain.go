package executor

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// PlainRunner maintains one unencrypted rclone mirror when explicitly selected.
type PlainRunner struct {
	RcloneConfPath  string
	RepoPath        string
	CacheDir        string
	RcloneExtraArgs map[string]string
}

func (r PlainRunner) remoteArg(subPath string) string {
	if subPath == "" {
		return "vaultfleet:" + filepath.ToSlash(r.RepoPath)
	}
	return "vaultfleet:" + path.Join(filepath.ToSlash(r.RepoPath), subPath)
}

func (r PlainRunner) baseEnv() []string {
	env := make([]string, 0, len(os.Environ())+1)
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "RCLONE_CONFIG=") {
			env = append(env, entry)
		}
	}
	return append(env, "RCLONE_CONFIG="+r.RcloneConfPath)
}

func (r PlainRunner) rcloneBaseArgs() []string {
	return append([]string{"--config", r.RcloneConfPath}, normalizedRcloneExtraArgs(r.RcloneExtraArgs)...)
}

func (r PlainRunner) command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "rclone", args...)
	cmd.Env = r.baseEnv()
	return cmd
}

// InitRepo pre-creates the remote directory for plain backup.
func (r PlainRunner) InitRepo(ctx context.Context) error {
	return r.mkdir(ctx, r.remoteArg(""))
}

func (r PlainRunner) mkdir(ctx context.Context, remote string) error {
	args := append(r.rcloneBaseArgs(), "mkdir", remote)
	cmd := r.command(ctx, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return commandError("create plain backup directory", stderr.String(), err)
	}
	return nil
}

// Each source owns data/<basename>. A second sync to the same destination
// could delete the first source's files, so validate the whole plan up front.
func plainRoots(dirs []string) ([]string, error) {
	if len(dirs) == 0 {
		return nil, fmt.Errorf("plain backup requires at least one directory")
	}
	roots := make([]string, 0, len(dirs))
	seen := make(map[string]bool)
	for _, dir := range dirs {
		name := filepath.Base(dir)
		if !validPlainPath(name) || strings.TrimSpace(name) == "" {
			return nil, fmt.Errorf("invalid plain backup directory: %q", dir)
		}
		key := strings.ToLower(name)
		if seen[key] {
			return nil, fmt.Errorf("duplicate plain backup destination: %q", name)
		}
		seen[key] = true
		roots = append(roots, name)
	}
	return roots, nil
}

func (r PlainRunner) RunBackup(ctx context.Context, dirs []string, excludes []string) (string, error) {
	return r.RunBackupWithProgress(ctx, dirs, excludes, nil)
}

func (r PlainRunner) RunBackupWithProgress(ctx context.Context, dirs []string, excludes []string, progressFn func(BackupProgress)) (string, error) {
	if _, err := plainRoots(dirs); err != nil {
		return "", err
	}
	for _, dir := range dirs {
		info, err := os.Stat(dir)
		if err != nil {
			return "", fmt.Errorf("check plain backup source: %w", err)
		}
		if !info.IsDir() {
			return "", fmt.Errorf("plain backup source is not a directory: %q", dir)
		}
	}
	// sync mutates the only mirror in place. Never advertise the previous
	// snapshot ID over partially updated data, even if the agent is killed.
	if _, err := r.writeBackupMarker(ctx, plainMarker{InProgress: true}); err != nil {
		return "", err
	}
	total := len(dirs)
	for i, dir := range dirs {
		if progressFn != nil {
			progressFn(BackupProgress{
				PercentDone: float64(i) / float64(total),
				TotalFiles:  int64(total),
				FilesDone:   int64(i),
				CurrentFile: dir,
			})
		}
		if err := r.syncDir(ctx, dir, excludes); err != nil {
			return "", err
		}
	}
	snapshotID, err := r.writeBackupMarker(ctx, plainMarker{Timestamp: time.Now().UTC(), Dirs: dirs})
	if err != nil {
		return "", err
	}
	if progressFn != nil {
		progressFn(BackupProgress{
			PercentDone: 1.0,
			TotalFiles:  int64(total),
			FilesDone:   int64(total),
		})
	}
	return snapshotID, nil
}

func (r PlainRunner) syncDir(ctx context.Context, dir string, excludes []string) error {
	args := r.rcloneBaseArgs()
	src, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	// --create-empty-src-dirs preserves children but not an empty root.
	remote := r.remoteArg("data/" + filepath.Base(dir))
	if err := r.mkdir(ctx, remote); err != nil {
		return err
	}
	args = append(args, "sync", src, remote, "--create-empty-src-dirs")
	for _, exclude := range excludes {
		args = append(args, "--exclude", exclude)
	}
	cmd := r.command(ctx, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return commandError("rclone sync "+dir, stderr.String(), err)
	}
	return nil
}

type plainMarker struct {
	Timestamp  time.Time `json:"timestamp"`
	Dirs       []string  `json:"dirs"`
	InProgress bool      `json:"in_progress,omitempty"`
}

func plainSnapshotID(marker []byte) string {
	h := sha256.Sum256(bytes.TrimSpace(marker))
	return hex.EncodeToString(h[:8])
}

func (r PlainRunner) writeBackupMarker(ctx context.Context, meta plainMarker) (string, error) {
	marker, err := json.Marshal(meta)
	if err != nil {
		return "", err
	}

	args := r.rcloneBaseArgs()
	args = append(args, "rcat", r.remoteArg(".vaultfleet-backup-meta"))
	cmd := r.command(ctx, args...)
	cmd.Stdin = bytes.NewReader(marker)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", commandError("write backup marker", stderr.String(), err)
	}

	return plainSnapshotID(marker), nil
}

// RunForget is a no-op for plain backups (no snapshot retention).
func (r PlainRunner) RunForget(_ context.Context, _ RetentionPolicy) error {
	return nil
}

// Unlock is a no-op for plain backups (no restic repository, no locks).
func (r PlainRunner) Unlock(_ context.Context) error {
	return nil
}

// RunMaintenance is unsupported for plain backups (no restic repository).
func (r PlainRunner) RunMaintenance(_ context.Context, _ MaintenanceOp) (string, error) {
	return "", fmt.Errorf("maintenance not supported for plain backups")
}

// ListSnapshots returns a single synthetic snapshot representing the
// current state of the plain backup.
func (r PlainRunner) ListSnapshots(ctx context.Context) ([]SnapshotInfo, error) {
	args := r.rcloneBaseArgs()
	args = append(args, "cat", r.remoteArg(".vaultfleet-backup-meta"))
	cmd := r.command(ctx, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		if exit, ok := err.(*exec.ExitError); ok && (exit.ExitCode() == 3 || exit.ExitCode() == 4) {
			return nil, nil // rclone: directory or file not found
		}
		return nil, commandError("read plain backup marker", stderr.String(), err)
	}

	var meta plainMarker
	if err := json.Unmarshal(stdout.Bytes(), &meta); err != nil {
		return nil, fmt.Errorf("parse plain backup metadata: %w", err)
	}
	if meta.InProgress || meta.Timestamp.IsZero() || len(meta.Dirs) == 0 {
		return nil, fmt.Errorf("incomplete plain backup; run backup again before restoring")
	}
	return []SnapshotInfo{{
		ID:    plainSnapshotID(stdout.Bytes()),
		Time:  meta.Timestamp,
		Paths: meta.Dirs,
	}}, nil
}

// RepositorySize returns the total size of the plain backup via rclone size.
func (r PlainRunner) RepositorySize(ctx context.Context) (int64, error) {
	args := r.rcloneBaseArgs()
	args = append(args, "size", r.remoteArg("data"), "--json")
	cmd := r.command(ctx, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		return 0, commandError("rclone size", stderr.String(), err)
	}

	var sizeInfo struct {
		TotalBytes int64 `json:"bytes"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &sizeInfo); err != nil {
		return 0, fmt.Errorf("parse rclone size JSON: %w", err)
	}
	return sizeInfo.TotalBytes, nil
}

func validPlainPath(p string) bool {
	return p != "." && fs.ValidPath(p) && !strings.ContainsAny(p, "\\\x00") && filepath.IsLocal(p)
}

// Only the current marker's roots belong to the snapshot. Removed sources
// may still exist in data/ and must not reappear in a browse or restore.
func (r PlainRunner) snapshotRoots(ctx context.Context, id string) ([]string, error) {
	snapshots, err := r.ListSnapshots(ctx)
	if err != nil {
		return nil, err
	}
	if len(snapshots) == 0 || (id != snapshots[0].ID && id != "latest") {
		return nil, fmt.Errorf("plain snapshot %q is no longer available", id)
	}
	return plainRoots(snapshots[0].Paths)
}

func plainSnapshotPath(p string, roots []string) (string, error) {
	rel := strings.TrimPrefix(p, "/")
	if validPlainPath(rel) {
		root, _, _ := strings.Cut(rel, "/")
		if slices.Contains(roots, root) {
			return rel, nil
		}
	}
	return "", fmt.Errorf("invalid plain snapshot path: %q", p)
}

func (r PlainRunner) RestoreSnapshot(ctx context.Context, snapshotID, targetPath string, includePaths []string) error {
	if targetPath == "" {
		return fmt.Errorf("empty restore target")
	}
	target, err := filepath.Abs(targetPath)
	if err != nil {
		return err
	}
	roots, err := r.snapshotRoots(ctx, snapshotID)
	if err != nil {
		return err
	}
	selected := roots
	if len(includePaths) != 0 {
		selected = make([]string, 0, len(includePaths))
		for _, p := range includePaths {
			rel, err := plainSnapshotPath(p, roots)
			if err != nil {
				return err
			}
			selected = append(selected, rel)
		}
	}
	for _, rel := range selected {
		src := r.remoteArg("data/" + rel)
		dest := filepath.Join(target, filepath.FromSlash(rel))
		args := r.rcloneBaseArgs()
		// copyto preserves the exact filename; copy also restores empty dirs.
		isDir := true
		if strings.Contains(rel, "/") {
			cmd := r.command(ctx, append(args, "lsjson", src, "--stat")...)
			out, err := cmd.Output()
			if err != nil {
				return fmt.Errorf("stat plain snapshot path %q: %w", rel, err)
			}
			var item struct{ IsDir bool }
			if err := json.Unmarshal(out, &item); err != nil {
				return fmt.Errorf("parse rclone stat: %w", err)
			}
			isDir = item.IsDir
		}
		if isDir {
			args = append(args, "copy", src, dest, "--create-empty-src-dirs")
		} else {
			args = append(args, "copyto", src, dest)
		}
		cmd := r.command(ctx, args...)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			return commandError("rclone restore copy", stderr.String(), err)
		}
		if isDir {
			// copy may not create the destination for an empty source root.
			if err := os.MkdirAll(dest, 0700); err != nil {
				return fmt.Errorf("create plain restore directory: %w", err)
			}
		}
	}
	return nil
}

func (r PlainRunner) LsSnapshot(ctx context.Context, snapshotID string, paths ...string) ([]SnapshotFileEntry, error) {
	roots, err := r.snapshotRoots(ctx, snapshotID)
	if err != nil {
		return nil, err
	}
	subPath := ""
	if len(paths) > 0 && paths[0] != "" && paths[0] != "/" {
		subPath, err = plainSnapshotPath(paths[0], roots)
		if err != nil {
			return nil, err
		}
	}
	args := append(r.rcloneBaseArgs(), "lsjson", r.remoteArg("data/"+subPath), "-R")
	cmd := r.command(ctx, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, commandError("list plain backup files", stderr.String(), err)
	}

	var items []struct {
		Path    string `json:"Path"`
		Size    int64  `json:"Size"`
		ModTime string `json:"ModTime"`
		IsDir   bool   `json:"IsDir"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &items); err != nil {
		return nil, fmt.Errorf("parse rclone lsjson: %w", err)
	}

	entries := make([]SnapshotFileEntry, 0, len(items))
	for _, item := range items {
		if !validPlainPath(item.Path) {
			return nil, fmt.Errorf("invalid rclone listing path: %q", item.Path)
		}
		rel := path.Join(subPath, item.Path)
		root, _, _ := strings.Cut(rel, "/")
		if !slices.Contains(roots, root) {
			continue // orphaned source from an older policy
		}
		entryType := "file"
		if item.IsDir {
			entryType = "dir"
		}
		entries = append(entries, SnapshotFileEntry{
			Path:  rel,
			Type:  entryType,
			Size:  item.Size,
			Mtime: item.ModTime,
		})
	}
	return entries, nil
}
