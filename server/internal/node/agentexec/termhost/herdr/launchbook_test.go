package herdr

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"pgregory.net/rapid"
)

const (
	bookPane = "w1:p1"
	bookOld  = "0d000000-0000-4000-8000-0000000000a1"
	bookNew  = "0d000000-0000-4000-8000-0000000000a2"
)

// A backfill claimed for a session that left the pane meanwhile records nothing over the pane's new agent.
func TestABackfillDoesNotOverwriteThePanesNewAgent(t *testing.T) {
	var b LaunchBook
	agent := host.Agent{Agent: "claude", PaneID: bookPane}
	u := b.Claim([]ResumeRow{NewResumeRow(agent, bookOld, "", BackfillState{Launcher: "claude"}, true)}).Starts()[0]
	b.Hold(bookPane, Launch{ID: bookNew, Launcher: "work"})
	spec, _ := u.Launch()
	if b.Resolved(u, spec) {
		t.Fatal("the session that left took the pane back")
	}
	if got, _ := b.Of(bookPane); got.ID != bookNew || got.Launcher != "work" {
		t.Fatalf("record = %+v", got)
	}
	if _, moved := b.Move(bookPane, bookOld, "0d000000-0000-4000-8000-0000000000a3", true); moved {
		t.Fatal("a move of the session that left changed the new one")
	}
}

// A pane whose server was replaced is reported again once; one whose server still answers is not.
func TestBackfillReportsAgainToANewServer(t *testing.T) {
	var b LaunchBook
	rep := &fakeReporter{server: "srv-1", version: "0.9.9"}
	spec := Launch{ID: bookOld, Agent: "claude"}
	b.Hold(bookPane, spec)
	b.Report(context.Background(), rep, bookPane, spec, []string{"eval", "claude"}, "", t.Logf)
	look := func() *BackfillPlan {
		p := b.Claim([]ResumeRow{NewResumeRow(host.Agent{Agent: "claude", PaneID: bookPane}, bookOld, "", BackfillState{Launcher: "claude"}, true)})
		b.Recheck(p, rep)
		return p
	}
	if p := look(); !p.Empty() {
		t.Fatalf("the same server: %+v", p)
	}
	rep.server = "srv-2"
	if p := look(); len(p.Moved()) != 1 || p.Moved()[0] != bookPane {
		t.Fatalf("a new server: %+v", p)
	}
	if p := look(); !p.Empty() {
		t.Fatalf("claimed twice: %+v", p)
	}
}

// Whatever starts, moves and settles in whatever order, a record only changes through the session it is of: a write that
// names another session changes nothing.
func TestRapidLaunchBookWritesOnlyItsOwnSession(t *testing.T) {
	ids := []string{bookOld, bookNew, "0d000000-0000-4000-8000-0000000000a3"}
	rapid.Check(t, func(t *rapid.T) {
		var b LaunchBook
		rep := &fakeReporter{server: "srv-1", version: "0.9.9"}
		want, held := Launch{}, false
		for range rapid.IntRange(1, 30).Draw(t, "steps") {
			id := rapid.SampledFrom(ids).Draw(t, "id")
			switch rapid.SampledFrom([]string{"hold", "move", "mode", "report", "claim"}).Draw(t, "op") {
			case "hold":
				want, held = Launch{ID: id, Agent: "claude", Mode: "plan"}, true
				b.Hold(bookPane, want)
			case "move":
				to := rapid.SampledFrom(ids).Draw(t, "to")
				if _, moved := b.Move(bookPane, id, to, true); moved != (held && want.ID == id) {
					t.Fatalf("move from %s: %v, record of %s", id, moved, want.ID)
				} else if moved {
					want.ID, want.Server = to, ""
				}
			case "mode":
				wantOK := held && want.ID == id && want.Mode != "" && want.Mode != "acceptEdits"
				if _, _, ok := b.FollowMode(id, "acceptEdits", false); ok != wantOK {
					t.Fatalf("mode for %s: %v, want %v (record %+v)", id, ok, wantOK, want)
				} else if ok {
					want.Mode = "acceptEdits"
				}
			case "report":
				b.Report(context.Background(), rep, bookPane, Launch{ID: id, Agent: "claude"}, nil, "", t.Logf)
				if held && want.ID == id {
					want.Server = "srv-1"
				}
			case "claim":
				p := b.Claim([]ResumeRow{NewResumeRow(host.Agent{Agent: "claude", PaneID: bookPane}, id, "", BackfillState{Launcher: "claude"}, true)})
				if taken := len(p.Starts()) == 1; taken == (held && want.ID == id) {
					t.Fatalf("claim of %s: %v, record of %s", id, taken, want.ID)
				} else if taken {
					want, held = Launch{ID: id, Agent: "claude", Launcher: "claude"}, true
				}
			}
			got, ok := b.Of(bookPane)
			if ok != held || got.ID != want.ID || got.Mode != want.Mode || got.Server != want.Server {
				t.Fatalf("record = %+v, want %+v", got, want)
			}
		}
	})
}
