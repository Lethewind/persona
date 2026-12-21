// Package codexwake owns bounded Codex goal-resume episodes. It performs no node I/O.
//
//persona:layer library
package codexwake

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

const MaxAttempts = 3

var ErrUnsupported = errors.New("goal sync is unsupported by this node")

// ErrFinal marks a failed attempt that no later attempt can change, such as one that found the Agent's terminal ended
// (#35534). An attempt returns it through Final.
var ErrFinal = errors.New("no later attempt can change this failure")

// Final marks a failed attempt's err as ErrFinal: the episode ends at that attempt and alerts at once, instead of
// waiting for the same answer on the next ones. The error keeps err's text, which the episode stores as its last error.
func Final(err error) error {
	if err == nil {
		return nil
	}
	return finalError{err}
}

// finalError is an attempt's error marked by Final.
type finalError struct{ err error }

func (e finalError) Error() string        { return e.err.Error() }
func (e finalError) Unwrap() error        { return e.err }
func (e finalError) Is(target error) bool { return target == ErrFinal }

// Result and State are storage records owned by the wire contract package.
type (
	Result = assistantwire.CodexWakeResult
	State  = assistantwire.CodexWakeRecovery
	Key    = assistantwire.CodexWakeSession
)

// Store is implemented by the Postgres store. A nil Store selects memory for unit tests.
type Store interface {
	GetCodexWakeRecovery(context.Context, string, string) (State, bool, error)
	PutCodexWakeRecovery(context.Context, State) error
	DueCodexWakeRecoveries(context.Context, time.Time, int) ([]State, error)
	FenceStore
}

// FenceStore keeps a session's active wake fence beside its recovery row, so the fence outlives the manager process
// (#33849). An empty generation is no fence; the expiry bounds a clear that was never written.
type FenceStore interface {
	GetCodexWakeFence(ctx context.Context, machine, session string) (generation string, expires time.Time, err error)
	SetCodexWakeFence(ctx context.Context, machine, session, generation string, expires time.Time) error
}

// Attempt performs one node resume. attempt is one-based. Return ErrUnsupported for an old node, and a failure no later
// attempt can change through Final.
type Attempt func(context.Context, int) error

// Terminal receives a newly exhausted episode so the adapter can alert the supervisor once.
type Terminal func(State, error)

// park is what this process knows of one session's wait.
type park struct {
	// generation names the wait, with the ":retryN" of the wake that follows a failed recovery.
	generation string
	// paused: a pause was sent here, so a later send owes the wake's terminal check (KnownPark).
	paused bool
	// resumed: a recovery for this wait finished here and no pause was sent since (Resumed).
	resumed bool
}

// Book serializes sessions and retains park generations and storeless test state.
type Book struct {
	mu     sync.Mutex
	locks  map[string]*sync.Mutex
	parks  map[string]park
	memory map[string]State
	sweep  bool
}

func key(k Key) string { return string(k.Machine) + "\x00" + string(k.Session) }

// Lock serializes recovery and delivery for one Agent.
func (b *Book) Lock(k Key) func() {
	id := key(k)
	b.mu.Lock()
	if b.locks == nil {
		b.locks = map[string]*sync.Mutex{}
	}
	mu := b.locks[id]
	if mu == nil {
		mu = &sync.Mutex{}
		b.locks[id] = mu
	}
	b.mu.Unlock()
	mu.Lock()
	return mu.Unlock
}

// StartSweep prevents overlapping durable recovery scans in this manager.
func (b *Book) StartSweep() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.sweep {
		return false
	}
	b.sweep = true
	return true
}

// EndSweep releases the scan guard.
func (b *Book) EndSweep() {
	b.mu.Lock()
	b.sweep = false
	b.mu.Unlock()
}

// splitGeneration is the wait a generation names and its ":retryN" count, 0 without one. The "wake:" namespace of a
// resume is not part of the name.
func splitGeneration(generation string) (wait string, retry int) {
	generation = strings.TrimPrefix(generation, "wake:")
	if i := strings.LastIndex(generation, ":retry"); i >= 0 {
		if n, err := strconv.ParseUint(generation[i+len(":retry"):], 10, 31); err == nil {
			return generation[:i], int(n)
		}
	}
	return generation, 0
}

// WaitOf reduces a resume generation to the bare wait generation a pause carries, so every retry of a wake names the
// same wait.
func WaitOf(generation string) string {
	wait, _ := splitGeneration(generation)
	return wait
}

func (b *Book) change(k Key, f func(*park)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.parks == nil {
		b.parks = map[string]park{}
	}
	p := b.parks[key(k)]
	f(&p)
	b.parks[key(k)] = p
}

// observe names the wait the session is in. The same wait keeps its retry count and its outcome.
func (p *park) observe(generation string) {
	if WaitOf(p.generation) != WaitOf(generation) {
		p.generation, p.resumed = generation, false
	}
}

// ObserveWait records the wait a session is in now, "" when it is in none, without claiming a pause was sent for it:
// a wake that ends the wait is named after it even when this process never paused the goal.
func (b *Book) ObserveWait(k Key, generation string) {
	if generation != "" {
		b.change(k, func(p *park) { p.observe(generation) })
	}
}

// RememberPark ties later wake attempts to the wait a pause is sent for.
func (b *Book) RememberPark(k Key, generation string) {
	b.change(k, func(p *park) {
		p.observe(generation)
		p.paused, p.resumed = true, false
	})
}

// ParkGeneration returns the latest observed wait generation.
func (b *Book) ParkGeneration(k Key) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.parks[key(k)].generation
}

// Resumed reports whether this process finished a recovery for the wait generation names and has sent no pause since.
// Only then does the stored record of that episode still say what the goal is: a record from before a restart, or from
// before the goal was paused again, does not.
func (b *Book) Resumed(k Key, generation string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	p := b.parks[key(k)]
	return p.resumed && WaitOf(p.generation) == WaitOf(generation)
}

// finished records a recovery that ended without an error.
func (b *Book) finished(k Key, generation string) {
	b.change(k, func(p *park) {
		if p.generation == "" {
			p.generation = strings.TrimPrefix(generation, "wake:")
		}
		p.resumed = p.resumed || WaitOf(p.generation) == WaitOf(generation)
	})
}

// KnownPark reports whether this process sent a pause for the session.
func (b *Book) KnownPark(k Key) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.parks[key(k)].paused
}

// Required decides whether a send belongs to a wake episode.
func Required(waiting, knownPark, goalPaused bool) bool {
	return waiting || knownPark || goalPaused
}

func memoryKey(k Key, generation string) string { return key(k) + "\x00" + generation }

func (b *Book) loadMemory(k Key, generation string) State {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.memory == nil {
		return State{}
	}
	return b.memory[memoryKey(k, generation)]
}

func (b *Book) saveMemory(state State) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.memory == nil {
		b.memory = map[string]State{}
	}
	k := Key{Machine: state.MachineID, Session: state.SessionID}
	b.memory[memoryKey(k, state.Generation)] = state
}

func (b *Book) load(ctx context.Context, store Store, k Key, generation string) (State, error) {
	if store == nil {
		state := b.loadMemory(k, generation)
		state.MachineID, state.SessionID, state.Generation = k.Machine, k.Session, generation
		return state, nil
	}
	row, ok, err := store.GetCodexWakeRecovery(ctx, string(k.Machine), string(k.Session))
	if err != nil {
		return State{}, fmt.Errorf("load Codex wake recovery: %w", err)
	}
	if !ok || row.Generation != generation {
		return State{MachineID: k.Machine, SessionID: k.Session, Generation: generation}, nil
	}
	return row, nil
}

func (b *Book) save(ctx context.Context, store Store, state State) error {
	state.UpdatedAt = time.Now().UTC()
	if state.NextAttemptAt.IsZero() {
		state.NextAttemptAt = state.UpdatedAt
	}
	if store == nil {
		b.saveMemory(state)
		return nil
	}
	if err := store.PutCodexWakeRecovery(ctx, state); err != nil {
		return fmt.Errorf("persist Codex wake recovery: %w", err)
	}
	return nil
}

// Generation names the recovery episode of a wake. wait is the session's current wait generation, "" when it is in
// none or the caller cannot tell; then the wait observed last names it, which is the one that just ended. The stored
// row adds only what memory lost in a restart: the retry count of the same wait, or, with no wait known at all, an
// episode that is still unresolved. A row of another wait, and a finished one nobody can tie to this wake, name
// nothing: a fence armed under such a name would not cover the pause it is there to hold back.
func (b *Book) Generation(ctx context.Context, store Store, k Key, wait string) (string, error) {
	b.ObserveWait(k, wait)
	known := b.ParkGeneration(k)
	var row State
	if store != nil {
		var err error
		if row, _, err = store.GetCodexWakeRecovery(ctx, string(k.Machine), string(k.Session)); err != nil {
			return "", fmt.Errorf("load Codex wake generation: %w", err)
		}
	}
	if known == "" {
		if row.Generation != "" && unresolved(row) {
			return row.Generation, nil
		}
		return "wake:manual", nil
	}
	current, retry := splitGeneration(known)
	if stored, storedRetry := splitGeneration(row.Generation); stored == current && storedRetry > retry {
		return row.Generation, nil
	}
	return "wake:" + known, nil
}

func unresolved(row State) bool { return !row.Done || row.LastError != "" }

// Known reports a park observed here or an unresolved/failed durable episode. A successful historical row alone
// must not route unrelated later Codex sends through the terminal recovery check.
func (b *Book) Known(ctx context.Context, store Store, k Key) (bool, error) {
	if b.KnownPark(k) {
		return true, nil
	}
	if store == nil {
		return false, nil
	}
	row, ok, err := store.GetCodexWakeRecovery(ctx, string(k.Machine), string(k.Session))
	if err != nil || !ok {
		return false, err
	}
	return unresolved(row), nil
}

// RetryGeneration gives a later explicit wake a fresh budget only after terminal failure. The current successful or
// unfinished episode stays stable. wait is the session's current wait (Generation). It takes the session lock and is
// safe to call before Recover.
func (b *Book) RetryGeneration(ctx context.Context, store Store, k Key, wait string) (string, error) {
	unlock := b.Lock(k)
	defer unlock()
	generation, err := b.Generation(ctx, store, k, wait)
	if err != nil {
		return "", err
	}
	state, err := b.load(ctx, store, k, generation)
	if err != nil {
		return "", err
	}
	if !state.Done || state.LastError == "" {
		return generation, nil
	}
	base, retry := splitGeneration(generation)
	next := base + ":retry" + strconv.Itoa(max(retry+1, 2))
	b.change(k, func(p *park) { *p = park{generation: next, paused: true} })
	return "wake:" + next, nil
}

// TerminalError describes an exhausted episode.
func TerminalError(state State) error {
	if state.LastError == "" {
		return fmt.Errorf("Codex goal resume failed after %d attempts", MaxAttempts)
	}
	return errors.New(string(state.LastError))
}

// Recover runs the remaining attempts for one wake episode and returns its terminal result. Every attempt is
// persisted before its RPC, so a later manager continues the same budget after cancellation or restart. A Final
// failure ends the episode at the attempt that returned it.
func (b *Book) Recover(ctx context.Context, store Store, k Key, generation string, wait time.Duration, attempt Attempt) (Result, error) {
	return b.RecoverLive(ctx, store, k, generation, wait, false, attempt)
}

// RecoverLive is Recover for a wake that is about to be delivered. With live set, an episode that already finished
// without an error runs one fresh budget instead of answering from its record: a goal can be paused again after a
// confirmed resume, and only the node's live read can tell (#33849). A failed or unfinished episode keeps its
// budget and its terminal answer either way.
func (b *Book) RecoverLive(ctx context.Context, store Store, k Key, generation string, wait time.Duration, live bool, attempt Attempt) (Result, error) {
	unlock := b.Lock(k)
	defer unlock()
	for {
		state, err := b.load(ctx, store, k, generation)
		if err != nil {
			return Result{}, err
		}
		if live && state.Done && state.LastError == "" {
			state.Attempts, state.Done, state.Alerted = 0, false, false
		}
		if state.Done {
			return Result{State: state, Alert: state.LastError != "" && !state.Alerted}, terminalResult(state)
		}
		if state.Attempts >= MaxAttempts {
			state.Done = true
			if state.LastError == "" {
				state.LastError = assistantwire.GoalSyncError(fmt.Sprintf("Codex goal resume failed after %d attempts", MaxAttempts))
			}
			if err := b.save(ctx, store, state); err != nil {
				return Result{}, err
			}
			return Result{State: state, Alert: !state.Alerted}, terminalResult(state)
		}
		if state.Attempts > 0 && state.NextAttemptAt.After(time.Now()) {
			timer := time.NewTimer(time.Until(state.NextAttemptAt))
			select {
			case <-ctx.Done():
				timer.Stop()
				return Result{State: state}, ctx.Err()
			case <-timer.C:
			}
		}
		state.Attempts++
		now := time.Now().UTC()
		state.NextAttemptAt = now.Add(wait)
		if err := b.save(ctx, store, state); err != nil {
			return Result{}, err
		}
		callErr := attempt(ctx, state.Attempts)
		switch {
		case errors.Is(callErr, ErrUnsupported):
			state.Done, state.LastError, state.Alerted = true, "", true
		case callErr == nil:
			state.Done, state.LastError, state.Alerted = true, "", true
		default:
			state.LastError = assistantwire.GoalSyncError(callErr.Error())
			if state.Attempts >= MaxAttempts || errors.Is(callErr, ErrFinal) {
				state.Done = true
			}
		}
		if err := b.save(ctx, store, state); err != nil {
			return Result{}, err
		}
		if callErr == nil || errors.Is(callErr, ErrUnsupported) {
			b.finished(k, generation)
			return Result{State: state}, nil
		}
		if state.Done {
			return Result{State: state, Alert: !state.Alerted}, terminalResult(state)
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return Result{State: state}, ctx.Err()
		case <-timer.C:
		}
	}
}

func terminalResult(state State) error {
	if state.LastError == "" {
		return nil
	}
	return fmt.Errorf("%w after %d attempts: %s", errors.New("the paused Codex goal could not be resumed"), state.Attempts, state.LastError)
}

// MarkAlerted persists the alert marker only if a newer wake episode has not replaced this row.
func (b *Book) MarkAlerted(ctx context.Context, store Store, state State) error {
	k := Key{Machine: state.MachineID, Session: state.SessionID}
	unlock := b.Lock(k)
	defer unlock()
	current, err := b.load(ctx, store, k, state.Generation)
	if err != nil || current.Generation != state.Generation || current.Attempts != state.Attempts || !current.Done {
		return err
	}
	current.Alerted = true
	return b.save(ctx, store, current)
}

// Due returns unfinished rows for the restart/background scanner.
func (b *Book) Due(ctx context.Context, store Store, now time.Time) ([]State, error) {
	if store == nil {
		return nil, nil
	}
	return store.DueCodexWakeRecoveries(ctx, now, 20)
}
