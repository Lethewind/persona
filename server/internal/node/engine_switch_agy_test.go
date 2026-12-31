//go:build !node_shard || node_launcher

package node

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	mprobe "github.com/nwverse/persona/server/internal/node/machineops/probe"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/node/sessionexec/switchflow"
	"github.com/nwverse/persona/server/internal/proto"
)

// writeAgySwitchTranscript writes a native Antigravity transcript.jsonl under ~/.gemini/antigravity-cli/brain/<conv>.
func writeAgySwitchTranscript(t *testing.T, home, conv string, lines ...map[string]any) {
	t.Helper()
	dir := mkdir(t, filepath.Join(home, ".gemini", "antigravity-cli", "brain", conv, ".system_generated", "logs"))
	var b strings.Builder
	for _, line := range lines {
		raw, err := json.Marshal(line)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(raw)
		b.WriteByte('\n')
	}
	if err := os.WriteFile(filepath.Join(dir, "transcript.jsonl"), []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}

// agyTakesIt has the Antigravity in w1:p1, in conversation conv, go to work on what it is told.
func agyTakesIt(f *fakeHerdr, cwd, conv string) {
	f.reply("agent.prompt", map[string]any{})
	f.reply("agent.get", map[string]any{"agent": agyAgentRow(proto.StatusWorking, "w1:p1", "w1:t1", "w1", cwd, conv)})
}

func TestEngineSwitchClaudeToAgyOnNextMessage(t *testing.T) {
	n, f, _, cwd, _ := switchNode(t, proto.StatusIdle, longTurn)
	withAgyLauncher(t)
	agent := claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", cwd, "")
	agent["tokens"] = map[string]any{"persona_todo_ref": "todo-agy@m1/" + sidA, personaTabToken: sidA}
	f.reply("session.snapshot", snapshot(nil, nil, []any{agent}, nil))
	title := rowOf(t, n, sidA).Title

	mustNoErr(t, pick(t, n, map[string]any{"launcher": "agy", "model": "gemini-4-neon-high"}))
	ps := rowOf(t, n, sidA).PendingSwitchValue()
	if ps == nil || ps.Launcher != "agy" || ps.Agent != "agy" || ps.Model != "gemini-4-neon-high" {
		t.Fatalf("pending switch = %+v", ps)
	}

	quitsOn(f, "w1:p1", sidA, nil, shellPane("w1:p1", "w1:t1", "w1", cwd, sidA))
	cmds := agyComesUp(t, f, cwd, agySwitchConv, true)
	agyTakesIt(f, cwd, agySwitchConv)

	mustNoErr(t, tellTo(t, n, sidA, "continue on neon"))
	if len(cmds()) != 1 || !strings.Contains(cmds()[0], "agy --model gemini-4-neon-high") {
		t.Fatalf("typed commands = %v", cmds())
	}
	prompts := promptsTo(f)
	if len(prompts) != 1 {
		t.Fatalf("prompts = %d, want 1", len(prompts))
	}
	checkHandoffBlock(t, prompts[0], "claude", "agy", "gemini-4-neon-high", false, "continue on neon")

	agyPaneID := otherSession(host.Agent{Agent: agyAgent, PaneID: "w1:p1"})
	rows := listSessions(t, n)
	if findRow(rows, sidA) != nil {
		t.Fatalf("old Claude session %s should be hidden by modelswitch.JoinStretches", sidA)
	}
	got := findRow(rows, agyPaneID)
	if got == nil {
		t.Fatalf("new agy pane session %s not listed", agyPaneID)
	}
	if legs := got.EngineHistory(); len(legs) != 1 || legs[0].SessionID != sidA || legs[0].Agent != "claude" {
		t.Fatalf("EngineHistory = %+v, want claude leg %s", legs, sidA)
	}
	if got.Title != title {
		t.Fatalf("title = %q, want %q", got.Title, title)
	}
	if n.switching().Pending(sidA) != nil {
		t.Fatalf("old pending switch was not cleared")
	}
}

func TestEngineSwitchClaudePlanToAgyDoesNotEscalateBypass(t *testing.T) {
	n, f, _, cwd, _ := switchNode(t, proto.StatusIdle, longTurn)
	withAgyLauncher(t)
	n.noteModes(sidA, "plan", "")

	mustNoErr(t, pick(t, n, map[string]any{"launcher": "agy", "model": "gemini-4-neon-high"}))
	quitsOn(f, "w1:p1", sidA, nil, shellPane("w1:p1", "w1:t1", "w1", cwd, sidA))
	cmds := agyComesUp(t, f, cwd, agySwitchConv, true)
	agyTakesIt(f, cwd, agySwitchConv)

	mustNoErr(t, tellTo(t, n, sidA, "review only"))
	if len(cmds()) != 1 {
		t.Fatalf("typed commands = %v", cmds())
	}
	if strings.Contains(cmds()[0], "--dangerously-skip-permissions") {
		t.Fatalf("plan-mode Claude escalated to agy bypass: %s", cmds()[0])
	}
}

// An Antigravity start takes no read-only binding of its own: the mode the switch gives it is all that keeps a read-only
// task whose record says bypassPermissions from running there without asking.
func TestEngineSwitchReadonlyCodexToAgyDoesNotEscalateBypass(t *testing.T) {
	n, f, _, cwd, _ := codexSwitchNode(t)
	withAgyLauncher(t)
	recordtest.Edit(n.state, sidB, func(v *recordtest.Row) bool {
		v.AppMode, v.DispatchReadonly = proto.ModeBypass, true
		return true
	})
	n.state.QueueLauncher(sidB, &proto.PendingSwitch{Launcher: "agy", Agent: agyAgent, Model: "gemini-4-neon-high", At: time.Now()})
	quitsOn(f, "w1:p1", sidB, nil, shellPane("w1:p1", "w1:t1", "w1", cwd, sidB))
	cmds := agyComesUp(t, f, cwd, agySwitchConv, true)
	agyTakesIt(f, cwd, agySwitchConv)
	mustNoErr(t, tellTo(t, n, sidB, "audit only"))
	if got := cmds(); len(got) != 1 || strings.Contains(got[0], "--dangerously-skip-permissions") {
		t.Fatalf("a read-only task was started with %q", got)
	}
}

func TestEngineSwitchAgyToClaudeReadsTranscriptAndServesParkedItems(t *testing.T) {
	n, f, home, cwd, _ := switchNode(t, proto.StatusIdle, longTurn)
	withAgyLauncher(t)

	agyPaneID := otherSession(host.Agent{Agent: agyAgent, PaneID: "w1:p1"})
	now := time.Now().UTC().Truncate(time.Second)
	writeAgySwitchTranscript(t, home, agySwitchConv,
		map[string]any{
			"step_index": 0,
			"type":       "USER_INPUT",
			"source":     "USER_EXPLICIT",
			"status":     "DONE",
			"created_at": now.Add(-2 * time.Minute).Format(time.RFC3339),
			"content":    "fix the table border color",
		},
		map[string]any{
			"step_index": 1,
			"type":       "PLANNER_RESPONSE",
			"source":     "MODEL",
			"status":     "DONE",
			"created_at": now.Add(-1 * time.Minute).Format(time.RFC3339),
			"content":    "Updated border propagation in layout.ts.",
		},
	)
	recordtest.Put(n.state, agyPaneID, recordtest.Row{Launcher: "agy", Cwd: cwd, Model: "gemini-4-neon-high", StartedAt: now.Add(-3 * time.Minute)})
	f.reply("session.snapshot", snapshot(nil, nil, []any{agyAgentRow(proto.StatusIdle, "w1:p1", "w1:t1", "w1", cwd, agySwitchConv)}, nil))
	f.setScreens("w1:p1", "? for shortcuts\n", "? for shortcuts\n")
	listSessions(t, n)
	f.reset()

	if err := pickFor(t, n, agyPaneID, map[string]any{"launcher": "claude", "from": "agy", "model": "opus"}); err != nil {
		t.Fatal(err)
	}
	ps := n.switching().Pending(agyPaneID)
	if ps == nil || ps.Launcher != "claude" || ps.Agent != "claude" || ps.Model != "opus" {
		t.Fatalf("pending switch = %+v", ps)
	}

	quitsOn(f, "w1:p1", agyPaneID, nil, shellPane("w1:p1", "w1:t1", "w1", cwd, agyPaneID))
	claudeComesUp(t, f, cwd, func(typed string) bool { return strings.Contains(typed, "claude") })
	f.reply("agent.prompt", map[string]any{})

	mustNoErr(t, tellTo(t, n, agyPaneID, "finish with claude"))
	prompts := promptsTo(f)
	if len(prompts) != 1 {
		t.Fatalf("prompts = %d, want 1", len(prompts))
	}
	checkHandoffBlock(t, prompts[0], "agy", "claude", "opus", false, "finish with claude")
	if !strings.Contains(prompts[0], "fix the table border color") || !strings.Contains(prompts[0], "Updated border propagation in layout.ts.") {
		t.Fatalf("handoff did not carry agy transcript items:\n%s", prompts[0])
	}

	// Verify the new Claude row carries the durable agy-<uuid> leg in EngineHistory.
	rows := listSessions(t, n)
	var claudeRow *proto.Session
	for i := range rows {
		if rows[i].Agent == "claude" && rows[i].PaneID == "w1:p1" {
			claudeRow = &rows[i]
			break
		}
	}
	if claudeRow == nil {
		t.Fatalf("switched Claude session not listed in pane w1:p1")
	}
	wantLegID := agyAgent + "-" + agySwitchConv
	if legs := claudeRow.EngineHistory(); len(legs) != 1 || legs[0].SessionID != wantLegID || legs[0].Agent != agyAgent {
		t.Fatalf("EngineHistory = %+v, want leg %s", legs, wantLegID)
	}

	// Verify session.items for parked agy-<uuid> reads directly from disk even without a companion runtime.
	res, err := request(t, n, "session.items", map[string]any{"session_id": wantLegID})
	if err != nil {
		t.Fatalf("session.items(%s): %v", wantLegID, err)
	}
	raw, _ := json.Marshal(res)
	if !strings.Contains(string(raw), "Updated border propagation in layout.ts.") {
		t.Fatalf("parked agy session.items missing content: %s", raw)
	}
}

func TestEngineSwitchBackToParkedAgyResumesConversationWithDelta(t *testing.T) {
	n, f, cwd, _ := backToAgy(t)
	quitsOn(f, "w1:p1", sidA, nil, shellPane("w1:p1", "w1:t1", "w1", cwd, sidA))
	cmds := agyComesUp(t, f, cwd, agySwitchConv, true)
	agyTakesIt(f, cwd, agySwitchConv)

	mustNoErr(t, tellTo(t, n, sidA, "back to agy"))
	if len(cmds()) != 1 || !strings.Contains(cmds()[0], "--conversation "+agySwitchConv) {
		t.Fatalf("expected --conversation %s in %v", agySwitchConv, cmds())
	}
	prompts := promptsTo(f)
	if len(prompts) != 1 {
		t.Fatalf("prompts = %d, want 1", len(prompts))
	}
	checkHandoffBlock(t, prompts[0], "claude", "agy", "gemini-4-neon-high", true, "back to agy")
	if strings.Contains(prompts[0], "initial agy turn") {
		t.Fatalf("the resumed conversation is handed its own turns again:\n%s", prompts[0])
	}
}

func TestEngineSwitchAgyFailureRollsBackToClaude(t *testing.T) {
	n, f, _, cwd, _ := switchNode(t, proto.StatusIdle, longTurn)
	withAgyLauncher(t)
	withStop(t, 1, time.Millisecond)

	mustNoErr(t, pick(t, n, map[string]any{"launcher": "agy", "model": "gemini-4-neon-high"}))
	quitsOn(f, "w1:p1", sidA, nil, shellPane("w1:p1", "w1:t1", "w1", cwd, sidA))
	// Make agy start fail fast by returning a missing executable message on screen / never coming up while Claude comes back.
	f.after(func(c herdrCall) {
		if c.Method == "pane.send_input" && str(c.Params["pane_id"]) == "w1:p1" && strings.Contains(str(c.Params["text"]), "HERDR_AGENT=agy") {
			f.setScreen("w1:p1", "CLI error: authentication required\n$ ")
		}
	})
	claudeComesUp(t, f, cwd, func(typed string) bool { return strings.Contains(typed, "--resume "+sidA) })

	err := tellTo(t, n, sidA, "should fail and roll back")
	if code, _ := refusalOf(t, err); code != proto.CodeSwitchFailed {
		t.Fatalf("err = %v, want %s", err, proto.CodeSwitchFailed)
	}
	if n.switching().Pending(sidA) != nil {
		t.Fatalf("failed switch was not dropped")
	}
	if len(promptsTo(f)) != 0 {
		t.Fatalf("message should not be typed on failed switch: %v", promptsTo(f))
	}
}

func findRow(rows []proto.Session, id string) *proto.Session {
	for i := range rows {
		if rows[i].SessionID == id {
			return &rows[i]
		}
	}
	return nil
}

// Switching back to Antigravity on remote agents never resumes this computer's parked agy conversation: the remote
// pane starts fresh with `agy --remote-agent`, and the whole conversation is handed over.
func TestEngineSwitchToRemoteAgyDoesNotResumeLocalConversation(t *testing.T) {
	n, f, home, cwd, _ := switchNode(t, proto.StatusIdle, longTurn)
	withAgyLauncher(t)
	rows := append(mprobe.DefaultDiscovery.List(), builtinAgyRemoteRow())
	tkSetDiscoveryList(rows)

	until := time.Now().Add(-30 * time.Minute).UTC().Truncate(time.Second)
	writeAgySwitchTranscript(t, home, agySwitchConv,
		map[string]any{
			"step_index": 0,
			"type":       "USER_INPUT",
			"source":     "USER_EXPLICIT",
			"status":     "DONE",
			"created_at": until.Add(-5 * time.Minute).Format(time.RFC3339),
			"content":    "initial agy turn",
		},
	)
	parkedID := agyAgent + "-" + agySwitchConv
	recordtest.Put(n.state, parkedID, recordtest.Row{Launcher: "agy", Cwd: cwd, StartedAt: until.Add(-5 * time.Minute)})
	n.state.TransferEngineHistory(sidA, []proto.EngineLeg{{SessionID: parkedID, Agent: agyAgent, Until: until}})

	mustNoErr(t, pick(t, n, map[string]any{"launcher": agyRemoteCLILauncher, "model": "gemini-4-neon-high"}))
	quitsOn(f, "w1:p1", sidA, nil, shellPane("w1:p1", "w1:t1", "w1", cwd, sidA))
	cmds := agyComesUp(t, f, cwd, "", true)
	agyTakesIt(f, cwd, "")

	_ = tellTo(t, n, sidA, "on remote agents")
	got := cmds()
	if len(got) != 1 || !strings.Contains(got[0], "agy --remote-agent") || strings.Contains(got[0], "--conversation") {
		t.Fatalf("remote switch typed %v, want a fresh `agy --remote-agent` start", got)
	}
}

func TestAgyParkedAndQuitStillOpenUseExtraAccountRoot(t *testing.T) {
	n, _ := testNode(t)
	defaultRoot := t.TempDir()
	extraRoot := t.TempDir()
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", defaultRoot)
	n.agyRoots.mu.Lock()
	n.agyRoots.extra = []string{extraRoot}
	n.agyRoots.mu.Unlock()

	cwd := t.TempDir()
	const conv = "bbbb1111-2222-4333-8444-555566667777"
	agyTestFile(t, extraRoot, conv, `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"extra account parked"}`+"\n")

	wantLock := filepath.Join(extraRoot, "presence", conv+".lock")
	held := false
	withAgyOpen(t, func(path string) bool { return held && path == wantLock })

	c, plan := agyCLI{plainCLI{n}}, &switchflow.Plan{}
	recordtest.Put(n.state, agyAgent+"-"+conv, recordtest.Row{Launcher: agyAgent, Cwd: cwd})
	gotCwd, _, why := c.Parked(t.Context(), plan, agyAgent+"-"+conv)
	if why != "" || gotCwd != cwd {
		t.Fatalf("parked(extra root, unlocked) = (%q, %q), want (%q, \"\")", gotCwd, why, cwd)
	}
	if err := c.StillOpen(agyAgent + "-" + conv); err != nil {
		t.Fatalf("stillOpen(extra root, unlocked) = %v, want nil", err)
	}

	held = true
	if _, _, why := c.Parked(t.Context(), plan, agyAgent+"-"+conv); why != "an Antigravity process has it open" {
		t.Fatalf("parked(extra root, locked) why = %q, want open refusal", why)
	}
	if err := c.StillOpen(agyAgent + "-" + conv); err == nil {
		t.Fatal("stillOpen(extra root, locked) = nil, want open-conversation error")
	}
}

// withAgyOpen has a process hold the lock file of each conversation held says.
func withAgyOpen(t *testing.T, held func(path string) bool) {
	t.Helper()
	probe := agyPresenceLockProbe
	t.Cleanup(func() { agyPresenceLockProbe = probe })
	agyPresenceLockProbe = func(path string) agyLockState {
		if held(path) {
			return agyLockHeld
		}
		return agyLockMissing
	}
}

// backToAgy is a Claude Code session whose conversation ran in Antigravity before, in the pane its row and its record
// went by then, with a switch back waiting.
func backToAgy(t *testing.T) (n *Node, f *fakeHerdr, cwd, row string) {
	t.Helper()
	n, f, home, cwd, _ := switchNode(t, proto.StatusIdle, longTurn)
	withAgyLauncher(t)
	until := time.Now().Add(-30 * time.Minute).UTC().Truncate(time.Second)
	writeAgySwitchTranscript(t, home, agySwitchConv, map[string]any{"step_index": 0, "type": "USER_INPUT", "source": "USER_EXPLICIT", "status": "DONE",
		"created_at": until.Add(-5 * time.Minute).Format(time.RFC3339), "content": "initial agy turn"})
	parked := agyAgent + "-" + agySwitchConv
	row = otherSession(host.Agent{Agent: agyAgent, PaneID: "w1:p1"})
	recordtest.Put(n.state, parked, recordtest.Row{Launcher: agyAgent, Cwd: cwd, StartedAt: until.Add(-5 * time.Minute)})
	recordtest.Put(n.state, row, recordtest.Row{Launcher: agyAgent, Cwd: cwd, Model: "the model before", StartedAt: until.Add(-5 * time.Minute)})
	n.state.TransferEngineHistory(sidA, []proto.EngineLeg{{SessionID: parked, Agent: agyAgent, Until: until}})
	mustNoErr(t, pick(t, n, map[string]any{"launcher": "agy", "model": "gemini-4-neon-high"}))
	return n, f, cwd, row
}

// The text was pasted into the Antigravity a switch started and its answer lost: the message may be in, so nothing more
// is pressed or typed, and the conversation goes on in the session that has it. A host that says it typed nothing sends
// the agent back.
func TestEngineSwitchToAgyStopsWhenTheFirstMessageIsUnconfirmed(t *testing.T) {
	for _, c := range []struct {
		name  string
		fails herdrFail
		sure  bool
	}{
		{"lost", herdrFail{Code: "server_error", Message: "the connection went away"}, false},
		{"refused", herdrFail{Code: "agent_not_ready", Message: "not ready"}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			withStop(t, 1, time.Millisecond)
			n, f, cwd, row := backToAgy(t)
			quitsOn(f, "w1:p1", sidA, nil, shellPane("w1:p1", "w1:t1", "w1", cwd, sidA))
			cmds := agyComesUp(t, f, cwd, agySwitchConv, true)
			f.handle("agent.prompt", func(map[string]any) any { return c.fails })
			claudeComesUp(t, f, cwd, func(typed string) bool { return strings.Contains(typed, "--resume "+sidA) })
			err := tellTo(t, n, sidA, "back to agy")
			st, _ := recordtest.Get(n.state, row)
			if c.sure {
				if code, _ := refusalOf(t, err); code != proto.CodeSwitchFailed {
					t.Fatalf("err = %v, want %s", err, proto.CodeSwitchFailed)
				}
				if st.EngineHistory != nil || st.Model != "the model before" {
					t.Errorf("the pane's earlier record is not back: %+v", st)
				}
				return
			}
			if code, data := refusalOf(t, err); code != "" || data["delivered"] != deliveredUnknown {
				t.Fatalf("answered %q %v (%v), want delivered unknown", code, data, err)
			}
			if got := cmds(); len(got) != 1 || !strings.Contains(got[0], "--conversation "+agySwitchConv) || len(promptsTo(f)) != 1 {
				t.Fatalf("typed %q, %d prompts", got, len(promptsTo(f)))
			}
			trace := strings.Join(f.trace("pane.send_keys", "pane.send_input"), "\n")
			if i := strings.Index(trace, "HERDR_AGENT=agy"); i < 0 || strings.Contains(trace[i:], "pane.send_keys") {
				t.Errorf("keys were pressed after the start:\n%s", trace)
			}
			if len(st.EngineHistory) != 2 || st.EngineHistory[1].SessionID != sidA || st.PendingSwitch != nil {
				t.Errorf("the session that may have the message has %+v", st)
			}
			if old, _ := recordtest.Get(n.state, sidA); old.EngineHistory != nil || old.PendingSwitch != nil {
				t.Errorf("the session left has %+v", old)
			}
		})
	}
}

// Another process opens the earlier Antigravity conversation while the agent quits. Its rows go by their panes, so only
// the conversation tells: a fresh one takes the switch.
func TestEngineSwitchLeavesAnAgyConversationOpenedMeanwhile(t *testing.T) {
	n, f, cwd, _ := backToAgy(t)
	var held atomic.Bool
	withAgyOpen(t, func(path string) bool { return held.Load() && strings.Contains(path, agySwitchConv) })
	quitsOn(f, "w1:p1", sidA, nil, shellPane("w1:p1", "w1:t1", "w1", cwd, sidA), func() { held.Store(true) })
	cmds := agyComesUp(t, f, cwd, "bbbbbbbb-bbbb-4ccc-8ddd-eeeeeeee0002", true)
	agyTakesIt(f, cwd, "bbbbbbbb-bbbb-4ccc-8ddd-eeeeeeee0002")
	mustNoErr(t, tellTo(t, n, sidA, "back to agy"))
	if got := cmds(); len(got) != 1 || strings.Contains(got[0], "--conversation") {
		t.Fatalf("typed %q, want one fresh start", got)
	}
}

// An Antigravity that left its pane may still have the conversation open: its row went by the pane, which names no agent
// then, so it is asked of the conversation noted before the quit.
func TestAgyStillOpenOnceItsPaneIsEmpty(t *testing.T) {
	n, f, home, cwd, _ := switchNode(t, proto.StatusIdle, longTurn)
	row := otherSession(host.Agent{Agent: agyAgent, PaneID: "w1:p1"})
	writeAgySwitchTranscript(t, home, agySwitchConv, map[string]any{"step_index": 0, "type": "USER_INPUT", "source": "USER_EXPLICIT", "status": "DONE", "content": "hi"})
	recordtest.Put(n.state, row, recordtest.Row{Pane: "w1:p1", Launcher: agyAgent, Cwd: cwd})
	f.reply("session.snapshot", snapshot(nil, nil, []any{agyAgentRow(proto.StatusIdle, "w1:p1", "w1:t1", "w1", cwd, agySwitchConv)}, nil))
	listSessions(t, n)
	c := agyCLI{plainCLI{n}}
	leg, _ := c.Departure(row, "w1:p1")
	f.reply("session.snapshot", snapshot(nil, nil, nil, nil))
	mustNoErr(t, n.refreshHosts(t.Context()))
	open := true
	withAgyOpen(t, func(path string) bool { return open && strings.Contains(path, agySwitchConv) })
	if err := c.StillOpen(leg); err == nil {
		t.Errorf("%s counts as closed while a process holds it", leg)
	}
	open = false
	mustNoErr(t, c.StillOpen(leg))
}
