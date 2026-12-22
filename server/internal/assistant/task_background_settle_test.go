//go:build !assistant_shard || assistant_task

package assistant

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// A finished Agent whose only background work is background commands the node found stalled is no longer Working
// (#16418): its row keeps the commands and background_stalled_since for a look, and is not background_working. A
// subagent, a workflow or a Monitor beside them, or a turn that goes on, keeps the earlier rules.
func TestStalledBackgroundShellsDoNotKeepAFinishedAgentWorking(t *testing.T) {
	s, _ := newTaskService(t)
	stalled := proto.UnixTime32Of(time.Now().Add(-5 * time.Minute))
	shell := proto.BackgroundTask{ID: "b1", Kind: "shell", Command: "cmp only.json | head -2", MovedFromForeground: true}
	for _, tc := range []struct {
		name        string
		row         proto.Session
		state       string
		background  bool // background_working
		stalledKept bool
	}{
		{"stalled shell after the turn", proto.Session{Status: proto.StatusDone, Background: []proto.BackgroundTask{shell}, BackgroundStalledSince: stalled},
			proto.StateUnread, false, true},
		{"quiet shell not stalled yet", proto.Session{Status: proto.StatusDone, Background: []proto.BackgroundTask{shell}},
			proto.StateWorking, true, false},
		{"stalled shell beside a Monitor", proto.Session{Status: proto.StatusDone, BackgroundStalledSince: stalled,
			Background: []proto.BackgroundTask{shell, {ID: "m1", Kind: "monitor"}}}, proto.StateWorking, true, true},
		{"stalled shell beside a subagent", proto.Session{Status: proto.StatusDone, BackgroundStalledSince: stalled,
			Background: []proto.BackgroundTask{shell, {ID: "a1", Kind: "agent"}}}, proto.StateWorking, true, false},
		{"turn still going", proto.Session{Status: proto.StatusWorking, Background: []proto.BackgroundTask{shell}, BackgroundStalledSince: stalled},
			proto.StateWorking, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.row.SessionID, tc.row.MachineID, tc.row.Agent, tc.row.UpdatedAt = "s1", "box", "claude", time.Now().Add(-time.Minute)
			out := s.decorateInventory("box", []proto.Session{tc.row}, true)
			if len(out) != 1 {
				t.Fatalf("rows %+v", out)
			}
			got := out[0]
			if got.State != tc.state || got.BackgroundWorking != tc.background || (got.BackgroundStalledSince != 0) != tc.stalledKept ||
				len(got.Background) != len(tc.row.Background) {
				t.Fatalf("state %s background_working %v stalled %v background %d, want %s %v %v %d", got.State, got.BackgroundWorking,
					got.BackgroundStalledSince, len(got.Background), tc.state, tc.background, tc.stalledKept, len(tc.row.Background))
			}
		})
	}
}

// A done report counts only for the Agent and turn that produced it, and only for shells started before the report.
func TestTaskReportedDoneIsTheRoundsOwn(t *testing.T) {
	at := time.Now().UTC()
	agentA := proto.Session{MachineID: "box", SessionID: "s1", Status: proto.StatusDone, State: proto.StateWorking, BackgroundWorking: true,
		Background: []proto.BackgroundTask{{ID: "b1", Kind: "shell", MovedFromForeground: true, StartedAt: at.Add(-time.Minute)}}}
	agentB := proto.Session{MachineID: "box", SessionID: "s2", Status: proto.StatusDone, State: proto.StateWorking, BackgroundWorking: true,
		Background: []proto.BackgroundTask{{ID: "b2", Kind: "shell", MovedFromForeground: true, StartedAt: at.Add(-time.Minute)}}}
	report := func(kind, machine, session string, reportAt, updated time.Time) Todo {
		return Todo{Supervision: &Supervision{UpdatedAt: updated,
			Progress: &TaskProgress{Kind: kind, Text: "done", At: reportAt, machine: machine, session: session}}}
	}
	if _, ok := taskReportedDone(report(upReportDone, "box", "s1", at, at.Add(-time.Minute)), agentA); !ok {
		t.Fatal("a done report from the same Agent after the supervision last changed is this round's")
	}
	if _, ok := taskReportedDone(report(upReportDone, "box", "s1", at, at.Add(time.Minute)), agentA); ok {
		t.Fatal("a review or rework after the report starts another round")
	}
	if _, ok := taskReportedDone(report(upReportProgress, "box", "s1", at, at.Add(-time.Minute)), agentA); ok {
		t.Fatal("a progress report is no done report")
	}
	if _, ok := taskReportedDone(report(upReportDone, "box", "s1", at, at.Add(-time.Minute)), agentB); ok {
		t.Fatal("another Agent must not inherit Agent A's done report")
	}
	if _, ok := taskReportedDone(report(upReportDone, "", "", at, at.Add(-time.Minute)), agentA); ok {
		t.Fatal("an unattributed done report must not settle any Agent")
	}
	reopened := report(upReportDone, "box", "s1", at, at.Add(-time.Minute))
	later := at.Add(time.Second)
	reopened.ReopenedAt = &later
	if _, ok := taskReportedDone(reopened, agentA); ok {
		t.Fatal("the task opened again after the report")
	}
	if _, ok := taskReportedDone(Todo{}, agentA); ok {
		t.Fatal("a task without supervision has no done report")
	}
	done := report(upReportDone, "box", "s1", at, at.Add(-time.Minute))
	if !taskAgentSettledIn(done, []proto.Session{agentA}, agentA) {
		t.Fatal("Agent A's done report settles its own pre-report moved shell")
	}
	if taskAgentSettledIn(done, []proto.Session{agentA, agentB}, agentB) {
		t.Fatal("Agent A's done report must not settle Agent B's moved shell")
	}
	afterReport := agentA
	afterReport.Background = []proto.BackgroundTask{{ID: "b3", Kind: "shell", MovedFromForeground: true, StartedAt: at.Add(time.Second)}}
	if taskAgentSettledIn(done, []proto.Session{afterReport}, afterReport) {
		t.Fatal("a shell started after the done report must not be settled by the earlier report")
	}
}

// decoratedRow is what the manager's session list says of row (the manager decorates the node's rows; the fake
// answers sessions.list with them, as the hub's own list does).
func decoratedRow(t *testing.T, s *Service, row proto.Session) proto.Session {
	t.Helper()
	out := s.decorateInventory(row.MachineID, []proto.Session{row}, true)
	if len(out) != 1 {
		t.Fatalf("decorated %+v", out)
	}
	return out[0]
}

// listedDecorated has the manager hear the node's row and the fake list it as the manager decorates it. It returns once
// the manager has handled what the row shows: a turn that starts or ends runs on the fleet's queue after setSessions
// returns, and a start handled after the test's next step would take back a done report made in that turn (#16579).
func listedDecorated(t *testing.T, s *Service, f *fakeHub, row proto.Session) proto.Session {
	t.Helper()
	s.setSessions("box", []proto.Session{row})
	waitFleetOrder(t, s)
	d := decoratedRow(t, s, row)
	f.setSessions("box", d)
	return d
}

// The hang of #16418 end to end: a task Agent's foreground cmp hit the timeout and moved to the background, the Agent
// finished its work and its turn closed, and the command sat there. While the node has not judged it, the Agent is
// Working and the task waits, as before. Once the node marks it stalled, the row is no longer Working and the
// supervision sweep settles the closed turn: one receipt, one judgment, one supervision message, pending review.
func TestStalledBackgroundShellLetsTheSweepSettleTheTurn(t *testing.T) { turnBubble(t, stalledShell) }
func stalledShell(t *testing.T, s *Service, f *fakeHub, todo Todo) {
	sweeps(t, s, todo.ID, 1) // the manager's sweep has run: the turns' ledger is kept from here on
	shell := proto.BackgroundTask{ID: "b1", Kind: "shell", Description: "cmp only.json | head -2", MovedFromForeground: true,
		StartedAt: time.Now().Add(-10 * time.Minute)}
	working := turnRow(proto.StatusWorking, 1, "")
	listedDecorated(t, s, f, working)
	f.setItems(turnPage("turn-1", "", false)...)
	reply := "修好了，PR https://github.com/o/r/pull/901 已合并"
	f.setItems(turnPage("turn-1", reply, true)...)
	ended := turnRow(proto.StatusDone, 2, reply)
	ended.State, ended.Background = "", []proto.BackgroundTask{shell}
	if d := listedDecorated(t, s, f, ended); d.State != proto.StateWorking || !d.BackgroundWorking {
		t.Fatalf("a shell not judged yet keeps the finished Agent Working: %s %v", d.State, d.BackgroundWorking)
	}
	sweeps(t, s, todo.ID, 2)
	stillTurns(t, "while the shell is not judged", turnCounts{}, s, todo.ID, f)
	if now := todoNow(s, todo.ID); now.Supervision.State == reviewPending {
		t.Fatal("background work not judged stalled must not complete the task")
	}
	stalled := ended
	stalled.BackgroundStalledSince = proto.UnixTime32Of(time.Now().Add(-4 * time.Minute))
	d := listedDecorated(t, s, f, stalled)
	if d.State != proto.StateUnread || d.BackgroundWorking || d.BackgroundStalledSince == 0 || len(d.Background) != 1 {
		t.Fatalf("stalled shell row: state %s background_working %v stalled %v background %+v", d.State, d.BackgroundWorking,
			d.BackgroundStalledSince, d.Background)
	}
	sweeps(t, s, todo.ID, 2)
	wantTurns(t, "the sweep settles the closed turn", oneEach, s, todo.ID, f)
	if now := todoNow(s, todo.ID); now.DoneAt != nil || now.Supervision.State != reviewPending {
		t.Fatalf("not waiting for review: %+v %+v", now, now.Supervision)
	}
	sweeps(t, s, todo.ID, 2)
	stillTurns(t, "after later sweeps", oneEach, s, todo.ID, f)
}
