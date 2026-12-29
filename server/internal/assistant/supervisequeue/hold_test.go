package supervisequeue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A stopped-state conflict (a turn error, a pending question) does not override a future native wakeup: the idle waits
// for the wake, and the conflict is only named.
func TestFutureNativeWakeSurvivesStoppedConflicts(t *testing.T) {
	now := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	next := now.Add(time.Hour)
	for _, tc := range []struct {
		name, conflict string
		mutate         func(*proto.Session)
	}{
		{"turn error", "turn_error", func(c *proto.Session) { c.TurnError = "synthetic turn failure" }},
		{"needs you", "needs_you", func(c *proto.Session) { c.State, c.PendingInteractions = proto.StateNeedsYou, 1 }},
	} {
		c := proto.Session{SessionID: "agent", Status: proto.StatusDone, Loop: &proto.LoopInfo{Kind: "wakeup", NextAt: next}}
		tc.mutate(&c)
		if wake, conflict, ok := FutureNativeWake([]proto.Session{c}, now); !ok || !wake.Equal(next) || conflict != tc.conflict {
			t.Fatalf("%s overrode the future native wakeup: wake=%v conflict=%q ok=%v", tc.name, wake, conflict, ok)
		}
	}
}

// Each put-back without a sooner retry waits longer, from HoldMin doubling up to HoldMax; a sooner wake wins.
func TestHoldBacksOffAndHonoursASoonerRetry(t *testing.T) {
	now := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	var h Hold
	if h.Pending(now) || !h.Due(now).Equal(now) {
		t.Fatal("the zero Hold holds")
	}
	want := []time.Duration{HoldMin, 2 * HoldMin, 4 * HoldMin, HoldMax, HoldMax}
	for i, w := range want {
		h = h.Defer(now, now, "")
		if got := h.Due(time.Time{}).Sub(now); got != w || !h.Pending(now) {
			t.Fatalf("put-back %d holds %s, want %s", i+1, got, w)
		}
	}
	wake := now.Add(5 * time.Second)
	if got := h.Defer(now, wake, "").Due(time.Time{}); !got.Equal(wake) {
		t.Fatalf("a sooner wake was not honoured: due %v, want %v", got, wake)
	}
	if later := now.Add(time.Hour); !h.Due(later).Equal(later) {
		t.Fatal("a later NotBefore did not win over the hold")
	}
}

// A hold for a busy recipient ends as soon as a list shows that recipient out of its turn, and only then.
func TestHoldReleasesWhenTheBusyRecipientIsFree(t *testing.T) {
	now := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	busy := proto.Session{SessionID: "conv1", Status: proto.StatusWorking}
	to := InTurn(busy, true, "conv1")
	if to != "conv1" || InTurn(proto.Session{SessionID: "conv1", Status: proto.StatusIdle}, true, "conv1") != "" {
		t.Fatalf("InTurn = %q for a working recipient", to)
	}
	h := Hold{}.Defer(now, time.Time{}, to)
	if _, ok := h.Release([]proto.Session{busy}); ok {
		t.Fatal("a recipient still in its turn released the hold")
	}
	if _, ok := (Hold{}).Defer(now, time.Time{}, "").Release([]proto.Session{{SessionID: "conv1"}}); ok {
		t.Fatal("a hold for no recipient was released")
	}
	free, ok := h.Release([]proto.Session{{SessionID: "conv1", Status: proto.StatusIdle}})
	if !ok || free.Pending(now) {
		t.Fatal("the recipient's turn ended but the hold stayed")
	}
	if next := free.Defer(now, time.Time{}, ""); next.Due(time.Time{}).Sub(now) != 2*HoldMin {
		t.Fatal("releasing the hold reset its backoff")
	}
}

// The same stretch put back twice keeps the longer wait; only the first put-back and the one that first reaches
// HoldMax are worth a log line.
func TestHoldLaterAndNotable(t *testing.T) {
	now := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	short, long := Hold{}.Defer(now, now.Add(time.Second), ""), Hold{}.Defer(now, time.Time{}, "")
	if !short.Later(long).Due(time.Time{}).Equal(long.Due(time.Time{})) || !long.Later(short).Due(time.Time{}).Equal(long.Due(time.Time{})) {
		t.Fatal("Later did not keep the longer wait")
	}
	var h Hold
	var notable []int
	for n := 1; n <= 12; n++ {
		if h = h.Defer(now, time.Time{}, ""); h.Notable() {
			notable = append(notable, n)
		}
	}
	if len(notable) != 2 || notable[0] != 1 || notable[1] != 4 { // 15 s, 30 s, 60 s, then 2 min from the fourth
		t.Fatalf("notable put-backs %v, want [1 4]", notable)
	}
}

// A time within the gathering second is due; an exact one (an outage recovery) is held until it has passed.
func TestHoldsGivesASecondUnlessExact(t *testing.T) {
	now := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	soon := now.Add(500 * time.Millisecond)
	if Holds(soon, now, false) || !Holds(soon, now, true) || !Holds(now.Add(2*time.Second), now, false) || Holds(now, now, true) {
		t.Fatal("Holds misjudged the gathering second")
	}
}

func TestHoldDeferUntilPreservesExactDeadline(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	until := now.Add(500 * time.Millisecond)
	exact, nb := (Hold{}).DeferUntil(until, time.Time{})
	if !nb.Equal(until) || !exact.Due(time.Time{}).Equal(until) || !exact.Pending(until.Add(-1)) || exact.Pending(until) {
		t.Fatalf("exact deadline %v: %+v %v", until, exact, nb)
	}
	long := now.Add(time.Minute)
	for _, d := range []time.Duration{200 * time.Millisecond, 500 * time.Millisecond, 800 * time.Millisecond, 2 * time.Second} {
		ordinary := Hold{}.Defer(now, now.Add(d), "busy")
		combined, floor := ordinary.DeferUntil(until, time.Time{})
		if !floor.Equal(until) {
			t.Fatalf("ordinary delay leaked into persistent floor: %v", floor)
		}
		for _, h := range []Hold{combined, ordinary.Later(exact), exact.Later(ordinary), exact.Defer(now, now.Add(d), "busy")} {
			if !h.Pending(now) || !h.Pending(until.Add(-1)) || h.Pending(until) != (d > 1500*time.Millisecond) || !h.Due(nb).Equal(now.Add(max(d, time.Second/2))) {
				t.Fatalf("%v: lost ordinary wait or exact lower bound: %+v", d, h)
			}
			released, ok := h.Release([]proto.Session{{SessionID: "busy", Status: proto.StatusIdle}})
			if !ok || !released.Pending(now) || released.Pending(until) || !released.Due(time.Time{}).Equal(until) {
				t.Fatalf("%v: releasing busy recipient changed deadline: %+v", d, released)
			}
		}
	}
	if later, to := exact.Reobserve(long, time.Time{}, "bg", ""); !later.Equal(long) || to != "bg" {
		t.Fatalf("same key lost its later bound or route: %v %q", later, to)
	}
	if later, to := exact.Reobserve(nb, long, "bg", "other"); !later.Equal(long) || to != "other" {
		t.Fatalf("explicit handoff lost: %v %q", later, to)
	}
}

func TestBreakerRetryFloorsAcrossBatches(t *testing.T) {
	now := time.Unix(1000, 0).UTC()
	first, _ := Hold{}.DeferUntil(now, time.Time{})
	second, _ := Hold{}.DeferUntil(now.Add(30*time.Millisecond), time.Time{})
	first, timed := first.Resume(now, 100*time.Millisecond)
	if !timed || !first.breakerUntil.IsZero() || !first.Pending(now) {
		t.Fatalf("expired deadline not consumed: %+v", first)
	}
	second, timed = second.Resume(now, 100*time.Millisecond)
	if !timed || !second.retryAt.IsZero() {
		t.Fatalf("live deadline mistaken for a retry: %+v", second)
	}
	var due DigestDue
	for _, h := range []Hold{first, second} {
		due.Add(now, h.Due(time.Time{}), time.Time{}, time.Time{}, true)
	}
	wait, ok := due.Wait(now)
	if !ok || wait != 30*time.Millisecond || !first.Pending(now.Add(wait)) || second.Pending(now.Add(wait)) {
		t.Fatalf("mixed batch lost independent floors: %v", wait)
	}
	second, _ = second.Resume(now.Add(wait), 100*time.Millisecond)
	if at := now.Add(100 * time.Millisecond); first.Pending(at) || !second.Pending(at) {
		t.Fatal("second retry coalesced with the first")
	}
	for _, h := range []Hold{first, second} {
		raw, err := h.EncodePending([]byte(`{"Key":"stop"}`), nil)
		var restored Hold
		if err != nil || restored.RestorePending(raw) != nil || !restored.Due(time.Time{}).Equal(h.Due(time.Time{})) {
			t.Fatalf("retry round trip: %s, %v", raw, err)
		}
	}
	var legacy Hold
	if err := legacy.RestorePending([]byte(`{"Key":"stop","NotBefore":"2026-12-28T00:00:00Z"}`)); err != nil || legacy.Pending(now) {
		t.Fatalf("ordinary pre-upgrade record became exact: %v", err)
	}
}

func TestStaleStopUsesAllMembers(t *testing.T) {
	a := "host/a@2026-12-28T00:00:00Z"
	b := "host/b@2026-12-28T00:00:00Z"
	newer := "host/b@2026-12-28T00:00:00.123Z"
	oldKey, nextKey := a+"|"+b, a+"|"+newer
	if !StaleStop(oldKey, nextKey, nil) || StaleStop(nextKey, oldKey, nil) || StaleStop(a, b, nil) || !StaleStop("K8", "K9", []string{"K8"}) {
		t.Fatal("older observation changed the active generation")
	}
}

func TestPendingRetirementOwnership(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now()
		generation := NextReservation(now, time.Time{}, time.Time{})
		if !OwnsReservation("a", "hash", generation, "a", "hash", generation) {
			t.Fatal("the queue lost its reservation")
		}
		for _, tc := range []struct {
			name, key, hash string
			at              time.Time
		}{
			{"confirmed", "", "hash", generation},
			{"replaced", "b", "hash", generation},
			{"different payload", "a", "other", generation},
			{"reserved again", "a", "hash", NextReservation(now, generation, time.Time{})},
			{"reused after rollback", "a", "hash", NextReservation(now, time.Time{}, generation)},
			{"legacy", "a", "hash", time.Time{}},
		} {
			if OwnsReservation("a", "hash", generation, tc.key, tc.hash, tc.at) {
				t.Errorf("released %s", tc.name)
			}
		}
		var retired PendingRetirements[string]
		retired.Defer("task", "a", "first", now)
		retired.Defer("task", "b", "second", now.Add(time.Second))
		retired.Defer("other", "a", "third", now)
		retired.Supersede("task", "a")
		var calls []string
		retry := func() {
			retired.Retry(time.Now(), time.Second, func(list []string) bool {
				calls = append(calls, list...)
				return len(calls) > 1
			}, func(at time.Time) {
				if !at.After(time.Now()) {
					t.Fatal("retry without a positive delay")
				}
			})
		}
		retry()
		<-time.After(time.Second - 1)
		retry()
		if !slices.Equal(calls, []string{"third"}) {
			t.Fatalf("premature or superseded delete: %v", calls)
		}
		<-time.After(1)
		retry()
		<-time.After(time.Second)
		retry()
		slices.Sort(calls)
		if !slices.Equal(calls, []string{"second", "third", "third"}) {
			t.Fatalf("retirement retried the wrong keys: %v", calls)
		}
	})
}

func TestPendingLineageAndLegacySlots(t *testing.T) {
	got := RecordPredecessors("current", []string{"current", "middle"}, "middle", []string{"old", "current"})
	if !slices.Equal(got, []string{"old", "middle"}) {
		t.Fatalf("invalid predecessors: %v", got)
	}
	slot := `["task","host","box","session","agent","idle","report","side"]`
	if !MatchIdleSlot(slot, "k", "k", "task", "host", "session", "idle", "report", "side") ||
		MatchIdleSlot(slot, "k", "k", "task", "host", "session", "idle", "other", "side") ||
		MatchIdleSlot(slot, "k", "k", "task", "host", "session", "idle", "report", "main") {
		t.Fatal("legacy idle withdrawal escaped its report or recipient")
	}
}

// A failed ledger deletion replays all three tokens after the fingerprint
// write. At that point neither intermediate source exists.
func TestStopMovementReplay(t *testing.T) {
	type mark struct {
		key, hash string
		at        time.Time
	}
	at := time.Unix(42, 0).UTC()
	from, hash := StopFingerprint("task", "z", "event")
	final, _ := StopFingerprint("task", "b", "event")
	h := stops[mark]{
		history: map[string]mark{from: {"event", hash, at}},
		read:    func(m mark) (string, string, time.Time) { return m.key, m.hash, m.at },
		stamp:   func(_, key, digest string, at time.Time) mark { return mark{key, digest, at} },
	}
	book := make(map[string]bool)
	RecordStop(book, MoveStop, "task", "event", "a", "assignment", "", "b", at, time.Time{})
	if resolved, _ := h.resolve(OpenStops(book), nil, StopSnapshot{}); len(resolved) != 0 {
		t.Fatal("lost successor before its predecessor arrived")
	}
	RecordStop(book, MoveStop, "task", "event", "z", "assignment", "", "a", at, time.Time{})
	RecordStop(book, DeliveredStop, "task", "event", "b", "assignment", "receipt", "", at, at)
	for i := range 2 {
		resolved, released := h.resolve(OpenStops(book), nil, StopSnapshot{})
		if len(resolved) != 3 || len(released) != 0 || len(h.history) != 2 || h.history[final] != (mark{"", hash, at}) || h.history[ReceiptSlot("task", "assignment")] != (mark{"b", hash, at}) {
			t.Fatalf("pass %d: resolved %d, released %v, history %+v", i, len(resolved), released, h.history)
		}
	}
	// Force both traversal orders by varying which hop gets the first
	// journal sequence. The reservation always starts at z. Replay once
	// more from the saved tokens to simulate a failed journal deletion.
	for _, first := range []string{"z", "a"} {
		t.Run(first+"-first", func(t *testing.T) {
			h.history = map[string]mark{from: {"event", hash, at}}
			book := make(map[string]bool)
			to := map[string]string{"z": "a", "a": "z"}
			for _, source := range []string{first, to[first]} {
				RecordStop(book, MoveStop, "task", "event", source, "assignment", "", to[source], at, time.Time{})
			}
			for _, r := range OpenStops(book) {
				if r.step == 0 || (r.step == 1) != (r.to == first) {
					t.Fatalf("unexpected hop sequence at %q: %d", r.to, r.step)
				}
			}
			RecordStop(book, DeliveredStop, "task", "event", "z", "assignment", "receipt", "", at, at)
			for pass := range 2 {
				resolved, released := h.resolve(OpenStops(book), nil, StopSnapshot{})
				if len(resolved) != 3 || len(released) != 0 || len(h.history) != 2 ||
					h.history[from] != (mark{"", hash, at}) || h.history[ReceiptSlot("task", "assignment")] != (mark{"z", hash, at}) {
					t.Fatalf("pass %d: resolved %d, released %v, history %+v", pass, len(resolved), released, h.history)
				}
			}
		})
	}
}

func TestStopCommittedMovePrefix(t *testing.T) {
	type mark struct {
		key, hash string
		at        time.Time
	}
	at := time.Unix(42, 0).UTC()
	for _, route := range [][2]string{{"z", "a"}, {"a", "z"}} {
		from, via := route[0], route[1]
		for _, format := range []string{"current", "numbered", "legacy", "drained"} {
			t.Run(from+"-first/"+format, func(t *testing.T) {
				source, hash := StopFingerprint("task", from, "event")
				middle, _ := StopFingerprint("task", via, "event")
				h := stops[mark]{
					history: map[string]mark{source: {"event", hash, at}},
					read:    func(m mark) (string, string, time.Time) { return m.key, m.hash, m.at },
					stamp:   func(_, key, digest string, at time.Time) mark { return mark{key, digest, at} },
				}
				book := map[string]bool{}
				move := func(start, end string) {
					RecordStop(book, MoveStop, "task", "event", start, "assignment", "", end, at, at)
				}
				move(from, via)
				if format == "legacy" || format == "numbered" {
					for token := range book {
						var fields []string
						if err := json.Unmarshal([]byte(strings.TrimPrefix(token, stopPrefix)), &fields); err != nil {
							t.Fatal(err)
						}
						width := 10
						if format == "legacy" {
							width = 9
						}
						data, _ := json.Marshal(fields[:width])
						book = map[string]bool{stopPrefix + string(data): false}
					}
				}
				if resolved, _ := h.resolve(OpenStops(book), nil, StopSnapshot{}); len(resolved) != 1 || h.history[middle].key != "event" {
					t.Fatal("first hop was not committed")
				}
				// Leave the committed token in the book unless deletion succeeded.
				if format == "drained" {
					clear(book)
				}
				move(via, from)
				for range 2 {
					h.history = maps.Clone(h.history)
					resolved, released := h.resolve(OpenStops(book), nil, StopSnapshot{})
					if len(resolved) != len(book) || len(released) != 0 || h.history[source] != (mark{"event", hash, at}) || h.history[middle].key != "" {
						t.Fatalf("return replay moved the reservation away from %s: %+v", from, h.history)
					}
				}
				RecordStop(book, DeliveredStop, "task", "event", from, "assignment", "receipt", "", at, at)
				for range 2 {
					resolved, released := h.resolve(OpenStops(book), nil, StopSnapshot{})
					if len(resolved) != len(book) || len(released) != 0 || len(h.history) != 2 ||
						h.history[source] != (mark{"", hash, at}) || h.history[ReceiptSlot("task", "assignment")] != (mark{from, hash, at}) {
						t.Fatalf("unsettled return receipt: %+v", h.history)
					}
				}
			})
		}
	}
}

type refusedAttemptBook struct {
	entries map[string]bool
	writes  int
}

func (b *refusedAttemptBook) Register(_ context.Context, change func(map[string]bool) bool) error {
	next := maps.Clone(b.entries)
	if change(next) {
		b.writes++
		if b.writes == 2 {
			return errors.New("refusal cleanup failed")
		}
		b.entries = next
	}
	return nil
}

func (b *refusedAttemptBook) Settle(ctx context.Context, change func(map[string]bool) bool) {
	_ = b.Register(ctx, change)
}

func TestStopLeaderRefusalIdentity(t *testing.T) {
	at := time.Unix(42, 0).UTC()
	book := &refusedAttemptBook{entries: map[string]bool{}}
	RecordStop(book.entries, DoubtedStop, "task", "event", "to", "assignment", "id", "node", at, at)
	earlier := maps.Clone(book.entries)
	r := StopEvent("task", "event", "to", "assignment", at)
	send := func(certain bool) {
		failure := errors.New("send failed")
		if certain {
			failure = rpc.NotSent(failure)
		}
		err := JournalLeader(context.Background(), book, []StopReceipt{r}, func(r StopReceipt) StopReceipt { return r },
			"node", "id", at.Add(time.Second), func() error { return failure },
			func(err error) error { return err }, t.Logf, map[string]any{})
		if err != failure {
			t.Fatalf("lost send result: %v", err)
		}
	}
	send(true)
	if book.writes != 3 || !maps.Equal(earlier, book.entries) {
		t.Fatal("failed cleanup did not retire exactly the refused attempt")
	}
	send(false)
	if book.writes != 5 || len(OpenStops(book.entries)) != 2 {
		t.Fatal("an uncertain response lost its original probe")
	}
}

func TestStopAssignmentEvidence(t *testing.T) {
	at := time.Unix(42, 0).UTC()
	history := map[string]StopReceipt{
		AssignmentSlot("task"):            {to: "A", generation: at},
		ReceiptSlot("task", "explicit:A"): {generation: at.Add(time.Hour)},
	}
	read := func(r StopReceipt) (string, string, time.Time) { return r.to, r.key, r.generation }
	plan := func(intent ...string) Assignments {
		return PlanAssignments(history, nil, StopSnapshot{}, map[string]bool{"task": true}, "A", at, time.Time{}, read, intent...)
	}
	if len(plan()) != 0 || len(plan("")) != 0 {
		t.Fatal("unknown source or same owner advanced an existing slot")
	}
	if _, moved := plan("new").Moved("task", at.Add(time.Hour)); !moved {
		t.Fatal("stale owner suppressed a handoff after a clock rollback")
	}
	delete(history, AssignmentSlot("task"))
	if p := plan(""); len(p) != 1 || !p["task"].generation.IsZero() {
		t.Fatal("same-owner bootstrap advanced the delivery epoch")
	}
}

func TestStopRefusalPreservesEarlierDoubt(t *testing.T) {
	zero, at := time.Time{}, time.Unix(10, 0)
	for _, tc := range []struct {
		delivered    bool
		tried, doubt time.Time
		want         string
	}{
		{false, zero, zero, ReleaseStop},
		{false, at, zero, DoubtedStop},
		{false, zero, at, DoubtedStop},
		{true, at.Add(time.Minute), at, DeliveredStop},
	} {
		if got := StopOutcome(tc.delivered, tc.tried, tc.doubt); got != tc.want {
			t.Fatalf("%+v: got %s", tc, got)
		}
	}
}

func TestStopLateLeaderReceiptAfterRoundTrip(t *testing.T) {
	entries := []prompts.SuperviseEntry{{Detail: "moved"}, {Detail: "owned"}}
	batch := []string{"moved", "owned"}
	text, sent, retired, receipts := CurrentBatch(entries, batch, batch, batch, func(s string) bool { return s == "owned" })
	if len(text) != 1 || text[0].Detail != "owned" || !slices.Equal(sent, batch[1:]) || !slices.Equal(retired, sent) || !slices.Equal(receipts, sent) {
		t.Fatalf("stale callback crossed assignment boundary: %v %v %v %v", text, sent, retired, receipts)
	}
}

func TestStopReleasedChain(t *testing.T) {
	at := time.Unix(41, 0).UTC()
	start, hash := StopFingerprint("task", "A", "episode")
	via, _ := StopFingerprint("task", "B", "episode")
	read := func(r StopReceipt) (string, string, time.Time) { return r.to, r.key, r.generation }
	stamp := func(todo, key, hash string, at time.Time) StopReceipt { return StopEvent(todo, hash, key, "", at) }
	for _, outcome := range []string{ReleaseStop, DeferredStop} {
		t.Run(outcome, func(t *testing.T) {
			book := map[string]bool{}
			RecordStop(book, MoveStop, "task", "episode", "A", "", "", "B", at, at)
			RecordStop(book, outcome, "task", "episode", "B", "", "", "", at, at)
			h := stops[StopReceipt]{map[string]StopReceipt{start: stamp("task", "episode", hash, at)}, read, stamp}
			for range 3 {
				resolved, released := h.resolve(OpenStops(book), nil, StopSnapshot{})
				if len(resolved) != 2 || len(released) != 1 || released[0].action != outcome || len(h.history) != 1 || h.history[start].to != "" || h.history[via].to != "" {
					t.Fatalf("incomplete release: %v %v %+v", resolved, released, h.history)
				}
				h.history = maps.Clone(h.history)
				if PruneReleased(h.history, OpenStops(book), read) {
					t.Fatal("pruned before cleanup")
				}
			}
			for _, r := range OpenStops(book) {
				if r.action != MoveStop {
					continue
				}
				if !h.committed(r) {
					t.Fatal("missing terminal proof")
				}
				other := r
				other.chain += "other"
				if h.committed(other) {
					t.Fatal("proof crossed chains")
				}
				other = r
				other.generation = at.Add(time.Nanosecond)
				if h.committed(other) {
					t.Fatal("proof crossed reservations")
				}
			}
			if !PruneReleased(h.history, nil, read) || len(h.history) != 0 {
				t.Fatal("leaked terminal proof after cleanup")
			}
		})
	}
}

func TestStopAssignmentFloorReplay(t *testing.T) {
	at := time.Unix(42, 0).UTC()
	read := func(r StopReceipt) (string, string, time.Time) { return r.to, r.key, r.generation }
	history := map[string]StopReceipt{AssignmentSlot("task"): {to: "A", key: "old", generation: at}}
	book := map[string]bool{}
	oldSlot, _ := StopFingerprint("task", "prior", "episode")
	var snapshot StopSnapshot
	snapshot.ObserveHistory(oldSlot, "", at.Add(time.Hour))
	snapshot.Observe("unrelated", at.Add(24*time.Hour))
	plan := func() Assignments {
		return PlanAssignments(history, OpenStops(book), snapshot, map[string]bool{"task": true}, "A", at, time.Time{}, read, "new")
	}
	if got := plan()["task"].generation; !got.Equal(at.Add(time.Hour + time.Nanosecond)) {
		t.Fatalf("legacy floor %v", got)
	}
	RecordStop(book, DoubtedStop, "task", "old-key", "B", "", "try", "", at, at.Add(2*time.Hour))
	first := plan()
	if !first["task"].generation.After(at.Add(2 * time.Hour)) {
		t.Fatal("unsettled attempt exceeded handoff")
	}
	first.Stage(book)
	retry := plan()
	if retry["task"].delivery != "new" || !retry["task"].generation.Equal(first["task"].generation) {
		t.Fatal("checkpoint retry changed intent")
	}
	AdvanceAssignments(history, retry, read, func(todo, to, id string, at time.Time) StopReceipt { return StopEvent(todo, id, to, "", at) })
	if len(plan()) != 0 {
		t.Fatal("committed transfer replayed twice")
	}
}

func TestStopLeaderWriteEvidence(t *testing.T) {
	for _, err := range []error{context.DeadlineExceeded, rpc.ErrDropped, errors.New("unrecognized reply"), &rpc.Error{Code: proto.CodeAgentStopped, Data: json.RawMessage(`{"delivered":"unknown"}`)}} {
		if !LeaderMayHaveTaken(err) {
			t.Fatalf("lost uncertain write: %v", err)
		}
	}
	for _, err := range []error{rpc.NotSent(context.DeadlineExceeded), &rpc.Error{Code: proto.CodeAgentStopped}, &rpc.Error{Data: json.RawMessage(`{"delivered":"none"}`)}} {
		if LeaderMayHaveTaken(err) {
			t.Fatalf("kept an unsent write: %v", err)
		}
	}
}

// Replay after the last hop consumed the only physical reservation. Retain
// enough evidence to survive a second restart before journal deletion.
func TestStopLegacyMultihopPrefix(t *testing.T) {
	type mark struct {
		key, hash string
		at        time.Time
	}
	at := time.Unix(42, 0).UTC()
	for _, width := range []int{9, 10} {
		for _, route := range []string{"abca", "zcaz", "abc", "zca"} {
			t.Run(fmt.Sprintf("%d-%s", width, route), func(t *testing.T) {
				book := map[string]bool{}
				for i := 1; i < len(route); i++ {
					fields := []string{MoveStop, "task", "event", route[i-1 : i], "owner", "", route[i : i+1], at.Format(time.RFC3339Nano), at.Format(time.RFC3339Nano), fmt.Sprint(i)}
					data, err := json.Marshal(fields[:width])
					if err != nil {
						t.Fatal(err)
					}
					book[stopPrefix+string(data)] = false
				}
				last := len(route) - 1
				to := route[last:]
				RecordStop(book, DeliveredStop, "task", "event", to, "owner", "ack", "", at, at)
				via, hash := StopFingerprint("task", route[last-1:last], "event")
				dest, _ := StopFingerprint("task", to, "event")
				h := stops[mark]{
					history: map[string]mark{via: {"event", hash, at}},
					read:    func(m mark) (string, string, time.Time) { return m.key, m.hash, m.at },
					stamp:   func(_, k, h string, at time.Time) mark { return mark{k, h, at} },
				}
				for pass := range 2 {
					resolved, _ := h.resolve(OpenStops(book), nil, StopSnapshot{})
					if len(resolved) != len(book) || len(h.history) != 2 || h.history[dest] != (mark{"", hash, at}) || h.history[ReceiptSlot("task", "owner")] != (mark{to, hash, at}) {
						t.Fatalf("pass %d: unresolved prefix %d, history %+v", pass, len(book)-len(resolved), h.history)
					}
				}
			})
		}
	}
}
