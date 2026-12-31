//go:build linux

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

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
)

// Simulates the real cross-PID-namespace deployment where herdr runs inside a container PID namespace
// (e.g. pid:[4026532850]) while personad runs in the host PID namespace (pid:[4026531836]).
// Covers --session-id, --resume, direct bypass switch, queued restart, PID collision safety,
// unknown PID namespace (sibling container), PaneShellAtRest with untranslatable shell PIDs,
// container leftover host-PID session file isolation, and sessions/<container-pid>.json lookup via NSpid.
func TestBypassAcrossPIDNamespaces(t *testing.T) {
	const (
		hostNS      = "pid:[4026531836]"
		containerNS = "pid:[4026532850]"
	)

	withPIDNS := func(t *testing.T, pidNS map[int]string, nspids map[int][]int, running map[int]bool) {
		t.Helper()
		restorePIDNS := hostproc.SetPIDNSReadersForTest(
			func() string { return hostNS },
			func(pid int) string { return pidNS[pid] },
			func(pid int) []int { return nspids[pid] },
		)
		oldRunning := runningPIDs
		runningPIDs = func() map[int]bool { return running }
		t.Cleanup(func() {
			runningPIDs = oldRunning
			restorePIDNS()
		})
	}

	t.Run("session-id launch translates container PID via NSpid and restarts into bypass", func(t *testing.T) {
		useSignedInClaudeProbe(t)
		n, f, _, cwd, _ := switchNode(t, proto.StatusWorking, nil)
		n.hooks = newHookTurns()

		const (
			containerPID = 1802499
			hostPID      = 3981990
		)
		run := withProcesses(t)
		run(hostPID, true)
		// Host PID 1802499 does NOT exist in the host namespace (or is an unrelated host process).
		run(containerPID, false)

		peerPID := os.Getpid() // fakeHerdr runs in this test process, so SO_PEERCRED reports os.Getpid()
		withPIDNS(t,
			map[int]string{peerPID: containerNS, hostPID: containerNS},
			map[int][]int{hostPID: {hostPID, containerPID}},
			map[int]bool{hostPID: true},
		)

		claudeArgv := []string{"claude", "--session-id", sidA, "--permission-mode", "acceptEdits", "--model", "sonnet"}
		oldArgv := processArgv
		processArgv = func(pid int) ([]string, error) {
			if pid == hostPID {
				return claudeArgv, nil
			}
			return nil, errors.New("no such process")
		}
		t.Cleanup(func() { processArgv = oldArgv })
		stubUserProcessArgv(t, func(bool) (map[int][]string, bool, bool) { return nil, true, true })

		f.reply("pane.process_info", map[string]any{
			"process_info": map[string]any{
				"foreground_processes": []any{
					map[string]any{"pid": containerPID, "name": "2.1.312", "argv": claudeArgv},
				},
			},
		})

		// Picking bypass while the agent works queues the restart for the translated host PID.
		ans, err := request(t, n, "session.modes", map[string]any{"session_id": sidA, "permission_mode": proto.ModeBypass})
		if err != nil {
			t.Fatalf("session.modes bypass failed across PID namespaces: %v", err)
		}
		if str(ans["applied"]) != "restart" {
			t.Fatalf("applied = %q, want restart", str(ans["applied"]))
		}
		if gotPID := n.books().Switches().Restarts().Ticket(sidA).Proc().PID(); gotPID != hostPID {
			t.Fatalf("queued restart pid = %d, want host pid %d", gotPID, hostPID)
		}

		// While the agent is working, the first try puts itself off until the turn ends.
		sh := n.books().Switches().Restarts()
		putOff(t, n, "first try backed off while working")

		// Once the turn ends and the pane becomes idle, the node quits via herdr and resumes in bypassPermissions.
		quitsOn(f, "w1:p1", sidA, nil, shellPane("w1:p1", "w1:t1", "w1", cwd, sidA), func() {
			run(hostPID, false)
			f.reply("pane.process_info", map[string]any{
				"process_info": map[string]any{
					"foreground_processes": []any{map[string]any{"pid": 1, "name": "zsh", "argv0": "-zsh"}},
				},
			})
		})
		comesUpWhen(f, "w1:p1", func(typed string) bool {
			return strings.Contains(typed, "--resume "+sidA) && strings.Contains(typed, "--permission-mode "+proto.ModeBypass)
		})
		f.reply("session.snapshot", snapshot(nil, nil, []any{claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", cwd, "")}, nil))
		repick(sh, sidA, time.Now())
		n.switching().TryRestart(sidA)
		waitFor(t, "restarted in bypass", func() bool { return restartTyped(f) != "" && n.books().Switches().Restarts().Ticket(sidA).Mode() == "" })
		waitFor(t, "restart settled", func() bool { return !n.books().Switches().InFlight(sidA) })
	})

	t.Run("resume launch with colliding plain host claude translates via container namespace", func(t *testing.T) {
		useSignedInClaudeProbe(t)
		n, f, _, cwd, _ := switchNode(t, proto.StatusIdle, nil)
		n.hooks = newHookTurns()

		const (
			containerPID = 1802500
			hostPID      = 3982000
		)
		run := withProcesses(t)
		run(hostPID, true)
		// Colliding host PID is a plain `claude --dangerously-skip-permissions` with no session ID on argv:
		// without herdr namespace classification, the node would mistake this colliding host PID for our
		// pane's Claude and try shift+tab instead of translating to hostPID and restarting.
		run(containerPID, true)

		peerPID := os.Getpid()
		withPIDNS(t,
			map[int]string{peerPID: containerNS, hostPID: containerNS, containerPID: hostNS},
			map[int][]int{hostPID: {hostPID, containerPID}, containerPID: {containerPID}},
			map[int]bool{hostPID: true, containerPID: true},
		)

		resumeArgv := []string{"claude", "--resume", sidA, "--permission-mode", "acceptEdits"}
		collidingArgv := []string{"claude", "--dangerously-skip-permissions"}
		oldArgv := processArgv
		processArgv = func(pid int) ([]string, error) {
			switch pid {
			case hostPID:
				return resumeArgv, nil
			case containerPID:
				return collidingArgv, nil
			default:
				return nil, errors.New("no such process")
			}
		}
		t.Cleanup(func() { processArgv = oldArgv })
		stubUserProcessArgv(t, func(bool) (map[int][]string, bool, bool) { return nil, true, true })

		f.reply("pane.process_info", map[string]any{
			"process_info": map[string]any{
				"foreground_processes": []any{
					map[string]any{"pid": containerPID, "name": "2.1.312", "argv": resumeArgv},
				},
			},
		})
		quitsOn(f, "w1:p1", sidA, nil, shellPane("w1:p1", "w1:t1", "w1", cwd, sidA), func() {
			run(hostPID, false)
			f.reply("pane.process_info", map[string]any{
				"process_info": map[string]any{
					"foreground_processes": []any{map[string]any{"pid": 1, "name": "zsh", "argv0": "-zsh"}},
				},
			})
		})
		comesUpWhen(f, "w1:p1", func(typed string) bool {
			return strings.Contains(typed, "--permission-mode "+proto.ModeBypass)
		})

		gotProc := n.liveClaudeProcessInfo(context.Background(), sidA)
		if gotProc.PID() != hostPID {
			t.Fatalf("liveClaudeProcessInfo pid = %d, want translated host pid %d (colliding pid %d)", gotProc.PID(), hostPID, containerPID)
		}

		ans, err := request(t, n, "session.modes", map[string]any{"session_id": sidA, "permission_mode": proto.ModeBypass})
		if err != nil {
			t.Fatalf("session.modes bypass failed: %v", err)
		}
		if str(ans["applied"]) != "restart" {
			t.Fatalf("applied = %q, want restart (colliding host PID must not fool bypass detection)", str(ans["applied"]))
		}
		waitFor(t, "restarted", func() bool { return restartTyped(f) != "" && n.books().Switches().Restarts().Ticket(sidA).Mode() == "" })
		waitFor(t, "settled", func() bool { return !n.books().Switches().InFlight(sidA) })
	})

	t.Run("session-id launch already carrying bypass flag switches directly via shift+tab", func(t *testing.T) {
		n, f, _, _, _ := switchNode(t, proto.StatusIdle, nil)
		n.hooks = newHookTurns()

		const (
			containerPID = 1802510
			hostPID      = 3982010
		)
		run := withProcesses(t)
		run(hostPID, true)
		run(containerPID, false)

		peerPID := os.Getpid()
		withPIDNS(t,
			map[int]string{peerPID: containerNS, hostPID: containerNS},
			map[int][]int{hostPID: {hostPID, containerPID}},
			map[int]bool{hostPID: true},
		)

		bypassArgv := []string{"claude", "--session-id", sidA, "--allow-dangerously-skip-permissions"}
		oldArgv := processArgv
		processArgv = func(pid int) ([]string, error) {
			if pid == hostPID {
				return bypassArgv, nil
			}
			return nil, errors.New("no such process")
		}
		t.Cleanup(func() { processArgv = oldArgv })
		stubUserProcessArgv(t, func(bool) (map[int][]string, bool, bool) { return nil, true, true })

		f.reply("pane.process_info", map[string]any{
			"process_info": map[string]any{
				"foreground_processes": []any{
					map[string]any{"pid": containerPID, "name": "2.1.312", "argv": bypassArgv},
				},
			},
		})
		f.setScreen("w1:p1", "────────────\n❯ \n────────────\n? for shortcuts\n")
		f.after(func(c herdrCall) {
			if c.String() == shiftTab("w1:p1") {
				f.setScreen("w1:p1", "────────────\n❯ \n────────────\n⏵⏵ bypass permissions on (shift+tab to cycle)\n")
			}
		})

		ans, err := request(t, n, "session.modes", map[string]any{"session_id": sidA, "permission_mode": proto.ModeBypass})
		if err != nil {
			t.Fatalf("session.modes bypass direct switch failed: %v", err)
		}
		if str(ans["applied"]) != "now" {
			t.Fatalf("applied = %q, want now", str(ans["applied"]))
		}
		if restartTyped(f) != "" {
			t.Fatalf("unexpected restart when process already had bypass flag")
		}
	})

	t.Run("sibling PID namespace invisible to host /proc still restarts through herdr", func(t *testing.T) {
		useSignedInClaudeProbe(t)
		n, f, _, cwd, _ := switchNode(t, proto.StatusIdle, nil)
		n.hooks = newHookTurns()

		const containerPID = 1802599
		run := withProcesses(t)
		run(containerPID, false)

		peerPID := os.Getpid()
		withPIDNS(t,
			map[int]string{peerPID: containerNS},
			map[int][]int{},
			map[int]bool{},
		)
		oldArgv := processArgv
		processArgv = func(int) ([]string, error) { return nil, errors.New("no such process") }
		t.Cleanup(func() { processArgv = oldArgv })
		stubUserProcessArgv(t, func(bool) (map[int][]string, bool, bool) { return nil, true, true })

		claudeArgv := []string{"claude", "--session-id", sidA, "--permission-mode", "acceptEdits"}
		f.reply("pane.process_info", map[string]any{
			"process_info": map[string]any{
				"foreground_processes": []any{
					map[string]any{"pid": containerPID, "name": "2.1.312", "argv": claudeArgv},
				},
			},
		})
		quitsOn(f, "w1:p1", sidA, nil, shellPane("w1:p1", "w1:t1", "w1", cwd, sidA), func() {
			f.reply("pane.process_info", map[string]any{
				"process_info": map[string]any{
					"foreground_processes": []any{map[string]any{"pid": 1, "name": "zsh", "argv0": "-zsh"}},
				},
			})
		})
		comesUpWhen(f, "w1:p1", func(typed string) bool {
			return strings.Contains(typed, "--permission-mode "+proto.ModeBypass)
		})

		ans, err := request(t, n, "session.modes", map[string]any{"session_id": sidA, "permission_mode": proto.ModeBypass})
		if err != nil {
			t.Fatalf("sibling namespace bypass failed: %v", err)
		}
		if str(ans["applied"]) != "restart" {
			t.Fatalf("applied = %q, want restart", str(ans["applied"]))
		}
		waitFor(t, "restarted via herdr pane identity", func() bool { return restartTyped(f) != "" && n.books().Switches().Restarts().Ticket(sidA).Mode() == "" })
		waitFor(t, "settled", func() bool { return !n.books().Switches().InFlight(sidA) })
	})

	t.Run("unknown herdr PID namespace never looks up herdr PIDs as host PIDs", func(t *testing.T) {
		useSignedInClaudeProbe(t)
		n, f, _, cwd, _ := switchNode(t, proto.StatusIdle, nil)
		n.hooks = newHookTurns()

		const collidingPID = 1802700
		run := withProcesses(t)
		// An unrelated host process happens to have the exact same numeric PID as herdr's container process.
		run(collidingPID, true)

		// peerPID has no readable PID namespace (simulating SO_PEERCRED pid=0 across sibling containers).
		withPIDNS(t,
			map[int]string{collidingPID: hostNS},
			map[int][]int{collidingPID: {collidingPID}},
			map[int]bool{collidingPID: true},
		)
		oldArgv := processArgv
		processArgv = func(pid int) ([]string, error) {
			if pid == collidingPID {
				return []string{"claude", "--dangerously-skip-permissions"}, nil
			}
			return nil, errors.New("no such process")
		}
		t.Cleanup(func() { processArgv = oldArgv })
		stubUserProcessArgv(t, func(bool) (map[int][]string, bool, bool) { return nil, true, true })

		// 1. Without argv naming sidA, PaneProcesses returns empty and liveClaudeProcessInfo treats it as unverified.
		f.reply("pane.process_info", map[string]any{
			"process_info": map[string]any{
				"foreground_processes": []any{
					map[string]any{"pid": collidingPID, "name": "2.1.312"},
				},
			},
		})
		if pids, err := n.paneProcesses(context.Background(), "w1:p1"); err != nil || len(pids) != 0 {
			t.Fatalf("paneProcesses in unknown NS = %v, %v; want empty (never colliding host PID)", pids, err)
		}
		if proc := n.liveClaudeProcessInfo(context.Background(), sidA); proc.Known() {
			t.Fatalf("liveClaudeProcessInfo in unknown NS without argv = %+v, want unverified", proc)
		}
		if p, s := translatePeerPID(0, collidingPID, "linux:1"); p != 0 || s != "" {
			t.Fatalf("translatePeerPID(0, ...) = (%d, %q), want (0, \"\")", p, s)
		}
		_, err := request(t, n, "session.modes", map[string]any{"session_id": sidA, "permission_mode": proto.ModeBypass})
		if status, code := httpStatusForRPC(err); status != http.StatusConflict || code != proto.CodeModesProcessUnknown {
			t.Fatalf("unknown NS unverified bypass = status %d code %q err %v, want 409 %s", status, code, err, proto.CodeModesProcessUnknown)
		}

		// 2. When herdr's own argv names sidA, restart proceeds via herdr (pid==0) without touching colliding host PID.
		claudeArgv := []string{"claude", "--session-id", sidA, "--permission-mode", "acceptEdits"}
		f.reply("pane.process_info", map[string]any{
			"process_info": map[string]any{
				"foreground_processes": []any{
					map[string]any{"pid": collidingPID, "name": "2.1.312", "argv": claudeArgv},
				},
			},
		})
		quitsOn(f, "w1:p1", sidA, nil, shellPane("w1:p1", "w1:t1", "w1", cwd, sidA), func() {
			f.reply("pane.process_info", map[string]any{
				"process_info": map[string]any{
					"foreground_processes": []any{map[string]any{"pid": 1, "name": "zsh", "argv0": "-zsh"}},
				},
			})
		})
		comesUpWhen(f, "w1:p1", func(typed string) bool {
			return strings.Contains(typed, "--permission-mode "+proto.ModeBypass)
		})
		proc := n.liveClaudeProcessInfo(context.Background(), sidA)
		if proc.PID() != 0 || proc.Pane() != "w1:p1" || proc.PanePID() != collidingPID {
			t.Fatalf("unknown NS with matching argv = %+v, want pid=0 pane=w1:p1 panePID=%d", proc, collidingPID)
		}
		ans, err := request(t, n, "session.modes", map[string]any{"session_id": sidA, "permission_mode": proto.ModeBypass})
		if err != nil || str(ans["applied"]) != "restart" {
			t.Fatalf("unknown NS argv-verified bypass = %+v, %v; want applied=restart", ans, err)
		}
		waitFor(t, "restarted via herdr", func() bool { return restartTyped(f) != "" && n.books().Switches().Restarts().Ticket(sidA).Mode() == "" })
		waitFor(t, "settled", func() bool { return !n.books().Switches().InFlight(sidA) })
	})

	t.Run("PaneShellAtRest treats untranslatable or unknown-namespace shell PID as unknown, not at rest", func(t *testing.T) {
		const (
			containerShell = 4100
			hostShell      = 9100
		)
		peerPID := os.Getpid()
		f := newFakeHerdr(t)
		zshWithShellPID(f, containerShell)

		// Foreign namespace, shell PID cannot be translated -> false, nil (unknown, not at rest).
		withPIDNS(t,
			map[int]string{peerPID: containerNS},
			map[int][]int{},
			map[int]bool{},
		)
		h := newTestHerdrHost(&herdr.Client{Socket: f.sock}, func(context.Context) (map[int]hostproc.Proc, error) {
			t.Error("read host process table when container shell PID could not be translated")
			return map[int]hostproc.Proc{1: hostproc.NewProc(0, "", "init")}, nil
		})
		if got, err := h.PaneShellAtRest(context.Background(), host.ParsePane("w1:p1")); err != nil || got {
			t.Fatalf("foreign untranslatable shell PID: PaneShellAtRest = %v, %v; want false, nil", got, err)
		}

		// Unknown namespace -> false, nil (never looks up containerShell as a host PID).
		withPIDNS(t,
			map[int]string{},
			map[int][]int{},
			map[int]bool{},
		)
		if got, err := h.PaneShellAtRest(context.Background(), host.ParsePane("w1:p1")); err != nil || got {
			t.Fatalf("unknown NS shell PID: PaneShellAtRest = %v, %v; want false, nil", got, err)
		}

		// Foreign namespace, shell PID translates to hostShell with a background child -> false, nil;
		// without background children -> true, nil.
		withPIDNS(t,
			map[int]string{peerPID: containerNS, hostShell: containerNS},
			map[int][]int{hostShell: {hostShell, containerShell}},
			map[int]bool{hostShell: true},
		)
		h.SetProcLister(func(context.Context) (map[int]hostproc.Proc, error) {
			return map[int]hostproc.Proc{hostShell: hostproc.NewProc(1, "", "zsh"), hostShell + 1: hostproc.NewProc(hostShell, "", "sleep")}, nil
		})
		if got, err := h.PaneShellAtRest(context.Background(), host.ParsePane("w1:p1")); err != nil || got {
			t.Fatalf("translated shell with bg child: PaneShellAtRest = %v, %v; want false, nil", got, err)
		}
		h.SetProcLister(func(context.Context) (map[int]hostproc.Proc, error) {
			return map[int]hostproc.Proc{hostShell: hostproc.NewProc(1, "", "zsh")}, nil
		})
		if got, err := h.PaneShellAtRest(context.Background(), host.ParsePane("w1:p1")); err != nil || !got {
			t.Fatalf("translated idle shell: PaneShellAtRest = %v, %v; want true, nil", got, err)
		}
	})

	t.Run("container Claude ignores leftover host-PID session file and never hijacks another session pane", func(t *testing.T) {
		n, f, home := herdrNode(t)
		cwd := filepath.Join(home, "proj")
		if err := os.MkdirAll(cwd, 0o755); err != nil {
			t.Fatal(err)
		}
		writeTranscript(t, home, cwd, sidA, time.Now().Add(-time.Hour),
			`{"type":"user","timestamp":"2026-01-01T00:00:00Z","permissionMode":"default","message":{"role":"user","content":"hi"}}`)
		recordtest.Put(n.state, sidA, recordtest.Row{Launcher: "claude", Cwd: cwd, StartedAt: time.Now().Add(-time.Hour)})

		hostPID := os.Getpid()
		const innerPID = 1802888
		// Session B runs in pane w1:p1 inside a container (hostPID, innerPID).
		// Leftover sessions/<hostPID>.json from crashed session A sits on disk without procStart.
		writeClaudeSession(t, home, hostPID, sidA, "cli")
		startMark, _ := strings.CutPrefix(procStartMark(hostPID), "linux:")
		dir := filepath.Join(home, ".claude", "sessions")
		body := fmt.Sprintf(`{"pid":%d,"sessionId":%q,"cwd":%q,"entrypoint":"cli","kind":"interactive","procStart":%q}`, innerPID, sidB, cwd, startMark)
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%d.json", innerPID)), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}

		withPIDNS(t,
			map[int]string{hostPID: containerNS},
			map[int][]int{hostPID: {hostPID, innerPID}},
			map[int]bool{hostPID: true},
		)
		seedAgents(t, n, f, claudeAgent(sidB, proto.StatusIdle, "w1:p1", "w1:t1", "w1", cwd, ""))
		stubUserProcessArgv(t, func(bool) (map[int][]string, bool, bool) {
			return map[int][]string{hostPID: {"claude", "--resume", sidB}}, true, true
		})
		oldEnv := paneEnvOfPID
		paneEnvOfPID = func(pid int) map[string]string {
			if pid == hostPID {
				return map[string]string{"HERDR_PANE_ID": "w1:p1"}
			}
			return nil
		}
		t.Cleanup(func() { paneEnvOfPID = oldEnv })

		if c, ok := n.liveClaudeForPID(hostPID); !ok || c.SessionID != sidB {
			t.Fatalf("liveClaudeForPID(%d) = %+v, %v; want verified container session %s", hostPID, c, ok, sidB)
		}
		if gotPane, err := n.paneFor(context.Background(), sidA); err == nil {
			t.Fatalf("paneFor(stopped sidA) = %q, want error (must not hijack B's pane w1:p1)", gotPane)
		}
		f.reset()
		ans, err := request(t, n, "session.modes", map[string]any{"session_id": sidA, "permission_mode": proto.ModeBypass})
		if err != nil || str(ans["applied"]) != "resume" {
			t.Fatalf("stopped sidA bypass = %+v, %v; want applied=resume", ans, err)
		}
		for _, c := range f.calls() {
			if c.Method == "pane.send_keys" || c.Method == "pane.send_text" || c.Method == "agent.prompt" {
				t.Fatalf("unexpected input sent to B's pane %s: %+v", str(c.Params["pane_id"]), c)
			}
		}
	})

	t.Run("claudeSessionFile resolves container sessions/<inner-pid>.json via NSpid and ParseStatusNSpid parses /proc/status", func(t *testing.T) {
		got := hostproc.ParseStatusNSpid([]byte("Name:\tclaude\nPid:\t3981990\nNSpid:\t3981990\t1802499\nUid:\t1000\n"))
		if len(got) != 2 || got[0] != 3981990 || got[1] != 1802499 {
			t.Fatalf("ParseStatusNSpid = %v, want [3981990 1802499]", got)
		}

		n, _, home := herdrNode(t)
		const (
			containerPID = 1802611
			hostPID      = 3982111
		)
		writeClaudeSession(t, home, containerPID, sidA, "cli")
		withPIDNS(t,
			map[int]string{hostPID: containerNS},
			map[int][]int{hostPID: {hostPID, containerPID}},
			map[int]bool{hostPID: true},
		)
		sf := n.claudeDirsOwner().SessionFile(hostPID)
		if readClaudeSessionID(sf) != sidA {
			t.Fatalf("claudeSessionFile(%d) = %q (sid=%q), want session %s from container pid file", hostPID, sf, readClaudeSessionID(sf), sidA)
		}
		// Hook peer PID translation maps container AgentPID to host PID.
		translated, _ := translatePeerPID(hostPID, containerPID, "linux:123")
		if translated != hostPID {
			t.Fatalf("translatePeerPID = %d, want %d", translated, hostPID)
		}
	})
}
