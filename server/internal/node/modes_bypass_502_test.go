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
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/screen"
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
		if isKeys("shift+tab")(c) && str(c.Params["pane_id"]) == "w1:p1" {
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
	if !strings.Contains(strings.Join(f.trace("pane.send_keys"), "\n"), "shift+tab") {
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
	waitFor(t, "restart via discovered pane pid", func() bool { return restartTyped(f) != "" && n.switches().restartMode(sidA) == "" })
	waitFor(t, "restart settled", func() bool { return !n.switches().inFlight(sidA) })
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
	if got := f.trace("pane.send_keys"); len(got) != 0 {
		t.Errorf("pressed keys unnecessarily: %q", got)
	}
}

// Terminal mode refusals (open dialog, missing composer, disappeared pane, exhausted cycle) all return coded RPC
// errors mapped to HTTP 409 rather than uncoded HTTP 502s.
func TestTUISetModeRefusalsAreCodedNot502(t *testing.T) {
	t.Run("dialog open", func(t *testing.T) {
		n, f, _ := herdrNode(t)
		seedAgents(t, n, f, claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", "/tmp/m", ""))
		f.setScreen("w1:p1", screenFixture(t, "claude-2.1.312-trust-162.txt"))
		err := setModes(t, n, sidA, "plan", "")
		status, code := httpStatusForRPC(err)
		if status != http.StatusConflict || code != screen.DialogOpen {
			t.Fatalf("status=%d code=%q err=%v, want 409 %s", status, code, err, screen.DialogOpen)
		}
	})

	t.Run("missing composer", func(t *testing.T) {
		n, f, _ := herdrNode(t)
		seedAgents(t, n, f, claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", "/tmp/m", ""))
		f.setScreen("w1:p1", "user@host:~/repo$ \n")
		err := setModes(t, n, sidA, "plan", "")
		status, code := httpStatusForRPC(err)
		if status != http.StatusConflict || code != proto.CodeModesNoComposer {
			t.Fatalf("status=%d code=%q err=%v, want 409 %s", status, code, err, proto.CodeModesNoComposer)
		}
	})

	t.Run("pane gone during read", func(t *testing.T) {
		n, f, _ := herdrNode(t)
		seedAgents(t, n, f, claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", "/tmp/m", ""))
		f.reply("pane.read", herdrFail{Code: "pane_not_found", Message: "pane w1:p1 not found"})
		err := setModes(t, n, sidA, "plan", "")
		status, code := httpStatusForRPC(err)
		if status != http.StatusConflict || code != proto.CodeModesNotRunning {
			t.Fatalf("status=%d code=%q err=%v, want 409 %s", status, code, err, proto.CodeModesNotRunning)
		}
	})

	t.Run("bypass cycle exhausted", func(t *testing.T) {
		n, f, _ := herdrNode(t)
		seedAgents(t, n, f, claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", "/tmp/m", ""))
		cycleModes(t, f, "w1:p1", "default")
		err := setModes(t, n, sidA, proto.ModeBypass, "")
		status, code := httpStatusForRPC(err)
		if status != http.StatusConflict || code != proto.CodeModesBypassUnavailable {
			t.Fatalf("status=%d code=%q err=%v, want 409 %s", status, code, err, proto.CodeModesBypassUnavailable)
		}
	})

	t.Run("non-bypass cycle exhausted", func(t *testing.T) {
		n, f, _ := herdrNode(t)
		seedAgents(t, n, f, claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", "/tmp/m", ""))
		// Screen stays stuck in default mode regardless of shift+tab.
		f.setScreen("w1:p1", "────────────\n❯ \n────────────\n? for shortcuts\n")
		err := setModes(t, n, sidA, "plan", "")
		status, code := httpStatusForRPC(err)
		if status != http.StatusConflict || code != proto.CodeModesTUIFailed {
			t.Fatalf("status=%d code=%q err=%v, want 409 %s", status, code, err, proto.CodeModesTUIFailed)
		}
	})
}

// tuiMode recognizes footers with a trailing divider below the status bar, "← for agents" default hint, and
// multi-line footers where an explicit non-default mode appears after "? for shortcuts".

// On a stopped Persona-started Claude session, switching permission_mode records the choice to apply on next Resume
// (applied: "resume"), survives clearing in-memory mode overrides (node restart), and feeds fillResume/resumeWith.
// A stopped session with no Persona state record still returns coded modes_not_running (HTTP 409, not 502).
func TestStoppedClaudeModeSavedForNextResumeAndSurvivesRestart(t *testing.T) {
	n, _, home := herdrNode(t)
	cwd := home
	// Write a transcript whose last entry recorded "default" mode in the past.
	writeTranscript(t, home, cwd, sidA, time.Now().Add(-time.Hour),
		`{"type":"user","timestamp":"2026-01-01T00:00:00Z","permissionMode":"default","message":{"role":"user","content":"hi"}}`)

	n.state.put(sidA, sessionState{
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

	st, ok := n.state.get(sidA)
	if !ok || st.AppMode != proto.ModeBypass || !st.AppModeExplicit || st.AppModeAt == 0 {
		t.Fatalf("persisted state = %+v, want bypassPermissions explicit with AppModeAt", st)
	}

	// Simulate a node restart clearing in-memory n.modes while persisted state remains.
	n.mu.Lock()
	n.modes = map[string]sessionModes{}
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
