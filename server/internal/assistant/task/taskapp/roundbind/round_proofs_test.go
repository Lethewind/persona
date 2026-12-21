package roundbind

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func historyRow(sid string, subagent bool, at time.Time) proto.Session {
	return proto.Session{MachineID: "box", SessionID: sid, Title: sid, Agent: "codex", SourceKind: "codex_history",
		Status: proto.StatusOffline, State: proto.StateOffline, IsSubagent: subagent,
		Capabilities: &proto.SessionCapabilities{Read: true}, UpdatedAt: at}
}

func liveRow(sid string, subagent bool, at time.Time) proto.Session {
	return proto.Session{MachineID: "box", SessionID: sid, Agent: "codex", Status: proto.StatusDone, IsSubagent: subagent, UpdatedAt: at}
}

// roundProofsOf reads the sessions named in spawned as sub-agents a task's link says were spawned, and each session's
// last turn as closed cleanly with the end in clean, or interrupted when in interrupted. The round starts on every
// session at an end named "before": the hub read it after the round opened.
func roundProofsOf(listed []proto.Session, spawned []string, clean map[string]string, interrupted ...string) RoundProofs {
	return NewRoundProofs(listed, func(c proto.Session, end string) (bool, RoundStart) {
		return c.IsSubagent || slices.Contains(spawned, c.SessionID), RoundStart{end: end, base: "before", known: true}
	}, func(c proto.Session) (bool, bool, string) {
		end, ok := clean[c.SessionID]
		return ok, slices.Contains(interrupted, c.SessionID), end
	})
}

func TestRoundProofsRelease(t *testing.T) {
	round := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	within := round.Add(time.Minute)
	child, parent := historyRow("child", true, within), historyRow("parent", false, within)
	spawned := historyRow("spawned", false, within) // a spawned session whose row does not say it is a sub-agent
	sendable := child
	sendable.SourceKind, sendable.Capabilities = "", &proto.SessionCapabilities{Read: true, Send: true, Terminal: true}
	for _, tc := range []struct {
		name               string
		c                  proto.Session
		listed             []proto.Session
		clean              map[string]string
		released, holdable bool
	}{
		{"sub-agent with no peer", child, []proto.Session{child}, nil, false, true},
		{"sub-agent next to a live main session", child, []proto.Session{child, liveRow("main", false, within)}, nil, true, true},
		{"sub-agent next to a live sub-agent", child, []proto.Session{child, liveRow("sib", true, within)}, nil, true, true},
		{"sub-agent next to a parent that closed within the round", child, []proto.Session{child, parent}, map[string]string{"parent": "within"}, true, true},
		{"sub-agent next to a parent that closed before the round", child, []proto.Session{child, parent}, map[string]string{"parent": "before"}, false, true},
		{"spawned link next to a parent that closed within the round", spawned, []proto.Session{spawned, parent}, map[string]string{"parent": "within"}, true, true},
		{"main session next to a live sub-agent", parent, []proto.Session{parent, liveRow("sib", true, within)}, nil, false, false},
		{"main session next to a sub-agent that closed within the round", parent, []proto.Session{parent, historyRow("sib", true, within)}, map[string]string{"sib": "within"}, false, false},
		{"main session next to a live main session", parent, []proto.Session{parent, liveRow("main", false, within)}, nil, true, true},
		{"a row that can run again", sendable, []proto.Session{sendable, liveRow("main", false, within)}, nil, false, false},
	} {
		p := roundProofsOf(tc.listed, []string{"spawned"}, tc.clean, tc.c.SessionID)
		if got := p.Released(tc.c); got != tc.released {
			t.Errorf("%s: Released = %v, want %v", tc.name, got, tc.released)
		}
		if got := p.Releasable(tc.c); got != tc.holdable {
			t.Errorf("%s: Releasable = %v, want %v", tc.name, got, tc.holdable)
		}
		if got := p.Proven(tc.c); got != tc.released {
			t.Errorf("%s: Proven = %v, want %v", tc.name, got, tc.released)
		}
	}
}

func TestRoundProofsSawCountsOnlyTheRound(t *testing.T) {
	round := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	child, parent := historyRow("child", true, round.Add(time.Hour)), historyRow("parent", false, round.Add(time.Minute))
	p := roundProofsOf([]proto.Session{child, parent}, nil, nil, "child")
	if p.Released(child) || !p.Releasable(child) || p.Clean() || !p.Aborted(child) || p.Aborted(parent) {
		t.Fatalf("no clean end yet: released=%v releasable=%v clean=%v", p.Released(child), p.Releasable(child), p.Clean())
	}
	if !p.Saw(child, true, "abort") {
		t.Fatal("an interrupted child with nothing standing for the round must hold it")
	}
	if p.Saw(parent, false, "before") || p.Clean() || p.Released(child) {
		t.Fatal("the end the round starts at must not release the child")
	}
	if p.Saw(parent, false, "within") || !p.Clean() || !p.Released(child) || !p.Proven(child) {
		t.Fatalf("a clean end that counts for the round releases the child: clean=%v released=%v", p.Clean(), p.Released(child))
	}
	if p.Saw(child, true, "abort") {
		t.Fatal("a released child no longer holds the round")
	}
}

// TestRoundStartCounts: an end counts for a round when it is not where the round starts on its session, as the hub
// read that after the round opened; never by a clock.
func TestRoundStartCounts(t *testing.T) {
	for _, tc := range []struct {
		name            string
		r               RoundStart
		counts, earlier bool
	}{
		{"a new end after the one the round starts at", RoundStart{end: "k2", base: "k1", known: true}, true, false},
		{"a first end where the round started on none", RoundStart{end: "k1", known: true}, true, false},
		{"the end the round starts at (an earlier round's, or another task's before the link)", RoundStart{end: "k1", base: "k1", known: true}, false, true},
		{"no read since the round opened (a computer offline then, a judgment since)", RoundStart{end: "k2", base: "k1"}, false, false},
		{"no native end (a runtime without one)", RoundStart{base: "k1", known: true}, false, false},
	} {
		if got := tc.r.Counts(); got != tc.counts {
			t.Errorf("%s: Counts = %v, want %v", tc.name, got, tc.counts)
		}
		if got := tc.r.Earlier(); got != tc.earlier {
			t.Errorf("%s: Earlier = %v, want %v", tc.name, got, tc.earlier)
		}
	}
}

// TestNewRoundLinkMarks: where a round starts on a session is known from a read after the latest of the round's marks
// (a judgment, a review, a reopening) and after the session's own link; one read before either says nothing.
func TestNewRoundLinkMarks(t *testing.T) {
	created := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	m := time.Minute
	linked, review, reopened := created.Add(30*m), created.Add(60*m), created.Add(120*m)
	for _, tc := range []struct {
		name         string
		c            string
		reopened     *time.Time
		linked, read time.Time
		based        bool
		want, sub    bool
	}{
		{"reopened: read after the reopening", "parent", &reopened, linked, reopened.Add(m), true, true, false},
		{"reopened: read only before the reopening", "parent", &reopened, linked, review.Add(m), true, false, false},
		{"read after the review", "spawned", nil, linked, review.Add(m), true, true, true},
		{"read at the review", "parent", nil, linked, review, true, true, false},
		{"read before the review", "parent", nil, linked, review.Add(-m), true, false, false},
		{"read before a later link", "parent", nil, review.Add(30 * m), review.Add(10 * m), true, false, false},
		{"never read", "parent", nil, linked, time.Time{}, false, false, false},
	} {
		link := func(c proto.Session) (bool, time.Time, bool) { return true, tc.linked, c.SessionID == "spawned" }
		base := func(proto.Session) (string, time.Time, bool) { return "k1", tc.read, tc.based }
		r := NewRoundLink([]*time.Time{&created, nil, &review, tc.reopened}, link, base)
		sub, round := r(proto.Session{MachineID: "box", SessionID: tc.c}, "k2")
		if got := round.Counts(); got != tc.want || sub != tc.sub || round.known != tc.want || !round.linked {
			t.Errorf("%s: Counts = %v (sub %v, known %v), want %v (sub %v)", tc.name, got, sub, round.known, tc.want, tc.sub)
		}
	}
}

// TestRoundEnd: where a round starts, and what may count for one, is a native end of a turn: none for an open turn or
// a reply a runtime marks no end of.
func TestRoundEnd(t *testing.T) {
	at := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name  string
		items []proto.Item
		want  string
	}{
		{"a native end", []proto.Item{{Role: "user", Kind: proto.KindText, Text: "go", TS: at},
			{ID: "end-1", Kind: "turn_duration", TS: at, TurnDuration: &proto.TurnDuration{TurnID: "k1"}}}, "k1"},
		{"an open turn", []proto.Item{{ID: "end-1", Kind: "turn_duration", TS: at}, {Role: "user", Kind: proto.KindText, Text: "go", TS: at}}, ""},
		{"a reply with no native end", []proto.Item{{ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "done", TS: at}}, ""},
		{"nothing", nil, ""},
	} {
		if got := RoundEnd(tc.items); got != tc.want {
			t.Errorf("%s: RoundEnd = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestRoundProofsRankAndLabels(t *testing.T) {
	round := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	inRound := historyRow("in-round", true, round.Add(time.Minute))
	stale := historyRow("stale", false, round.Add(time.Hour)) // exited late, but its last turn closed before the round
	aborted := historyRow("aborted", true, round.Add(2*time.Hour))
	abortedMain := historyRow("aborted-main", false, round.Add(3*time.Hour))
	unread := historyRow("unread", false, round)
	live := liveRow("live", false, round.Add(-time.Hour))
	clean := map[string]string{"in-round": "within", "stale": "before"}
	all := []proto.Session{inRound, stale, aborted, abortedMain, unread, live}
	p := roundProofsOf(all, nil, clean, "aborted", "aborted-main")
	for sid, want := range map[string]int{"live": 0, "in-round": 1, "stale": 2, "unread": 3, "aborted": 4, "aborted-main": 4} {
		if got := p.Rank(proto.Session{MachineID: "box", SessionID: sid}); got != want {
			t.Errorf("Rank(%s) = %d, want %d", sid, got, want)
		}
	}
	pick := func(sessions ...proto.Session) string {
		rep, _ := SelectRankedSession(sessions, p.Rank)
		return rep.SessionID
	}
	if got := pick(all...); got != "live" {
		t.Errorf("representative = %s, want the live session", got)
	}
	if got := pick(stale, aborted, inRound); got != "in-round" {
		t.Errorf("representative = %s, want the session that closed within the round over a newer stale one", got)
	}
	if got := pick(stale, aborted); got != "stale" {
		t.Errorf("representative = %s, want a stopped session over an aborted child", got)
	}
	if got := pick(inRound, unread); got != "in-round" {
		t.Errorf("representative = %s, want a proven clean end over a stopped session with nothing proven", got)
	}
	if got := pick(unread, aborted); got != "unread" {
		t.Errorf("representative = %s, want a stopped session over an aborted child", got)
	}
	if got := p.AbortedLabels(live); len(got) != 1 || got[0] != "box / aborted" {
		t.Errorf("AbortedLabels = %v, want only the aborted sub-agent (never a main session)", got)
	}
	if got := p.AbortedLabels(aborted); len(got) != 0 {
		t.Errorf("AbortedLabels must leave out the representative: %v", got)
	}
}

// TestRoundProofsKeepWhatTheyRead: proofs answer from what they read and saw, not from what is on record later: a proof
// dropped from the record (a computer that connected again) does not turn an aborted child into a peer of a clean
// parent, and where the round starts is read again with the same proofs (Relink).
func TestRoundProofsKeepWhatTheyRead(t *testing.T) {
	round := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	child, parent := historyRow("child", true, round.Add(2*time.Minute)), historyRow("parent", false, round.Add(time.Minute))
	onRecord := map[string]bool{"child": true}
	p := NewRoundProofs([]proto.Session{child, parent}, func(c proto.Session, end string) (bool, RoundStart) {
		return c.IsSubagent, RoundStart{end: end, base: "before", known: true}
	}, func(c proto.Session) (bool, bool, string) { return false, onRecord[c.SessionID], "" })
	if p.Saw(parent, false, "within") || !p.Released(child) {
		t.Fatal("a clean parent end within the round did not release the child")
	}
	delete(onRecord, "child") // the record drops it meanwhile
	if rep, _ := SelectRankedSession(p.SettledRows([]proto.Session{child, parent}), p.Rank); rep.SessionID != "parent" {
		t.Errorf("representative = %s, want the clean parent over the newer aborted child", rep.SessionID)
	}
	earlier := p.Relink(func(c proto.Session, end string) (bool, RoundStart) {
		return c.IsSubagent, RoundStart{end: end, base: "within", known: true}
	})
	if earlier.Clean() || earlier.Released(child) || !earlier.Aborted(child) {
		t.Error("relinked to a round that starts at the parent's end, the child is still released")
	}
}

// TestProvenByTaskKeepsEachTasksProofs: two tasks share an all-stopped group. Each task's round starts on its own
// links where its bases say, and a clean end counts only for the task the session is linked to. The task whose
// parent closed within its round has its interrupted sub-agents proven; the other task's interrupted sub-agents (one
// under its parent, one under it only by its root session) are not proven by that end, in either direction.
func TestProvenByTaskKeepsEachTasksProofs(t *testing.T) {
	at := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	row := func(sid, parent, root string) proto.Session {
		c := historyRow(sid, parent != "" || root != "" || sid == "both", at)
		c.ParentSessionID, c.RootSessionID = parent, root
		return c
	}
	listed := []proto.Session{
		row("parent-a", "", ""), row("child-a", "parent-a", ""), // under A by its parent session alone
		row("both", "", ""),                                          // linked to both tasks: proven only once each has proven it
		row("parent-b", "", ""), row("deep-b", "gone-b", "parent-b"), // under B by its root session alone
		row("worker-b", "parent-a", "parent-a"), // linked to B, spawned by A's leader: B's
		row("sub-w", "worker-b", "parent-a"),    // under B's worker: B's, not A's by its root
		row("deep-w", "sub-w", "parent-a"),      // under it, two sessions down: B's too
		row("stray", "", ""),
	}
	links := []map[[2]string]bool{
		{{"box", "parent-a"}: true, {"box", "both"}: true},
		{{"box", "parent-b"}: true, {"box", "both"}: true, {"box", "worker-b"}: true},
	}
	ends := map[string]string{"parent-a": "a1", "parent-b": "b1"} // each parent's last turn closed cleanly with this end
	for _, tc := range []struct {
		name          string
		bases         [2]string // where task A's and task B's rounds start on their parents
		proven, apart []string
	}{
		{"a_closed_within_its_round", [2]string{"a0", "b1"}, []string{"parent-a", "child-a", "parent-b"},
			[]string{"both", "deep-b", "worker-b", "sub-w", "deep-w", "stray"}},
		{"b_closed_within_its_round", [2]string{"a1", "b0"}, []string{"parent-b", "deep-b", "worker-b", "sub-w", "deep-w", "parent-a"},
			[]string{"child-a", "both", "stray"}},
		{"both_closed_within_their_rounds", [2]string{"a0", "b0"},
			[]string{"parent-a", "child-a", "both", "parent-b", "deep-b", "worker-b", "sub-w", "deep-w"}, []string{"stray"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var asked [][]string
			proven := ProvenByTask(listed, links, func(i int, own []proto.Session) RoundProofs {
				var ids []string
				for _, c := range own {
					ids = append(ids, c.SessionID)
				}
				asked = append(asked, ids)
				return NewRoundProofs(own, func(c proto.Session, end string) (bool, RoundStart) {
					linked := links[i][[2]string{c.MachineID, c.SessionID}]
					return c.IsSubagent, RoundStart{end: end, base: tc.bases[i], known: linked && strings.HasPrefix(c.SessionID, "parent-"), linked: linked}
				}, func(c proto.Session) (bool, bool, string) {
					end, clean := ends[c.SessionID]
					return clean, !clean, end
				})
			})
			for _, id := range tc.proven {
				if !proven[[2]string{"box", id}] {
					t.Errorf("%s is not proven by the round of every task it belongs to: %v", id, proven)
				}
			}
			for _, id := range tc.apart {
				if proven[[2]string{"box", id}] {
					t.Errorf("%s is proven by another task's clean end, or by none: %v", id, proven)
				}
			}
			want := [][]string{{"parent-a", "child-a", "both"}, {"both", "parent-b", "deep-b", "worker-b", "sub-w", "deep-w"}}
			if !slices.EqualFunc(asked, want, slices.Equal[[]string]) {
				t.Errorf("each task's proofs read %v, want %v", asked, want)
			}
		})
	}
}
