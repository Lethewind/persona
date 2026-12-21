package assistant

import (
	"context"
	"fmt"
	"maps"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// Owner input protects the follow-up for ten minutes.
// Live app subscriptions protect an open conversation for as long as it stays open.
const taskUserIdle = 10 * time.Minute

// The previous activity setting mixed departures with messages, so its entries
// cannot establish owner input after an upgrade.
const taskActivityKey = "assistant.task_owner_input"

// activityUnknown is sessionActivityReason's answer when the owner's recent activity could not be read.
const activityUnknown = "the user's recent session activity could not be loaded"

type taskActivityBook struct {
	now          func() time.Time
	mu           sync.Mutex
	writing      sync.Mutex
	loaded       bool
	times        map[string]time.Time
	ownerExcerpt map[string]string
	retiring     map[string]map[*taskRetirement]struct{}
}

type taskRetirement struct{ cancel context.CancelFunc }

func (s *Service) taskActivityNow() time.Time {
	if now := s.taskActivity.now; now != nil {
		return now()
	}
	return time.Now()
}

// Register before the final activity read so input cannot fall between the read
// and the cancellable RPC. No storage or fleet mutex is held across the stop.
func (s *Service) retirementContext(ctx context.Context, machine string, sessions ...string) (context.Context, func()) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	r, b, keys := &taskRetirement{cancel: cancel}, &s.taskActivity, make([]string, 0, len(sessions))
	b.mu.Lock()
	if b.retiring == nil {
		b.retiring = map[string]map[*taskRetirement]struct{}{}
	}
	for _, sid := range sessions {
		if sid == "" {
			continue
		}
		key := runtimeListID(machine, sid)
		if b.retiring[key] == nil {
			b.retiring[key] = map[*taskRetirement]struct{}{}
		}
		b.retiring[key][r], keys = struct{}{}, append(keys, key)
	}
	b.mu.Unlock()
	for _, sid := range sessions {
		if sid != "" && s.sessionActivityReason(ctx, machine, sid, s.taskActivityNow()) != "" {
			cancel()
			break
		}
	}
	return ctx, func() {
		cancel()
		b.mu.Lock()
		for _, key := range keys {
			delete(b.retiring[key], r)
			if len(b.retiring[key]) == 0 {
				delete(b.retiring, key)
			}
		}
		b.mu.Unlock()
	}
}

func (s *Service) cancelSessionRetirement(machine, session string) {
	b := &s.taskActivity
	b.mu.Lock()
	defer b.mu.Unlock()
	for r := range b.retiring[runtimeListID(machine, session)] {
		r.cancel()
	}
}

// Load the last real owner message independently of the read and viewing state.
func (s *Service) loadTaskActivity(ctx context.Context) error {
	b := &s.taskActivity
	b.mu.Lock()
	loaded := b.loaded
	b.mu.Unlock()
	if loaded {
		return nil
	}
	b.writing.Lock()
	defer b.writing.Unlock()
	b.mu.Lock()
	loaded = b.loaded
	b.mu.Unlock()
	if loaded {
		return nil
	}
	times := map[string]time.Time{}
	if st := s.store(); st != nil {
		if _, err := st.Setting(ctx, taskActivityKey, &times); err != nil {
			return err
		}
	}
	if times == nil {
		times = map[string]time.Time{}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for key, at := range b.times {
		if at.After(times[key]) {
			times[key] = at
		}
	}
	b.times, b.loaded = times, true
	return nil
}

func (s *Service) rememberSessionActivity(ctx context.Context, machine, session string) {
	b := &s.taskActivity
	b.mu.Lock()
	if b.times == nil {
		b.times = map[string]time.Time{}
	}
	now := s.taskActivityNow().UTC()
	b.times[runtimeListID(machine, session)] = now
	b.mu.Unlock()
	s.cancelSessionRetirement(machine, session)
	if err := s.loadTaskActivity(ctx); err != nil {
		s.logf("task activity: load: %v (kept in memory)", err)
		return
	}
	// Publish input before storage can block. A transaction's final guard never waits on persistence.
	b.writing.Lock()
	defer b.writing.Unlock()
	b.mu.Lock()
	for key, at := range b.times {
		if now.Sub(at) >= taskUserIdle {
			delete(b.times, key)
		}
	}
	times := maps.Clone(b.times)
	b.mu.Unlock()
	if st := s.store(); st != nil {
		if err := st.PutSetting(ctx, taskActivityKey, times); err != nil {
			s.logf("task activity: save: %v (kept in memory)", err)
		}
	}
}

func (s *Service) taskUserActivityAt(machine, session string) (time.Time, bool) {
	b := &s.taskActivity
	key := runtimeListID(machine, session)
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.times[key], b.loaded
}

type taskCloseHoldError struct {
	todo, why string
	work      *taskCloseWork
}

func (e *taskCloseHoldError) Error() string {
	if e.work != nil {
		return fmt.Sprintf("task %s cannot be closed: the user has an unfinished request in Agent %q (%s)", e.todo, e.work.title, e.work.items)
	}
	return fmt.Sprintf("task %s cannot be closed: %s. Leave the task open and retry when this protection ends; "+
		"keep its Agent available", e.todo, e.why)
}

func (s *Service) taskCloseActivityError(ctx context.Context, t Todo, now time.Time) error {
	return s.taskCloseActivityErrorExcept(ctx, t, now, taskCloseExempt{})
}

// taskCloseExempt narrows what holds a to-do open. The zero value narrows nothing.
type taskCloseExempt struct {
	// untouched is a first dispatch the user has only looked at (task_cancel_untouched.go).
	untouched SessionRef
	// viewers lets the main or side conversation supervising a task close it with an Agent page still open.
	// The page still protects the Agent from retirement. Unfinished work and messages in the last ten minutes
	// still hold the task open.
	viewers bool
	// protectInteractions holds a background acceptance while a worker needs an owner's answer.
	protectInteractions bool
}

func (s *Service) taskCloseActivityErrorExcept(ctx context.Context, t Todo, now time.Time, exempt taskCloseExempt) error {
	if t.DoneAt != nil {
		return nil
	}
	_ = s.loadTaskActivity(ctx)
	return s.taskCloseSnapshotErrorExcept(t, now, exempt)
}

func (s *Service) taskCloseSnapshotError(t Todo, now time.Time) error {
	return s.taskCloseSnapshotErrorExcept(t, now, taskCloseExempt{})
}

func (s *Service) taskCloseSnapshotErrorExcept(t Todo, now time.Time, exempt taskCloseExempt) error {
	if work := s.taskCloseWorkSnapshot(t, now); work != nil {
		return &taskCloseHoldError{todo: t.ID, work: work}
	}
	return s.taskCloseActivitySnapshotErrorExcept(t, now, exempt)
}

func (s *Service) taskCloseActivitySnapshotErrorExcept(t Todo, now time.Time, exempt taskCloseExempt) error {
	if t.DoneAt != nil {
		return nil
	}
	untouched := exempt.untouched
	// Revalidate the same dispatch and its current review/delivery state at the write boundary.
	if untouched.SessionID != "" && s.freshDispatchAgent(t, now) != untouched {
		untouched = SessionRef{}
	}
	for _, a := range t.Agents {
		if a.ReleasedAt != nil || a.DismissedAt != nil || a.SessionID == "" {
			continue
		}
		if why := s.sessionActivitySnapshotReasonExcept(a.MachineID, a.SessionID, now, untouched.SessionID == a.SessionID && untouched.MachineID == a.MachineID, exempt.viewers); why != "" {
			return &taskCloseHoldError{todo: t.ID, why: why}
		}
		if exempt.protectInteractions && s.taskCloseInteractionPending(a.MachineID, a.SessionID) {
			return &taskCloseHoldError{todo: t.ID, why: fmt.Sprintf("Agent %s has an unanswered user interaction", short(a.SessionID))}
		}
	}
	return nil
}

// taskCloseInteractionPending checks the cached node state and the hub's interaction registry at the close boundary.
func (s *Service) taskCloseInteractionPending(machine, session string) bool {
	if c, ok := s.logicalHistory().NodeSessionNoDB(machine, session); ok && (c.PendingInteractions > 0 || c.State == proto.StateNeedsYou) {
		return true
	}
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	for _, p := range s.fleet.interactions {
		if p.ix.SessionID == session && s.physicalSameMachine(p.ix.MachineID, machine) {
			return true
		}
	}
	return false
}

func (s *Service) sessionActivityReason(ctx context.Context, machine, session string, now time.Time) string {
	_ = s.loadTaskActivity(ctx)
	return s.sessionActivitySnapshotReason(machine, session, now)
}

func (s *Service) sessionActivitySnapshotReason(machine, session string, now time.Time) string {
	return s.sessionActivitySnapshotReasonExcept(machine, session, now, false, false)
}

// sessionActivitySnapshotReasonExcept says why the user is still using an Agent, or "". With ignoreViewers an open
// page alone is not a reason; a recent owner message still is (taskCloseExempt.viewers).
func (s *Service) sessionActivitySnapshotReasonExcept(machine, session string, now time.Time, untouched, ignoreViewers bool) string {
	activity, activityLoaded := s.taskUserActivityAt(machine, session)
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	for _, ref := range s.fleet.clients.Viewing {
		if !ignoreViewers && ref.MachineID == machine && ref.SessionID == session {
			if untouched && activityLoaded && activity.IsZero() {
				return "" // this is only a passive viewer; actual activity still wins
			}
			return fmt.Sprintf("the user is viewing Agent %s", short(session))
		}
	}
	if !activityLoaded {
		return activityUnknown
	}
	if !activity.IsZero() && now.Sub(activity) < taskUserIdle {
		return fmt.Sprintf("the user messaged Agent %s within the last 10 minutes", short(session))
	}
	return ""
}
