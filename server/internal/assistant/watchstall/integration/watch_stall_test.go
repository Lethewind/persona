package integration_test

import (
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// These black-box cases reproduce the root package's watch-stall Service scenarios through the
// public assistant.Service surface and the durable Store. They assert the persisted stuck ledger
// (the observable outcome of a sweep), not unexported signals or digest internals.

// Past max_wait with the unchanged detector isolated: one wake, then one escalation after the
// configured window, and no repeat on a later pass.
func TestMaxWaitWakesThenEscalatesOnce(t *testing.T) {
	now := time.Now().UTC()
	parkAt := now.Add(-5 * time.Hour)
	st := newStallStore()
	seedSettings(t, st, map[string]any{
		"watch_stall_escalate_minutes": 1,
		"watch_stall_after_minutes":    0,
	})
	seedParkedWatch(t, st, "todo1", parkedSpec(now, parkAt, parkAt, 4*3600, 0, "a"), "conv_lead")

	sweepUntil(t, st, func(l map[string]ledgerIncident) bool {
		i := l["todo1"]
		return i.Cause == "watch_max_wait"
	})
	first := ledger(t, st)["todo1"]
	if first.Detail == "" || !strings.Contains(first.Detail, "maximum wait") {
		t.Fatalf("detail lacks bound explanation: %q", first.Detail)
	}
	if first.EscalateAfterSeconds != 60 {
		t.Fatalf("escalate window=%d want 60", first.EscalateAfterSeconds)
	}

	// Rewind the wake past the one-minute window and sweep again: escalate once.
	first.WokeAt = time.Now().UTC().Add(-2 * time.Minute)
	setLedger(t, st, map[string]ledgerIncident{"todo1": first})
	sweepUntil(t, st, func(l map[string]ledgerIncident) bool {
		return l["todo1"].EscalatedAt != nil
	})
	esc := ledger(t, st)["todo1"]
	if esc.EscalatedAt == nil {
		t.Fatal("escalation missing")
	}

	// Another pass must not move or repeat the escalation.
	sweepOnce(t, st)
	again := ledger(t, st)["todo1"]
	if again.EscalatedAt == nil || !again.EscalatedAt.Equal(*esc.EscalatedAt) {
		t.Fatalf("escalation repeated/moved: %v vs %v", again.EscalatedAt, esc.EscalatedAt)
	}
}

// An unchanged reading past stall_after fires before max_wait and names the frozen hash. The
// seeded observation has a confirming repeat poll (CheckedAt after LastChangeAt); a single first
// reading must not fire (covered by the pure unit gate).
func TestUnchangedReadingWakesBeforeMaxWait(t *testing.T) {
	now := time.Now().UTC()
	changeAt := now.Add(-2 * time.Hour)
	repeatAt := changeAt.Add(30 * time.Minute) // a later successful poll returning the same hash
	st := newStallStore()
	seedSettings(t, st, nil)
	seedParkedWatch(t, st, "todo1", parkSpec{
		parkAt: changeAt, until: now.Add(12 * time.Hour),
		checkedAt: repeatAt, changeAt: changeAt,
		maxWaitS: 24 * 3600, stallAfterS: 3600, hash: "bbbb",
	}, "conv_lead")

	sweepUntil(t, st, func(l map[string]ledgerIncident) bool { return l["todo1"].Cause != "" })
	inc := ledger(t, st)["todo1"]
	if inc.Cause != "watch_unchanged" {
		t.Fatalf("cause=%s want watch_unchanged", inc.Cause)
	}
	if !strings.Contains(inc.Key, "watch_stall@") {
		t.Fatalf("key=%q want watch_stall key", inc.Key)
	}
	if !strings.Contains(inc.Detail, "unchanged") || !strings.Contains(inc.Detail, "running") {
		t.Fatalf("detail lacks unchanged reading: %q", inc.Detail)
	}
}

// Master switch off: no ledger incident even far past both bounds.
func TestDisabledRaisesNothing(t *testing.T) {
	now := time.Now().UTC()
	parkAt := now.Add(-10 * time.Hour)
	off := false
	st := newStallStore()
	seedSettings(t, st, map[string]any{"watch_stall_guard": &off})
	seedParkedWatch(t, st, "todo1", parkedSpec(now, parkAt, parkAt, 3600, 600, "c"), "conv_lead")

	sweepOnce(t, st)
	if l := ledger(t, st); len(l) != 0 {
		t.Fatalf("guard off still wrote incidents: %s", mustJSON(t, l))
	}
}

// Supervisor acts within the window: the incident is marked handled and never escalates.
func TestHandledBySupervisorDoesNotEscalate(t *testing.T) {
	now := time.Now().UTC()
	parkAt := now.Add(-5 * time.Hour)
	st := newStallStore()
	seedSettings(t, st, map[string]any{
		"watch_stall_escalate_minutes": 1,
		"watch_stall_after_minutes":    0,
	})
	seedParkedWatch(t, st, "todo1", parkedSpec(now, parkAt, parkAt, 4*3600, 0, "d"), "conv_lead")
	sweepUntil(t, st, func(l map[string]ledgerIncident) bool { return l["todo1"].Cause != "" })

	inc := ledger(t, st)["todo1"]
	inc.WokeAt = time.Now().UTC().Add(-2 * time.Minute)
	setLedger(t, st, map[string]ledgerIncident{"todo1": inc})

	// The supervisor followed up after the wake: durable FollowedUpAt.
	acted := time.Now().UTC()
	st.mu.Lock()
	st.supervision[0].FollowedUpAt = &acted
	st.mu.Unlock()

	sweepUntil(t, st, func(l map[string]ledgerIncident) bool { return l["todo1"].HandledAt != nil })
	out := ledger(t, st)["todo1"]
	if out.HandledAt == nil || out.EscalatedAt != nil {
		t.Fatalf("want handled only, got handled=%v escalated=%v", out.HandledAt, out.EscalatedAt)
	}
}

// A single first reading with no confirming repeat poll must not raise unchanged even when the
// wall-clock stretch is past stall_after; max_wait is kept far away so only the unchanged rule is
// in play.
func TestSingleReadingDoesNotRaiseUnchanged(t *testing.T) {
	now := time.Now().UTC()
	changeAt := now.Add(-2 * time.Hour)
	st := newStallStore()
	seedSettings(t, st, nil)
	// checkedAt == changeAt: exactly one successful observation.
	seedParkedWatch(t, st, "todo1", parkSpec{
		parkAt: changeAt, until: now.Add(12 * time.Hour),
		checkedAt: changeAt, changeAt: changeAt,
		maxWaitS: 24 * 3600, stallAfterS: 3600, hash: "cccc",
	}, "conv_lead")

	sweepOnce(t, st)
	if l := ledger(t, st); len(l) != 0 {
		t.Fatalf("single reading raised a stall incident: %s", mustJSON(t, l))
	}
}

// The reading moves after the first stall: the old stretch clears and a fresh one is not due yet.
func TestChangedReadingStartsNewStretch(t *testing.T) {
	now := time.Now().UTC()
	first := now.Add(-3 * time.Hour)
	confirmed := first.Add(30 * time.Minute) // repeat poll confirming the first frozen hash
	st := newStallStore()
	seedSettings(t, st, nil)
	seedParkedWatch(t, st, "todo1", parkSpec{
		parkAt: first, until: now.Add(12 * time.Hour),
		checkedAt: confirmed, changeAt: first,
		maxWaitS: 24 * 3600, stallAfterS: 3600, hash: "1111",
	}, "conv_lead")
	sweepUntil(t, st, func(l map[string]ledgerIncident) bool { return l["todo1"].Cause == "watch_unchanged" })

	// New hash and a recent observation clock: the moved reading is fresh.
	moved := now.Add(-time.Minute)
	setReviewRaw(t, st, "todo1", parkReviewRaw(t, parkSpec{
		parkAt: first, until: now.Add(12 * time.Hour), checkedAt: moved, changeAt: moved,
		maxWaitS: 24 * 3600, stallAfterS: 3600, hash: "2222",
	}))
	sweepOnce(t, st)
	l := ledger(t, st)
	if inc, ok := l["todo1"]; ok {
		// The old incident is pruned because the current watch no longer stalls.
		t.Fatalf("fresh reading still keeps stale incident: %s", mustJSON(t, inc))
	}
}

// A watch that never produced an observation (the review carries no watch_observation at all)
// still raises the parkAt-clock max_wait incident once the bound passes. This is the F1 regression:
// the guard used to drop the watch at the nil observation gate and stay silent until until.
func TestMaxWaitFiresWithoutAnyObservation(t *testing.T) {
	now := time.Now().UTC()
	parkAt := now.Add(-5 * time.Hour)
	st := newStallStore()
	seedSettings(t, st, map[string]any{
		"watch_stall_escalate_minutes": 1,
		"watch_stall_after_minutes":    0,
	})
	seedParkedWatch(t, st, "todo_noobs", parkSpec{
		parkAt: parkAt, until: now.Add(12 * time.Hour),
		maxWaitS: 4 * 3600, noObservation: true,
	}, "conv_lead")

	sweepUntil(t, st, func(l map[string]ledgerIncident) bool {
		return l["todo_noobs"].Cause == "watch_max_wait"
	})
	inc := ledger(t, st)["todo_noobs"]
	if !strings.Contains(inc.Detail, "maximum wait") {
		t.Fatalf("detail lacks bound explanation: %q", inc.Detail)
	}
	if strings.Contains(inc.Detail, "Latest reading") {
		t.Fatalf("detail must not invent a reading: %q", inc.Detail)
	}

	// Before the bound the same unobserved watch stays silent.
	early := newStallStore()
	seedSettings(t, early, map[string]any{
		"watch_max_wait_minutes":    30,
		"watch_stall_after_minutes": 0,
	})
	seedParkedWatch(t, early, "todo_early", parkSpec{
		parkAt: now.Add(-29 * time.Minute), until: now.Add(12 * time.Hour),
		noObservation: true,
	}, "conv_lead")
	sweepOnce(t, early)
	if l := ledger(t, early); len(l) != 0 {
		t.Fatalf("unobserved watch fired max_wait before the bound: %s", mustJSON(t, l))
	}
}

func TestMaxWaitWithUnreadAgentMachine(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Microsecond)
	at := now.Add(-3 * time.Hour)
	st := newStallStore()
	seedSettings(t, st, map[string]any{"watch_max_wait_minutes": 120})
	seed := func(id string, spec parkSpec) { seedParkedWatch(t, st, id, spec, "conv_lead") }
	single := parkedSpec(now, at, at, 0, 3600, "same")
	seed("single", single)
	missing := single
	missing.noObservation = true
	missing.maxWaitS = 3600
	seed("missing", missing)
	both := single
	both.checkedAt = at.Add(time.Minute)
	seed("both", both)
	early := single
	early.maxWaitS = 6 * 3600
	seed("early", early)
	early.checkedAt = both.checkedAt
	seed("unchanged_only", early)
	early.maxWaitS = -1
	seed("max_off", early)
	expired := single
	expired.until = now
	seed("expired", expired)
	matched := single
	matched.hit = true
	seed("hit", matched)
	disabled := single
	disabled.stopped = true
	seed("stopped", disabled)

	// Only the agents' machine fails, distinct from the watch and supervisor machines.
	st.todos = append(st.todos, db.TodoRow{ID: "plain", CreatedAt: at, UpdatedAt: at, Origin: "conv1"})
	st.supervision = append(st.supervision, db.TodoSupervisionRow{TodoID: "plain", Supervisor: "conv_lead", UpdatedAt: at})
	for _, todo := range st.todos {
		st.agents = append(st.agents, db.TodoAgentRow{TodoID: todo.ID, MachineID: "remote", SessionID: todo.ID, LinkedAt: at})
	}

	sweep := func() map[string]ledgerIncident {
		// A deleted task is pruned on every sweep, even when all live tasks stay quiet.
		before := ledger(t, st)
		before["deleted"] = ledgerIncident{Key: "old"}
		setLedger(t, st, before)
		svc, hub := newStallService(t, st)
		runStartupSweep(t, svc, func() bool {
			_, pending := ledger(t, st)["deleted"]
			return !pending
		})
		if !hub.remoteListFailed.Load() {
			t.Fatal("expected a failed session list on the agent machine")
		}
		return ledger(t, st)
	}
	prior := ledgerIncident{Cause: "watch_unchanged", Key: "previous", WokeAt: at}
	setLedger(t, st, map[string]ledgerIncident{"early": prior})
	first := sweep()
	stamp := at.Format(time.RFC3339Nano)
	for _, id := range []string{"missing", "single"} {
		if i := first[id]; i.Cause != "watch_max_wait" || i.Key != "watch_max_wait@"+stamp || i.WokeAt.IsZero() {
			t.Errorf("%s: expected a max-wait wake, got %+v", id, i)
		}
	}
	if i := first["both"]; i.Cause != "watch_unchanged" || i.Key != "watch_stall@"+stamp+"@same" || i.WokeAt.IsZero() {
		t.Errorf("both bounds due: expected the unchanged key, got %+v", i)
	}
	if len(first) != 4 || first["early"] != prior {
		t.Fatalf("expected three wakes and the unread incident, got %s", mustJSON(t, first))
	}
	if again := sweep(); !maps.Equal(first, again) {
		t.Fatalf("repeat sweep changed incidents: %s -> %s", mustJSON(t, first), mustJSON(t, again))
	}
}

// Setting default 30m drives detection when the watch omits its own bounds; 0 disables unchanged.
func TestSettingDefaultDrivesDetection(t *testing.T) {
	now := time.Now().UTC()
	settings := map[string]any{
		"watch_max_wait_minutes":    30,
		"watch_stall_after_minutes": 0,
	}

	// 29 minutes in: the 30m setting has not fired.
	early := newStallStore()
	seedSettings(t, early, settings)
	at29 := now.Add(-29 * time.Minute)
	seedParkedWatch(t, early, "todo_early", parkedSpec(now, at29, at29, 0, 0, "3333"), "conv_lead")
	sweepOnce(t, early)
	if l := ledger(t, early); len(l) != 0 {
		t.Fatalf("setting fired at 29m: %s", mustJSON(t, l))
	}

	// 31 minutes in: the setting value is the effective bound.
	late := newStallStore()
	seedSettings(t, late, settings)
	at31 := now.Add(-31 * time.Minute)
	seedParkedWatch(t, late, "todo_late", parkedSpec(now, at31, at31, 0, 0, "3333"), "conv_lead")
	sweepUntil(t, late, func(l map[string]ledgerIncident) bool { return l["todo_late"].Cause != "" })
	if got := ledger(t, late)["todo_late"].Cause; got != "watch_max_wait" {
		t.Fatalf("cause=%s want watch_max_wait", got)
	}
}

// A per-watch 2h value overrides the 30m setting: silent at 31m, fires past 2h.
func TestPerWatchOverridesSetting(t *testing.T) {
	now := time.Now().UTC()
	parkAt := now.Add(-3 * time.Hour)
	st := newStallStore()
	seedSettings(t, st, map[string]any{
		"watch_max_wait_minutes":    30,
		"watch_stall_after_minutes": 0,
	})
	seedParkedWatch(t, st, "todo1", parkedSpec(now, parkAt, parkAt, 2*3600, 0, "4444"), "conv_lead")

	// At 31 minutes the per-watch 2h bound wins: no incident. The seeded park is already 3h old,
	// so instead verify the resolution via a fresh 31m park below; here assert it fires at 2h+.
	sweepUntil(t, st, func(l map[string]ledgerIncident) bool { return l["todo1"].Cause != "" })
	if got := ledger(t, st)["todo1"].Cause; got != "watch_max_wait" {
		t.Fatalf("cause=%s want watch_max_wait", got)
	}

	// A 31-minute park with the same 2h override must be silent.
	st2 := newStallStore()
	seedSettings(t, st2, map[string]any{
		"watch_max_wait_minutes":    30,
		"watch_stall_after_minutes": 0,
	})
	at31 := now.Add(-31 * time.Minute)
	seedParkedWatch(t, st2, "todo2", parkedSpec(now, at31, at31, 2*3600, 0, "5555"), "conv_lead")
	sweepOnce(t, st2)
	if l := ledger(t, st2); len(l) != 0 {
		t.Fatalf("per-watch override did not hold at 31m: %s", mustJSON(t, l))
	}
}
