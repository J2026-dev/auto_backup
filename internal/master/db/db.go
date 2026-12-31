package db

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type Database struct {
	DB        *gorm.DB
	DataDir   string
	MasterKey []byte
}

func New(dataDir string) (*Database, error) {
	if err := os.MkdirAll(dataDir, 0755); err != nil {
		return nil, fmt.Errorf("create data dir: %w", err)
	}

	dbPath := filepath.Join(dataDir, "vaultfleet.db")
	// The pure-Go SQLite driver takes PRAGMAs through _pragma, not the
	// _journal_mode option used by other drivers. Allow short write contention
	// from task updates, heartbeats and exports on every pooled connection.
	gormDB, err := gorm.Open(sqlite.Open(dbPath+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_txlock=immediate"), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}

	// SQLite permits only one writer. With the pure Go driver several
	// simultaneous BEGIN IMMEDIATE writers can starve the commit that would
	// release the lock. Queue them in database/sql instead of the busy handler.
	// A separate read-only connection (e.g. a WAL reader) can still coexist.
	pool, err := gormDB.DB()
	if err != nil {
		return nil, fmt.Errorf("open connection pool: %w", err)
	}
	pool.SetMaxOpenConns(1)
	pool.SetMaxIdleConns(1)
	initialized := false
	defer func() {
		if !initialized {
			_ = pool.Close()
		}
	}()

	if err := dedupeLegacySnapshots(gormDB); err != nil {
		return nil, fmt.Errorf("dedupe snapshots: %w", err)
	}

	if err := gormDB.AutoMigrate(
		&User{},
		&Agent{},
		&StorageConfig{},
		&BackupPolicy{},
		&PolicyDelivery{},
		&AgentCommand{},
		&TaskHistory{},
		&Snapshot{},
		&NotificationConfig{},
	); err != nil {
		return nil, fmt.Errorf("auto migrate: %w", err)
	}

	masterKey, err := InitMasterKey(dataDir)
	if err != nil {
		return nil, fmt.Errorf("init master key: %w", err)
	}

	initialized = true
	return &Database{
		DB:        gormDB,
		DataDir:   dataDir,
		MasterKey: masterKey,
	}, nil
}

func dedupeLegacySnapshots(gormDB *gorm.DB) error {
	if !gormDB.Migrator().HasTable(&Snapshot{}) {
		return nil
	}

	return gormDB.Exec(`
		DELETE FROM snapshots
		WHERE rowid NOT IN (
			SELECT rowid
			FROM (
				SELECT
					rowid,
					ROW_NUMBER() OVER (
						PARTITION BY agent_id, snapshot_id
						ORDER BY datetime(timestamp) DESC, datetime(created_at) DESC, rowid DESC
					) AS rn
				FROM snapshots
			)
			WHERE rn = 1
		)
	`).Error
}

// ResetAgentConnections runs only on Master startup, before accepting any
// connections. WebSocket sessions cannot survive a restart or an import.
// Preserve last_seen_at and don't emit a synthetic offline notification.
func (d *Database) ResetAgentConnections() error {
	return d.DB.Model(&Agent{}).Where("status = ?", "online").UpdateColumn("status", "offline").Error
}
