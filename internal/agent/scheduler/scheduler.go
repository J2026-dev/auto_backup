package scheduler

import (
	"sync"

	"github.com/robfig/cron/v3"

	"github.com/J2026-dev/auto_backup/pkg/backupschedule"
)

type Scheduler struct {
	cron    *cron.Cron
	mu      sync.Mutex
	entryID map[string]cron.EntryID
}

func New() *Scheduler {
	return &Scheduler{
		cron:    cron.New(),
		entryID: make(map[string]cron.EntryID),
	}
}

func (s *Scheduler) Start() error {
	s.cron.Start()
	return nil
}

func (s *Scheduler) Stop() {
	s.cron.Stop()
}

func (s *Scheduler) AddJob(agentID string, schedule string, fn func()) error {
	parsedSchedule, err := backupschedule.Parse(schedule)
	if err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if existing, ok := s.entryID[agentID]; ok {
		s.cron.Remove(existing)
	}
	entryID := s.cron.Schedule(parsedSchedule, cron.FuncJob(fn))
	s.entryID[agentID] = entryID
	return nil
}

func (s *Scheduler) RemoveJob(agentID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entryID, ok := s.entryID[agentID]
	if !ok {
		return
	}
	s.cron.Remove(entryID)
	delete(s.entryID, agentID)
}

func (s *Scheduler) HasJob(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.entryID[key]
	return ok
}

func (s *Scheduler) UpdateSchedule(agentID string, schedule string, fn func()) error {
	parsedSchedule, err := backupschedule.Parse(schedule)
	if err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if existing, ok := s.entryID[agentID]; ok {
		s.cron.Remove(existing)
	}
	entryID := s.cron.Schedule(parsedSchedule, cron.FuncJob(fn))
	s.entryID[agentID] = entryID
	return nil
}

func (s *Scheduler) Validate(schedule string) error {
	_, err := backupschedule.Parse(schedule)
	return err
}
