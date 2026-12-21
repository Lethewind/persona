package dispatchwait

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Reader is the trusted condition source the hub adapter implements. Read performs one bounded observation from
// the given replay cursor. It must not run model calls; the production adapters read PR/CI/deploy/batch state or
// the background-task completion registry. An observation error is reported to the caller as an observation fault
// and must never be interpreted as condition failure or satisfaction.
type Reader interface {
	Read(ctx context.Context, cond Condition, cursor string) (Observation, error)
}

// Authorizer optionally enforces the hub whitelist of condition references (which PRs, CI runs, deploy slots,
// batch runs or background tasks a wait may name). A nil authorizer admits every structurally valid condition;
// the hub assembly always supplies its policy-backed implementation.
type Authorizer interface {
	Authorize(ctx context.Context, cond Condition) error
}

// Service runs the wait state machine over a durable Store. It is safe for concurrent use: every transition goes
// through Store CAS, so concurrent callbacks and sweeps produce at most one wake.
type Service struct {
	store      Store
	reader     Reader
	authorizer Authorizer
	now        func() time.Time
	// maxConsumedEvents bounds the per-record dedupe list; the outcome transition is the real fence.
	maxConsumedEvents int
}

// Option configures a Service.
type Option func(*Service)

// WithReader attaches the trusted observation source used for register catch-up reads and recovery.
func WithReader(r Reader) Option { return func(s *Service) { s.reader = r } }

// WithAuthorizer attaches the hub condition whitelist.
func WithAuthorizer(a Authorizer) Option { return func(s *Service) { s.authorizer = a } }

// WithClock overrides the clock (tests).
func WithClock(now func() time.Time) Option { return func(s *Service) { s.now = now } }

// New builds the service. A nil store is rejected because durability is the whole guarantee.
func New(store Store, opts ...Option) (*Service, error) {
	if store == nil {
		return nil, errors.New("dispatchwait: a durable Store is required")
	}
	s := &Service{store: store, now: time.Now, maxConsumedEvents: 64}
	for _, o := range opts {
		o(s)
	}
	if s.now == nil {
		s.now = time.Now
	}
	return s, nil
}

// Now exposes the injected clock for callers that need the same timestamp.
func (s *Service) Now() time.Time { return s.now().UTC() }

// Register validates and atomically records a wait, then performs the immediate catch-up read so a condition that
// was already satisfied before registration wakes immediately ("register after completion" case). Repeating the
// same request returns the existing record and never creates a second wake.
func (s *Service) Register(ctx context.Context, req RegisterRequest) (*RegisterResult, error) {
	if err := ValidateRequest(req); err != nil {
		return &RegisterResult{State: "rejected", Code: CodeRejected}, err
	}
	if s.authorizer != nil {
		if err := s.authorizer.Authorize(ctx, req.Condition); err != nil {
			return &RegisterResult{State: "rejected", Code: CodeRejected}, fmt.Errorf("%w: %v", ErrRejected, err)
		}
	}
	now := s.now().UTC()
	if !req.Now.IsZero() {
		now = req.Now.UTC()
	}
	mat := KeyMaterial{
		TodoID: req.TodoID, Revision: req.Revision, ActionKey: req.ActionKey, Generation: req.Generation,
		Condition: req.Condition, Baseline: req.BaselineCursor + "\x00" + req.BaselineValue,
	}
	key := Key(mat)
	id := WaitIDOf(mat)

	if existing, err := s.store.Load(ctx, key); err == nil {
		return s.existingRegisterResult(existing, now), nil
	} else if !errors.Is(err, ErrNotFound) {
		return nil, err
	}

	rec := &Record{
		WaitID: id, Key: key, TodoID: req.TodoID, Revision: req.Revision, ActionKey: req.ActionKey,
		AttemptID: req.AttemptID, Generation: req.Generation, Condition: req.Condition,
		BaselineCursor: req.BaselineCursor, BaselineValue: req.BaselineValue, Deadline: req.Deadline.UTC(),
		RegisteredAt: now, UpdatedAt: now,
	}
	stored, inserted, err := s.store.InsertIfAbsent(ctx, rec)
	if err != nil {
		return nil, err
	}
	if !inserted {
		return s.existingRegisterResult(stored, now), nil
	}

	// Immediate catch-up read from the registration cursor. An observation fault keeps the wait open and is not
	// judged as failure; the next callback/recovery retries the read.
	if s.reader != nil {
		obs, rerr := s.reader.Read(ctx, req.Condition, req.BaselineCursor)
		if rerr != nil {
			_ = s.recordReadFault(ctx, key, now, rerr)
			return &RegisterResult{WaitID: id, Key: key, Generation: req.Generation, State: "waiting",
				Code: CodeWaiting, Record: stored}, nil
		}
		obs.ReadAt = s.nowOr(obs.ReadAt)
		res, err := s.applyObservation(ctx, stored, obs, "", now, true)
		if err != nil {
			return nil, err
		}
		return res, nil
	}
	return &RegisterResult{WaitID: id, Key: key, Generation: req.Generation, State: "waiting",
		Code: CodeWaiting, Record: stored}, nil
}

func (s *Service) existingRegisterResult(rec *Record, now time.Time) *RegisterResult {
	out := &RegisterResult{WaitID: rec.WaitID, Key: rec.Key, Generation: rec.Generation, Record: rec}
	switch {
	case rec.Outcome == OutcomeHit:
		out.State = "satisfied"
		out.Code = CodeSatisfied
		if rec.WakeEventID != "" {
			out.Wake = &Wake{Key: rec.Key, WaitID: rec.WaitID, EventID: rec.WakeEventID, At: rec.WakeAt, Outcome: OutcomeHit}
		}
	case Terminal(rec.Outcome):
		out.State = "already_waiting"
		out.Code = CodeAlreadyWaiting
	default:
		out.State = "already_waiting"
		out.Code = CodeAlreadyWaiting
	}
	return out
}

// Resume applies one callback, completion or sweep event. It returns Woke=true only for the call that performs the
// unique open→hit transition; every duplicate or stale event returns Woke=false.
func (s *Service) Resume(ctx context.Context, ev Event) (*ResumeResult, error) {
	now := s.now().UTC()
	if !ev.Now.IsZero() {
		now = ev.Now.UTC()
	}
	key := strings.TrimSpace(ev.Key)
	if key == "" {
		key = strings.TrimSpace(string(ev.WaitID))
	}
	if key == "" {
		return nil, fmt.Errorf("%w: event requires key or wait_id", ErrRejected)
	}
	rec, err := s.store.Load(ctx, key)
	if err != nil {
		return nil, err
	}
	if ev.Generation != rec.Generation {
		return &ResumeResult{WaitID: rec.WaitID, Key: key, Woke: false, Outcome: rec.Outcome, Duplicate: true},
			nil
	}
	if ev.Revision != "" && rec.Revision != "" && ev.Revision != rec.Revision {
		return &ResumeResult{WaitID: rec.WaitID, Key: key, Woke: false, Outcome: rec.Outcome, Duplicate: true},
			nil
	}
	if rec.Outcome == OutcomeHit {
		return &ResumeResult{WaitID: rec.WaitID, Key: key, Woke: false, Outcome: OutcomeHit,
			EventID: rec.WakeEventID, Duplicate: true}, nil
	}
	if Terminal(rec.Outcome) {
		return &ResumeResult{WaitID: rec.WaitID, Key: key, Woke: false, Outcome: rec.Outcome, Duplicate: true}, nil
	}

	obs := ev.Observation
	if obs.Condition.Kind == "" {
		obs.Condition = rec.Condition
	}
	// A completion callback may carry no observation value (or only an event id); re-read the trusted source.
	// A callback that already carries a value is authoritative for this transition; a missing cursor does not
	// invalidate it and the event id falls back to the stable value hash.
	if s.reader != nil && strings.TrimSpace(obs.Value) == "" {
		fresh, rerr := s.reader.Read(ctx, rec.Condition, rec.Cursor)
		if rerr != nil {
			_ = s.recordReadFault(ctx, key, now, rerr)
			return &ResumeResult{WaitID: rec.WaitID, Key: key, Woke: false, Outcome: OutcomeOpen}, nil
		}
		obs = fresh
		if obs.Condition.Kind == "" {
			obs.Condition = rec.Condition
		}
	}
	eventID := firstNonEmpty(string(ev.SourceEventID), wakeEventID(rec, obs))
	res, err := s.applyObservation(ctx, rec, obs, eventID, now, false)
	if err != nil {
		return nil, err
	}
	return &ResumeResult{
		WaitID: res.WaitID, Key: res.Key, Woke: res.Wake != nil, Outcome: res.Record.Outcome,
		EventID: mapWakeEventID(res),
	}, nil
}

func mapWakeEventID(r *RegisterResult) EventID {
	if r.Wake != nil {
		return r.Wake.EventID
	}
	if r.Record != nil {
		return r.Record.WakeEventID
	}
	return ""
}

// applyObservation evaluates and commits the transition. isRegisterRead permits the first read to establish the
// baseline without treating that baseline as a change.
func (s *Service) applyObservation(ctx context.Context, rec *Record, obs Observation, eventID string, now time.Time, isRegisterRead bool) (*RegisterResult, error) {
	obs.ReadAt = s.nowOr(obs.ReadAt)
	baseline := rec.BaselineValue
	// The first register read establishes the baseline when the request supplied none.
	establishBaseline := isRegisterRead && baseline == ""
	satisfied := Evaluate(rec.Condition, baseline, obs)
	if establishBaseline && rec.Condition.Trigger == TriggerChanged && !obs.Changed {
		satisfied = false
	}
	if !satisfied {
		// Persist cursor/baseline progress; then let deadline expiry win only if still unsatisfied.
		_, _, err := s.store.UpdateCAS(ctx, rec.Key, rec.UpdatedAt, func(cur *Record) (bool, error) {
			if cur.Outcome != OutcomeOpen {
				return false, nil
			}
			cur.Cursor = firstNonEmpty(obs.Cursor, cur.Cursor)
			if establishBaseline {
				cur.BaselineValue = obs.Value
			}
			cur.UpdatedAt = now
			return true, nil
		})
		if err != nil {
			return nil, err
		}
		if !now.Before(rec.Deadline) {
			return s.expire(ctx, rec.Key, now)
		}
		return &RegisterResult{WaitID: rec.WaitID, Key: rec.Key, Generation: rec.Generation,
			State: "waiting", Code: CodeWaiting, Record: rec}, nil
	}

	eventID = firstNonEmpty(eventID, wakeEventID(rec, obs))
	var wake *Wake
	updated, changed, err := s.store.UpdateCAS(ctx, rec.Key, rec.UpdatedAt, func(cur *Record) (bool, error) {
		if cur.Outcome != OutcomeOpen {
			return false, nil
		}
		cur.Outcome = OutcomeHit
		cur.Cursor = firstNonEmpty(obs.Cursor, cur.Cursor)
		if establishBaseline {
			cur.BaselineValue = obs.Value
		}
		cur.WakeEventID = EventID(eventID)
		cur.WakeAt = now
		cur.UpdatedAt = now
		cur.ConsumedEvents = appendEventIDs(cur.ConsumedEvents, EventID(eventID), s.maxConsumedEvents)
		return true, nil
	})
	if err != nil {
		return nil, err
	}
	if !changed {
		// Lost the race: another call owns the unique open→hit transition. Reload for the stable outcome but
		// do NOT attach a Wake: only the winning call may report Woke=true for this transition. A later
		// Register still reads the durable wake through existingRegisterResult for idempotent replay.
		cur, lerr := s.store.Load(ctx, rec.Key)
		if lerr != nil {
			return nil, lerr
		}
		state, code := "waiting", CodeWaiting
		if cur.Outcome == OutcomeHit {
			state, code = "satisfied", CodeSatisfied
		} else if Terminal(cur.Outcome) {
			state, code = "already_waiting", CodeAlreadyWaiting
		}
		return &RegisterResult{WaitID: cur.WaitID, Key: cur.Key, Generation: cur.Generation,
			State: state, Code: code, Record: cur}, nil
	}
	wake = &Wake{Key: updated.Key, WaitID: updated.WaitID, EventID: updated.WakeEventID, At: updated.WakeAt, Outcome: OutcomeHit}
	return &RegisterResult{WaitID: updated.WaitID, Key: updated.Key, Generation: updated.Generation,
		State: "satisfied", Code: CodeSatisfied, Wake: wake, Record: updated}, nil
}

// Cancel retires an open wait without a wake (owner abort, task cancel or supersession). A hit record is never
// downgraded.
func (s *Service) Cancel(ctx context.Context, key string) (bool, error) {
	now := s.now().UTC()
	rec, err := s.store.Load(ctx, key)
	if err != nil {
		return false, err
	}
	_, changed, err := s.store.UpdateCAS(ctx, key, rec.UpdatedAt, func(cur *Record) (bool, error) {
		if cur.Outcome != OutcomeOpen {
			return false, nil
		}
		cur.Outcome = OutcomeCancelled
		cur.UpdatedAt = now
		return true, nil
	})
	return changed, err
}

// Expire marks an open wait timed out. Timeout is never a condition match and never wakes.
func (s *Service) Expire(ctx context.Context, key string) (*ResumeResult, error) {
	now := s.now().UTC()
	res, err := s.expire(ctx, key, now)
	if err != nil {
		return nil, err
	}
	return &ResumeResult{WaitID: res.WaitID, Key: res.Key, Woke: false, Outcome: OutcomeTimeout}, nil
}

func (s *Service) expire(ctx context.Context, key string, now time.Time) (*RegisterResult, error) {
	rec, err := s.store.Load(ctx, key)
	if err != nil {
		return nil, err
	}
	updated, changed, err := s.store.UpdateCAS(ctx, key, rec.UpdatedAt, func(cur *Record) (bool, error) {
		if cur.Outcome != OutcomeOpen {
			return false, nil
		}
		cur.Outcome = OutcomeTimeout
		cur.UpdatedAt = now
		return true, nil
	})
	if err != nil {
		return nil, err
	}
	if !changed {
		return s.existingRegisterResult(updated, now), nil
	}
	return &RegisterResult{WaitID: updated.WaitID, Key: updated.Key, Generation: updated.Generation,
		State: "timeout", Code: "timeout", Record: updated}, nil
}

// Recover re-reads every open record after a hub restart and applies the same transition rules. It returns the
// wakes this recovery authorizes; the durable hit transition guarantees a restart replays at most once.
func (s *Service) Recover(ctx context.Context) ([]*Wake, error) {
	now := s.now().UTC()
	open, err := s.store.ListOpen(ctx)
	if err != nil {
		return nil, err
	}
	var wakes []*Wake
	for _, rec := range open {
		if !now.Before(rec.Deadline) {
			if _, err := s.expire(ctx, rec.Key, now); err != nil {
				return wakes, err
			}
			continue
		}
		if s.reader == nil {
			continue
		}
		obs, rerr := s.reader.Read(ctx, rec.Condition, rec.Cursor)
		if rerr != nil {
			_ = s.recordReadFault(ctx, rec.Key, now, rerr)
			continue
		}
		obs.ReadAt = s.nowOr(obs.ReadAt)
		res, err := s.applyObservation(ctx, rec, obs, wakeEventID(rec, obs), now, false)
		if err != nil {
			return wakes, err
		}
		if res != nil && res.Wake != nil {
			wakes = append(wakes, res.Wake)
		}
	}
	return wakes, nil
}

func (s *Service) recordReadFault(ctx context.Context, key string, now time.Time, rerr error) error {
	rec, err := s.store.Load(ctx, key)
	if err != nil {
		return err
	}
	_, _, err = s.store.UpdateCAS(ctx, key, rec.UpdatedAt, func(cur *Record) (bool, error) {
		if cur.Outcome != OutcomeOpen {
			return false, nil
		}
		// Read faults are observation health, not wait state; keep the record open and bump only the timestamp
		// through a dedicated field via Cursor-free update is avoided: store last fault in ConsumedEvents? No.
		// We record it on the record through a best-effort annotation field.
		cur.LastFault = clipErr(rerr)
		cur.UpdatedAt = now
		return true, nil
	})
	return err
}

func (s *Service) nowOr(t time.Time) time.Time {
	if t.IsZero() {
		return s.now().UTC()
	}
	return t.UTC()
}

func wakeEventID(rec *Record, obs Observation) string {
	if obs.Cursor != "" {
		return rec.Key + ":cursor:" + obs.Cursor
	}
	return rec.Key + ":value:" + hashValue(obs.Value)
}

func appendEventIDs(events []EventID, id EventID, max int) []EventID {
	if id == "" {
		return events
	}
	for _, e := range events {
		if e == id {
			return events
		}
	}
	events = append(events, id)
	if max > 0 && len(events) > max {
		events = events[len(events)-max:]
	}
	return events
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func clipErr(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	if len(msg) > 500 {
		return msg[:500]
	}
	return msg
}

func hashValue(v string) string {
	sum := sha256.Sum256([]byte(v))
	return hex.EncodeToString(sum[:8])
}
