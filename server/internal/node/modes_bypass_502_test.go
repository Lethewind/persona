package node

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func httpStatusForRPC(err error) (int, string) {
	rec := httptest.NewRecorder()
	apierr.Call(rec, err)
	var body struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	return rec.Code, body.Code
}

// When hooks have not recorded a running Claude Code process yet (for example right after a node restart or /exit),
// session.modes discovers the live process from pane.process_info. If it already carries a bypass flag, shift+tab
// switches directly without restarting.
func TestBypassDiscoversLiveProcessViaPaneProcessesAndSwitchesDirectly(t *testing.T) {
	n, f, _, _, _ := switchNode(t, proto.StatusIdle, nil)
	n.hooks = newHookTurns()
	run := withProcesses(t)
	run(4101, true)

	oldArgv := processArgv
	processArgv = func(pid int) ([]string, error) {
		if pid == 4101 {
			return []string{"claude", "--dangerously-skip-permissions"}, nil
		}
		return nil, errors.New("no such process")
	}
	t.Cleanup(func() { processArgv = oldArgv })

	f.reply("pane.process_info", map[string]any{
		"process_info": map[string]any{
			"foreground_processes": []any{map[string]any{"pid": 4101, "name": "claude"}},
		},
	})
	// Cycle includes bypassPermissions because the live process was started with the bypass flag.
	screens := map[string]string{
		"default":        "────────────\n❯ \n────────────\n? for shortcuts\n",
		proto.ModeBypass: "────────────\n❯ \n────────────\n⏵⏵ bypass permissions on (shift+tab to cycle)\n",
	}
	f.setScreen("w1:p1", screens["default"])
	f.after(func(c herdrCall) {
		if c.String() == shiftTab("w1:p1") {
			f.setScreen("w1:p1", screens[proto.ModeBypass])
		}
	})

	ans, err := request(t, n, "session.modes", map[string]any{"session_id": sidA, "permission_mode": proto.ModeBypass})
	if err != nil {
		t.Fatalf("session.modes bypass failed: %v", err)
	}
	if str(ans["applied"]) != "now" {
		t.Errorf("applied = %q, want now", str(ans["applied"]))
	}
	if restartTyped(f) != "" {
		t.Errorf("unexpected restart when process already had bypass flag")
	}
	if !strings.Contains(strings.Join(f.trace(), "\n"), shiftTab("w1:p1")) {
		t.Errorf("expected shift+tab to switch directly")
	}
}

// When hooks and sessions/<pid>.json have no entry yet for a running Claude Code process that lacks a bypass flag,
// session.modes falls back to pane.process_info, identifies the PID, and queues a clean restart instead of returning 502.
func TestBypassDiscoversLiveProcessViaPaneProcessesAndQueuesRestart(t *testing.T) {
	useSignedInClaudeProbe(t)
	n, f, _, cwd, _ := switchNode(t, proto.StatusIdle, nil)
	n.hooks = newHookTurns()
	run := withProcesses(t)
	run(4102, true)

	oldArgv := processArgv
	processArgv = func(pid int) ([]string, error) {
		if pid == 4102 {
			return []string{"claude", "--model", "deepseek-chat"}, nil
		}
		return nil, errors.New("no such process")
	}
	t.Cleanup(func() { processArgv = oldArgv })

	f.reply("pane.process_info", map[string]any{
		"process_info": map[string]any{
			"foreground_processes": []any{map[string]any{"pid": 4102, "name": "claude"}},
		},
	})
	quitsOn(f, "w1:p1", sidA, nil, shellPane("w1:p1", "w1:t1", "w1", cwd, sidA), func() {
		f.reply("pane.process_info", map[string]any{
			"process_info": map[string]any{
				"foreground_processes": []any{map[string]any{"pid": 1, "name": "zsh", "argv0": "-zsh"}},
			},
		})
	})
	comesUpWhen(f, "w1:p1", func(typed string) bool { return strings.Contains(typed, "--permission-mode "+proto.ModeBypass) })

	ans, err := request(t, n, "session.modes", map[string]any{"session_id": sidA, "permission_mode": proto.ModeBypass})
	if err != nil {
		t.Fatalf("session.modes bypass failed: %v", err)
	}
	if str(ans["applied"]) != "restart" {
		t.Errorf("applied = %q, want restart", str(ans["applied"]))
	}
	waitFor(t, "restart via discovered pane pid", func() bool { return restartTyped(f) != "" && n.books().Switches().Restarts().Ticket(sidA).Mode() == "" })
	waitFor(t, "restart settled", func() bool { return !n.books().Switches().InFlight(sidA) })
}

// If Persona still cannot identify the Claude Code PID, session.modes returns a coded modes_process_unknown refusal
// (HTTP 409 via apierr.Call), never an uncoded HTTP 502.
func TestBypassUnknownProcessReturnsCoded409Not502(t *testing.T) {
	n, _, _, _, _ := switchNode(t, proto.StatusIdle, nil)
	n.hooks = newHookTurns()
	err := pick(t, n, map[string]any{"permission_mode": proto.ModeBypass})
	if err == nil {
		t.Fatal("expected refusal when Claude process is unknown")
	}
	status, code := httpStatusForRPC(err)
	if status != http.StatusConflict || code != proto.CodeModesProcessUnknown {
		t.Fatalf("status=%d code=%q err=%v, want 409 %s", status, code, err, proto.CodeModesProcessUnknown)
	}
}

// When the running Claude process is known to lack a bypass flag and cannot be restarted automatically (for example
// unknown launcher), session.modes refuses with coded modes_bypass_unavailable (HTTP 409) without pressing shift+tab.
func TestBypassNonRestartableKnownProcessReturnsCoded409WithoutShiftTab(t *testing.T) {
	n, f, _ := herdrNode(t)
	seedAgents(t, n, f, claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", "/tmp/m", ""))
	knownProcess(t, n, 4103)
	f.reset()

	err := setModes(t, n, sidA, proto.ModeBypass, "")
	if err == nil {
		t.Fatal("expected refusal for non-restartable process without bypass flag")
	}
	status, code := httpStatusForRPC(err)
	if status != http.StatusConflict || code != proto.CodeModesBypassUnavailable {
		t.Fatalf("status=%d code=%q err=%v, want 409 %s", status, code, err, proto.CodeModesBypassUnavailable)
	}
	if got := f.trace("pane.send_keys", "pane.send_text"); len(got) != 0 {
		t.Errorf("pressed keys unnecessarily: %q", got)
	}
}

// A pick on a Cursor in a pane presses and types nothing there: shift+tab and /effort are Claude Code's.
func TestCursorPaneGetsNoModeKeys(t *testing.T) {
	n, f, _ := herdrNode(t)
	seedAgents(t, n, f, agentOf(cursorAgent, "", proto.StatusIdle, "w1:p1", "w1:t1", "w1", "/tmp/m", ""))
	id := otherSession(host.Agent{Agent: cursorAgent, PaneID: "w1:p1"})
	if a, live := n.agent(id); !live || a.Agent != cursorAgent {
		t.Fatalf("no Cursor runs in the pane: %+v", a)
	}
	f.setScreen("w1:p1", "  Cursor Agent\n\n ┌──────────────┐\n │ → Add a follow-up │\n └──────────────┘\n  Auto · 12%\n")
	f.reset()
	for _, picked := range []struct{ mode, effort string }{{mode: "acceptEdits"}, {mode: proto.ModeBypass}, {effort: "high"}, {mode: "plan", effort: "high"}} {
		err := setModes(t, n, id, picked.mode, picked.effort)
		if got := drove(f); rpcCode(err) != proto.CodeModesUnsupported || len(got) != 0 {
			t.Fatalf("%+v: %v, want %s with nothing driven: %q", picked, err, proto.CodeModesUnsupported, got)
		}
	}
}

// One listing without the agent's row is not an exit: the pane counts as stopped only once its shell is back in front.
func TestOneMissingRowIsNotAnExit(t *testing.T) {
	n, f, _, cwd, _ := switchNode(t, proto.StatusIdle, nil)
	n.hooks = newHookTurns()
	front := func(name string) {
		f.reply("pane.process_info", map[string]any{"process_info": map[string]any{"foreground_processes": []any{map[string]any{"pid": 999999, "name": name}}}})
	}
	front("node")
	f.reply("session.snapshot", snapshot(nil, nil, nil, []any{shellPane("w1:p1", "w1:t1", "w1", cwd, sidA)}))
	listSessions(t, n)
	if _, live := n.agent(sidA); live {
		t.Fatal("the row is still there")
	}
	if n.paneProcessStopped(t.Context(), sidA, "w1:p1") {
		t.Error("a program is still in front of the pane, and the session counts as stopped")
	}
	front("zsh")
	if !n.paneProcessStopped(t.Context(), sidA, "w1:p1") {
		t.Error("the shell is back in front, and the session does not count as stopped")
	}
}

// Pane-gone during a herdr pane.read returns coded modes_not_running (HTTP 409) from the terminal's own keys.
func TestTUISetModePaneGoneRefusalIsCodedNot502(t *testing.T) {
	n, f, _ := herdrNode(t)
	seedAgents(t, n, f, claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", "/tmp/m", ""))
	f.reply("pane.read", herdrFail{Code: "pane_not_found", Message: "pane w1:p1 not found"})
	err := setModes(t, n, sidA, "plan", "")
	status, code := httpStatusForRPC(err)
	if status != http.StatusConflict || code != proto.CodeModesNotRunning {
		t.Fatalf("status=%d code=%q err=%v, want 409 %s", status, code, err, proto.CodeModesNotRunning)
	}
}

// On a stopped Persona-started Claude session, switching permission_mode records the choice to apply on next Resume
// (applied: "resume"), survives clearing in-memory mode overrides (node restart), and feeds fillResume/resumeWith.
// A stopped session with no Persona state record still returns coded modes_not_running (HTTP 409, not 502).
func TestStoppedClaudeModeSavedForNextResumeAndSurvivesRestart(t *testing.T) {
	n, _, home := herdrNode(t)
	cwd := home
	// Write a transcript whose last entry recorded "default" mode in the past.
	writeTranscript(t, home, cwd, sidA, time.Now().Add(-time.Hour),
		`{"type":"user","timestamp":"2026-01-01T00:00:00Z","permissionMode":"default","message":{"role":"user","content":"hi"}}`)

	recordtest.Put(n.state, sidA, recordtest.Row{
		Launcher:        "claude",
		Cwd:             cwd,
		Pane:            "w1:p1",
		StartedAt:       time.Now().Add(-time.Hour),
		AppMode:         "default",
		AppModeExplicit: true,
	})

	ans, err := request(t, n, "session.modes", map[string]any{"session_id": sidA, "permission_mode": proto.ModeBypass})
	if err != nil {
		t.Fatalf("stopped Persona Claude mode pick failed: %v", err)
	}
	if ans["ok"] != true || str(ans["applied"]) != "resume" || ans["changed"] != true {
		t.Fatalf("answer = %+v, want ok=true applied=resume changed=true", ans)
	}

	st, ok := recordtest.Get(n.state, sidA)
	if !ok || st.AppMode != proto.ModeBypass || !st.AppModeExplicit || st.AppModeAt == 0 {
		t.Fatalf("persisted state = %+v, want bypassPermissions explicit with AppModeAt", st)
	}

	// Simulate a node restart clearing in-memory n.modes while persisted state remains.
	n.mu.Lock()
	resetSettingsBook(n)
	n.mu.Unlock()

	if mode, _ := n.modesOf(sidA); mode != proto.ModeBypass {
		t.Fatalf("modesOf after restart = %q, want %s", mode, proto.ModeBypass)
	}
	resumed := n.fillResume(sidA, resumed{})
	if resumed.mode != proto.ModeBypass {
		t.Fatalf("fillResume mode = %q, want %s", resumed.mode, proto.ModeBypass)
	}

	// An unknown / non-Persona stopped session still refuses with coded modes_not_running (HTTP 409).
	_, err = request(t, n, "session.modes", map[string]any{"session_id": sidB, "permission_mode": proto.ModeBypass})
	if err == nil {
		t.Fatal("expected refusal for stopped non-Persona session")
	}
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != proto.CodeModesNotRunning {
		t.Fatalf("err = %v, want coded %s", err, proto.CodeModesNotRunning)
	}
	if status, code := httpStatusForRPC(err); status != http.StatusConflict || code != proto.CodeModesNotRunning {
		t.Fatalf("status=%d code=%q, want 409 %s", status, code, proto.CodeModesNotRunning)
	}
}
