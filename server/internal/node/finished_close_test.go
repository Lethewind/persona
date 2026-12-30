package node

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const testGrace = 10 * time.Minute

func TestFinishedHerdrTerminalHonorsManagerDecision(t *testing.T) {
	n, f, _ := keptAgent(t)
	reclaimManagerReplies(t, n, testGrace, true)
	t0 := time.Now()
	staysOpen(t, n, f, t0, 0, testGrace)          // the manager says no
	staysOpen(t, n, f, t0, testGrace+time.Minute) // it cannot be asked
	got := rounds(t, n, t0, testGrace+2*time.Minute)
	if !slices.Equal(got[0], []string{"w1:p1"}) {
		t.Fatalf("manager allowed reclaim but node closed %v", got[0])
	}
}

func reclaimManagerReplies(t *testing.T, n *Node, grace time.Duration, includeError bool) {
	t.Helper()
	a, b := net.Pipe()
	t.Cleanup(func() { a.Close(); b.Close() })
	n.peer = rpc.New("node", a)
	manager := rpc.New("manager", b)
	decisions := make(chan *bool, 3)
	allowed, denied := true, false
	decisions <- &denied
	if includeError {
		decisions <- nil
	}
	decisions <- &allowed
	manager.OnRequest = func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
		var q assistantwire.TerminalReclaimQuery
		if method != assistantwire.NodeTerminalReclaim || json.Unmarshal(raw, &q) != nil ||
			string(q.SessionID) != sidA || q.GraceSeconds != int64(grace/time.Second) {
			return nil, errors.New("unexpected reclaim request")
		}
		select {
		case allowed := <-decisions:
			if allowed == nil {
				return nil, errors.New("manager could not check retention")
			}
			return assistantwire.TerminalReclaimReply{Allowed: *allowed}, nil
		default:
			return nil, errors.New("unexpected extra reclaim request")
		}
	}
	go n.peer.Serve(t.Context(), a)
	go manager.Serve(t.Context(), b)
}

// What comes to the terminal while its output is saved is seen by the last look before the close.
func TestFinishedHerdrTerminalLooksAgainAfterCapture(t *testing.T) {
	for name, comes := range map[string]func(n *Node, f *fakeHerdr){
		"program in front": func(_ *Node, f *fakeHerdr) {
			f.reply("pane.process_info", map[string]any{"process_info": map[string]any{
				"foreground_processes": []any{map[string]any{"pid": 1234, "name": "vim", "argv0": "vim"}},
			}})
		},
		"viewer of the pane":    func(n *Node, _ *fakeHerdr) { n.terms.Set(panePrefix+"w1:p1", newTestStream(func() {}, nil)) },
		"viewer of the session": func(n *Node, _ *fakeHerdr) { n.terms.Set(sidA, newTestStream(func() {}, nil)) },
		"Codex start":           func(n *Node, _ *fakeHerdr) { markStarting(n, "w1:p1") },
	} {
		t.Run(name, func(t *testing.T) {
			n, f, _ := keptAgent(t)
			f.after(func(call herdrCall) {
				if call.Method == "pane.read" && call.Params["source"] == "recent" {
					comes(n, f)
				}
			})
			staysOpen(t, n, f, time.Now(), 0, testGrace)
			if !strings.Contains(strings.Join(f.trace("pane.read"), "\n"), `"source":"recent"`) {
				t.Fatal("the round ended before it saved the output")
			}
		})
	}
}

// markStarting is what a Codex start does to its pane until Codex shows there.
func markStarting(n *Node, pane string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.panes.MarkStarting(pane)
}

// After the close the pane can go to another session, or the session can start in another pane. The finishing step then
// leaves the binding, the grant and the record alone. Each case comes at the last lookup before that step.
func TestFinishedHerdrTerminalKeepsWhatCameAfterClose(t *testing.T) {
	for _, tc := range []struct {
		name                string
		came                func(t *testing.T, n *Node, grant string) string // returns the grant to look at
		pane, owner, record string
	}{
		{"nothing", func(_ *testing.T, _ *Node, grant string) string { return grant }, "w1:p1", "", ""},
		{"another session in the pane", func(t *testing.T, n *Node, _ string) string {
			return bindReadonlyReport(t, n, "w1:p1", sidB)
		}, "w1:p1", sidB, "w1:p1"},
		{"the session bound to another pane", func(t *testing.T, n *Node, _ string) string {
			n.bindPaneSeen("w1:p2", sidA, time.Now)
			return bindReadonlyReport(t, n, "w1:p2", sidA)
		}, "w1:p2", sidA, "w1:p2"},
		{"the session listed in another pane, not bound yet", func(t *testing.T, n *Node, _ string) string {
			seedLiveAgent(n, sidA, host.Agent{PaneID: "w1:p2", Agent: "claude"})
			return bindReadonlyReport(t, n, "w1:p1", sidA)
		}, "w1:p1", sidA, "w1:p1"},
		{"the same run confirmed again during the close", func(t *testing.T, n *Node, _ string) string {
			n.state.confirmPaneRun(sidA, "w1:p1", n.boot.node)
			return bindReadonlyReport(t, n, "w1:p1", sidA)
		}, "w1:p1", sidA, "w1:p1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, f, cwd := keptAgent(t)
			n.boot.node = time.Now().Add(-time.Hour)
			n.state.put(sidA, sessionState{Pane: "w1:p1", Launcher: "claude", Cwd: cwd, StartedAt: n.boot.node.Add(-time.Hour)})
			n.state.confirmPaneRun(sidA, "w1:p1", n.boot.node)
			grant := bindReadonlyReport(t, n, "w1:p1", sidA)
			var looks atomic.Int32 // at the closed pane: that it is gone, then the host's whole layout
			f.after(func(c herdrCall) {
				if strings.HasSuffix(c.Method, ".close") {
					f.handle("session.snapshot", func(map[string]any) any { looks.Add(1); return snapshot(nil, nil, nil, nil) })
				}
			})
			// The last lookup is for a Claude of the session: this one is in an engine's pane.
			writeClaudeProc(t, n.home, os.Getpid(), map[string]any{"sessionId": sidA, "kind": "interactive", "entrypoint": "cli"})
			var once sync.Once
			paneEnvOfPID = func(int) map[string]string { // herdrNode puts it back
				if looks.Load() == 2 {
					once.Do(func() { grant = tc.came(t, n, grant) })
				}
				return map[string]string{herdrPaneEnv: "w1:p2"}
			}
			mustNoErr(t, n.refreshHosts(t.Context()))
			c := n.finishedPanes(time.Time{}, "w1:p1", nil)[0]
			screen, _ := n.finishedAtRest(t.Context(), c)
			if !n.closeFinishedPane(t.Context(), c, screen, nil, testGrace, testGrace) {
				t.Fatal("the terminal was not closed")
			}
			once.Do(func() { t.Fatal("nothing looked for the session after the close") })
			st, _ := n.state.get(sidA)
			if boundTo(n, tc.pane) != tc.owner || n.readonlyReports.Make().Has(grant) != (tc.owner != "") ||
				st.Pane != tc.record || st.ReclaimedHerdr != (tc.record == "") {
				t.Fatalf("%s is bound to %q, grant kept: %v, record in %q, reclaimed: %v", tc.pane, boundTo(n, tc.pane),
					n.readonlyReports.Make().Has(grant), st.Pane, st.ReclaimedHerdr)
			}
		})
	}
}

func TestFinishedHerdrTerminalRunningDuringReclaimQueryKeepsPane(t *testing.T) {
	n, f, cwd := keptAgent(t)
	n.boot.node = time.Now().Add(-time.Hour)
	n.state.put(sidA, sessionState{
		Pane: "w1:p1", Launcher: "claude", Cwd: cwd,
		StartedAt: n.boot.node.Add(-time.Hour), RanAt: n.boot.node.Add(-2 * time.Hour).Unix(),
	})
	n.state.confirmPaneRun(sidA, "w1:p1", n.boot.node)
	var writes []sessionState
	n.state.persist = func(id string, v sessionState) {
		if id == sidA {
			writes = append(writes, v)
		}
	}

	a, b := net.Pipe()
	t.Cleanup(func() { a.Close(); b.Close() })
	n.peer = rpc.New("node", a)
	manager := rpc.New("manager", b)
	manager.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method != assistantwire.NodeTerminalReclaim {
			return nil, errors.New("unexpected request")
		}
		// A retried start cache observes the run while the manager query is in flight.
		n.recordRunning(sidA)
		return assistantwire.TerminalReclaimReply{Allowed: true}, nil
	}
	go n.peer.Serve(t.Context(), a)
	go manager.Serve(t.Context(), b)

	var looks atomic.Int32
	var grant string
	var once sync.Once
	f.after(func(call herdrCall) {
		if strings.HasSuffix(call.Method, ".close") {
			f.handle("session.snapshot", func(map[string]any) any { looks.Add(1); return snapshot(nil, nil, nil, nil) })
		}
	})
	writeClaudeProc(t, n.home, os.Getpid(), map[string]any{"sessionId": sidA, "kind": "interactive", "entrypoint": "cli"})
	paneEnvOfPID = func(int) map[string]string {
		if looks.Load() == 2 {
			once.Do(func() { grant = bindReadonlyReport(t, n, "w1:p1", sidA) })
		}
		return map[string]string{herdrPaneEnv: "w1:p2"}
	}
	mustNoErr(t, n.refreshHosts(t.Context()))
	c := n.finishedPanes(time.Time{}, "w1:p1", nil)[0]
	screen, _ := n.finishedAtRest(t.Context(), c)
	if !n.closeFinishedPane(t.Context(), c, screen, nil, testGrace, testGrace) {
		t.Fatal("the terminal was not closed")
	}

	st, _ := n.state.get(sidA)
	if st.Pane != "w1:p1" || st.ReclaimedHerdr {
		t.Fatalf("a run observed during the query was reclaimed: %+v", st)
	}
	if boundTo(n, "w1:p1") != sidA || !n.readonlyReports.Make().Has(grant) {
		t.Fatalf("binding or grant lost: bound %q, grant kept %v", boundTo(n, "w1:p1"), n.readonlyReports.Make().Has(grant))
	}
	for _, v := range writes {
		if v.Pane == "" {
			t.Fatalf("a detach write was persisted after the run changed: %+v", v)
		}
	}
}

func TestFinishedHerdrTerminalSavesTailBeforeClose(t *testing.T) {
	n, f, _ := keptAgent(t)
	n.dir = t.TempDir()
	f.setScreen("w1:p1", "terminal tail")
	t0 := time.Now()
	rounds(t, n, t0, 0, testGrace)
	calls := f.trace("pane.read", "tab.close", "pane.close")
	if len(calls) < 2 || !strings.Contains(calls[len(calls)-1], ".close") ||
		!slices.ContainsFunc(calls[:len(calls)-1], func(call string) bool {
			return strings.Contains(call, `"source":"recent"`)
		}) {
		t.Fatalf("expected recent tail read before close: %v", calls)
	}
	files, err := filepath.Glob(filepath.Join(n.dir, "finished-terminal-tails", "*.txt"))
	if err != nil || len(files) != 1 {
		t.Fatalf("expected one tail file: %v, %v", files, err)
	}
	got, err := os.ReadFile(files[0])
	if err != nil || !strings.Contains(string(got), "terminal tail") {
		t.Fatalf("unexpected tail %q: %v", got, err)
	}
}

// What a finished terminal still shows is lost with its pane: while the tail cannot be saved, the pane stays.
func TestFinishedHerdrTerminalKeepsPaneWhenTailSaveFails(t *testing.T) {
	n, f, _ := keptAgent(t)
	n.dir = t.TempDir()
	f.setScreen("w1:p1", "terminal tail")
	inTheWay := filepath.Join(n.dir, "finished-terminal-tails")
	writeFile(t, inTheWay, "")
	t0 := time.Now()
	staysOpen(t, n, f, t0, 0, testGrace)
	if !slices.ContainsFunc(f.trace("pane.read"), func(call string) bool { return strings.Contains(call, `"source":"recent"`) }) {
		t.Fatal("the round never came to saving the tail")
	}
	if err := os.Remove(inTheWay); err != nil {
		t.Fatal(err)
	}
	if got := rounds(t, n, t0, 2*testGrace); len(got[0]) != 1 {
		t.Fatalf("with the tail saved the round closed %q", got)
	}
}

// zshInFront answers pane.process_info with a login zsh alone in front.
func zshInFront(f *fakeHerdr) {
	f.reply("pane.process_info", map[string]any{"process_info": map[string]any{"foreground_processes": []any{
		map[string]any{"pid": 1, "name": "zsh", "argv0": "-zsh"}}}})
}

// rounds runs closeFinishedRound at t0 + each offset and returns what each closed.
func rounds(t *testing.T, n *Node, t0 time.Time, offsets ...time.Duration) [][]string {
	t.Helper()
	var out [][]string
	for _, d := range offsets {
		out = append(out, n.closeFinishedRound(t.Context(), testGrace, t0.Add(d)))
	}
	return out
}

// staysOpen fails when a round at t0 + one of offsets closes a terminal.
func staysOpen(t *testing.T, n *Node, f *fakeHerdr, t0 time.Time, offsets ...time.Duration) {
	t.Helper()
	for i, got := range rounds(t, n, t0, offsets...) {
		if len(got) != 0 {
			t.Fatalf("the round at %s closed %q", offsets[i], got)
		}
	}
	closesNothing(t, f)
}

// A finished Agent's terminal (marked for its session, only a shell in front, nobody watching) is closed once it has
// sat unchanged for the grace period, not before; a shell the user opened beside it is never closed (#10111).
func TestFinishedTerminalClosesAfterGrace(t *testing.T) {
	n, f, cwd := keptAgent(t)
	f.reply("session.snapshot", snapshot(nil, nil, nil, []any{
		shellPane("w1:p1", "w1:t1", "w1", cwd, sidA), shellPane("w1:p2", "w1:t2", "w1", cwd, "")}))
	f.setScreen("w1:p1", "done.\n% ")
	f.setScreen("w1:p2", "% ")
	t0 := time.Now()
	staysOpen(t, n, f, t0, 0, testGrace-time.Second)
	got := rounds(t, n, t0, testGrace)
	if !slices.Equal(got[0], []string{"w1:p1"}) {
		t.Fatalf("after the grace period closed %q", got[0])
	}
	if tr := f.trace("tab.close", "pane.close"); len(tr) != 1 || !strings.Contains(tr[0], "w1:t1") && !strings.Contains(tr[0], "w1:p1") {
		t.Fatalf("closed %q", tr)
	}
	// Later rounds never close the user's shell.
	f.reset()
	f.reply("session.snapshot", snapshot(nil, nil, nil, []any{shellPane("w1:p2", "w1:t2", "w1", cwd, "")}))
	zshInFront(f)
	staysOpen(t, n, f, t0, 2*testGrace, 5*testGrace)
}

// Codex starts mark their tab before the thread is known ("agent"): those are Persona's too.
func TestFinishedTerminalWithoutSessionIDCloses(t *testing.T) {
	n, f, cwd := keptAgent(t)
	f.reply("session.snapshot", snapshot(nil, nil, nil, []any{shellPane("w2:p1", "w2:t1", "w2", cwd, "agent")}))
	t0 := time.Now()
	if got := rounds(t, n, t0, 0, testGrace); !slices.Equal(got[1], []string{"w2:p1"}) {
		t.Fatalf("closed %q", got)
	}
}

// Panes that are not a finished Agent's at rest are never closed, however long they stay: one with an Agent in it
// (working, idle or waiting for an answer), a marked one with another program in front, and one a client is watching.
func TestFinishedTerminalLeavesBusyPanes(t *testing.T) {
	agentThere := func(status string) func(*Node, *fakeHerdr, string) {
		return func(_ *Node, f *fakeHerdr, cwd string) {
			f.reply("session.snapshot", snapshot(nil, nil, []any{claudeAgent(sidA, status, "w1:p1", "w1:t1", "w1", cwd, "")},
				[]any{claudePane(sidA, "w1:p1", "w1:t1", "w1", cwd)}))
		}
	}
	for _, tc := range []struct {
		name  string
		setup func(n *Node, f *fakeHerdr, cwd string)
	}{
		{"working agent", agentThere(proto.StatusWorking)},
		{"waiting for an answer", agentThere(proto.StatusBlocked)},
		{"idle agent", agentThere(proto.StatusIdle)},
		{"program in front", func(n *Node, f *fakeHerdr, cwd string) {
			f.reply("pane.process_info", map[string]any{"process_info": map[string]any{"foreground_processes": []any{
				map[string]any{"pid": 1, "name": "zsh", "argv0": "-zsh"}, map[string]any{"pid": 2, "name": "vim", "argv0": "vim"}}}})
		}},
		{"watched", func(n *Node, f *fakeHerdr, cwd string) {
			n.terms.Set(panePrefix+"w1:p1", newTestStream(func() {}, nil))
		}},
		{"watched by session", func(n *Node, f *fakeHerdr, cwd string) {
			n.terms.Set(sidA, newTestStream(func() {}, nil))
		}},
		{"kept for a retry", func(n *Node, f *fakeHerdr, cwd string) {
			n.mu.Lock()
			n.keptStarts = map[string]keptStart{"w1:p1": {id: sidA}}
			n.mu.Unlock()
		}},
		{"bound to another session", func(n *Node, f *fakeHerdr, cwd string) { n.bindPaneSeen("w1:p1", sidB, time.Now) }},
		{"a Codex starting in it", func(n *Node, f *fakeHerdr, cwd string) { markStarting(n, "w1:p1") }},
		{"a Codex starting in a worktree's first shell", func(n *Node, f *fakeHerdr, cwd string) {
			f.reply("session.snapshot", snapshot(nil, nil, nil, []any{worktreeShell("w5:p1", "w5:t1", "w5", cwd)}))
			markStarting(n, "w5:p1")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, f, cwd := keptAgent(t)
			tc.setup(n, f, cwd)
			staysOpen(t, n, f, time.Now(), 0, testGrace, 3*testGrace)
		})
	}
}

// New output on the screen starts the grace period again.
func TestFinishedTerminalScreenChangeRestartsClock(t *testing.T) {
	n, f, _ := keptAgent(t)
	f.setScreen("w1:p1", "% ")
	t0 := time.Now()
	staysOpen(t, n, f, t0, 0)
	f.setScreen("w1:p1", "% ls\nREADME.md\n% ")
	staysOpen(t, n, f, t0, testGrace, 2*testGrace-time.Second)
	if got := rounds(t, n, t0, 2*testGrace); !slices.Equal(got[0], []string{"w1:p1"}) {
		t.Fatalf("closed %q", got)
	}
}

// A close that fails is tried again on a later round; nothing is lost meanwhile.
func TestFinishedTerminalCloseFailureRetries(t *testing.T) {
	n, f, _ := keptAgent(t)
	fail := herdrFail{Code: "internal_error", Message: "busy"}
	f.reply("tab.close", fail)
	f.reply("pane.close", fail)
	t0 := time.Now()
	if got := rounds(t, n, t0, 0, testGrace); len(got[1]) != 0 {
		t.Fatalf("reported a failed close as closed: %q", got)
	}
	f.handle("tab.close", func(map[string]any) any { return map[string]any{"type": "ok"} })
	f.handle("pane.close", func(map[string]any) any { return map[string]any{"type": "ok"} })
	if got := rounds(t, n, t0, testGrace+time.Minute); !slices.Equal(got[0], []string{"w1:p1"}) {
		t.Fatalf("retry closed %q", got)
	}
}

// An engine that does not answer gets nothing closed, and its clocks are not advanced past what was seen.
func TestFinishedTerminalEngineDownClosesNothing(t *testing.T) {
	n, f, _ := keptAgent(t)
	t0 := time.Now()
	rounds(t, n, t0, 0)
	f.reply("session.snapshot", herdrFail{Code: "internal_error", Message: "down"})
	f.reply("session.list", herdrFail{Code: "internal_error", Message: "down"})
	f.reply("agent.list", herdrFail{Code: "internal_error", Message: "down"})
	staysOpen(t, n, f, t0, testGrace, 2*testGrace)
}

// With the grace period off the terminals stay, as before #10111.
func TestFinishedTerminalGraceOff(t *testing.T) {
	t.Setenv(agentTerminalGraceEnv, "off")
	if g := agentTerminalGrace(); g != 0 {
		t.Fatalf("grace = %s", g)
	}
	n, f, _ := keptAgent(t)
	if got := n.closeFinishedRound(t.Context(), 0, time.Now().Add(time.Hour)); len(got) != 0 {
		t.Fatal(got)
	}
	closesNothing(t, f)
}

// After its terminal is closed, the user's Resume brings the Agent back with its conversation in a new tab, which
// starts marked as an Agent's terminal.
func TestResumeAfterFinishedTerminalClosedOpensNewTab(t *testing.T) {
	for _, tc := range []struct {
		name      string
		cause     proto.StopCause
		hotReload bool
	}{
		{"finished", proto.StopUnknown, false},
		{"idle", proto.StopIdle, false},
		{"finished-after-hot-restart", proto.StopUnknown, true},
		{"idle-after-hot-restart", proto.StopIdle, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, f, cwd := keptAgent(t)
			now := time.Now().UTC()
			if tc.hotReload {
				hostBoot := now.Add(-6 * time.Hour)
				n.boot.host = hostBoot
				n.boot.node = now.Add(-5 * time.Minute)
				if err := os.Chtimes(f.sock, hostBoot, hostBoot); err != nil {
					t.Fatal(err)
				}
				st := sessionState{Pane: "w1:p1", Launcher: "claude", Cwd: cwd, StartedAt: hostBoot.Add(time.Hour)}
				if tc.cause != proto.StopUnknown {
					st.StopCause = tc.cause
					st.StopCauseAt = n.boot.node.Add(-time.Minute).UnixNano()
				}
				n.state.put(sidA, st)
			} else {
				n.boot.node = now.Add(-time.Hour)
				n.state.put(sidA, sessionState{Pane: "w1:p1", Launcher: "claude", Cwd: cwd, StartedAt: n.boot.node.Add(-time.Hour)})
				n.state.confirmPaneRun(sidA, "w1:p1", n.boot.node)
				n.state.stopped(sidA, tc.cause)
			}
			before, _ := n.state.get(sidA)
			token := bindReadonlyReport(t, n, "w1:p1", sidA)
			f.after(func(c herdrCall) { // herdr lists the pane no more once it is closed
				if c.Method == "tab.close" || c.Method == "pane.close" {
					f.reply("session.snapshot", snapshot([]any{map[string]any{"workspace_id": "w1", "label": "proj", "cwd": cwd}}, nil, []any{}, []any{}))
				}
			})
			if got := rounds(t, n, now, 0, testGrace); !slices.Equal(got[1], []string{"w1:p1"}) {
				t.Fatalf("closed %q", got)
			}
			if st, _ := n.state.get(sidA); boundTo(n, "w1:p1") != "" || n.readonlyReports.Make().Has(token) || st.Pane != "" || !st.ReclaimedHerdr || st.StopCause != tc.cause || st.StopCauseAt != before.StopCauseAt {
				t.Fatalf("lost stop revision or retained a reclaimed pane: %+v", st)
			}
			n.claudeStart, n.claudeReady = 200*time.Millisecond, 200*time.Millisecond // the fake shell never runs claude
			_, _ = request(t, n, "session.start", map[string]any{"resume_session_id": sidA})
			calls := f.calls()
			created := slices.IndexFunc(calls, func(c herdrCall) bool { return c.Method == "tab.create" || c.Method == "workspace.create" })
			if created < 0 {
				t.Fatalf("no new tab: %q", f.trace())
			}
			env, _ := calls[created].Params["env"].(map[string]any)
			if env["PERSONA_AGENT"] != "1" {
				t.Errorf("the new tab's shell has no PERSONA_AGENT: %v", calls[created].Params)
			}
			var typed string
			for _, c := range f.calls() {
				if c.Method == "pane.send_input" {
					typed += str(c.Params["text"])
				}
			}
			if !strings.Contains(typed, "--resume "+sidA) || !strings.Contains(typed, agentMarkEnv+" ") {
				t.Errorf("typed %q", typed)
			}
		})
	}
}

// fakeOrca is an Orca-like host for the in-memory ownership: no metadata marks, no foreground names; whether a pane
// holds its shell at rest (restingShell) by pane, unknown (an error) for the others. An agent process (procs) is no
// answer either way: the grace close never asks it (#17039).
type fakeOrca struct {
	host.Host
	host.Launcher
	host.Organizer
	panes  []host.Agent
	procs  map[string][]int
	rest   map[string]bool
	closed []string
}

func (h *fakeOrca) Kind() string { return host.Orca }
func (h *fakeOrca) Snapshot(context.Context) (*host.Layout, error) {
	return &host.Layout{Panes: slices.Clone(h.panes)}, nil
}
func (h *fakeOrca) Agents(context.Context) ([]host.Agent, error) { return nil, nil }
func (h *fakeOrca) Read(context.Context, host.PaneRef, host.ReadOpts) (string, error) {
	return "% ", nil
}
func (h *fakeOrca) PaneProcesses(_ context.Context, p host.PaneRef) ([]int, error) {
	return h.procs[p.String()], nil
}
func (h *fakeOrca) PaneShellAtRest(_ context.Context, p host.PaneRef) (bool, error) {
	rest, ok := h.rest[p.String()]
	if !ok {
		return false, errors.New("cannot tell")
	}
	return rest, nil
}
func (h *fakeOrca) Close(_ context.Context, p host.PaneRef, _, _ string) error {
	h.closed = append(h.closed, p.String())
	return nil
}

// On Orca, which keeps no marks, only the terminals the node itself opened for Agents are closed, and only when Orca
// proves the shell at rest in them: not one running something else (busy), not one Orca cannot read (quiet: no agent
// process, but a quiet dev server or an editor looks the same to the scan), and never an Orca terminal the user
// opened.
func TestFinishedOrcaTerminalUsesNodeRecord(t *testing.T) {
	n, home := testNode(t)
	cwd := mkdir(t, filepath.Join(home, "proj"))
	agentPane, userPane, busyPane, quietPane := "orca:wt1:a", "orca:wt1:u", "orca:wt1:b", "orca:wt1:q"
	o := &fakeOrca{rest: map[string]bool{agentPane: true, userPane: true, busyPane: false}}
	for _, p := range []string{agentPane, userPane, busyPane, quietPane} {
		o.panes = append(o.panes, host.Agent{PaneID: p, TabID: p + "-tab", WorkspaceID: "wt1", Cwd: cwd})
	}
	n.hosts = host.NewRegistry(o)
	for _, p := range []string{agentPane, busyPane, quietPane} {
		n.agentTerminalOpened(o, host.ParsePane(p), sidA)
	}
	t0 := time.Now()
	got := rounds(t, n, t0, 0, testGrace, 3*testGrace)
	if !slices.Equal(got[1], []string{agentPane}) || len(got[2]) != 0 || !slices.Equal(o.closed, []string{agentPane}) {
		t.Fatalf("closed %q (host %q)", got, o.closed)
	}
	// A restarted node has no record: nothing is guessed.
	n.mu.Lock()
	n.agentTerms = nil
	n.mu.Unlock()
	o.rest = map[string]bool{busyPane: true, quietPane: true, userPane: true}
	if got := rounds(t, n, t0, 4*testGrace, 6*testGrace); len(got[0]) != 0 || len(got[1]) != 0 {
		t.Fatalf("closed an unrecorded terminal: %q", got)
	}
}

// herdr keeps the mark itself: the node records nothing for it (a pane id herdr reuses after a restart must not
// inherit the record).
func TestAgentTerminalOpenedSkipsMarkingHosts(t *testing.T) {
	n, _, _ := herdrNode(t)
	n.agentTerminalOpened(n.hosts.Get(host.Herdr).(host.Launcher), host.PaneRef{Kind: host.Herdr, ID: "w1:p1"}, sidA)
	if len(n.agentTerms) != 0 {
		t.Fatalf("recorded %v", n.agentTerms)
	}
}

// claudePane is the pane entry of a Claude running in a pane Persona marked for its session.
func claudePane(session, pane, tab, ws, cwd string) map[string]any {
	p := shellPane(pane, tab, ws, cwd, session)
	p["agent"] = "claude"
	return p
}

// A Codex start marks its tab "agent" before the thread is known; once it is, the mark names the thread, as a Claude
// start's names its session (#10111). A mark naming another session is not overwritten.
func TestNamePersonaTabUpgradesAgentMark(t *testing.T) {
	n, f, cwd := keptAgent(t)
	f.reply("session.snapshot", snapshot(nil, nil, nil, []any{
		shellPane("w2:p1", "w2:t1", "w2", cwd, "agent"), shellPane("w1:p1", "w1:t1", "w1", cwd, sidA)}))
	listSessions(t, n)
	f.reset()
	n.namePersonaTab(t.Context(), "w2:p1", sidB)
	n.namePersonaTab(t.Context(), "w1:p1", sidB)
	got := f.trace("pane.report_metadata")
	if len(got) != 1 || !strings.Contains(got[0], `"pane_id":"w2:p1"`) || !strings.Contains(got[0], sidB) {
		t.Fatalf("report_metadata %q", got)
	}
}
