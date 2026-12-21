package execpolicy

import (
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// PolicyStore publishes complete snapshots. No RPC, process or connection is
// retained. A late fetch cannot overwrite a newer policy or an invalidation.
type PolicyStore struct {
	mu         sync.Mutex
	current    Snapshot
	tried      time.Time
	launches   Launches
	taintPivot *TaintPivotTracker
}

// TaintPivot returns the PolicyStore's lazily initialized TaintPivotTracker.
func (s *PolicyStore) TaintPivot() *TaintPivotTracker {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.taintPivot == nil {
		s.taintPivot = NewTaintPivotTracker()
	}
	return s.taintPivot
}

// Snapshot carries verification and generation with the exact rules checked.
// The zero snapshot is unknown. All references are private and immutable.
type Snapshot struct {
	cfg              proto.AssistantLark
	at               time.Time
	invalid, fetched bool
	seed             writeSeedState
	sequence         int64  // ordering of recovery writes across stores
	generation       uint64 // all policy changes, including credentials and invalidations
	writeGeneration  int64  // runtime profile generation on the existing wire
}

func (s *PolicyStore) Snapshot() Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.current
}

func (p Snapshot) Config() proto.AssistantLark { return cloneConfig(p.cfg) }
func (p Snapshot) Verified() bool              { return !p.at.IsZero() && !p.invalid }
func (p Snapshot) Invalid() bool               { return p.invalid }
func (p Snapshot) FetchedAt() time.Time        { return p.at }
func (p Snapshot) Generation() uint64          { return p.generation }
func (p Snapshot) Sequence() int64             { return p.sequence }
func (p Snapshot) Seeded() bool                { return p.seed.active }
func (p Snapshot) Boundary() (proto.AssistantWriteBoundary, int64, bool) {
	return cloneBoundary(p.cfg.WriteBoundary), p.writeGeneration, p.Verified()
}

func (s *PolicyStore) BeginRefresh(now time.Time, interval time.Duration) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if now.Sub(s.tried) < interval || now.Sub(s.current.at) < interval {
		return false
	}
	s.tried = now
	return true
}

func (s *PolicyStore) Publish(previous Snapshot, cfg proto.AssistantLark, now time.Time) (next Snapshot, profileChanged, committed bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	old := s.current
	if previous.generation != old.generation || previous.sequence != old.sequence {
		return old, false, false
	}
	profileChanged = !old.cfg.WriteBoundary.Equal(cfg.WriteBoundary) || old.invalid && !cfg.WriteBoundary.IsZero() || old.seed.active
	next = Snapshot{cfg: cloneConfig(cfg), at: now, fetched: !now.IsZero(), sequence: writeRecordSequence.Add(1), writeGeneration: old.writeGeneration, generation: old.generation}
	if profileChanged || next.writeGeneration == 0 {
		next.writeGeneration = max(old.writeGeneration+1, now.UnixMilli())
	}
	// An unchanged TTL refresh must not revoke a grant still in transit.
	if !old.Verified() || !reflect.DeepEqual(old.cfg, cfg) {
		next.generation = uint64(next.sequence)
	}
	s.current = next
	s.tried = time.Time{}
	return next, profileChanged, true
}

func (s *PolicyStore) Invalidate() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.invalidate()
}

func (s *PolicyStore) invalidate() {
	p := &s.current
	p.cfg = denyAssistantLark(p.cfg)
	p.at, s.tried = time.Time{}, time.Time{}
	p.invalid = p.fetched || !p.seed.active
	p.generation = uint64(writeRecordSequence.Add(1))
}

// Handover preserves protection and command recognition, never allow rules.
// A newer local seed takes precedence over an inherited seed.
func (s *PolicyStore) Handover(p Snapshot) {
	s.mu.Lock()
	defer s.mu.Unlock()
	seed := s.current.seed
	if seed.active && (p.seed.active || p.cfg.WriteBoundary.IsZero()) {
		p.cfg.WriteBoundary, p.seed = seed.policy, seed
	}
	p.sequence = 0
	s.current = p
	s.invalidate()
}

func cloneBoundary(b proto.AssistantWriteBoundary) proto.AssistantWriteBoundary {
	b.WritableRoots = slices.Clone(b.WritableRoots)
	return b
}

func clonePtr[T any](v *T) *T {
	if v == nil {
		return nil
	}
	c := *v
	return &c
}

func cloneRules(rules []proto.LarkRule) []proto.LarkRule {
	out := slices.Clone(rules)
	for i, r := range rules {
		if r.Body == nil {
			continue
		}
		// Rule bodies are arbitrary nested JSON from the manager.
		raw, err := json.Marshal(r.Body)
		if err != nil {
			panic(err)
		}
		out[i].Body = nil
		if err = json.Unmarshal(raw, &out[i].Body); err != nil {
			panic(err)
		}
	}
	return out
}

func cloneConfig(c proto.AssistantLark) proto.AssistantLark {
	c.WriteBoundary = cloneBoundary(c.WriteBoundary)
	c.CLI = clonePtr(c.CLI)
	c.Rules = cloneRules(c.Rules)
	c.Gates = slices.Clone(c.Gates)
	for i := range c.Gates {
		g := &c.Gates[i]
		g.Env = maps.Clone(g.Env)
		g.Secret = slices.Clone(g.Secret)
		g.AllowedEnv = slices.Clone(g.AllowedEnv)
		g.Headers = slices.Clone(g.Headers)
		g.Rules = cloneRules(g.Rules)
		g.Actions = slices.Clone(g.Actions)
		g.Tool = clonePtr(g.Tool)
		g.Auth = clonePtr(g.Auth)
	}
	c.MCPServers = slices.Clone(c.MCPServers)
	for i := range c.MCPServers {
		m := &c.MCPServers[i]
		m.Args = slices.Clone(m.Args)
		m.Requires = slices.Clone(m.Requires)
		m.Allow = slices.Clone(m.Allow)
		m.Deny = slices.Clone(m.Deny)
	}
	c.Policy.Rules = slices.Clone(c.Policy.Rules)
	for i := range c.Policy.Rules {
		r := &c.Policy.Rules[i]
		r.Executables = slices.Clone(r.Executables)
		r.Prefix = slices.Clone(r.Prefix)
		r.Modes = slices.Clone(r.Modes)
	}
	return c
}

func denyAssistantLark(cfg proto.AssistantLark) proto.AssistantLark {
	deny := []proto.LarkRule{{Method: "*", Path: "**", Action: "deny"}}
	cfg.Rules = deny
	cfg.Policy = proto.CommandGatePolicy{}
	cfg.Gates = slices.Clone(cfg.Gates)
	for i := range cfg.Gates {
		cfg.Gates[i].Rules = deny
	}
	return cfg
}
