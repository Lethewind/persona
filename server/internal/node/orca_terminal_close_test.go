package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orca"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
	"github.com/nwverse/persona/server/internal/proto"
)

type orcaCloseFixture struct {
	n     *Node
	h     *orcaHost
	o     *orcarttest.Fake
	procs *fakeProcs
	cwd   string
	owner orcaTerminalOwner
}

func newOrcaCloseFixture(t *testing.T) orcaCloseFixture {
	t.Helper()
	n, _, o, procs, home := orcaNode(t)
	h := n.hosts.Get(host.Orca).(*orcaHost)
	cwd := mkdir(t, home+"/project")
	o.SetWorktrees(orcarttest.Worktree("wt", cwd, "refs/heads/main"))
	o.SetTerminals(orcarttest.Terminal("term_user", "tab_user", "leaf_user", "wt", cwd, "", "Shell", ""))
	mark := &taskTerminalStart{token: taskTerminalTestToken}
	ctx := context.WithValue(t.Context(), taskTerminalStartKey{}, mark)
	created, err := n.newTab(ctx, h, cwd, "", "Agent", sidA)
	if err != nil {
		t.Fatal(err)
	}
	pane := created.Pane.String()
	n.state.startOtherAgent(ctx, sidA, n.resolveAlias, startPlaceOf(ctx, h, pane, sidA), "claude", cwd, "", "", false)
	n.bindPaneSeen(pane, sidA, time.Now)
	st, _ := n.state.get(sidA)
	if st.OrcaTerminal == nil || mark.pane != pane {
		t.Fatalf("new Orca tab has no ownership record: %+v", st.OrcaTerminal)
	}
	owner := *st.OrcaTerminal
	if owner.RootPID <= 0 || owner.RootStart == "" || owner.TaskToken != mark.token {
		t.Fatal("record does not match the created shell or the task start")
	}
	o.SetScreen(owner.Handle, "$ ")
	o.SetAgentStatus(owner.Handle, false, "")
	o.SetProcess(owner.Handle, orcarttest.ShellAtRest(42))
	f := orcaCloseFixture{n: n, h: h, o: o, procs: procs, cwd: cwd, owner: owner}
	f.idleShell()
	return f
}

func (f orcaCloseFixture) idleShell() {
	f.h.inspectCloseShell = func(_ context.Context, owner orcaTerminalOwner, _ int) (orcaShell, bool) {
		return orcaShell{pid: 42, start: "original-shell", cwd: f.cwd},
			owner == f.owner
	}
}

func (f orcaCloseFixture) closeCalls(t *testing.T, want int) {
	t.Helper()
	calls := f.o.Params("terminal.close")
	if len(calls) != want {
		t.Fatalf("terminal.close calls = %v, want %d", calls, want)
	}
	for _, call := range calls {
		if call["terminal"] != f.owner.Handle || call["expectedIncarnationId"] != f.owner.Incarnation {
			t.Fatalf("close was sent to an unexpected terminal: %+v", call)
		}
	}
}

func TestOrcaCloseAfterExitVerifiesIdleOriginal(t *testing.T) {
	for _, scenario := range []string{"closed", "user terminal", "old record", "missing shell mark", "old runtime", "unverifiable", "shell with jobs", "missing shell identity", "different shell", "reincarnated", "moved", "rebound during check", "process changed", "directory changed", "inventory failed", "truncated", "unknown completeness", "already gone", "close failed", "no close receipt"} {
		t.Run(scenario, func(t *testing.T) {
			f := newOrcaCloseFixture(t)
			st, _ := f.n.state.get(sidA)
			var before func() error
			switch scenario {
			case "user terminal":
				st.Pane, st.OrcaTerminal = "orca:tab_user:leaf_user", nil
				f.n.state.put(sidA, st)
			case "old record":
				f.n.state.update(sidA, func(s *sessionState) bool { s.OrcaTerminal = nil; return true })
				st.OrcaTerminal = nil
			case "missing shell mark":
				f.h.inspectCloseShell = func(context.Context, orcaTerminalOwner, int) (orcaShell, bool) { return orcaShell{}, false }
			case "old runtime":
				f.o.Handle("terminal.inspectProcess", func(map[string]any) any { return orcarttest.Fail{Code: "method_not_found"} })
			case "unverifiable":
				f.o.SetProcess(f.owner.Handle, orcarttest.Unverifiable("process_table_unreadable"))
			case "shell with jobs":
				f.o.SetProcess(f.owner.Handle, orcarttest.ShellWithJobs(42))
			case "missing shell identity":
				f.o.SetProcess(f.owner.Handle, orcarttest.ShellAtRest(0))
			case "different shell":
				f.o.SetProcess(f.owner.Handle, orcarttest.ShellAtRest(43))
			case "reincarnated":
				f.o.Update(f.owner.Handle, map[string]any{"incarnationId": "other"})
			case "moved":
				f.o.Move(f.owner.Handle, "tab_elsewhere", "leaf_elsewhere")
			case "rebound during check":
				before = func() error { f.n.bindPaneSeen(f.owner.Pane, sidB, time.Now); return nil }
			case "process changed":
				before = func() error {
					f.h.inspectCloseShell = func(context.Context, orcaTerminalOwner, int) (orcaShell, bool) {
						return orcaShell{pid: 42, start: "reused-pid", cwd: f.cwd}, true
					}
					return nil
				}
			case "directory changed":
				f.h.inspectCloseShell = func(context.Context, orcaTerminalOwner, int) (orcaShell, bool) {
					return orcaShell{pid: 42, start: "original-shell", cwd: f.cwd + "/elsewhere"}, true
				}
			case "inventory failed":
				f.o.Handle("terminal.list", func(map[string]any) any { return orcarttest.Fail{Code: "unavailable"} })
			case "truncated":
				f.o.Handle("terminal.list", func(map[string]any) any { return map[string]any{"terminals": []any{}, "truncated": true} })
			case "unknown completeness":
				f.o.Handle("terminal.list", func(map[string]any) any { return map[string]any{"terminals": []any{}} })
			case "already gone":
				f.o.SetTerminals()
			case "close failed":
				f.o.Handle("terminal.close", func(map[string]any) any { return orcarttest.Fail{Code: "terminal_handle_stale"} })
			case "no close receipt":
				f.o.Handle("terminal.close", func(map[string]any) any {
					return map[string]any{"close": map[string]any{"handle": f.owner.Handle, "ptyKilled": false}}
				})
			}
			f.o.Reset()
			_, err := f.n.closeAfterExit(t.Context(), sidA, st, before)
			wantSuccess := scenario == "closed" || scenario == "already gone"
			if (err == nil) != wantSuccess {
				t.Fatalf("close error = %v, want success %v", err, wantSuccess)
			}
			if scenario == "closed" || scenario == "close failed" || scenario == "no close receipt" {
				f.closeCalls(t, 1)
			} else {
				f.closeCalls(t, 0)
			}
		})
	}
}

func TestOrcaRekeyedFinishedTerminalKeepsItsOwner(t *testing.T) {
	for _, mode := range []string{"manual", "grace", "after exit"} {
		t.Run(mode, func(t *testing.T) {
			f := newOrcaCloseFixture(t)
			if key := f.o.Orphan(f.owner.Handle); key == "" || key == host.ParsePane(f.owner.Pane).ID {
				t.Fatal("fixture did not re-key its terminal")
			}
			listed, err := f.n.listPanes(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			var marked int
			for _, pane := range listed.Hosts[0].Panes {
				if pane.Pane == f.owner.Pane && pane.AgentSession == sidA {
					marked++
				} else if pane.AgentSession != "" {
					t.Fatalf("unexpectedly labelled terminal: %+v", pane)
				}
			}
			if marked != 1 {
				t.Fatalf("expected one re-keyed terminal at the original pane: %+v", listed.Hosts[0].Panes)
			}
			switch mode {
			case "manual":
				preview, err := f.n.closeFinished(t.Context(), f.owner.Pane, true)
				if err != nil || len(preview["closed"].([]finishedTerminal)) != 1 {
					t.Fatalf("close preview = %v, %v", preview, err)
				}
				f.closeCalls(t, 0)
				closed, err := f.n.closeFinished(t.Context(), f.owner.Pane, false)
				if err != nil || len(closed["closed"].([]finishedTerminal)) != 1 {
					t.Fatalf("manual close = %v, %v", closed, err)
				}
			case "grace":
				got := rounds(t, f.n, time.Now(), 0, testGrace)
				if len(got[0]) != 0 || !slices.Equal(got[1], []string{f.owner.Pane}) {
					t.Fatalf("grace close = %v", got)
				}
				staysBound(t, f.n, f.owner.Pane)
			case "after exit":
				closed, err := f.n.closeExited(t.Context(), sidA)
				if !closed || err != nil {
					t.Fatalf("close after exit = %v, %v", closed, err)
				}
			}
			f.closeCalls(t, 1)
		})
	}
}

// Each look of the round that would close the terminal, the last one right before the close included, sees who came.
func TestOrcaGraceCloseLooksAgain(t *testing.T) {
	for _, tc := range []struct {
		name  string
		looks int // at the shell: at rest, original, screen unchanged, still original
		comes func(n *Node, pane string)
	}{
		{"viewer", 4, func(n *Node, pane string) { n.terms.Set(panePrefix+pane, newTestStream(func() {}, nil)) }},
		{"Codex start", 3, markStarting},
	} {
		for at := 1; at <= tc.looks; at++ {
			t.Run(fmt.Sprintf("%s at look %d", tc.name, at), func(t *testing.T) {
				f := newOrcaCloseFixture(t)
				t0, look, looks := time.Now(), f.h.inspectCloseShell, 0
				rounds(t, f.n, t0, 0)
				f.h.inspectCloseShell = func(ctx context.Context, owner orcaTerminalOwner, pid int) (orcaShell, bool) {
					if looks++; looks == at {
						tc.comes(f.n, f.owner.Pane)
					}
					return look(ctx, owner, pid)
				}
				if got := rounds(t, f.n, t0, testGrace); len(got[0]) != 0 || looks < at {
					t.Fatalf("closed %v after %d looks", got[0], looks)
				}
				f.closeCalls(t, 0)
			})
		}
	}
}

func TestOrcaRekeyedTerminalNeedsLiveProof(t *testing.T) {
	for _, scenario := range []string{"no creation record", "busy shell", "changed incarnation", "changed worktree", "old key reused"} {
		t.Run(scenario, func(t *testing.T) {
			f := newOrcaCloseFixture(t)
			f.o.Orphan(f.owner.Handle)
			key := host.ParsePane(f.owner.Pane).ID
			switch scenario {
			case "no creation record":
				f.h = newOrcaHost(&orcart.Client{MetaPath: f.o.MetaPath})
				f.h.scan = f.procs.scan
				f.idleShell()
				f.n.hosts = host.NewRegistry(f.h)
			case "busy shell":
				f.o.SetProcess(f.owner.Handle, orcarttest.ShellWithJobs(42))
			case "changed incarnation":
				f.o.Update(f.owner.Handle, map[string]any{"incarnationId": "replacement"})
			case "changed worktree":
				f.o.Update(f.owner.Handle, map[string]any{"worktreeId": "other"})
			case "old key reused":
				tab, leaf, _ := strings.Cut(key, ":")
				f.o.Move("term_user", tab, leaf)
			}
			st, _ := f.n.state.get(sidA)
			if _, err := f.n.closeAfterExit(t.Context(), sidA, st, nil); err == nil {
				t.Fatal("an unverifiable re-key was not refused")
			}
			f.closeCalls(t, 0)
		})
	}
}

func TestOrcaCloseDoesNotUseCachedLiveAgentAfterExit(t *testing.T) {
	f := newOrcaCloseFixture(t)
	f.n.mu.Lock()
	seedLiveAgent(f.n, sidA, host.Agent{PaneID: f.owner.Pane, Agent: "claude", AgentStatus: proto.StatusIdle})
	f.n.mu.Unlock()
	if _, err := request(t, f.n, "session.close", map[string]any{"session_id": sidA}); err != nil {
		t.Fatal(err)
	}
	f.closeCalls(t, 1)
	if got := f.o.Trace("terminal.send"); len(got) > 0 {
		t.Fatalf("Close interrupted the stopped shell: %v", got)
	}
}

func TestOrcaCloseWhenAgentEnds(t *testing.T) {
	f := newOrcaCloseFixture(t)
	refused := errors.New("fixture input arrived")
	checks := 0
	closed, err := f.n.closeExitedChecked(t.Context(), sidA, func() error {
		checks++
		if checks > 1 {
			return refused
		}
		return nil
	})
	if closed || !errors.Is(err, refused) {
		t.Fatalf("automatic close after input: closed=%v, error=%v", closed, err)
	}
	f.closeCalls(t, 0)
	closed, err = f.n.closeExited(t.Context(), sidA)
	if !closed || err != nil {
		t.Fatalf("automatic close: closed=%v, error=%v", closed, err)
	}
	f.closeCalls(t, 1)
}

func TestOrcaFinishedTerminalSurvivesNodeRestart(t *testing.T) {
	f := newOrcaCloseFixture(t)
	st, _ := f.n.state.get(sidA)
	// Exercise both ends of the state.put/state.load JSON contract; the new
	// node and Orca host have no memory of having created the terminal.
	var manager db.NodeSession
	if err := json.Unmarshal(mustJSON(st), &manager); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(mustJSON(manager), &st); err != nil {
		t.Fatal(err)
	}
	if st.OrcaTerminal == nil || *st.OrcaTerminal != f.owner {
		t.Fatalf("ownership did not survive state round trip: %+v", st.OrcaTerminal)
	}
	n, _ := testNode(t)
	f.n, f.h = n, newOrcaHost(&orcart.Client{MetaPath: f.o.MetaPath})
	f.h.scan = f.procs.scan
	f.idleShell()
	n.hosts = host.NewRegistry(f.h)
	n.state.merge(map[string]sessionState{sidA: st})
	n.panes = boundPanes(n.state.panes())
	listed, err := n.listPanes(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	panes := listed.Hosts[0].Panes
	if len(panes) != 2 || panes[0].AgentSession != "" || panes[1].AgentSession != sidA {
		t.Fatalf("finished terminal labels = %+v", panes)
	}
	t0 := time.Now()
	f.o.SetProcess(f.owner.Handle, orcarttest.ShellWithJobs(42))
	if got := rounds(t, n, t0, -2*testGrace, -testGrace); len(got[0])+len(got[1]) != 0 {
		t.Fatalf("restored ownership bypassed the runtime's busy-shell guard: %v", got)
	}
	f.o.SetProcess(f.owner.Handle, orcarttest.ShellAtRest(42))
	first := rounds(t, n, t0, 0, testGrace/2)
	f.o.SetScreen(f.owner.Handle, "changed\n$ ")
	later := rounds(t, n, t0, testGrace, 2*testGrace)
	if len(first[0])+len(first[1])+len(later[0]) != 0 || !slices.Equal(later[1], []string{f.owner.Pane}) {
		t.Fatalf("grace close attempts = %v %v", first, later)
	}
	f.closeCalls(t, 1)
}

// claudeBox answers the task terminal's screen reads with a resting Claude Code whose box shows suggestion and typed
// as it takes the keys typed into it (orcaBoxShown).
func (f orcaCloseFixture) claudeBox(suggestion, typed string) {
	f.o.Handle("terminal.read", func(map[string]any) any {
		return orcaRead(orcaClaudeScreen(orcaManualFooter), orcaBoxShown(f.typed(), suggestion, typed))
	})
}

// typed is what went into the task terminal so far, one string per write.
func (f orcaCloseFixture) typed() []string {
	var out []string
	for _, w := range f.o.Writes() {
		if w.Handle == f.owner.Handle && !w.Close {
			out = append(out, w.Text)
		}
	}
	return out
}

func (f orcaCloseFixture) task(t *testing.T, pid int) devicewire.TaskTerminal {
	t.Helper()
	l := host.ParsePane(f.owner.Pane).ID
	term, err := f.h.Terminal(t.Context(), l, true)
	if err != nil {
		t.Fatal(err)
	}
	user := orcarttest.Terminal("term_user", "tab_user", "leaf_user", "wt", f.cwd, "", "Shell", "")
	agent := orcarttest.Terminal(f.owner.Handle, term.TabID, term.LeafID, "wt", f.cwd, "", "Agent", "claude")
	agent["incarnationId"] = term.IncarnationID
	f.o.SetTerminals(user, agent)
	f.o.SetWorktrees(orcarttest.Worktree("wt", f.cwd, "", orcarttest.Agent(l, "claude", "idle")))
	f.o.SetAgentStatus(term.Handle, true, "idle")
	f.o.SetProcess(term.Handle, orcarttest.Running("claude", 42))
	f.o.SetScreen(term.Handle, "Fixture finished.\n\n❯ ")
	f.procs.set(l, orca.NewProc(pid, "claude", f.cwd, time.Time{}, ""))
	writeClaudePID(t, f.n.home, pid, sidA)
	writeTranscript(t, f.n.home, f.cwd, sidA, time.Now().Add(-time.Hour),
		`{"type":"user","message":{"role":"user","content":"Finish fixture"},"uuid":"u1"}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"Fixture finished."}]},"uuid":"a1"}`,
		`{"type":"system","subtype":"turn_duration","durationMs":1000}`)
	if err := f.n.refreshHosts(t.Context()); err != nil {
		t.Fatal(err)
	}
	mark := taskTerminalStart{token: f.owner.TaskToken, pane: f.owner.Pane}
	target := f.n.taskTerminalReceipt(t.Context(), &proto.Session{SessionID: sidA, PaneID: f.owner.Pane,
		TabID: term.TabID, WorkspaceID: term.WorktreeID, Agent: "claude"}, mark)
	if target == nil || target.PID != pid {
		t.Fatalf("start receipt = %+v, want process %d", target, pid)
	}
	return *target
}

func TestOrcaTaskTerminalCloseAfterAcceptance(t *testing.T) {
	for _, scenario := range []string{"closed", "no authorization", "orphaned during check", "focus changes", "split", "last tab", "process replaced", "live work", "inspection changes", "draft", "typed draft", "suggestion", "viewer", "wrong session", "write fails"} {
		t.Run(scenario, func(t *testing.T) {
			f := newOrcaCloseFixture(t)
			target := f.task(t, idleTaskTerminalPID(t))
			grant := bindReadonlyReport(t, f.n, target.PaneID, sidA)
			allow := func() bool { return true }
			want := devicewire.TaskTerminalSkipped
			switch scenario {
			case "closed":
				want = devicewire.TaskTerminalClosed
			case "suggestion":
				// Claude's grey suggestion is no draft: the box probe tells it apart (#19352), and the terminal closes.
				f.claudeBox("run the tests", "")
				want = devicewire.TaskTerminalClosed
			case "typed draft":
				f.claudeBox("run the tests", "unfinished draft")
			case "no authorization":
				allow = func() bool { return false }
			case "orphaned during check":
				allow = func() bool {
					f.o.Orphan(f.owner.Handle)
					return true
				}
			case "focus changes", "split", "last tab":
				allow = func() bool {
					term := orcarttest.Terminal(f.owner.Handle, target.TabID, "leaf_2", "wt", f.cwd, "", "Agent", "claude")
					term["incarnationId"] = f.owner.Incarnation
					sibling := orcarttest.Terminal("term_user", "tab_user", "leaf_user", "wt", f.cwd, "", "Shell", "")
					switch scenario {
					case "focus changes":
						f.o.SetTerminals(term, sibling)
					case "last tab":
						f.o.SetTerminals(term)
					case "split":
						sibling["tabId"] = target.TabID
						other := orcarttest.Terminal("term_other", "tab_other", "leaf_other", "wt", f.cwd, "", "Shell", "")
						f.o.SetTerminals(other, term, sibling)
					}
					return true
				}
			case "process replaced":
				target.Process = "other process"
			case "live work":
				f.h.inspectCloseShell = func(context.Context, orcaTerminalOwner, int) (orcaShell, bool) { return orcaShell{}, false }
			case "inspection changes":
				allow = func() bool {
					f.o.SetProcess(f.owner.Handle, orcarttest.Running("vi", 42))
					return true
				}
			case "draft":
				f.o.SetBoxScreen(f.owner.Handle, "❯", "unfinished draft")
			case "viewer":
				f.n.mu.Lock()
				f.n.terms.Set(panePrefix+target.PaneID, &termStream{})
				f.n.mu.Unlock()
			case "wrong session":
				writeClaudePID(t, f.n.home, target.PID, sidB)
			case "write fails":
				f.o.Handle("terminal.close", func(map[string]any) any { return orcarttest.Fail{Code: "terminal_handle_stale"} })
			}
			if got := f.n.closeTaskTerminal(t.Context(), target, allow); got != want {
				t.Fatalf("close-on-accept = %s, want %s; calls %v", got, want, f.o.Trace())
			}
			if scenario == "closed" || scenario == "suggestion" || scenario == "write fails" {
				f.closeCalls(t, 1)
				staysBound(t, f.n, target.PaneID, grant)
			} else {
				f.closeCalls(t, 0)
			}
			switch w := f.typed(); scenario {
			case "suggestion": // probed before and after the authorization, the suggestion back each time
				if strings.Join(w, "|") != "z|\x7f|z|\x7f" {
					t.Fatalf("typed %q", w)
				}
			case "typed draft": // probed once, the draft left as it was
				if strings.Join(w, "|") != "z|\x7f" || orcaBoxShown(w, "run the tests", "unfinished draft") != "unfinished draft" {
					t.Fatalf("typed %q into a draft", w)
				}
			case "closed":
				if len(w) != 0 {
					t.Fatalf("typed %q into an empty box", w)
				}
			}
		})
	}
}
