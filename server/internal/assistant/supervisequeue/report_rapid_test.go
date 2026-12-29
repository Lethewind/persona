package supervisequeue

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// Model strict deadlines as nanosecond ticks. A restart drops the ordinary
// busy wait, while releasing the busy session leaves both strict clocks alone.
func TestRapidStopBackoff(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		instant := func(tick int) time.Time {
			if tick == 0 {
				return time.Time{}
			}
			return time.Unix(100, int64(tick)).UTC()
		}
		now, floor, retry := 1, 2, 0
		h, _ := Hold{}.DeferUntil(instant(floor), time.Time{})
		check := func() {
			deadline := max(floor, retry)
			if !h.Due(time.Time{}).Equal(instant(deadline)) || h.Pending(instant(now)) != (deadline > now) {
				t.Fatalf("at %d, hold %+v, want breaker %d and retry %d", now, h, floor, retry)
			}
			if deadline != 0 && (!h.Pending(instant(deadline).Add(-1)) || h.Pending(instant(deadline))) {
				t.Fatalf("strict deadline %d rounded or extended: %+v", deadline, h)
			}
		}
		check()
		for range rapid.IntRange(4, 32).Draw(t, "steps") {
			delay := rapid.SampledFrom([]int{0, 1, int(time.Millisecond) - 1, int(time.Millisecond), int(2500 * time.Microsecond)}).Draw(t, "delay")
			switch rapid.IntRange(0, 5).Draw(t, "action") {
			case 0:
				floor = max(floor, now+delay)
				h, _ = h.DeferUntil(instant(now+delay), time.Time{})
			case 1:
				other := Hold{}.Retry(instant(now), time.Duration(delay))
				h = h.Later(other)
				retry = max(retry, now+max(int(time.Millisecond), delay))
			case 2:
				raw, err := h.Defer(instant(now), time.Time{}, "busy").EncodePending([]byte("{}"), nil)
				if err != nil {
					t.Fatal(err)
				}
				var restored Hold
				if err := restored.RestorePending(raw); err != nil {
					t.Fatal(err)
				}
				h = restored
			case 3:
				var released bool
				h, released = h.Defer(instant(now), time.Time{}, "busy").Release([]proto.Session{{SessionID: "busy", Status: proto.StatusIdle}})
				if !released {
					t.Fatal("busy session was not released")
				}
			case 4:
				now += delay
			case 5:
				now = max(now, floor, retry)
				var timed bool
				h, timed = h.Resume(instant(now), time.Duration(delay))
				if !timed {
					t.Fatal("expired backoff did not arm a retry")
				}
				floor, retry = 0, now+max(int(time.Millisecond), delay)
			}
			check()
		}
	})
}

type deliveryMark struct {
	key, hash string
	at        time.Time
}

func readDelivery(m deliveryMark) (string, string, time.Time) {
	return m.key, m.hash, m.at
}

func stampDelivery(_ string, key, hash string, at time.Time) deliveryMark {
	return deliveryMark{key, hash, at}
}

type memberHistory struct {
	rows       map[string]deliveryMark
	unreadable bool
}

func (h *memberHistory) Setting(_ context.Context, _ string, out any) (bool, error) {
	if h.unreadable {
		return false, errors.New("history unavailable")
	}
	*out.(*map[string]deliveryMark) = maps.Clone(h.rows)
	return true, nil
}

func (*memberHistory) PutSetting(context.Context, string, any) error {
	panic("read-only receipt history")
}

// Exercise the same pending slot lookup before and after an ambiguous
// request becomes a receipt. A legacy journal stores the input, not a manifest.
func TestRapidBoundReports(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		since := time.Unix(50, 0).UTC()
		tried := since.Add(time.Second)
		task := rapid.SampledFrom([]string{"task", "task|b", "任务"}).Draw(t, "task")
		old := rapid.SampledFrom([]string{"a", "a@1", "同文"}).Draw(t, "old")
		base := ReportID(task, "blocked", old, "", "", nil)
		event := func(row [3]string) StopReceipt {
			return LeaderMember(row[0], row[1], row[2], since)
		}
		rows := [][3]string{{task, base, old}}
		raw, err := json.Marshal([2]any{nil, rows})
		if err != nil {
			t.Fatal(err)
		}
		members := ""
		if !rapid.Bool().Draw(t, "legacy") {
			members = leaderMembers(rows, event, false)
		}
		book := map[string]bool{}
		RecordStop(book, DoubtedStop, task, "stop", "lead", "assignment", "request", "node", since, tried, string(raw), members)
		store := &memberHistory{rows: map[string]deliveryMark{AssignmentSlot(task): {at: since}}}
		ledger := stops[deliveryMark]{store.rows, readDelivery, stampDelivery}
		open := OpenLeaders(book, event)
		if len(open) != 1 {
			t.Fatalf("lost journal: %v", book)
		}
		if rapid.Bool().Draw(t, "withdraw") {
			if !WithdrawLeaders(book, event) || WithdrawLeaders(book, event) {
				t.Fatal("withdrawal must drop replay authority exactly once")
			}
			open = OpenLeaders(book, event)
		}
		check := func(bound bool) {
			for _, probe := range [][3]string{{task, base, old}, {task + "!", base, old}, {task, base + "!", old}, {task, base, old + "!"}} {
				got := BoundReport(store, "history", open, probe[0], probe[1], probe[2], tried, readDelivery)
				if got != (bound && probe == rows[0]) {
					t.Fatalf("member %q bound=%v, original %q bound=%v", probe, got, rows[0], bound)
				}
			}
		}
		check(true)
		moved := rapid.Bool().Draw(t, "handoff")
		if moved {
			store.rows[AssignmentSlot(task)] = deliveryMark{at: tried.Add(1)}
		}
		check(!moved)
		outcome := rapid.SampledFrom([]string{"pending", "confirmed", "retired"}).Draw(t, "outcome")
		if outcome == "confirmed" {
			landed := make(map[string]bool)
			for token := range open {
				landed[token] = true
			}
			resolved, released := ledger.resolve(open, landed, StopSnapshot{})
			if len(resolved) != 1 || len(released) != 0 {
				t.Fatalf("receipt settlement %v, released %v", resolved, released)
			}
			open = nil
			if MemberDelivered(store.rows, task, base, old, tried.Add(1), since, readDelivery) {
				t.Fatal("receipt consumed a newer observation")
			}
		} else if outcome == "retired" {
			open = nil
		}
		bound := !moved && outcome != "retired"
		check(bound)
		store.unreadable = rapid.Bool().Draw(t, "read failure")
		held := bound || store.unreadable
		pending := map[string]string{base: old}
		detail := map[string]string{base: "original"}
		lookup := func(id string) (string, bool) {
			key, ok := pending[id]
			return key, ok && BoundReport(store, "history", open, task, id, key, tried, readDelivery)
		}
		if ReportGeneration(task, base, old, lookup) != "" {
			t.Fatal("retry left the original slot")
		}
		var previous string
		for i, key := range []string{"second", "third"} {
			generation := ReportGeneration(task, base, key, lookup)
			id := ReportID(task, "blocked", key, "", generation, nil)
			if (id != base) != held || i > 0 && (id != previous) != store.unreadable {
				t.Fatalf("slot %q after %q, held=%v unreadable=%v", id, previous, held, store.unreadable)
			}
			detail[id] = JoinReportDetail(detail[id], key)
			pending[id], previous = key, id
		}
		switch {
		case store.unreadable:
			if len(detail) != 3 || detail[base] != "original" || detail[previous] != "third" {
				t.Fatalf("read failure allowed a merge: %v", detail)
			}
		case bound:
			if len(detail) != 2 || detail[base] != "original" || detail[previous] != "second\n—\nthird" {
				t.Fatalf("old and new reports crossed slots: %v", detail)
			}
		default:
			if len(detail) != 1 || detail[base] != "original\n—\nsecond\n—\nthird" {
				t.Fatalf("unbound reports failed to merge: %v", detail)
			}
		}
	})
}

func TestRapidStopReservation(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		now := time.Unix(100, 0).UTC()
		history := map[string]deliveryMark{}
		ledger := stops[deliveryMark]{history, readDelivery, stampDelivery}
		var pending, last StopReceipt
		var attempts []StopReceipt
		var high, assigned time.Time
		slot, _ := StopFingerprint("task", "lead", "a")
		reserve := func(key string) {
			_, digest := StopFingerprint("task", "lead", key)
			generation := NextReservation(now, history[slot].at, high)
			if !generation.After(high) || generation.Before(now) {
				t.Fatalf("reservation reused generation %v at %v", high, generation)
			}
			high = generation
			pending = StopEvent("task", key, "lead", "owner", generation)
			history[slot] = deliveryMark{key, digest, generation}
			attempts = append(attempts, pending)
		}
		reserve("a")
		for range rapid.IntRange(5, 30).Draw(t, "steps") {
			switch rapid.IntRange(0, 4).Draw(t, "action") {
			case 0:
				reserve(rapid.SampledFrom([]string{"a", "b"}).Draw(t, "key"))
			case 1:
				if high.After(now) {
					now = high
				}
				now = now.Add(1)
				assigned = now
				plan := Assignments{"task": {to: "lead", generation: now}}
				AdvanceAssignments(history, plan, readDelivery, stampDelivery)
				if !history[AssignmentSlot("task")].at.Equal(now) {
					t.Fatal("handoff did not advance the assignment")
				}
				pending, last = StopReceipt{}, StopReceipt{}
			case 2, 3:
				r := attempts[rapid.IntRange(0, len(attempts)-1).Draw(t, "attempt")]
				release := rapid.Bool().Draw(t, "release")
				action := DeliveredStop
				if release {
					action = ReleaseStop
				}
				entries := map[string]bool{}
				RecordStop(entries, action, r.todo, r.key, r.to, r.assignment, "request", "", r.generation, now)
				hadSlot := !history[slot].at.IsZero()
				_, released := ledger.resolve(OpenStops(entries), nil, StopSnapshot{})
				// Only a release in the current assignment can be replayed on an empty slot.
				wantRelease := release && !r.generation.Before(assigned) && (r == pending || !hadSlot)
				if (len(released) == 1) != wantRelease {
					t.Fatalf("release %v, owner %v, result %v", r, pending, released)
				}
				if r == pending {
					if !release {
						last = r
					}
					pending = StopReceipt{}
				}
			case 4:
				history = maps.Clone(history)
				ledger.history = history
			}
			for _, r := range attempts {
				_, hash := StopFingerprint("task", "lead", r.key)
				seen := history[slot]
				owns := OwnsReservation(r.key, hash, r.generation, seen.key, seen.hash, seen.at)
				if owns != (r == pending) {
					t.Fatalf("wrong owner %v at %v, want %v", r, seen, pending)
				}
				known, _, _ := StopKnown(history, "task", r.key, slot, hash, "owner", true, false, readDelivery)
				if known != (r.key == last.key) {
					t.Fatalf("known=%v for %q after receipt %v", known, r.key, last)
				}
			}
		}
	})
}

// A handoff empties the slot. The earlier release must be consumed without
// returning the old event for redelivery, even when its address is reused.
func TestStopReleaseAfterHandoff(t *testing.T) {
	at := time.Unix(100, 0).UTC()
	slot, hash := StopFingerprint("task", "lead", "key")
	history := map[string]deliveryMark{slot: {"key", hash, at}}
	h := stops[deliveryMark]{history, readDelivery, stampDelivery}
	AdvanceAssignments(history, Assignments{"task": {to: "lead", generation: at.Add(1)}}, readDelivery, stampDelivery)
	book := map[string]bool{}
	RecordStop(book, ReleaseStop, "task", "key", "lead", "owner", "request", "", at, at)
	resolved, released := h.resolve(OpenStops(book), nil, StopSnapshot{})
	if _, exists := history[slot]; exists || len(resolved) != 1 || len(released) != 0 {
		t.Fatalf("late release after handoff: history=%v resolved=%d released=%v", history, len(resolved), released)
	}
}
