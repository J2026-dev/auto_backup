package agent

import (
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/J2026-dev/auto_backup/pkg/redact"
)

type logSource int

const (
	logSourceJournalctl logSource = iota
	logSourceFile
	logSourceNone
)

func detectLogSource(ctx context.Context, fallbackLogFile string) logSource {
	if _, err := exec.LookPath("journalctl"); err == nil {
		cmd := exec.CommandContext(ctx, "systemctl", "is-active", agentServiceName)
		cmd.WaitDelay = time.Second
		out, err := cmd.Output()
		if err == nil && strings.TrimSpace(string(out)) == "active" {
			return logSourceJournalctl
		}
	}
	if _, err := os.Stat(fallbackLogFile); err == nil {
		return logSourceFile
	}
	return logSourceNone
}

var agentServiceName = func() string {
	exe, _ := os.Executable()
	if filepath.Base(exe) == "vaultfleet-agent" {
		return "vaultfleet-agent"
	}
	return "auto_backup-agent"
}()

var defaultLogFile = "/var/log/" + agentServiceName + ".log"

const redactionTailContextBytes = 64 * 1024

func collectLogs(ctx context.Context, logFile string, maxBytes int) (string, error) {
	source := detectLogSource(ctx, logFile)
	switch source {
	case logSourceJournalctl:
		return collectLogsFromJournalctl(ctx, maxBytes)
	case logSourceFile:
		return collectLogsFromFile(logFile, maxBytes)
	default:
		return "", fmt.Errorf("no agent log source found")
	}
}

func collectLogsFromJournalctl(ctx context.Context, maxBytes int) (string, error) {
	lines := journalctlLineLimit(maxBytes)
	cmd := exec.CommandContext(ctx, "journalctl", "-u", agentServiceName, "--since", "24 hours ago", "--no-pager", "--lines", strconv.Itoa(lines))
	cmd.WaitDelay = time.Second
	// --lines alone does not bound very long journal entries.
	tail := &logTail{limit: tailReadBytes(maxBytes)}
	cmd.Stdout = tail
	err := cmd.Run()
	if err != nil {
		log.Printf("collect journalctl logs failed: %v", err)
		return "", fmt.Errorf("collect journalctl logs: %w", err)
	}
	return redactAndLimit(string(tail.data), maxBytes), nil
}

type logTail struct {
	data  []byte
	limit int
}

func (w *logTail) Write(p []byte) (int, error) {
	n := len(p)
	if n >= w.limit {
		w.data = append(w.data[:0], p[n-w.limit:]...)
		return n, nil
	}
	w.data = append(w.data, p...)
	if len(w.data) > w.limit {
		w.data = w.data[len(w.data)-w.limit:]
	}
	return n, nil
}

func collectLogsFromFile(path string, maxBytes int) (string, error) {
	data, err := readTail(path, tailReadBytes(maxBytes))
	if err != nil {
		return "", fmt.Errorf("read log file %s: %w", path, err)
	}
	return redactAndLimit(string(data), maxBytes), nil
}

func tailReadBytes(maxBytes int) int {
	if maxBytes <= 0 {
		return redactionTailContextBytes
	}
	return maxBytes + redactionTailContextBytes
}

func readTail(path string, maxBytes int) ([]byte, error) {
	if maxBytes <= 0 {
		return os.ReadFile(path)
	}

	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("not a regular log file")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	info, err = file.Stat()
	if err != nil {
		return nil, err
	}

	size := info.Size()
	offset := size - int64(maxBytes)
	if offset < 0 {
		offset = 0
	}
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		return nil, err
	}
	return io.ReadAll(io.LimitReader(file, int64(maxBytes)))
}

func journalctlLineLimit(maxBytes int) int {
	if maxBytes <= 0 {
		return 2000
	}
	lines := maxBytes / 256
	if maxBytes%256 != 0 {
		lines++
	}
	if lines < 50 {
		return 50
	}
	if lines > 2000 {
		return 2000
	}
	return lines
}

func redactAndLimit(text string, maxBytes int) string {
	text = redact.Text(text)
	if maxBytes > 0 && len(text) > maxBytes {
		text = text[len(text)-maxBytes:]
	}
	return text
}
