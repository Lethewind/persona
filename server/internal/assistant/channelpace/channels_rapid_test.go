package channelpace_test

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

var rapidEpoch = time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC)

// TestRapidBindingFIFOAndGeneration pins the per-topic reservation chain: a
// second reservation links prev to the first tail's done, independent keys
// start at the head, rollback restores the prior tail and release closes the
// right signal. Generation fencing only moves forward.
func TestRapidBindingFIFOAndGeneration(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		q := &channelpace.BindingQueue{}
		keys := []channelpace.BindingKey{
			channelpace.NewBindingKey("feishu", assistantwire.ChannelTopicID("t1"), 1),
			channelpace.NewBindingKey("feishu", assistantwire.ChannelTopicID("t2"), 1),
			channelpace.NewBindingKey("wx", assistantwire.ChannelTopicID("t1"), 1),
		}
		type node struct {
			key channelpace.BindingKey
			r   channelpace.Reservation
		}
		tails := map[int]channelpace.Reservation{}
		last := map[int]int{}
		released := map[int]bool{}
		var nodes []node
		if q.PendingCount() != 0 || q.Tail(keys[0]) != nil {
			rt.Fatal("zero queue must be empty")
		}
		n := rapid.IntRange(1, 12).Draw(rt, "reservations")
		for i := 0; i < n; i++ {
			ki := rapid.IntRange(0, len(keys)-1).Draw(rt, "key")
			key := keys[ki]
			r := q.Reserve(key)
			if tail, ok := tails[ki]; ok {
				if r.Prev() != tail.Done() {
					rt.Fatalf("reservation %d did not chain behind the tail", i)
				}
			} else if r.Prev() != nil {
				rt.Fatalf("first reservation for key %d must be the head", ki)
			}
			tails[ki] = r
			nodes = append(nodes, node{key: key, r: r})
			last[ki] = len(nodes) - 1
			if q.Tail(key) != r.Done() {
				rt.Fatalf("key %d tail did not advance to reservation %d", ki, i)
			}
		}
		// Every key with a reservation is reported queued.
		for ki, key := range keys {
			if _, ok := tails[ki]; ok && !q.Queued(key) {
				rt.Fatalf("reserved key %d must be queued", ki)
			}
		}
		if got := q.PendingCount(); got != len(tails) {
			rt.Fatalf("pending keys = %d, want %d", got, len(tails))
		}
		// Release in random order; each release must close its own Done exactly
		// once and never close a predecessor's signal.
		orderInput := make([]int, len(nodes))
		for i := range orderInput {
			orderInput[i] = i
		}
		order := rapid.Permutation(orderInput).Draw(rt, "releaseOrder")
		for _, idx := range order {
			nd := nodes[idx]
			q.Release(nd.r)
			released[idx] = true
			select {
			case <-nd.r.Done():
			default:
				rt.Fatalf("release did not close the reservation's own Done")
			}
			wantPending := 0
			for ki, key := range keys {
				lastIdx, reserved := last[ki]
				queued := reserved && !released[lastIdx]
				if queued {
					wantPending++
					if !q.Queued(key) || q.Tail(key) != nodes[lastIdx].r.Done() {
						rt.Fatalf("key %d lost its unreleased tail", ki)
					}
				} else if q.Queued(key) || q.Tail(key) != nil {
					rt.Fatalf("key %d remained queued after its tail was released", ki)
				}
			}
			if got := q.PendingCount(); got != wantPending {
				rt.Fatalf("pending keys after release = %d, want %d", got, wantPending)
			}
		}
		// After all releases every chain is drained.
		for _, key := range keys {
			if q.Queued(key) {
				rt.Fatalf("queue still queued after all releases: %+v", key)
			}
		}
		// Generation fencing is monotonic.
		g0 := q.Generation("feishu")
		q.Invalidate("feishu")
		q.Invalidate("feishu")
		if got := q.Generation("feishu"); got != g0+2 {
			rt.Fatalf("generation = %d, want %d", got, g0+2)
		}
	})
}

// TestRapidBindingRollbackRestoresTail pins rollback semantics: rolling back a
// reservation must restore the previous tail so a later reservation waits on
// the earlier predecessor rather than an abandoned signal.
func TestRapidBindingRollbackRestoresTail(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		q := &channelpace.BindingQueue{}
		key := channelpace.NewBindingKey("c", "topic", 1)
		head := q.Reserve(key)
		mid := q.Reserve(key)
		late := q.Reserve(key)
		if mid.Prev() != head.Done() || late.Prev() != mid.Done() {
			rt.Fatal("chain mismatch before rollback")
		}
		// Roll back the middle: the late reservation still points at mid.Done,
		// but a fresh reservation must now chain behind head again.
		q.Rollback(mid)
		if q.Tail(key) != head.Done() || q.PendingCount() != 1 {
			rt.Fatal("rollback did not restore the prior tail")
		}
		fresh := q.Reserve(key)
		if fresh.Prev() != head.Done() || q.Tail(key) != fresh.Done() {
			rt.Fatal("rollback did not restore the prior tail")
		}
		// Releasing the head closes its signal; the fresh node waits on that
		// predecessor (Prev), so it is unblocked even though its own Done is not
		// closed until the fresh reservation is released.
		q.Release(head)
		select {
		case <-fresh.Prev():
		default:
			rt.Fatal("fresh reservation was not unblocked by the restored head")
		}
		_ = late
	})
}

// TestRapidOccurrenceMonotonic pins the occurrence ordering contract: an
// older CreatedAt must never overwrite a newer announced/ended marker, and a
// newer occurrence must be accepted after an older terminal marker.
func TestRapidOccurrenceMonotonic(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		announced := map[string]bool{}
		announcedAt := map[string]time.Time{}
		ended := map[string]time.Time{}
		endedAt := map[string]time.Time{}
		base := rapidEpoch
		// Draw a random sequence of occurrence offsets per interaction.
		id := rapid.StringMatching(`ix-[0-9a-z]{1,6}`).Draw(rt, "id")
		offA := rapid.Int64Range(0, 1000).Draw(rt, "offA")
		offB := rapid.Int64Range(0, 1000).Draw(rt, "offB")
		atA := base.Add(time.Duration(offA) * time.Second)
		atB := base.Add(time.Duration(offB) * time.Second)
		newer, older := atA, atB
		if older.After(newer) {
			newer, older = older, newer
		}
		if older.Equal(newer) {
			// The strict-Before guard treats equal timestamps as the same
			// occurrence; make the replay genuinely older for the rejection case.
			older = newer.Add(-time.Second)
		}
		// Newer announced first.
		if !channelpace.ApplyAnnounce(announced, announcedAt, ended, endedAt, id, newer) {
			rt.Fatal("newer occurrence must be announced")
		}
		// Older replay must be rejected and must not downgrade the marker.
		if channelpace.ApplyAnnounce(announced, announcedAt, ended, endedAt, id, older) {
			rt.Fatal("older replay must not be announced again")
		}
		if !announcedAt[id].Equal(newer) {
			rt.Fatalf("announced marker downgraded to %v", announcedAt[id])
		}
		// Terminal markers follow the same monotonic rule.
		now := base.Add(time.Hour)
		channelpace.ApplyEnded(announced, announcedAt, ended, endedAt, id, newer, now)
		channelpace.ApplyEnded(announced, announcedAt, ended, endedAt, id, older, now.Add(time.Second))
		if !endedAt[id].Equal(newer) {
			rt.Fatalf("ended marker downgraded to %v", endedAt[id])
		}
		// A genuinely newer occurrence after the terminal is accepted and clears
		// the stale terminal marker for announcement.
		future := newer.Add(time.Minute)
		if !channelpace.ApplyAnnounce(announced, announcedAt, ended, endedAt, id, future) {
			rt.Fatal("new occurrence after terminal must be deliverable")
		}
		if _, ok := endedAt[id]; ok {
			rt.Fatal("stale terminal marker must be cleared for the new occurrence")
		}
	})
}

// TestRapidFoldEligibility is an oracle over the fold conjuncts: a run folds
// exactly when every required condition holds.
func TestRapidFoldEligibility(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		mk := func(channelID, machine, session string) *channel.Run {
			return &channel.Run{
				Channel: channelID, MachineID: machine, SessionID: session,
				Ext: map[string]string{"chat": "c", "thread": "t"},
			}
		}
		base := mk("feishu", "m1", "s1")
		other := mk("feishu", "m1", "s1")
		answering := map[string]bool{}

		samePlace := rapid.Bool().Draw(rt, "samePlace")
		if !samePlace {
			switch rapid.IntRange(0, 2).Draw(rt, "dim") {
			case 0:
				other.Channel = "wx"
			case 1:
				other.MachineID = "m2"
			default:
				other.SessionID = "s2"
			}
		}
		diffDest := rapid.Bool().Draw(rt, "diffDest")
		if diffDest {
			other.Ext["thread"] = "other-topic"
		}
		isAnswering := rapid.Bool().Draw(rt, "answering")
		if isAnswering {
			answering[other.ID] = true
			other.ID = "o-answer"
			answering["o-answer"] = true
		}
		recalled := rapid.Bool().Draw(rt, "recalled")
		if recalled {
			other.Recalled = true
		}
		receiptPending := rapid.Bool().Draw(rt, "receiptPending")
		if receiptPending {
			other.ReceiptPending = true
		}
		clarify := rapid.Bool().Draw(rt, "clarify")
		if clarify {
			other.Ext["clarify"] = "q1"
		}
		readChat := rapid.Bool().Draw(rt, "readChat")
		if readChat {
			other.Ext[assistantwire.FeishuReadChatKey] = "chat-read"
		}

		got := channelpace.Foldable(base, other, answering)
		want := samePlace && !diffDest && !isAnswering && !recalled && !receiptPending && !clarify && !readChat
		if got != want {
			rt.Fatalf("Foldable=%v want %v (place=%v dest=%v ans=%v recall=%v pend=%v clarify=%v read=%v)",
				got, want, samePlace, diffDest, isAnswering, recalled, receiptPending, clarify, readChat)
		}

		// FoldRuns partitions the slice consistently with the predicate.
		runs := []*channel.Run{other}
		keep, folded := channelpace.FoldRuns(base, runs, answering)
		if want {
			if len(folded) != 1 || len(keep) != 1 || keep[0] != base {
				rt.Fatal("eligible run must fold and base must be appended last")
			}
		} else if len(folded) != 0 || len(keep) != 2 {
			rt.Fatal("ineligible run must be retained")
		}
	})
}

// TestRapidStopEligibility pins the stop recheck truth table around TurnOver.
func TestRapidStopEligibility(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		states := []string{proto.StateWorking, proto.StateIdle, proto.StateUnread, "thinking"}
		state := states[rapid.IntRange(0, len(states)-1).Draw(rt, "state")]
		starting := rapid.Bool().Draw(rt, "starting")
		session := proto.Session{State: state, Starting: starting}
		turnOver := channelpace.TurnOver(session)
		wantOver := !starting && (state == proto.StateUnread || state == proto.StateIdle)
		if turnOver != wantOver {
			rt.Fatalf("TurnOver=%v want %v", turnOver, wantOver)
		}

		run := &channel.Run{}
		present := rapid.Bool().Draw(rt, "present")
		liveSame := rapid.Bool().Draw(rt, "liveSame")
		match := rapid.Bool().Draw(rt, "match")
		answering := rapid.Bool().Draw(rt, "answering")
		finished := rapid.Bool().Draw(rt, "finished")
		failing := rapid.Bool().Draw(rt, "failing")
		recalled := rapid.Bool().Draw(rt, "recalled")
		receiptPending := rapid.Bool().Draw(rt, "receiptPending")
		seen := rapid.Bool().Draw(rt, "seen")
		held := rapid.Bool().Draw(rt, "held")
		run.Recalled, run.ReceiptPending, run.Seen, run.Held = recalled, receiptPending, seen, held
		failingAt := time.Time{}
		if failing {
			failingAt = rapidEpoch
		}
		got := channelpace.InterruptCurrent(run, session, present, liveSame,
			func(*channel.Run) bool { return match }, answering, finished, failingAt)
		want := present && liveSame && match && !recalled && !receiptPending && !answering && !finished &&
			failingAt.IsZero() && (!turnOver || !seen && !held)
		if got != want {
			rt.Fatalf("InterruptCurrent=%v want %v", got, want)
		}
	})
}

// TestRapidSeenWindow pins dedup plus newest-retention under trimming.
func TestRapidSeenWindow(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		const keep = 5
		var seen []string
		ids := rapid.SliceOfN(rapid.IntRange(0, 8), 0, 40).Draw(rt, "ids")
		for _, n := range ids {
			id := "m" + string(rune('a'+n%26)) + "-" + rapid.StringMatching(`[0-9]`).Draw(rt, "digit")
			next, dup := channelpace.RememberSeen(seen, id, keep)
			if dup {
				if !slices.Contains(seen, id) && id != "" {
					rt.Fatal("duplicate reported for an unseen id")
				}
				if !slices.Equal(next, seen) {
					rt.Fatal("duplicate must not change the window")
				}
			} else {
				if len(next) > keep {
					rt.Fatalf("window exceeded keep: %d > %d", len(next), keep)
				}
				if next[len(next)-1] != id {
					rt.Fatal("newest id must be retained last")
				}
			}
			seen = next
		}
	})
}

// TestRapidFanOutAllCalled ensures every id receives exactly one call even
// under concurrent dispatch.
func TestRapidFanOutAllCalled(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(0, 16).Draw(rt, "n")
		ids := make([]string, n)
		for i := range ids {
			ids[i] = "ch" + string(rune('a'+i%26)) + "-" + rapid.StringMatching(`[a-z0-9]{3}`).Draw(rt, "s")
		}
		var mu sync.Mutex
		called := map[string]int{}
		channelpace.FanOut(context.Background(), ids, func(_ context.Context, id string) {
			mu.Lock()
			called[id]++
			mu.Unlock()
		})
		for _, id := range ids {
			if called[id] != 1 {
				rt.Fatalf("id %s called %d times", id, called[id])
			}
		}
	})
}
