package storagecheck

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/J2026-dev/auto_backup/pkg/rcloneconfig"
)

type Runner interface {
	Run(ctx context.Context, configPath string, args ...string) error
}

type ExecRunner struct{}

func (ExecRunner) Run(ctx context.Context, configPath string, args ...string) error {
	commandArgs := append([]string{"--config", configPath}, args...)
	cmd := exec.CommandContext(ctx, "rclone", commandArgs...)
	// A large remote can have many directories. Do not buffer ls output or
	// expose file names to the diagnostics API.
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if stderr.Len() == 0 {
			return err
		}
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

type Service struct {
	Runner  Runner
	Now     func() time.Time
	Timeout time.Duration
}

type Request struct {
	RcloneType   string
	RcloneConfig map[string]string
	VerifyWrite  bool
}

type Result struct {
	OK        bool      `json:"ok"`
	LatencyMs int64     `json:"latency_ms"`
	Error     string    `json:"error,omitempty"`
	CheckedAt time.Time `json:"checked_at"`
}

func NewService(runner Runner) *Service {
	if runner == nil {
		runner = ExecRunner{}
	}
	return &Service{
		Runner:  runner,
		Now:     time.Now,
		Timeout: 15 * time.Second,
	}
}

func (s *Service) Test(ctx context.Context, request Request) Result {
	start := s.now()
	result := Result{CheckedAt: start}
	if err := s.check(ctx, request); err != nil {
		result.Error = s.redactError(err, request)
	} else {
		result.OK = true
	}
	result.LatencyMs = s.now().Sub(start).Milliseconds()
	return result
}

func (s *Service) check(ctx context.Context, request Request) error {
	if err := validateTestMode(request); err != nil {
		return err
	}
	contents, err := rcloneconfig.Render(request.RcloneType, request.RcloneConfig, false)
	if err != nil {
		return err
	}
	tempDir, err := os.MkdirTemp("", "auto_backup-rclone-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tempDir)
	configPath := filepath.Join(tempDir, "rclone.conf")
	if err := os.WriteFile(configPath, []byte(contents), 0o600); err != nil {
		return err
	}

	runCtx, cancel := context.WithTimeout(ctx, s.timeout())
	defer cancel()
	runner := s.runner()
	if err := runner.Run(runCtx, configPath, "lsd", rcloneTestTarget(request)); err != nil {
		return err
	}
	if request.VerifyWrite {
		return probeWebDAV(runCtx, runner, configPath)
	}
	return nil
}

func (s *Service) runner() Runner {
	if s.Runner != nil {
		return s.Runner
	}
	return ExecRunner{}
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Service) timeout() time.Duration {
	if s.Timeout > 0 {
		return s.Timeout
	}
	return 15 * time.Second
}

func rcloneTestTarget(request Request) string {
	if request.RcloneType == "s3" {
		bucket := S3BucketPathSegment(request.RcloneConfig["bucket"])
		if bucket != "" {
			return "vaultfleet:" + bucket
		}
	}
	return "vaultfleet:"
}

func S3BucketPathSegment(bucket string) string {
	return strings.Trim(strings.TrimSpace(bucket), "/")
}

func ValidateRequest(request Request) error {
	if err := validateTestMode(request); err != nil {
		return err
	}
	return rcloneconfig.Validate(request.RcloneType, request.RcloneConfig)
}

func validateTestMode(request Request) error {
	if request.VerifyWrite && request.RcloneType != "webdav" {
		return errors.New("verify_write is only supported for WebDAV")
	}
	return nil
}

func (s *Service) redactError(err error, request Request) string {
	message := err.Error()
	values := secretValuesByLength(request.RcloneConfig)
	for _, value := range values {
		message = strings.ReplaceAll(message, value, "[redacted]")
	}
	return message
}

func secretValuesByLength(config map[string]string) []string {
	values := make([]string, 0, len(config))
	seen := make(map[string]bool, len(config))
	for key, value := range config {
		if value == "" || !IsSecretConfigKey(key) {
			continue
		}
		if seen[value] {
			continue
		}
		seen[value] = true
		values = append(values, value)
	}
	sort.Slice(values, func(i, j int) bool {
		return len(values[i]) > len(values[j])
	})
	return values
}

func IsSecretConfigKey(key string) bool {
	normalized := strings.ToLower(key)
	return normalized == "pass" || normalized == "headers" ||
		strings.Contains(normalized, "secret") ||
		strings.Contains(normalized, "token") ||
		strings.Contains(normalized, "password") ||
		strings.Contains(normalized, "access_key") ||
		strings.Contains(normalized, "api_key") ||
		strings.Contains(normalized, "private_key") ||
		strings.Contains(normalized, "key_pem") ||
		strings.HasSuffix(normalized, "_key")
}
