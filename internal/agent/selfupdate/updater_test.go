package selfupdate

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func releaseClient(t *testing.T, binary, expected []byte) *http.Client {
	t.Helper()
	return &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		const base = "https://github.com/J2026-dev/auto_backup/releases/download/v2.0.0/"
		var data string
		switch r.URL.String() {
		case base + "checksums.txt":
			data = fmt.Sprintf("%x  auto_backup-agent-linux-arm64\n%x  auto_backup-agent-linux-amd64\n", sha256.Sum256(nil), sha256.Sum256(expected))
		case base + "auto_backup-agent-linux-amd64":
			data = string(binary)
		default:
			return nil, fmt.Errorf("unexpected URL: %s", r.URL)
		}
		status := http.StatusOK
		if binary == nil {
			status = http.StatusNotFound
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(data))}, nil
	})}
}

func TestUpdateSkipsWhenVersionMatches(t *testing.T) {
	u := NewUpdater(Config{CurrentVersion: "v1.0.0"})
	err := u.Update("v1.0.0", "J2026-dev/auto_backup")
	require.NoError(t, err)
}

func TestUpdateDownloadsAndReplaces(t *testing.T) {
	binaryContent := []byte("#!/bin/sh\nexit 0\n")

	binaryPath := filepath.Join(t.TempDir(), "vaultfleet-agent")
	require.NoError(t, os.WriteFile(binaryPath, []byte("old-binary"), 0755))

	var restarted bool
	u := NewUpdater(Config{
		CurrentVersion: "v1.0.0",
		BinaryPath:     binaryPath,
		GitHubRepo:     "J2026-dev/auto_backup",
		Arch:           "amd64",
	})
	u.httpClient = releaseClient(t, binaryContent, binaryContent)
	u.execCommand = func(name string, args ...string) *exec.Cmd {
		return exec.Command("true")
	}
	u.restart = func() error {
		restarted = true
		return nil
	}

	err := u.Update("v2.0.0", "")
	require.NoError(t, err)

	data, err := os.ReadFile(binaryPath)
	require.NoError(t, err)
	assert.Equal(t, binaryContent, data)
	assert.True(t, restarted)
}

func TestUpdateRejectsWrongSourceOrDigestBeforeExecution(t *testing.T) {
	binaryPath := filepath.Join(t.TempDir(), "agent")
	require.NoError(t, os.WriteFile(binaryPath, []byte("old"), 0755))
	u := NewUpdater(Config{BinaryPath: binaryPath, GitHubRepo: "J2026-dev/auto_backup", Arch: "amd64"})
	u.httpClient = releaseClient(t, []byte("corrupt"), []byte("expected"))
	u.execCommand = func(string, ...string) *exec.Cmd {
		t.Fatal("unverified binary must not execute")
		return nil
	}
	require.ErrorContains(t, u.Update("v2.0.0", "other/repo"), "unexpected update repository")
	require.ErrorContains(t, u.Update("v2.0.0", ""), "SHA-256 mismatch")
	data, err := os.ReadFile(binaryPath)
	require.NoError(t, err)
	assert.Equal(t, "old", string(data))
}

func TestUpdateReturnsErrorOnDownloadFailure(t *testing.T) {
	u := NewUpdater(Config{
		CurrentVersion: "v1.0.0",
		BinaryPath:     filepath.Join(t.TempDir(), "agent"),
		GitHubRepo:     "J2026-dev/auto_backup",
		Arch:           "amd64",
	})
	u.httpClient = releaseClient(t, nil, nil)

	err := u.Update("v2.0.0", "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "HTTP 404")
}

func TestUpdateReturnsErrorOnVerifyFailure(t *testing.T) {
	binaryPath := filepath.Join(t.TempDir(), "agent")
	require.NoError(t, os.WriteFile(binaryPath, []byte("old"), 0755))

	u := NewUpdater(Config{
		CurrentVersion: "v1.0.0",
		BinaryPath:     binaryPath,
		GitHubRepo:     "J2026-dev/auto_backup",
		Arch:           "amd64",
	})
	u.httpClient = releaseClient(t, []byte("not-a-binary"), []byte("not-a-binary"))
	u.execCommand = func(name string, args ...string) *exec.Cmd {
		return exec.Command("false")
	}

	err := u.Update("v2.0.0", "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "verify")

	data, err := os.ReadFile(binaryPath)
	require.NoError(t, err)
	assert.Equal(t, []byte("old"), data)
}

func TestUpdateSkipsWhenAlreadyInProgress(t *testing.T) {
	u := NewUpdater(Config{CurrentVersion: "v1.0.0"})
	u.mu.Lock()

	err := u.Update("v2.0.0", "J2026-dev/auto_backup")
	require.NoError(t, err)

	u.mu.Unlock()
}

func TestBuildDownloadURL(t *testing.T) {
	u := NewUpdater(Config{Arch: "arm64"})
	url := u.buildDownloadURL("J2026-dev/auto_backup", "v1.0.0")
	assert.Equal(t, "https://github.com/J2026-dev/auto_backup/releases/download/v1.0.0/auto_backup-agent-linux-arm64", url)
}

func TestBuildDownloadURLWithProxy(t *testing.T) {
	u := NewUpdater(Config{Arch: "amd64", GitHubProxy: "https://proxy.example.com/"})
	url := u.buildDownloadURL("J2026-dev/auto_backup", "v1.0.0")
	assert.Equal(t, "https://proxy.example.com/https://github.com/J2026-dev/auto_backup/releases/download/v1.0.0/auto_backup-agent-linux-amd64", url)
}

func TestConcurrentUpdateCallsAreSafe(t *testing.T) {
	binaryPath := filepath.Join(t.TempDir(), "agent")
	require.NoError(t, os.WriteFile(binaryPath, []byte("old"), 0755))

	u := NewUpdater(Config{
		CurrentVersion: "v1.0.0",
		BinaryPath:     binaryPath,
		GitHubRepo:     "J2026-dev/auto_backup",
		Arch:           "amd64",
	})
	u.httpClient = releaseClient(t, []byte("binary"), []byte("binary"))
	u.execCommand = func(name string, args ...string) *exec.Cmd { return exec.Command("true") }
	u.restart = func() error { return nil }

	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = u.Update("v2.0.0", "")
		}()
	}
	wg.Wait()
}

type restartCommandCall struct {
	name string
	args []string
}

func withRestartDeps(
	t *testing.T,
	lookup func(string) (string, error),
	start func(string, ...string) error,
	exit func(int),
	execFn func(string, []string, []string) error,
) {
	t.Helper()

	oldLookPath := lookPath
	oldStartCommand := startCommand
	oldExitProcess := exitProcess
	oldExecProcess := execProcess

	lookPath = lookup
	startCommand = start
	exitProcess = exit
	execProcess = execFn

	t.Cleanup(func() {
		lookPath = oldLookPath
		startCommand = oldStartCommand
		exitProcess = oldExitProcess
		execProcess = oldExecProcess
	})
}

func TestDefaultRestartUsesSystemctlWhenAvailable(t *testing.T) {
	var started restartCommandCall
	exitCode := -1

	withRestartDeps(
		t,
		func(name string) (string, error) {
			if name == "systemctl" {
				return "/sbin/systemctl", nil
			}
			return "", exec.ErrNotFound
		},
		func(name string, args ...string) error {
			started = restartCommandCall{name: name, args: append([]string(nil), args...)}
			return nil
		},
		func(code int) {
			exitCode = code
		},
		func(string, []string, []string) error {
			t.Fatal("unexpected re-exec")
			return nil
		},
	)

	err := defaultRestart("/usr/local/bin/auto_backup-agent")()
	require.NoError(t, err)
	assert.Equal(t, restartCommandCall{
		name: "/sbin/systemctl",
		args: []string{"restart", "auto_backup-agent"},
	}, started)
	assert.Equal(t, 0, exitCode)
}

func TestDefaultRestartUsesOpenRCWhenSystemctlUnavailable(t *testing.T) {
	var started restartCommandCall
	exitCode := -1

	withRestartDeps(
		t,
		func(name string) (string, error) {
			if name == "rc-service" {
				return "/sbin/rc-service", nil
			}
			return "", exec.ErrNotFound
		},
		func(name string, args ...string) error {
			started = restartCommandCall{name: name, args: append([]string(nil), args...)}
			return nil
		},
		func(code int) {
			exitCode = code
		},
		func(string, []string, []string) error {
			t.Fatal("unexpected re-exec")
			return nil
		},
	)

	err := defaultRestart("/usr/local/bin/auto_backup-agent")()
	require.NoError(t, err)
	assert.Equal(t, restartCommandCall{
		name: "/sbin/rc-service",
		args: []string{"auto_backup-agent", "restart"},
	}, started)
	assert.Equal(t, 0, exitCode)
}

func TestDefaultRestartReexecsBinaryWhenNoServiceManager(t *testing.T) {
	originalArgs := os.Args
	os.Args = []string{"vaultfleet-agent", "--config", "/boot/config/plugins/vaultfleet/agent.yaml"}
	t.Cleanup(func() {
		os.Args = originalArgs
	})

	wantErr := errors.New("exec failed")
	var gotPath string
	var gotArgv []string
	var gotEnv []string

	withRestartDeps(
		t,
		func(string) (string, error) {
			return "", exec.ErrNotFound
		},
		func(string, ...string) error {
			t.Fatal("unexpected service restart")
			return nil
		},
		func(int) {
			t.Fatal("unexpected exit")
		},
		func(path string, argv []string, env []string) error {
			gotPath = path
			gotArgv = append([]string(nil), argv...)
			gotEnv = append([]string(nil), env...)
			return wantErr
		},
	)

	err := defaultRestart("/usr/local/bin/auto_backup-agent")()
	require.ErrorIs(t, err, wantErr)
	assert.Equal(t, "/usr/local/bin/auto_backup-agent", gotPath)
	assert.Equal(t, os.Args, gotArgv)
	assert.Equal(t, os.Environ(), gotEnv)
}

func TestDefaultRestartRespectsExistingAndCustomInstallations(t *testing.T) {
	var calls []string
	withRestartDeps(t, func(name string) (string, error) { return name, nil },
		func(name string, args ...string) error {
			calls = append(calls, append([]string{name}, args...)...)
			return nil
		},
		func(int) {}, func(path string, _ []string, _ []string) error { calls = append(calls, path); return nil })
	require.NoError(t, defaultRestart("/usr/local/bin/vaultfleet-agent")())
	require.Equal(t, []string{"systemctl", "restart", "vaultfleet-agent"}, calls)
	calls = nil
	require.NoError(t, defaultRestart("/opt/secondary/auto_backup-agent")())
	require.Equal(t, []string{"/opt/secondary/auto_backup-agent"}, calls)
}
