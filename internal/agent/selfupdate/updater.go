package selfupdate

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
)

type Updater struct {
	config      Config
	mu          sync.Mutex
	httpClient  *http.Client
	execCommand func(name string, args ...string) *exec.Cmd
	restart     func() error
}

type Config struct {
	CurrentVersion string
	BinaryPath     string
	GitHubRepo     string
	GitHubProxy    string
	Arch           string
}

var (
	lookPath     = exec.LookPath
	startCommand = func(name string, args ...string) error {
		return exec.Command(name, args...).Start()
	}
	exitProcess = os.Exit
	execProcess = syscall.Exec
)

func NewUpdater(config Config) *Updater {
	config.GitHubProxy = strings.TrimRight(strings.TrimSpace(config.GitHubProxy), "/")
	if config.Arch == "" {
		config.Arch = runtime.GOARCH
	}
	return &Updater{
		config:      config,
		httpClient:  &http.Client{Timeout: 5 * time.Minute},
		execCommand: exec.Command,
		restart:     defaultRestart(config.BinaryPath),
	}
}

// defaultRestart returns a restart function that detects the init system
// and uses the appropriate restart mechanism.
// Priority: systemctl > rc-service > syscall.Exec (re-exec self)
func defaultRestart(binaryPath string) func() error {
	// Only the two known installer paths imply a managed service. A custom
	// binary must never restart another Agent on the same host.
	service := ""
	switch binaryPath {
	case "/usr/local/bin/auto_backup-agent", "/usr/local/bin/vaultfleet-agent":
		service = filepath.Base(binaryPath)
	}
	return func() error {
		// 1. systemd: use Start() + os.Exit so the process exits cleanly
		// before systemd sends SIGTERM. Using .Run() would block until
		// systemd kills us, causing a spurious "signal: terminated" error.
		if path, err := lookPath("systemctl"); err == nil && service != "" {
			log.Printf("self-update: restarting via systemctl")
			if err := startCommand(path, "restart", service); err != nil {
				return fmt.Errorf("systemctl restart: %w", err)
			}
			log.Printf("self-update: systemctl restart issued, exiting for clean restart")
			exitProcess(0)
			return nil
		}
		// 2. OpenRC: same approach, fire the restart command then exit.
		if path, err := lookPath("rc-service"); err == nil && service != "" {
			log.Printf("self-update: restarting via rc-service")
			if err := startCommand(path, service, "restart"); err != nil {
				return fmt.Errorf("rc-service restart: %w", err)
			}
			log.Printf("self-update: rc-service restart issued, exiting for clean restart")
			exitProcess(0)
			return nil
		}
		// 3. No service manager (e.g. Unraid): re-exec the binary in place.
		// syscall.Exec replaces the current process with the new binary,
		// preserving the original command-line arguments. No zombie processes.
		log.Printf("self-update: re-exec %s", binaryPath)
		argv := os.Args
		if len(argv) == 0 {
			argv = []string{binaryPath}
		}
		return execProcess(binaryPath, argv, os.Environ())
	}
}

func (u *Updater) Update(targetVersion, githubRepo string) error {
	if targetVersion == u.config.CurrentVersion {
		return nil
	}
	if !u.mu.TryLock() {
		log.Printf("self-update already in progress, skipping")
		return nil
	}
	defer u.mu.Unlock()

	repo := githubRepo
	if repo == "" {
		repo = u.config.GitHubRepo
	}
	if repo == "" || (u.config.GitHubRepo != "" && !strings.EqualFold(repo, u.config.GitHubRepo)) {
		return fmt.Errorf("unexpected update repository %q", repo)
	}
	if targetVersion == "" || strings.ContainsAny(targetVersion, "/?#") || targetVersion == ".." || targetVersion == "." {
		return fmt.Errorf("invalid release tag %q", targetVersion)
	}

	downloadURL := u.buildDownloadURL(repo, targetVersion)
	log.Printf("self-update: downloading %s from %s", targetVersion, repo)

	tmpPath, err := u.download(downloadURL)
	if err != nil {
		return fmt.Errorf("download %s: %w", targetVersion, err)
	}
	defer os.Remove(tmpPath)

	if err := u.verify(tmpPath); err != nil {
		return fmt.Errorf("verify %s: %w", targetVersion, err)
	}

	if err := os.Rename(tmpPath, u.config.BinaryPath); err != nil {
		return fmt.Errorf("replace binary: %w", err)
	}
	log.Printf("self-update: replaced binary with %s", targetVersion)

	log.Printf("self-update: restarting service")
	if err := u.restart(); err != nil {
		log.Printf("self-update: restart failed (binary already replaced): %v", err)
		return fmt.Errorf("restart: %w", err)
	}
	return nil
}

func (u *Updater) buildDownloadURL(repo, version string) string {
	assetName := fmt.Sprintf("auto_backup-agent-linux-%s", u.config.Arch)
	rawURL := fmt.Sprintf("https://github.com/%s/releases/download/%s/%s", repo, version, assetName)
	if u.config.GitHubProxy != "" {
		return fmt.Sprintf("%s/%s", u.config.GitHubProxy, rawURL)
	}
	return rawURL
}

func (u *Updater) fetch(url string) (io.ReadCloser, error) {
	resp, err := u.httpClient.Get(url)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return resp.Body, nil
}

func (u *Updater) releaseChecksum(url string) (string, error) {
	asset := path.Base(url)
	body, err := u.fetch(strings.TrimSuffix(url, asset) + "checksums.txt")
	if err != nil {
		return "", fmt.Errorf("fetch checksums.txt: %w", err)
	}
	defer body.Close()
	scanner := bufio.NewScanner(io.LimitReader(body, 64<<10))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) == 2 && fields[1] == asset && len(fields[0]) == sha256.Size*2 {
			return fields[0], nil
		}
	}
	if err := scanner.Err(); err != nil {
		return "", err
	}
	return "", fmt.Errorf("missing checksum for %s", asset)
}

func (u *Updater) download(url string) (string, error) {
	expected, err := u.releaseChecksum(url)
	if err != nil {
		return "", err
	}
	body, err := u.fetch(url)
	if err != nil {
		return "", err
	}
	defer body.Close()

	dir := filepath.Dir(u.config.BinaryPath)
	tmpFile, err := os.CreateTemp(dir, ".auto_backup-update-*")
	if err != nil {
		return "", fmt.Errorf("create temp file: %w", err)
	}
	tmpPath := tmpFile.Name()

	digest := sha256.New()
	if _, err := io.Copy(io.MultiWriter(tmpFile, digest), body); err != nil {
		tmpFile.Close()
		os.Remove(tmpPath)
		return "", fmt.Errorf("write temp file: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		os.Remove(tmpPath)
		return "", err
	}
	if !strings.EqualFold(hex.EncodeToString(digest.Sum(nil)), expected) {
		os.Remove(tmpPath)
		return "", fmt.Errorf("SHA-256 mismatch for %s", path.Base(url))
	}

	if err := os.Chmod(tmpPath, 0755); err != nil {
		os.Remove(tmpPath)
		return "", fmt.Errorf("chmod: %w", err)
	}
	return tmpPath, nil
}

func (u *Updater) verify(binaryPath string) error {
	cmd := u.execCommand(binaryPath, "--help")
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("binary validation failed: %w", err)
	}
	return nil
}
