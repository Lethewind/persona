package cardbook

import (
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestUndecidedTaskApprovalKeepsItsInAppEscalation(t *testing.T) {
	var book Book
	approval := permission("approval")
	put(&book, approval)
	book.RouteAsk(approval, "task", NewLadder("mac", nil, []string{"reviewer"}), start)
	wake := NewWake(approval.ID, "reviewer", approval.CreatedAt, start, true)
	now := start.Add(time.Minute)
	end, move, _ := book.EndWakeUndecided(wake, 2, now, i18n.En)
	if end != WakeReleased || move.Ix.Delegating || move.Ix.Delegate != nil {
		t.Fatalf("release = %v, approval = %+v", end, move.Ix)
	}
	if escalation, ok := book.EscalationOf(approval.ID, "", now); !ok || !escalation.InApp() {
		t.Fatal("missing in-app escalation")
	}
}

func TestStandaloneHoldPausesWhileReviewerWorking(t *testing.T) {
	const (
		hold    = 5 * time.Minute
		busyMax = time.Hour
	)
	holds := NewHolds(hold, busyMax, 2)
	notDead := func(string) bool { return false }

	t.Run("pauses while working and finishes hold after idle", func(t *testing.T) {
		var b Book
		ix := question("ix_pause")
		ix.ExpiresAt = start.Add(2 * time.Hour)
		put(&b, ix)
		if _, got := b.RouteReview(ix, NewReview("", "mac", "rev").For(hold, time.Second), start); got != RouteAttached {
			t.Fatalf("RouteReview = %v, want RouteAttached", got)
		}
		working := &sessionList{state: map[string]string{"rev": stateWorking}}
		idle := &sessionList{state: map[string]string{"rev": "idle"}}

		// Tick past the original hold while the reviewer is working: must stay held.
		out := b.AdvanceOverdue(start.Add(2*hold), holds, working, notDead, "", anyone)
		if len(out.Shown) != 0 {
			t.Fatalf("released while reviewer working: %+v", out.Shown)
		}
		// Another busy tick pushes the hold window forward again.
		pausedAt := start.Add(3 * hold)
		out = b.AdvanceOverdue(pausedAt, holds, working, notDead, "", anyone)
		if len(out.Shown) != 0 {
			t.Fatalf("released on repeated busy tick: %+v", out.Shown)
		}
		// Reviewer becomes idle: the card must remain held for the remaining hold duration.
		out = b.AdvanceOverdue(pausedAt.Add(hold-time.Second), holds, idle, notDead, "", anyone)
		if len(out.Shown) != 0 {
			t.Fatalf("released before hold elapsed after idle: %+v", out.Shown)
		}
		out = b.AdvanceOverdue(pausedAt.Add(hold), holds, idle, notDead, "", anyone)
		if len(out.Shown) != 1 || out.Shown[0].ID != ix.ID {
			t.Fatalf("Shown = %+v, want [%s]", out.Shown, ix.ID)
		}
	})

	t.Run("releases after busyMax when reviewer stays stuck", func(t *testing.T) {
		var b Book
		ix := question("ix_stuck")
		ix.ExpiresAt = start.Add(2 * time.Hour)
		put(&b, ix)
		if _, got := b.RouteReview(ix, NewReview("", "mac", "rev").For(hold, time.Second), start); got != RouteAttached {
			t.Fatalf("RouteReview = %v, want RouteAttached", got)
		}
		working := &sessionList{state: map[string]string{"rev": stateWorking}}

		out := b.AdvanceOverdue(start.Add(busyMax-time.Second), holds, working, notDead, "", anyone)
		if len(out.Shown) != 0 {
			t.Fatalf("released before busyMax: %+v", out.Shown)
		}
		out = b.AdvanceOverdue(start.Add(busyMax), holds, working, notDead, "", anyone)
		if len(out.Shown) != 1 || out.Shown[0].ID != ix.ID {
			t.Fatalf("stuck reviewer not released at busyMax: Shown = %+v", out.Shown)
		}
	})

	t.Run("short-lived bounded card keeps safety window before ExpiresAt", func(t *testing.T) {
		var b Book
		ix := permission("ix_short")
		ix.ExpiresAt = start.Add(6 * time.Minute)
		put(&b, ix)
		if _, got := b.RouteReview(ix, NewReview("", "mac", "rev").For(hold, time.Second), start); got != RouteAttached {
			t.Fatalf("RouteReview = %v, want RouteAttached", got)
		}
		working := &sessionList{state: map[string]string{"rev": stateWorking}}
		idle := &sessionList{state: map[string]string{"rev": "idle"}}

		// Busy for 3m: pause must be clamped so owner keeps ChainExpirySafety before ExpiresAt.
		out := b.AdvanceOverdue(start.Add(3*time.Minute), holds, working, notDead, "", anyone)
		if len(out.Shown) != 0 {
			t.Fatalf("released while working before safety window: %+v", out.Shown)
		}
		safetyCap := ix.ExpiresAt.Add(-cardpolicy.ChainExpirySafety)
		b.mu.Lock()
		until := b.cards[ix.ID].route.StandaloneUntil()
		b.mu.Unlock()
		if until.After(safetyCap) {
			t.Fatalf("StandaloneUntil = %v, exceeded safetyCap %v (ExpiresAt=%v)", until, safetyCap, ix.ExpiresAt)
		}
		// Once idle (at the safety cap), the card must be released before ExpiresAt.
		out = b.AdvanceOverdue(safetyCap, holds, idle, notDead, "", anyone)
		if len(out.Shown) != 1 || out.Shown[0].ID != ix.ID {
			t.Fatalf("short-lived card not released before ExpiresAt: Shown = %+v", out.Shown)
		}
	})

	t.Run("never extends past ExpiresAt and does not release expired card", func(t *testing.T) {
		var b Book
		ix := question("ix_exp")
		ix.ExpiresAt = start.Add(10 * time.Minute)
		put(&b, ix)
		if _, got := b.RouteReview(ix, NewReview("", "mac", "rev").For(hold, time.Second), start); got != RouteAttached {
			t.Fatalf("RouteReview = %v, want RouteAttached", got)
		}
		working := &sessionList{state: map[string]string{"rev": stateWorking}}

		out := b.AdvanceOverdue(start.Add(6*time.Minute), holds, working, notDead, "", anyone)
		if len(out.Shown) != 0 {
			t.Fatalf("released while working before safety window: %+v", out.Shown)
		}
		safetyCap := ix.ExpiresAt.Add(-cardpolicy.ChainExpirySafety)
		b.mu.Lock()
		until := b.cards[ix.ID].route.StandaloneUntil()
		b.mu.Unlock()
		if until.After(safetyCap) {
			t.Fatalf("StandaloneUntil = %v, exceeded safetyCap %v", until, safetyCap)
		}
		// Inside the safety window, even a busy reviewer releases the card so the owner can answer.
		out = b.AdvanceOverdue(safetyCap, holds, working, notDead, "", anyone)
		if len(out.Shown) != 1 || out.Shown[0].ID != ix.ID {
			t.Fatalf("card not released at safety window while working: Shown = %+v", out.Shown)
		}
		// Re-test an already expired card directly: never shown.
		var b2 Book
		ix2 := question("ix_exp2")
		ix2.ExpiresAt = start.Add(10 * time.Minute)
		put(&b2, ix2)
		b2.RouteReview(ix2, NewReview("", "mac", "rev").For(hold, time.Second), start)
		out = b2.AdvanceOverdue(ix2.ExpiresAt, holds, working, notDead, "", anyone)
		if len(out.Shown) != 0 {
			t.Fatalf("released expired card: %+v", out.Shown)
		}
	})

	t.Run("idle reviewer matches original hold behavior", func(t *testing.T) {
		var b Book
		ix := question("ix_idle")
		ix.ExpiresAt = start.Add(2 * time.Hour)
		put(&b, ix)
		if _, got := b.RouteReview(ix, NewReview("", "mac", "rev").For(hold, time.Second), start); got != RouteAttached {
			t.Fatalf("RouteReview = %v, want RouteAttached", got)
		}
		idle := &sessionList{state: map[string]string{"rev": "idle"}}

		out := b.AdvanceOverdue(start.Add(hold-time.Second), holds, idle, notDead, "", anyone)
		if len(out.Shown) != 0 {
			t.Fatalf("released early while idle: %+v", out.Shown)
		}
		out = b.AdvanceOverdue(start.Add(hold), holds, idle, notDead, "", anyone)
		if len(out.Shown) != 1 || out.Shown[0].ID != ix.ID {
			t.Fatalf("idle reviewer not released at hold: Shown = %+v", out.Shown)
		}
	})

	t.Run("dead reviewer releases even if state reports working", func(t *testing.T) {
		var b Book
		ix := question("ix_dead")
		ix.ToolName = "ask_user"
		ix.ExpiresAt = start.Add(2 * time.Hour)
		put(&b, ix)
		if _, got := b.RouteReview(ix, NewReview("", "mac", "rev").For(hold, time.Second), start); got != RouteAttached {
			t.Fatalf("RouteReview = %v, want RouteAttached", got)
		}
		working := &sessionList{state: map[string]string{"rev": stateWorking}}
		dead := func(id string) bool { return id == "rev" }

		out := b.AdvanceOverdue(start.Add(time.Minute), holds, working, dead, i18n.En, anyone)
		if len(out.Shown) != 1 || out.Shown[0].ID != ix.ID || out.Shown[0].Delegate == nil || out.Shown[0].Delegate.Reason != i18n.T(i18n.En, "assistant-supervisors.unreachable") {
			t.Fatalf("dead reviewer not released immediately: Shown = %+v", out.Shown)
		}
	})

	t.Run("unattended failed release is never re-held by a busy tick", func(t *testing.T) {
		var b Book
		ix := permission("ix_unattended_fail")
		ix.ExpiresAt = start.Add(2 * time.Hour)
		put(&b, ix)
		if _, got := b.RouteReview(ix, NewReview("", "mac", "rev").Unattended(), start); got != RouteAttached {
			t.Fatalf("RouteReview = %v, want RouteAttached", got)
		}
		b.mu.Lock()
		b.cards[ix.ID].route.MarkDeliveredAt(start, false)
		b.mu.Unlock()
		w := NewWake(ix.ID, "rev", ix.CreatedAt, start, false)
		if _, carried, released := b.AfterWake(w, true, start.Add(time.Minute)); !carried || !released {
			t.Fatalf("AfterWake = carried:%v released:%v, want true/true", carried, released)
		}
		working := &sessionList{state: map[string]string{"rev": stateWorking}}
		out := b.AdvanceOverdue(start.Add(2*time.Minute), holds, working, notDead, "", anyone)
		if len(out.Shown) != 1 || out.Shown[0].ID != ix.ID {
			t.Fatalf("failed unattended permission was re-held while reviewer working: Shown = %+v", out.Shown)
		}
	})

	t.Run("unbounded unattended permission stays held through expiry", func(t *testing.T) {
		var b Book
		ix := permission("ix_unattended_hold")
		ix.ExpiresAt = start.Add(2 * time.Hour)
		put(&b, ix)
		if _, got := b.RouteReview(ix, NewReview("", "mac", "rev").Unattended(), start); got != RouteAttached {
			t.Fatalf("RouteReview = %v, want RouteAttached", got)
		}
		working := &sessionList{state: map[string]string{"rev": stateWorking}}
		out := b.AdvanceOverdue(start.Add(busyMax+time.Minute), holds, working, notDead, "", anyone)
		if len(out.Shown) != 0 {
			t.Fatalf("unbounded unattended permission released early: %+v", out.Shown)
		}
	})

	t.Run("failed Transfer rolls back across a standalone busy pause", func(t *testing.T) {
		var b Book
		ix := question("ix_xfer_pause")
		ix.ExpiresAt = start.Add(2 * time.Hour)
		c := put(&b, ix)
		if _, got := b.RouteReview(ix, NewReview("", "mac", "lead").For(hold, time.Second), start); got != RouteAttached {
			t.Fatalf("RouteReview = %v, want RouteAttached", got)
		}
		before := c.route.Snapshot()
		failed := b.Transfer("next", start.Add(time.Minute), func(todo, _ string, _ proto.Interaction) string { return "todo-1" })
		busy := &sessionList{state: map[string]string{"next": stateWorking}}
		prevUntil := c.route.StandaloneUntil()
		out := b.AdvanceOverdue(start.Add(2*time.Minute), holds, busy, notDead, "", anyone)
		if len(out.Shown) != 0 {
			t.Fatalf("released during busy pause: %+v", out.Shown)
		}
		if !c.route.StandaloneUntil().After(prevUntil) {
			t.Fatalf("expected busy pause to extend StandaloneUntil past %v, got %v", prevUntil, c.route.StandaloneUntil())
		}
		b.UndoTransfer(failed)
		if !reflect.DeepEqual(c.route.Snapshot(), before) {
			t.Fatalf("UndoTransfer failed after standalone busy pause: got %+v, want %+v", c.route.Snapshot(), before)
		}
	})

	t.Run("failed TakeOver rolls back across a standalone busy pause", func(t *testing.T) {
		var b Book
		ix := question("ix_take_pause")
		ix.ExpiresAt = start.Add(2 * time.Hour)
		c := put(&b, ix)
		if _, got := b.RouteReview(ix, NewReview("", "mac", "gone").For(hold, time.Second), start); got != RouteAttached {
			t.Fatalf("RouteReview = %v, want RouteAttached", got)
		}
		before := c.route.Snapshot()
		w := NewWake(ix.ID, "gone", ix.CreatedAt, start, false)
		found, _, taken := b.TakeOver(w, ix, "mac", NewReviewer("main", "mac", ""), "mac", b.Ownership(), start.Add(time.Minute), func(a, b string) bool { return a == b })
		if found != TakeoverQueue {
			t.Fatalf("TakeOver = %v, want TakeoverQueue", found)
		}
		busy := &sessionList{state: map[string]string{"main": stateWorking}}
		prevUntil := c.route.StandaloneUntil()
		out := b.AdvanceOverdue(start.Add(2*time.Minute), holds, busy, notDead, "", anyone)
		if len(out.Shown) != 0 {
			t.Fatalf("released during busy pause: %+v", out.Shown)
		}
		if !c.route.StandaloneUntil().After(prevUntil) {
			t.Fatalf("expected busy pause to extend StandaloneUntil past %v, got %v", prevUntil, c.route.StandaloneUntil())
		}
		b.PutBack(taken)
		if !reflect.DeepEqual(c.route.Snapshot(), before) {
			t.Fatalf("PutBack failed after standalone busy pause: got %+v, want %+v", c.route.Snapshot(), before)
		}
	})

	t.Run("wake remains bound during extended pause for Woken, TakeOver, and failed unattended release", func(t *testing.T) {
		var b Book
		ix := permission("ix_wake_ext")
		ix.ExpiresAt = start.Add(2 * time.Hour)
		put(&b, ix)
		if _, got := b.RouteReview(ix, NewReview("", "mac", "rev").For(hold, time.Second).Unattended(), start); got != RouteAttached {
			t.Fatalf("RouteReview = %v, want RouteAttached", got)
		}
		working := &sessionList{state: map[string]string{"rev": stateWorking}}
		// Pause at +4m extends StandaloneUntil from +5m to +9m.
		out := b.AdvanceOverdue(start.Add(4*time.Minute), holds, working, notDead, "", anyone)
		if len(out.Shown) != 0 {
			t.Fatalf("released during busy pause: %+v", out.Shown)
		}
		w := NewWake(ix.ID, "rev", ix.CreatedAt, start, false)
		// Past original +5m deadline (+6m < +9m): wake still binds.
		if _, ok := b.Woken(w, start.Add(6*time.Minute)); !ok {
			t.Fatal("Woken returned false during extended pause window")
		}
		// At extended deadline (+9m): wake expires.
		if _, ok := b.Woken(w, start.Add(9*time.Minute)); ok {
			t.Fatal("Woken returned true at extended pause deadline")
		}
		// TakeOver during extension succeeds and PutBack restores cleanly.
		found, _, taken := b.TakeOver(w, ix, "mac", NewReviewer("main", "mac", ""), "mac", b.Ownership(), start.Add(6*time.Minute), func(a, b string) bool { return a == b })
		if found != TakeoverQueue {
			t.Fatalf("TakeOver during extended pause = %v, want TakeoverQueue", found)
		}
		b.PutBack(taken)
		// Failed unattended wake during extension releases immediately, rejects stale earlier wakes, and is never re-held.
		b.mu.Lock()
		b.cards[ix.ID].route.MarkDeliveredAt(start, false)
		b.mu.Unlock()
		if _, carried, rel := b.AfterWake(w, true, start.Add(7*time.Minute)); !carried || !rel {
			t.Fatalf("AfterWake during extended pause = carried:%v released:%v, want true/true", carried, rel)
		}
		if _, ok := b.Woken(w, start.Add(6*time.Minute)); ok {
			t.Fatal("Woken returned true for an out-of-order earlier timestamp after explicit release")
		}
		out = b.AdvanceOverdue(start.Add(6*time.Minute), holds, working, notDead, "", anyone)
		if len(out.Shown) != 1 || out.Shown[0].ID != ix.ID {
			t.Fatalf("failed unattended release during extension was not released on out-of-order busy tick: Shown = %+v", out.Shown)
		}
	})

	t.Run("short-lived 180s and 90s bounded cards release at safety line while busy", func(t *testing.T) {
		working := &sessionList{state: map[string]string{"rev": stateWorking}}
		idle := &sessionList{state: map[string]string{"rev": "idle"}}

		// 180s TTL -> initial hold 90s, safety line at 60s (180s - 120s).
		var b180 Book
		ix180 := permission("ix_ttl_180")
		ix180.ExpiresAt = start.Add(180 * time.Second)
		put(&b180, ix180)
		if _, got := b180.RouteReview(ix180, NewReview("", "mac", "rev").For(hold, 30*time.Second), start); got != RouteAttached {
			t.Fatalf("RouteReview 180s = %v, want RouteAttached", got)
		}
		if out := b180.AdvanceOverdue(start.Add(59*time.Second), holds, working, notDead, "", anyone); len(out.Shown) != 0 {
			t.Fatalf("180s card released before safety line (59s): %+v", out.Shown)
		}
		if out := b180.AdvanceOverdue(start.Add(60*time.Second), holds, working, notDead, "", anyone); len(out.Shown) != 1 || out.Shown[0].ID != ix180.ID {
			t.Fatalf("180s card not released at 60s safety line while busy: %+v", out.Shown)
		}

		// Idle reviewer on 180s card keeps existing idle hold until 90s.
		var b180Idle Book
		ix180Idle := permission("ix_ttl_180_idle")
		ix180Idle.ExpiresAt = start.Add(180 * time.Second)
		put(&b180Idle, ix180Idle)
		if _, got := b180Idle.RouteReview(ix180Idle, NewReview("", "mac", "rev").For(hold, 30*time.Second), start); got != RouteAttached {
			t.Fatalf("RouteReview 180s idle = %v, want RouteAttached", got)
		}
		if out := b180Idle.AdvanceOverdue(start.Add(60*time.Second), holds, idle, notDead, "", anyone); len(out.Shown) != 0 {
			t.Fatalf("180s idle card released early at 60s: %+v", out.Shown)
		}
		if out := b180Idle.AdvanceOverdue(start.Add(90*time.Second), holds, idle, notDead, "", anyone); len(out.Shown) != 1 {
			t.Fatalf("180s idle card not released at 90s: %+v", out.Shown)
		}

		// 90s TTL -> initial hold 45s, already inside 120s safety window: releases on first busy tick.
		var b90 Book
		ix90 := permission("ix_ttl_90")
		ix90.ExpiresAt = start.Add(90 * time.Second)
		put(&b90, ix90)
		if _, got := b90.RouteReview(ix90, NewReview("", "mac", "rev").For(hold, 30*time.Second), start); got != RouteAttached {
			t.Fatalf("RouteReview 90s = %v, want RouteAttached", got)
		}
		if out := b90.AdvanceOverdue(start.Add(30*time.Second), holds, working, notDead, "", anyone); len(out.Shown) != 1 || out.Shown[0].ID != ix90.ID {
			t.Fatalf("90s card not released immediately on busy tick inside safety window: %+v", out.Shown)
		}
	})
}
