// Package assistant coordinates assistant-specific operations on the common
// execution directory. Persistent state and runtime probes stay at the edge.
//
//persona:layer application
package assistant

import (
	"maps"
	"slices"
	"sync"

	"github.com/nwverse/persona/server/internal/keyqueue"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
)

type Sessions struct {
	edits     sync.Map // session id -> modeEdit; mutations under Execution().Writes()
	execution *sessionexec.Directory
	execOnce  sync.Once
	life      keyqueue.Queue
	segments  Segments
}

// NewSessions bundles the resident execution directory with the assistant's
// life queue and segment authority. A nil directory gets a standalone one.
func NewSessions(execution *sessionexec.Directory) Sessions {
	if execution == nil {
		execution = sessionexec.NewDirectory()
	}
	return Sessions{execution: execution}
}

// Execution is the shared directory. A zero-value Sessions, one that never
// went through NewSessions, builds a standalone one once.
func (s *Sessions) Execution() *sessionexec.Directory {
	s.execOnce.Do(func() {
		if s.execution == nil {
			s.execution = sessionexec.NewDirectory()
		}
	})
	return s.execution
}
func (s *Sessions) Life() *keyqueue.Queue { return &s.life }
func (s *Sessions) Segments() *Segments   { return &s.segments }

// Segments serializes changes to a segment's authority. Restores of an
// active segment can overlap. A retirement excludes them until committed.
type Segments struct {
	mu       sync.Mutex
	starts   map[string]bool
	receipts map[string][]string
	active   map[string]int
}

func (s *Segments) Start(op string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.starts[op] {
		return false
	}
	if s.starts == nil {
		s.starts = map[string]bool{}
	}
	s.starts[op] = true
	return true
}

func (s *Segments) Record(id, client string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.receipts == nil {
		s.receipts = map[string][]string{}
	}
	s.receipts[id], _ = record.AppendSegmentInput(s.receipts[id], client)
}

func (s *Segments) Accepted(id, client string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Contains(s.receipts[id], client)
}

func (s *Segments) Snapshot() map[string][]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return maps.Clone(s.receipts) // Append never mutates a published slice.
}

func (s *Segments) Retire(id string) (func(), bool) { return s.reserve(id, -1) }

func (s *Segments) Restore(id string) (func(), bool) { return s.reserve(id, 1) }

func (s *Segments) reserve(id string, delta int) (func(), bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active[id] < 0 || delta < 0 && s.active[id] != 0 {
		return nil, false
	}
	if s.active == nil {
		s.active = map[string]int{}
	}
	s.active[id] += delta
	released := false
	return func() {
		s.mu.Lock()
		if !released {
			released = true
			s.active[id] -= delta
			if s.active[id] == 0 {
				delete(s.active, id)
			}
		}
		s.mu.Unlock()
	}, true
}
