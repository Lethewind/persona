package node

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
)

func stubUserProcessArgv(t *testing.T, fn func(bool) (map[int][]string, bool, bool)) {
	t.Helper()
	old := listUserProcessArgv
	listUserProcessArgv = fn
	t.Cleanup(func() { listUserProcessArgv = old })
}

func stubProcOpenFiles(t *testing.T, fn func(int) []string) {
	t.Helper()
	t.Cleanup(hostproc.SetOpenFilesForTest(fn))
}

func stubProcessTable(t *testing.T, fn func(context.Context) (map[int]proc, error)) {
	t.Helper()
	old := listProcessTable
	listProcessTable = fn
	t.Cleanup(func() { listProcessTable = old })
}

func stubPaneEnvOfPID(t *testing.T, fn func(int) map[string]string) {
	t.Helper()
	old := paneEnvOfPID
	paneEnvOfPID = fn
	t.Cleanup(func() { paneEnvOfPID = old })
}

// Regression test for cross-session pane hijacking:
// Session A is stopped, session B runs in pane w1:p1 on a live PID that still has a leftover
// sessions/<pid>.json from A's crashed process (different procStart). Picking Full access for A
// must save for A's next start, send zero keys to B's pane, and paneFor(A) must not return B's pane.
func TestStaleSessionFileDoesNotHijackAnotherSessionsPane(t *testing.T) {
	n, f, home := herdrNode(t)
	cwd := filepath.Join(home, "proj")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTranscript(t, home, cwd, sidA, time.Now().Add(-time.Hour),
		`{"type":"user","timestamp":"2026-01-01T00:00:00Z","permissionMode":"default","message":{"role":"user","content":"hi"}}`)
	recordtest.Put(n.state, sidA, recordtest.Row{
		Launcher:        "claude",
		Cwd:             cwd,
		StartedAt:       time.Now().Add(-time.Hour),
		AppMode:         "default",
		AppModeExplicit: true,
	})

	bPID := os.Getpid()
	curStart, _ := strings.CutPrefix(procStartMark(bPID), "linux:")
	staleStart := "1"
	if curStart == staleStart {
		staleStart = "2"
	}
	// Leftover sessions/<bPID>.json from A's crashed process (different start time than B's live process).
	dir := filepath.Join(home, ".claude", "sessions")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	staleBody := fmt.Sprintf(`{"pid":%d,"sessionId":%q,"cwd":%q,"entrypoint":"cli","kind":"interactive","procStart":%q}`, bPID, sidA, cwd, staleStart)
	if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%d.json", bPID)), []byte(staleBody), 0o600); err != nil {
		t.Fatal(err)
	}

	// Session B is live in pane w1:p1 on bPID.
	seedAgents(t, n, f, claudeAgent(sidB, proto.StatusIdle, "w1:p1", "w1:t1", "w1", cwd, ""))
	f.setScreen("w1:p1", "────────────\n❯ \n────────────\n? for shortcuts\n")
	stubUserProcessArgv(t, func(bool) (map[int][]string, bool, bool) {
		return map[int][]string{
			bPID: {"claude", "--resume", sidB, "--permission-mode", "default"},
		}, true, true
	})
	stubPaneEnvOfPID(t, func(pid int) map[string]string {
		if pid == bPID {
			return map[string]string{"HERDR_PANE_ID": "w1:p1"}
		}
		return nil
	})

	if gotPane, err := n.paneFor(context.Background(), sidA); err == nil {
		t.Fatalf("paneFor(stopped sidA) = %q, want error (must not return B's pane w1:p1)", gotPane)
	}
	if got := n.findLiveClaudeBySessionID(sidA, "", ""); got.Known() {
		t.Fatalf("findLiveClaudeBySessionID(stopped sidA) = %+v, want none (stale procStart must be ignored)", got)
	}

	f.reset()
	ans, err := request(t, n, "session.modes", map[string]any{"session_id": sidA, "permission_mode": proto.ModeBypass})
	if err != nil {
		t.Fatalf("stopped sidA bypass failed: %v", err)
	}
	if str(ans["applied"]) != "resume" {
		t.Fatalf("applied = %q, want resume", str(ans["applied"]))
	}
	for _, c := range f.calls() {
		if c.Method == "pane.send_keys" || c.Method == "pane.send_text" || c.Method == "agent.prompt" {
			t.Fatalf("input leaked into session B's pane %s: %+v", str(c.Params["pane_id"]), c)
		}
	}
}

// Covers live process recovery when pane.process_info does not directly name Claude:
// --resume <id> cmdline, --session-id <id> cmdline, open transcript fd, wrapper descendants,
// --fork-session exclusion, real pane labelling, and rejection of -p one-shots or /clear-switched processes.
func TestLiveClaudeRecoveryBySessionIDAndOpenFD(t *testing.T) {
	t.Run("recovers live process via --resume cmdline and rejects -p print process", func(t *testing.T) {
		useSignedInClaudeProbe(t)
		n, f, _, cwd, _ := switchNode(t, proto.StatusIdle, nil)
		n.hooks = newHookTurns()

		const (
			printPID = 5101
			livePID  = 5102
		)
		run := withProcesses(t)
		run(printPID, true)
		run(livePID, true)

		oldArgv := processArgv
		processArgv = func(pid int) ([]string, error) {
			switch pid {
			case printPID:
				return []string{"claude", "-p", "--resume", sidA, "--permission-mode", proto.ModeBypass}, nil
			case livePID:
				return []string{"claude", "--resume", sidA, "--permission-mode", "default"}, nil
			default:
				return nil, errors.New("no such process")
			}
		}
		t.Cleanup(func() { processArgv = oldArgv })
		stubUserProcessArgv(t, func(bool) (map[int][]string, bool, bool) {
			return map[int][]string{
				printPID: {"claude", "-p", "--resume", sidA, "--permission-mode", proto.ModeBypass},
				livePID:  {"claude", "--resume", sidA, "--permission-mode", "default"},
			}, true, true
		})

		quitsOn(f, "w1:p1", sidA, nil, shellPane("w1:p1", "w1:t1", "w1", cwd, sidA), func() {
			run(livePID, false)
		})
		comesUpWhen(f, "w1:p1", func(typed string) bool { return strings.Contains(typed, "--permission-mode "+proto.ModeBypass) })

		ans, err := request(t, n, "session.modes", map[string]any{"session_id": sidA, "permission_mode": proto.ModeBypass})
		if err != nil {
			t.Fatalf("cmdline recovery failed: %v", err)
		}
		if str(ans["applied"]) != "restart" {
			t.Fatalf("applied = %q, want restart (must ignore -p bypass process)", str(ans["applied"]))
		}
		waitFor(t, "restarted via cmdline recovery", func() bool { return restartTyped(f) != "" && n.books().Switches().Restarts().Ticket(sidA).Mode() == "" })
		waitFor(t, "settled", func() bool { return !n.books().Switches().InFlight(sidA) })
	})

	t.Run("recovers live process via open transcript fd and ignores cleared session", func(t *testing.T) {
		n, _, home, cwd, _ := switchNode(t, proto.StatusIdle, nil)
		n.hooks = newHookTurns()
		transcriptPath := writeTranscript(t, home, cwd, sidA, time.Now().Add(-time.Minute),
			`{"type":"user","timestamp":"2026-01-01T00:00:00Z","permissionMode":"default","message":{"role":"user","content":"hi"}}`)

		// Use this test's real live PID for clearedPID so liveClaudeForPID's sameProcess check passes for sidB.
		clearedPID := os.Getpid()
		openFDPID := clearedPID + 100000
		run := withProcesses(t)
		run(clearedPID, true)
		run(openFDPID, true)
		dir := filepath.Join(home, ".claude", "sessions")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		startMark, _ := strings.CutPrefix(procStartMark(clearedPID), "linux:")
		body := fmt.Sprintf(`{"pid":%d,"sessionId":%q,"cwd":%q,"entrypoint":"cli","kind":"interactive","procStart":%q}`, clearedPID, sidB, cwd, startMark)
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%d.json", clearedPID)), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}

		oldArgv := processArgv
		processArgv = func(pid int) ([]string, error) {
			switch pid {
			case clearedPID:
				return []string{"claude", "--resume", sidA}, nil
			case openFDPID:
				return []string{"claude"}, nil
			default:
				return nil, errors.New("no such process")
			}
		}
		t.Cleanup(func() { processArgv = oldArgv })
		stubUserProcessArgv(t, func(bool) (map[int][]string, bool, bool) {
			return map[int][]string{
				clearedPID: {"claude", "--resume", sidA},
				openFDPID:  {"claude"},
			}, true, true
		})
		stubProcOpenFiles(t, func(pid int) []string {
			if pid == openFDPID {
				return []string{transcriptPath}
			}
			return nil
		})

		gotPID := n.liveClaudeProcessInfo(context.Background(), sidA).PID()
		if gotPID != openFDPID {
			t.Fatalf("liveClaudeProcess = %d, want open-fd pid %d (not cleared pid %d)", gotPID, openFDPID, clearedPID)
		}
	})

	t.Run("recovers live process from descendant below pane wrapper", func(t *testing.T) {
		n, f, _, _, _ := switchNode(t, proto.StatusIdle, nil)
		n.hooks = newHookTurns()

		const (
			wrapperPID = 5301
			claudePID  = 5302
		)
		run := withProcesses(t)
		run(wrapperPID, true)
		run(claudePID, true)

		oldArgv := processArgv
		processArgv = func(pid int) ([]string, error) {
			switch pid {
			case wrapperPID:
				return []string{"bash", "-lc", "exec wrapper"}, nil
			case claudePID:
				return []string{"claude", "--session-id", sidA}, nil
			default:
				return nil, errors.New("no such process")
			}
		}
		t.Cleanup(func() { processArgv = oldArgv })
		stubUserProcessArgv(t, func(bool) (map[int][]string, bool, bool) { return nil, true, true })
		stubProcessTable(t, func(context.Context) (map[int]proc, error) {
			return map[int]proc{
				wrapperPID: {ppid: 1, cmd: "bash"},
				claudePID:  {ppid: wrapperPID, cmd: "claude"},
			}, nil
		})
		f.reply("pane.process_info", map[string]any{
			"process_info": map[string]any{
				"foreground_processes": []any{map[string]any{"pid": wrapperPID, "name": "bash", "argv0": "bash"}},
			},
		})

		gotPID := n.liveClaudeProcessInfo(context.Background(), sidA).PID()
		if gotPID != claudePID {
			t.Fatalf("liveClaudeProcess via descendant = %d, want %d", gotPID, claudePID)
		}
	})

	t.Run("fork-session argv never matches the original session ID", func(t *testing.T) {
		n, _, _ := herdrNode(t)
		const forkedPID = 5401
		run := withProcesses(t)
		run(forkedPID, true)
		stubUserProcessArgv(t, func(bool) (map[int][]string, bool, bool) {
			return map[int][]string{
				forkedPID: {"claude", "--resume", sidA, "--fork-session"},
			}, true, true
		})
		if got := n.findLiveClaudeBySessionID(sidA, "", ""); got.Known() {
			t.Fatalf("findLiveClaudeBySessionID matched forked process %+v to original session %s", got, sidA)
		}
	})

	t.Run("findLiveClaudeBySessionID labels match with its real pane, never blindly wantPane", func(t *testing.T) {
		n, _, _ := herdrNode(t)
		const matchPID = 5501
		run := withProcesses(t)
		run(matchPID, true)
		stubUserProcessArgv(t, func(bool) (map[int][]string, bool, bool) {
			return map[int][]string{
				matchPID: {"claude", "--resume", sidA},
			}, true, true
		})

		// Process is actually in w2:p9, not requested w1:p1 -> label as w2:p9.
		stubPaneEnvOfPID(t, func(pid int) map[string]string {
			if pid == matchPID {
				return map[string]string{"HERDR_PANE_ID": "w2:p9"}
			}
			return nil
		})
		if got := n.findLiveClaudeBySessionID(sidA, "w1:p1", ""); got.PID() != matchPID || got.Pane() != "w2:p9" {
			t.Fatalf("other-pane match = %+v, want pid=%d pane=w2:p9", got, matchPID)
		}

		// Process has no pane env at all -> label as "" (never w1:p1).
		stubPaneEnvOfPID(t, func(int) map[string]string { return nil })
		if got := n.findLiveClaudeBySessionID(sidA, "w1:p1", ""); got.PID() != matchPID || got.Pane() != "" {
			t.Fatalf("no-pane match = %+v, want pid=%d pane=\"\"", got, matchPID)
		}

		// Process is actually in w1:p1 -> label as w1:p1.
		stubPaneEnvOfPID(t, func(pid int) map[string]string {
			if pid == matchPID {
				return map[string]string{"HERDR_PANE_ID": "w1:p1"}
			}
			return nil
		})
		if got := n.findLiveClaudeBySessionID(sidA, "w1:p1", ""); got.PID() != matchPID || got.Pane() != "w1:p1" {
			t.Fatalf("matching-pane match = %+v, want pid=%d pane=w1:p1", got, matchPID)
		}
	})

	t.Run("fallback modes_process_unknown copy never tells user to wait for agent reply", func(t *testing.T) {
		if strings.Contains(strings.ToLower(errRestartProcessUnknown.Error()), "answered") ||
			strings.Contains(strings.ToLower(errRestartProcessUnknown.Error()), "wait for") {
			t.Fatalf("errRestartProcessUnknown still tells user to wait: %q", errRestartProcessUnknown.Error())
		}
	})
}

// Covers stopped-session persistence for permission_mode, model, and effort across offline sessions,
// external transcript-backed sessions, stale "unknown" herdr panes, unmapped managed-launcher model refusals,
// and launch flags on Resume/send.
func TestStoppedClaudePersistsModeModelEffortAndAppliesOnNextStart(t *testing.T) {
	t.Run("persists mode, model, effort on offline session and launches with saved flags on Resume", func(t *testing.T) {
		useSignedInClaudeProbe(t)
		n, f, home := herdrNode(t)
		cwd := filepath.Join(home, "proj")
		mustNoErr(t, os.MkdirAll(cwd, 0o755))
		writeTranscript(t, home, cwd, sidA, time.Now().Add(-time.Hour),
			`{"type":"user","timestamp":"2026-01-01T00:00:00Z","permissionMode":"default","message":{"role":"user","content":"hi"}}`)
		recordtest.Put(n.state, sidA, recordtest.Row{
			Launcher:        "claude",
			Cwd:             cwd,
			StartedAt:       time.Now().Add(-time.Hour),
			AppMode:         "default",
			AppModeExplicit: true,
		})

		// A pick of all three is one write: no saved record holds only a part of it.
		var saved []recordtest.Row
		recordtest.OnSave(n.state, func(_ string, st recordtest.Row) { saved = append(saved, st) })
		_, err := request(t, n, "session.modes", map[string]any{"session_id": sidA, "model": "claude-sonnet-4-5", "effort": "low", "permission_mode": "acceptEdits"})
		mustNoErr(t, err)
		if len(saved) != 1 || saved[0].AppMode != "acceptEdits" || saved[0].AppEffort != "low" || saved[0].Model != "claude-sonnet-4-5" {
			t.Fatalf("saved %+v", saved)
		}

		// Model-only change on stopped session returns applied="resume".
		ansModel, err := request(t, n, "session.modes", map[string]any{"session_id": sidA, "model": "claude-opus-4-6"})
		mustNoErr(t, err)
		if str(ansModel["applied"]) != "resume" || ansModel["changed"] != true {
			t.Fatalf("model answer = %+v, want applied=resume changed=true", ansModel)
		}

		// Effort-only change on stopped session returns applied="resume".
		ansEffort, err := request(t, n, "session.modes", map[string]any{"session_id": sidA, "effort": "high"})
		if err != nil {
			t.Fatalf("stopped effort pick failed: %v", err)
		}
		if str(ansEffort["applied"]) != "resume" || ansEffort["changed"] != true {
			t.Fatalf("effort answer = %+v, want applied=resume changed=true", ansEffort)
		}

		// Permission mode change on stopped session returns applied="resume".
		ansMode, err := request(t, n, "session.modes", map[string]any{"session_id": sidA, "permission_mode": proto.ModeBypass})
		if err != nil {
			t.Fatalf("stopped bypass pick failed: %v", err)
		}
		if str(ansMode["applied"]) != "resume" || ansMode["changed"] != true {
			t.Fatalf("mode answer = %+v, want applied=resume changed=true", ansMode)
		}

		// Simulate node restart: clear in-memory n.modes and offline scan cache.
		n.mu.Lock()
		resetSettingsBook(n)
		n.mu.Unlock()
		forgetOfflineScan()

		r := n.fillResume(sidA, resumed{})
		if r.mode != proto.ModeBypass || r.effort != "high" || r.execution.Model != "claude-opus-4-6" {
			t.Fatalf("fillResume after restart = mode:%q effort:%q model:%q, want bypassPermissions/high/claude-opus-4-6",
				r.mode, r.effort, r.execution.Model)
		}

		// Resuming launches Claude with all saved flags.
		f.reply("workspace.list", map[string]any{"workspaces": []any{}})
		f.reply("workspace.create", map[string]any{
			"workspace": map[string]any{"workspace_id": "w1"},
			"tab":       map[string]any{"tab_id": "w1:t1"},
			"root_pane": map[string]any{"pane_id": "w1:p1"},
		})
		startHerdr(f, "w1:p1", proto.StatusIdle)
		f.setScreen("w1:p1", screenFixture(t, "claude-2.1.312-empty-162.txt"))
		if _, err := request(t, n, "session.start", map[string]any{"resume_session_id": sidA}); err != nil {
			t.Fatalf("session.start resume failed: %v", err)
		}
		launched := restartTyped(f)
		for _, flag := range []string{"--resume " + sidA, "--permission-mode " + proto.ModeBypass, "--effort high", "--model claude-opus-4-6"} {
			if !strings.Contains(launched, flag) {
				t.Errorf("resume command %q missing %q", launched, flag)
			}
		}
	})

	t.Run("plain claude launcher clears saved model to empty when picking default", func(t *testing.T) {
		n, _, home := herdrNode(t)
		cwd := filepath.Join(home, "plainproj")
		mustNoErr(t, os.MkdirAll(cwd, 0o755))
		writeTranscript(t, home, cwd, sidA, time.Now().Add(-time.Hour),
			`{"type":"user","timestamp":"2026-01-01T00:00:00Z","permissionMode":"default","message":{"role":"user","content":"hi"}}`)
		recordtest.Put(n.state, sidA, recordtest.Row{
			Launcher:  "claude",
			Cwd:       cwd,
			Model:     "claude-opus-4-6",
			StartedAt: time.Now().Add(-time.Hour),
		})

		ans, err := request(t, n, "session.modes", map[string]any{"session_id": sidA, "model": "default"})
		mustNoErr(t, err)
		if str(ans["applied"]) != "resume" || ans["changed"] != true {
			t.Fatalf("answer = %+v, want applied=resume changed=true", ans)
		}
		if st, _ := recordtest.Get(n.state, sidA); st.Model != "" {
			t.Fatalf("st.Model = %q after picking default on plain claude launcher, want empty", st.Model)
		}
		if r := n.fillResume(sidA, resumed{}); r.execution.Model != "" {
			t.Fatalf("fillResume model = %q after picking default on plain claude launcher, want empty", r.execution.Model)
		}
	})

	t.Run("unmapped tier alias on stopped managed gateway launcher is refused instead of saved as default", func(t *testing.T) {
		n, _, home := herdrNode(t)
		cwd := filepath.Join(home, "gwproj")
		mustNoErr(t, os.MkdirAll(cwd, 0o755))
		writeTranscript(t, home, cwd, sidA, time.Now().Add(-time.Hour),
			`{"type":"user","timestamp":"2026-01-01T00:00:00Z","permissionMode":"default","message":{"role":"user","content":"hi"}}`)
		n.setManaged([]proto.ManagedLauncher{{
			Name:        "gw",
			BaseURL:     "https://gateway.example.com/v1",
			SonnetModel: "route/sonnet",
		}})
		recordtest.Put(n.state, sidA, recordtest.Row{
			Launcher:  "gw",
			Cwd:       cwd,
			Model:     "route/prev",
			StartedAt: time.Now().Add(-time.Hour),
		})

		// "opus" is not mapped on gw: refuse with assistant_model_unresolved and preserve st.Model.
		_, err := request(t, n, "session.modes", map[string]any{"session_id": sidA, "model": "opus"})
		if err == nil {
			t.Fatal("expected refusal for unmapped tier opus on managed gateway launcher")
		}
		if code, _ := refusalOf(t, err); code != "assistant_model_unresolved" {
			t.Fatalf("refusal code = %q (err=%v), want assistant_model_unresolved", code, err)
		}
		if st, _ := recordtest.Get(n.state, sidA); st.Model != "route/prev" {
			t.Fatalf("st.Model = %q after refusal, want unchanged route/prev", st.Model)
		}

		// Mapped tier "sonnet" saves its concrete gateway model ID.
		ansMapped, err := request(t, n, "session.modes", map[string]any{"session_id": sidA, "model": "sonnet"})
		if err != nil || str(ansMapped["applied"]) != "resume" {
			t.Fatalf("mapped sonnet = %+v, %v; want applied=resume", ansMapped, err)
		}
		if st, _ := recordtest.Get(n.state, sidA); st.Model != "route/sonnet" {
			t.Fatalf("st.Model = %q after mapped sonnet, want route/sonnet", st.Model)
		}

		// Explicit "default" is accepted and clears the saved override to follow launcher default.
		ans, err := request(t, n, "session.modes", map[string]any{"session_id": sidA, "model": "default"})
		if err != nil || str(ans["applied"]) != "resume" {
			t.Fatalf("explicit default = %+v, %v; want applied=resume", ans, err)
		}
		if st, _ := recordtest.Get(n.state, sidA); st.Model != "" {
			t.Fatalf("st.Model = %q after explicit default, want empty", st.Model)
		}
	})

	t.Run("send-triggered start on stopped fresh fork launches with saved mode, model, effort", func(t *testing.T) {
		useSignedInClaudeProbe(t)
		n, f, home := herdrNode(t)
		cwd := filepath.Join(home, "forkproj")
		if err := os.MkdirAll(cwd, 0o755); err != nil {
			t.Fatal(err)
		}
		writeTranscript(t, home, cwd, sidA, time.Now().Add(-time.Hour),
			`{"type":"user","timestamp":"2026-01-01T00:00:00Z","permissionMode":"default","message":{"role":"user","content":"hi"}}`)
		recordtest.Put(n.state, sidA, recordtest.Row{
			Launcher:  "claude",
			Cwd:       cwd,
			FreshFork: true,
			StartedAt: time.Now().Add(-time.Hour),
		})
		ans, err := request(t, n, "session.modes", map[string]any{
			"session_id":      sidA,
			"permission_mode": proto.ModeBypass,
			"model":           "claude-opus-4-6",
			"effort":          "high",
		})
		if err != nil {
			t.Fatalf("stopped fresh fork modes failed: %v", err)
		}
		if str(ans["applied"]) != "resume" {
			t.Fatalf("applied = %q, want resume", str(ans["applied"]))
		}
		f.reply("workspace.list", map[string]any{"workspaces": []any{}})
		f.reply("workspace.create", map[string]any{
			"workspace": map[string]any{"workspace_id": "w1"},
			"tab":       map[string]any{"tab_id": "w1:t1"},
			"root_pane": map[string]any{"pane_id": "w1:p1"},
		})
		startHerdr(f, "w1:p1", proto.StatusIdle)
		f.setScreen("w1:p1", screenFixture(t, "claude-2.1.312-empty-162.txt"))
		if _, err := request(t, n, "session.send", map[string]any{"session_id": sidA, "text": "continue", "owner_input": true}); err != nil {
			t.Fatalf("session.send on stopped fresh fork failed: %v", err)
		}
		launched := restartTyped(f)
		for _, flag := range []string{"--resume " + sidA, "--permission-mode " + proto.ModeBypass, "--effort high", "--model claude-opus-4-6"} {
			if !strings.Contains(launched, flag) {
				t.Errorf("send-triggered start command %q missing %q", launched, flag)
			}
		}
	})

	t.Run("stale unknown herdr pane with no live claude saves settings instead of modes_process_unknown", func(t *testing.T) {
		n, f, home := herdrNode(t)
		cwd := filepath.Join(home, "proj")
		if err := os.MkdirAll(cwd, 0o755); err != nil {
			t.Fatal(err)
		}
		writeTranscript(t, home, cwd, sidA, time.Now().Add(-time.Hour),
			`{"type":"user","timestamp":"2026-01-01T00:00:00Z","permissionMode":"default","message":{"role":"user","content":"hi"}}`)
		recordtest.Put(n.state, sidA, recordtest.Row{
			Launcher:  "claude",
			Cwd:       cwd,
			Pane:      "w1:p1",
			StartedAt: time.Now().Add(-time.Hour),
		})
		seedAgents(t, n, f, claudeAgent(sidA, proto.StatusUnknown, "w1:p1", "w1:t1", "w1", cwd, ""))
		f.reply("pane.process_info", map[string]any{
			"process_info": map[string]any{
				"foreground_processes": []any{map[string]any{"pid": 1, "name": "zsh", "argv0": "-zsh"}},
			},
		})
		f.setScreen("w1:p1", "user@host:~/proj$ \n")
		stubUserProcessArgv(t, func(bool) (map[int][]string, bool, bool) { return nil, true, true })

		ans, err := request(t, n, "session.modes", map[string]any{
			"session_id":      sidA,
			"permission_mode": proto.ModeBypass,
			"model":           "claude-sonnet-4-6",
			"effort":          "medium",
		})
		if err != nil {
			t.Fatalf("stale unknown pane mode switch failed: %v", err)
		}
		if str(ans["applied"]) != "resume" {
			t.Fatalf("applied = %q, want resume", str(ans["applied"]))
		}
		r := n.fillResume(sidA, resumed{})
		if r.mode != proto.ModeBypass || r.effort != "medium" || r.execution.Model != "claude-sonnet-4-6" {
			t.Fatalf("fillResume after stale pane save = mode:%q effort:%q model:%q", r.mode, r.effort, r.execution.Model)
		}
	})

	t.Run("external stopped Claude transcript saves without polluting StartedByPersona", func(t *testing.T) {
		n, _, home := herdrNode(t)
		cwd := filepath.Join(home, "extproj")
		if err := os.MkdirAll(cwd, 0o755); err != nil {
			t.Fatal(err)
		}
		writeTranscript(t, home, cwd, sidA, time.Now().Add(-time.Hour),
			`{"type":"user","timestamp":"2026-01-01T00:00:00Z","permissionMode":"default","message":{"role":"user","content":"hi"}}`)

		ans, err := request(t, n, "session.modes", map[string]any{
			"session_id":      sidA,
			"permission_mode": proto.ModeBypass,
			"effort":          "high",
		})
		if err != nil {
			t.Fatalf("external stopped transcript save failed: %v", err)
		}
		if str(ans["applied"]) != "resume" {
			t.Fatalf("applied = %q, want resume", str(ans["applied"]))
		}
		if n.state.OwnsLaunch(sidA) {
			t.Fatalf("external stopped transcript was marked as Persona-owned")
		}
		if _, isPersona := n.state.PersonaStart(sidA); isPersona {
			t.Fatalf("external stopped transcript appeared as personaStart")
		}
		r := n.fillResume(sidA, resumed{})
		if r.mode != proto.ModeBypass || r.effort != "high" {
			t.Fatalf("fillResume = mode:%q effort:%q, want bypassPermissions/high", r.mode, r.effort)
		}
	})

	t.Run("unknown session without transcript or state still returns 409 modes_not_running", func(t *testing.T) {
		n, _, _ := herdrNode(t)
		_, err := request(t, n, "session.modes", map[string]any{"session_id": sidB, "permission_mode": proto.ModeBypass})
		if err == nil {
			t.Fatal("expected error for unknown session")
		}
		status, code := httpStatusForRPC(err)
		if status != http.StatusConflict || code != proto.CodeModesNotRunning {
			t.Fatalf("status=%d code=%q err=%v, want 409 %s", status, code, err, proto.CodeModesNotRunning)
		}
	})
}
