package node

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/nwverse/persona/server/internal/agentexec/modelpool"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCurrentModesPrefersNewer(t *testing.T) {
	n := &Node{modes: map[string]sessionModes{}}
	old := time.Now().Add(-time.Minute)
	m := quickMeta{mode: "default", modeAt: old, effort: "high", effortAt: old}
	if mode, effort := n.currentModes("s", m); mode != "default" || effort != "high" {
		t.Fatalf("transcript only: %s %s", mode, effort)
	}
	n.noteModes("s", "plan", "") // set from the app after the transcript's last word
	if mode, effort := n.currentModes("s", m); mode != "plan" || effort != "high" {
		t.Fatalf("app wins: %s %s", mode, effort)
	}
	m.mode, m.modeAt = "auto", time.Now().Add(time.Second) // then the terminal changed it again
	if mode, _ := n.currentModes("s", m); mode != "auto" {
		t.Fatalf("newer transcript wins: %s", mode)
	}
}

// Claude Code 2.1.206's /effort is a slider (←/→, Enter), not the list with "for this session only".

// effortSlider330 is Claude Code 2.1.330's /effort slider with `footer` as its key hints.
func effortSlider330(footer string) string {
	return "❯ /effort\n\n  Effort\n  ──────────▲\n  low     medium     high     xhigh      max     ultracode\n  " + effortPickerDefault +
		"\n\n" + footer + "\n"
}

// tuiSetEffort confirms with "s" where 2.1.330's slider offers it (Enter would save the level as the default for new
// sessions, #13534), and with Enter on the 2.1.2xx slider.
func TestTuiSetEffortConfirmsForThisSession(t *testing.T) {
	empty := screenFixture(t, "claude-2.1.312-empty-162.ansi")
	done := "❯ /effort\n  ⎿  Set effort level to medium (this session only)\n\n❯ \n"
	for name, c := range map[string]struct{ footer, confirm string }{
		"2.1.330 with s": {"  ←/→ to adjust · s to use this session only · Enter to save · Esc to cancel", "s"},
		"2.1.330 Enter":  {"  ←/→ to adjust · Enter to use this session only · Esc to cancel", "enter"},
		"2.1.2xx":        {"  ←/→ to adjust · Enter to confirm · Esc to cancel", "enter"},
	} {
		picker := effortSlider330(c.footer)
		// The empty prompt; /effort and Enter open the picker; the level's keys leave it open; the confirm closes it.
		f := &fakePane{screens: []string{empty, picker, picker, done}}
		n := &Node{hosts: herdrHosts(f.serve(t))}
		if err := n.tuiSetEffort(context.Background(), "w1:p1", "medium"); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(f.keys) != 3 || !slices.Equal(f.keys[0], []string{"enter"}) || !slices.Equal(f.keys[1], modelpool.EffortPickerKeys("medium")) ||
			!slices.Equal(f.keys[2], []string{c.confirm}) {
			t.Fatalf("%s: keys %v, want the confirm %q", name, f.keys, c.confirm)
		}
	}
}

func TestTuiPickDefaultEffort(t *testing.T) {
	picker := func(marker int) string {
		hint := "~1.5x the estimated cost of medium (the default)"
		if marker == 1 {
			hint = effortPickerDefault
		}
		return "  Effort\n  " + strings.Repeat("─", marker*10) + "▲\n  low     medium     high     xhigh      max\n  " + hint +
			"\n  ←/→ to adjust · Enter to confirm · s for this session only · Esc to cancel"
	}
	// Opened on xhigh; lefts land on low, one right reaches medium, the model's default.
	f := &fakePane{screens: []string{picker(3), picker(0), picker(1), picker(2)}}
	n := &Node{hosts: herdrHosts(f.serve(t))}
	if err := modelpool.PickDefaultEffort(context.Background(), modesPaneDriver{n}, "w1:p1"); err != nil {
		t.Fatal(err)
	}
	if len(f.keys) != 2 || len(f.keys[0]) != 6 || f.keys[0][0] != "left" || !slices.Equal(f.keys[1], []string{"right"}) {
		t.Fatalf("keys %v", f.keys)
	}
	// No slot marked as the default (an organization's setting): give up instead of guessing.
	f = &fakePane{screens: []string{picker(0), picker(0), picker(2), picker(2), picker(2), picker(2)}}
	n = &Node{hosts: herdrHosts(f.serve(t))}
	if err := modelpool.PickDefaultEffort(context.Background(), modesPaneDriver{n}, "w1:p1"); err == nil {
		t.Fatal("no default found but no error")
	}
}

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
		n.switches().setRestart(sidA, proto.ModeBypass, time.Now(), 4242, "start-1")
		err := n.setModes(context.Background(), sidA, "plan", "high")
		code, data := refusalOf(t, err)
		if code != "dialog_open" || data["delivered"] != deliveredUnknown {
			t.Fatalf("cancelled restart+effort returned code=%q data=%v, want dialog_open delivered=unknown", code, data)
		}
		if got := n.switches().restartMode(sidA); got != "" {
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
		n.state.put(sidA, sessionState{Launcher: "claude"})
		n.putPendingSwitch(sidA, &proto.PendingSwitch{Launcher: "other"})
		hc.setScreen("t1", "────\n❯ \n────\n  ⏸ plan mode on (shift+tab to cycle)\n")
		hc.handle("terminal.send", func(map[string]any) any { return hcFail{"blocked"} })
		_, err := request(t, n, "session.modes", map[string]any{"session_id": sidA, "launcher": "claude", "effort": "high"})
		code, data := refusalOf(t, err)
		if code != "dialog_open" || data["delivered"] != deliveredUnknown || data["partial"] != true {
			t.Fatalf("cancelled launcher switch+effort = code=%q data=%v, want dialog_open delivered=unknown partial=true", code, data)
		}
		if n.pendingSwitch(sidA) != nil {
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

type nopWriteCloser struct{ bytes.Buffer }

func (*nopWriteCloser) Close() error { return nil }

func TestSyncAssistantModesAuto(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	if err := os.WriteFile(path, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(path)
	n := &Node{modes: map[string]sessionModes{}, paths: map[string]string{"s": path},
		metas: map[string]quickMeta{path: {size: st.Size(), mtime: st.ModTime()}}} // no reply yet
	out := &nopWriteCloser{}
	p := &assistantProc{id: "s"}
	p.stdin = &ackControlWriter{WriteCloser: out, p: p}
	sent := func() []any {
		var got []any
		for _, l := range strings.Split(strings.TrimSpace(out.String()), "\n") {
			if l == "" {
				continue
			}
			var r struct{ Request map[string]any }
			_ = json.Unmarshal([]byte(l), &r)
			got = append(got, r.Request["settings"].(map[string]any)["effortLevel"])
		}
		out.Reset()
		return got
	}

	n.noteModes("s", "", "high")
	if err := n.syncAssistantModes(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if got := sent(); len(got) != 1 || got[0] != "high" {
		t.Fatalf("high: %v", got)
	}
	n.noteModes("s", "", "auto")
	if err := n.syncAssistantModes(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if got := sent(); len(got) != 1 || got[0] != nil { // effortLevel: null
		t.Fatalf("auto: %v", got)
	}
	// The next reply runs at the model's default and the transcript says so; that must not pin it to medium.
	n.metas[path] = quickMeta{size: st.Size(), mtime: st.ModTime(), effort: "medium", effortAt: time.Now().Add(time.Minute)}
	if err := n.syncAssistantModes(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if got := sent(); len(got) != 0 {
		t.Fatalf("re-sent after the reply: %v", got)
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
func fakeAssistant(n *Node, id, startMode string) (*assistantProc, *lineSink) {
	sink := &lineSink{}
	p := &assistantProc{id: id, agent: "claude", launcher: "claude", cmd: &exec.Cmd{}, stdin: sink, exited: make(chan struct{}),
		ready: make(chan struct{}), mode: startMode, canBypass: startMode == proto.ModeBypass}
	p.stdin = &ackControlWriter{WriteCloser: sink, p: p}
	n.mu.Lock()
	n.processes.Register(id, "", p)
	n.mu.Unlock()
	return p, sink
}

// The mode the app set on an assistant conversation wins over its transcript, however new the transcript's word,
// and survives the node (persisted with the session state): an old "default" there locked the main one in (#2416).
func TestAssistantAppModeWinsOverTranscript(t *testing.T) {
	n := assistantNode(t)
	n.modes = map[string]sessionModes{}
	const id = "11111111-2222-3333-4444-555555555555"
	var saved []sessionState
	n.state.persist = func(_ string, v sessionState) { saved = append(saved, v) }
	n.state.put(id, sessionState{Launcher: "claude", Cwd: identity.AssistantDir(n.home)})
	before := len(saved) // the put's own write

	if err := n.setModes(context.Background(), id, "acceptEdits", "high"); err != nil {
		t.Fatal(err)
	}
	// One change of modes is one state write (#27930), with the model effort in it (#27730).
	if got := saved[before:]; len(got) != 1 || got[0].AppMode != "acceptEdits" || got[0].AppEffort != "high" || got[0].ModelEffort != "high" || got[0].Launcher != "claude" {
		t.Fatalf("not persisted with the session state in one write: %+v", got)
	}
	n.modes = map[string]sessionModes{} // the node restarted: only the hub's state is left
	m := quickMeta{mode: "default", modeAt: time.Now().Add(time.Hour), effort: "low", effortAt: time.Now().Add(time.Hour)}
	if mode, effort := n.currentModes(id, m); mode != "acceptEdits" || effort != "high" {
		t.Fatalf("transcript won over the app: %s %s", mode, effort)
	}
	// Setting the same again writes nothing.
	n.persistModes(id, "acceptEdits", "")
	if len(saved) != before+1 {
		t.Fatalf("rewrote an unchanged mode: %d writes", len(saved)-before)
	}
}

// bypassPermissions can't be set with a control request in a process started without it: an idle one ends, so the
// next message resumes in that mode; a busy one is left alone and no control request claims the switch.
func TestSetModesBypassOnAssistant(t *testing.T) {
	n := assistantNode(t)
	n.modes = map[string]sessionModes{}
	const id = "11111111-2222-3333-4444-555555555555"
	n.state.put(id, sessionState{Launcher: "claude", Cwd: "/home/u/.persona/assistant"})

	// Other modes: a control request to the running process.
	p, sink := fakeAssistant(n, id, "")
	if err := n.setModes(context.Background(), id, "acceptEdits", ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sink.String(), `"mode":"acceptEdits"`) || !strings.Contains(sink.String(), "set_permission_mode") {
		t.Fatalf("no control request: %q", sink.String())
	}

	// Busy: kept, and nothing sent for bypassPermissions.
	p.mu.Lock()
	p.busy = true
	p.mu.Unlock()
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
	if !p.needsRestartFor(proto.ModeBypass) {
		t.Fatal("the switch should wait for a new process")
	}
	if mode, _ := n.modesOf(id); mode != proto.ModeBypass {
		t.Fatalf("mode shown: %s", mode)
	}

	// Idle: the process ends; the next message starts one with --permission-mode bypassPermissions (spawnClaude reads
	// modesOf).
	p.mu.Lock()
	p.busy = false
	p.mu.Unlock()
	if err := n.setModes(context.Background(), id, proto.ModeBypass, ""); err != nil {
		t.Fatal(err)
	}
	n.mu.Lock()
	running := n.processes.Has(id)
	n.mu.Unlock()
	if running || !sink.closed {
		t.Fatalf("idle process not stopped: running %v, stdin closed %v", running, sink.closed)
	}
	if st, _ := n.state.get(id); st.AppMode != proto.ModeBypass {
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
	if got := strings.Count(sink2.String(), "set_permission_mode"); got != 2 || q.needsRestartFor(proto.ModeBypass) {
		t.Fatalf("started in bypass: %d control requests %q", got, sink2.String())
	}
}

// ackControlWriter makes in-memory assistant fakes acknowledge the settings they accept.
type ackControlWriter struct {
	io.WriteCloser
	p *assistantProc
}

func (w *ackControlWriter) Write(b []byte) (int, error) {
	n, err := w.WriteCloser.Write(b)
	var request struct {
		Type      string `json:"type"`
		RequestID string `json:"request_id"`
	}
	if err == nil && json.Unmarshal(b, &request) == nil && request.Type == "control_request" {
		w.p.controlResponse(assistantControlResponse{RequestID: request.RequestID, Subtype: "success"})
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
		set  func(n *Node, p *assistantProc) func()
	}{
		{name: "idle compaction", set: func(_ *Node, p *assistantProc) func() {
			p.compacting = true
			return func() {}
		}},
		{name: "manual compaction", set: func(_ *Node, p *assistantProc) func() {
			p.manual = true
			return func() {}
		}},
		{name: "queued input", set: func(_ *Node, p *assistantProc) func() {
			p.written = []assistantInput{{at: time.Now(), queued: true}}
			return func() {}
		}},
		{name: "unacknowledged input", set: func(_ *Node, p *assistantProc) func() {
			p.lifecycle = true
			p.written = []assistantInput{{at: time.Now()}}
			return func() {}
		}},
		{name: "pending control", set: func(_ *Node, p *assistantProc) func() {
			p.controls = map[string]chan assistantControlResponse{"req-1": make(chan assistantControlResponse, 1)}
			return func() {}
		}},
		{name: "active recovery", set: func(n *Node, p *assistantProc) func() {
			n.mu.Lock()
			n.recoveryReg().Replace(map[string]*assistantTurnRecovery{id: {proc: p}})
			n.mu.Unlock()
			return func() {}
		}},
		{name: "active hook flight", set: func(n *Node, _ *assistantProc) func() {
			return n.hookFlights.enter(id)
		}},
		{name: "assistantLife held", set: func(n *Node, _ *assistantProc) func() {
			return n.assistantExec().Life().Take(id)
		}},
	}

	for _, tc := range activeCases {
		t.Run("bypass restart keeps "+tc.name, func(t *testing.T) {
			n := assistantNode(t)
			n.modes = map[string]sessionModes{}
			n.state.put(id, sessionState{Launcher: "claude", Cwd: identity.AssistantDir(n.home)})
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
			if st, _ := n.state.get(id); st.AppMode != proto.ModeBypass {
				t.Fatalf("AppMode=%q, want %q", st.AppMode, proto.ModeBypass)
			}
		})
	}

	for _, tc := range activeCases {
		t.Run("interactive effort restart keeps "+tc.name, func(t *testing.T) {
			n := assistantNode(t)
			n.modes = map[string]sessionModes{}
			n.state.put(id, sessionState{Launcher: "claude", Cwd: identity.AssistantDir(n.home)})
			p, sink := fakeAssistant(n, id, proto.ModeBypass)
			p.tui = true
			p.effort = "low"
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
			if st, _ := n.state.get(id); st.AppEffort != "high" {
				t.Fatalf("AppEffort=%q, want high", st.AppEffort)
			}
		})
	}

	t.Run("bypass restart does not kill concurrently replaced process", func(t *testing.T) {
		n := assistantNode(t)
		n.modes = map[string]sessionModes{}
		n.state.put(id, sessionState{Launcher: "claude", Cwd: identity.AssistantDir(n.home)})
		oldProc, oldSink := fakeAssistant(n, id, "default")
		replacement, replSink := fakeAssistant(n, id, "default")
		// Restore oldProc as registered, then swap to replacement inside persistModes right before the stop step.
		n.mu.Lock()
		n.processes.Register(id, "", oldProc)
		n.mu.Unlock()
		swapped := false
		n.state.persist = func(_ string, v sessionState) {
			if !swapped && v.AppMode == proto.ModeBypass {
				swapped = true
				n.mu.Lock()
				n.processes.Register(id, "", replacement)
				n.mu.Unlock()
			}
		}

		if err := n.setModes(context.Background(), id, proto.ModeBypass, "high"); err != nil {
			t.Fatalf("setModes: %v", err)
		}
		if !swapped {
			t.Fatal("persist hook did not swap process")
		}
		n.mu.Lock()
		got := n.processes.Session(id)
		n.mu.Unlock()
		if got != replacement || replSink.closed {
			t.Fatalf("replacement process was killed: got=%p want=%p closed=%v", got, replacement, replSink.closed)
		}
		if oldSink.closed || strings.Contains(oldSink.String(), "apply_flag_settings") {
			t.Fatalf("stale old process was touched after replacement: closed=%v written=%q", oldSink.closed, oldSink.String())
		}
		if st, _ := n.state.get(id); st.AppMode != proto.ModeBypass || st.AppEffort != "high" {
			t.Fatalf("persisted state=%+v, want AppMode=%q AppEffort=high", st, proto.ModeBypass)
		}
	})

	t.Run("interactive effort restart does not kill concurrently replaced process", func(t *testing.T) {
		n := assistantNode(t)
		n.modes = map[string]sessionModes{}
		n.state.put(id, sessionState{Launcher: "claude", Cwd: identity.AssistantDir(n.home)})
		oldProc, oldSink := fakeAssistant(n, id, proto.ModeBypass)
		oldProc.tui = true
		oldProc.effort = "low"
		replacement, replSink := fakeAssistant(n, id, proto.ModeBypass)
		n.mu.Lock()
		n.processes.Register(id, "", oldProc)
		n.mu.Unlock()
		swapped := false
		n.state.persist = func(_ string, v sessionState) {
			if !swapped && v.AppEffort == "high" {
				swapped = true
				n.mu.Lock()
				n.processes.Register(id, "", replacement)
				n.mu.Unlock()
			}
		}

		if err := n.setModes(context.Background(), id, "", "high"); err != nil {
			t.Fatalf("setModes: %v", err)
		}
		if !swapped {
			t.Fatal("persist hook did not swap process")
		}
		n.mu.Lock()
		got := n.processes.Session(id)
		n.mu.Unlock()
		if got != replacement || replSink.closed || oldSink.closed {
			t.Fatalf("replacement killed or old touched: got=%p want=%p replClosed=%v oldClosed=%v", got, replacement, replSink.closed, oldSink.closed)
		}
		if st, _ := n.state.get(id); st.AppEffort != "high" {
			t.Fatalf("persisted AppEffort=%q, want high", st.AppEffort)
		}
	})
}
