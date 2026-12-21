package models

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
)

// The terminal cooldown book opens on the first deterministic model-unavailable answer, skips every call while
// the term runs, admits exactly one half-open probe after expiry, and resets on probe success.
func TestTerminalCooldownBookTripSkipProbeAndReset(t *testing.T) {
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	book := terminalCooldownBook{Now: func() time.Time { return now }}
	key := terminalCooldownKey{Provider: "launcher.magpie", Model: "codex/gpt-6.1-sol"}

	// Closed: the first acquire serves the primary.
	if d, _ := book.Acquire(key); d != purposeRoutePrimary {
		t.Fatalf("initial acquire = %v, want primary", d)
	}
	if book.CoolingDown(key) {
		t.Fatal("a fresh key must not be cooling down")
	}

	// One terminal failure trips immediately (no sample threshold).
	book.Trip(key)
	if !book.CoolingDown(key) {
		t.Fatal("after Trip the key must be cooling down")
	}
	if d, _ := book.Acquire(key); d != purposeRouteFallback {
		t.Fatalf("open acquire = %v, want fallback/skip", d)
	}
	if err := book.CooldownError(key); err == nil || !ai.IsModelUnavailable(err) {
		t.Fatalf("CooldownError = %v, want a model-unavailable skip error", err)
	}

	// Repeated trips while open extend the term but never create a probe.
	now = now.Add(5 * time.Minute)
	book.Trip(key)
	if d, _ := book.Acquire(key); d != purposeRouteFallback {
		t.Fatalf("re-tripped acquire = %v, want fallback", d)
	}

	// Before the term elapses, still skipped.
	now = now.Add(14 * time.Minute) // trip at T+5m, term 15m -> until T+20m
	if d, _ := book.Acquire(key); d != purposeRouteFallback {
		t.Fatalf("before expiry acquire = %v, want fallback", d)
	}

	// Past expiry: exactly one half-open probe is admitted; a second concurrent acquire is skipped.
	now = now.Add(time.Minute)
	d1, tok1 := book.Acquire(key)
	if d1 != PurposeRouteProbe || tok1 == 0 {
		t.Fatalf("expired acquire = (%v,%d), want probe token", d1, tok1)
	}
	if d2, _ := book.Acquire(key); d2 != purposeRouteFallback {
		t.Fatalf("concurrent acquire during probe = %v, want fallback", d2)
	}

	// A successful probe closes the book and traffic serves the primary again.
	book.RecordProbe(key, tok1, true)
	if book.CoolingDown(key) {
		t.Fatal("successful probe must clear the cooldown")
	}
	if d, _ := book.Acquire(key); d != purposeRoutePrimary {
		t.Fatalf("after recovery acquire = %v, want primary", d)
	}
}

// A failed half-open probe re-opens for a fresh term; a stale token does not move state.
func TestTerminalCooldownBookFailedProbeReopens(t *testing.T) {
	now := time.Date(2026, 12, 11, 11, 0, 0, 0, time.UTC)
	book := terminalCooldownBook{Now: func() time.Time { return now }}
	key := terminalCooldownKey{Provider: "p", Model: "m"}
	book.Trip(key)
	now = now.Add(ModelTerminalCooldownDefault + time.Second)
	d, tok := book.Acquire(key)
	if d != PurposeRouteProbe {
		t.Fatalf("acquire = %v, want probe", d)
	}
	// A stale/foreign token is ignored.
	book.RecordProbe(key, tok+99, true)
	if !book.CoolingDown(key) {
		t.Fatal("stale token must not close the probe")
	}
	book.RecordProbe(key, tok, false)
	if !book.CoolingDown(key) {
		t.Fatal("failed probe must re-open the cooldown")
	}
	// The new term runs from the failure moment.
	now = now.Add(ModelTerminalCooldownDefault - time.Second)
	if d, _ := book.Acquire(key); d != purposeRouteFallback {
		t.Fatalf("within new term acquire = %v, want fallback", d)
	}
	now = now.Add(2 * time.Second)
	if d, tok2 := book.Acquire(key); d != PurposeRouteProbe || tok2 <= tok {
		t.Fatalf("after re-term expiry acquire = (%v,%d), want a newer probe", d, tok2)
	}
}

// While the single half-open probe is in flight, a concurrent resolve must still see the pair as cooling down:
// CooldownError is non-nil so the resolve path fails/fallbacks instead of sending a second request.
func TestTerminalCooldownBookCooldownErrorDuringProbe(t *testing.T) {
	now := time.Date(2026, 12, 11, 13, 0, 0, 0, time.UTC)
	book := terminalCooldownBook{Now: func() time.Time { return now }}
	key := terminalCooldownKey{Provider: "p", Model: "m"}
	book.Trip(key)
	now = now.Add(ModelTerminalCooldownDefault + time.Second)
	if d, _ := book.Acquire(key); d != PurposeRouteProbe {
		t.Fatalf("expired acquire = %v, want probe", d)
	}
	if err := book.CooldownError(key); err == nil {
		t.Fatal("CooldownError during the in-flight probe must be non-nil (concurrent call must not send)")
	}
	if !book.CoolingDown(key) {
		t.Fatal("CoolingDown during probe must be true")
	}
	// Once the probe lease times out, CooldownError clears so the next Acquire may start a fresh probe.
	now = now.Add(book.probeLimit() + time.Second)
	if err := book.CooldownError(key); err != nil {
		t.Fatalf("after probe lease expiry CooldownError = %v, want nil", err)
	}
}

// Releasing an in-flight probe (local hold, cancellation, panic) makes the next acquire probe again immediately.
func TestTerminalCooldownBookReleaseProbe(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	book := terminalCooldownBook{Now: func() time.Time { return now }}
	key := terminalCooldownKey{Provider: "p", Model: "m"}
	book.Trip(key)
	now = now.Add(ModelTerminalCooldownDefault + time.Second)
	_, tok := book.Acquire(key)
	book.ReleaseProbe(key, tok)
	if d, tok2 := book.Acquire(key); d != PurposeRouteProbe || tok2 == tok {
		t.Fatalf("after release acquire = (%v,%d), want a fresh probe", d, tok2)
	}
}

// The term parser accepts Go durations and clamps bogus values to safe bounds.
func TestParseTerminalCooldown(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want time.Duration
	}{
		{"", ModelTerminalCooldownDefault},
		{"15m", 15 * time.Minute},
		{"90s", 90 * time.Second},
		{"not-a-duration", ModelTerminalCooldownDefault},
		{"1ns", modelTerminalCooldownMin},
		{"999h", modelTerminalCooldownMax},
	} {
		if got := parseTerminalCooldown(tc.in); got != tc.want {
			t.Errorf("parseTerminalCooldown(%q) = %s, want %s", tc.in, got, tc.want)
		}
	}
}

// Empty keys are inert (a missing provider/model must never be cooled as a pair).
func TestTerminalCooldownBookEmptyKeyInert(t *testing.T) {
	book := terminalCooldownBook{}
	k := terminalCooldownKey{}
	book.Trip(k)
	if d, _ := book.Acquire(k); d != purposeRoutePrimary {
		t.Fatalf("empty key acquire = %v, want primary", d)
	}
	if book.CoolingDown(k) {
		t.Fatal("empty key must not cool down")
	}
}

func TestTerminalCooldownSnapshots(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	c := &Component{}
	c.terminalCooldown.Now = func() time.Time { return now }
	c.terminalCooldown.Cooldown = 10 * time.Minute
	if got := c.TerminalCooldownSnapshots(now); len(got) != 1 || !got[0].State().IsClosed() {
		t.Fatalf("idle snapshots=%+v", got)
	}
	c.terminalCooldown.Trip(terminalCooldownKey{Provider: "p1", Model: "m1"})
	if got := c.TerminalCooldownSnapshots(now.Add(time.Minute)); len(got) != 1 || got[0].Scope() != "p1:m1" || got[0].State().String() != "open" {
		t.Fatalf("open snapshots=%+v", got)
	}
	if got := c.TerminalCooldownSnapshots(now.Add(11 * time.Minute)); len(got) != 1 || got[0].State().String() != "half_open" {
		t.Fatalf("due snapshots=%+v", got)
	}
	if got := ((*Component)(nil)).TerminalCooldownSnapshots(now); got != nil {
		t.Fatalf("nil component snapshots=%+v, want nil", got)
	}
}

func TestLauncherHealthSnapshotNonBlockingWhileLocked(t *testing.T) {
	c := New(nil)
	if _, ok := c.LauncherHealthSnapshotNonBlocking(); ok {
		t.Fatal("expected unloaded cache to report ok=false")
	}
	c.health.Mu.Lock()
	c.health.Loaded = true
	c.health.Recs = map[string]*LauncherHealth{
		"m1|claude": {Machine: "m1", Launcher: "claude", Channel: "claude", State: HealthBlocked, Kind: ErrKindAuth, CheckedAt: time.Now().UTC()},
	}
	c.health.publishCachedRecsLocked()
	// Hold c.health.Mu across the non-blocking read to prove zero lock acquisition (#18578).
	recs, ok := c.LauncherHealthSnapshotNonBlocking()
	c.health.Mu.Unlock()
	if !ok || len(recs) != 1 || recs[0].Machine != "m1" || recs[0].State != HealthBlocked {
		t.Fatalf("non-blocking snapshot=%+v ok=%t", recs, ok)
	}
}

// A production half-open probe acquiring or reopening a canary-tripped cooldown clears canaryOnly ownership
// so subsequent ClearCanary / TripCanary calls cannot wipe or overwrite the production cooldown.
func TestTerminalCooldownProductionProbeClearsCanaryOwnership(t *testing.T) {
	now := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	c := &Component{}
	c.terminalCooldown.Now = func() time.Time { return now }
	c.terminalCooldown.Cooldown = 10 * time.Minute
	key := terminalCooldownKey{Provider: "launcher.gw", Model: "m1"}

	if !c.terminalCooldown.TripCanary(key, "empty_response") {
		t.Fatal("TripCanary should open canary-owned cooldown")
	}
	if c.terminalCooldown.CoolingDownNonCanary(key) {
		t.Fatal("canary-owned entry must not report CoolingDownNonCanary")
	}

	// Expire term -> production Acquire takes ownership (canaryOnly becomes false).
	now = now.Add(11 * time.Minute)
	route, tok := c.terminalCooldown.Acquire(key)
	if route != PurposeRouteProbe || tok == 0 {
		t.Fatalf("Acquire after canary expiry = (%v, %d), want probe", route, tok)
	}
	if !c.terminalCooldown.CoolingDownNonCanary(key) {
		t.Fatal("in-flight production probe must clear canaryOnly ownership")
	}
	// ClearCanary must NOT drop an entry owned by an in-flight production probe.
	c.terminalCooldown.ClearCanary(key)
	if !c.terminalCooldown.CoolingDown(key) {
		t.Fatal("ClearCanary wiped an in-flight production probe")
	}

	// Failed production probe reopens as production-owned with non-canary reason; ClearCanary still cannot clear it.
	c.terminalCooldown.RecordProbe(key, tok, false)
	if !c.terminalCooldown.CoolingDownNonCanary(key) {
		t.Fatal("reopened failed production probe must remain non-canary owned")
	}
	c.terminalCooldown.ClearCanary(key)
	if !c.terminalCooldown.CoolingDown(key) {
		t.Fatal("ClearCanary wiped a reopened production cooldown")
	}
	snaps := c.TerminalCooldownSnapshots(now.Add(time.Minute))
	if len(snaps) != 1 || snaps[0].Reason() != "probe_failed" {
		t.Fatalf("reopened production cooldown snapshot = %+v, want reason probe_failed", snaps)
	}

	// When production cooldown is disabled, canary ownership stays preserved during half-open probes.
	dis := terminalCooldownBook{Now: func() time.Time { return now }, Cooldown: 10 * time.Minute}
	dis.SetEnabled(false)
	dis.TripCanary(key, "empty_response")
	now = now.Add(11 * time.Minute)
	if r, _ := dis.Acquire(key); r != PurposeRouteProbe {
		t.Fatalf("disabled book canary probe acquire = %v, want probe", r)
	}
	if r2, _ := dis.Acquire(key); r2 != purposeRouteFallback {
		t.Fatalf("disabled book concurrent acquire during canary probe = %v, want fallback", r2)
	}

	// If a production probe aborts locally (ReleaseProbe) before reaching upstream, canaryOnly ownership must be restored.
	rel := terminalCooldownBook{Now: func() time.Time { return now }, Cooldown: 10 * time.Minute}
	rel.TripCanary(key, "empty_response")
	now = now.Add(11 * time.Minute)
	routeRel, tokRel := rel.Acquire(key)
	if routeRel != PurposeRouteProbe || tokRel == 0 {
		t.Fatalf("Acquire for ReleaseProbe test = (%v, %d), want probe", routeRel, tokRel)
	}
	rel.ReleaseProbe(key, tokRel)
	rel.ClearCanary(key)
	if rel.CoolingDown(key) {
		t.Fatal("ClearCanary should clear cooldown after aborted production probe restored canaryOnly ownership")
	}
}
