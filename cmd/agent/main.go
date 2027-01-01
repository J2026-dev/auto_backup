package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"gopkg.in/yaml.v3"

	agenthandler "github.com/J2026-dev/auto_backup/internal/agent"
	"github.com/J2026-dev/auto_backup/internal/agent/connect"
	enrollpkg "github.com/J2026-dev/auto_backup/internal/agent/enroll"
	"github.com/J2026-dev/auto_backup/internal/agent/policy"
	"github.com/J2026-dev/auto_backup/internal/agent/selfupdate"
	"github.com/J2026-dev/auto_backup/pkg/protocol"
)

// Existing installations keep their identity and policy next to agent.yaml.
// Never switch to an older file if the current one is present but unreadable.
func configPathForInstall(current, legacy string) string {
	if _, err := os.Lstat(current); os.IsNotExist(err) {
		if _, oldErr := os.Lstat(legacy); oldErr == nil {
			return legacy
		}
	}
	return current
}

var version = "dev"

type AgentConfig struct {
	ConfigDir   string `yaml:"-"`
	Server      string `yaml:"server"`
	AgentID     string `yaml:"agent_id"`
	AgentToken  string `yaml:"agent_token"`
	AutoUpdate  *bool  `yaml:"auto_update,omitempty"`
	GitHubProxy string `yaml:"github_proxy,omitempty"`
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := runAgent(ctx, os.Args[1:], defaultAgentRuntime()); err != nil {
		log.Fatal(err)
	}
}

type agentRuntime struct {
	loadConfig func(path string) (*AgentConfig, error)
	enroll     func(server, token, configPath string) (*AgentConfig, error)
	runClient  func(ctx context.Context, cfg *AgentConfig) error
}

func defaultAgentRuntime() agentRuntime {
	return agentRuntime{
		loadConfig: loadConfig,
		enroll:     enroll,
		runClient:  runClient,
	}
}

func runAgent(ctx context.Context, args []string, runtime agentRuntime) error {
	flags := flag.NewFlagSet("auto_backup-agent", flag.ContinueOnError)
	configPath := flags.String("config", configPathForInstall(policy.DefaultDir+"/agent.yaml", "/etc/vaultfleet/agent.yaml"), "path to agent config file")
	server := flags.String("server", "", "master server URL for enrollment")
	token := flags.String("token", "", "enrollment token for first-time registration")
	enrollOnly := flags.Bool("enroll-only", false, "enroll agent and exit")
	if err := flags.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return nil
		}
		return err
	}

	if *enrollOnly {
		if *server == "" || *token == "" {
			return fmt.Errorf("--server and --token are required with --enroll-only")
		}
		_, err := runtime.enroll(*server, *token, *configPath)
		return err
	}

	cfg, err := runtime.loadConfig(*configPath)
	if err != nil {
		if *server == "" || *token == "" {
			return fmt.Errorf("load config: %w", err)
		}
		cfg, err = runtime.enroll(*server, *token, *configPath)
		if err != nil {
			return fmt.Errorf("enrollment failed: %w", err)
		}
	}

	// A custom --config also isolates policy, cached snapshots and credentials.
	dir, err := filepath.Abs(filepath.Dir(*configPath))
	if err != nil {
		return fmt.Errorf("resolve config directory: %w", err)
	}
	cfg.ConfigDir = dir
	return runtime.runClient(ctx, cfg)
}

func newAgentUpdater(cfg *AgentConfig) agenthandler.AgentUpdater {
	if cfg.AutoUpdate != nil && !*cfg.AutoUpdate {
		return nil
	}
	execPath, err := os.Executable()
	if err != nil {
		log.Printf("self-update disabled: %v", err)
		return nil
	}
	return selfupdate.NewUpdater(selfupdate.Config{
		CurrentVersion: version,
		BinaryPath:     execPath,
		GitHubRepo:     "J2026-dev/auto_backup",
		GitHubProxy:    cfg.GitHubProxy,
		Arch:           runtime.GOARCH,
	})
}

func runClient(ctx context.Context, cfg *AgentConfig) error {
	store := policy.NewStore(cfg.ConfigDir)
	// A saved cron job can fire while NewHandler restores schedules. Its sender
	// must already exist; inbound messages only start with client.Run below.
	var handler *agenthandler.Handler
	client := connect.NewClient(cfg.Server, cfg.AgentToken, func(msg protocol.Message) { handler.Handle(msg) })
	handler = agenthandler.NewHandler(agenthandler.HandlerConfig{
		PolicyStore: store, ConfigDir: cfg.ConfigDir,
		AgentID: cfg.AgentID, SendFunc: client.Send,
		AgentVersion: version,
		Updater:      newAgentUpdater(cfg),
	})
	collector := func() connect.SystemInfo {
		info := connect.DefaultSystemInfoCollector()
		info.AgentVersion = version
		info.Capabilities = []string{
			protocol.CapabilitySnapshotBrowse,
			protocol.CapabilityRestoreIncludePaths,
			protocol.CapabilityPolicyPlaintextRclonePass,
		}
		return info
	}

	sendHeartbeat := func() {
		collectorInfo := collector()
		payload := protocol.HeartbeatPayload{
			AgentVersion: collectorInfo.AgentVersion,
			Capabilities: collectorInfo.Capabilities,
		}
		msg, err := protocol.NewMessage(protocol.TypeHeartbeat, payload)
		if err == nil {
			_ = client.Send(*msg)
		}
	}
	client.SetOnConnect(func() {
		sendHeartbeat()
		handler.FlushPendingResults()
	})
	heartbeatDone := make(chan struct{})
	go func() { defer close(heartbeatDone); connect.RunHeartbeat(ctx, client, collector, 0) }()
	// Freeze admission on signal, not after the websocket dispatcher has
	// finished. Disconnected terminal results are persisted by the handler.
	drained := make(chan error, 1)
	context.AfterFunc(ctx, func() {
		// Allow an in-flight protected restic operation its two-hour hard limit.
		drainCtx, cancel := context.WithTimeout(context.Background(), 2*time.Hour+time.Minute)
		defer cancel()
		drained <- handler.Shutdown(drainCtx)
	})
	client.Run(ctx)
	<-heartbeatDone
	return <-drained
}

func loadConfig(path string) (*AgentConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}

	var cfg AgentConfig
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func enroll(server, token, configPath string) (*AgentConfig, error) {
	cfg, err := enrollpkg.Enroll(server, token, configPath, version)
	if err != nil {
		return nil, err
	}
	return &AgentConfig{
		Server:     cfg.Server,
		AgentID:    cfg.AgentID,
		AgentToken: cfg.AgentToken,
	}, nil
}
