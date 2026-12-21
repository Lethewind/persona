package devices

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A resident node replays what it took while its manager was away (hooks/spool.go), each entry with a spool_id. It
// removes an entry once sent, so a repeat comes only from a node stopped between the two (or a manager restart
// mid-replay): the manager drops it.
const (
	spoolSeenMost   = 2048                         // bounds ids remembered per machine in memory (node spool <= 500)
	spoolDedupeTTL  = db.DefaultNodeSpoolDedupeTTL // 30m in-memory and Postgres TTL
	spoolRecheckCap = time.Minute                  // caps memory TTL when caching an already-seen PG hit of unknown age
)

// spoolDedupeStore persists resident-node offline spool deduplication across manager restarts (optional on Options.Store).
type spoolDedupeStore interface {
	ListActiveNodeSpoolDedupe(ctx context.Context, machine string, limit int) ([]db.NodeSpoolDedupeEntry, error)
	HasActiveNodeSpoolDedupe(ctx context.Context, machine, spoolKey, category string) (bool, error)
	RecordNodeSpoolDedupe(ctx context.Context, machine, spoolKey, category string, ttl time.Duration) (alreadySeen bool, err error)
}

type spoolOrderEntry struct {
	key       string
	expiresAt time.Time
}

type spoolSeen struct {
	mu, hydrateMu       sync.Mutex
	hydrated, truncated atomic.Bool
	ids                 map[string]time.Time
	order               []spoolOrderEntry
	inFlight            map[string]bool // notifications being handed to the hub
	ttl                 time.Duration   // zero defaults to spoolDedupeTTL (tests may shorten)
}

func spoolMemKey(category, id string) string { return category + "\x00" + id }

func (s *spoolSeen) window() time.Duration {
	if s.ttl > 0 {
		return s.ttl
	}
	return spoolDedupeTTL
}

// hydrate loads active, unexpired dedupe rows for machine into memory (strictly read-only, W5-1 Hook #9; retryable).
func (s *spoolSeen) hydrate(ctx context.Context, st spoolDedupeStore, machine string) error {
	if st == nil || machine == "" || s.hydrated.Load() {
		return nil
	}
	s.hydrateMu.Lock()
	defer s.hydrateMu.Unlock()
	if s.hydrated.Load() {
		return nil
	}
	entries, err := st.ListActiveNodeSpoolDedupe(db.Background(ctx), machine, spoolSeenMost)
	if err != nil {
		return err
	}
	if len(entries) >= spoolSeenMost {
		s.truncated.Store(true)
	}
	now := time.Now()
	s.mu.Lock()
	for i := len(entries) - 1; i >= 0; i-- {
		if e := entries[i]; e.SpoolKey != "" && e.Remaining > 0 {
			s.rememberLocked(spoolMemKey(e.Category, e.SpoolKey), now.Add(e.Remaining), now)
		}
	}
	s.mu.Unlock()
	s.hydrated.Store(true)
	return nil
}

// begin takes a replayed notification's id: false when it was handed over already (dup) or is being (busy).
func (s *spoolSeen) begin(id string) (dup, busy bool) {
	key, now := spoolMemKey(db.SpoolDedupeKindNotify, id), time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seenLocked(key, now) {
		return true, false
	}
	if s.inFlight[key] {
		return false, true
	}
	if s.inFlight == nil {
		s.inFlight = map[string]bool{}
	}
	s.inFlight[key] = true
	return false, false
}

// end is begin's notification handed over (ok: remembered) or not (tried again later).
func (s *spoolSeen) end(id string, ok bool) { s.endWithTTL(id, ok, s.window()) }

func (s *spoolSeen) endWithTTL(id string, ok bool, ttl time.Duration) {
	key, now := spoolMemKey(db.SpoolDedupeKindNotify, id), time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.inFlight, key)
	if ok { // under the same lock: a try in between finds it in flight or remembered, never neither
		s.rememberLocked(key, now.Add(ttl), now)
	}
}

// repeat says whether params carry a spool_id already seen in memory, and atomically remembers it when not.
func (s *spoolSeen) repeat(params json.RawMessage) bool {
	id := spoolID(params)
	if id == "" {
		return false
	}
	key, now := spoolMemKey(db.SpoolDedupeKindHookEvent, id), time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seenLocked(key, now) {
		return true
	}
	s.rememberLocked(key, now.Add(s.window()), now)
	return false
}

func spoolID(params json.RawMessage) string {
	var p struct {
		SpoolID string `json:"spool_id"`
	}
	_ = json.Unmarshal(params, &p)
	return p.SpoolID
}

func (s *spoolSeen) seenLocked(key string, now time.Time) bool {
	if exp, ok := s.ids[key]; ok && now.Before(exp) {
		return true
	}
	delete(s.ids, key)
	return false
}

func (s *spoolSeen) rememberLocked(key string, expiresAt, now time.Time) {
	if s.ids == nil {
		s.ids = map[string]time.Time{}
	}
	if prev, ok := s.ids[key]; ok && now.Before(prev) {
		return
	}
	s.ids[key] = expiresAt
	s.order = append(s.order, spoolOrderEntry{key: key, expiresAt: expiresAt})
	for len(s.order) > spoolSeenMost {
		oldest := s.order[0]
		s.order[0], s.order = spoolOrderEntry{}, s.order[1:]
		if cur, ok := s.ids[oldest.key]; ok && cur.Equal(oldest.expiresAt) {
			delete(s.ids, oldest.key)
			s.truncated.Store(true)
		}
	}
}

func (m *Machine) hydrateSpoolDedupe(ctx context.Context) {
	if err := m.spooled.hydrate(ctx, m.d.spoolDedupeStore(), m.cfg.ID); err != nil && ctx.Err() == nil && m.d != nil && m.d.logf != nil {
		m.d.logf("[%s] spool dedupe hydrate: %v", m.cfg.ID, err)
	}
}

func (m *Machine) observeSpoolStoreErr(err error) {
	if err == nil || m.d == nil {
		return
	}
	if errors.Is(err, db.ErrWriterLeaseLost) && m.d.opts.OnStaleManagerEpoch != nil {
		m.d.opts.OnStaleManagerEpoch()
	}
	if m.d.logf != nil {
		m.d.logf("[%s] spool dedupe store: %v", m.cfg.ID, err)
	}
}

func (m *Machine) handleSpooledNotify(ctx context.Context, id, method string, params json.RawMessage) (any, error) {
	m.hydrateSpoolDedupe(ctx)
	if dup, busy := m.spooled.begin(id); dup {
		return map[string]any{"sent": true, "duplicate": true}, nil
	} else if busy {
		return nil, &rpc.Error{Code: nodeproto.ErrSpoolBusy, Message: "this notification is still being sent"}
	}
	st := m.d.spoolDedupeStore()
	if st != nil && (!m.spooled.hydrated.Load() || m.spooled.truncated.Load()) {
		sctx, cancel := m.storeCtx()
		seen, err := st.HasActiveNodeSpoolDedupe(sctx, m.cfg.ID, id, db.SpoolDedupeKindNotify)
		cancel()
		if err != nil {
			m.observeSpoolStoreErr(err)
			m.spooled.end(id, false)
			return nil, &rpc.Error{Code: nodeproto.ErrSpoolBusy, Message: "spool dedupe store temporarily unavailable"}
		}
		if seen {
			m.spooled.endWithTTL(id, true, min(m.spooled.window(), spoolRecheckCap))
			return map[string]any{"sent": true, "duplicate": true}, nil
		}
	}
	out, err := m.passOn(ctx, method, params)
	dropped := errors.Is(err, rpc.ErrDropped)
	delivered := err == nil || dropped
	if delivered && st != nil {
		sctx, cancel := m.storeCtx()
		_, rerr := st.RecordNodeSpoolDedupe(sctx, m.cfg.ID, id, db.SpoolDedupeKindNotify, m.spooled.window())
		cancel()
		m.observeSpoolStoreErr(rerr)
	}
	m.spooled.end(id, delivered)
	if err != nil && !dropped && ctx.Err() == nil && (!m.d.busUp() || errors.Is(err, rpc.ErrClosed)) {
		return nil, &rpc.Error{Code: nodeproto.ErrHubAway, Message: "the manager cannot reach the hub now"}
	}
	return out, err
}

func (m *Machine) repeatHookEvent(params json.RawMessage) bool {
	id := spoolID(params)
	if id == "" {
		return false
	}
	st := m.d.spoolDedupeStore()
	if st == nil {
		return m.spooled.repeat(params)
	}
	m.hydrateSpoolDedupe(context.Background())
	key, now := spoolMemKey(db.SpoolDedupeKindHookEvent, id), time.Now()
	m.spooled.mu.Lock()
	hit := m.spooled.seenLocked(key, now)
	m.spooled.mu.Unlock()
	if hit {
		return true
	}
	ttl := m.spooled.window()
	sctx, cancel := m.storeCtx()
	alreadySeen, err := st.RecordNodeSpoolDedupe(sctx, m.cfg.ID, id, db.SpoolDedupeKindHookEvent, ttl)
	cancel()
	if err != nil {
		m.observeSpoolStoreErr(err)
		return errors.Is(err, db.ErrWriterLeaseLost)
	}
	if alreadySeen {
		ttl = min(ttl, spoolRecheckCap)
	}
	m.spooled.mu.Lock()
	m.spooled.rememberLocked(key, now.Add(ttl), now)
	m.spooled.mu.Unlock()
	return alreadySeen
}
