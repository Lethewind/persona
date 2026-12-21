package codexdaemon

import (
	"sort"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// TestRapidJoinQueueLifecycle models the bounded background-join dispatcher
// against an independent queue model: enqueue dedupes, Start counts never
// exceed the concurrency cap, Pop is FIFO over unique ids, and Finish releases
// a worker.
func TestRapidJoinQueueLifecycle(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		limit := rapid.IntRange(1, 5).Draw(t, "limit")
		q := NewJoinQueue(limit)

		wantQueued := map[string]bool{}
		var wantOrder []string
		active := 0

		for step := 0; step < 200; step++ {
			switch rapid.IntRange(0, 2).Draw(t, "op") {
			case 0: // enqueue a batch
				n := rapid.IntRange(0, 6).Draw(t, "batch")
				ids := make([]string, n)
				for i := range ids {
					ids[i] = rapid.SampledFrom([]string{"a", "b", "c", "d", ""}).Draw(t, "id")
				}
				start := q.Enqueue(ids)
				for _, id := range ids {
					if id == "" || wantQueued[id] {
						continue
					}
					wantQueued[id] = true
					wantOrder = append(wantOrder, id)
				}
				// The book starts exactly the workers the cap and queue allow.
				if q.Active() != active+start {
					t.Fatalf("active=%d want %d+%d after enqueue", q.Active(), active, start)
				}
				active += start
				if active > limit {
					t.Fatalf("active %d exceeds cap %d", active, limit)
				}
			case 1: // a worker loops and pops the next id
				id, ok := q.Pop()
				if !ok {
					if len(wantOrder) != 0 {
						t.Fatal("Pop reported empty while the model queue is nonempty")
					}
					continue
				}
				if len(wantOrder) == 0 || id != wantOrder[0] {
					t.Fatalf("Pop=%q want FIFO head %v", id, wantOrder)
				}
				wantOrder = wantOrder[1:]
				delete(wantQueued, id)
			case 2: // a worker finishes
				if active == 0 {
					continue
				}
				q.Finish()
				active--
			}
			if q.Pending() != len(wantOrder) {
				t.Fatalf("pending=%d want %d", q.Pending(), len(wantOrder))
			}
		}
	})
}

// TestRapidSortReadOrderInvariants checks the refresh read ordering against
// an independent comparator: busy threads first, then oldest read/cut, with
// stable preservation of the loaded-list order for exact ties.
func TestRapidSortReadOrderInvariants(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		n := rapid.IntRange(1, 12).Draw(t, "n")
		ids := make([]string, n)
		facts := map[string]ReadFact{}
		base := time.Unix(1_700_000_000, 0)
		for i := 0; i < n; i++ {
			id := string(rune('a' + i))
			ids[i] = id
			facts[id] = ReadFact{
				Busy: rapid.Bool().Draw(t, "busy"),
				Read: base.Add(time.Duration(rapid.IntRange(0, 1000).Draw(t, "read")) * time.Second),
				Cut:  base.Add(time.Duration(rapid.IntRange(0, 1000).Draw(t, "cut")) * time.Second),
			}
		}
		original := append([]string(nil), ids...)
		SortReadOrder(ids, facts)

		// Oracle: the same comparator via sort.SliceStable.
		want := append([]string(nil), original...)
		sort.SliceStable(want, func(i, j int) bool {
			fi, fj := facts[want[i]], facts[want[j]]
			if fi.Busy != fj.Busy {
				return fi.Busy
			}
			if c := fi.Read.Compare(fj.Read); c != 0 {
				return c < 0
			}
			return fi.Cut.Before(fj.Cut)
		})
		if len(ids) != len(want) {
			t.Fatal("length changed")
		}
		for i := range ids {
			if ids[i] != want[i] {
				t.Fatalf("order=%v want %v", ids, want)
			}
		}
		// Every id survives exactly once.
		seen := map[string]int{}
		for _, id := range ids {
			seen[id]++
		}
		if len(seen) != n {
			t.Fatalf("ids not preserved: %v", ids)
		}
		for id, c := range seen {
			if c != 1 {
				t.Fatalf("id %s count %d", id, c)
			}
		}
	})
}

// TestRapidErrorAndStatusPredicates pins the one-line classification rules
// over generated codes/messages.
// TestRapidQueueControlsOracle checks Edit/SendNow against the independent
// boolean conjunction of the documented affordance rules.
func TestRapidQueueControlsOracle(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		hasWire := rapid.Bool().Draw(t, "wire")
		topLevel := rapid.Bool().Draw(t, "top")
		interrupted := rapid.Bool().Draw(t, "interrupted")
		turnEmpty := rapid.Bool().Draw(t, "turnEmpty")
		working := rapid.Bool().Draw(t, "working")
		blocked := rapid.Bool().Draw(t, "blocked")

		edit, sendNow := OwnerQueueControls(hasWire, topLevel, interrupted, turnEmpty, working, blocked)
		wantOpen := hasWire && topLevel
		if edit != wantOpen {
			t.Fatalf("edit=%v want %v", edit, wantOpen)
		}
		wantSend := wantOpen && interrupted && turnEmpty && !working && !blocked
		if sendNow != wantSend {
			t.Fatalf("sendNow=%v want %v", sendNow, wantSend)
		}
	})
}

// TestRapidInteractionIDStableAndDistinct pins the hash identity: identical
// inputs yield the identical id, and changing any bound field changes it.
func TestRapidInteractionIDStableAndDistinct(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		machine := rapid.StringMatching(`m-[a-z0-9]{4}`).Draw(t, "machine")
		instance := rapid.StringMatching(`i-[a-z0-9]{4}`).Draw(t, "instance")
		generation := rapid.StringMatching(`g-[a-z0-9]{4}`).Draw(t, "generation")
		thread := rapid.StringMatching(`th-[a-z0-9]{4}`).Draw(t, "thread")
		key := rapid.StringMatching(`k-[a-z0-9]{4}`).Draw(t, "key")

		id := InteractionID(machine, instance, generation, thread, key)
		if len(id) != len("codex-")+64 {
			t.Fatalf("id length=%d", len(id))
		}
		if InteractionID(machine, instance, generation, thread, key) != id {
			t.Fatal("same inputs must produce the same id")
		}
		variants := [][5]string{
			{machine + "x", instance, generation, thread, key},
			{machine, instance + "x", generation, thread, key},
			{machine, instance, generation + "x", thread, key},
			{machine, instance, generation, thread + "x", key},
			{machine, instance, generation, thread, key + "x"},
		}
		for _, v := range variants {
			if InteractionID(v[0], v[1], v[2], v[3], v[4]) == id {
				t.Fatalf("bound field change %v did not change the id", v)
			}
		}
	})
}

// TestRapidOwnerSelectionOracle checks both owner-selection rules against an
// independent model over generated candidate facts.
func TestRapidOwnerSelectionOracle(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		home := "h"
		other := "other"
		n := rapid.IntRange(0, 6).Draw(t, "n")
		cands := make([]RemoteOwnerFact, n)
		qualifying := 0
		controlReady := false
		readyNonControl := 0
		for i := range cands {
			id := rapid.StringMatching(`i-[a-z0-9]{3}`).Draw(t, "id")
			h := rapid.SampledFrom([]string{home, other}).Draw(t, "home")
			known := rapid.Bool().Draw(t, "known")
			ready := rapid.Bool().Draw(t, "ready")
			hasWire := rapid.Bool().Draw(t, "wire")
			prov := rapid.Bool().Draw(t, "prov")
			control := rapid.Bool().Draw(t, "control")
			cands[i] = NewRemoteOwnerFact(id, h, known, ready, hasWire, prov, control)
			if h == home && known && ready && !prov {
				qualifying++
			}
			if h == home && ready && hasWire {
				if control {
					controlReady = true
				} else {
					readyNonControl++
				}
			}
		}

		sel, _ := SelectThreadOwner(home, "th", cands)
		switch {
		case qualifying >= 2:
			if sel != OwnerAmbiguous {
				t.Fatalf("thread sel=%v want ambiguous (q=%d)", sel, qualifying)
			}
		case qualifying == 1:
			if sel != OwnerOne {
				t.Fatalf("thread sel=%v want one", sel)
			}
		default:
			if sel != OwnerNone {
				t.Fatalf("thread sel=%v want none", sel)
			}
		}

		ssel, sid := SelectSharedRemote(home, cands)
		switch {
		case controlReady:
			if ssel != OwnerOne || sid == "" {
				t.Fatalf("shared sel=%v id=%q want control winner", ssel, sid)
			}
		case readyNonControl == 1:
			if ssel != OwnerOne || sid == "" {
				t.Fatalf("shared sel=%v id=%q want lone winner", ssel, sid)
			}
		case readyNonControl >= 2:
			if ssel != OwnerAmbiguous {
				t.Fatalf("shared sel=%v want ambiguous", ssel)
			}
		default:
			if ssel != OwnerNone {
				t.Fatalf("shared sel=%v want none", ssel)
			}
		}
	})
}

func TestRapidErrorAndStatusPredicates(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		code := rapid.IntRange(-32768, 0).Draw(t, "code")
		msg := rapid.SampledFrom([]string{
			"already has an active writer",
			"ALREADY HAS AN ACTIVE WRITER on another process",
			"no active turn",
			"NO ACTIVE TURN right now",
			"thread not found",
			"",
		}).Draw(t, "msg")

		wantWriter := code == -32600 && strings.Contains(strings.ToLower(msg), "already has an active writer")
		if got := WriterConflict(code, msg); got != wantWriter {
			t.Fatalf("WriterConflict(%d,%q)=%v want %v", code, msg, got, wantWriter)
		}
		wantNoTurn := strings.Contains(strings.ToLower(msg), "no active turn")
		if got := NoActiveTurn(code, msg); got != wantNoTurn {
			t.Fatalf("NoActiveTurn(%d,%q)=%v want %v", code, msg, got, wantNoTurn)
		}

		statusType := rapid.SampledFrom([]string{"active", "idle", "notLoaded", ""}).Draw(t, "type")
		flags := rapid.SampledFrom([][]string{
			nil, {"waitingOnApproval"}, {"waitingOnUserInput"}, {"other"},
			{"x", "waitingOnApproval"},
		}).Draw(t, "flags")
		got := SessionStatus(statusType, flags)
		want := "done"
		for _, f := range flags {
			if f == "waitingOnApproval" || f == "waitingOnUserInput" {
				want = "blocked"
			}
		}
		if want == "done" && statusType == "active" {
			want = "working"
		}
		if got != want {
			t.Fatalf("SessionStatus(%q,%v)=%q want %q", statusType, flags, got, want)
		}
	})
}
