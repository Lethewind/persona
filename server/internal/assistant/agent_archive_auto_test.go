//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func TestArchiveClosedAfterSetting(t *testing.T) {
	ctx := context.Background()
	s, _ := newTaskService(t)
	if got := s.archiveClosedAfter(ctx); got != 3*24*time.Hour {
		t.Fatalf("default = %v", got)
	}
	for _, c := range []struct {
		days int
		want time.Duration
	}{{0, 0}, {7, 7 * 24 * time.Hour}, {-1, 3 * 24 * time.Hour}} {
		d := c.days
		setSettings(t, s, func(v *Settings) { v.ArchiveClosedDays = &d })
		if got := s.archiveClosedAfter(ctx); got != c.want {
			t.Errorf("days %d = %v, want %v", c.days, got, c.want)
		}
	}
	if v := s.view(ctx, false); v.ArchiveClosedDays != 3 {
		t.Fatalf("view says %d after an invalid value", v.ArchiveClosedDays)
	}
}

// What the to-dos say decides the candidates: the closed agent of an open task is kept however long it is idle, taken
// once its task has been done for long enough, and a review's reviewer never; off means none.
func TestAutoArchiveCandidatesFollowTheTodos(t *testing.T) {
	ctx := context.Background()
	s, f := newTaskService(t)
	todo := startedTask(t, s, f) // its agent is s1 of an open task
	old := time.Now().Add(-10 * 24 * time.Hour)
	free := closedAgent(old)
	free.SessionID = "free"
	reviewer := closedAgent(old)
	reviewer.SessionID = "rv"
	open := closedAgent(old)
	open.SessionID, open.Status, open.PaneID = "tab", proto.StatusIdle, "w2:p1"
	f.setSessions("box", closedAgent(old), free, reviewer, open)
	s.todos.mu.Lock() // the reviewer's link, as linkReviewer leaves it: released, source review
	at := time.Now()
	s.todos.todos[todo.ID].Agents = append(s.todos.todos[todo.ID].Agents,
		TodoAgent{MachineID: "box", SessionID: "rv", Source: sourceReview, ReleasedAt: &at})
	s.todos.mu.Unlock()

	ids := func(now time.Time) []string {
		var out []string
		for _, k := range s.autoArchiveCandidates(ctx, now) {
			out = append(out, k[1])
		}
		slices.Sort(out)
		return out
	}
	if got := ids(time.Now()); !slices.Equal(got, []string{"free"}) {
		t.Fatalf("candidates with the task open: %v", got)
	}
	if ok, err := s.autoDoneTodo(ctx, todo.ID, "done", time.Time{}); err != nil || !ok {
		t.Fatalf("auto done: %v %v", ok, err)
	}
	if got := ids(time.Now()); !slices.Equal(got, []string{"free"}) {
		t.Fatalf("candidates with the task done just now: %v", got)
	}
	if got := ids(time.Now().Add(4 * 24 * time.Hour)); !slices.Equal(got, []string{"free", "s1"}) {
		t.Fatalf("candidates three days after the task was done: %v", got)
	}
	off := 0
	setSettings(t, s, func(v *Settings) { v.ArchiveClosedDays = &off })
	if got := ids(time.Now().Add(4 * 24 * time.Hour)); len(got) != 0 {
		t.Fatalf("candidates while off: %v", got)
	}
}

// The pass archives a closed session idle for days with the apps' own archive (listed under Archived, restored by new
// activity), leaves the ones still open or recently active, and does nothing while off.
func TestClosedSessionArchivesItself(t *testing.T) {
	ctx := context.Background()
	ft := newFleetTest(t)
	ft.f.mu.Lock()
	ft.f.sessions["mac"] = nil // the fake hub reaches mac's node
	ft.f.mu.Unlock()
	if err := ft.s.ensureTodosLoaded(ctx); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-5 * 24 * time.Hour).UTC()
	row := func(id string, at time.Time) proto.Session {
		return proto.Session{MachineID: "mac", SessionID: id, Agent: "claude", Title: id, Status: proto.StatusOffline,
			State: proto.StateOffline, StartedByPersona: true, UpdatedAt: at}
	}
	open := row("open", old)
	open.Status, open.State, open.PaneID = proto.StatusIdle, proto.StateIdle, "w1:p1"
	asked := row("asked", old)
	asked.Queued = []string{"next"} // input waits to go in
	cut := row("cut-off", old)      // a restart interrupted the closed session
	cut.Status, cut.State = proto.StatusInterrupted, ""
	list := []proto.Session{row("closed-old", old), row("closed-new", time.Now().Add(-time.Hour).UTC()), open, asked, cut}
	ft.d.setSessions("mac", slices.Clone(list))

	off, days := 0, 3
	setSettings(t, ft.s, func(v *Settings) { v.ArchiveClosedDays = &off })
	if n := ft.s.archiveClosedSessions(ctx, time.Now()); n != 0 || len(archivedIDs(t, ft.s)) != 0 {
		t.Fatalf("archived %d while off: %v", n, archivedIDs(t, ft.s))
	}
	setSettings(t, ft.s, func(v *Settings) { v.ArchiveClosedDays = &days })
	for _, c := range ft.s.decorated("mac") {
		if c.SessionID == "cut-off" && (c.State != proto.StateUnknown || c.Status != proto.StatusInterrupted) {
			t.Fatalf("lost legacy restart fields in list: status %q, state %q", c.Status, c.State)
		}
	}
	if n := ft.s.archiveClosedSessions(ctx, time.Now()); n != 2 {
		t.Fatalf("archived %d sessions, want 2", n)
	}
	if got := archivedIDs(t, ft.s); len(got) != 2 || !got["closed-old"] || !got["cut-off"] {
		t.Fatalf("archived: %v", got)
	}
	if n := ft.s.archiveClosedSessions(ctx, time.Now()); n != 0 {
		t.Fatalf("archived %d more on the next pass", n)
	}
	// A message to it resumes it: new activity restores it, and the pass does not take it straight back.
	list[0].UpdatedAt = time.Now().UTC().Add(time.Second)
	ft.d.setSessions("mac", slices.Clone(list))
	if archivedIDs(t, ft.s)["closed-old"] {
		t.Fatal("new activity did not restore the archive")
	}
	if n := ft.s.archiveClosedSessions(ctx, time.Now().Add(2*time.Second)); n != 0 {
		t.Fatalf("archived %d right after it was restored", n)
	}
}

// The automatic archive of a Codex thread (here the App's, #25286) or a runtime session is Persona's alone: the tool is
// asked nothing when the pass archives it, when a list comes in, nor when new activity or the user restores it. The
// user's own archive still reaches the tool (#25036).
func TestAutoArchiveLeavesOtherToolsAlone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		ft := newFleetTest(t)
		ft.f.mu.Lock()
		ft.f.sessions["mac"] = nil // the fake hub reaches mac's node
		ft.f.mu.Unlock()
		if err := ft.s.ensureTodosLoaded(ctx); err != nil {
			t.Fatal(err)
		}
		nn := playNativeNode(ft, "mac")
		old := time.Now().Add(-5 * 24 * time.Hour).UTC()
		list := []proto.Session{
			{MachineID: "mac", SessionID: "codex-thread", Agent: "codex", SourceKind: "codex_history", Title: "codex",
				AgentSurface: transcript.SurfaceDesktop, Status: proto.StatusOffline, State: proto.StateOffline, UpdatedAt: old},
			{MachineID: "mac", SessionID: "agy-1", Agent: "agy", SourceKind: proto.SourceRuntime, Title: "agy",
				Status: proto.StatusOffline, State: proto.StateOffline, UpdatedAt: old},
		}
		ft.d.setSessions("mac", slices.Clone(list))
		// Archived and restored by hand once: Codex followed both, and its record says restored.
		archiveNative(t, ft.s, "codex-thread", true)
		archiveNative(t, ft.s, "codex-thread", false)
		asked := nn.calls()
		if len(asked) != 2 {
			t.Fatalf("the user's archive and restore: %v", asked)
		}
		later := time.Now().Add(4 * 24 * time.Hour) // past the restore's own idle time
		if n := ft.s.archiveClosedSessions(ctx, later); n != 2 {
			t.Fatalf("archived %d sessions, want 2", n)
		}
		nativeArchiveList(ft, list...) // Persona has it archived and Codex not: that stays so
		if c := nn.calls(); len(c) != len(asked) {
			t.Fatalf("the automatic archive asked the tools: %v", c[len(asked):])
		}
		// New activity restores it, and the tool is not asked to restore what it never archived.
		list[0].UpdatedAt = time.Now().UTC().Add(time.Second)
		nativeArchiveList(ft, list...)
		if archivedIDs(t, ft.s)["codex-thread"] {
			t.Fatal("new activity did not restore the archive")
		}
		if c := nn.calls(); len(c) != len(asked) {
			t.Fatalf("restoring the automatic archive asked the tool: %v", c[len(asked):])
		}
		// Nor when the user restores one by hand.
		archiveNative(t, ft.s, "agy-1", false)
		synctest.Wait()
		if c := nn.calls(); len(c) != len(asked) {
			t.Fatalf("restoring an automatic archive by hand asked the tool: %v", c[len(asked):])
		}
		// The user's archive is an ordinary one: Codex follows it.
		archiveNative(t, ft.s, "codex-thread", true)
		if c := nn.calls(); len(c) != len(asked)+1 || c[len(asked)] != deviceSessionArchive+" codex-thread" {
			t.Fatalf("the user's archive: %v", c)
		}
	})
}

// A finished task's automatic close is an automatic archive too: closing the agent does not ask its tool to archive
// it, whether the close went through or its metadata write failed (#25036).
func TestAutomaticArchiveCloseLeavesTheToolAlone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ft, rows := archiveTestService(t)
		nn := playNativeNode(ft, "mac")
		actx := withArchiveSource(t.Context(), &proto.ArchiveSource{Kind: proto.ArchiveSourceAutoClosed,
			Action: proto.ArchiveActionAutoClosed, Tool: "auto_close"})
		row := rows[1] // the Codex session
		at, err := ft.s.noteAgentArchiveAt(actx, row, true)
		if err != nil {
			t.Fatal(err)
		}
		row.ArchiveChangedAt = &at
		if _, err := ft.s.noteAgentArchiveClosed(t.Context(), row, time.Now(), true); err != nil {
			t.Fatal(err)
		}
		ft.s.retryNativeArchiveClosed(t.Context(), row)
		synctest.Wait()
		if c := nn.calls(); len(c) != 0 {
			t.Fatalf("the automatic close asked the tool: %v", c)
		}
	})
}

// An agy conversation an open to-do or a filing names by its pane's row is known by that id as an alias: the pass
// reads the links of every id the row has (agyaliases.go).
func TestAutoArchiveReadsTheRowsAliases(t *testing.T) {
	row := proto.Session{MachineID: "mac", SessionID: "agy-conversation", Agent: "agy", SourceKind: proto.SourceRuntime}
	row.SetAliases([]string{"agy-ws-pane"})
	done := time.Now().Add(-time.Hour)
	l := archiveread.SessionLinks{Open: map[[2]string]bool{{"mac", "agy-ws-pane"}: true}, Done: map[[2]string]time.Time{{"mac", "agy-ws-pane"}: done},
		Reviewers: map[[2]string]bool{}}
	open, filed, onTodo, _, lastDone := l.Row("mac", "mac", row, map[[2]string]bool{{"mac", "agy-ws-pane"}: true})
	if !open || !filed || !onTodo || !lastDone.Equal(done) {
		t.Fatalf("links through the alias: open %v filed %v on a to-do %v done %v", open, filed, onTodo, lastDone)
	}
}
