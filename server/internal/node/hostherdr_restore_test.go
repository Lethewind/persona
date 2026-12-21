package node

import (
	"context"
	"errors"
	"maps"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

func failedHerdrRestore(f *fakeHerdr, home string) {
	ghost := claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", filepath.Join(home, "removed")+" (deleted)", "")
	broken := maps.Clone(ghost)
	broken["restore_error"] = "Saved directory is unavailable."
	broken["tokens"] = map[string]string{personaTabToken: sidA}
	live := claudeAgent(sidB, proto.StatusIdle, "w1:p2", "w1:t1", "w1", home, "")
	f.reply("agent.list", map[string]any{"agents": []any{ghost, live}})
	f.reply("pane.list", map[string]any{"panes": []any{broken, live}})
	f.handle("agent.get", func(p map[string]any) any {
		if p["target"] == "w1:p1" {
			return map[string]any{"agent": ghost}
		}
		return map[string]any{"agent": live}
	})
	f.handle("pane.get", func(p map[string]any) any {
		if p["pane_id"] == "w1:p1" {
			return map[string]any{"pane": broken}
		}
		return map[string]any{"pane": live}
	})
	f.reply("session.snapshot", snapshot(nil, nil, []any{ghost, live}, []any{broken, live}))
}

func writeHerdrRestoreTranscript(t *testing.T, home string) {
	t.Helper()
	now := time.Now()
	stamp := now.UTC().Format(time.RFC3339Nano)
	writeTranscript(t, home, home, sidA, now,
		`{"type":"custom-title","customTitle":"Sample task","sessionId":"`+sidA+`"}`,
		`{"type":"user","uuid":"u1","timestamp":"`+stamp+`","cwd":"`+home+`","message":{"role":"user","content":"first message"}}`,
		`{"type":"assistant","uuid":"a1","parentUuid":"u1","timestamp":"`+stamp+`","message":{"role":"assistant","content":[{"type":"text","text":"Done."}]}}`,
		`{"type":"system","subtype":"turn_duration","uuid":"d1","parentUuid":"a1","timestamp":"`+stamp+`","durationMs":100}`,
		strings.Repeat(" ", 2048))
}

func TestHerdrRestoreFailureLeavesSessionOffline(t *testing.T) {
	n, f, home := herdrNode(t)
	writeHerdrRestoreTranscript(t, home)
	seedAgents(t, n, f, claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", home, ""))
	failedHerdrRestore(f, home)
	h := n.hosts.Get(host.Herdr)
	layout, err := h.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(layout.Agents) != 1 || layout.Agents[0].SessionID() != sidB {
		t.Fatalf("snapshot live agents = %+v", layout.Agents)
	}
	if len(layout.Panes) != 2 || layout.Panes[0].PaneID != "w1:p1" || layout.Panes[0].Agent != "" ||
		layout.Panes[0].AgentStatus != "" || layout.Panes[0].SessionID() != "" || len(layout.Panes[0].Tokens) != 0 {
		t.Fatalf("snapshot did not preserve the saved pane without agent metadata: %+v", layout.Panes)
	}
	rows := byID(listSessions(t, n))
	if a := rows[sidA]; a.Status != proto.StatusOffline || a.PaneID != "" || (a.Capabilities != nil && a.Capabilities.Send) {
		t.Fatalf("restored session = %+v, want offline without a sendable pane", a)
	}
	if b := rows[sidB]; b.Status != proto.StatusIdle || b.PaneID != "w1:p2" {
		t.Fatalf("healthy session = %+v", b)
	}
	if _, ok := n.agent(sidA); ok {
		t.Fatal("failed pane remains in live placement")
	}
	if _, ok := n.keptPane(sidA); ok {
		t.Fatal("failed pane can be reused as a shell")
	}
	_, err = request(t, n, "session.send", map[string]any{"session_id": sidA, "text": "continue"})
	if code, _ := refusalOf(t, err); code != agentStopped {
		t.Fatalf("send = %v, want stopped refusal", err)
	}
	if got := f.trace("agent.prompt", "pane.send_text", "pane.send_keys"); len(got) != 0 {
		t.Fatalf("send reached the saved pane: %v", got)
	}
}

func TestHerdrAgentQueriesCheckPaneRestoreError(t *testing.T) {
	n, f, home := herdrNode(t)
	failedHerdrRestore(f, home)
	h := n.hosts.Get(host.Herdr)
	ctx := context.Background()

	agents, err := h.Agents(ctx)
	if err != nil || len(agents) != 1 || agents[0].SessionID() != sidB {
		t.Fatalf("agent list = %+v, %v", agents, err)
	}
	if a, err := h.Agent(ctx, host.ParsePane("w1:p1")); a != nil || !errors.Is(err, errTerminalFinished) {
		t.Fatalf("broken agent lookup = %+v, %v", a, err)
	}
	if a, err := h.Agent(ctx, host.ParsePane("w1:p2")); err != nil || a == nil || a.SessionID() != sidB {
		t.Fatalf("healthy agent lookup = %+v, %v", a, err)
	}

	f.reply("session.snapshot", herdrFail{Code: "internal", Message: "snapshot unavailable"})
	rows := byID(listSessions(t, n))
	if a := rows[sidA]; a.PaneID != "" || a.Status == proto.StatusIdle || rows[sidB].PaneID != "w1:p2" {
		t.Fatalf("fallback published the broken agent or lost the healthy one: %+v", rows)
	}
}

func TestHerdrAgentSessionWithoutAgentChecksPaneRestoreError(t *testing.T) {
	n, f, home := herdrNode(t)
	ghost := claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", home, "")
	delete(ghost, "agent")
	f.reply("agent.get", map[string]any{"agent": ghost})
	broken := maps.Clone(ghost)
	broken["restore_error"] = "Saved directory is unavailable."
	f.reply("pane.get", map[string]any{"pane": broken})
	h := n.hosts.Get(host.Herdr)
	if a, err := h.Agent(t.Context(), host.ParsePane("w1:p1")); a != nil || !errors.Is(err, errTerminalFinished) {
		t.Fatalf("agent lookup = %+v, %v, want a finished terminal", a, err)
	}
}

func TestHerdrAgentListChecksIndividualPanesWhenPaneListIsTruncated(t *testing.T) {
	n, f, home := herdrNode(t)
	failedHerdrRestore(f, home)
	f.limitReplies(8192)
	f.reply("pane.list", map[string]any{"panes": []any{map[string]any{"padding": strings.Repeat("x", 9000)}}})
	agents, err := n.hosts.Get(host.Herdr).Agents(context.Background())
	if err != nil || len(agents) != 1 || agents[0].SessionID() != sidB {
		t.Fatalf("truncated pane list fallback = %+v, %v", agents, err)
	}
}

func TestHerdrSendRefreshesWhenPaneDisappears(t *testing.T) {
	for _, tc := range []struct {
		name          string
		missingAt     string
		failedRestore bool
	}{
		{name: "restore failure", missingAt: "pane.read", failedRestore: true},
		{name: "pane.read", missingAt: "pane.read"},
		{name: "agent.prompt", missingAt: "agent.prompt"},
		{name: "pane.process_info", missingAt: "pane.process_info"},
		{name: "pane.send_text", missingAt: "pane.send_text"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, f, home := herdrNode(t)
			writeHerdrRestoreTranscript(t, home)
			seedAgents(t, n, f, claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", home, ""))
			if tc.failedRestore {
				failedHerdrRestore(f, home)
			} else {
				f.reply("session.snapshot", snapshot(nil, nil, nil, nil))
			}
			f.reply("agent.prompt", herdrFail{Code: "agent_not_found"})
			f.reply("pane.process_info", foreground([2]string{"claude", "claude"}))
			f.reply(tc.missingAt, herdrFail{Code: "pane_not_found", Message: "pane not found"})

			_, err := request(t, n, "session.send", map[string]any{"session_id": sidA, "text": "continue"})
			code, data := refusalOf(t, err)
			if code != notDelivered || data["reason"] != "terminal_finished" || data["delivered"] != "none" {
				t.Fatalf("send = %v, data = %v", err, data)
			}
			if got := f.trace("pane.send_keys"); len(got) != 0 {
				t.Fatalf("pressed keys after the pane was gone: %v", got)
			}
			if tc.missingAt == "pane.read" && len(f.trace("agent.prompt")) != 0 {
				t.Fatal("prompted after the screen read reported a missing pane")
			}
			if tc.missingAt == "agent.prompt" && len(f.trace("pane.process_info")) != 0 {
				t.Fatal("a missing pane triggered the unrecognized-agent fallback")
			}
			wantPasteAttempts := 0
			if tc.missingAt == "pane.send_text" {
				wantPasteAttempts = 1
			}
			if got := f.trace("pane.send_text"); len(got) != wantPasteAttempts {
				t.Fatalf("paste attempts = %v, want %d", got, wantPasteAttempts)
			}
			if a := byID(cachedSessions(n))[sidA]; a.Status != proto.StatusOffline || a.PaneID != "" {
				t.Fatalf("cached session after send = %+v, want offline without a pane", a)
			}
		})
	}
}

func TestHerdrSendEvictsPaneAfterCodexFallbackPaste(t *testing.T) {
	for _, missingAt := range []string{"pane.read", "pane.send_keys"} {
		t.Run(missingAt, func(t *testing.T) {
			n, f, rollout := codexNode(t, proto.StatusBlocked)
			codex := agentOf("codex", cxID, proto.StatusBlocked, cxPane, "w1:t1", "w1", filepath.Dir(rollout), "")
			f.reply("session.snapshot", snapshot(nil, nil, []any{codex}, []any{codex}))
			bindPane(n, cxPane, cxID)
			listSessions(t, n)
			if a, ok := n.agent(cxID); !ok || a.PaneID != cxPane || !n.hasPane(cxPane) {
				t.Fatalf("initial Codex placement = %+v, %v", a, ok)
			}

			const prompt = "continue"
			missing := herdrFail{Code: "pane_not_found"}
			f.setScreen(cxPane, cxEmpty)
			f.reply("agent.prompt", herdrFail{Code: "agent_blocked"})
			f.handle("pane.send_text", func(map[string]any) any {
				f.setScreen(cxPane, cxBox(prompt))
				f.reply(missingAt, missing)
				return map[string]any{}
			})

			_, err := request(t, n, "session.send", map[string]any{"session_id": cxID, "text": prompt})
			if _, data := refusalOf(t, err); data["delivered"] != "unknown" {
				t.Fatalf("send = %v, data = %v, want unknown delivery", err, data)
			}
			want := []string{
				call("agent.prompt", map[string]any{"target": cxPane, "text": prompt}),
				call("pane.send_text", map[string]any{"pane_id": cxPane, "text": pasteStart + prompt + pasteEnd}),
			}
			if missingAt == "pane.send_keys" {
				want = append(want, call("pane.send_keys", map[string]any{"pane_id": cxPane, "keys": []string{"enter"}}))
			}
			assertTrace(t, f.trace("agent.prompt", "pane.send_text", "pane.send_keys"), want)
			n.mu.Lock()
			bound := n.panes[cxPane]
			n.mu.Unlock()
			if _, ok := n.agent(cxID); ok || n.hasPane(cxPane) || bound != "" {
				t.Fatal("send left the missing Codex pane visible or bound")
			}
		})
	}
}

func TestHerdrSendEvictsMissingPaneFromBusyNamedSession(t *testing.T) {
	n, f, home := herdrNode(t)
	h, fs := namedHerdr(t, f)
	n.hosts = host.NewRegistry(h)
	n.resetSignals()
	writeHerdrRestoreTranscript(t, home)
	dead := claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", home, "")
	sibling := claudeAgent(sidB, proto.StatusIdle, "w1:p2", "w1:t1", "w1", home, "")
	other := claudeAgent(sidC, proto.StatusIdle, "w1:p1", "w1:t1", "w1", home, "")
	fs.build.reply("session.snapshot", snapshot(nil, nil, []any{dead, sibling}, []any{dead, sibling}))
	fs.review.reply("session.snapshot", snapshot(nil, nil, []any{other}, []any{other}))
	listSessions(t, n)
	if a, ok := n.agent(sidA); !ok || a.PaneID != "@build:w1:p1" {
		t.Fatalf("initial named placement = %+v, %v", a, ok)
	}
	build := h.NamedSessions().Lookup(t.Context(), "build")
	build.Busy.Store(true)
	t.Cleanup(func() { build.Busy.Store(false) })
	fs.build.reply("pane.read", herdrFail{Code: "pane_not_found"})
	fs.review.reset()

	_, err := request(t, n, "session.send", map[string]any{"session_id": sidA, "text": "continue"})
	if code, _ := refusalOf(t, err); code != notDelivered {
		t.Fatalf("send = %v, want not delivered", err)
	}
	if got := fs.review.trace("session.snapshot"); len(got) != 0 {
		t.Fatalf("send synchronously refreshed an unrelated session: %v", got)
	}
	if !n.events.Drained() {
		t.Fatal("send did not queue an asynchronous Herdr refresh")
	}
	checkPlacement := func() {
		t.Helper()
		if _, ok := n.agent(sidA); ok || n.hasPane("@build:w1:p1") {
			t.Error("missing pane is still visible")
		}
		if a, ok := n.agent(sidB); !ok || a.PaneID != "@build:w1:p2" || !n.hasPane(a.PaneID) {
			t.Errorf("sibling pane was lost: %+v", a)
		}
		if a, ok := n.agent(sidC); !ok || a.PaneID != "@review:w1:p1" || !n.hasPane(a.PaneID) {
			t.Errorf("same bare pane ID in the other session was lost: %+v", a)
		}
	}
	checkPlacement()
	// The named server is still busy, so the refresh must use the pruned cached layout.
	if err := n.refreshHosts(t.Context(), h); err != nil {
		t.Fatal(err)
	}
	checkPlacement()
}

func TestHerdrPaneEvictionPreservesMigratedBinding(t *testing.T) {
	n, _ := testNode(t)
	old := host.Agent{Agent: "claude", PaneID: "@build:w1:p1", AgentSession: &host.AgentSession{Kind: "id", Value: sidA}}
	moved := old
	moved.PaneID = "@build:w1:p2"
	previous := &host.Layout{Agents: []host.Agent{old, moved}, Panes: []host.Agent{old, moved},
		PaneIndex: map[string]int{old.PaneID: 0, moved.PaneID: 1}}
	build := &herdrSession{Layout: previous}
	named := &herdrSessions{Sessions: map[string]*herdrSession{"build": build}}
	n.hosts = host.NewRegistry(newTestHerdrHostNamed(nil, named))
	n.agents[sidA] = moved
	n.agentsGen = 1
	n.panes = map[string]string{old.PaneID: sidA, moved.PaneID: sidA}
	n.hostAgents = map[string][]host.Agent{host.Herdr: previous.Agents}
	n.layouts = map[string]layout{host.Herdr: {panes: previous.Panes, paneIndex: previous.PaneIndex}}

	n.refreshFinishedHerdrPane(old.PaneID)
	if a, ok := n.agent(sidA); !ok || a.PaneID != moved.PaneID || n.panes[moved.PaneID] != sidA {
		t.Fatalf("eviction lost the migrated binding: %+v", a)
	}
	if n.hasPane(old.PaneID) || !n.hasPane(moved.PaneID) || n.panes[old.PaneID] != "" {
		t.Fatal("eviction did not remove just the old pane")
	}
	cached, ok := build.LastLayout()
	if !ok || len(cached.Agents) != 1 || cached.Agents[0].PaneID != moved.PaneID || len(cached.PaneIndex) != 1 {
		t.Fatalf("named session cached layout = %+v, want only the new pane", cached)
	}
	if committed, _ := n.setAgentsAtGen([]host.Agent{old}, 0, 1, nil); committed {
		t.Fatal("a merge begun before eviction replaced the migrated binding")
	}
}

func TestHerdrSendConfirmsPromptEchoWhenPaneDisappears(t *testing.T) {
	for _, tc := range []struct {
		name string
		echo bool
	}{
		{name: "without transcript echo"},
		{name: "with transcript echo", echo: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, f, home := herdrNode(t)
			withSubmitGrace(t, 0)
			withSubmitWindow(t, time.Second, 20*time.Millisecond)
			writeHerdrRestoreTranscript(t, home)
			seedAgents(t, n, f, claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", home, ""))
			const text = "continue"
			f.handle("agent.prompt", func(map[string]any) any {
				if tc.echo {
					appendTranscript(t, home, home, sidA, promptLine(home, text, 0))
				}
				f.reply("pane.read", herdrFail{Code: "pane_not_found"})
				return map[string]any{}
			})

			out, err := request(t, n, "session.send", map[string]any{"session_id": sidA, "text": text})
			if tc.echo {
				if err != nil || out["ok"] != true {
					t.Fatalf("echoed send = %v, %v, want success", out, err)
				}
			} else if _, data := refusalOf(t, err); data["delivered"] != "unknown" {
				t.Fatalf("unconfirmed send = %v, data = %v", err, data)
			}
			if trace := f.trace("agent.prompt", "pane.send_text", "pane.send_keys"); len(trace) != 1 {
				t.Fatalf("expected only the original prompt: %v", trace)
			}
			if _, ok := n.agent(sidA); ok {
				t.Fatal("confirmation left the missing pane bound")
			}
		})
	}
}

func TestHerdrPromptDoesNotClaimNothingTypedAfterPaste(t *testing.T) {
	n, f, _ := herdrNode(t)
	f.reply("agent.prompt", herdrFail{Code: "agent_not_found"})
	f.reply("pane.process_info", foreground([2]string{"claude", "claude"}))
	f.reply("pane.send_keys", herdrFail{Code: "pane_not_found"})
	err := n.prompt(context.Background(), "w1:p1", "continue")
	if !errors.Is(err, errTerminalFinished) || errors.Is(err, host.ErrNotDelivered) || len(f.trace("pane.send_text")) != 1 {
		t.Fatalf("prompt = %v, want uncertainty after a successful paste", err)
	}
}
