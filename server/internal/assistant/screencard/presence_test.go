package screencard

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

func TestCodexAnswerPinsTheOriginalPane(t *testing.T) {
	row := proto.Session{Agent: "codex", SessionID: "thread", PaneID: "w1:p1"}
	d := screen.ParseDialog("  Update available · 0.1.0 → 0.2.0\n\n› 1. Update now\n  2. Skip\n  3. Skip until next version\n\n  enter continue · esc skip\n")
	params, err := AnswerOn(row, d, proto.Resolution{Option: "3"})
	if d == nil || err != nil || params["codex_pane"] != row.PaneID || params["rev"] != d.Rev || params["option"] != "3" {
		t.Fatalf("lost pane, prompt or choice: %v, %v", params, err)
	}
	row.Agent = "claude"
	if p, _ := AnswerOn(row, d, proto.Resolution{Option: "3"}); p["codex_pane"] != nil {
		t.Fatal("changed another agent's key routing")
	}
}

func TestScreenPresence(t *testing.T) {
	now := time.Unix(100, 0)
	live := proto.Session{Agent: "codex", SessionID: "thread", PaneID: "w1:p1", Status: proto.StatusBlocked, Rev: 20}
	history := proto.Session{Agent: "codex", SessionID: "thread", SourceKind: "codex_history", Status: proto.StatusOffline}
	owner := history
	owner.SourceKind, owner.Status = "codex_app_server", proto.StatusIdle
	flicker := live
	flicker.Status = proto.StatusWorking
	for _, gap := range [][]proto.Session{nil, {history}, {owner}, {flicker}, {{SessionID: "thread", Agent: "codex", Status: proto.StatusUnknown}}} {
		p := Watch(live)
		if p.Gone(Rows(gap)["thread"], now) || p.Gone(Rows([]proto.Session{live, history})["thread"], now.Add(5*time.Second)) || p.Expired(now.Add(time.Minute)) {
			t.Fatalf("transient observation ended the dialog: %+v", gap)
		}
	}
	p := Watch(live)
	if p.Gone(proto.Session{}, now) || p.Gone(proto.Session{}, now.Add(10*time.Second)) || !p.Expired(now.Add(15*time.Second)) || !p.Gone(live, now.Add(20*time.Second)) {
		t.Fatal("a silent gap must expire even if the same prompt returns before the next sweep")
	}
	flicker.Rev++
	if !Watch(live).Gone(flicker, now) {
		t.Fatal("a live turn with new transcript activity did not end the previous question")
	}
	next := live
	next.Rev++
	if !SameCapture(live, live) || SameCapture(live, next) || SameCapture(live, flicker) {
		t.Fatal("stale capture accepted after the turn advanced")
	}
	next.PaneID = "w2:p1"
	if !Watch(live).Gone(next, now) || !Watch(proto.Session{Agent: "claude"}).Gone(proto.Session{}, now) {
		t.Fatal("a different pane or agent inherited the old question")
	}
}

func TestScreenProbesCoalesceSlowReads(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var probes Probes
		row := proto.Session{Agent: "codex", SessionID: "thread", Status: proto.StatusBlocked}
		release := make(chan struct{})
		calls := make(chan string, 20)
		read := func(machine string, _ proto.Session) {
			calls <- machine
			<-release
		}
		for range 10 {
			probes.Schedule("one", row, read)
		}
		probes.Schedule("two", row, read)
		synctest.Wait()
		if len(calls) != 2 {
			t.Fatalf("overlapping reads: %d", len(calls))
		}
		close(release)
		synctest.Wait()
		if len(calls) != 3 {
			t.Fatalf("want a single trailing read, got %d total", len(calls))
		}
	})
}

func TestUpgradeWaitsForTheFinalCoalescedProbe(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var probes Probes
		row := proto.Session{Agent: "codex", SessionID: "thread", Status: proto.StatusBlocked}
		gate := make(chan struct{})
		reads := 0
		read := func(string, proto.Session) {
			<-gate
			reads++
		}
		probes.Schedule("one", row, read)
		complete := make(chan int, 1)
		go func() {
			probes.Refresh(t.Context(), "one", row, read)
			complete <- reads
		}()
		synctest.Wait()
		probes.Schedule("one", row, read)
		gate <- struct{}{}
		synctest.Wait()
		if len(complete) > 0 {
			t.Fatal("placeholder could ring while its final capture was pending")
		}
		close(gate)
		if n := <-complete; n != 2 {
			t.Fatalf("refresh returned after %d reads", n)
		}
	})
}

func TestPendingRefreshCannotInheritAReplacementRead(t *testing.T) {
	for _, change := range []string{"cancel", "pane", "revision", "gap"} {
		t.Run(change, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var probes Probes
				row := proto.Session{Agent: "codex", SessionID: "thread", PaneID: "w1:p1", Status: proto.StatusBlocked}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				gate := make(chan struct{})
				read := func(string, proto.Session) { <-gate }
				probes.Schedule("one", row, read)
				ring := make(chan bool, 1)
				go func() { ring <- probes.Refresh(ctx, "one", row, read) }()
				synctest.Wait()
				next := row
				switch change {
				case "cancel":
					cancel()
				case "pane":
					next.PaneID = "w2:p2"
				case "revision":
					next.Rev++
				case "gap":
					probes.Observe("one", nil)
				}
				probes.Schedule("one", next, read)
				synctest.Wait()
				if len(ring) == 0 || <-ring {
					t.Fatal("a canceled or superseded request must immediately decline a reminder")
				}
				close(gate)
				synctest.Wait()
			})
		})
	}
}

func TestExpiredPlaceholderCannotRingOnAnInvalidatedRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var probes Probes
		row := proto.Session{Agent: "codex", SessionID: "thread", PaneID: "w1:p1", Status: proto.StatusBlocked}
		gate := make(chan struct{})
		read := func(string, proto.Session) { <-gate }
		ring := make(chan bool, 1)
		go func() { ring <- probes.Refresh(t.Context(), "one", row, read) }()
		synctest.Wait()
		next := row
		next.Rev++ // a hook expiry can request a new capture before a list reaches Observe
		probes.Schedule("one", next, read)
		gate <- struct{}{}
		if <-ring {
			t.Fatal("the invalidated read permitted a reminder before the new read finished")
		}
		close(gate)
		synctest.Wait()
	})
}

func TestFirstScreenReadCannotCrossAListGap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var probes Probes
		row := proto.Session{Agent: "codex", SessionID: "thread", PaneID: "w1:p1", Status: proto.StatusBlocked}
		release := make(chan struct{})
		var accepted []bool
		read := func(machine string, s proto.Session) {
			<-release
			accepted = append(accepted, probes.Current(machine, s.SessionID))
		}
		probes.Schedule("one", row, read)
		synctest.Wait()
		probes.Observe("one", nil)
		probes.Observe("one", Rows([]proto.Session{row}))
		probes.Schedule("one", row, read)
		close(release)
		synctest.Wait()
		if len(accepted) != 2 || accepted[0] || !accepted[1] {
			t.Fatalf("only the new read may publish: %v", accepted)
		}
	})
}
