package selfupdate

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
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

	repo := u.config.GitHubRepo
	if !repositoryName.MatchString(repo) || (githubRepo != "" && !strings.EqualFold(repo, githubRepo)) {
		return fmt.Errorf("unexpected update repository %q", githubRepo)
	}
	if !releaseComponent.MatchString(targetVersion) {
		return fmt.Errorf("invalid release tag %q", targetVersion)
	}
	if !releaseComponent.MatchString(u.config.Arch) {
		return fmt.Errorf("invalid release architecture")
	}
	if proxy := u.config.GitHubProxy; proxy != "" && !validGitHubProxy(proxy) {
		return fmt.Errorf("invalid GitHub proxy: expected HTTPS base URL (HTTP only for loopback development)")
	}

	// Never let a configured prefix supply both the executable and its digest.
	checksumsURL := releaseBaseURL(repo, targetVersion) + "checksums.txt"
	downloadURL := u.buildDownloadURL(repo, targetVersion)
	log.Printf("self-update: downloading %s from %s", targetVersion, repo)

	tmpPath, err := u.download(downloadURL, checksumsURL)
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

var (
	repositoryName   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9_][A-Za-z0-9_.-]*$`)
	releaseComponent = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]*$`)
	proxyHostname    = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?)*$`)
	proxyPath        = regexp.MustCompile(`^(/[a-zA-Z0-9._~-]+)*$`)
)

func validGitHubProxy(raw string) bool {
	if strings.ContainsAny(raw, "?#%\\") {
		return false
	}
	base, err := url.Parse(raw)
	if err != nil || base.User != nil || base.Hostname() == "" || strings.HasSuffix(base.Host, ":") {
		return false
	}
	if port := base.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 || len(port) > 5 {
			return false
		}
	}
	host := base.Hostname()
	if strings.HasPrefix(base.Host, "[") {
		ip, err := netip.ParseAddr(host)
		if err != nil || !ip.Is6() {
			return false
		}
	} else if !proxyHostname.MatchString(host) {
		return false
	}
	prefix := strings.TrimRight(base.Path, "/")
	if !proxyPath.MatchString(prefix) || (prefix != "" && path.Clean(prefix) != prefix) {
		return false
	}
	return base.Scheme == "https" || (base.Scheme == "http" && loopbackHost(host))
}

func loopbackHost(host string) bool {
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

func releaseBaseURL(repo, version string) string {
	return fmt.Sprintf("https://github.com/%s/releases/download/%s/", repo, version)
}

func (u *Updater) buildDownloadURL(repo, version string) string {
	rawURL := releaseBaseURL(repo, version) + "auto_backup-agent-linux-" + u.config.Arch
	if u.config.GitHubProxy != "" {
		return strings.TrimRight(u.config.GitHubProxy, "/") + "/" + rawURL
	}
	return rawURL
}

func (u *Updater) fetch(raw string) (io.ReadCloser, error) {
	req, err := http.NewRequest(http.MethodGet, raw, nil)
	if err != nil {
		return nil, err
	}
	if req.URL.User != nil || req.URL.Hostname() == "" || (req.URL.Scheme != "https" && !(req.URL.Scheme == "http" && loopbackHost(req.URL.Hostname()))) {
		return nil, fmt.Errorf("invalid download URL")
	}
	client := *u.httpClient
	client.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		// The HTTP exception applies only to an explicitly configured local
		// endpoint, never to a redirect (including redirects to loopback).
		if next.URL.Scheme != "https" || next.URL.User != nil || next.URL.Hostname() == "" || len(via) > 5 {
			return fmt.Errorf("refused download redirect")
		}
		if u.httpClient.CheckRedirect != nil {
			return u.httpClient.CheckRedirect(next, via)
		}
		return nil
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return resp.Body, nil
}

func (u *Updater) releaseChecksum(checksumsURL, asset string) (string, error) {
	body, err := u.fetch(checksumsURL)
	if err != nil {
		return "", fmt.Errorf("fetch checksums.txt: %w", err)
	}
	defer body.Close()
	limited := &io.LimitedReader{R: body, N: (64 << 10) + 1}
	scanner := bufio.NewScanner(limited)
	var expected string
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) == 2 && fields[1] == asset {
			digest, err := hex.DecodeString(fields[0])
			if err != nil || len(digest) != sha256.Size || expected != "" {
				return "", fmt.Errorf("invalid or duplicate checksum for %s", asset)
			}
			expected = fields[0]
		}
	}
	if err := scanner.Err(); err != nil {
		return "", err
	}
	if limited.N == 0 {
		return "", fmt.Errorf("checksums.txt too large")
	}
	if expected == "" {
		return "", fmt.Errorf("missing checksum for %s", asset)
	}
	return expected, nil
}

func (u *Updater) download(url, checksumsURL string) (string, error) {
	expected, err := u.releaseChecksum(checksumsURL, path.Base(url))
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
