package ws

import (
	"container/list"
	"sync"
	"time"

	"github.com/J2026-dev/auto_backup/pkg/protocol"
)

const (
	maxBackupProgressEntries = 1024
	backupProgressTTL        = 10 * time.Minute
)

type BackupProgressCache struct {
	mu       sync.Mutex
	progress map[backupProgressKey]*list.Element
	byUpdate list.List // oldest update first; reads never extend the TTL
	now      func() time.Time
	active   func(agentID, messageID string) bool
}

type backupProgressKey struct {
	agentID   string
	messageID string
}

type backupProgressEntry struct {
	key     backupProgressKey
	payload protocol.BackupProgressPayload
	expires time.Time
}

// Pass the command service's IsActiveBackup at the WS boundary. The zero
// value is also usable for callers that have already checked task ownership.
func NewBackupProgressCache(active ...func(agentID, messageID string) bool) *BackupProgressCache {
	c := &BackupProgressCache{}
	if len(active) > 0 {
		c.active = active[0]
	}
	return c
}

func (c *BackupProgressCache) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

func (c *BackupProgressCache) remove(el *list.Element) {
	if el != nil {
		delete(c.progress, el.Value.(*backupProgressEntry).key)
		c.byUpdate.Remove(el)
	}
}

func (c *BackupProgressCache) expire(now time.Time) {
	for el := c.byUpdate.Front(); el != nil; el = c.byUpdate.Front() {
		if now.Before(el.Value.(*backupProgressEntry).expires) {
			break
		}
		c.remove(el)
	}
}

func (c *BackupProgressCache) Set(agentID string, messageID string, payload *protocol.BackupProgressPayload) {
	if c == nil || payload == nil || agentID == "" || messageID == "" ||
		len(agentID) > 256 || len(messageID) > 256 || len(payload.Phase) > 128 || len(payload.CurrentFile) > 8192 ||
		(payload.AgentID != "" && payload.AgentID != agentID) {
		return
	}
	// Never hold a cache lock across database I/O.
	if c.active != nil && !c.active(agentID, messageID) {
		return
	}
	copied := *payload
	copied.AgentID = agentID
	key := backupProgressKey{agentID, messageID}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.clock()
	c.expire(now)
	if c.progress == nil {
		c.progress = make(map[backupProgressKey]*list.Element)
	}
	if el := c.progress[key]; el != nil {
		entry := el.Value.(*backupProgressEntry)
		entry.payload = copied
		entry.expires = now.Add(backupProgressTTL)
		c.byUpdate.MoveToBack(el)
		return
	}
	if len(c.progress) >= maxBackupProgressEntries {
		c.remove(c.byUpdate.Front())
	}
	c.progress[key] = c.byUpdate.PushBack(&backupProgressEntry{key, copied, now.Add(backupProgressTTL)})
}

func (c *BackupProgressCache) Get(agentID string, messageID string) *protocol.BackupProgressPayload {
	if c == nil || agentID == "" || messageID == "" {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.expire(c.clock())
	el := c.progress[backupProgressKey{agentID, messageID}]
	if el == nil {
		return nil
	}
	copied := el.Value.(*backupProgressEntry).payload
	return &copied
}

func (c *BackupProgressCache) Delete(agentID string, messageID string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.remove(c.progress[backupProgressKey{agentID, messageID}])
}

func (c *BackupProgressCache) DeleteAgent(agentID string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for key, el := range c.progress {
		if key.agentID == agentID {
			c.remove(el)
		}
	}
}
