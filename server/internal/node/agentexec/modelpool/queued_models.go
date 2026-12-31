package modelpool

import (
	"time"

	"github.com/nwverse/persona/server/internal/keyqueue"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// queuedRetry paces the tries of one queued model pick, the one made at at.
type queuedRetry struct {
	at, retryAt time.Time
	delay       time.Duration
	status      string
}

// Input serializes the terminal mode and effort changes of each session across hub connections.
func (s *TerminalPicks) Input() *keyqueue.Queue { return &s.input }

// Queued is the model pick session id waits with here, nil when none: a session with a record keeps its own there.
// Published picks are immutable.
func (s *TerminalPicks) Queued(id string) *recordwire.QueuedModel {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.queued[id]
}

// QueuedIDs are the sessions that wait with a model pick here.
func (s *TerminalPicks) QueuedIDs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var ids []string
	for id := range s.queued {
		ids = append(ids, id)
	}
	return ids
}

// Queue keeps q as session id's waiting model pick (nil: none).
func (s *TerminalPicks) Queue(id string, q *recordwire.QueuedModel) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if q == nil {
		delete(s.queued, id)
		return
	}
	if s.queued == nil {
		s.queued = make(map[string]*recordwire.QueuedModel)
	}
	s.queued[id] = q
}

// DropQueued forgets session id's waiting model pick and its tries.
func (s *TerminalPicks) DropQueued(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.queued, id)
	delete(s.retries, id)
}

// SettleResume forgets the pick a resume took over once its start is recorded: a newer one owns the slot, so only the
// captured pick (or an empty slot) and its own tries go.
func (s *TerminalPicks) SettleResume(id string, pick *record.ResumePick) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !pick.Settles(s.queued[id]) {
		return
	}
	delete(s.queued, id)
	if retry, ok := s.retries[id]; ok && pick.MadeAt(retry.at) {
		delete(s.retries, id)
	}
}

// ObserveQueued notes the status session id shows while the pick made at at waits. rested says that its turn ended
// since the last look, due that the pick may be tried now.
func (s *TerminalPicks) ObserveQueued(id string, at time.Time, status string) (rested, due bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	retry := s.retryLocked(id, at)
	previous := retry.status
	retry.status = status
	s.setRetryLocked(id, retry)
	rested = (previous == proto.StatusWorking || previous == proto.StatusBlocked) && (status == proto.StatusIdle || status == proto.StatusDone)
	return rested, !time.Now().Before(retry.retryAt)
}

func (s *TerminalPicks) startRetry(id string, at time.Time, status string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.setRetryLocked(id, queuedRetry{at: at, status: status})
}

func (s *TerminalPicks) clearRetry(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.retries, id)
}

// backoff puts the next try of the pick made at at off, longer each time.
func (s *TerminalPicks) backoff(id string, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.retryLocked(id, at)
	r.delay = min(max(2*r.delay, time.Second), time.Minute)
	r.retryAt = time.Now().Add(r.delay)
	s.setRetryLocked(id, r)
}

// retryLocked are the tries of the pick made at at, none yet for another one's (s.mu held).
func (s *TerminalPicks) retryLocked(id string, at time.Time) queuedRetry {
	if r := s.retries[id]; r.at == at {
		return r
	}
	return queuedRetry{at: at}
}

func (s *TerminalPicks) setRetryLocked(id string, r queuedRetry) {
	if s.retries == nil {
		s.retries = make(map[string]queuedRetry)
	}
	s.retries[id] = r
}
