package node

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/node/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// shiftTab is the press that moves a Claude Code to its next permission mode, as herdr is sent it.
func shiftTab(pane string) string {
	return call("pane.send_text", map[string]any{"pane_id": pane, "text": "\x1b[Z"})
}

func TestPlanThenCardApprovalUsesRecordedMode(t *testing.T) {
	for _, tc := range []struct {
		name, recorded, clientMode, want string
	}{
		{"recorded edits beats an older client's bypass", "acceptEdits", proto.ModeBypass, "acceptEdits"},
		{"recorded bypass beats an older client's edits", proto.ModeBypass, "acceptEdits", proto.ModeBypass},
		{"unknown recorded mode keeps the client's choice", "futureMode", "default", "default"},
		{"recorded plan keeps the client's choice", "plan", "acceptEdits", "acceptEdits"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := codexTestNode(t)
			recordtest.Put(n.state, decidedSession, recordtest.Row{PlanThen: tc.recorded})
			fh := withFakeHub(t, n)
			fh.answer = func(ix proto.Interaction) proto.Resolution {
				if ix.Kind != proto.IxPlan || ix.ToolName != "ExitPlanMode" {
					t.Errorf("plan approval interaction = %+v", ix)
				}
				if ix.PlanThen != tc.recorded {
					t.Errorf("plan_then on the wire = %q, want %q", ix.PlanThen, tc.recorded)
				}
				approve := true
				return proto.Resolution{Approve: &approve, Mode: tc.clientMode}
			}
			out, _ := runPermissionHook(t, n, hookInput{HookEventName: "PermissionRequest", SessionID: decidedSession,
				PermissionMode: "plan", ToolName: "ExitPlanMode", ToolInput: hookwire.Payload(`{"plan":"Ship the fix."}`)})
			raw, err := json.Marshal(out)
			if err != nil {
				t.Fatal(err)
			}
			var response struct {
				Output struct {
					Event    string `json:"hookEventName"`
					Decision struct {
						Behavior     string `json:"behavior"`
						UpdatedInput struct {
							Plan string `json:"plan"`
						} `json:"updatedInput"`
						UpdatedPermissions []struct{ Type, Mode, Destination string } `json:"updatedPermissions"`
					} `json:"decision"`
				} `json:"hookSpecificOutput"`
			}
			if err := json.Unmarshal(raw, &response); err != nil {
				t.Fatal(err)
			}
			d := response.Output.Decision
			if response.Output.Event != "PermissionRequest" || d.Behavior != "allow" || d.UpdatedInput.Plan != "Ship the fix." || len(d.UpdatedPermissions) != 1 {
				t.Fatalf("plan approval output = %s", raw)
			}
			if u := d.UpdatedPermissions[0]; u.Type != "setMode" || u.Mode != tc.want || u.Destination != "session" {
				t.Fatalf("mode update = %+v, want setMode %q for the session; client answered %q", u, tc.want, tc.clientMode)
			}
		})
	}
}

func TestPlanThenFlagsKeepBypassReachable(t *testing.T) {
	// What the start adds is what puts bypass in the running session's cycle.
	args := strings.Fields("claude --session-id x" + modelpool.ModeFlags("plan", "") + secgate.PlanThenFlags("plan", proto.ModeBypass, proto.PermissionModes))
	if !modelpool.ArgsCanBypass(args) {
		t.Fatalf("a plan start that goes on in bypass cannot reach it: %v", args)
	}
	if modelpool.ArgsCanBypass(strings.Fields("claude --session-id x" + modelpool.ModeFlags("plan", "") + secgate.PlanThenFlags("plan", "auto", proto.PermissionModes))) {
		t.Fatal("a plan start that goes on in auto was given bypass")
	}
}

// A pick of plan mode in a running terminal keeps the mode it leaves, read before the pick itself is noted: approving the
// plan goes back to that one.
func TestPlanPickRemembersTheModeItLeaves(t *testing.T) {
	n, f, _ := herdrNode(t)
	seedAgents(t, n, f, claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", "/tmp/m", ""))
	recordtest.Put(n.state, sidA, recordtest.Row{Launcher: "claude", Cwd: "/tmp/m"})
	n.noteModes(sidA, proto.ModeBypass, "") // known to the ledger alone: the record has no mode to fall back on
	cycleModes(t, f, "w1:p1", "default")
	if err := setModes(t, n, sidA, proto.ModePlan, ""); err != nil {
		t.Fatal(err)
	}
	if st, _ := recordtest.Get(n.state, sidA); st.PlanThen != proto.ModeBypass {
		t.Fatalf("after the plan: %q, want %q", st.PlanThen, proto.ModeBypass)
	}
}

func TestDispatchReadonlyPreToolExecutionGuard(t *testing.T) {
	n := codexTestNode(t)
	for _, tc := range []struct {
		tool, cmd string
		ro, want  bool
	}{
		{"Bash", "echo x > /work/repo/out.txt", true, true}, {"Bash", "git status", true, false},
		{"Write", "", true, true}, {"ExitPlanMode", "", true, true}, {"Bash", "echo x > /work/repo/out.txt", false, false},
	} {
		n.state.AbandonStart("ro-1") // a record stays read-only while it lasts
		recordtest.Put(n.state, "ro-1", recordtest.Row{Launcher: "claude", Cwd: "/work/repo", DispatchReadonly: tc.ro})
		raw, _ := json.Marshal(map[string]any{"command": tc.cmd})
		if dec, blocked := n.dispatchReadonlyDecision(context.Background(), sockRequest{}, hookInput{HookEventName: "PreToolUse", SessionID: "ro-1", ToolName: tc.tool, Cwd: "/work/repo", ToolInput: raw}); blocked != tc.want || (blocked && dec == nil) {
			t.Fatalf("%+v blocked=%v dec=%v", tc, blocked, dec)
		}
	}
	before, _ := recordtest.New(map[string]recordtest.Row{"old": {DispatchReadonly: true}}).Snapshot("old")
	n.state.StartOtherAgent("fresh", n.resolveAlias, record.NewStartPlace(recordwire.StartHost{}, before.Clear(""), nil), "claude", "/work/repo", "", "", false)
	if !recordtest.Of(n.state, "fresh").DispatchReadonly {
		t.Fatal("Clear Context dropped DispatchReadonly")
	}
}

const (
	testPlanWatch = 400 * time.Millisecond
	testPlanEvery = 10 * time.Millisecond
)

// A plan approved in the terminal moves to the recorded mode; sent-back or unrecorded plans press no key.
func TestPlanThenAfterTerminalMovesToTheRecordedMode(t *testing.T) {
	n, f, _ := herdrNode(t)
	seedAgents(t, n, f, claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", "/tmp/m", ""))
	recordtest.Put(n.state, sidA, recordtest.Row{Pane: "w1:p1", Launcher: "claude", Cwd: "/tmp/m", PlanThen: "acceptEdits"})
	cycleModes(t, f, "w1:p1", "auto")
	f.reset()
	n.watchPlan(sidA, testPlanWatch, testPlanEvery, nil)
	waitWithin(t, 3*time.Second, "the recorded mode", func() bool { mode, _ := n.modesOf(sidA); return mode == "acceptEdits" })
	if !slices.Contains(f.trace(), shiftTab("w1:p1")) {
		t.Fatalf("no key pressed: %v", f.trace())
	}
}

func TestPlanThenAfterTerminalLeavesAlone(t *testing.T) {
	n, f, _ := herdrNode(t)
	seedAgents(t, n, f, claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", "/tmp/m", ""), claudeAgent(sidB, proto.StatusIdle, "w1:p2", "w1:t2", "w1", "/tmp/m", ""))
	recordtest.Put(n.state, sidA, recordtest.Row{Pane: "w1:p1", Launcher: "claude", Cwd: "/tmp/m", PlanThen: "acceptEdits"})
	recordtest.Put(n.state, sidB, recordtest.Row{Pane: "w1:p2", Launcher: "claude", Cwd: "/tmp/m"})
	cycleModes(t, f, "w1:p1", "plan")
	cycleModes(t, f, "w1:p2", "auto")
	f.reset()
	n.watchPlan(sidA, testPlanWatch, testPlanEvery, nil)
	n.watchPlan(sidB, testPlanWatch, testPlanEvery, nil)
	timer := time.NewTimer(testPlanWatch + 200*time.Millisecond)
	defer timer.Stop()
	<-timer.C
	if got := f.trace("pane.send_keys", "pane.send_text"); len(got) != 0 {
		t.Fatalf("a key was pressed: %v", got)
	}
}

func TestPlanThenWatchStopsWhenTheCardAnswers(t *testing.T) {
	n, f, _ := herdrNode(t)
	seedAgents(t, n, f, claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", "/tmp/m", ""))
	recordtest.Put(n.state, sidA, recordtest.Row{Pane: "w1:p1", Launcher: "claude", Cwd: "/tmp/m", PlanThen: "acceptEdits"})
	cycleModes(t, f, "w1:p1", "plan")
	n.watchPlan(sidA, testPlanWatch, testPlanEvery, nil)()
	cycleModes(t, f, "w1:p1", "auto")
	f.reset()
	timer := time.NewTimer(testPlanWatch + 100*time.Millisecond)
	defer timer.Stop()
	<-timer.C
	if got := f.trace("pane.send_keys", "pane.send_text"); len(got) != 0 {
		t.Fatalf("a key was pressed after the card answered: %v", got)
	}
}

func TestPlanAfterTerminalWithdrawsTheCard(t *testing.T) {
	for name, footer := range map[string]string{"approved": "auto", "sent back": "plan"} {
		n, f, _ := herdrNode(t)
		seedAgents(t, n, f, claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", "/tmp/m", ""))
		recordtest.Put(n.state, sidA, recordtest.Row{Pane: "w1:p1", Launcher: "claude", Cwd: "/tmp/m"}) // no recorded mode
		f.setScreen("w1:p1", screenFixture(t, "claude-2.1.312-trust-162.txt"))                          // a dialog: no footer
		var told atomic.Int32
		f.reset()
		stop := n.watchPlan(sidA, testPlanWatch, testPlanEvery, func() { told.Add(1) })
		waitWithin(t, 3*time.Second, "a few looks at the dialog", func() bool { return len(f.trace()) >= 4 })
		if told.Load() != 0 {
			t.Fatalf("%s: told while the dialog is up", name)
		}
		cycleModes(t, f, "w1:p1", footer)
		waitWithin(t, 3*time.Second, "the card to be told", func() bool { return told.Load() > 0 })
		stop()
		if told.Load() != 1 {
			t.Fatalf("%s: the card was told %d times, want 1", name, told.Load())
		}
	}
}

// modeTerminal is a Claude in w1:p1 whose next read can be held after it took its picture of the screen.
type modeTerminal struct {
	n        *Node
	f        *fakeHerdr
	screens  map[string]string
	hold     atomic.Bool
	fail     atomic.Bool // the read after the next key fails
	pictured chan struct{}
	release  chan struct{}
}

func newModeTerminal(t *testing.T) *modeTerminal {
	t.Helper()
	n, f, _ := herdrNode(t, true)
	n.logical = n.execution().Connect(t.Context())
	seedAgents(t, n, f, claudeAgent(sidA, proto.StatusWorking, "w1:p1", "w1:t1", "w1", "/tmp/m", ""))
	recordtest.Put(n.state, sidA, recordtest.Row{Pane: "w1:p1", Launcher: "claude", Cwd: "/tmp/m", StartedAt: time.Unix(1, 0)})
	n.hooks = newHookTurns()
	n.hooks.Agent(sidA, 4242, "a", time.Now())
	m := &modeTerminal{n: n, f: f, screens: footerScreens(t), pictured: make(chan struct{}), release: make(chan struct{})}
	var pressed atomic.Bool
	f.handle("pane.send_text", func(map[string]any) any { pressed.Store(m.fail.Load()); return map[string]any{} })
	f.handle("pane.read", func(p map[string]any) any {
		if pressed.Swap(false) {
			return herdrFail{"read_failed", "no screen"}
		}
		f.mu.Lock()
		text := f.screen[str(p["pane_id"])]
		f.mu.Unlock()
		if m.hold.Swap(false) {
			m.pictured <- struct{}{}
			<-m.release
		}
		return map[string]any{"read": map[string]any{"text": text}}
	})
	return m
}

// failChange fails a change of mode after its key, with the terminal last showing mode.
func (m *modeTerminal) failChange(t *testing.T, mode string) {
	t.Helper()
	m.f.setScreen("w1:p1", m.screens[mode])
	m.fail.Store(true)
	defer m.fail.Store(false)
	if err := m.n.setModes(t.Context(), sidA, "auto", ""); err == nil {
		t.Fatal("the change did not fail")
	}
}

func (m *modeTerminal) listed() string {
	m.n.mu.Lock()
	defer m.n.mu.Unlock()
	return m.n.settings.Mode(sidA)
}

// A screen settles what a failed change left only when it was read after that failure, from the same run in the same
// pane on the same connection, and never makes a session that may not write writable.
func TestFailedModeReadKeepsNewFailure(t *testing.T) {
	live := func(n *Node) { n.readLive(context.Background(), "w1:p1") }
	dialog := func(n *Node) { n.readDialogFor("w1:p1", &paneDialog{session: sidA}, false) }
	stay := func(*testing.T, *modeTerminal) {}
	fail := func(t *testing.T, m *modeTerminal) { m.failChange(t, "default") }
	put := func(change func(*recordtest.Row)) func(*testing.T, *modeTerminal) {
		return func(_ *testing.T, m *modeTerminal) {
			st, _ := recordtest.Get(m.n.state, sidA)
			change(&st)
			recordtest.Put(m.n.state, sidA, st)
		}
	}
	for _, tc := range []struct {
		name          string
		read          func(*Node)
		before, while func(*testing.T, *modeTerminal)
		shows, want   string
	}{
		{"read after the failure", live, fail, stay, "acceptEdits", "acceptEdits"},
		{"dialog read after the failure", dialog, fail, stay, "acceptEdits", "acceptEdits"},
		{"read before the failure", live, stay, fail, "acceptEdits", "default"},
		{"dialog read before the failure", dialog, stay, fail, "acceptEdits", "default"},
		{"the same failure again", live, fail, fail, "acceptEdits", "default"},
		{"another process", live, fail, func(_ *testing.T, m *modeTerminal) { m.n.hooks.Agent(sidA, 4343, "b", time.Now()) }, "acceptEdits", "default"},
		{"started again", live, fail, put(func(st *recordtest.Row) { st.StartedAt = time.Unix(2, 0) }), "acceptEdits", "default"},
		{"another connection", live, fail, func(t *testing.T, m *modeTerminal) { m.n.execution().Connect(t.Context()) }, "acceptEdits", "default"},
		{"another pane", live, fail, func(t *testing.T, m *modeTerminal) {
			seedAgents(t, m.n, m.f, claudeAgent(sidA, proto.StatusWorking, "w1:p2", "w1:t2", "w1", "/tmp/m", ""))
		}, "acceptEdits", "default"},
		{"another change under way", live, fail, func(_ *testing.T, m *modeTerminal) { m.n.books().Picks().Input().Take(sidA) }, "acceptEdits", "default"},
		{"read-only since", live, fail, put(func(st *recordtest.Row) { st.DispatchReadonly = true }), "acceptEdits", "default"},
		{"a visitor's since", live, fail, put(func(st *recordtest.Row) { st.Visitor = true }), "acceptEdits", "default"},
		{"a guest's since", live, fail, put(func(st *recordtest.Row) { st.Guest = []string{} }), "acceptEdits", "default"},
		{"read-only, shows plan", live, fail, put(func(st *recordtest.Row) { st.DispatchReadonly = true }), "plan", "plan"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newModeTerminal(t)
			tc.before(t, m)
			m.f.setScreen("w1:p1", m.screens[tc.shows])
			m.hold.Store(true)
			done := make(chan struct{})
			go func() { defer close(done); tc.read(m.n) }()
			<-m.pictured
			tc.while(t, m)
			close(m.release)
			<-done
			if got := m.listed(); got != tc.want {
				t.Fatalf("lists %q, want %q", got, tc.want)
			}
			m.f.setScreen("w1:p1", m.screens["auto"])
			if tc.read(m.n); tc.want == tc.shows && m.listed() != tc.want {
				t.Fatalf("a settled failure was settled again, to %q", m.listed())
			}
		})
	}
}

// A plan approved in the terminal and a change of mode from the app take turns: neither reads nor presses between the
// other's keys.
func TestPlanModeSerializesWithEdit(t *testing.T) {
	n, f, _ := herdrNode(t, true)
	seedAgents(t, n, f, claudeAgent(sidA, proto.StatusWorking, "w1:p1", "w1:t1", "w1", "/tmp/m", ""))
	recordtest.Put(n.state, sidA, recordtest.Row{Pane: "w1:p1", Launcher: "claude", Cwd: "/tmp/m", PlanThen: "acceptEdits"})
	cycleModes(t, f, "w1:p1", "auto")
	pressed, second := make(chan struct{}), make(chan string, 1)
	var editing atomic.Bool
	editing.Store(true)
	f.handle("pane.send_text", func(map[string]any) any {
		if !editing.Load() {
			return map[string]any{}
		}
		close(pressed)
		f.after(func(c herdrCall) {
			if editing.Load() && c.Method == "pane.read" {
				select {
				case second <- c.String():
				default:
				}
			}
		})
		timer := time.NewTimer(300 * time.Millisecond) // many looks of the watch
		defer timer.Stop()
		select {
		case c := <-second:
			t.Errorf("the plan's watch came between the edit's keys: %s", c)
		case <-timer.C:
		}
		editing.Store(false)
		return map[string]any{}
	})
	edited := make(chan error, 1)
	go func() { edited <- n.setModes(context.Background(), sidA, "default", "") }()
	<-pressed
	n.watchPlan(sidA, 5*time.Second, testPlanEvery, nil)
	if err := <-edited; err != nil {
		t.Fatal(err)
	}
	waitWithin(t, 3*time.Second, "the recorded mode", func() bool { mode, _ := n.modesOf(sidA); return mode == "acceptEdits" })
}

// A look at a plan approved in the terminal presses nothing once the card was answered, the run or the connection it was
// for is gone, or the session may not write any more.
func TestPlanFollowUpStopsWithItsRun(t *testing.T) {
	put := func(change func(*recordtest.Row)) func(*testing.T, *modeTerminal, func()) {
		return func(_ *testing.T, m *modeTerminal, _ func()) {
			st, _ := recordtest.Get(m.n.state, sidA)
			change(&st)
			recordtest.Put(m.n.state, sidA, st)
		}
	}
	for name, change := range map[string]func(*testing.T, *modeTerminal, func()){
		"nothing changed":   nil,
		"the card answered": func(_ *testing.T, _ *modeTerminal, stop func()) { stop() },
		"started again":     put(func(st *recordtest.Row) { st.StartedAt = time.Unix(2, 0) }),
		"another pane run": func(_ *testing.T, m *modeTerminal, _ func()) {
			m.n.state.ConfirmPaneRun(sidA, "w1:p1", time.Unix(1, 0))
		},
		"another process":    func(_ *testing.T, m *modeTerminal, _ func()) { m.n.hooks.Agent(sidA, 4343, "b", time.Now()) },
		"another connection": func(t *testing.T, m *modeTerminal, _ func()) { m.n.execution().Connect(t.Context()) },
		"read-only since":    put(func(st *recordtest.Row) { st.DispatchReadonly = true }),
		"a visitor's since":  put(func(st *recordtest.Row) { st.Visitor = true }),
		"a guest's since":    put(func(st *recordtest.Row) { st.Guest = []string{} }),
	} {
		t.Run(name, func(t *testing.T) {
			m := newModeTerminal(t)
			m.n.state.ConfirmPaneRun(sidA, "w1:p1", time.Unix(1, 0))
			cycleModes(t, m.f, "w1:p1", "auto")
			run := m.n.modeSite(sidA, "")
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			// The change comes while the look has the screen in hand, the last moment before its keys.
			decided := func() {
				if change != nil {
					change(t, m, stop)
				}
			}
			m.f.reset()
			if !m.n.lookAtPlan(ctx, sidA, "acceptEdits", run, decided) {
				t.Fatal("the watch goes on after the terminal decided")
			}
			if pressed := slices.Contains(m.f.trace(), shiftTab("w1:p1")); pressed != (change == nil) {
				t.Fatalf("pressed %v: %v", pressed, m.f.trace())
			}
		})
	}
}
