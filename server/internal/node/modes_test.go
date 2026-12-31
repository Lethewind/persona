package node

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/node/sessionexec/switchflow"
	"github.com/nwverse/persona/server/internal/proto"
)

func resetSettingsBook(n *Node) { n.settings = modelpool.Settings{} }

func TestTuiSetEffortReturnsDeliveryRefusalOnHerdrCore(t *testing.T) {
	n, hc := hcSession(t)
	hc.setScreen("t1", "────\n❯ \n────\n  ? for shortcuts\n")
	for kind, wantCode := range map[string]string{
		"blocked":     "dialog_open",
		"unavailable": "not_delivered",
	} {
		t.Run(kind, func(t *testing.T) {
			var sawForce any
			hc.handle("terminal.send", func(p map[string]any) any {
				sawForce = p["force"]
				return hcFail{kind}
			})
			err := n.tuiSetEffort(context.Background(), "herdr-core:t1", "high")
			code, data := refusalOf(t, err)
			if code != wantCode || data["delivered"] != "none" {
				t.Fatalf("tuiSetEffort(%s) = code %q data %v, want %q delivered=none", kind, code, data, wantCode)
			}
			if sawForce != nil {
				t.Fatalf("tuiSetEffort must not pass force, got %v", sawForce)
			}
		})
	}

	// When permission_mode is already active (no-op), a refused /effort still returns a definite delivered="none" refusal.
	t.Run("no-op mode+effort keeps definite refusal", func(t *testing.T) {
		hc.setScreen("t1", "────\n❯ \n────\n  ⏸ plan mode on (shift+tab to cycle)\n")
		hc.handle("terminal.send", func(map[string]any) any { return hcFail{"blocked"} })
		err := n.setModes(context.Background(), sidA, "plan", "high")
		code, data := refusalOf(t, err)
		if code != "dialog_open" || data["delivered"] != "none" {
			t.Fatalf("no-op mode+effort returned code=%q data=%v, want dialog_open delivered=none", code, data)
		}
	})

	// When permission_mode actually changes before /effort is refused, preserve the structured dialog_open code while
	// marking delivered="unknown" so client_ops does not record the partial request as failed/unapplied.
	t.Run("real mode transition+effort keeps code with unknown delivery", func(t *testing.T) {
		hc.setScreen("t1", "────\n❯ \n────\n  ? for shortcuts\n")
		hc.handle("terminal.keys", func(map[string]any) any {
			hc.setScreen("t1", "────\n❯ \n────\n  ⏸ plan mode on (shift+tab to cycle)\n")
			return map[string]any{}
		})
		hc.handle("terminal.send", func(map[string]any) any { return hcFail{"blocked"} })
		err := n.setModes(context.Background(), sidA, "plan", "high")
		code, data := refusalOf(t, err)
		if code != "dialog_open" || data["delivered"] != deliveredUnknown || data["partial"] != true {
			t.Fatalf("partial mode+effort returned code=%q data=%v, want dialog_open delivered=unknown partial=true", code, data)
		}
		if detail, _ := data["detail"].(string); detail == "" {
			t.Fatalf("partial mode+effort lost original refusal detail: %v", data)
		}
		if strings.Contains(err.Error(), "没有发出去") {
			t.Fatalf("partial mode+effort summary should not claim nothing was sent: %q", err.Error())
		}
	})

	// When permission_mode actually changes before /effort fails with unavailable, do not claim nothing was typed.
	t.Run("real mode transition+unavailable effort keeps partial summary", func(t *testing.T) {
		hc.setScreen("t1", "────\n❯ \n────\n  ? for shortcuts\n")
		hc.handle("terminal.keys", func(map[string]any) any {
			hc.setScreen("t1", "────\n❯ \n────\n  ⏸ plan mode on (shift+tab to cycle)\n")
			return map[string]any{}
		})
		hc.handle("terminal.send", func(map[string]any) any { return hcFail{"unavailable"} })
		err := n.setModes(context.Background(), sidA, "plan", "high")
		code, data := refusalOf(t, err)
		if code != "not_delivered" || data["delivered"] != deliveredUnknown || data["partial"] != true || data["reason"] != "terminal_refused" {
			t.Fatalf("partial unavailable returned code=%q data=%v", code, data)
		}
		if strings.Contains(err.Error(), "什么都没输入") {
			t.Fatalf("partial unavailable summary claimed nothing was typed: %q", err.Error())
		}
		if detail, _ := data["detail"].(string); detail == "" {
			t.Fatalf("partial unavailable lost detail: %v", data)
		}
	})

	// When dropping a queued permission restart already mutated state before /effort is refused, preserve the
	// structured code with delivered="unknown".
	t.Run("cancelled mode restart+effort keeps code with unknown delivery", func(t *testing.T) {
		hc.setScreen("t1", "────\n❯ \n────\n  ⏸ plan mode on (shift+tab to cycle)\n")
		hc.handle("terminal.send", func(map[string]any) any { return hcFail{"blocked"} })
		n.books().Switches().Restarts().Set(sidA, proto.ModeBypass, time.Now(), switchflow.NewProcess(4242, "start-1", "", 0))
		err := n.setModes(context.Background(), sidA, "plan", "high")
		code, data := refusalOf(t, err)
		if code != "dialog_open" || data["delivered"] != deliveredUnknown {
			t.Fatalf("cancelled restart+effort returned code=%q data=%v, want dialog_open delivered=unknown", code, data)
		}
		if got := n.books().Switches().Restarts().Ticket(sidA).Mode(); got != "" {
			t.Fatalf("queued restart was not dropped: %q", got)
		}
	})

	// session.modes reports changed=false when permission_mode was already active and changed=true when it transitioned.
	t.Run("session.modes reports changed flag accurately", func(t *testing.T) {
		hc.setScreen("t1", "────\n❯ \n────\n  ⏸ plan mode on (shift+tab to cycle)\n")
		res, err := request(t, n, "session.modes", map[string]any{"session_id": sidA, "permission_mode": "plan"})
		if err != nil {
			t.Fatalf("no-op session.modes: %v", err)
		}
		if res["changed"] != false {
			t.Fatalf("no-op session.modes reply = %v, want changed=false", res)
		}
		hc.setScreen("t1", "────\n❯ \n────\n  ? for shortcuts\n")
		hc.handle("terminal.keys", func(map[string]any) any {
			hc.setScreen("t1", "────\n❯ \n────\n  ⏸ plan mode on (shift+tab to cycle)\n")
			return map[string]any{}
		})
		res, err = request(t, n, "session.modes", map[string]any{"session_id": sidA, "permission_mode": "plan"})
		if err != nil {
			t.Fatalf("real session.modes: %v", err)
		}
		if res["changed"] != true {
			t.Fatalf("real session.modes reply = %v, want changed=true", res)
		}
	})

	// Cancelling a pending launcher switch via session.modes counts as an applied change if a subsequent /effort is refused.
	t.Run("cancelled launcher switch+effort keeps partial unknown delivery", func(t *testing.T) {
		recordtest.Put(n.state, sidA, recordtest.Row{Launcher: "claude"})
		n.state.QueueLauncher(sidA, &proto.PendingSwitch{Launcher: "other"})
		hc.setScreen("t1", "────\n❯ \n────\n  ⏸ plan mode on (shift+tab to cycle)\n")
		hc.handle("terminal.send", func(map[string]any) any { return hcFail{"blocked"} })
		_, err := request(t, n, "session.modes", map[string]any{"session_id": sidA, "launcher": "claude", "effort": "high"})
		code, data := refusalOf(t, err)
		if code != "dialog_open" || data["delivered"] != deliveredUnknown || data["partial"] != true {
			t.Fatalf("cancelled launcher switch+effort = code=%q data=%v, want dialog_open delivered=unknown partial=true", code, data)
		}
		if n.switching().Pending(sidA) != nil {
			t.Fatalf("pending launcher switch was not cleared")
		}
	})

	// When permission_mode switches and /effort is then blocked by an existing draft (plain error), partialModesErr
	// still marks delivered=unknown, partial=true, retryable=false and keeps the draft instructions in detail.
	t.Run("real mode transition+draft error keeps partial outcome and draft detail", func(t *testing.T) {
		hc.setScreen("t1", "────\n❯ \n────\n  ? for shortcuts\n")
		hc.handle("terminal.keys", func(map[string]any) any {
			hc.setScreen("t1", "────\n❯ unsent draft\n────\n  ⏸ plan mode on (shift+tab to cycle)\n")
			return map[string]any{}
		})
		err := n.setModes(context.Background(), sidA, "plan", "high")
		_, data := refusalOf(t, err)
		if data["delivered"] != deliveredUnknown || data["partial"] != true || data["retryable"] != false {
			t.Fatalf("partial draft error data=%v (err=%v), want delivered=unknown partial=true retryable=false", data, err)
		}
		if detail, _ := data["detail"].(string); !strings.Contains(detail, "输入框") {
			t.Fatalf("partial draft error lost draft instructions in detail: %v", data)
		}
	})
}

// The next reply runs at the model's default and the transcript says so; that must not pin auto to that level.
func TestWantedModesKeepAuto(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	writeFile(t, path, "{}\n")
	st, _ := os.Stat(path)
	n := &Node{}
	n.localTranscripts.Paths().Replace(map[string]string{"s": path}, nil)
	n.noteModes("s", "", "auto")
	n.transcriptMetaCache.Metas().Put(path, quickMeta{size: st.Size(), mtime: st.ModTime(), effort: "medium", effortAt: time.Now().Add(time.Minute)})
	if _, effort := (conversationEditor{n}).WantedModes("s", nil); effort != "auto" {
		t.Fatalf("auto became %q after the reply", effort)
	}
}

// lineSink records what the node writes to an assistant process's stdin.
type lineSink struct {
	mu     sync.Mutex
	b      strings.Builder
	closed bool
}

func (s *lineSink) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *lineSink) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	return nil
}

func (s *lineSink) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// fakeAssistant puts a running Claude process (no real one) in the node's table.
func fakeAssistant(n *Node, id, startMode string, started ...func(*procNow)) (*nodeassistant.Process, *lineSink) {
	sink := &lineSink{}
	in := &ackControlWriter{WriteCloser: sink}
	p := procNow{ProcessStart: agentexec.ProcessStart{ID: agentexec.SessionID(id), Agent: "claude", Launcher: "claude", Cmd: &exec.Cmd{}, Stdin: in, Mode: startMode, CanBypass: startMode == proto.ModeBypass}}.proc(started...)
	p.WatchedOn(nil, nil, false)
	in.p = p
	n.mu.Lock()
	n.processes.Register(id, "", p)
	n.mu.Unlock()
	return p, sink
}

// The mode the app set on an assistant conversation wins over its transcript, however new the transcript's word,
// and survives the node (persisted with the session state): an old "default" there locked the main one in (#2416).
func TestAssistantAppModeWinsOverTranscript(t *testing.T) {
	n := assistantNode(t)
	resetSettingsBook(n)
	const id = "11111111-2222-3333-4444-555555555555"
	var saved []recordtest.Row
	recordtest.OnSave(n.state, func(_ string, v recordtest.Row) { saved = append(saved, v) })
	recordtest.Put(n.state, id, recordtest.Row{Launcher: "claude", Cwd: identity.AssistantDir(n.home)})
	before := len(saved) // the put's own write

	if err := n.setModes(context.Background(), id, "acceptEdits", "high"); err != nil {
		t.Fatal(err)
	}
	// One change of modes is one state write (#27930), with the model effort in it (#27730).
	if got := saved[before:]; len(got) != 1 || got[0].AppMode != "acceptEdits" || got[0].AppEffort != "high" || got[0].ModelEffort != "high" || got[0].Launcher != "claude" {
		t.Fatalf("not persisted with the session state in one write: %+v", got)
	}
	resetSettingsBook(n) // the node restarted: only the hub's state is left
	m := quickMeta{mode: "default", modeAt: time.Now().Add(time.Hour), effort: "low", effortAt: time.Now().Add(time.Hour)}
	if mode, effort := n.currentModes(id, m); mode != "acceptEdits" || effort != "high" {
		t.Fatalf("transcript won over the app: %s %s", mode, effort)
	}
	// Setting the same again writes nothing.
	n.writeModes(id, "", "acceptEdits", "", false, false)
	if len(saved) != before+1 {
		t.Fatalf("rewrote an unchanged mode: %d writes", len(saved)-before)
	}
}

// bypassPermissions can't be set with a control request in a process started without it: an idle one ends, so the
// next message resumes in that mode; a busy one is left alone and no control request claims the switch.
func TestSetModesBypassOnAssistant(t *testing.T) {
	n := assistantNode(t)
	resetSettingsBook(n)
	const id = "11111111-2222-3333-4444-555555555555"
	recordtest.Put(n.state, id, recordtest.Row{Launcher: "claude", Cwd: "/home/u/.persona/assistant"})

	// Other modes: a control request to the running process.
	p, sink := fakeAssistant(n, id, "")
	if err := n.setModes(context.Background(), id, "acceptEdits", ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sink.String(), `"mode":"acceptEdits"`) || !strings.Contains(sink.String(), "set_permission_mode") {
		t.Fatalf("no control request: %q", sink.String())
	}

	// Busy: kept, and nothing sent for bypassPermissions.
	p.HoldTurn()
	before := sink.String()
	if err := n.setModes(context.Background(), id, proto.ModeBypass, ""); err != nil {
		t.Fatal(err)
	}
	n.mu.Lock()
	kept := n.processes.Session(id) == p
	n.mu.Unlock()
	if !kept || sink.String() != before {
		t.Fatalf("busy process: kept %v, sent %q", kept, strings.TrimPrefix(sink.String(), before))
	}
	if !p.NeedsRestartFor(proto.ModeBypass) {
		t.Fatal("the switch should wait for a new process")
	}
	if mode, _ := n.modesOf(id); mode != proto.ModeBypass {
		t.Fatalf("mode shown: %s", mode)
	}

	// Idle: the process ends; the next message starts one with --permission-mode bypassPermissions (spawnClaude reads
	// modesOf).
	p.ReleaseTurn()
	if err := n.setModes(context.Background(), id, proto.ModeBypass, ""); err != nil {
		t.Fatal(err)
	}
	n.mu.Lock()
	running := n.processes.Has(id)
	n.mu.Unlock()
	if running || !sink.closed {
		t.Fatalf("idle process not stopped: running %v, stdin closed %v", running, sink.closed)
	}
	if st, _ := recordtest.Get(n.state, id); st.AppMode != proto.ModeBypass {
		t.Fatalf("not persisted: %+v", st)
	}

	// A process started in bypassPermissions switches away and back with control requests.
	q, sink2 := fakeAssistant(n, id, proto.ModeBypass)
	if err := n.setModes(context.Background(), id, "default", ""); err != nil {
		t.Fatal(err)
	}
	if err := n.setModes(context.Background(), id, proto.ModeBypass, ""); err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(sink2.String(), "set_permission_mode"); got != 2 || q.NeedsRestartFor(proto.ModeBypass) {
		t.Fatalf("started in bypass: %d control requests %q", got, sink2.String())
	}
}

// ackControlWriter makes in-memory assistant fakes acknowledge the settings they accept.
type ackControlWriter struct {
	io.WriteCloser
	p      *nodeassistant.Process
	silent atomic.Bool // control requests get no answer
}

func (w *ackControlWriter) Write(b []byte) (int, error) {
	n, err := w.WriteCloser.Write(b)
	var request struct {
		Type      string `json:"type"`
		RequestID string `json:"request_id"`
	}
	if err == nil && json.Unmarshal(b, &request) == nil && request.Type == "control_request" && !w.silent.Load() {
		w.p.ControlResponse(agentexec.ControlResponse{RequestID: agentexec.ControlRequestID(request.RequestID), Subtype: "success"})
	}
	return n, err
}

// Mode and interactive-effort restarts in updateModes must never stop a Claude assistant process that is compacting,
// holds queued/unacknowledged input, has a pending control request, active recovery, in-flight hook, or assistantLife
// lock, nor stop a replacement process installed concurrently before the stop runs.
func TestSetModesRestartGuardsActiveAndReplacedProcess(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"

	activeCases := []struct {
		name string
		set  func(n *Node, p *nodeassistant.Process) func()
	}{
		{name: "idle compaction", set: func(_ *Node, p *nodeassistant.Process) func() {
			beginsIdleCompaction(t, p)
			return func() {}
		}},
		{name: "manual compaction", set: func(_ *Node, p *nodeassistant.Process) func() {
			p.CompactionAsked("", time.Now())
			return func() {}
		}},
		{name: "queued input", set: func(_ *Node, p *nodeassistant.Process) func() {
			holdsInput(t, p, true, agentexec.ProcessInput{})
			return func() {}
		}},
		{name: "unacknowledged input", set: func(_ *Node, p *nodeassistant.Process) func() {
			holdsInput(t, p, false, agentexec.ProcessInput{})
			return func() {}
		}},
		{name: "pending control", set: func(_ *Node, p *nodeassistant.Process) func() {
			in := nowOf(p).Stdin.(*ackControlWriter)
			in.silent.Store(true)
			defer in.silent.Store(false) // only this one stays unanswered
			return pendingControl(t, p)
		}},
		{name: "active recovery", set: func(n *Node, p *nodeassistant.Process) func() {
			n.mu.Lock()
			n.retried(p)
			n.mu.Unlock()
			return func() {}
		}},
		{name: "active hook flight", set: func(n *Node, _ *nodeassistant.Process) func() {
			return n.hookFlights.enter(id)
		}},
		{name: "assistantLife held", set: func(n *Node, _ *nodeassistant.Process) func() {
			return n.assistantExec().Life().Take(id)
		}},
	}

	for _, tc := range activeCases {
		t.Run("bypass restart keeps "+tc.name, func(t *testing.T) {
			n := assistantNode(t)
			resetSettingsBook(n)
			recordtest.Put(n.state, id, recordtest.Row{Launcher: "claude", Cwd: identity.AssistantDir(n.home)})
			p, sink := fakeAssistant(n, id, "default")
			cleanup := tc.set(n, p)
			defer cleanup()

			if err := n.setModes(context.Background(), id, proto.ModeBypass, ""); err != nil {
				t.Fatalf("setModes: %v", err)
			}
			n.mu.Lock()
			kept := n.processes.Session(id) == p
			n.mu.Unlock()
			if !kept || sink.closed {
				t.Fatalf("process was stopped during %s: kept=%v closed=%v", tc.name, kept, sink.closed)
			}
			if st, _ := recordtest.Get(n.state, id); st.AppMode != proto.ModeBypass {
				t.Fatalf("AppMode=%q, want %q", st.AppMode, proto.ModeBypass)
			}
		})
	}

	for _, tc := range activeCases {
		t.Run("interactive effort restart keeps "+tc.name, func(t *testing.T) {
			n := assistantNode(t)
			resetSettingsBook(n)
			recordtest.Put(n.state, id, recordtest.Row{Launcher: "claude", Cwd: identity.AssistantDir(n.home)})
			p, sink := fakeAssistant(n, id, proto.ModeBypass, func(v *procNow) { v.TUI = true; v.Effort = "low" })
			cleanup := tc.set(n, p)
			defer cleanup()

			if err := n.setModes(context.Background(), id, "", "high"); err != nil {
				t.Fatalf("setModes: %v", err)
			}
			n.mu.Lock()
			kept := n.processes.Session(id) == p
			n.mu.Unlock()
			if !kept || sink.closed {
				t.Fatalf("interactive process was stopped during %s: kept=%v closed=%v", tc.name, kept, sink.closed)
			}
			if st, _ := recordtest.Get(n.state, id); st.AppEffort != "high" {
				t.Fatalf("AppEffort=%q, want high", st.AppEffort)
			}
		})
	}

	// replacedOnce has a process of the conversation and the one that takes it over inside the first record when says.
	replacedOnce := func(t *testing.T, mode string, when func(recordtest.Row) bool, started ...func(*procNow)) (n *Node, oldSink, sink *lineSink, check func()) {
		n = assistantNode(t)
		resetSettingsBook(n)
		recordtest.Put(n.state, id, recordtest.Row{Launcher: "claude", Cwd: identity.AssistantDir(n.home)})
		replacement, sink := fakeAssistant(n, id, mode)
		_, oldSink = fakeAssistant(n, id, mode, started...)
		swapped := false
		recordtest.OnSave(n.state, func(_ string, v recordtest.Row) {
			if !swapped && when(v) {
				swapped = true
				n.mu.Lock()
				n.processes.Register(id, "", replacement)
				n.mu.Unlock()
			}
		})
		return n, oldSink, sink, func() {
			t.Helper()
			if got := n.localSessionProc(id); !swapped || got != replacement || sink.closed {
				t.Fatalf("replacement process was killed: swapped=%v got=%p want=%p closed=%v", swapped, got, replacement, sink.closed)
			}
		}
	}

	t.Run("bypass restart does not kill concurrently replaced process", func(t *testing.T) {
		n, oldSink, _, check := replacedOnce(t, "default", func(v recordtest.Row) bool { return v.AppMode == proto.ModeBypass })
		if err := n.setModes(context.Background(), id, proto.ModeBypass, "high"); err != nil {
			t.Fatalf("setModes: %v", err)
		}
		check()
		if oldSink.closed || strings.Contains(oldSink.String(), "apply_flag_settings") {
			t.Fatalf("stale old process was touched after replacement: closed=%v written=%q", oldSink.closed, oldSink.String())
		}
		if st, _ := recordtest.Get(n.state, id); st.AppMode != proto.ModeBypass || st.AppEffort != "high" {
			t.Fatalf("persisted state=%+v, want AppMode=%q AppEffort=high", st, proto.ModeBypass)
		}
	})

	t.Run("interactive effort restart does not kill concurrently replaced process", func(t *testing.T) {
		n, oldSink, _, check := replacedOnce(t, proto.ModeBypass, func(v recordtest.Row) bool { return v.AppEffort == "high" }, func(v *procNow) { v.TUI = true; v.Effort = "low" })
		if err := n.setModes(context.Background(), id, "", "high"); err != nil {
			t.Fatalf("setModes: %v", err)
		}
		check()
		if st, _ := recordtest.Get(n.state, id); oldSink.closed || st.AppEffort != "high" {
			t.Fatalf("old process closed=%v, persisted AppEffort=%q, want high", oldSink.closed, st.AppEffort)
		}
	})

	// The conversation goes to another process between the two requests: what the first process still confirms is no
	// setting of the conversation, and no success.
	t.Run("a confirmation after the replacement is not recorded", func(t *testing.T) {
		n, _, sink, check := replacedOnce(t, "default", func(v recordtest.Row) bool { return v.AppMode == "acceptEdits" })
		if err := n.setModes(context.Background(), id, "acceptEdits", "high"); !nodeassistant.ControlUnconfirmed(err) {
			t.Fatalf("setModes: %v, want it unconfirmed", err)
		}
		check()
		if st, _ := recordtest.Get(n.state, id); st.AppEffort != "" || n.settings.Effort(id) != "" || strings.Contains(sink.String(), "high") {
			t.Fatalf("the replaced process's effort was recorded: %q, %q", st.AppEffort, n.settings.Effort(id))
		}
	})
}
