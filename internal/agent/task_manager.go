package agent

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/J2026-dev/auto_backup/internal/agent/executor"
)

const (
	taskTypeBackup       = "backup"
	taskTypeRestore      = "restore"
	taskTypeMaintenance  = "maintenance"
	taskTypeQuery        = "query"
	taskTypeLocal        = "local"
	maxConcurrentQueries = 8
	queryTimeout         = 25 * time.Second
)

var (
	errBackupAlreadyRunning  = errors.New("backup already running")
	errRestoreAlreadyRunning = errors.New("restore already running")
	errTaskDraining          = errors.New("agent is draining tasks")
	errDuplicateTask         = errors.New("task message ID already running")
	errQueryBusy             = errors.New("too many concurrent queries")
)

type runningTask struct {
	kind   string
	plain  bool
	cancel context.CancelFunc
	revoke context.CancelFunc
}

type taskManager struct {
	mu                      sync.Mutex
	tasks                   map[string]*runningTask
	backupSlot, restoreSlot bool
	idle                    chan struct{} // closed exactly when the last worker has returned
	stopping                chan struct{}
	updating                chan struct{} // non-nil from admission freeze until Update returns
}

func newTaskManager() *taskManager {
	idle := make(chan struct{})
	close(idle)
	return &taskManager{tasks: make(map[string]*runningTask), idle: idle, stopping: make(chan struct{})}
}

func (tm *taskManager) Start(id, kind string, fn func(context.Context)) error {
	return tm.start(id, kind, false, fn)
}

// Claim slots and register cancellation atomically. A cancelled worker still
// owns its slots (and private credentials) until its runner has actually exited.
func (tm *taskManager) start(id, kind string, plain bool, fn func(context.Context)) error {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	if tm.stoppedLocked() || tm.updating != nil {
		return errTaskDraining
	}
	writer := kind == taskTypeBackup || kind == taskTypeMaintenance
	if writer && tm.backupSlot {
		return errBackupAlreadyRunning
	}
	if kind == taskTypeRestore && tm.restoreSlot {
		return errRestoreAlreadyRunning
	}
	if _, exists := tm.tasks[id]; exists {
		return errDuplicateTask
	}
	queries := 0
	for _, t := range tm.tasks {
		if t.kind == taskTypeQuery || t.kind == taskTypeLocal {
			queries++
		}
		// Restic snapshots are immutable. Plain sync replaces the only tree in
		// place. Serialize both directions, including across a policy mode change.
		exclusive := plain || t.plain || kind == taskTypeMaintenance || t.kind == taskTypeMaintenance
		if exclusive && writer && t.kind == taskTypeRestore {
			return errRestoreAlreadyRunning
		}
		if exclusive && kind == taskTypeRestore && (t.kind == taskTypeBackup || t.kind == taskTypeMaintenance) {
			return errBackupAlreadyRunning
		}
		if (kind == taskTypeQuery && t.kind == taskTypeBackup && t.plain) || (kind == taskTypeBackup && plain && t.kind == taskTypeQuery) {
			return errors.New("plain repository busy")
		}
	}
	if (kind == taskTypeQuery || kind == taskTypeLocal) && queries >= maxConcurrentQueries {
		return errQueryBusy
	}
	if writer {
		tm.backupSlot = true
	}
	if kind == taskTypeRestore {
		tm.restoreSlot = true
	}
	if len(tm.tasks) == 0 {
		tm.idle = make(chan struct{})
	}
	parent, revoke := executor.WithPolicyLifetime(context.Background())
	var ctx context.Context
	var cancel context.CancelFunc
	if kind == taskTypeQuery || kind == taskTypeLocal {
		ctx, cancel = context.WithTimeout(parent, queryTimeout)
	} else {
		ctx, cancel = context.WithCancel(parent)
	}
	tm.tasks[id] = &runningTask{kind: kind, plain: plain, cancel: cancel, revoke: revoke}
	go func() {
		defer func() {
			cancel()
			revoke()
			tm.mu.Lock()
			defer tm.mu.Unlock()
			delete(tm.tasks, id)
			if writer {
				tm.backupSlot = false
			}
			if kind == taskTypeRestore {
				tm.restoreSlot = false
			}
			if len(tm.tasks) == 0 {
				close(tm.idle)
			}
		}()
		fn(ctx)
	}()
	return nil
}

func (tm *taskManager) Cancel(id string) bool {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	t, ok := tm.tasks[id]
	if ok {
		t.cancel()
	}
	return ok
}

func (tm *taskManager) revokeAll() {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	for _, t := range tm.tasks {
		t.revoke()
		t.cancel()
	}
}

func (tm *taskManager) stoppedLocked() bool {
	select {
	case <-tm.stopping:
		return true
	default:
		return false
	}
}

// Updates must not interrupt active backups. Freeze admission synchronously,
// then let the workers finish without blocking cancel/revoke on the read loop.
func (tm *taskManager) update(timeout time.Duration, fn func()) bool {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	if tm.stoppedLocked() || tm.updating != nil {
		return false
	}
	tm.updating = make(chan struct{})
	idle := tm.idle
	go func() {
		defer func() { tm.mu.Lock(); close(tm.updating); tm.updating = nil; tm.mu.Unlock() }()
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		select {
		case <-tm.stopping:
			return
		case <-timer.C:
			return
		case <-idle:
		}
		tm.mu.Lock()
		stopped := tm.stoppedLocked()
		tm.mu.Unlock()
		if !stopped {
			fn()
		}
	}()
	return true
}

func (tm *taskManager) shutdown(ctx context.Context) error {
	tm.mu.Lock()
	if !tm.stoppedLocked() {
		close(tm.stopping)
	}
	for _, t := range tm.tasks {
		t.cancel()
	}
	idle, update := tm.idle, tm.updating
	tm.mu.Unlock()
	for _, done := range []chan struct{}{idle, update} {
		if done == nil {
			continue
		}
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}
