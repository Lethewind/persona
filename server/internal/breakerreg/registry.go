// Package breakerreg provides a lightweight read-only registry for aggregating snapshots from existing circuit breakers.
//
//persona:layer library
package breakerreg

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

// DefaultMaxActive bounds non-closed breaker entries emitted by SummarizeClosed for a single breaker family.
const DefaultMaxActive = 64

// State is the closed severity-ordered health state of a circuit breaker.
type State struct{ name string }

var (
	StateClosed      = State{"closed"}
	StateDegraded    = State{"degraded"}
	StateHalfOpen    = State{"half_open"}
	StatePaused      = State{"paused"}
	StateQuarantined = State{"quarantined"}
	StateOpen        = State{"open"}
	stateSeverity    = map[string]int{"degraded": 1, "half_open": 2, "paused": 3, "quarantined": 4, "open": 5}
)

func (s State) String() string               { return cmp.Or(s.name, StateClosed.name) }
func (s State) IsClosed() bool               { return s.name == "" || s == StateClosed }
func (s State) Severity() int                { return stateSeverity[s.name] }
func (s State) MarshalJSON() ([]byte, error) { return json.Marshal(s.String()) }

// SeverityOf returns the ordering severity for a wire state string.
func SeverityOf(state string) int { return stateSeverity[state] }

// Snapshot is one read-only point-in-time breaker entry. All fields are unexported to satisfy library domain rules.
type Snapshot struct {
	name, scope, reason string
	state               State
	since               time.Time
}

// NewSnapshot constructs a normalized breaker snapshot.
func NewSnapshot(name, scope string, state State, since time.Time, reason string) Snapshot {
	if state.name == "" {
		state = StateClosed
	}
	if !since.IsZero() {
		since = since.UTC()
	}
	return Snapshot{name: name, scope: scope, state: state, since: since, reason: reason}
}

func (s Snapshot) Name() string     { return s.name }
func (s Snapshot) Scope() string    { return s.scope }
func (s Snapshot) State() State     { return s.state }
func (s Snapshot) Since() time.Time { return s.since }
func (s Snapshot) Reason() string   { return s.reason }

type snapshotWire struct {
	Name   string    `json:"name"`
	Scope  string    `json:"scope,omitempty"`
	State  State     `json:"state"`
	Since  time.Time `json:"since,omitzero"`
	Reason string    `json:"reason,omitempty"`
}

func (s Snapshot) MarshalJSON() ([]byte, error) {
	return json.Marshal(snapshotWire{s.name, s.scope, s.state, s.since, s.reason})
}

// Probe collects read-only breaker snapshots from one existing circuit breaker without mutating state or doing DB I/O.
type Probe func(now time.Time) []Snapshot

type probeEntry struct {
	id    uint64
	name  string
	probe Probe
}

// Registry aggregates read-only Probe callbacks safely across goroutines.
type Registry struct {
	mu      sync.RWMutex
	nextID  uint64
	entries []probeEntry
}

// Register adds probe to r and returns an idempotent unregister function.
func (r *Registry) Register(probe Probe) func() {
	return r.RegisterNamed("", probe)
}

// RegisterNamed adds probe under name, replacing any prior registration with the same non-empty name,
// and returns an idempotent unregister function.
func (r *Registry) RegisterNamed(name string, probe Probe) func() {
	if r == nil || probe == nil {
		return func() {}
	}
	r.mu.Lock()
	r.nextID++
	id := r.nextID
	if name != "" {
		r.entries = slices.DeleteFunc(r.entries, func(e probeEntry) bool { return e.name == name })
	}
	r.entries = append(r.entries, probeEntry{id: id, name: name, probe: probe})
	r.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			r.mu.Lock()
			r.entries = slices.DeleteFunc(r.entries, func(e probeEntry) bool { return e.id == id })
			r.mu.Unlock()
		})
	}
}

// Snapshots copies registered probes under RLock, runs them outside the lock, and returns deterministically sorted entries.
func (r *Registry) Snapshots(now time.Time) []Snapshot {
	if r == nil {
		return nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	r.mu.RLock()
	entries := slices.Clone(r.entries)
	r.mu.RUnlock()
	var out []Snapshot
	for _, e := range entries {
		out = append(out, e.probe(now)...)
	}
	SortSnapshots(out)
	return out
}

// SortSnapshots orders snapshots by (severity desc, name asc, scope asc, reason asc, since asc).
func SortSnapshots(snaps []Snapshot) {
	slices.SortFunc(snaps, func(a, b Snapshot) int {
		return cmp.Or(
			cmp.Compare(b.state.Severity(), a.state.Severity()),
			strings.Compare(a.name, b.name),
			strings.Compare(a.scope, b.scope),
			strings.Compare(a.reason, b.reason),
			a.since.Compare(b.since),
		)
	})
}

// SummarizeClosed returns only non-closed snapshots (capped at capLimit), or one closed summary when all are healthy.
func SummarizeClosed(name string, active []Snapshot, capLimit int) []Snapshot {
	nonClosed := slices.DeleteFunc(slices.Clone(active), func(s Snapshot) bool { return s.state.IsClosed() })
	if len(nonClosed) == 0 {
		return []Snapshot{NewSnapshot(name, "all", StateClosed, time.Time{}, "")}
	}
	SortSnapshots(nonClosed)
	capLimit = cmp.Or(max(0, capLimit), DefaultMaxActive)
	if len(nonClosed) <= capLimit {
		return nonClosed
	}
	return append(nonClosed[:capLimit-1:capLimit-1], NewSnapshot(name, "overflow", nonClosed[capLimit-1].state, time.Time{}, fmt.Sprintf("%d more active", len(nonClosed)-(capLimit-1))))
}
