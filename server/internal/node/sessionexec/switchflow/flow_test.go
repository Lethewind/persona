package switchflow

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// stage plays the CLIs, the terminal and the connection of one session, and writes down what a switch does to them.
type stage struct {
	shown
	host.Host
	did    []string
	busyAt int // the look that finds the agent at work, 0 for none
	looks  int
	draft  bool  // the last look finds a draft in the box
	start  error // how the start on the other side ends
	back   error // how coming back ends
	cwd    string
	during func() // while the new agent starts
	held   int    // what has the session
	bound  bool   // the CLI records its agents by their pane
	open   string // the stretch still open after the quit
	taken  int    // from this look on, the earlier session is open elsewhere, 0 for never
	parks  int
}

func (s *stage) do(what string) { s.did = append(s.did, what) }

// The terminal: its agent leaves at once, and its shell is in front after.
func (s *stage) Kind() string { return host.Herdr }
func (s *stage) PaneForeground(context.Context, host.PaneRef) ([]string, error) {
	return []string{"zsh"}, nil
}
func (s *stage) Refresh(context.Context)                                         {}
func (s *stage) Dir(context.Context, string) string                              { return s.cwd }
func (s *stage) StartAt(ctx context.Context, _ Site, _ []string) context.Context { return ctx }
func (s *stage) MoveTab(context.Context, Site, string, string)                   {}
func (s *stage) Quit(context.Context, string, string, func() error) (bool, error) {
	s.do("quit")
	return true, nil
}
func (s *stage) Ready(_ context.Context, _, _ string, again bool) error {
	if again && s.draft {
		return refuse("input_draft", "a draft")
	}
	return nil
}

// Its session: every check passes.
func (s *stage) Held(string) Held                              { return NewHeld(s.held) }
func (s *stage) Front(context.Context, string) (string, error) { return "w1:p1", nil }
func (s *stage) Site(context.Context, string) (Site, error) {
	return NewSite(host.Agent{PaneID: "w1:p1", Agent: "here"}, s, host.PaneRef{}), nil
}
func (s *stage) CLI(agent string) CLI {
	c := stageCLI{s}
	if agent == "there" {
		return NewCLI(agent, agent, c, c, nil, nil)
	}
	return NewCLI("here", "here", c, c, c, nil)
}
func (s *stage) LauncherCLI(context.Context, string) (string, error) { return "here", nil }
func (s *stage) LauncherModel(string) string                         { return "" }
func (s *stage) Starting(string) bool                                { return false }
func (s *stage) Handoff([]proto.EngineLeg, int, string, string, string) (string, error) {
	return "before", nil
}
func (s *stage) StartMode(_, mode string, _ bool) string                { return mode }
func (s *stage) FirstMessage(h *recordwire.Handoff, text string) string { return h.Text + text }

type plainLaunch struct{}

func (plainLaunch) ModelName() string { return "" }

type stageCLI struct{ s *stage }

func (c stageCLI) Own(string) (string, bool)               { return "own", true }
func (c stageCLI) VerifyOwn(context.Context, string) error { return nil }
func (c stageCLI) Busy(context.Context, string) string {
	if c.s.looks++; c.s.looks == c.s.busyAt {
		return "the agent is working"
	}
	return ""
}
func (c stageCLI) StillOpen(leg string) error {
	if leg == c.s.open {
		return errors.New("still open")
	}
	return nil
}
func (c stageCLI) Folder(string, host.Agent) string                { return c.s.cwd }
func (c stageCLI) CheckBack(context.Context, string, string) error { return nil }
func (c stageCLI) RanWith(string, record.View) Ran                 { return Ran{} }
func (c stageCLI) Departure(id, _ string) (string, string) {
	if c.s.bound {
		return "conversation", "native"
	}
	return id, ""
}
func (c stageCLI) ComeBack(context.Context, *Move) error { c.s.do("back"); return c.s.back }
func (c stageCLI) Left(*Move)                            {}
func (c stageCLI) CheckEffort(string) error              { return nil }
func (c stageCLI) CheckLauncher(context.Context, string, string) error {
	return nil
}
func (c stageCLI) Fresh(context.Context, proto.PendingSwitch) (string, string, error) {
	return "", "", nil
}
func (c stageCLI) Parked(context.Context, *Plan, string) (string, string, string) {
	if c.s.parks++; c.s.taken > 0 && c.s.parks >= c.s.taken {
		return "", "", "another pane has it open"
	}
	return c.s.cwd, "", ""
}
func (c stageCLI) StartLeg(_ context.Context, m *Move, h *recordwire.Handoff, _, _ string) (string, error) {
	id := switchedThread
	if h.Resumed {
		id = m.Parked()
	}
	c.s.do("start " + id)
	if c.s.during != nil {
		c.s.during()
	}
	return id, c.s.start
}
func (c stageCLI) RecordIn(pane, parked string) string {
	if c.s.bound {
		return pane
	}
	return parked
}
func (c stageCLI) Unseen(*Move, string)                      {}
func (c stageCLI) RecordedAs(*Move) (string, string, string) { return "", "", "" }
func (c stageCLI) AcceptedModel(*Move, string)               {}
func (c stageCLI) Off(string) bool                           { return false }
func (c stageCLI) PlanLauncher(context.Context, string, Site, proto.PendingSwitch) (string, Relaunch, error) {
	return c.s.cwd, plainLaunch{}, nil
}
func (c stageCLI) PlanStopped(context.Context, string, string, string) (string, error) {
	return "", nil
}
func (c stageCLI) Relaunch(_ context.Context, _, launcher, _, _ string, _ Ran) (string, error) {
	c.s.do("start " + launcher)
	if launcher == "own" {
		return "w1:p1", c.s.back
	}
	if c.s.during != nil {
		c.s.during()
	}
	return "w1:p1", c.s.start
}

func flowOn(s *stage, legs ...proto.EngineLeg) Flow {
	s.shown = shown{records: recordtest.New(map[string]recordtest.Row{sidA: {Launcher: "own", EngineHistory: legs}, sidC: {Launcher: "cx"}})}
	return New(&Book{}, choices{}, s.records, panesWith(sidA), sessionexec.NewDirectory(), s, s, s, time.Millisecond, func(string, ...any) {})
}

func codeOf(err error) string {
	var e *rpc.Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

// The order every switch follows, within one CLI and across two: looked at again just before the quit, one start for a
// message that may have gone, back on its own launcher only after a start that certainly failed.
func TestTheOrderOfASwitch(t *testing.T) {
	sure, unsure := errors.New("did not come up"), sessionexec.Uncertain(errors.New("no answer"))
	for _, c := range []struct {
		name             string
		stage            stage
		within, across   string // what is done to the terminal
		codeIn, codeOver string
	}{
		{"goes", stage{}, "quit, start work", "quit, start " + switchedThread, "", ""},
		{"busy at once", stage{busyAt: 1}, "", "", "", ""},
		{"a turn began during the checks", stage{busyAt: 2}, "", "", "", ""},
		{"a draft came during the checks", stage{draft: true}, "", "", "input_draft", "input_draft"},
		{"the start failed", stage{start: sure}, "quit, start work, start own", "quit, start " + switchedThread + ", back", proto.CodeSwitchFailed, proto.CodeSwitchFailed},
		{"neither came up", stage{start: sure, back: sure}, "quit, start work, start own", "quit, start " + switchedThread + ", back",
			proto.CodeSwitchFailedStopped, proto.CodeSwitchFailedStopped},
	} {
		c.stage.cwd = t.TempDir()
		within, across := c.stage, c.stage
		_, _, err := flowOn(&within).Apply(t.Context(), sidA, "w1:p1", proto.PendingSwitch{Launcher: "work", At: time.Now()}, false)
		if got := strings.Join(within.did, ", "); got != c.within || codeOf(err) != c.codeIn {
			t.Errorf("%s, within its CLI: %q (%v), want %q (%s)", c.name, got, err, c.within, c.codeIn)
		}
		_, err = flowOn(&across).Move(t.Context(), sidA, "w1:p1", "here", proto.PendingSwitch{Launcher: "cx", Agent: "there", At: time.Now()}, "hi", false)
		if got := strings.Join(across.did, ", "); got != c.across || codeOf(err) != c.codeOver {
			t.Errorf("%s, across: %q (%v), want %q (%s)", c.name, got, err, c.across, c.codeOver)
		}
	}

	// A start that may have the message is the last thing done: nothing starts again, and nothing is brought back.
	parked := proto.EngineLeg{SessionID: sidC, Agent: "there", Until: time.Now()}
	for _, legs := range [][]proto.EngineLeg{nil, {parked}} {
		s := stage{start: unsure, cwd: t.TempDir()}
		handled, err := flowOn(&s, legs...).Move(t.Context(), sidA, "w1:p1", "here", proto.PendingSwitch{Launcher: "cx", Agent: "there", At: time.Now()}, "hi", false)
		if !handled || !sessionexec.MaybeDelivered(err) || len(s.did) != 2 {
			t.Errorf("a start that may have the message, %d earlier sessions: %q (%v)", len(legs), s.did, err)
		}
	}

	// An earlier session that certainly did not come up gives way to a fresh one, once.
	s := stage{start: sure, cwd: t.TempDir()}
	_, _ = flowOn(&s, parked).Move(t.Context(), sidA, "w1:p1", "here", proto.PendingSwitch{Launcher: "cx", Agent: "there", At: time.Now()}, "hi", false)
	if want := []string{"quit", "start " + sidC, "start " + switchedThread, "back"}; !slices.Equal(s.did, want) {
		t.Errorf("an earlier session that did not come up: %q, want %q", s.did, want)
	}
}

// One replacement at a time: while a switch runs, another connection over the same book sees it, waits for it and cannot
// begin one; what the switch wrote after its own connection ended goes to that connection, and the switch ends once.
func TestAnotherConnectionWaitsForTheSwitchUnderWay(t *testing.T) {
	s := &stage{cwd: t.TempDir()}
	f := flowOn(s)
	next := connected()
	other := f
	other.conn, other.records = next, next.records
	ctx, leave := context.WithCancel(t.Context())
	waited := make(chan error, 1)
	s.during = func() {
		leave() // the caller goes away: the switch still ends
		if other.Refusal(sidA) == nil || !other.UnderWay(sidA) {
			t.Error("the next connection does not see the switch")
		}
		if _, ok := other.Occupy(sidA, proto.Session{SessionID: sidA}); ok {
			t.Error("the next connection began a second one")
		}
		if _, ok := f.book.Resuming(sidA); ok {
			t.Error("a Resume went ahead beside the switch")
		}
		go func() { waited <- f.book.Wait(context.Background(), sidA) }()
		f.book.Join(next)
		f.book.Receive(next, next.records)
		if !f.book.Keep(f.conn, recordtest.Saved(sidA, recordtest.Row{Launcher: "work", Cwd: "/w"})) {
			t.Error("the record of the switch was not kept for the next connection")
		}
	}
	if _, switched, err := f.Apply(ctx, sidA, "w1:p1", proto.PendingSwitch{Launcher: "work", At: time.Now()}, false); err != nil || !switched {
		t.Fatalf("switched %v: %v", switched, err)
	}
	if err := <-waited; err != nil {
		t.Errorf("the wait ended with %v", err)
	}
	if st, _ := recordtest.Get(next.records, sidA); st.Launcher != "work" {
		t.Errorf("the next connection has %+v", st)
	}
	if other.UnderWay(sidA) {
		t.Error("still under way")
	}
}

// The row of an agent recorded by its pane goes by another id than the conversation it runs: the earlier session is looked
// at again by its CLI's own answer, what a failed start wrote is put back where it was written, and what the agent leaves
// open is asked of the conversation, not of the pane it left.
func TestAConversationThatGoesByItsPane(t *testing.T) {
	parked := proto.EngineLeg{SessionID: sidC, Agent: "there", Until: time.Now()}
	move := func(s *stage) (Flow, error) {
		s.bound, s.cwd = true, t.TempDir()
		f := flowOn(s, parked)
		_, err := f.Move(t.Context(), sidA, "w1:p1", "here", proto.PendingSwitch{Launcher: "cx", Agent: "there", At: time.Now()}, "hi", false)
		return f, err
	}
	s := &stage{taken: 3} // the plan's look, the one just before the quit, the one just before the start
	if _, err := move(s); err != nil || !slices.Equal(s.did, []string{"quit", "start " + switchedThread}) {
		t.Errorf("an earlier session opened elsewhere since the quit: %q (%v)", s.did, err)
	}

	s = &stage{start: errors.New("did not come up")}
	s.during = func() {
		s.records.RecordSwitchStart("w1:p1", recordwire.SwitchStart{Launcher: "cx", Cwd: s.cwd, Legs: []proto.EngineLeg{parked}})
	}
	s.shown = shown{records: recordtest.New(nil)}
	f, err := move(s)
	if codeOf(err) != proto.CodeSwitchFailed {
		t.Fatalf("a failed start: %v", err)
	}
	if st, _ := f.records.Get("w1:p1"); len(st.EngineHistory()) != 0 {
		t.Errorf("the pane's record keeps the history of a start that failed: %+v", st.EngineHistory())
	}

	synctest.Test(t, func(*testing.T) { // exitWait passes at once
		s := &stage{open: "conversation"}
		if _, err := move(s); codeOf(err) != proto.CodeSwitchFailedStopped || !slices.Equal(s.did, []string{"quit"}) {
			t.Errorf("a conversation still open: %q (%v)", s.did, err)
		}
	})
}

// What has a session keeps a switch of it out before its terminal is looked for, whichever way the switch is asked for.
func TestWhatHasASessionKeepsItsSwitch(t *testing.T) {
	for _, c := range []struct {
		held                 int
		within, across, idle bool // whether it goes
	}{
		{0, true, true, true}, {HeldByAssistant, false, false, true}, {HeldByGuest, false, false, true}, {HeldByRuntime, false, false, true},
		{HeldUnread, false, false, true}, {HeldAsCodex, false, true, true}, {HeldByAppServer, false, false, false}, {HeldAsTraex, false, false, true},
		{HeldByVisitor, true, true, false},
	} {
		s := &stage{held: c.held, cwd: t.TempDir()}
		f := flowOn(s)
		for _, across := range []bool{false, true} {
			want := c.within
			if across {
				want = c.across
			}
			if _, err := f.Site(t.Context(), sidA, across, SwitchUnsupported); (err == nil) != want {
				t.Errorf("held %b, across %v: %v", c.held, across, err)
			}
		}
		// The waiting switch is the session's own launcher by now, so one that may go says so.
		f.put(sidA, &proto.PendingSwitch{Launcher: "own", At: time.Now()})
		if code := codeOf(f.Idle(t.Context(), sidA, "", "", "")); (code == proto.CodeSwitchStale) != c.idle {
			t.Errorf("held %b, at once: %q", c.held, code)
		}
	}
	f := flowOn(&stage{held: HeldByGuest})
	if _, err := f.Pick(t.Context(), sidA, "own", "", "", ""); codeOf(err) != proto.CodeSwitchUnsupported {
		t.Errorf("a guest's pick of its own launcher: %v", err)
	}
}

// Only an agent that changes launchers itself, running in one of Persona's terminals, takes a switch at once.
func TestSwitchNowTakesOnlyALiveAgentThatChangesLaunchers(t *testing.T) {
	s := &stage{}
	f := flowOn(s)
	if why := f.unfitNow(sidA); why != "" {
		t.Errorf("a live one: %q", why)
	}
	if want := "session " + sidC + " is not running in one of Persona's terminals: there is no agent to switch"; f.unfitNow(sidC) != want {
		t.Errorf("one that does not run: %q", f.unfitNow(sidC))
	}
	f.panes = panesRunning(sidA, "there")
	if want := "session " + sidA + " runs there, not here: it keeps its launcher"; f.unfitNow(sidA) != want {
		t.Errorf("one of another CLI: %q", f.unfitNow(sidA))
	}
	s.held = HeldByAppServer
	if want := "session " + sidA + " is a Codex session outside Persona's terminals: it keeps its launcher"; f.unfitNow(sidA) != want {
		t.Errorf("one outside: %q", f.unfitNow(sidA))
	}
}
