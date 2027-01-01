package test

import (
	"context"
	"crypto/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/net/webdav"

	"github.com/J2026-dev/auto_backup/internal/agent/executor"
	"github.com/J2026-dev/auto_backup/internal/master/storagecheck"
)

// The production probe disallows loopback targets. Point only the test's
// subprocess at its loopback fixture; the real probe commands still run.
type fixtureWebDAVRunner struct {
	fixtureURL string
	configPath string
}

const probeFixtureURL = "https://webdav.example.test/dav"

func (r fixtureWebDAVRunner) Run(ctx context.Context, configPath string, args ...string) error {
	config, err := os.ReadFile(configPath)
	if err != nil {
		return err
	}
	if err := os.WriteFile(r.configPath, []byte(strings.ReplaceAll(string(config), probeFixtureURL, r.fixtureURL)), 0o600); err != nil {
		return err
	}
	return (storagecheck.ExecRunner{}).Run(ctx, r.configPath, args...)
}

// This test deliberately uses real executables, local temporary data and an
// authenticated loopback endpoint. No user credentials or cloud account needed.
func TestWebDAVBackupAndRestore(t *testing.T) {
	if os.Getenv("AUTO_BACKUP_WEBDAV_E2E") != "1" {
		t.Skip("set AUTO_BACKUP_WEBDAV_E2E=1 and put rclone and restic on PATH")
	}
	for _, program := range []string{"rclone", "restic"} {
		_, err := exec.LookPath(program)
		require.NoError(t, err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	root, secret := t.TempDir(), rand.Text()
	dav := &webdav.Handler{Prefix: "/dav/", FileSystem: webdav.Dir(root), LockSystem: webdav.NewMemLS()}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "backup@example.test" || pass != secret {
			w.Header().Set("WWW-Authenticate", `Basic realm="backup"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		dav.ServeHTTP(w, r)
	}))
	defer server.Close()
	params := map[string]string{"url": server.URL + "/dav", "user": "backup@example.test", "pass": secret}
	rejected := storagecheck.NewService(nil).Test(ctx, storagecheck.Request{RcloneType: "webdav", RcloneConfig: params})
	require.False(t, rejected.OK, "production probe must disallow loopback")
	probeParams := map[string]string{"url": probeFixtureURL, "user": params["user"], "pass": secret}
	probeRunner := fixtureWebDAVRunner{fixtureURL: params["url"], configPath: filepath.Join(t.TempDir(), "rclone.conf")}
	check := storagecheck.NewService(probeRunner).Test(ctx, storagecheck.Request{RcloneType: "webdav", RcloneConfig: probeParams, VerifyWrite: true})
	require.True(t, check.OK, check.Error)
	files, err := os.ReadDir(root)
	require.NoError(t, err)
	require.Empty(t, files, "the write test must leave no files on the remote")

	configDir := filepath.Join(t.TempDir(), "agent settings")
	require.NoError(t, os.Mkdir(configDir, 0o700))
	conf, password := filepath.Join(configDir, "rclone.conf"), filepath.Join(configDir, ".restic-password")
	require.NoError(t, executor.WriteRcloneConf(conf, executor.RcloneConfig{Type: "webdav", Params: params}))
	require.NoError(t, os.WriteFile(password, []byte(rand.Text()), 0o600))
	source := t.TempDir()
	const name = "财务 report.txt"
	target := filepath.Join(source, name)
	cfg := executor.ExecutorConfig{ConfigDir: configDir, RepoPath: "backups/node1", BackupDirs: []string{source},
		Retention: executor.RetentionPolicy{KeepLast: 2}, RcloneArgs: map[string]string{"transfers": "2", "retries": "1", "timeout": "1m"}}
	runner := executor.ResticRunner{RcloneConfPath: conf, PasswordFile: password, RepoPath: cfg.RepoPath, RcloneExtraArgs: cfg.RcloneArgs}
	var snapshots []string
	versions := []string{"first version\n", "second version, with an edit\n"}
	for _, text := range versions {
		require.NoError(t, os.WriteFile(target, []byte(text), 0o640))
		result := executor.NewExecutor(cfg).RunBackupJobWithProgress(ctx, nil)
		require.Equal(t, "success", result.Status, result.ErrorLog)
		require.NotEmpty(t, result.SnapshotID)
		snapshots = append(snapshots, result.SnapshotID)
	}
	require.NotEqual(t, snapshots[0], snapshots[1])
	require.NoError(t, os.Remove(target))
	for i, id := range snapshots {
		dest := t.TempDir()
		require.NoError(t, runner.RestoreSnapshot(ctx, id, dest, nil))
		data, err := os.ReadFile(filepath.Join(dest, target))
		require.NoError(t, err)
		require.Equal(t, versions[i], string(data))
	}
}
