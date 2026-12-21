package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// blockingSendHub wraps hub to pause specific assistant.send RPCs on channels (no fixed sleeps).
func blockingSendHub(hub Hub, onSend func(ctx context.Context, sessionID string)) *hubOver {
	return &hubOver{Hub: hub, deviceCall: func(ctx context.Context, p DeviceCall) (json.RawMessage, error) {
		if p.Method == DeviceAssistantSend {
			var args map[string]any
			_ = json.Unmarshal(p.Params, &args)
			sid, _ := args["session_id"].(string)
			onSend(ctx, sid)
		}
		return hub.DeviceCall(ctx, p)
	}}
}

type testWriterLeaseState struct {
	epoch     int64
	holder    string
	token     string
	expiresAt time.Time
	released  bool
}

// casTestStore wraps memStore with row-level setting revision tracking and single-writer epoch lease
// semantics matching *db.DB so concurrent writers and stale-epoch fencing can be verified deterministically.
type casTestStore struct {
	memStore
	revs  map[string]int64
	lease *testWriterLeaseState
	now   func() time.Time
	// compare and update run first in CompareSettingRevision and UpdateSetting, failing them with their error (nil: none).
	compare func(ctx context.Context, key string, rev int64, v any) error
	update  func(key string) error
}

func newCASTestStore() *casTestStore {
	return &casTestStore{revs: map[string]int64{}, now: time.Now}
}

func (s *casTestStore) currentTime() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

func (s *casTestStore) bumpLocked(key string) int64 {
	if s.revs == nil {
		s.revs = map[string]int64{}
	}
	s.revs[key]++
	return s.revs[key]
}

func (s *casTestStore) checkLeaseLocked(l *db.ManagerWriterLease) error {
	if l == nil {
		return nil
	}
	if !s.ownsLeaseLocked(l) || !s.lease.expiresAt.After(s.currentTime()) {
		return db.ErrWriterLeaseLost
	}
	return nil
}

func (s *casTestStore) ownsLeaseLocked(l *db.ManagerWriterLease) bool {
	return l != nil && s.lease != nil && !s.lease.released &&
		s.lease.holder == l.Holder && s.lease.token == l.Token && s.lease.epoch == l.Epoch
}

func (s *casTestStore) client() *casTestClient {
	return &casTestClient{casTestStore: s}
}

// casTestClient gives each simulated manager process its own bound writer lease over the shared casTestStore. It counts
// the relay queue's compare-and-set writes (relayWrites), and transientOnce fails the next one, transientAt that one (1
// is the first), with a transient error.
type casTestClient struct {
	*casTestStore
	leaseMu       sync.Mutex
	bound         *db.ManagerWriterLease
	beforeReclaim func(context.Context) error // runs first in each lease reclaim, failing it with its error (nil: none)
	relayWrites   atomic.Int32
	transientOnce atomic.Bool
	transientAt   atomic.Int32
}

func (c *casTestClient) SetWriterLease(l *db.ManagerWriterLease) {
	c.leaseMu.Lock()
	defer c.leaseMu.Unlock()
	c.bound = nil
	if l != nil {
		c.bound = new(*l)
	}
}

func (c *casTestClient) WriterLease() *db.ManagerWriterLease {
	c.leaseMu.Lock()
	defer c.leaseMu.Unlock()
	if c.bound == nil {
		return nil
	}
	return new(*c.bound)
}

func (c *casTestClient) AcquireManagerWriterLease(_ context.Context, holder string, ttl time.Duration) (*db.ManagerWriterLease, error) {
	return c.acquireLease(holder, ttl, false)
}

func (c *casTestClient) TakeoverManagerWriterLease(_ context.Context, holder string, ttl time.Duration) (*db.ManagerWriterLease, error) {
	return c.acquireLease(holder, ttl, true)
}

func (c *casTestClient) acquireLease(holder string, ttl time.Duration, force bool) (*db.ManagerWriterLease, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.currentTime()
	if !force && c.lease != nil && !c.lease.released && c.lease.expiresAt.After(now) && c.lease.holder != holder {
		return nil, nil
	}
	var nextEpoch int64 = 1
	if c.lease != nil {
		nextEpoch = c.lease.epoch + 1
	}
	tok := randomHex(16)
	exp := now.Add(ttl)
	c.lease = &testWriterLeaseState{epoch: nextEpoch, holder: holder, token: tok, expiresAt: exp}
	return &db.ManagerWriterLease{Holder: holder, Token: tok, Epoch: nextEpoch, ExpiresAt: exp}, nil
}

func (c *casTestClient) RenewManagerWriterLease(ctx context.Context, l *db.ManagerWriterLease, ttl time.Duration) error {
	return c.extendLease(ctx, l, ttl, true)
}

func (c *casTestClient) ReclaimManagerWriterLease(ctx context.Context, l *db.ManagerWriterLease, ttl time.Duration) error {
	if c.beforeReclaim != nil {
		if err := c.beforeReclaim(ctx); err != nil {
			return err
		}
	}
	return c.extendLease(ctx, l, ttl, false)
}

func (c *casTestClient) extendLease(ctx context.Context, l *db.ManagerWriterLease, ttl time.Duration, requireLive bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	now := c.currentTime()
	if !c.ownsLeaseLocked(l) || (requireLive && !c.lease.expiresAt.After(now)) {
		return db.ErrWriterLeaseLost
	}
	if ttl <= 0 {
		ttl = defaultWriterLeaseTTL
	}
	exp := now.Add(min(max(ttl, 50*time.Millisecond), 10*time.Minute))
	if !requireLive && c.lease.expiresAt.After(exp) {
		exp = c.lease.expiresAt
	}
	c.lease.expiresAt = exp
	l.ExpiresAt = exp
	c.leaseMu.Lock()
	defer c.leaseMu.Unlock()
	if c.bound != nil && c.bound.Holder == l.Holder && c.bound.Token == l.Token && c.bound.Epoch == l.Epoch {
		c.bound.ExpiresAt = exp
	}
	return nil
}

func (c *casTestClient) ReleaseManagerWriterLease(_ context.Context, l *db.ManagerWriterLease) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if l != nil && c.lease != nil && c.lease.holder == l.Holder && c.lease.token == l.Token && c.lease.epoch == l.Epoch {
		c.lease.released = true
	}
	return nil
}

func (c *casTestClient) PutSetting(_ context.Context, key string, v any) error {
	return c.putSettingWithLease(c.WriterLease(), key, v)
}

func (c *casTestClient) PutSettings(ctx context.Context, values map[string]any) error {
	return c.putSettingsWithLease(ctx, c.WriterLease(), values)
}

func (c *casTestClient) CompareSettingRevision(_ context.Context, key string, expectedRev int64, v any) (int64, bool, error) {
	if key == relayKey {
		if n := c.relayWrites.Add(1); c.transientOnce.CompareAndSwap(true, false) || c.transientAt.Load() == n {
			return 0, false, context.DeadlineExceeded
		}
	}
	return c.compareSettingRevisionWithLease(c.WriterLease(), key, expectedRev, v)
}

func (c *casTestClient) CompareSettingsRevisions(ctx context.Context, expected map[string]int64, values map[string]any) (map[string]int64, bool, error) {
	return c.compareSettingsRevisionsWithLease(ctx, c.WriterLease(), expected, values)
}

func (s *casTestStore) PutSetting(_ context.Context, key string, v any) error {
	return s.putSettingWithLease(nil, key, v)
}

func (s *casTestStore) putSettingWithLease(l *db.ManagerWriterLease, key string, v any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkLeaseLocked(l); err != nil {
		return err
	}
	if err := s.memStore.PutSetting(context.Background(), key, v); err != nil {
		return err
	}
	s.bumpLocked(key)
	return nil
}

func (s *casTestStore) PutSettings(ctx context.Context, values map[string]any) error {
	return s.putSettingsWithLease(ctx, nil, values)
}

func (s *casTestStore) putSettingsWithLease(ctx context.Context, l *db.ManagerWriterLease, values map[string]any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.checkLeaseLocked(l); err != nil {
		return err
	}
	if err := s.memStore.PutSettings(ctx, values); err != nil {
		return err
	}
	for k := range values {
		s.bumpLocked(k)
	}
	return nil
}

func (s *casTestStore) SettingWithRevision(ctx context.Context, key string, out any) (int64, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ok, err := s.memStore.Setting(ctx, key, out)
	if !ok {
		return 0, false, err
	}
	return s.revs[key], true, err
}

func (s *casTestStore) CompareSettingRevision(ctx context.Context, key string, expectedRev int64, v any) (int64, bool, error) {
	if s.compare != nil {
		if err := s.compare(ctx, key, expectedRev, v); err != nil {
			return 0, false, err
		}
	}
	return s.compareSettingRevisionWithLease(nil, key, expectedRev, v)
}

func (s *casTestStore) UpdateSetting(ctx context.Context, key string, edit func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error) {
	if s.update != nil {
		if err := s.update(key); err != nil {
			return nil, err
		}
	}
	return s.memStore.UpdateSetting(ctx, key, edit)
}

func (s *casTestStore) compareSettingRevisionWithLease(l *db.ManagerWriterLease, key string, expectedRev int64, v any) (int64, bool, error) {
	if _, err := json.Marshal(v); err != nil {
		return 0, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkLeaseLocked(l); err != nil {
		return 0, false, err
	}
	if _, write := s.Failures(); write != nil {
		return 0, false, write
	}
	if s.revs[key] != expectedRev {
		return 0, false, nil
	}
	if err := s.memStore.PutSetting(context.Background(), key, v); err != nil {
		return 0, false, err
	}
	return s.bumpLocked(key), true, nil
}

func (s *casTestStore) CompareSettingsRevisions(ctx context.Context, expected map[string]int64, values map[string]any) (map[string]int64, bool, error) {
	return s.compareSettingsRevisionsWithLease(ctx, nil, expected, values)
}

func (s *casTestStore) compareSettingsRevisionsWithLease(ctx context.Context, l *db.ManagerWriterLease, expected map[string]int64, values map[string]any) (map[string]int64, bool, error) {
	for _, v := range values {
		if _, err := json.Marshal(v); err != nil {
			return nil, false, err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	if err := s.checkLeaseLocked(l); err != nil {
		return nil, false, err
	}
	if _, write := s.Failures(); write != nil {
		return nil, false, write
	}
	for k, want := range expected {
		if want >= 0 && s.revs[k] != want {
			return nil, false, nil
		}
	}
	if err := s.memStore.PutSettings(ctx, values); err != nil {
		return nil, false, err
	}
	out := make(map[string]int64, len(values))
	for k := range values {
		out[k] = s.bumpLocked(k)
	}
	return out, true, nil
}

func TestConcurrentScheduleRunRecordersPreserveBothRuns(t *testing.T) {
	st := newCASTestStore()
	seed := []schedule.Task{
		{ID: "task-a", Title: "Alpha", Prompt: "A", Repeat: schedule.RepeatDaily, Time: "09:00", Enabled: true},
		{ID: "task-b", Title: "Beta", Prompt: "B", Repeat: schedule.RepeatDaily, Time: "10:00", Enabled: true},
	}
	if err := st.PutSetting(t.Context(), schedule.TasksKey, seed); err != nil {
		t.Fatal(err)
	}

	s1 := newServiceOn(t, readyHub(), st)
	s2 := newServiceOn(t, readyHub(), st)
	s1.schedule().LoadSchedule(t.Context())
	s2.schedule().LoadSchedule(t.Context())

	now := time.Now().UTC()
	s1.schedule().RecordRun(schedule.ScheduleRun{ID: "run-a", Kind: "routine", RefID: "task-a", Title: "Alpha", At: now, Status: schedule.RunOK})
	s2.schedule().RecordRun(schedule.ScheduleRun{ID: "run-b", Kind: "routine", RefID: "task-b", Title: "Beta", At: now.Add(time.Second), Status: schedule.RunOK})

	var stored []schedule.ScheduleRun
	if ok, err := st.Setting(t.Context(), schedule.RunsKey, &stored); err != nil || !ok {
		t.Fatalf("read stored runs: ok=%v err=%v", ok, err)
	}
	hasA := slices.ContainsFunc(stored, func(r schedule.ScheduleRun) bool { return r.ID == "run-a" })
	hasB := slices.ContainsFunc(stored, func(r schedule.ScheduleRun) bool { return r.ID == "run-b" })
	if !hasA || !hasB {
		t.Fatalf("expected both run-a and run-b to survive concurrent writes, got %+v", stored)
	}
}

func mustLoadRelay(t *testing.T, svcs ...*Service) {
	t.Helper()
	for _, s := range svcs {
		s.relays.mu.Lock()
		ok := s.relayLocked(t.Context())
		s.relays.mu.Unlock()
		if !ok {
			t.Fatal("failed to load relay")
		}
	}
}

func TestConcurrentRelayWritersPreserveIndependentQueues(t *testing.T) {
	st := newCASTestStore()
	s1, s2 := newServiceOn(t, readyHub(), st), newServiceOn(t, readyHub(), st)
	mustLoadRelay(t, s1, s2)

	now := time.Now().UTC()
	if _, err := s1.queueRelayDurable("conv-1", relayMsg{From: "src-1", Tool: "conversation_send", Text: "msg-1", At: now}); err != nil {
		t.Fatalf("s1 queueRelayDurable: %v", err)
	}
	if _, err := s2.queueRelayDurable("conv-2", relayMsg{From: "src-2", Tool: "conversation_send", Text: "msg-2", At: now}); err != nil {
		t.Fatalf("s2 queueRelayDurable: %v", err)
	}

	var stored relayState
	if ok, err := st.Setting(t.Context(), relayKey, &stored); err != nil || !ok {
		t.Fatalf("read stored relay: ok=%v err=%v", ok, err)
	}
	if len(stored.Queue["conv-1"]) != 1 || stored.Queue["conv-1"][0].Text != "msg-1" {
		t.Fatalf("writer 1 relay queue for conv-1 was clobbered: %+v", stored.Queue)
	}
	if len(stored.Queue["conv-2"]) != 1 || stored.Queue["conv-2"][0].Text != "msg-2" {
		t.Fatalf("writer 2 relay queue for conv-2 was lost: %+v", stored.Queue)
	}
}

func TestConcurrentRelayWritersSameConversationPreserveBothMessages(t *testing.T) {
	st := newCASTestStore()
	s1, s2 := newServiceOn(t, readyHub(), st), newServiceOn(t, readyHub(), st)
	mustLoadRelay(t, s1, s2)

	now := time.Now().UTC()
	if _, err := s1.queueRelayDurable("conv-shared", relayMsg{OnceID: "once-1", From: "src-1", Tool: "conversation_send", Text: "first", At: now}); err != nil {
		t.Fatalf("s1 queueRelayDurable: %v", err)
	}
	if _, err := s2.queueRelayDurable("conv-shared", relayMsg{OnceID: "once-2", From: "src-2", Tool: "conversation_send", Text: "second", At: now.Add(time.Second)}); err != nil {
		t.Fatalf("s2 queueRelayDurable: %v", err)
	}

	var stored relayState
	if ok, err := st.Setting(t.Context(), relayKey, &stored); err != nil || !ok {
		t.Fatalf("read stored relay: ok=%v err=%v", ok, err)
	}
	q := stored.Queue["conv-shared"]
	if len(q) != 2 {
		t.Fatalf("expected both messages queued to conv-shared, got %+v", q)
	}
	hasFirst := slices.ContainsFunc(q, func(m relayMsg) bool { return m.OnceID == "once-1" && m.Text == "first" })
	hasSecond := slices.ContainsFunc(q, func(m relayMsg) bool { return m.OnceID == "once-2" && m.Text == "second" })
	if !hasFirst || !hasSecond {
		t.Fatalf("missing message after same-conversation relay CAS replay: %+v", q)
	}
}

func TestWriterLeaseRenewalAfterExpiry(t *testing.T) {
	for _, tc := range []struct {
		name     string
		acquired bool
		timeout  bool
	}{
		{name: "reclaim"},
		{name: "acquired by another manager", acquired: true},
		{name: "retry after timeout", timeout: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const ttl = 150 * time.Millisecond
				base := newCASTestStore()
				var attempts atomic.Int32
				client := &casTestClient{casTestStore: base, beforeReclaim: func(ctx context.Context) error {
					if role := db.PoolRoleFromContext(ctx); role != db.PoolControl {
						t.Errorf("renewal reclaim uses %q, want control pool", role)
					}
					if attempt := attempts.Add(1); tc.timeout && attempt == 1 {
						return context.DeadlineExceeded
					}
					return nil
				}}
				lease, err := acquireManagerWriterLease(t.Context(), client, "mgr-1", ttl, 0, nil)
				if err != nil {
					t.Fatal(err)
				}
				// The database clock advanced while the manager's renewal loop was paused.
				base.now = func() time.Time { return time.Now().Add(ttl) }
				if tc.acquired {
					if next, err := base.client().AcquireManagerWriterLease(t.Context(), "mgr-2", ttl); err != nil || next == nil {
						t.Fatalf("acquire after expiry: lease=%+v err=%v", next, err)
					}
				}
				var lost atomic.Int32
				stop, _ := startWriterLeaseRenewal(db.Background(t.Context()), client, lease, ttl, func() { lost.Add(1) }, testLogf(t))
				defer stop()
				synctest.Wait()
				tick := func() {
					<-time.After(ttl / 3)
					synctest.Wait()
				} // the first round ran before startWriterLeaseRenewal returned
				if got := attempts.Load(); got != 1 {
					t.Fatalf("reclaim attempts = %d after the first renewal, want 1", got)
				}
				if tc.acquired {
					if got := lost.Load(); got != 1 {
						t.Fatalf("onLost calls after another manager acquired = %d, want 1", got)
					}
					return
				}
				if tc.timeout {
					if lost.Load() != 0 || client.WriterLease().ExpiresAt.After(base.currentTime()) {
						t.Fatal("a timed-out reclaim must leave the lease expired and allow another attempt")
					}
					tick()
				}
				reclaimed := client.WriterLease()
				if got := lost.Load(); got != 0 || !reclaimed.ExpiresAt.After(base.currentTime()) {
					t.Fatalf("lease should be live after reclaim: expires=%v onLost calls=%d", reclaimed.ExpiresAt, got)
				}
				reclaims := attempts.Load()
				tick()
				attemptCount, lostCount := attempts.Load(), lost.Load()
				if lostCount != 0 || attemptCount != reclaims || !client.WriterLease().ExpiresAt.After(reclaimed.ExpiresAt) {
					t.Fatalf("next tick should renew normally: reclaim attempts=%d onLost calls=%d", attemptCount, lostCount)
				}
			})
		})
	}
}

func TestWriterLeaseWriteErrorReclaimsBeforeStopping(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		base := newCASTestStore()
		var attempts atomic.Int32
		client := &casTestClient{casTestStore: base, beforeReclaim: func(ctx context.Context) error {
			if attempts.Add(1) == 1 {
				<-ctx.Done()
				return ctx.Err()
			}
			return nil
		}}
		lease, err := acquireManagerWriterLease(t.Context(), client, "mgr-1", defaultWriterLeaseTTL, 0, nil)
		if err != nil {
			t.Fatal(err)
		}
		s := New(Options{Hub: readyHub(), Store: func() Store { return client }, Logf: testLogf(t)})
		var lost atomic.Int32
		s.setWriterLeaseLostHandler(func() { lost.Add(1) })
		base.now = func() time.Time { return time.Now().Add(defaultWriterLeaseTTL) }

		write := func() error {
			_, err := s.queueRelayDurable("conv", relayMsg{From: "src", Tool: "conversation_send", Text: "message"})
			return err
		}
		rejectedWrite := func() {
			t.Helper()
			if err := write(); !errors.Is(err, db.ErrWriterLeaseLost) {
				t.Fatalf("fenced write error = %v, want ErrWriterLeaseLost", err)
			}
			synctest.Wait()
		}
		startedAt := time.Now()
		rejectedWrite()
		rejectedWrite()
		if got := attempts.Load(); got != 1 || !time.Now().Equal(startedAt) {
			t.Fatalf("writes should return while one reclaim is in flight, got %d attempts", got)
		}
		<-time.After(writerLeaseWriteReclaimTimeout)
		synctest.Wait()
		if got := lost.Load(); got != 0 {
			t.Fatalf("onLost calls after reclaim timed out = %d, want 0", got)
		}
		rejectedWrite()
		if got := lost.Load(); got != 0 {
			t.Fatalf("onLost calls after reclaim succeeded = %d, want 0", got)
		}
		if err := write(); err != nil {
			t.Fatalf("write after reclaim: %v", err)
		}
		if err := client.ReleaseManagerWriterLease(t.Context(), lease); err != nil {
			t.Fatal(err)
		}
		rejectedWrite()
		rejectedWrite()
		if got := lost.Load(); got != 1 {
			t.Fatalf("onLost calls after release = %d, want 1", got)
		}
	})
}

func TestWriterLeaseWriteErrorIgnoresReplacedBinding(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		resume := make(chan struct{})
		var attempted atomic.Bool
		client := &casTestClient{casTestStore: newCASTestStore(), beforeReclaim: func(ctx context.Context) error {
			attempted.Store(true)
			select {
			case <-resume:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}}
		lease, err := acquireManagerWriterLease(t.Context(), client, "mgr-1", defaultWriterLeaseTTL, 0, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := client.ReleaseManagerWriterLease(t.Context(), lease); err != nil {
			t.Fatal(err)
		}
		s := &Service{logf: testLogf(t)}
		s.setStore(func() Store { return client })
		var lost atomic.Int32
		s.setWriterLeaseLostHandler(func() { lost.Add(1) })
		writeErr := client.PutSetting(t.Context(), "test", "released")
		if !errors.Is(writeErr, db.ErrWriterLeaseLost) {
			t.Fatalf("released writer returned %v, want ErrWriterLeaseLost", writeErr)
		}
		s.observeStoreWriteErr(writeErr)
		synctest.Wait()
		if !attempted.Load() {
			t.Fatal("reclaim did not start")
		}

		if _, err := acquireManagerWriterLease(t.Context(), client, "mgr-2", defaultWriterLeaseTTL, 0, nil); err != nil {
			t.Fatal(err)
		}
		close(resume)
		synctest.Wait()
		if got := lost.Load(); got != 0 {
			t.Fatalf("onLost calls for a replaced binding = %d, want 0", got)
		}
	})
}

func TestWriterLeaseTakeoverFencesStaleManagerAndCancelsRun(t *testing.T) {
	base := newCASTestStore()
	c1 := base.client()
	c2 := base.client()

	seed := []schedule.Task{{ID: "task-a", Title: "Initial", Prompt: "P", Repeat: schedule.RepeatDaily, Time: "09:00", Weekdays: []int{1, 2, 3, 4, 5}, Enabled: true}}
	if err := base.PutSetting(t.Context(), schedule.TasksKey, seed); err != nil {
		t.Fatal(err)
	}

	// Manager 1 acquires epoch 1.
	l1, err := acquireManagerWriterLease(t.Context(), c1, "mgr-1", 5*time.Second, 20*time.Millisecond, nil)
	if err != nil || l1 == nil || l1.Epoch != 1 {
		t.Fatalf("manager 1 acquire: lease=%+v err=%v", l1, err)
	}

	// While manager 1's lease is live, non-preemptive acquire from manager 2 returns (nil, nil).
	if got, err := c2.AcquireManagerWriterLease(t.Context(), "mgr-2", 5*time.Second); err != nil || got != nil {
		t.Fatalf("expected manager 2 acquire to be blocked by live lease, got lease=%+v err=%v", got, err)
	}

	s1 := newServiceOn(t, readyHub(), c1)
	s2 := newServiceOn(t, readyHub(), c2)
	s1.schedule().LoadSchedule(t.Context())
	s1.relays.mu.Lock()
	_ = s1.relayLocked(t.Context())
	s1.relays.mu.Unlock()

	leaseLostCh := make(chan struct{})
	var lostOnce sync.Once
	s1.setWriterLeaseLostHandler(func() { lostOnce.Do(func() { close(leaseLostCh) }) })

	// Start manager 1 renewal loop (50ms interval with short TTL for fast verification).
	renewCtx, cancelRenew := context.WithCancel(t.Context())
	t.Cleanup(cancelRenew)
	renewLostCh := make(chan struct{})
	var renewLostOnce sync.Once
	stopRenew, _ := startWriterLeaseRenewal(renewCtx, c1, l1, 150*time.Millisecond, func() {
		renewLostOnce.Do(func() { close(renewLostCh) })
	}, nil)
	t.Cleanup(stopRenew)

	// Manager 2 takes over with epoch 2.
	l2, err := c2.TakeoverManagerWriterLease(t.Context(), "mgr-2", 5*time.Second)
	if err != nil || l2 == nil || l2.Epoch != 2 {
		t.Fatalf("manager 2 takeover: lease=%+v err=%v", l2, err)
	}
	c2.SetWriterLease(l2)
	s2.schedule().LoadSchedule(t.Context())

	// Manager 2 writes a valid update under epoch 2.
	w2 := scheduleRequest(s2, http.MethodPut, "tasks/task-a", `{"title":"Manager 2","prompt":"P2","repeat":"daily","time":"11:00","weekdays":[1,2,3,4,5],"enabled":true}`)
	if w2.Code != http.StatusOK {
		t.Fatalf("manager 2 write failed: %d %s", w2.Code, w2.Body.String())
	}

	// Stale Manager 1 attempts to write assistant.tasks and assistant.relay: both must be rejected by epoch fence.
	w1 := scheduleRequest(s1, http.MethodPut, "tasks/task-a", `{"title":"Stale Manager 1","prompt":"Stale","repeat":"daily","time":"08:00","weekdays":[1,2,3,4,5],"enabled":true}`)
	if w1.Code == http.StatusOK {
		t.Fatalf("expected stale manager 1 task write to be rejected, got 200")
	}
	if _, err := s1.queueRelayDurable("conv-stale", relayMsg{From: "src", Tool: "conversation_send", Text: "stale", At: time.Now().UTC()}); !errors.Is(err, db.ErrWriterLeaseLost) {
		t.Fatalf("expected stale manager 1 relay write to fail with ErrWriterLeaseLost, got %v", err)
	}

	// Both the write-time lease-loss callback and the renewal loop must observe loss.
	select {
	case <-leaseLostCh:
	case <-time.After(5 * time.Second):
		t.Fatal("stale manager write did not trigger writer lease lost handler")
	}
	select {
	case <-renewLostCh:
	case <-time.After(5 * time.Second):
		t.Fatal("stale manager renewal loop did not detect superseded epoch")
	}

	// Manager 2's committed state remains completely intact.
	var storedTasks []schedule.Task
	if ok, err := base.Setting(t.Context(), schedule.TasksKey, &storedTasks); err != nil || !ok || len(storedTasks) != 1 || storedTasks[0].Title != "Manager 2" {
		t.Fatalf("manager 2 task state was corrupted by stale manager 1: %+v", storedTasks)
	}
	var storedRelay relayState
	if _, err := base.Setting(t.Context(), relayKey, &storedRelay); err != nil {
		t.Fatal(err)
	}
	if len(storedRelay.Queue["conv-stale"]) != 0 {
		t.Fatalf("stale manager 1 relay write leaked into store: %+v", storedRelay.Queue)
	}

	// Graceful release by manager 2 lets a waiting manager 3 acquire epoch 3 immediately (strictly monotonic).
	c3 := base.client()
	acquired3 := make(chan *db.ManagerWriterLease, 1)
	go func() {
		l, err := acquireManagerWriterLease(t.Context(), c3, "mgr-3", 5*time.Second, 20*time.Millisecond, nil)
		if err != nil {
			t.Errorf("manager 3 acquire: %v", err)
			return
		}
		acquired3 <- l
	}()
	releaseManagerWriterLease(c2, l2, nil)
	select {
	case l3 := <-acquired3:
		if l3 == nil || l3.Epoch != 3 {
			t.Fatalf("expected manager 3 epoch 3 after manager 2 release, got %+v", l3)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("waiting manager 3 did not acquire lease after manager 2 released it")
	}
}

type drainTestHarness struct {
	st           *casTestStore
	s            *Service
	schedEntered chan struct{}
	relayEntered chan struct{}
	releaseAll   func()
}

func newDrainTestHarness(t *testing.T, taskID, taskTitle, relayText string) *drainTestHarness {
	t.Helper()
	st := newCASTestStore()
	baseHub := readyHub()
	baseHub.setSessions("server",
		proto.Session{SessionID: "conv-sched", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "conv-relay", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
	)
	baseHub.known["conv-sched"], baseHub.known["conv-relay"] = true, true
	schedEntered, releaseSched := make(chan struct{}), make(chan struct{})
	relayEntered, releaseRelay := make(chan struct{}), make(chan struct{})
	var schedOnce, relayOnce, relOnce sync.Once
	releaseAll := func() { relOnce.Do(func() { close(releaseSched); close(releaseRelay) }) }
	t.Cleanup(releaseAll)
	hub := blockingSendHub(baseHub, func(_ context.Context, sid string) {
		switch sid {
		case "conv-sched":
			schedOnce.Do(func() { close(schedEntered) })
			<-releaseSched
		case "conv-relay":
			relayOnce.Do(func() { close(relayEntered) })
			<-releaseRelay
		}
	})
	past := time.Now().Add(-time.Minute).UTC()
	if err := st.PutSetting(t.Context(), schedule.TasksKey, []schedule.Task{{
		ID: taskID, Title: taskTitle, Prompt: "Check status", Repeat: schedule.RepeatOnce, At: past, Enabled: true,
		MachineID: "server", SessionID: "conv-sched",
	}}); err != nil {
		t.Fatal(err)
	}
	s := newServiceOnOpts(t, baseHub, st, Options{Hub: hub, Logf: testLogf(t)})
	if _, err := s.queueRelayDurable("conv-relay", relayMsg{
		From: "sender", FromTitle: "Sender", Tool: "conversation_send", Text: relayText, At: past,
	}); err != nil {
		t.Fatal(err)
	}
	return &drainTestHarness{st: st, s: s, schedEntered: schedEntered, relayEntered: relayEntered, releaseAll: releaseAll}
}

func TestShutdownDrainsInflightScheduledAndRelayWork(t *testing.T) {
	h := newDrainTestHarness(t, "due-1", "Due task", "relay hello")
	runCtx, cancelRun := context.WithCancel(t.Context())
	runDone := make(chan struct{})
	go func() { defer close(runDone); h.s.Run(runCtx) }()
	h.s.drainRelays("server", []proto.Session{{SessionID: "conv-relay", MachineID: "server", Assistant: true, Status: proto.StatusIdle}})
	for _, ch := range []struct {
		c    <-chan struct{}
		what string
	}{{h.schedEntered, "scheduled task"}, {h.relayEntered, "relay drain"}} {
		select {
		case <-ch.c:
		case <-time.After(5 * time.Second):
			t.Fatalf("%s did not enter assistant.send", ch.what)
		}
	}
	cancelRun()
	timer := time.NewTimer(150 * time.Millisecond)
	select {
	case <-runDone:
		timer.Stop()
		t.Fatal("Service.Run returned immediately on cancellation while scheduled task and relay handler were still in flight")
	case <-timer.C:
	}
	h.releaseAll()
	select {
	case <-runDone:
	case <-time.After(5 * time.Second):
		t.Fatal("Service.Run did not finish after in-flight scheduled task and relay handler completed")
	}
	var storedRuns []schedule.ScheduleRun
	if ok, err := h.st.Setting(t.Context(), schedule.RunsKey, &storedRuns); err != nil || !ok || len(storedRuns) == 0 {
		t.Fatalf("expected scheduled run outcome persisted before shutdown returned: ok=%v err=%v runs=%+v", ok, err, storedRuns)
	}
	var storedRelay relayState
	if ok, err := h.st.Setting(t.Context(), relayKey, &storedRelay); err != nil || !ok || len(storedRelay.Queue["conv-relay"]) != 0 {
		t.Fatalf("expected relay queue drained and persisted before shutdown returned: ok=%v err=%v queue=%+v", ok, err, storedRelay.Queue)
	}
}

// Shutdown waits for in-flight work only up to its drain deadline: Service.Run returns with work still running.
func TestShutdownDrainGivesUpAtItsDeadline(t *testing.T) {
	h := newDrainTestHarness(t, "stuck-1", "Stuck task", "stuck relay")
	h.s.shutdownDrain = 80 * time.Millisecond
	runCtx, cancelRun := context.WithCancel(t.Context())
	runDone := make(chan struct{})
	go func() { defer close(runDone); h.s.Run(runCtx) }()
	h.s.drainRelays("server", []proto.Session{{SessionID: "conv-relay", MachineID: "server", Assistant: true, Status: proto.StatusIdle}})
	for _, ch := range []struct {
		c    <-chan struct{}
		what string
	}{{h.schedEntered, "scheduled task"}, {h.relayEntered, "relay handler"}} {
		select {
		case <-ch.c:
		case <-time.After(5 * time.Second):
			t.Fatalf("%s did not start", ch.what)
		}
	}
	cancelRun()
	select {
	case <-runDone:
	case <-time.After(5 * time.Second):
		t.Fatal("Service.Run did not respect bounded shutdown drain deadline")
	}
	h.releaseAll()
	h.s.schedule().SchedState().Inflight.Wait()
	h.s.relays.inflight.Wait()
}

func TestShutdownDrainWaitsForSuperviseParkWatchAndNotifications(t *testing.T) {
	s := newServiceOn(t, readyHub(), newCASTestStore())
	timerFired := false
	s.supervise.mu.Lock()
	s.supervise.timer = time.AfterFunc(time.Hour, func() { timerFired = true })
	s.supervise.mu.Unlock()
	s.supervise.digestMu.Lock()
	s.parkWatchSweep.Lock()
	s.notifs.deliveryWG.Add(1)

	drained := make(chan bool, 1)
	go func() { drained <- s.drainInflight(2 * time.Second) }()
	select {
	case ok := <-drained:
		t.Fatalf("drainInflight returned early (%v) while supervise digest, parkWatchSweep, and deliveryWG were active", ok)
	case <-time.After(60 * time.Millisecond):
	}
	// Stopping must block any new parked watch sweep from starting.
	s.startParkWatchSweep(t.Context(), time.Now())

	s.supervise.digestMu.Unlock()
	s.parkWatchSweep.Unlock()
	s.notifs.deliveryWG.Done()
	select {
	case ok := <-drained:
		if !ok {
			t.Fatal("drainInflight timed out after tracked work released")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("drainInflight did not finish after tracked work released")
	}
	if timerFired || !s.supervise.stopped || s.supervise.timer != nil {
		t.Fatalf("supervise timer not disarmed cleanly: fired=%v stopped=%v timer=%v", timerFired, s.supervise.stopped, s.supervise.timer)
	}
}

func TestStartupSweepDrainsRelaysImmediatelyWithoutTickDelay(t *testing.T) {
	st := newCASTestStore()
	baseHub := readyHub()
	baseHub.setSessions("server", proto.Session{SessionID: "conv-startup", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	baseHub.known["conv-startup"] = true
	sent := make(chan struct{})
	var sentOnce sync.Once
	hub := blockingSendHub(baseHub, func(_ context.Context, sid string) {
		if sid == "conv-startup" {
			sentOnce.Do(func() { close(sent) })
		}
	})
	s := newServiceOnOpts(t, baseHub, st, Options{Hub: hub})
	if _, err := s.queueRelayDurable("conv-startup", relayMsg{
		From: "sender", FromTitle: "Sender", Tool: "conversation_send", Text: "startup catchup", At: time.Now().Add(-time.Minute).UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); s.Run(runCtx) }()
	select {
	case <-sent:
	case <-time.After(3 * time.Second):
		cancel()
		t.Fatal("startup sweep did not drain queued relay immediately (waited on 30s superviseTick)")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Service.Run did not stop cleanly after startup sweep")
	}
}
