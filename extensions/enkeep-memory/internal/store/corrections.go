package store

// corrections.jsonl is the append-only correction/tombstone event log.
// It is the authoritative event file, not a projection:
// state rebuilds and re-runs replay it. This file owns only durable I/O and
// locking; the event type, validation and JSONL codec live in internal/settle
// (which imports only internal/entry, so store -> settle is acyclic).

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
)

// CorrectionsFile is the fixed file name inside the state directory.
const CorrectionsFile = "corrections.jsonl"

// correctionsLocks serializes appends within one process per absolute state
// directory. The in-process mutex is the primary lock; an advisory flock on the
// file additionally coordinates any second process (the extension normally runs
// one process per hub).
var (
	correctionsLocksMu             sync.Mutex
	correctionsLocks               = map[string]*sync.Mutex{}
	correctionsProcessLocksEnabled = true
)

func correctionsLockFor(dir string) *sync.Mutex {
	if !correctionsProcessLocksEnabled {
		// Tests use this to model two OS processes; flock remains the only lock.
		return &sync.Mutex{}
	}
	correctionsLocksMu.Lock()
	defer correctionsLocksMu.Unlock()
	mu, ok := correctionsLocks[dir]
	if !ok {
		mu = &sync.Mutex{}
		correctionsLocks[dir] = mu
	}
	return mu
}

// CorrectionsPath returns the corrections.jsonl path for a state directory.
func CorrectionsPath(dir string) string {
	return filepath.Join(dir, CorrectionsFile)
}

// AppendCorrection validates and atomically appends one correction event. The
// file is created with 0600 permissions (and an existing file is tightened to
// 0600); each event is one compact JSON line followed by '\n' via the settle
// codec, so repeated encoding of the same event is byte-identical.
func AppendCorrection(dir string, ev settle.CorrectionEvent) error {
	n, err := AppendCorrectionEvents(dir, []settle.CorrectionEvent{ev})
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("store: append correction wrote %d events", n)
	}
	return nil
}

// AppendCorrectionEvents validates every event first (nothing is written when
// any event is invalid), then appends all lines under one lock and one file
// handle. It returns the number of events written.
func AppendCorrectionEvents(dir string, evs []settle.CorrectionEvent) (int, error) {
	if len(evs) == 0 {
		return 0, nil
	}
	if dir == "" {
		return 0, errors.New("store: corrections directory is empty")
	}
	for i, ev := range evs {
		if reason := settle.ValidateCorrection(ev); reason != "" {
			return 0, fmt.Errorf("store: correction event %d invalid: %s", i, reason)
		}
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return 0, fmt.Errorf("store: resolve corrections dir %q: %w", dir, err)
	}
	mu := correctionsLockFor(abs)
	mu.Lock()
	defer mu.Unlock()

	if err := os.MkdirAll(abs, 0o700); err != nil {
		return 0, fmt.Errorf("store: create corrections dir %q: %w", abs, err)
	}
	path := CorrectionsPath(abs)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return 0, fmt.Errorf("store: open %s for append: %w", CorrectionsFile, err)
	}
	// Enforce the locked 0600 permission even when the file pre-existed with
	// broader bits (the state directory is user-private).
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return 0, fmt.Errorf("store: chmod %s: %w", CorrectionsFile, err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		_ = f.Close()
		return 0, fmt.Errorf("store: lock %s: %w", CorrectionsFile, err)
	}
	defer func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}()

	written := 0
	for _, ev := range evs {
		if err := settle.EncodeCorrection(f, ev); err != nil {
			return written, err
		}
		written++
	}
	// Flush to the OS before releasing the lock; Close also flushes.
	if err := f.Sync(); err != nil {
		return written, fmt.Errorf("store: sync %s: %w", CorrectionsFile, err)
	}
	return written, nil
}

// LoadCorrections loads the event log in append order. A missing file returns
// an empty slice and zero issues without error; malformed or invalid lines are
// skipped and counted (the tolerant decoder never panics).
func LoadCorrections(dir string) (events []settle.CorrectionEvent, issueCount int, err error) {
	events, issues, err := LoadCorrectionIssues(dir)
	if err != nil {
		return nil, 0, err
	}
	return events, len(issues), nil
}

// LoadCorrectionIssues is the full tolerant read: valid events in file order
// plus one DecodeIssue per blank-adjacent malformed/invalid line.
func LoadCorrectionIssues(dir string) ([]settle.CorrectionEvent, []settle.DecodeIssue, error) {
	path := CorrectionsPath(dir)
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []settle.CorrectionEvent{}, []settle.DecodeIssue{}, nil
		}
		return nil, nil, fmt.Errorf("store: open %s: %w", CorrectionsFile, err)
	}
	defer f.Close()
	events, issues := settle.DecodeCorrections(f)
	if events == nil {
		events = []settle.CorrectionEvent{}
	}
	if issues == nil {
		issues = []settle.DecodeIssue{}
	}
	return events, issues, nil
}
