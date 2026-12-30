package meetingsessionapp

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/meetingsessionwire"
)

type justMeMemStore struct {
	mu   sync.Mutex
	data map[string][]byte
}

func newJustMeMemStore() *justMeMemStore {
	return &justMeMemStore{data: map[string][]byte{}}
}

func (f *justMeMemStore) Setting(_ context.Context, key string, out any) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, ok := f.data[key]
	if !ok {
		return false, nil
	}
	if err := json.Unmarshal(b, out); err != nil {
		return true, err
	}
	return true, nil
}

func (f *justMeMemStore) PutSetting(_ context.Context, key string, value any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, err := json.Marshal(value)
	if err != nil {
		return err
	}
	f.data[key] = b
	return nil
}

func (f *justMeMemStore) seed(key, raw string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.data[key] = []byte(raw)
}

func (f *justMeMemStore) persistedJustMe(t *testing.T) map[string]meetingsessionwire.JustMeRecord {
	t.Helper()
	f.mu.Lock()
	b := append([]byte(nil), f.data[JustMeKey]...)
	f.mu.Unlock()
	if len(b) == 0 {
		return map[string]meetingsessionwire.JustMeRecord{}
	}
	var m map[string]meetingsessionwire.JustMeRecord
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("unmarshal persisted justme book: %v", err)
	}
	return m
}

type justMeMutableClock struct {
	mu sync.Mutex
	t  time.Time
}

func newJustMeMutableClock(t time.Time) *justMeMutableClock {
	return &justMeMutableClock{t: t}
}

func (c *justMeMutableClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *justMeMutableClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func TestJustMeMarkEConcurrentDoubleRollbackEmpty(t *testing.T) {
	base := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)

	for _, tc := range []struct {
		name  string
		order [2]int
	}{
		{name: "in-order rb1 then rb2", order: [2]int{0, 1}},
		{name: "reverse rb2 then rb1", order: [2]int{1, 0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newJustMeMemStore()
			clock := newJustMeMutableClock(base)
			svc := NewService(store, WithClock(clock))

			rb1, err := svc.JustMeMarkE("m", "s")
			if err != nil {
				t.Fatalf("rb1 JustMeMarkE: %v", err)
			}
			clock.Advance(time.Millisecond)
			rb2, err := svc.JustMeMarkE("m", "s")
			if err != nil {
				t.Fatalf("rb2 JustMeMarkE: %v", err)
			}

			rbs := [2]func(){rb1, rb2}
			rbs[tc.order[0]]()
			if !svc.JustMeNow("m", "s") {
				t.Fatal("JustMeNow must stay true while the sibling provisional mark is still in flight")
			}

			rbs[tc.order[1]]()
			if svc.JustMeNow("m", "s") {
				t.Fatal("JustMeNow must be false after both overlapping provisional marks roll back")
			}
			if persisted := store.persistedJustMe(t); len(persisted) != 0 {
				t.Fatalf("persisted book must be empty after full rollback, got %+v", persisted)
			}
			svc.mu.Lock()
			provLen := len(svc.justMeProvisional)
			svc.mu.Unlock()
			if provLen != 0 {
				t.Fatalf("justMeProvisional leaked %d entries", provLen)
			}
		})
	}
}

func TestJustMeMarkEThreeWayAllRollbackPermutations(t *testing.T) {
	base := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	perms := [][3]int{
		{0, 1, 2},
		{0, 2, 1},
		{1, 0, 2},
		{1, 2, 0},
		{2, 0, 1},
		{2, 1, 0},
	}

	for _, withPreexisting := range []bool{false, true} {
		for _, perm := range perms {
			store := newJustMeMemStore()
			origSentAt := base.Add(-5 * time.Minute)
			if withPreexisting {
				store.seed(JustMeKey, `{"m/s":{"machine_id":"m","session_id":"s","sent_at":"`+origSentAt.Format(time.RFC3339Nano)+`","started":true}}`)
			}
			clock := newJustMeMutableClock(base)
			svc := NewService(store, WithClock(clock))

			rbs := make([]func(), 3)
			for i := range 3 {
				clock.Advance(time.Millisecond)
				rb, err := svc.JustMeMarkE("m", "s")
				if err != nil {
					t.Fatalf("JustMeMarkE #%d: %v", i, err)
				}
				rbs[i] = rb
			}

			rbs[perm[0]]()
			if !svc.JustMeNow("m", "s") {
				t.Fatalf("perm=%v preexisting=%v: JustMeNow must remain true after 1/3 rollbacks", perm, withPreexisting)
			}
			rbs[perm[1]]()
			if !svc.JustMeNow("m", "s") {
				t.Fatalf("perm=%v preexisting=%v: JustMeNow must remain true after 2/3 rollbacks", perm, withPreexisting)
			}
			rbs[perm[2]]()

			persisted := store.persistedJustMe(t)
			if withPreexisting {
				if !svc.JustMeNow("m", "s") {
					t.Fatalf("perm=%v: pre-existing started mark must keep JustMeNow true", perm)
				}
				rec, ok := persisted["m/s"]
				if !ok || !rec.Started || !rec.SentAt.Equal(origSentAt) {
					t.Fatalf("perm=%v: want original started record %v, got %+v (ok=%v)", perm, origSentAt, rec, ok)
				}
			} else {
				if svc.JustMeNow("m", "s") {
					t.Fatalf("perm=%v: JustMeNow must be false after all 3 rollbacks", perm)
				}
				if _, ok := persisted["m/s"]; ok {
					t.Fatalf("perm=%v: leaked persisted record %+v", perm, persisted["m/s"])
				}
			}

			// Re-invoking rollbacks must be idempotent.
			for _, rb := range rbs {
				rb()
			}
			svc.mu.Lock()
			provLen := len(svc.justMeProvisional)
			svc.mu.Unlock()
			if provLen != 0 {
				t.Fatalf("perm=%v preexisting=%v: justMeProvisional leaked %d entries", perm, withPreexisting, provLen)
			}
		}
	}
}

func TestJustMeMarkEOverlappingWithStartAndSweep(t *testing.T) {
	base := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)

	t.Run("reverse rollback then start promotes surviving mark", func(t *testing.T) {
		store := newJustMeMemStore()
		clock := newJustMeMutableClock(base)
		svc := NewService(store, WithClock(clock))

		rb1, err := svc.JustMeMarkE("m", "s")
		if err != nil {
			t.Fatal(err)
		}
		clock.Advance(time.Second)
		rb2, err := svc.JustMeMarkE("m", "s")
		if err != nil {
			t.Fatal(err)
		}

		// Call 2 fails and rolls back to Call 1's active provisional mark.
		rb2()
		if !svc.JustMeNow("m", "s") {
			t.Fatal("Call 1's provisional mark must stay active after Call 2 rolls back")
		}

		// Call 1 succeeds and starts the turn.
		svc.JustMeStarted("m", "s", false, false)

		// Late/duplicate rollbacks must be no-ops.
		rb1()
		rb2()

		if !svc.JustMeNow("m", "s") {
			t.Fatal("started mark must remain visible")
		}
		rec := store.persistedJustMe(t)["m/s"]
		if !rec.Started {
			t.Fatalf("expected started record, got %+v", rec)
		}
		svc.mu.Lock()
		provLen := len(svc.justMeProvisional)
		svc.mu.Unlock()
		if provLen != 0 {
			t.Fatalf("justMeProvisional leaked %d entries after start", provLen)
		}
	})

	t.Run("start while both overlapping marks in flight prunes chain", func(t *testing.T) {
		store := newJustMeMemStore()
		clock := newJustMeMutableClock(base)
		svc := NewService(store, WithClock(clock))

		rb1, _ := svc.JustMeMarkE("m", "s")
		clock.Advance(time.Second)
		rb2, _ := svc.JustMeMarkE("m", "s")

		svc.JustMeStarted("m", "s", false, false)
		rb1()
		rb2()

		if !svc.JustMeNow("m", "s") {
			t.Fatal("started mark must remain active")
		}
		svc.mu.Lock()
		provLen := len(svc.justMeProvisional)
		svc.mu.Unlock()
		if provLen != 0 {
			t.Fatalf("justMeProvisional leaked %d entries", provLen)
		}
	})

	t.Run("rollback sweeps expired provisional ancestor", func(t *testing.T) {
		store := newJustMeMemStore()
		clock := newJustMeMutableClock(base)
		svc := NewService(store, WithClock(clock))

		rb1, _ := svc.JustMeMarkE("m", "s")
		clock.Advance(2 * time.Hour)
		rb2, _ := svc.JustMeMarkE("m", "s")

		// At T0+3h05m, mark1 is past the 182m sweep window while mark2 is still fresh.
		clock.Advance(65 * time.Minute)
		rb2()

		if svc.JustMeNow("m", "s") {
			t.Fatal("expired provisional ancestor must be swept on rollback")
		}
		rb1()
		if len(store.persistedJustMe(t)) != 0 {
			t.Fatalf("expected empty persisted map, got %+v", store.persistedJustMe(t))
		}
		svc.mu.Lock()
		provLen := len(svc.justMeProvisional)
		svc.mu.Unlock()
		if provLen != 0 {
			t.Fatalf("justMeProvisional leaked %d entries after sweep", provLen)
		}
	})
}

func TestJustMeMarkERekeyPreservesRollbackAndPrunes(t *testing.T) {
	base := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	store := newJustMeMemStore()
	clock := newJustMeMutableClock(base)

	muCanon := sync.Mutex{}
	absorbed := false
	svc := NewService(store, WithClock(clock), WithCanonicalMachine(func(m string) string {
		muCanon.Lock()
		defer muCanon.Unlock()
		if absorbed && m == "old-m" {
			return "new-m"
		}
		return m
	}))

	rb1, err := svc.JustMeMarkE("old-m", "s")
	if err != nil {
		t.Fatal(err)
	}
	clock.Advance(time.Second)
	rb2, err := svc.JustMeMarkE("old-m", "s")
	if err != nil {
		t.Fatal(err)
	}

	muCanon.Lock()
	absorbed = true
	muCanon.Unlock()

	rb1()
	rb2()

	if svc.JustMeNow("new-m", "s") || svc.JustMeNow("old-m", "s") {
		t.Fatal("rekeyed overlapping rollbacks must clear the provisional mark")
	}
	svc.mu.Lock()
	provLen := len(svc.justMeProvisional)
	svc.mu.Unlock()
	if provLen != 0 {
		t.Fatalf("justMeProvisional leaked %d entries after rekey rollback", provLen)
	}
}

func TestJustMeMarkEConcurrentStress(t *testing.T) {
	base := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)

	for _, withPreexisting := range []bool{false, true} {
		store := newJustMeMemStore()
		origSentAt := base.Add(-2 * time.Minute)
		if withPreexisting {
			store.seed(JustMeKey, `{"m/s":{"machine_id":"m","session_id":"s","sent_at":"`+origSentAt.Format(time.RFC3339Nano)+`","started":true}}`)
		}
		clock := newJustMeMutableClock(base)
		svc := NewService(store, WithClock(clock))

		const workers = 24
		const rounds = 4
		for round := range rounds {
			var wg sync.WaitGroup
			startGate := make(chan struct{})
			for w := range workers {
				wg.Add(1)
				go func(id int) {
					defer wg.Done()
					<-startGate
					rb, err := svc.JustMeMarkE("m", "s")
					if err != nil {
						t.Errorf("round %d worker %d JustMeMarkE: %v", round, id, err)
						return
					}
					if !svc.JustMeNow("m", "s") {
						t.Errorf("round %d worker %d JustMeNow = false immediately after mark", round, id)
					}
					if id%2 == 0 {
						// Interleave reader checks from some workers before rollback.
						_ = svc.JustMeNow("m", "s")
					}
					rb()
				}(w)
			}
			close(startGate)
			wg.Wait()

			if withPreexisting {
				if !svc.JustMeNow("m", "s") {
					t.Fatalf("round %d: pre-existing started mark must keep JustMeNow true", round)
				}
				rec := store.persistedJustMe(t)["m/s"]
				if !rec.Started || !rec.SentAt.Equal(origSentAt) {
					t.Fatalf("round %d: pre-existing started mark corrupted: %+v", round, rec)
				}
			} else {
				if svc.JustMeNow("m", "s") {
					t.Fatalf("round %d: JustMeNow must be false after all goroutines rolled back", round)
				}
				if len(store.persistedJustMe(t)) != 0 {
					t.Fatalf("round %d: leaked persisted record: %+v", round, store.persistedJustMe(t))
				}
			}
			svc.mu.Lock()
			provLen := len(svc.justMeProvisional)
			svc.mu.Unlock()
			if provLen != 0 {
				t.Fatalf("round %d: justMeProvisional leaked %d entries", round, provLen)
			}
		}

		// Also run mixed JustMeMarkE + rollback + JustMeStarted + JustMeNow concurrently under -race.
		var wg sync.WaitGroup
		startGate := make(chan struct{})
		for w := range workers {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				<-startGate
				rb, err := svc.JustMeMarkE("m", "mixed")
				if err != nil {
					t.Errorf("mixed worker %d JustMeMarkE: %v", id, err)
					return
				}
				if id%5 == 0 {
					svc.JustMeStarted("m", "mixed", false, false)
				}
				_ = svc.JustMeNow("m", "mixed")
				rb()
			}(w)
		}
		close(startGate)
		wg.Wait()
	}
}
