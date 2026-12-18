package directionidle

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/directionwake"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
)

type fakeHost struct {
	*platformtest.FakeBase
	leads      []string
	leadsOK    bool
	closed     map[string]bool
	closedOK   map[string]bool
	wake       directionwake.State
	wakeOK     bool
	lastTurn   time.Time
	lastTurns  map[string]time.Time
	lastTurnOK bool
	names      map[string]string
	spaces     map[string]string
	raises     []raise
}

type raise struct{ lead, space, key, detail string }

func newFakeHost(t *testing.T) *fakeHost {
	t.Helper()
	return &fakeHost{
		FakeBase:   platformtest.NewBase(t),
		leads:      []string{"leadA"},
		leadsOK:    true,
		closed:     map[string]bool{},
		closedOK:   map[string]bool{},
		wakeOK:     true,
		lastTurnOK: true,
		lastTurns:  map[string]time.Time{},
		names:      map[string]string{"leadA": "方向甲"},
		spaces:     map[string]string{},
	}
}

func (h *fakeHost) Leads(context.Context) ([]string, bool) { return h.leads, h.leadsOK }
func (h *fakeHost) Closed(_ context.Context, lead string) (bool, bool) {
	if ok, known := h.closedOK[lead]; known {
		return h.closed[lead], ok
	}
	return h.closed[lead], true
}
func (h *fakeHost) Wake(context.Context, string, time.Time) (directionwake.State, bool) {
	return h.wake, h.wakeOK
}
func (h *fakeHost) LastTurnEnd(_ context.Context, lead string) (time.Time, bool) {
	if t, ok := h.lastTurns[lead]; ok {
		return t, h.lastTurnOK
	}
	return h.lastTurn, h.lastTurnOK
}
func (h *fakeHost) Seat(_ context.Context, lead string) (string, string) {
	return h.names[lead], h.spaces[lead]
}
func (h *fakeHost) Raise(lead, space, key, detail string) {
	h.raises = append(h.raises, raise{lead, space, key, detail})
}

func baseCfg(hours *int) Config {
	return NewConfig(hours, false, "main", "bg")
}

func ptrInt(v int) *int { return &v }

func TestRunThresholdAndQuiet(t *testing.T) {
	now := time.Date(2026, 12, 18, 4, 0, 0, 0, time.UTC)
	old := now.Add(-3*time.Hour - time.Minute)

	t.Run("zero disables", func(t *testing.T) {
		h := newFakeHost(t)
		h.lastTurn = old
		Run(context.Background(), now, baseCfg(ptrInt(0)), h)
		if len(h.raises) != 0 {
			t.Fatalf("hours=0 must not raise: %+v", h.raises)
		}
	})
	t.Run("nil defaults to 3 and fires at 3h01", func(t *testing.T) {
		h := newFakeHost(t)
		h.lastTurn = old
		Run(context.Background(), now, baseCfg(nil), h)
		if len(h.raises) != 1 {
			t.Fatalf("default 3h should fire: %+v", h.raises)
		}
	})
	t.Run("under threshold", func(t *testing.T) {
		h := newFakeHost(t)
		h.lastTurn = now.Add(-2 * time.Hour)
		Run(context.Background(), now, baseCfg(ptrInt(3)), h)
		if len(h.raises) != 0 {
			t.Fatalf("2h must not fire: %+v", h.raises)
		}
	})
	t.Run("quiet suppresses", func(t *testing.T) {
		h := newFakeHost(t)
		h.lastTurn = old
		cfg := NewConfig(ptrInt(3), true, "main", "bg")
		Run(context.Background(), now, cfg, h)
		if len(h.raises) != 0 {
			t.Fatalf("quiet must suppress: %+v", h.raises)
		}
	})
}

func TestRunSkipsReservedClosedAndUnreadable(t *testing.T) {
	now := time.Date(2026, 12, 18, 4, 0, 0, 0, time.UTC)
	old := now.Add(-5 * time.Hour)
	cases := []struct {
		name string
		mut  func(h *fakeHost)
	}{
		{"main not a direction", func(h *fakeHost) { h.leads = []string{"main"} }},
		{"background not a direction", func(h *fakeHost) { h.leads = []string{"bg"} }},
		{"archived closed", func(h *fakeHost) { h.closed["leadA"] = true }},
		{"ended closed", func(h *fakeHost) { h.closed["leadA"] = true }},
		{"closed record unreadable", func(h *fakeHost) { h.closedOK["leadA"] = false }},
		{"wake not ok", func(h *fakeHost) { h.wakeOK = false }},
		{"wake not empty", func(h *fakeHost) {
			h.wake = directionwake.Count(directionwake.NewInputs(now, 1, ""))
		}},
		{"last turn unreadable", func(h *fakeHost) { h.lastTurnOK = false }},
		{"leads unreadable", func(h *fakeHost) { h.leadsOK = false }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newFakeHost(t)
			h.lastTurn = old
			tc.mut(h)
			Run(context.Background(), now, baseCfg(ptrInt(3)), h)
			if len(h.raises) != 0 {
				t.Fatalf("expected no raise, got %+v", h.raises)
			}
		})
	}
}

func TestRunDedupNewRoundAndMultiLead(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 18, 4, 0, 0, 0, time.UTC)
	old1 := now.Add(-4 * time.Hour)
	h := newFakeHost(t)
	h.lastTurn = old1
	h.leads = []string{"a", "b"}
	h.names = map[string]string{"a": "A", "b": "B"}

	Run(ctx, now, baseCfg(ptrInt(3)), h)
	if len(h.raises) != 2 {
		t.Fatalf("two leads should each raise once: %+v", h.raises)
	}
	Run(ctx, now.Add(time.Minute), baseCfg(ptrInt(3)), h)
	if len(h.raises) != 2 {
		t.Fatalf("same stretch must not repeat: %+v", h.raises)
	}
	// A new round moves only lead a's lastTurnEnd; only a raises again.
	h.lastTurns["a"] = now.Add(-30 * time.Minute)
	Run(ctx, now.Add(3*time.Hour+time.Minute), baseCfg(ptrInt(3)), h)
	if len(h.raises) != 3 {
		t.Fatalf("new round for a should add one: %+v", h.raises)
	}
	if h.raises[2].lead != "a" {
		t.Fatalf("third raise should be lead a: %+v", h.raises[2])
	}
	wantKey := directionwake.IdleKey("a", now.Add(-30*time.Minute))
	if h.raises[2].key != wantKey {
		t.Fatalf("key=%q want %q", h.raises[2].key, wantKey)
	}
}

func TestRunBookPersistsAcrossInstancesAndPrunes(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 18, 4, 0, 0, 0, time.UTC)
	h := newFakeHost(t)
	h.lastTurn = now.Add(-4 * time.Hour)
	Run(ctx, now, baseCfg(ptrInt(3)), h)
	if len(h.raises) != 1 {
		t.Fatalf("first run should raise")
	}
	// A fresh host over the same store remembers the stretch (cross-instance persistence).
	h2 := newFakeHost(t)
	h2.FakeBase = h.FakeBase
	h2.lastTurn = h.lastTurn
	Run(ctx, now.Add(time.Hour), baseCfg(ptrInt(3)), h2)
	if len(h2.raises) != 0 {
		t.Fatalf("persisted book must suppress restart duplicate: %+v", h2.raises)
	}
	// Seed an ancient key; the next run prunes it.
	ancient := directionwake.IdleKey("old", now.Add(-40*24*time.Hour))
	seed := book{ancient: now.Add(-40 * 24 * time.Hour), "idle@a@recent": now.Add(-time.Hour)}
	if err := h.Store().PutSetting(ctx, BookKey, seed); err != nil {
		t.Fatal(err)
	}
	h3 := newFakeHost(t)
	h3.FakeBase = h.FakeBase
	h3.lastTurn = now.Add(-5 * time.Hour)
	Run(ctx, now.Add(2*time.Hour), baseCfg(ptrInt(3)), h3)
	var got book
	if _, err := h.Store().Setting(ctx, BookKey, &got); err != nil {
		t.Fatal(err)
	}
	if _, ok := got[ancient]; ok {
		t.Fatalf("ancient key should be pruned: %v", got)
	}
}

func TestRunSaveFailureDoesNotRaise(t *testing.T) {
	now := time.Date(2026, 12, 18, 4, 0, 0, 0, time.UTC)
	h := newFakeHost(t)
	h.lastTurn = now.Add(-4 * time.Hour)
	h.MemStore().FailPuts(errors.New("disk full"))
	Run(context.Background(), now, baseCfg(ptrInt(3)), h)
	if len(h.raises) != 0 {
		t.Fatalf("a failed book save must suppress the raise: %+v", h.raises)
	}
}

func TestRunDetailTruncated(t *testing.T) {
	now := time.Date(2026, 12, 18, 4, 0, 0, 0, time.UTC)
	h := newFakeHost(t)
	h.lastTurn = now.Add(-4 * time.Hour)
	h.names["leadA"] = string(make([]rune, 260))
	Run(context.Background(), now, baseCfg(ptrInt(3)), h)
	if len(h.raises) != 1 {
		t.Fatalf("want one raise")
	}
	if r := []rune(h.raises[0].detail); len(r) > 200 {
		t.Fatalf("detail %d runes exceeds 200", len(r))
	}
}
