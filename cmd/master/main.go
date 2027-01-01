package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"syscall"
	"time"

	"github.com/J2026-dev/auto_backup/internal/master/api"
	"github.com/J2026-dev/auto_backup/internal/master/backup"
	"github.com/J2026-dev/auto_backup/internal/master/commands"
	"github.com/J2026-dev/auto_backup/internal/master/db"
	"github.com/J2026-dev/auto_backup/internal/master/events"
	"github.com/J2026-dev/auto_backup/internal/master/logbuf"
	"github.com/J2026-dev/auto_backup/internal/master/notify"
	"github.com/J2026-dev/auto_backup/internal/master/ws"
)

var version = "dev"

// Only release tags have matching Agent assets. Local builds still display their version.
var releaseTag = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z][0-9A-Za-z.-]*)?$`)

type masterRuntime struct {
	hub            *ws.Hub
	bus            *events.Bus
	commandService *commands.Service
	scannerDone    <-chan struct{}
	wsHandler      *ws.Handler
	policyPusher   *api.PolicyChangedPusher
	router         http.Handler
	logBuf         *logbuf.RingBuffer
}

type runtimeOptions struct {
	commandTimeoutScanInterval time.Duration
}

func main() {
	dataDir := flag.String("data-dir", "/data", "path to master data directory")
	addr := flag.String("addr", "127.0.0.1:8080", "HTTP listen address")
	flag.Parse()

	logRing := logbuf.New(2 * 1024 * 1024)
	log.SetOutput(logRing.MultiWriter(log.Writer()))
	log.Printf("starting auto_backup master data-dir=%s addr=%s", *dataDir, *addr)

	restored, err := backup.CheckAndRestore(*dataDir)
	if err != nil {
		log.Fatalf("backup restore check failed: %v", err)
	}
	if restored {
		log.Printf("restored data directory from backup.zip")
	}

	database, err := db.New(*dataDir)
	if err != nil {
		log.Fatalf("database initialization failed: %v", err)
	}

	if err := database.ResetAgentConnections(); err != nil {
		log.Fatalf("reset previous agent connections: %v", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	runtime := buildRuntime(ctx, database, logRing)
	go ws.NewMonitor(runtime.hub, runtime.bus).Run(ctx)

	server := &http.Server{
		Addr:              *addr,
		Handler:           runtime.router,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       90 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}

	serverErr := make(chan error, 1)
	go func() {
		log.Printf("auto_backup master listening on %s", *addr)
		serverErr <- server.ListenAndServe()
	}()

	select {
	case <-ctx.Done():
		log.Printf("shutdown signal received")
	case err := <-serverErr:
		if !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("server failed: %v", err)
		}
		return
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := server.Shutdown(shutdownCtx); err != nil {
		log.Fatalf("server shutdown failed: %v", err)
	}

	if err := <-serverErr; err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("server failed during shutdown: %v", err)
	}
	log.Printf("auto_backup master stopped")
}

func buildRuntime(ctx context.Context, database *db.Database, logRing *logbuf.RingBuffer) masterRuntime {
	return buildRuntimeWithOptions(ctx, database, runtimeOptions{
		commandTimeoutScanInterval: time.Minute,
	}, logRing)
}

func buildRuntimeWithOptions(ctx context.Context, database *db.Database, options runtimeOptions, logRing *logbuf.RingBuffer) masterRuntime {
	if options.commandTimeoutScanInterval <= 0 {
		options.commandTimeoutScanInterval = time.Minute
	}

	hub := ws.NewHub()
	bus := events.NewBus()
	commandService := commands.NewService(database, hub)
	progressCache := ws.NewBackupProgressCache(commandService.IsActiveBackup)
	api.SubscribeAgentStateEvents(database, bus)
	notify.NewDispatcher(database, bus).Start()
	policyLookup := api.CurrentPolicyLookup(database)

	wsHandler := ws.NewHandler(
		hub,
		bus,
		api.AuthenticateAgentByToken(database),
		nil,
		api.NewTaskResultProcessor(database, commandService),
	)
	wsHandler.ProgressCache = progressCache
	wsHandler.PolicyAckProcessor = api.NewPolicyAckProcessor(database, commandService)
	wsHandler.SnapshotListResponseProcessor = api.NewSnapshotListResponseProcessor(database, commandService)
	policyPusher := api.NewPolicyChangedPusher(database, hub, policyLookup)
	policyPusher.Commands = commandService
	wsHandler.PendingCommandDispatcher = func(agentID string) error {
		policyPusher.EnsureDurableCommand(context.Background(), agentID)
		return commandService.DispatchPendingForAgent(ctx, agentID, 20)
	}
	wsHandler.AgentStateUpdater = api.NewAgentStateUpdater(database)
	wsHandler.HeartbeatStateUpdater = api.NewHeartbeatStateUpdater(database)
	if releaseTag.MatchString(version) {
		wsHandler.MasterVersion = version
	}
	wsHandler.GitHubRepo = "J2026-dev/auto_backup"
	scannerDone := make(chan struct{})
	go func() {
		defer close(scannerDone)
		commandService.RunTimeoutScanner(ctx, options.commandTimeoutScanInterval)
	}()
	bus.Subscribe(events.PolicyChanged, policyPusher.Handle)
	router := api.NewRouter(api.RouterConfig{
		Database:           database,
		Hub:                hub,
		CommandService:     commandService,
		EventBus:           bus,
		AgentWebSocket:     wsHandler.HandleWebSocket,
		TaskProgressGetter: progressCache.Get,
		Version:            version,
		LogBuf:             logRing,
	})

	return masterRuntime{
		hub:            hub,
		bus:            bus,
		commandService: commandService,
		scannerDone:    scannerDone,
		wsHandler:      wsHandler,
		policyPusher:   policyPusher,
		router:         router,
		logBuf:         logRing,
	}
}
