package stoploss

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/breakerreg"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestEvaluateScopesPrecedenceAndExpiry(t *testing.T) {
	t0 := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	directives := []proto.StopLossDirective{
		{ID: "d-wf", Scope: proto.StopLossScopeWorkflow, Target: "todo:t1", Action: proto.StopLossActionDrain, State: proto.StopLossStateActive, Revision: 1, Reason: "drain workflow"},
		{ID: "d-dir", Scope: proto.StopLossScopeDirection, Target: "dir-eng", Action: proto.StopLossActionDrain, State: proto.StopLossStateActive, Revision: 2},
		{ID: "d-launch", Scope: proto.StopLossScopeLauncher, Target: "Claude", Action: proto.StopLossActionCancel, State: proto.StopLossStateActive, Revision: 3, Reason: "bad launcher"},
		{ID: "d-model", Scope: proto.StopLossScopeModel, Target: "sonnet-4", Action: proto.StopLossActionDrain, State: proto.StopLossStateActive, Revision: 4, ExpiresAt: t0.Add(time.Minute)},
		{ID: "d-mach", Scope: proto.StopLossScopeMachine, Target: "m1", Action: proto.StopLossActionDrain, State: proto.StopLossStateActive, Revision: 5},
		{ID: "d-cleared", Scope: proto.StopLossScopeMachine, Target: "m2", Action: proto.StopLossActionCancel, State: proto.StopLossStateCleared, Revision: 6},
	}

	// Cancel takes precedence over drain when multiple directives match.
	dec := EvaluateSlice(directives, NewTarget().WithWorkflow("todo:t1").WithLauncher("claude"), t0)
	if !dec.Blocked() || !dec.CancelsActive() || dec.Directive().ID != "d-launch" || dec.Reason() != "bad launcher" {
		t.Fatalf("cancel precedence failed: %+v", dec)
	}

	// Drain blocks new starts while allowing in-flight work.
	dec = EvaluateSlice(directives, NewTarget().WithWorkflow("todo:t1").WithLauncher("codex"), t0)
	if !dec.Blocked() || !dec.DrainsNewOnly() || !dec.AllowInFlight() || dec.Directive().ID != "d-wf" {
		t.Fatalf("workflow drain failed: %+v", dec)
	}

	// Direction, model (case-insensitive), and machine scopes match.
	if d := EvaluateSlice(directives, NewTarget().WithDirection("dir-eng"), t0); !d.Blocked() || d.Directive().ID != "d-dir" {
		t.Fatalf("direction match failed: %+v", d)
	}
	if d := EvaluateSlice(directives, NewTarget().WithModel("SONNET-4"), t0); !d.Blocked() || d.Directive().ID != "d-model" {
		t.Fatalf("model match failed: %+v", d)
	}
	if d := EvaluateSlice(directives, NewTarget().WithModel("SONNET-4"), t0.Add(time.Minute)); d.Blocked() {
		t.Fatalf("expired model directive should not match: %+v", d)
	}
	if d := EvaluateSlice(directives, NewTarget().WithMachine("m1"), t0); !d.Blocked() || d.Directive().ID != "d-mach" {
		t.Fatalf("machine match failed: %+v", d)
	}
	if d := EvaluateSlice(directives, NewTarget().WithMachine("m2"), t0); d.Blocked() {
		t.Fatalf("cleared directive must not match: %+v", d)
	}

	// Wildcard matches any non-empty dimension value.
	wild := []proto.StopLossDirective{
		{ID: "d-wild", Scope: proto.StopLossScopeMachine, Target: "*", Action: proto.StopLossActionCancel, State: proto.StopLossStateActive, Revision: 10},
	}
	if d := EvaluateSlice(wild, NewTarget().WithMachine("any-box"), t0); !d.CancelsActive() {
		t.Fatalf("wildcard machine failed: %+v", d)
	}
	if d := EvaluateSlice(wild, NewTarget(), t0); d.Blocked() {
		t.Fatalf("wildcard must not match empty dimension: %+v", d)
	}

	// RootWorkflow inheritance: child todo matches BOTH root workflow directives and direct child directives.
	childTarget := NewTarget().WithWorkflow("todo:child-1").WithRootWorkflow("todo:t1")
	if d := EvaluateSlice(directives, childTarget, t0); !d.Blocked() || d.Directive().ID != "d-wf" {
		t.Fatalf("child todo should inherit root workflow directive, got %+v", d)
	}
	childDirect := []proto.StopLossDirective{
		{ID: "d-child", Scope: proto.StopLossScopeWorkflow, Target: "todo:child-1", Action: proto.StopLossActionCancel, State: proto.StopLossStateActive, Revision: 11},
	}
	if d := EvaluateSlice(childDirect, childTarget, t0); !d.CancelsActive() || d.Directive().ID != "d-child" {
		t.Fatalf("direct child workflow directive should match child target, got %+v", d)
	}
}

func TestControllerLifecycleMonotonicRevisionAndBreakers(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	ctrl := NewController(nil, WithClock(func() time.Time { return now }))

	// Closed summary when no active directives exist.
	snaps := ctrl.BreakerSnapshots(now)
	if len(snaps) != 1 || snaps[0].Name() != BreakerName || snaps[0].State() != breakerreg.StateClosed {
		t.Fatalf("empty breaker snapshots = %+v", snaps)
	}

	// Activate drain directive -> revision 1, breaker paused.
	d1, snap1, err := ctrl.Activate(context.Background(), proto.StopLossDirective{
		Scope: proto.StopLossScopeMachine, Target: "box-1", Action: proto.StopLossActionDrain, Reason: "maintenance",
	}, 5*time.Minute)
	if err != nil {
		t.Fatalf("activate drain: %v", err)
	}
	if d1.Revision != 1 || snap1.Revision != 1 || len(snap1.Directives) != 1 {
		t.Fatalf("unexpected drain activation: d=%+v snap=%+v", d1, snap1)
	}
	if err := ctrl.CheckNewStart(NewTarget().WithMachine("box-1")); !IsBlocked(err) {
		t.Fatalf("expected blocked start error, got %v", err)
	}
	if _, cancel := ctrl.ShouldCancelActive(NewTarget().WithMachine("box-1")); cancel {
		t.Fatal("drain must not cancel active work")
	}
	snaps = ctrl.BreakerSnapshots(now)
	if len(snaps) != 1 || snaps[0].State() != breakerreg.StatePaused {
		t.Fatalf("drain breaker snapshots = %+v, want paused", snaps)
	}

	// Activate cancel directive -> revision 2, breaker open for cancel.
	d2, snap2, err := ctrl.Activate(context.Background(), proto.StopLossDirective{
		Scope: proto.StopLossScopeLauncher, Target: "codex", Action: proto.StopLossActionCancel, Reason: "runaway loop",
	}, 0)
	if err != nil {
		t.Fatalf("activate cancel: %v", err)
	}
	if d2.Revision != 2 || snap2.Revision != 2 {
		t.Fatalf("expected revision 2, got d=%d snap=%d", d2.Revision, snap2.Revision)
	}
	if _, cancel := ctrl.ShouldCancelActive(NewTarget().WithLauncher("codex")); !cancel {
		t.Fatal("cancel directive must cancel active matching work")
	}
	snaps = ctrl.BreakerSnapshots(now)
	if len(snaps) != 2 {
		t.Fatalf("expected 2 active breaker snapshots, got %+v", snaps)
	}

	// Clear drain directive -> revision strictly advances to 3.
	cleared, snap3, found, err := ctrl.Clear(context.Background(), d1.ID, "owner")
	if err != nil || !found {
		t.Fatalf("clear drain: found=%v err=%v", found, err)
	}
	if cleared.Revision != 3 || snap3.Revision != 3 || cleared.State != proto.StopLossStateCleared {
		t.Fatalf("clear must advance revision monotonically: d=%+v snap=%+v", cleared, snap3)
	}
	if err := ctrl.CheckNewStart(NewTarget().WithMachine("box-1")); err != nil {
		t.Fatalf("cleared machine directive still blocked: %v", err)
	}

	// Clear cancel directive -> revision advances to 4 and breakers return to closed.
	cleared2, snap4, found, err := ctrl.Clear(context.Background(), d2.ID, "owner")
	if err != nil || !found || cleared2.Revision != 4 || snap4.Revision != 4 {
		t.Fatalf("clear cancel: found=%v err=%v d=%+v snap=%+v", found, err, cleared2, snap4)
	}
	snaps = ctrl.BreakerSnapshots(now)
	if len(snaps) != 1 || snaps[0].State() != breakerreg.StateClosed {
		t.Fatalf("cleared breaker snapshots = %+v, want closed", snaps)
	}

	// Invalid directive validation fails cleanly.
	if _, _, err := ctrl.Activate(context.Background(), proto.StopLossDirective{Scope: "bogus", Target: "x", Action: proto.StopLossActionDrain}, 0); !errors.Is(err, ErrInvalidDirective) {
		t.Fatalf("expected ErrInvalidDirective, got %v", err)
	}
	// Overlong Clear ID (>128 runes) is rejected with ErrInvalidDirective.
	if _, _, _, err := ctrl.Clear(context.Background(), proto.StopLossDirectiveID(strings.Repeat("a", 129)), "owner"); !errors.Is(err, ErrInvalidDirective) {
		t.Fatalf("expected ErrInvalidDirective for >128 rune id, got %v", err)
	}
	// Clearing an already-cleared directive does not mutate history or bump revision.
	revBefore := ctrl.Snapshot().Revision
	again, snapAgain, foundAgain, err := ctrl.Clear(context.Background(), d1.ID, "other-actor")
	if err != nil || !foundAgain || again.Revision != d1.Revision+2 || snapAgain.Revision != revBefore || again.ClearedBy != "owner" {
		t.Fatalf("second Clear mutated already-cleared row: d=%+v snap=%+v revBefore=%d err=%v", again, snapAgain, revBefore, err)
	}
	// Expire transitions expired active directives and monotonically advances revision.
	expD, _, err := ctrl.Activate(context.Background(), proto.StopLossDirective{
		ID: "sl-mem-exp", Scope: proto.StopLossScopeMachine, Target: "https://user:secret@host.internal/path?token=xyz\nline2",
		Action: proto.StopLossActionDrain, Reason: "leak https://tok:pass@api.example/x?k=1\r\n" + strings.Repeat("r", 200),
	}, time.Minute)
	if err != nil {
		t.Fatalf("activate expD: %v", err)
	}
	// BreakerSnapshots sanitizes URL creds, query params, control chars, and bounds length.
	sanitized := ctrl.BreakerSnapshots(now)
	if len(sanitized) != 1 || strings.Contains(sanitized[0].Scope(), "secret") || strings.Contains(sanitized[0].Scope(), "\n") ||
		strings.Contains(sanitized[0].Reason(), "pass") || strings.Contains(sanitized[0].Reason(), "\n") || len([]rune(sanitized[0].Reason())) > 128 {
		t.Fatalf("breaker snapshot not properly sanitized: %+v", sanitized)
	}
	now = now.Add(2 * time.Minute)
	nExp, expSnap, err := ctrl.Expire(context.Background())
	if err != nil || nExp != 1 || expSnap.Revision <= expD.Revision || len(expSnap.Directives) != 0 {
		t.Fatalf("Expire mismatch: n=%d snap=%+v err=%v", nExp, expSnap, err)
	}
	if !PreservesOwnerCard("outward write") || PreservesOwnerCard("  ") {
		t.Fatal("PreservesOwnerCard mismatch")
	}
}

func TestFenceMonotonicityAndLegacyRelease(t *testing.T) {
	f := NewFence()
	if f.IsReady() {
		t.Fatal("fresh fence must not be ready")
	}

	applied, rev := f.ApplySnapshot(proto.StopLossSnapshot{
		Revision:  5,
		MachineID: wireids.MachineID("m-node"),
		Directives: []proto.StopLossDirective{
			{ID: "d1", Scope: proto.StopLossScopeMachine, Target: "m-node", Action: proto.StopLossActionCancel, State: proto.StopLossStateActive, Revision: 5},
		},
	})
	if !applied || rev != 5 || !f.IsReady() || f.IsLegacy() {
		t.Fatalf("ApplySnapshot(5): applied=%v rev=%d ready=%v legacy=%v", applied, rev, f.IsReady(), f.IsLegacy())
	}
	// Default machine ID from snapshot matches even when target leaves machine empty.
	if _, cancel := f.CancelsActive(NewTarget()); !cancel {
		t.Fatal("expected fence default MachineID to match machine-scoped directive")
	}

	// Stale AND duplicate same-revision snapshots must be rejected after initial sync.
	applied, rev = f.ApplySnapshot(proto.StopLossSnapshot{Revision: 4})
	if applied || rev != 5 {
		t.Fatalf("stale snapshot must be rejected: applied=%v rev=%d", applied, rev)
	}
	applied, rev = f.ApplySnapshot(proto.StopLossSnapshot{Revision: 5, MachineID: wireids.MachineID("m-node")})
	if applied || rev != 5 {
		t.Fatalf("duplicate same-revision snapshot must be rejected: applied=%v rev=%d", applied, rev)
	}
	if _, cancel := f.CancelsActive(NewTarget()); !cancel {
		t.Fatal("stale/duplicate snapshot must not clear active directive")
	}

	// Initial empty revision=0 snapshot must still release a fresh fence cleanly.
	fZero := NewFence()
	if applied0, rev0 := fZero.ApplySnapshot(proto.StopLossSnapshot{Revision: 0, MachineID: wireids.MachineID("m-zero")}); !applied0 || rev0 != 0 || !fZero.IsReady() {
		t.Fatalf("initial rev=0 snapshot must apply and release fence: applied=%v rev=%d ready=%v", applied0, rev0, fZero.IsReady())
	}
	if appliedDup0, _ := fZero.ApplySnapshot(proto.StopLossSnapshot{Revision: 0}); appliedDup0 {
		t.Fatal("second rev=0 snapshot after initial sync must be rejected")
	}

	// Newer empty snapshot (after clear) replaces active set.
	applied, rev = f.ApplySnapshot(proto.StopLossSnapshot{Revision: 6, MachineID: wireids.MachineID("m-node")})
	if !applied || rev != 6 {
		t.Fatalf("ApplySnapshot(6): applied=%v rev=%d", applied, rev)
	}
	if _, blocked := f.BlocksNewStart(NewTarget()); blocked {
		t.Fatal("cleared snapshot should unblock node")
	}

	// Legacy manager release closes Ready immediately.
	legacy := NewFence()
	legacy.MarkLegacyReady()
	if !legacy.IsReady() || !legacy.IsLegacy() {
		t.Fatalf("legacy fence state: ready=%v legacy=%v", legacy.IsReady(), legacy.IsLegacy())
	}
	select {
	case <-legacy.Ready():
	default:
		t.Fatal("legacy Ready channel must be closed")
	}
}

type flakyStopLossStore struct {
	mu        sync.Mutex
	failSnap  bool
	snapCalls int
	snap      proto.StopLossSnapshot
}

func (f *flakyStopLossStore) ActivateStopLossDirective(_ context.Context, req proto.StopLossDirective, _ int64) (proto.StopLossDirective, error) {
	return req, nil
}
func (f *flakyStopLossStore) ClearStopLossDirective(_ context.Context, _ proto.StopLossDirectiveID, _ string) (proto.StopLossDirective, bool, error) {
	return proto.StopLossDirective{}, false, nil
}
func (f *flakyStopLossStore) ActiveStopLossSnapshot(_ context.Context) (proto.StopLossSnapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.snapCalls++
	if f.failSnap {
		return proto.StopLossSnapshot{}, errors.New("db unavailable")
	}
	return f.snap, nil
}
func (f *flakyStopLossStore) ListStopLossDirectives(_ context.Context, _ bool, _ int) ([]proto.StopLossDirective, int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failSnap {
		return nil, 0, errors.New("db unavailable")
	}
	return f.snap.Directives, f.snap.Revision, nil
}
func (f *flakyStopLossStore) ExpireStopLossDirectives(_ context.Context) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failSnap {
		return 0, errors.New("db unavailable")
	}
	return 0, nil
}

func TestControllerUnhydratedFailClosedAutoHealAndSameRevExpiryFilter(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	st := &flakyStopLossStore{
		failSnap: true,
		snap: proto.StopLossSnapshot{
			Revision: 7,
			Directives: []proto.StopLossDirective{
				{
					ID: "sl-no-ttl", Scope: proto.StopLossScopeMachine, Target: "box-blocked",
					Action: proto.StopLossActionDrain, State: proto.StopLossStateActive, Revision: 7, Reason: "no ttl drain",
				},
				{
					ID: "sl-short-ttl", Scope: proto.StopLossScopeMachine, Target: "box-ttl",
					Action: proto.StopLossActionDrain, State: proto.StopLossStateActive, Revision: 6, ExpiresAt: now.Add(time.Minute),
				},
			},
		},
	}
	ctrl := NewController(st, WithClock(func() time.Time { return now }))

	// Initial Hydrate fails during DB outage.
	if _, err := ctrl.Hydrate(t.Context()); err == nil {
		t.Fatal("expected initial Hydrate error while store is failing")
	}
	if ctrl.IsHydrated() {
		t.Fatal("controller must remain unhydrated after failed Hydrate")
	}

	// Unhydrated store-backed controller fails closed on CheckNewStart (as drain), keeps ShouldCancelActive false,
	// and reports breakerreg.StateDegraded ("unhydrated") instead of false StateClosed.
	err := ctrl.CheckNewStart(NewTarget().WithMachine("box-ok"))
	if be, ok := AsBlocked(err); !ok || !be.Decision().DrainsNewOnly() {
		t.Fatalf("unhydrated CheckNewStart must fail closed as drain, got err=%v", err)
	}
	if _, cancel := ctrl.ShouldCancelActive(NewTarget().WithMachine("box-ok")); cancel {
		t.Fatal("unhydrated controller must NOT falsely cancel active sessions")
	}
	snaps := ctrl.BreakerSnapshots(now)
	if len(snaps) != 1 || snaps[0].Name() != BreakerName || snaps[0].Scope() != "store" ||
		snaps[0].State() != breakerreg.StateDegraded || snaps[0].Reason() != "unhydrated" {
		t.Fatalf("unhydrated BreakerSnapshots = %+v, want degraded/unhydrated", snaps)
	}

	// TryHydrate throttles rapid retries within minInterval.
	beforeCalls := st.snapCalls
	if ctrl.TryHydrate(t.Context(), 5*time.Second) {
		t.Fatal("TryHydrate must fail while store is still down")
	}
	if ctrl.TryHydrate(t.Context(), 5*time.Second) {
		t.Fatal("throttled TryHydrate should return false")
	}
	if st.snapCalls != beforeCalls+1 {
		t.Fatalf("TryHydrate was not throttled: calls=%d, want %d", st.snapCalls, beforeCalls+1)
	}

	// Store recovers: Expire auto-heals hydration even when n == 0 (no-TTL directive!).
	st.mu.Lock()
	st.failSnap = false
	st.mu.Unlock()
	if n, snap, err := ctrl.Expire(t.Context()); err != nil || n != 0 || snap.Revision != 7 {
		t.Fatalf("Expire auto-heal: n=%d snap=%+v err=%v", n, snap, err)
	}
	if !ctrl.IsHydrated() {
		t.Fatal("Expire must mark controller hydrated once store recovers")
	}
	if err := ctrl.CheckNewStart(NewTarget().WithMachine("box-blocked")); !IsBlocked(err) {
		t.Fatalf("hydrated controller must block box-blocked, got %v", err)
	}
	if err := ctrl.CheckNewStart(NewTarget().WithMachine("box-ok")); err != nil {
		t.Fatalf("hydrated controller must allow unaffected box-ok, got %v", err)
	}

	// Same-revision Hydrate after local TTL expiry must filter out the expired directive.
	now = now.Add(2 * time.Minute)
	sameRevSnap, err := ctrl.Hydrate(t.Context())
	if err != nil {
		t.Fatalf("same-rev Hydrate: %v", err)
	}
	for _, d := range sameRevSnap.Directives {
		if d.ID == "sl-short-ttl" {
			t.Fatalf("locally expired directive leaked on same-rev Hydrate: %+v", sameRevSnap)
		}
	}

	// List(includeAll=false) also marks a fresh store-backed controller hydrated.
	ctrl2 := NewController(st, WithClock(func() time.Time { return now }))
	if ctrl2.IsHydrated() {
		t.Fatal("fresh store-backed controller must start unhydrated")
	}
	if _, _, err := ctrl2.List(t.Context(), false, 100); err != nil {
		t.Fatalf("List: %v", err)
	}
	if !ctrl2.IsHydrated() {
		t.Fatal("List(includeAll=false) with full result must mark controller hydrated")
	}
}
