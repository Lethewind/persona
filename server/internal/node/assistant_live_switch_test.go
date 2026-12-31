//go:build !node_shard || node_assistant

package node

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/codexapptest"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit"
	"pgregory.net/rapid"
)

// liveSwitchStart is a conversation idle on fakeCLI, started on model m1 at process fingerprint proc.
func liveSwitchStart(t *testing.T) (*cliFixture, string, *nodeassistant.Process) {
	t.Helper()
	f := cliTestBash(t)
	modelProbeCache.Lock()
	for _, m := range []string{"m1", "m2"} {
		modelProbeCache.results[f.n.home+"\x00claude\x00"+m] = modelProbeResult{at: time.Now(), agent: "claude"}
	}
	modelProbeCache.Unlock()
	id, err := f.n.admitAssistant(context.Background(), assistantMessage{cwd: t.TempDir(), launcher: "claude", text: "hello", mode: "default"}, modelExecution{Model: "m1", Fingerprint: "fp-m1", ProcFingerprint: "proc"})
	if err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	return f, id, f.proc(id)
}

func queueConversationEdit(t *testing.T, n *Node, id, mode, effort string) {
	t.Helper()
	_, changed, kind, err := n.setModelAndModes(t.Context(), id, "", mode, effort, false, nil)
	if err != nil || !changed || kind != "queued" {
		t.Fatalf("edit %s/%s: changed=%t applied=%q err=%v", mode, effort, changed, kind, err)
	}
}

func liveClaude(t *testing.T) testkit.ClaudeConversation {
	t.Helper()
	f, id, p := liveSwitchStart(t)
	return conversationControls(t, f, id, p)
}

func conversationControls(t *testing.T, f *cliFixture, id string, p *nodeassistant.Process) testkit.ClaudeConversation {
	t.Helper()
	n := f.n
	return testkit.ClaudeConversation{
		ID:          id,
		Cwd:         p.StartedWith().Cwd,
		Dir:         f.dir,
		File:        f.file,
		Starts:      f.starts,
		Alive:       p.Alive,
		Idle:        func() { f.idle(t, id) },
		SameProcess: func() bool { return f.proc(id) == p },
		ProcessModel: func() (string, string) {
			return nowOf(p).Model.Model, nowOf(p).Effort
		},
		Busy: func(busy bool) {
			if p.ReleaseTurn(); busy {
				p.HoldTurn()
			}
		},
		PendingApproval: func(pending bool) {
			if pending {
				n.setPendingInteractionSessions([]string{id})
			} else {
				n.setPendingInteractionSessions(nil)
			}
		},
		PendingFailed: func() bool {
			_, _, failed := n.assistantExec().PendingModes(id)
			return failed
		},
		Wait: cliWait,
		Row:  func() testkit.ClaudeModeRow { return observedModes(f.session(t, id)) },
		State: func() testkit.ClaudeState {
			st, _ := recordtest.Get(n.state, id)
			return testkit.ClaudeState{
				Model: st.Model, AppMode: st.AppMode,
				AppEffort: st.AppEffort, AppModeExplicit: st.AppModeExplicit,
			}
		},
		ControlTranscript: func() { controlTranscript(t, f, id) },
		ControlFile:       func(name, contents string) { controlFile(t, f, name, contents) },
		CheckState:        func(mode, effort string) { checkControlState(t, f, id, mode, effort) },
		Queue:             func(mode, effort string) { queueConversationEdit(t, n, id, mode, effort) },
		Apply: func(mode, effort string) (string, error) {
			_, _, applied, err := n.setModelAndModes(t.Context(), id, "", mode, effort, false, nil)
			return applied, err
		},
		Send: func(ctx context.Context, cwd, text, mode, effort string, opts ...testkit.ClaudeExecution) error {
			var options []modelExecution
			for _, opt := range opts {
				options = append(options, modelExecution{
					Model: opt.Model, Effort: opt.Effort, UseEffort: opt.UseEffort,
					Fingerprint: opt.Fingerprint, ProcFingerprint: opt.ProcFingerprint,
				})
			}
			_, err := n.admitAssistant(ctx, assistantMessage{id: id, cwd: cwd, launcher: "claude", text: text, mode: mode, effort: effort}, options...)
			return err
		},
	}
}

func TestLiveSwitchModelAndEffortInTheRunningProcess(t *testing.T) {
	testkit.CheckLiveSwitchModelAndEffortInTheRunningProcess(t, liveClaude)
}

func TestLiveSwitchFallsBackToARestart(t *testing.T) {
	testkit.CheckLiveSwitchFallsBackToARestart(t, liveClaude)
}

// With a hub that sends ProcRev, the process key leaves the model list but keeps what the model in use takes of it.
func TestProcessKeySplitsTheCatalogRevision(t *testing.T) {
	n, _ := testNode(t)
	base := proto.ManagedLauncher{Name: "p", Kind: "api", BaseURL: "https://gw.example.com", Model: "m", ProcRev: "r1", Rev: "1",
		Models: []proto.ProviderModel{{ID: "m", ContextWindow: 200000}, {ID: "big", ContextWindow: 1000000}}}
	n.setManaged([]proto.ManagedLauncher{base})
	opt := modelExecution{Model: "m", Fingerprint: "b"}
	plain, key := n.executionFingerprint("p", opt), n.processKey("p", opt)
	if n.processKey("p", modelExecution{Model: "m", Effort: "high", UseEffort: true, Fingerprint: "b"}) != key {
		t.Fatal("an effort change is in the process key")
	}
	if n.processKey("p", modelExecution{Model: "big", Fingerprint: "b"}) == key {
		t.Fatal("a model with a 1M window shares the 200K one's process key")
	}
	added := base
	added.Rev, added.Models = "2", append(append([]proto.ProviderModel{}, base.Models...), proto.ProviderModel{ID: "new"})
	n.setManaged([]proto.ManagedLauncher{added})
	if n.executionFingerprint("p", opt) != plain || n.processKey("p", opt) != key {
		t.Fatal("a model added to the list restarts a process on another model")
	}
	resized := base
	resized.Rev, resized.Models = "3", []proto.ProviderModel{{ID: "m", ContextWindow: 1000000}}
	n.setManaged([]proto.ManagedLauncher{resized})
	if n.processKey("p", opt) == key {
		t.Fatal("the window of the model in use changed and kept the process")
	}
	moved := base
	moved.ProcRev = "r2"
	n.setManaged([]proto.ManagedLauncher{moved})
	if n.processKey("p", opt) == key {
		t.Fatal("a new ProcRev kept the process")
	}
}

// Explicit small_model / tier routes must stay in modelStartKey even when the session switches to that same model ID,
// so switching claude-sonnet-5-5 -> claude-haiku-5-5 or gemini-4-neon-high -> gemini-4-neon-xhigh hits liveSwitch
// (set_model) instead of drifting processKey and restarting.
func TestModelStartKeyKeepsConfiguredSmallModelRouteAndLiveSwitches(t *testing.T) {
	f := cliTestBash(t)
	f.fakeLaunch(t)
	gw := proto.ManagedLauncher{
		Name:       "gw",
		Kind:       "api",
		API:        "messages",
		BaseURL:    "https://gw.example.com",
		APIKey:     "sk-test",
		Model:      "claude-sonnet-5-5",
		SmallModel: "claude-haiku-5-5",
		ProcRev:    "r1",
		Rev:        "1",
		Models: []proto.ProviderModel{
			{ID: "claude-sonnet-5-5", ContextWindow: 200000},
			{ID: "claude-haiku-5-5", ContextWindow: 200000},
			{ID: "gemini-4-neon-high", ContextWindow: 1000000, MaxOutputTokens: 65536},
			{ID: "gemini-4-neon-xhigh", ContextWindow: 1000000, MaxOutputTokens: 65536},
		},
	}
	f.n.setManaged([]proto.ManagedLauncher{gw})
	modelProbeCache.Lock()
	for _, m := range []string{"claude-sonnet-5-5", "claude-haiku-5-5", "gemini-4-neon-high", "gemini-4-neon-xhigh"} {
		modelProbeCache.results[f.n.home+"\x00gw\x00"+m] = modelProbeResult{at: time.Now(), agent: "claude"}
	}
	modelProbeCache.Unlock()

	sonnetKey := f.n.processKey("gw", modelExecution{Model: "claude-sonnet-5-5", Fingerprint: "fp-s", ProcFingerprint: "proc"})
	haikuKey := f.n.processKey("gw", modelExecution{Model: "claude-haiku-5-5", Fingerprint: "fp-h", ProcFingerprint: "proc"})
	if sonnetKey != haikuKey {
		t.Fatalf("small_model match drifted processKey: diff=%s", f.n.processKeyDiff("gw", modelExecution{Model: "claude-sonnet-5-5", ProcFingerprint: "proc"}, modelExecution{Model: "claude-haiku-5-5", ProcFingerprint: "proc"}))
	}
	gHighKey := f.n.processKey("gw", modelExecution{Model: "gemini-4-neon-high", Fingerprint: "fp-gh", ProcFingerprint: "proc"})
	gXHighKey := f.n.processKey("gw", modelExecution{Model: "gemini-4-neon-xhigh", Fingerprint: "fp-gx", ProcFingerprint: "proc"})
	if gHighKey != gXHighKey {
		t.Fatalf("same-window folded gemini variants drifted processKey: diff=%s", f.n.processKeyDiff("gw", modelExecution{Model: "gemini-4-neon-high", ProcFingerprint: "proc"}, modelExecution{Model: "gemini-4-neon-xhigh", ProcFingerprint: "proc"}))
	}

	// End-to-end live switch: claude-sonnet-5-5 -> claude-haiku-5-5 -> launcher default "" stays in 1 process.
	cwd := t.TempDir()
	id, err := f.n.admitAssistant(context.Background(), assistantMessage{cwd: cwd, launcher: "gw", text: "turn 1", mode: "default"}, modelExecution{Model: "claude-sonnet-5-5", Fingerprint: "fp-s", ProcFingerprint: "proc"})
	if err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	p := f.proc(id)
	if _, err := f.n.admitAssistant(context.Background(), assistantMessage{id: id, cwd: cwd, launcher: "gw", text: "turn 2"}, modelExecution{Model: "claude-haiku-5-5", Fingerprint: "fp-h", ProcFingerprint: "proc"}); err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	if f.proc(id) != p || f.starts() != 1 {
		t.Fatalf("sonnet -> haiku (small_model) restarted process (%d starts)", f.starts())
	}
	// Returning to launcher default "" resolves gw.Model and switches live too.
	if _, err := f.n.admitAssistant(context.Background(), assistantMessage{id: id, cwd: cwd, launcher: "gw", text: "turn 3"}, modelExecution{Model: "", Fingerprint: "fp-def", ProcFingerprint: "proc"}); err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	if f.proc(id) != p || f.starts() != 1 {
		t.Fatalf("haiku -> launcher default restarted process (%d starts)", f.starts())
	}
	stdin := f.file("stdin.jsonl")
	if !strings.Contains(stdin, `"model":"claude-haiku-5-5"`) || !strings.Contains(stdin, `"model":"claude-sonnet-5-5"`) {
		t.Fatalf("expected set_model requests in stdin: %s", stdin)
	}
}

func foldedEffortFixture(t *testing.T, models []string) testkit.FoldedEffortHarness {
	f := cliTestBash(t)
	modelProbeCache.Lock()
	for _, m := range models {
		modelProbeCache.results[f.n.home+"\x00claude\x00"+m] = modelProbeResult{at: time.Now(), agent: "claude"}
	}
	modelProbeCache.Unlock()
	cwd, id := t.TempDir(), ""
	var first *nodeassistant.Process
	return testkit.FoldedEffortHarness{
		Send: func(text, mode, effort, model, specEffort, fp string) error {
			exec := modelExecution{Model: model, Effort: effort, UseEffort: true, Fingerprint: fp, ProcFingerprint: "proc"}
			if specEffort != "" {
				exec = exec.withExec(&proto.ExecTurn{Spec: proto.ExecutionSpec{Runtime: "claude", Channel: "gw", Model: "gemini-4-neon", Effort: specEffort}, WireModel: model})
			}
			gotID, err := f.n.admitAssistant(context.Background(), assistantMessage{id: id, cwd: cwd, launcher: "claude", text: text, mode: mode, effort: effort}, exec)
			if err != nil {
				return err
			}
			id = gotID
			f.idle(t, id)
			if first == nil {
				first = f.proc(id)
			}
			return nil
		},
		Effort:     func() string { _, eff := f.n.modesOf(id); return eff },
		ProcEffort: func() string { return nowOf(f.proc(id)).Effort },
		LiveSwitch: func(model, effort, fp string) bool {
			return f.n.liveSwitch(context.Background(), first, "claude", modelExecution{Model: model, Effort: effort, UseEffort: true, Fingerprint: fp, ProcFingerprint: "proc"})
		},
		SameProcess: func() bool { return f.proc(id) == first },
		Starts:      f.starts,
		Stdin:       func() string { return f.file("stdin.jsonl") },
	}
}

func TestFoldedSuffixEffortUpdatesDisplayedEffortWithoutWireControl(t *testing.T) {
	testkit.CheckFoldedSuffixEffortUpdatesDisplayedEffortWithoutWireControl(t, foldedEffortFixture(t, []string{"claude-sonnet-5-5", "gemini-4-neon-high", "gemini-4-neon-xhigh"}))
}

// liveSwitch does not switch a process live (the caller falls back to --resume) for another process's key, a working
// process, or an empty wire model.
func TestLiveSwitchFallsBackWhereItCannotSwitchLive(t *testing.T) {
	f, _, p := liveSwitchStart(t)

	// 1. procKey mismatch.
	if f.n.liveSwitch(context.Background(), p, "claude", modelExecution{Model: "m2", Fingerprint: "fp-m2", ProcFingerprint: "other"}) {
		t.Fatal("procKey mismatch should not live switch")
	}

	// 2. a working process.
	p.HoldTurn()
	if f.n.liveSwitch(context.Background(), p, "claude", modelExecution{Model: "m2", Fingerprint: "fp-m2", ProcFingerprint: "proc"}) {
		t.Fatal("working process should not live switch")
	}
	p.ReleaseTurn()

	// 3. empty wire model (unmanaged launcher default "").
	if f.n.liveSwitch(context.Background(), p, "claude", modelExecution{Model: "", Fingerprint: "fp-def", ProcFingerprint: "proc"}) {
		t.Fatal("empty wire model should not live switch")
	}
}

func TestLiveSwitchClearsEffortBackToAuto(t *testing.T) {
	testkit.CheckLiveSwitchClearsEffortBackToAuto(t, foldedEffortFixture)
}

func TestConversationModesRespectPendingApproval(t *testing.T) {
	f := cliTestBash(t)
	n := f.n
	id, err := n.admitAssistant(t.Context(), assistantMessage{cwd: t.TempDir(), launcher: "claude", text: "one", mode: proto.ModeDefault, effort: "medium"}, cliExec())
	if err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	controlTranscript(t, f, id)
	p := f.proc(id)
	testkit.CheckConversationModesRespectPendingApproval(t, conversationControls(t, f, id, p))
}

// codexModesFixture is a Codex conversation whose turn "active" runs. No settle timer looks at it.
func codexModesFixture(t *testing.T, started ...func(*procNow)) (*Node, *nodeassistant.Process, *nodeassistant.CodexConn, *fakeAppServer) {
	t.Helper()
	n := codexTestNode(t)
	withFakeHub(t, n)
	shortSettle(t, 30*time.Minute) // longer than the case runs, shorter than the process is quiet
	p, c, f := newFakeCodexOn(t, n, t.TempDir(), agentexec.CodexLink{Thread: testThread, Turn: "active"}, append([]func(*procNow){func(v *procNow) {
		v.ID, v.Born = testThread, time.Now().Add(-time.Hour)
		v.Model = modelExecution{Model: "selected", UseEffort: true, Effort: "low"}
	}}, started...)...)
	listModels(t, n, c, f, map[string][]string{"selected": {"low", "high"}})
	recordtest.Put(n.state, testThread, recordtest.Row{Launcher: "codex", Cwd: p.StartedWith().Cwd, OriginKnown: true, AppMode: proto.ModeDefault})
	n.processes.Register(testThread, "", p)
	return n, p, c, f
}

func TestConversationModesCodexActiveTurn(t *testing.T) {
	n, p, c, f := codexModesFixture(t)
	answered := pendingAsk(c, "waiting")
	queueConversationEdit(t, n, testThread, proto.ModeBypass, "")
	queueConversationEdit(t, n, testThread, "", "high")
	if got := n.codexPermissionMode(testThread); got != proto.ModeDefault || len(f.sent("thread/settings/update")) != 0 {
		t.Fatalf("active policy changed: %s", got)
	}
	if _, turn, asks, _ := c.Inventory(); asks != 1 || turn != "active" {
		t.Error("lost active turn or approval")
	}
	answered()
	waitFor(t, "the approval to be answered", func() bool { _, _, asks, _ := c.Inventory(); return asks == 0 })
	codexEvent(t, c, "turn/completed", map[string]any{"threadId": testThread, "turn": map[string]string{"id": "active", "status": "completed"}})
	n.settleConversationEdit(p)
	if err := askCodex(t.Context(), n, c, "", "next", nil); err != nil {
		t.Fatal(err)
	}
	turns := f.sent("turn/start")
	var turn struct {
		ThreadID, ApprovalPolicy, Model, Effort string
		SandboxPolicy                           struct{ Type string }
	}
	if len(turns) != 1 || json.Unmarshal(turns[0].Params, &turn) != nil || turn.ThreadID != testThread || turn.ApprovalPolicy != "never" || turn.SandboxPolicy.Type != "dangerFullAccess" || turn.Model != "selected" || turn.Effort != "high" {
		t.Fatalf("turn: %+v", turn)
	}
}

// result has f answer method with result from now on, and returns what it answered.
func (f *fakeAppServer) result(method string, result any) (before any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	before, f.results[method] = f.results[method], result
	return before
}

// codexTerminalFixture is codexModesFixture with native thread settings and one background terminal that never ends.
func codexTerminalFixture(t *testing.T, started ...func(*procNow)) (*Node, *nodeassistant.Process, *nodeassistant.CodexConn, *fakeAppServer) {
	t.Helper()
	n, p, c, f := codexModesFixture(t, started...)
	sandbox := codexSandboxPolicy("auto", t.TempDir())
	sandbox["excludeSlashTmp"], sandbox["excludeTmpdirEnvVar"] = true, true
	f.results["thread/resume"] = map[string]any{"thread": map[string]any{"id": testThread}, "model": "selected", "approvalPolicy": "on-request", "approvalsReviewer": "user", "sandbox": sandbox}
	f.results["thread/backgroundTerminals/list"] = map[string]any{"data": []any{map[string]any{"command": "find /tmp/stalled"}}}
	assistantPermissionUpdates(t, f, map[string]any{"approvalPolicy": "on-request", "sandboxPolicy": sandbox})
	if err := n.openAssistantCodex(t.Context(), c, testThread, p.StartedWith().Cwd, true); err != nil || !syncTasks(t.Context(), c.Process()) || len(nowOf(p).Tasks) != 1 {
		t.Fatalf("no terminal: %v, tasks %q", err, nowOf(p).Tasks)
	}
	if _, _, _, permissions := c.Standing(); !permissions.Supported() {
		t.Fatal("no native settings")
	}
	return n, p, c, f
}

// A background terminal that never ends does not keep an edit pending once the turn is over (#39558), and neither the
// edit nor the next message ends the terminal.
func TestConversationModesCodexOnlyTerminalLeft(t *testing.T) {
	for name, edit := range map[string]struct{ mode, effort, approval, wantEffort string }{"permission": {proto.ModeBypass, "", "never", "low"}, "effort": {"", "high", "untrusted", "high"}} {
		t.Run(name, func(t *testing.T) {
			n, p, c, f := codexTerminalFixture(t)
			queueConversationEdit(t, n, testThread, edit.mode, edit.effort)
			probes := len(f.sent("thread/settings/update"))
			n.codexNotified(c, "turn/completed", json.RawMessage(`{"threadId":"`+testThread+`","turn":{"id":"active","status":"completed"}}`))
			syncTasks(t.Context(), c.Process()) // the one the end of the turn asks for
			shortSettle(t, time.Nanosecond)     // quiet for long enough
			n.roundSettled(p)
			if mode, effort, failed := n.assistantExec().PendingModes(testThread); mode+effort != "" || failed || len(f.sent("thread/settings/update")) != probes+1 {
				t.Fatalf("still pending after the turn settled: %q %q failed=%t", mode, effort, failed)
			}
			if _, err := n.admitAssistant(t.Context(), assistantMessage{id: testThread, cwd: p.StartedWith().Cwd, launcher: "codex", text: "next"}, nowOf(p).Model); err != nil {
				t.Fatal(err)
			}
			var turn struct{ ApprovalPolicy, Effort string }
			if turns := f.sent("turn/start"); len(turns) != 1 || json.Unmarshal(turns[0].Params, &turn) != nil || turn.ApprovalPolicy != edit.approval || turn.Effort != edit.wantEffort {
				t.Fatalf("next turn: %d %+v", len(turns), turn)
			}
			if len(nowOf(p).Tasks) != 1 || !p.Alive() || p.Stopped() || n.processes.Session(testThread) != p || len(f.sent("thread/backgroundTerminals/clean")) != 0 {
				t.Fatalf("lost the terminal or its process: tasks %q", nowOf(p).Tasks)
			}
		})
	}
}

// A read-only conversation gets no other mode: not at once, not queued, and not from an edit queued before it became so.
func TestConversationModesReadonly(t *testing.T) {
	dispatched := func(st *recordtest.Row) bool { st.DispatchReadonly = true; return true }
	check := func(t *testing.T, n *Node, id, mode string, failed bool) {
		t.Helper()
		pending, _, gone := n.assistantExec().PendingModes(id)
		if st, _ := recordtest.Get(n.state, id); st.AppMode != mode || gone != failed || !failed && pending != "" {
			t.Fatalf("saved %q, want %q; pending %q failed=%t", st.AppMode, mode, pending, gone)
		}
	}
	t.Run("queued before", func(t *testing.T) {
		f, id, p := liveSwitchStart(t)
		mode := nowOf(p).Mode
		saved, _ := recordtest.Get(f.n.state, id)
		p.HoldTurn()
		queueConversationEdit(t, f.n, id, "acceptEdits", "")
		recordtest.Edit(f.n.state, id, dispatched)
		p.ReleaseTurn()
		f.n.settleConversationEdit(p)
		if check(t, f.n, id, saved.AppMode, true); nowOf(p).Mode != mode || strings.Contains(f.file("stdin.jsonl"), `"mode":"acceptEdits"`) {
			t.Fatalf("the process went from %q to %q", mode, nowOf(p).Mode)
		}
	})
	t.Run("codex bypass from plan", func(t *testing.T) {
		n, _, _, _ := codexModesFixture(t)
		recordtest.Edit(n.state, testThread, func(st *recordtest.Row) bool { st.AppMode = proto.ModePlan; return true })
		if _, _, kind, err := n.setModelAndModes(t.Context(), testThread, "", proto.ModeBypass, "", false, nil); err == nil {
			t.Fatalf("answered %q", kind)
		}
		check(t, n, testThread, proto.ModePlan, false)
	})
	t.Run("codex at once", func(t *testing.T) {
		n, _, _, f := codexTerminalFixture(t)
		recordtest.Edit(n.state, testThread, dispatched)
		probes := len(f.sent("thread/settings/update"))
		if err := n.setModes(t.Context(), testThread, proto.ModeBypass, ""); err == nil || len(f.sent("thread/settings/update")) != probes {
			t.Fatalf("Codex was asked for bypass: %v", err)
		}
		check(t, n, testThread, proto.ModeDefault, false)
	})
}

// conversationHolds turns on and off what else than its process holds a conversation, as codexapptest.EditWaits names it.
func conversationHolds(n *Node) map[string]func(on bool) {
	return map[string]func(bool){
		"card": func(on bool) {
			if on {
				n.setPendingInteractionSessions([]string{testThread})
			} else {
				n.setPendingInteractionSessions(nil)
			}
		},
		"recovery": func(on bool) {
			n.mu.Lock()
			defer n.mu.Unlock()
			if on {
				n.retried(testProc(agentexec.ProcessStart{ID: testThread, Agent: "codex"}))
			} else {
				n.recoveries().Drop(testThread)
			}
		},
		"hook": codexapptest.Lasting(func() func() { return n.hookFlights.enter(testThread) }),
		"live question": codexapptest.Lasting(func() func() {
			_, leave := n.activeAskTable().Enter(context.Background(), proto.Interaction{SessionID: testThread})
			return func() { leave() }
		}),
	}
}

// holdProcess has p do what codexapptest.EditWaits names, until end. p's input is a frameSink.
func holdProcess(t *testing.T, p *nodeassistant.Process, name string) (end func()) {
	switch name {
	case "busy":
		p.HoldTurn()
		return p.ReleaseTurn
	case "compaction": // its end was read, its result was not
		p.CompactionAsked("", time.Now())
		p.CompactedTo(nowOf(p).Context)
		return p.CompactionNotSent
	case "manual":
		p.CompactionAsked("", time.Now())
		return p.CompactionNotSent
	case "release": // only an idle process begins it; here its /compact did not reach the agent
		beginsIdleCompaction(t, p)
		p.CompactionNotSent()
		return func() { p.ResultRead(agentexec.TurnResult{Recovering: true}, nil, nil) } // of the /compact
	case "held message":
		id := holdsInput(t, p, true, agentexec.ProcessInput{})
		return func() { p.CommandLifecycle(id, "cancelled") }
	case "control":
		asked, done := make(chan struct{}), make(chan struct{})
		redirectFrames(p, func([]byte) error { close(asked); return nil })
		ctx, cancel := context.WithCancel(context.Background())
		go func() { defer close(done); _ = p.Control(ctx, map[string]any{"subtype": "mcp_status"}) }()
		<-asked
		redirectFrames(p, nil)
		return func() { cancel(); <-done }
	case "question":
		answer := pendingAsk(p.Codex(), "q")
		return func() {
			answer()
			waitClosely(t, 10*time.Second, "the question is answered", func() bool { _, _, asks, _ := p.Codex().Inventory(); return asks == 0 })
		}
	}
	t.Fatalf("no such hold: %s", name)
	return nil
}

// inRoutine has a process start with a routine's read-only tools.
func inRoutine(v *procNow) {
	v.CodexRoutine = "job"
	v.Model.Strict, v.Model.Source.Role, v.Model.Source.Routine = true, "routine", "job"
}

// Whatever else holds the conversation still defers the edit while the terminal is listed.
func TestConversationModesCodexTerminalAndWork(t *testing.T) {
	for _, name := range append(codexapptest.EditHolds(), "new process") {
		t.Run(name, func(t *testing.T) {
			var started []func(*procNow)
			if name == "new process" {
				started = append(started, inRoutine)
			}
			n, p, c, f := codexTerminalFixture(t, started...)
			endTurn := func() {
				codexEvent(t, c, "turn/completed", map[string]any{"threadId": testThread, "turn": map[string]string{"id": "active", "status": "completed"}})
				syncTasks(t.Context(), c.Process()) // the one the end of the turn asks for
			}
			release := func() {}
			if name != "turn" {
				endTurn()
			}
			switch on := conversationHolds(n)[name]; {
			case name == "turn":
				release = endTurn
			case name == "new process": // which would end the terminal
				release = func() {
					f.result("thread/backgroundTerminals/list", map[string]any{"data": []any{}})
					syncTasks(t.Context(), c.Process())
				}
			case on != nil:
				on(true)
				release = func() { on(false) }
			case name == "release": // the terminal starts after it
				terminal := f.result("thread/backgroundTerminals/list", map[string]any{"data": []any{}})
				syncTasks(t.Context(), p)
				release = holdProcess(t, p, name)
				f.result("thread/backgroundTerminals/list", terminal)
				if !syncTasks(t.Context(), p) || len(nowOf(p).Tasks) != 1 {
					t.Fatal("no terminal beside the compaction")
				}
			default:
				release = holdProcess(t, p, name)
			}
			probes := len(f.sent("thread/settings/update"))
			queueConversationEdit(t, n, testThread, proto.ModeBypass, "high")
			n.settleConversationEdit(p)
			if mode, effort, _ := n.assistantExec().PendingModes(testThread); mode != proto.ModeBypass || effort != "high" || len(f.sent("thread/settings/update")) != probes {
				t.Fatalf("applied under a hold: pending %q %q", mode, effort)
			}
			release()
			shortSettle(t, time.Nanosecond) // quiet for long enough
			n.roundSettled(p)
			if mode, effort, failed := n.assistantExec().PendingModes(testThread); mode+effort != "" || failed || len(f.sent("thread/settings/update")) != probes+1 {
				t.Fatalf("still pending once released: %q %q failed=%t", mode, effort, failed)
			}
		})
	}
}

// checkEditWaits has a conversation take steps and compares it with the model after each.
func checkEditWaits(t rapid.TB, tb *testing.T, w codexapptest.EditWaits, steps []string) {
	n := &Node{}
	holds := conversationHolds(n)
	for i, step := range append([]string{"mode:"}, steps...) {
		w.Step(step)
		if w.On("dead") {
			w.Step("-control") // the exit ends its wait for an answer
		}
		for name, hold := range holds {
			hold(w.On(name))
		}
		p, end := processDoing(tb, n, w)
		got := [3]bool{conversationRuntime{n, p, w.Mode, record.View{}}.EditBlocked(testThread), n.conversationEditBlocked(testThread, p), n.conversationEditBlocked(testThread, nil)}
		end()
		if want := [3]bool{w.Deferred(), w.Working(true), w.Working(false)}; got != want {
			t.Fatalf("after %q: edit deferred, working, working without its process = %v, want %v", steps[:i], got, want)
		}
	}
}

// processDoing is n's process for the conversation doing what w says, until end.
func processDoing(t *testing.T, n *Node, w codexapptest.EditWaits) (p *nodeassistant.Process, end func()) {
	start := procNow{ProcessStart: agentexec.ProcessStart{Agent: map[bool]string{true: "codex", false: "claude"}[w.Codex], Born: time.Now(), Stdin: &frameSink{WriteCloser: &stdinBuf{}}}}
	if w.On("new process") {
		inRoutine(&start)
	}
	p = start.proc()
	doing := []string{"release", "terminal", "compaction", "manual", "busy", "held message", "control"}
	if w.Codex {
		n.seat().Connects(p)
		nodeassistant.NewCodexConn(p, agentexec.CodexLink{}, nil)
		doing = append(doing, "turn", "question")
	}
	var ends []func()
	for _, name := range doing {
		switch {
		case !w.On(name):
		case name == "terminal":
			p.Observe(nodeassistant.NewTaskSnapshot(json.RawMessage(`[{"description":"find /tmp/stalled"}]`)), true, false)
		case name == "turn":
			p.Codex().SentNow("active")
		default:
			ends = append(ends, holdProcess(t, p, name))
		}
	}
	if w.On("dead") {
		alreadyEnded(p)
	}
	n.processes.Register(testThread, "", p)
	if w.On("replaced") {
		n.processes.Register(testThread, "", testProc(agentexec.ProcessStart{}))
	}
	return p, func() {
		for _, end := range ends {
			end()
		}
	}
}

// In any order of work, terminals, exits and modes, an edit waits exactly when the rule says so (#39558).
func TestConversationEditWaitsProperty(t *testing.T) {
	for name, w := range map[string]codexapptest.EditWaits{"codex": {Codex: true}, "claude": {}} {
		t.Run(name, func(t *testing.T) {
			for _, steps := range w.Examples() {
				checkEditWaits(t, t, w, steps)
			}
			steps := rapid.SliceOfN(rapid.SliceOf(rapid.SampledFrom(w.Steps())), 20, 40) // some 150 steps, in parts that shrink away
			rapid.Check(t, func(rt *rapid.T) { checkEditWaits(rt, t, w, slices.Concat(steps.Draw(rt, "steps")...)) })
		})
	}
}

// Claude Code's background tasks do wake it, and an edit may replace its process: they still defer the edit.
func TestConversationModesClaudeBackgroundTask(t *testing.T) {
	f, id, p := liveSwitchStart(t)
	feedAssistant(f.n, p, oneTaskLine)
	queueConversationEdit(t, f.n, id, proto.ModeBypass, "high")
	f.n.settleConversationEdit(p)
	if mode, effort, _ := f.n.assistantExec().PendingModes(id); mode != proto.ModeBypass || effort != "high" || f.proc(id) != p || !p.Alive() || f.starts() != 1 {
		t.Fatalf("applied over a background task: pending %q %q, starts %d", mode, effort, f.starts())
	}
}

func TestConversationEffortProcessEnvironment(t *testing.T) {
	testkit.CheckConversationEffortProcessEnvironment(t, assistantEffortEnv, fakeCLIAuthStatus, func(edit func(string) string) testkit.ClaudeStart {
		f := cliTestHome(t, func(t *testing.T, script string) { fakeClaudeHomeBash(t, edit(script)) })
		return testkit.ClaudeStart{
			Send: func(cwd, text, mode, effort string) (string, error) {
				return f.n.admitAssistant(t.Context(), assistantMessage{cwd: cwd, launcher: "claude", text: text, mode: mode, effort: effort}, cliExec())
			},
			Idle: func(id string) { f.idle(t, id) }, File: f.file,
		}
	})
}

func TestConversationModeResumeAndRestore(t *testing.T) {
	testkit.CheckConversationModeResumeAndRestore(t, liveClaude)
}

func TestConversationModeRefusedAtSettle(t *testing.T) {
	testkit.CheckConversationModeRefusedAtSettle(t, liveClaude)
}

func TestConversationFollowUpDoesNotChangeActiveExecution(t *testing.T) {
	testkit.CheckConversationFollowUpDoesNotChangeActiveExecution(t, liveClaude)
}
