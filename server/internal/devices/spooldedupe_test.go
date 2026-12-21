package devices

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestSpoolRepeatsAreDropped(t *testing.T) {
	var s spoolSeen
	if s.repeat(json.RawMessage(`{"event":"Stop"}`)) || s.repeat(json.RawMessage(`{"event":"Stop"}`)) {
		t.Fatal("an event without spool_id is never a repeat")
	}
	if s.repeat(json.RawMessage(`{"spool_id":"a"}`)) {
		t.Fatal("the first time is not a repeat")
	}
	if !s.repeat(json.RawMessage(`{"spool_id":"a"}`)) {
		t.Fatal("the second time is")
	}
	for i := range spoolSeenMost {
		s.repeat(json.RawMessage(fmt.Sprintf(`{"spool_id":"x%d"}`, i)))
	}
	if s.repeat(json.RawMessage(`{"spool_id":"a"}`)) || len(s.order) > spoolSeenMost {
		t.Fatalf("bounded: %d remembered, the oldest forgotten", len(s.order))
	}
}

func TestMachineDropsAReplayedNotifyTwice(t *testing.T) {
	d := newTestDevices(t)
	m := newMachine(d, MachineConfig{ID: "box", Name: "Box", Kind: "ssh", SSHHost: "box.invalid"})
	params := json.RawMessage(`{"title":"t","spool_id":"s1"}`)
	forwarded := 0
	fail := true
	d.opts.Hub.(*fakeHost).request = func(context.Context, devicewire.NodeCall) (json.RawMessage, error) {
		forwarded++
		if fail {
			return nil, errors.New("hub busy")
		}
		return json.RawMessage(`{"sent":true}`), nil
	}
	if _, err := m.onRequest(t.Context(), "notify", params); err == nil {
		t.Fatal("the hub's failure is the node's")
	}
	fail = false
	if _, err := m.onRequest(t.Context(), "notify", params); err != nil || forwarded != 2 {
		t.Fatalf("a replay after a failed one goes on: %v, forwarded %d", err, forwarded)
	}
	out, err := m.onRequest(t.Context(), "notify", params)
	if r, _ := out.(map[string]any); err != nil || r["duplicate"] != true || forwarded != 2 {
		t.Fatalf("the repeat: %v %v, forwarded %d", out, err, forwarded)
	}
}

// A replayed notification the manager cannot hand to the hub because it has no connection to it (or the link was
// down before the call went out) is answered hub_away, which the node keeps without counting a try; the hub's own
// refusal goes back as it is. One whose link dropped after it went out may have been pushed: it is taken for sent, so
// a try again is a repeat, never a second push.
func TestReplayedNotifyWhileTheHubIsAway(t *testing.T) {
	d := newTestDevices(t)
	m := newMachine(d, MachineConfig{ID: "box", Name: "Box", Kind: "ssh", SSHHost: "box.invalid"})
	up := false
	d.opts.Connected = func() bool { return up }
	fail := errors.New("not connected to the hub")
	forwarded := 0
	d.opts.Hub.(*fakeHost).request = func(context.Context, devicewire.NodeCall) (json.RawMessage, error) {
		forwarded++
		if fail != nil {
			return nil, fail
		}
		return json.RawMessage(`{"sent":true}`), nil
	}
	send := func(id string) (map[string]any, string, error) {
		t.Helper()
		out, err := m.onRequest(t.Context(), "notify", json.RawMessage(`{"title":"t","spool_id":"`+id+`"}`))
		var rerr *rpc.Error
		if errors.As(err, &rerr) {
			return nil, rerr.Code, err
		}
		r, ok := out.(map[string]any) // a repeat's own answer; the hub's comes as it sent it
		if raw, isRaw := out.(json.RawMessage); isRaw && !ok {
			_ = json.Unmarshal(raw, &r)
		}
		return r, "", err
	}
	if _, c, err := send("s1"); err == nil || c != nodeproto.ErrHubAway {
		t.Fatalf("hub away: %v, code %q", err, c)
	}
	up = true
	fail = fmt.Errorf("the link is down: %w", rpc.ErrClosed) // refused before it went out
	if _, c, _ := send("s2"); c != nodeproto.ErrHubAway {
		t.Fatalf("not sent before the link dropped: code %q", c)
	}
	fail = errors.New("notification is too large") // the hub's refusal
	if _, c, err := send("s3"); err == nil || c != "" {
		t.Fatalf("the hub's refusal: %v, code %q, want it as it is", err, c)
	}
	fail = nil
	if r, _, err := send("s1"); err != nil || r["sent"] != true || r["duplicate"] == true {
		t.Fatalf("a try after hub_away goes to the hub: %v %v", r, err)
	}

	fail = fmt.Errorf("the link dropped: %w", rpc.ErrDropped) // it went out: the hub may have pushed it
	if _, c, err := send("s4"); err == nil || c == nodeproto.ErrHubAway {
		t.Fatalf("dropped after it went out: %v, code %q, want an error that is not hub_away", err, c)
	}
	fail = nil
	before := forwarded
	if r, _, err := send("s4"); err != nil || r["duplicate"] != true || forwarded != before {
		t.Fatalf("a try after a drop: %v %v (forwarded %d more), want a repeat, not a second push", r, err, forwarded-before)
	}
}

func TestSpoolNotifyInFlight(t *testing.T) {
	var s spoolSeen
	if dup, busy := s.begin("a"); dup || busy {
		t.Fatal("first")
	}
	if dup, busy := s.begin("a"); dup || !busy {
		t.Fatal("a second try while the first is with the hub is busy, not sent")
	}
	s.end("a", false)
	if dup, busy := s.begin("a"); dup || busy {
		t.Fatal("after a failed try it goes again")
	}
	s.end("a", true)
	if dup, _ := s.begin("a"); !dup {
		t.Fatal("after it went, a repeat")
	}
}

type fakeSpoolDedupeStore struct {
	mu          sync.Mutex
	rows        map[string]time.Time
	listCalls   int
	hasCalls    int
	recordCalls int
	listErr     error
	hasErr      error
	recordErr   error
}

func (f *fakeSpoolDedupeStore) Setting(context.Context, string, any) (bool, error) { return false, nil }
func (f *fakeSpoolDedupeStore) PutSetting(context.Context, string, any) error      { return nil }
func (f *fakeSpoolDedupeStore) TakeSetting(context.Context, string, any) (bool, error) {
	return false, nil
}

func (f *fakeSpoolDedupeStore) HasActiveNodeSpoolDedupe(_ context.Context, machine, spoolKey, category string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hasCalls++
	if f.hasErr != nil {
		return false, f.hasErr
	}
	exp, ok := f.rows[machine+"\t"+category+"\t"+spoolKey]
	return ok && time.Now().Before(exp), nil
}

func (f *fakeSpoolDedupeStore) ListActiveNodeSpoolDedupe(_ context.Context, machine string, limit int) ([]db.NodeSpoolDedupeEntry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listCalls++
	if f.listErr != nil {
		return nil, f.listErr
	}
	now := time.Now()
	var out []db.NodeSpoolDedupeEntry
	for k, exp := range f.rows {
		if !now.Before(exp) {
			continue
		}
		var m, cat, id string
		if _, err := fmt.Sscanf(k, "%s\t%s\t%s", &m, &cat, &id); err != nil || m != machine {
			continue
		}
		out = append(out, db.NodeSpoolDedupeEntry{
			Machine: m, SpoolKey: id, Category: cat, Remaining: time.Until(exp), ExpiresAt: exp,
		})
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (f *fakeSpoolDedupeStore) RecordNodeSpoolDedupe(_ context.Context, machine, spoolKey, category string, ttl time.Duration) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.recordCalls++
	if f.recordErr != nil {
		return false, f.recordErr
	}
	if f.rows == nil {
		f.rows = map[string]time.Time{}
	}
	k := machine + "\t" + category + "\t" + spoolKey
	now := time.Now()
	if exp, ok := f.rows[k]; ok && now.Before(exp) {
		return true, nil
	}
	f.rows[k] = now.Add(ttl)
	return false, nil
}

func TestSpoolDedupePersistenceReadOnlyHydrateZeroDBAndStaleLease(t *testing.T) {
	st := &fakeSpoolDedupeStore{}
	var staleCalls atomic.Int32
	d1 := newTestDevices(t)
	d1.opts.Store = st
	d1.opts.OnStaleManagerEpoch = func() { staleCalls.Add(1) }
	forwardedNotifies := 0
	d1.opts.Hub.(*fakeHost).request = func(context.Context, devicewire.NodeCall) (json.RawMessage, error) {
		forwardedNotifies++
		return json.RawMessage(`{"sent":true}`), nil
	}
	forwardedHooks := 0
	d1.opts.OnEvent = func(_, event string, _ json.RawMessage) bool {
		if event == "hook.event" {
			forwardedHooks++
		}
		return true
	}
	m1 := newMachine(d1, MachineConfig{ID: "box", Name: "Box", Kind: "ssh", SSHHost: "box.invalid"})

	// 1) Zero-DB fast path: live hook.event and live notify without spool_id perform ZERO DB calls.
	m1.onEvent("hook.event", json.RawMessage(`{"event":"Stop"}`))
	if _, err := m1.onRequest(t.Context(), "notify", json.RawMessage(`{"title":"live"}`)); err != nil {
		t.Fatalf("live notify: %v", err)
	}
	if st.listCalls != 0 || st.recordCalls != 0 {
		t.Fatalf("live traffic touched DB: list=%d record=%d", st.listCalls, st.recordCalls)
	}
	if forwardedHooks != 1 || forwardedNotifies != 1 {
		t.Fatalf("live counts: hooks=%d notifies=%d, want 1, 1", forwardedHooks, forwardedNotifies)
	}

	// 2) Spooled notify + spooled hook.event persist to store.
	if _, err := m1.onRequest(t.Context(), "notify", json.RawMessage(`{"title":"t","spool_id":"n1"}`)); err != nil {
		t.Fatalf("spooled notify: %v", err)
	}
	m1.onEvent("hook.event", json.RawMessage(`{"event":"Stop","spool_id":"h1"}`))
	if forwardedHooks != 2 || forwardedNotifies != 2 {
		t.Fatalf("after first replay: hooks=%d notifies=%d, want 2, 2", forwardedHooks, forwardedNotifies)
	}

	// 3) Simulate manager restart: fresh Devices + Machine sharing st.
	// First verify transient hydrate failure leaves hydrated=false so retry succeeds.
	d2 := newTestDevices(t)
	d2.opts.Store = st
	d2.opts.Hub.(*fakeHost).request = func(context.Context, devicewire.NodeCall) (json.RawMessage, error) {
		forwardedNotifies++
		return json.RawMessage(`{"sent":true}`), nil
	}
	d2.opts.OnEvent = func(_, event string, _ json.RawMessage) bool {
		if event == "hook.event" {
			forwardedHooks++
		}
		return true
	}
	m2 := newMachine(d2, MachineConfig{ID: "box", Name: "Box", Kind: "ssh", SSHHost: "box.invalid"})
	st.listErr = errors.New("db hiccup")
	m2.hydrateSpoolDedupe(t.Context())
	if m2.spooled.hydrated.Load() {
		t.Fatal("transient hydrate error must not mark hydrated=true")
	}
	// Clear error: hydrate is strictly read-only (ZERO recordCalls during hydrate).
	st.listErr = nil
	recBefore := st.recordCalls
	m2.hydrateSpoolDedupe(t.Context())
	if !m2.spooled.hydrated.Load() {
		t.Fatal("hydrate retry should mark hydrated=true")
	}
	if st.recordCalls != recBefore {
		t.Fatalf("hydrate executed writes: before=%d after=%d", recBefore, st.recordCalls)
	}
	// Replayed duplicates after restart are dropped without calling hub or DB writes.
	out, err := m2.onRequest(t.Context(), "notify", json.RawMessage(`{"title":"t","spool_id":"n1"}`))
	if r, _ := out.(map[string]any); err != nil || r["duplicate"] != true {
		t.Fatalf("post-restart notify dup = (%v, %v), want duplicate=true", out, err)
	}
	m2.onEvent("hook.event", json.RawMessage(`{"event":"Stop","spool_id":"h1"}`))
	if forwardedHooks != 2 || forwardedNotifies != 2 || st.recordCalls != recBefore {
		t.Fatalf("post-restart duplicates leaked: hooks=%d notifies=%d recordCalls=%d/%d", forwardedHooks, forwardedNotifies, st.recordCalls, recBefore)
	}

	// 4) ErrWriterLeaseLost from RecordNodeSpoolDedupe triggers OnStaleManagerEpoch and drops stale hook replay.
	st.recordErr = db.ErrWriterLeaseLost
	m1.onEvent("hook.event", json.RawMessage(`{"event":"Stop","spool_id":"h-stale"}`))
	if staleCalls.Load() != 1 || forwardedHooks != 2 {
		t.Fatalf("stale lease hook: staleCalls=%d hooks=%d, want 1 and 2", staleCalls.Load(), forwardedHooks)
	}
	// Clear recordErr and verify h-stale was NOT poisoned into memory.
	st.recordErr = nil
	m1.onEvent("hook.event", json.RawMessage(`{"event":"Stop","spool_id":"h-stale"}`))
	if forwardedHooks != 3 {
		t.Fatalf("non-committed h-stale was poisoned into memory: hooks=%d, want 3", forwardedHooks)
	}
}

func TestSpoolDedupeNotifyPointCheckTruncationAndStateLoadHydrate(t *testing.T) {
	st := &fakeSpoolDedupeStore{rows: map[string]time.Time{
		"box\tnotify\tn-persisted": time.Now().Add(time.Hour),
		"box\thook_event\th-pre":   time.Now().Add(time.Hour),
	}}
	forwardedNotifies, forwardedHooks := 0, 0
	newBox := func() *Machine {
		d := newTestDevices(t)
		d.opts.Store = st
		d.opts.Hub.(*fakeHost).request = func(context.Context, devicewire.NodeCall) (json.RawMessage, error) {
			forwardedNotifies++
			return json.RawMessage(`{"sent":true}`), nil
		}
		d.opts.OnEvent = func(_, event string, _ json.RawMessage) bool {
			if event == "hook.event" {
				forwardedHooks++
			}
			return true
		}
		return newMachine(d, MachineConfig{ID: "box", Name: "Box", Kind: "ssh", SSHHost: "box.invalid"})
	}

	// 1) Fix 2a: hydrate fails, HasActiveNodeSpoolDedupe catches persisted notify duplicate without forwarding.
	m1 := newBox()
	st.listErr = errors.New("hydrate blip")
	out, err := m1.onRequest(t.Context(), "notify", json.RawMessage(`{"title":"t","spool_id":"n-persisted"}`))
	if r, _ := out.(map[string]any); err != nil || r["duplicate"] != true || forwardedNotifies != 0 || st.hasCalls != 1 {
		t.Fatalf("unhydrated notify point-check = (%v, %v) forwarded=%d hasCalls=%d", out, err, forwardedNotifies, st.hasCalls)
	}

	// 2) Fix 2b: hydrate AND HasActive both fail -> returns retryable ErrSpoolBusy (never fail-open duplicates).
	m2 := newBox()
	st.hasErr = errors.New("db down")
	_, err = m2.onRequest(t.Context(), "notify", json.RawMessage(`{"title":"t","spool_id":"n-persisted"}`))
	var rerr *rpc.Error
	if !errors.As(err, &rerr) || rerr.Code != nodeproto.ErrSpoolBusy || forwardedNotifies != 0 {
		t.Fatalf("both hydrate+point-check fail = %v forwarded=%d, want ErrSpoolBusy & 0 forwarded", err, forwardedNotifies)
	}
	st.listErr, st.hasErr = nil, nil

	// 3) Fix 2c: hydrated + 2048 eviction sets truncated=true -> point-check still catches evicted notify in PG.
	m3 := newBox()
	m3.hydrateSpoolDedupe(t.Context())
	for i := range spoolSeenMost + 2 {
		m3.spooled.repeat(json.RawMessage(fmt.Sprintf(`{"spool_id":"evict-%d"}`, i)))
	}
	if !m3.spooled.truncated.Load() {
		t.Fatal("eviction past spoolSeenMost must set truncated=true")
	}
	hasBefore := st.hasCalls
	out, err = m3.onRequest(t.Context(), "notify", json.RawMessage(`{"title":"t","spool_id":"n-persisted"}`))
	if r, _ := out.(map[string]any); err != nil || r["duplicate"] != true || forwardedNotifies != 0 || st.hasCalls != hasBefore+1 {
		t.Fatalf("truncated notify point-check = (%v, %v) forwarded=%d hasDelta=%d", out, err, forwardedNotifies, st.hasCalls-hasBefore)
	}

	// 4) Fix 3: state.load hydrates BEFORE returning so replayed hook.event hits memory with zero RecordNodeSpoolDedupe writes.
	m4 := newBox()
	recBefore := st.recordCalls
	if _, err := m4.onRequest(t.Context(), "state.load", json.RawMessage(`{}`)); err != nil {
		t.Fatalf("state.load: %v", err)
	}
	if !m4.spooled.hydrated.Load() {
		t.Fatal("state.load must hydrate spool dedupe before unblocking replaySpool")
	}
	m4.onEvent("hook.event", json.RawMessage(`{"event":"Stop","spool_id":"h-pre"}`))
	if forwardedHooks != 0 || st.recordCalls != recBefore {
		t.Fatalf("post-state.load replay leaked or hit DB write: hooks=%d recordDelta=%d", forwardedHooks, st.recordCalls-recBefore)
	}
}

func TestSpoolDedupeRealPostgresRestartAndExpiry(t *testing.T) {
	dsn := os.Getenv(dbtest.Env)
	if dsn == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL is not set")
	}
	ctx := t.Context()
	store, err := db.Open(ctx, dsn, db.AllSets)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(store.Close)
	if err := store.TruncateForTest(ctx); err != nil {
		t.Fatalf("truncate: %v", err)
	}

	newMgrMachine := func(forwardedHooks, forwardedNotifies *int, onStale func()) *Machine {
		d := newTestDevices(t)
		d.opts.Store = store // *db.DB satisfies spoolDedupeStore automatically without changing devices.Store
		d.opts.OnStaleManagerEpoch = onStale
		d.opts.Hub.(*fakeHost).request = func(context.Context, devicewire.NodeCall) (json.RawMessage, error) {
			*forwardedNotifies++
			return json.RawMessage(`{"sent":true}`), nil
		}
		d.opts.OnEvent = func(_, event string, _ json.RawMessage) bool {
			if event == "hook.event" {
				*forwardedHooks++
			}
			return true
		}
		return newMachine(d, MachineConfig{ID: "pg-box", Name: "PG Box", Kind: "ssh", SSHHost: "pg-box.invalid"})
	}

	hooks, notifies := 0, 0
	m1 := newMgrMachine(&hooks, &notifies, nil)
	if _, err := m1.onRequest(ctx, "notify", json.RawMessage(`{"title":"pg","spool_id":"pg-n1"}`)); err != nil {
		t.Fatalf("m1 notify: %v", err)
	}
	m1.onEvent("hook.event", json.RawMessage(`{"event":"Stop","spool_id":"pg-h1"}`))
	if hooks != 1 || notifies != 1 {
		t.Fatalf("m1 counts: hooks=%d notifies=%d, want 1, 1", hooks, notifies)
	}

	// Manager restart: fresh Machine hydrates strictly read-only from Postgres and rejects duplicates.
	m2 := newMgrMachine(&hooks, &notifies, nil)
	m2.hydrateSpoolDedupe(ctx)
	out, err := m2.onRequest(ctx, "notify", json.RawMessage(`{"title":"pg","spool_id":"pg-n1"}`))
	if r, _ := out.(map[string]any); err != nil || r["duplicate"] != true {
		t.Fatalf("m2 notify dup = (%v, %v), want duplicate=true", out, err)
	}
	m2.onEvent("hook.event", json.RawMessage(`{"event":"Stop","spool_id":"pg-h1"}`))
	if hooks != 1 || notifies != 1 {
		t.Fatalf("m2 re-forwarded duplicates: hooks=%d notifies=%d", hooks, notifies)
	}

	// Expire both rows via PG clock_timestamp() and verify fresh manager hydrates read-only & re-accepts cleanly.
	if err := store.Transaction(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE node_spool_dedupe SET expires_at = clock_timestamp() - interval '1 second' WHERE machine_id = $1`, "pg-box")
		return err
	}); err != nil {
		t.Fatalf("expire pg-box rows: %v", err)
	}
	m3 := newMgrMachine(&hooks, &notifies, nil)
	m3.hydrateSpoolDedupe(ctx)
	// W5-1 Hook #9: expired rows remain untouched by read-only hydrate before any write.
	var rowCount int
	if err := store.QueryRow(ctx, `SELECT count(*) FROM node_spool_dedupe WHERE machine_id = $1`, "pg-box").Scan(&rowCount); err != nil {
		t.Fatalf("count rows after hydrate: %v", err)
	}
	if rowCount != 2 {
		t.Fatalf("read-only hydrate deleted expired rows: count=%d, want 2", rowCount)
	}
	if out, err := m3.onRequest(ctx, "notify", json.RawMessage(`{"title":"pg","spool_id":"pg-n1"}`)); err != nil {
		t.Fatalf("m3 re-accept expired notify: %v", err)
	} else if r, _ := out.(map[string]any); r["duplicate"] == true {
		t.Fatalf("m3 treated expired notify as duplicate: %v", out)
	}
	m3.onEvent("hook.event", json.RawMessage(`{"event":"Stop","spool_id":"pg-h1"}`))
	if hooks != 2 || notifies != 2 {
		t.Fatalf("m3 re-accept counts: hooks=%d notifies=%d, want 2, 2", hooks, notifies)
	}

	// Enforce-mode stale writer lease notifies OnStaleManagerEpoch.
	l1, err := store.AcquireManagerWriterLease(ctx, "mgr-1", 10*time.Second)
	if err != nil || l1 == nil {
		t.Fatalf("acquire lease: %v %v", l1, err)
	}
	store.SetWriterLease(l1)
	store.SetWriterFenceMode(db.WriterFenceModeEnforce)
	store2, err := db.Open(ctx, dsn, db.AllSets)
	if err != nil {
		t.Fatalf("open db2: %v", err)
	}
	t.Cleanup(store2.Close)
	if _, err := store2.TakeoverManagerWriterLease(ctx, "mgr-2", 10*time.Second); err != nil {
		t.Fatalf("takeover lease: %v", err)
	}
	var staleCount atomic.Int32
	mStale := newMgrMachine(&hooks, &notifies, func() { staleCount.Add(1) })
	mStale.onEvent("hook.event", json.RawMessage(`{"event":"Stop","spool_id":"pg-stale"}`))
	if staleCount.Load() != 1 || hooks != 2 {
		t.Fatalf("stale manager lease: staleCount=%d hooks=%d, want 1 and 2", staleCount.Load(), hooks)
	}
}
