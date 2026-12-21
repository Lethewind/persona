package breakerreg_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/breakerreg"
)

func TestRegistryRegisterUnregisterAndOutsideLock(t *testing.T) {
	var reg breakerreg.Registry
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)

	// Probe runs outside Registry.mu, so registering/unregistering inside a probe must never deadlock.
	var innerUnreg func()
	unregOuter := reg.Register(func(at time.Time) []breakerreg.Snapshot {
		if innerUnreg == nil {
			innerUnreg = reg.Register(func(time.Time) []breakerreg.Snapshot {
				return []breakerreg.Snapshot{breakerreg.NewSnapshot("b.inner", "x", breakerreg.StateDegraded, at, "slow")}
			})
		}
		return []breakerreg.Snapshot{breakerreg.NewSnapshot("a.outer", "all", breakerreg.StateOpen, at, "tripped")}
	})

	snaps := reg.Snapshots(now)
	if len(snaps) != 1 || snaps[0].Name() != "a.outer" || snaps[0].State() != breakerreg.StateOpen {
		t.Fatalf("first snapshot=%+v", snaps)
	}
	snaps = reg.Snapshots(now)
	if len(snaps) != 2 || snaps[0].Name() != "a.outer" || snaps[1].Name() != "b.inner" {
		t.Fatalf("second snapshot=%+v", snaps)
	}
	// Idempotent unregister.
	unregOuter()
	unregOuter()
	if innerUnreg != nil {
		innerUnreg()
	}
	if got := reg.Snapshots(now); len(got) != 0 {
		t.Fatalf("expected empty after unregister, got %+v", got)
	}

	// Concurrent Register / Snapshots / unregister under -race.
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			u := reg.Register(func(at time.Time) []breakerreg.Snapshot {
				return breakerreg.SummarizeClosed(fmt.Sprintf("p.%d", i), nil, 0)
			})
			_ = reg.Snapshots(now)
			u()
		})
	}
	wg.Wait()

	// RegisterNamed replaces same-key registrations idempotently without stale unregister interference.
	u1 := reg.RegisterNamed("inbox", func(at time.Time) []breakerreg.Snapshot {
		return []breakerreg.Snapshot{breakerreg.NewSnapshot("inbox", "v1", breakerreg.StateOpen, at, "old")}
	})
	u2 := reg.RegisterNamed("inbox", func(at time.Time) []breakerreg.Snapshot {
		return []breakerreg.Snapshot{breakerreg.NewSnapshot("inbox", "v2", breakerreg.StatePaused, at, "new")}
	})
	u1() // stale unregister must not remove replacement
	got := reg.Snapshots(now)
	if len(got) != 1 || got[0].Scope() != "v2" || got[0].State() != breakerreg.StatePaused {
		t.Fatalf("RegisterNamed snapshots=%+v, want single v2 paused", got)
	}
	u2()
	if got = reg.Snapshots(now); len(got) != 0 {
		t.Fatalf("expected empty after u2 unregister, got %+v", got)
	}
}

func TestSortSummarizeClosedAndJSON(t *testing.T) {
	t0 := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)

	closed := breakerreg.SummarizeClosed("svc.clean", []breakerreg.Snapshot{
		breakerreg.NewSnapshot("svc.clean", "k1", breakerreg.StateClosed, time.Time{}, ""),
	}, 64)
	if len(closed) != 1 || closed[0].Scope() != "all" || !closed[0].State().IsClosed() {
		t.Fatalf("closed summary=%+v", closed)
	}

	raw, err := json.Marshal(closed[0])
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != `{"name":"svc.clean","scope":"all","state":"closed"}` {
		t.Fatalf("closed JSON=%s", raw)
	}

	var many []breakerreg.Snapshot
	for i := range 5 {
		many = append(many, breakerreg.NewSnapshot("svc.many", fmt.Sprintf("s%d", i), breakerreg.StateDegraded, t0, "warn"))
	}
	many = append(many, breakerreg.NewSnapshot("svc.many", "s9", breakerreg.StateOpen, t0, "open"))
	capped := breakerreg.SummarizeClosed("svc.many", many, 3)
	if len(capped) != 3 {
		t.Fatalf("len=%d, want 3: %+v", len(capped), capped)
	}
	if capped[0].State() != breakerreg.StateOpen || capped[0].Scope() != "s9" {
		t.Fatalf("highest severity must come first: %+v", capped[0])
	}
	if capped[2].Scope() != "overflow" || !strings.Contains(capped[2].Reason(), "4 more active") {
		t.Fatalf("overflow entry=%+v", capped[2])
	}

	// Deterministic tie-breaking by reason then since when severity, name, and scope match.
	tied := []breakerreg.Snapshot{
		breakerreg.NewSnapshot("dup", "s", breakerreg.StateOpen, t0.Add(time.Minute), "b"),
		breakerreg.NewSnapshot("dup", "s", breakerreg.StateOpen, t0.Add(2*time.Minute), "a"),
		breakerreg.NewSnapshot("dup", "s", breakerreg.StateOpen, t0, "a"),
	}
	breakerreg.SortSnapshots(tied)
	if tied[0].Reason() != "a" || !tied[0].Since().Equal(t0) || tied[1].Reason() != "a" || tied[2].Reason() != "b" {
		t.Fatalf("tie-break order=%+v", tied)
	}
}
