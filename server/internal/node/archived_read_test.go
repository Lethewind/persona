package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCodexRemoteThreadArchivedClearsUnreadAndHidesSession(t *testing.T) {
	n := remoteTestNode(t)
	home := n.codexHome()
	_, c := connectRemoteFixture(t, n, home, "one", remoteRaw)

	// Thread initially listed as StatusDone (unread) on the app-server.
	rows := n.codexSessions(map[string]bool{})
	if len(rows) != 1 || rows[0].SourceThreadID != remoteRaw || rows[0].Status != proto.StatusDone {
		t.Fatalf("before thread/archived: %+v", rows)
	}

	// Downstream app-server archives the thread: status settles to idle and thread leaves active codexSessions.
	params, _ := json.Marshal(map[string]any{"threadId": remoteRaw})
	c.message(agentexec.CodexMessage{Method: "thread/archived", Params: params})
	c.mu.Lock()
	th := c.threads[remoteRaw]
	c.mu.Unlock()
	if !th.archived || th.status != proto.StatusIdle {
		t.Fatalf("after thread/archived: archived=%v status=%q, want true / %q", th.archived, th.status, proto.StatusIdle)
	}
	if rows := n.codexSessions(map[string]bool{}); len(rows) != 0 {
		t.Fatalf("archived app-server thread stayed listed: %+v", rows)
	}

	// Unarchiving clears the archived marker and restores listing.
	c.message(agentexec.CodexMessage{Method: "thread/unarchived", Params: params})
	if rows := n.codexSessions(map[string]bool{}); len(rows) != 1 || rows[0].SourceThreadID != remoteRaw {
		t.Fatalf("after thread/unarchived: %+v", rows)
	}
}

func TestCodexSQLiteArchivedHidesSessionAndMarksLivePaneIdle(t *testing.T) {
	noFakeCodexBus(t)
	n, _, _ := herdrNode(t)
	n.codices = newCodexRegistry()
	n.codices.scan = func() []codexProcess { return nil }
	n.codices.checked = func() ([]codexProcess, bool) { return nil, true }
	fixtureCodexIndex(n.codices)
	home := n.codexHome()
	project := t.TempDir()
	now := time.Now().Truncate(time.Millisecond)

	// Write both an active control thread (appOld) and an archived thread (appArchived) whose rollout is still under sessions/.
	writeAppRollout(t, home, appOld, project, now)
	writeAppRollout(t, home, appArchived, project, now)
	writeCodexApp(t, home, project, codexAppSchema+
		codexAppRow(appOld, rolloutPath(home, appOld), project, "Active in DB", now, 0)+
		codexAppRow(appArchived, rolloutPath(home, appArchived), project, "Archived in DB", now, 1))
	n.configureCodex(proto.CodexConfig{Homes: []string{home}, LegacyHome: home})

	// Prime the App DB cache (as normal inventory refreshes do) and verify codexSessions lists appOld while hiding appArchived.
	codexAppThreads(home)
	rows := n.codexSessions(map[string]bool{})
	if len(rows) != 1 || rows[0].SourceThreadID != appOld {
		t.Fatalf("SQLite archived=1 filter got %+v, want only %s", rows, appOld)
	}

	// Even when a live terminal pane still holds that thread with StatusDone and a closing question,
	// sessionList settles it to StatusIdle with Archived=true and cleared Asks.
	seedLiveAgents(n, map[string]host.Agent{
		appArchived: {
			PaneID:      "p-codex",
			Agent:       "codex",
			AgentStatus: proto.StatusDone,
			LastText:    "Deploy now?",
			Cwd:         project,
		},
	})
	for _, status := range []string{proto.StatusDone, proto.StatusIdle} {
		ag := n.panes.View().Agent(appArchived)
		ag.AgentStatus = status
		seedLiveAgent(n, appArchived, ag)
		list := n.sessionList(context.Background(), false)
		var found *proto.Session
		for i := range list {
			if list[i].SessionID == appArchived {
				found = &list[i]
				break
			}
		}
		if found == nil {
			t.Fatalf("status=%q: live pane for %s missing from sessionList", status, appArchived)
		}
		if found.Status != proto.StatusIdle || !found.Archived || found.Asks != "" || !found.AsksRead || found.CanFork {
			t.Fatalf("status=%q: live pane for SQLite-archived Codex session got status=%q archived=%v asks=%q asksRead=%v canFork=%v, want idle/true/\"\"/true/false",
				status, found.Status, found.Archived, found.Asks, found.AsksRead, found.CanFork)
		}
	}
}

func TestTraexSQLiteArchivedMarksLivePaneArchivedAndIdle(t *testing.T) {
	noFakeCodexBus(t)
	n, _, _ := herdrNode(t)
	traexHome := n.traexHome()
	project := t.TempDir()
	now := time.Now().Truncate(time.Millisecond)

	writeCodexApp(t, traexHome, project, codexAppSchema+
		codexAppRow(appArchived, "", project, "Archived TRAE", now, 1))
	codexAppThreads(traexHome)

	seedLiveAgents(n, map[string]host.Agent{
		appArchived: {
			PaneID:      "p-traex",
			Agent:       traexAgent,
			AgentStatus: proto.StatusDone,
			LastText:    "Ship it?",
			Cwd:         project,
		},
	})
	list := n.sessionList(context.Background(), false)
	var found *proto.Session
	for i := range list {
		if list[i].SessionID == appArchived {
			found = &list[i]
			break
		}
	}
	if found == nil {
		t.Fatalf("live TRAE pane for %s missing from sessionList", appArchived)
	}
	if found.Status != proto.StatusIdle || !found.Archived || found.Asks != "" || !found.AsksRead || found.CanFork {
		t.Fatalf("live pane for SQLite-archived TRAE session got status=%q archived=%v asks=%q asksRead=%v canFork=%v, want idle/true/\"\"/true/false",
			found.Status, found.Archived, found.Asks, found.AsksRead, found.CanFork)
	}
}

func TestCodexLivePaneArchivedInArchivedSessionsBecomesIdle(t *testing.T) {
	n, _, _ := herdrNode(t)
	home := n.codexHome()
	cwd := t.TempDir()
	writeRollout(t, n.home, remoteRaw, cwd, time.Now(), time.Now())
	active := rolloutPath(home, remoteRaw)
	archived := filepath.Join(home, "archived_sessions", filepath.Base(active))
	if err := os.MkdirAll(filepath.Dir(archived), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(active, archived); err != nil {
		t.Fatal(err)
	}
	expireRollouts(home, true)

	seedLiveAgents(n, map[string]host.Agent{
		remoteRaw: {
			PaneID:      "p-codex-arch",
			Agent:       "codex",
			AgentStatus: proto.StatusDone,
			LastText:    "Continue?",
			Cwd:         cwd,
		},
	})
	list := n.sessionList(context.Background(), false)
	var found *proto.Session
	for i := range list {
		if list[i].SessionID == remoteRaw {
			found = &list[i]
			break
		}
	}
	if found == nil {
		t.Fatalf("live pane for %s missing from sessionList", remoteRaw)
	}
	if found.Status != proto.StatusIdle || !found.Archived || found.Asks != "" || !found.AsksRead {
		t.Fatalf("live pane for archived_sessions Codex thread got status=%q archived=%v asks=%q asksRead=%v, want idle/true/\"\"/true",
			found.Status, found.Archived, found.Asks, found.AsksRead)
	}
}

func TestClaudeDesktopArchivedLiveProcessAndPaneStayIdle(t *testing.T) {
	n, _, home := herdrNode(t)
	noPaneEnv(t)
	_, third := useDesktopDirs(t)
	at := false
	attended(t, &at)
	now := time.Now().UnixMilli()

	// Transcript with claude-desktop entrypoint and an end-of-turn blocked ask.
	writeTranscript(t, home, home, sidA, time.Now(),
		`{"type":"user","uuid":"u1","timestamp":"2026-12-05T00:00:00Z","cwd":"`+home+`","sessionId":"`+sidA+`","entrypoint":"claude-desktop","message":{"role":"user","content":"ship it?"}}`,
		`{"type":"assistant","uuid":"a1","parentUuid":"u1","timestamp":"2026-12-05T00:00:04Z","cwd":"`+home+`","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"`+claude.EndOfTurnTool+`","input":{"recap":"r","ask":"Deploy now?","blocked":true}}]}}`,
		`{"type":"user","uuid":"r1","parentUuid":"a1","timestamp":"2026-12-05T00:00:05Z","cwd":"`+home+`","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"shown"}]}}`,
		`{"type":"assistant","uuid":"a2","parentUuid":"r1","timestamp":"2026-12-05T00:00:06Z","cwd":"`+home+`","message":{"role":"assistant","content":[{"type":"text","text":"Ready to deploy?"}]}}`,
		strings.Repeat(" ", 4096))
	// Mark archived=true in Claude Desktop index with an unseen turn edge.
	writeDesktopEntry(t, third, "a", sidA, true, nil, desktopTimes(now-60_000, now-5_000))
	forgetOfflineScan()

	// 1. Live background claude-desktop process must remain StatusIdle, marked Archived, with asks cleared.
	proc := claudeProc{
		SessionID:  sidA,
		Cwd:        home,
		Status:     "idle",
		Entrypoint: "claude-desktop",
		StartedAt:  now - 60_000,
	}
	outside := n.claudeSessions([]claudeProc{proc}, nil, map[string]bool{}, map[string]bool{}, nil)
	if len(outside) != 1 || outside[0].Status != proto.StatusIdle || !outside[0].Archived || outside[0].Asks != "" || !outside[0].AsksRead {
		t.Fatalf("archived Claude Desktop live proc got %+v, want single StatusIdle/Archived row with cleared asks", outside)
	}

	// 2. A live terminal pane carrying that desktop-surface session (StatusDone or StatusIdle) settles to StatusIdle + Archived + cleared asks.
	seedLiveAgents(n, map[string]host.Agent{
		sidA: {
			PaneID:      "p-claude-desk",
			Agent:       "claude",
			AgentStatus: proto.StatusDone,
			LastText:    "Ready to deploy?",
			Cwd:         home,
		},
	})
	for _, status := range []string{proto.StatusDone, proto.StatusIdle} {
		ag := n.panes.View().Agent(sidA)
		ag.AgentStatus = status
		seedLiveAgent(n, sidA, ag)
		list := n.sessionList(context.Background(), false)
		var found *proto.Session
		for i := range list {
			if list[i].SessionID == sidA {
				found = &list[i]
				break
			}
		}
		if found == nil {
			t.Fatalf("status=%q: live pane for %s missing from sessionList", status, sidA)
		}
		if found.Status != proto.StatusIdle || !found.Archived || found.Asks != "" || !found.AsksRead || found.CanFork {
			t.Fatalf("status=%q: live pane for archived Claude Desktop session got status=%q archived=%v asks=%q asksRead=%v canFork=%v, want idle/true/\"\"/true/false",
				status, found.Status, found.Archived, found.Asks, found.AsksRead, found.CanFork)
		}
	}
}

func TestNormalizeRuntimeRowsArchivedDoneBecomesIdle(t *testing.T) {
	h := saidHello(&runtimeConn{
		hello: runtimeHello{Runtime: "custom-rt", Agent: "custom-rt", Name: "Custom"},
	})
	longQuestion := strings.Repeat("details ", 40) + "Should I ship?"
	rows := normalizeRuntimeRows(h, []proto.Session{
		{SessionID: "rt-1", Title: "Archived done", Status: proto.StatusDone, Archived: true, LastText: longQuestion},
		{SessionID: "rt-2", Title: "Active done", Status: proto.StatusDone, Archived: false, LastText: longQuestion},
	}, func(_, text string) string { return text })
	if len(rows) != 2 {
		t.Fatalf("len(rows) = %d, want 2", len(rows))
	}
	if rows[0].Status != proto.StatusIdle || !rows[0].Archived || rows[0].Asks != "" || !rows[0].AsksRead {
		t.Fatalf("archived runtime row got status=%q archived=%v asks=%q asksRead=%v, want idle/true/\"\"/true",
			rows[0].Status, rows[0].Archived, rows[0].Asks, rows[0].AsksRead)
	}
	if rows[1].Status != proto.StatusDone || rows[1].Asks == "" {
		t.Fatalf("active runtime row got status=%q asks=%q, want done with question", rows[1].Status, rows[1].Asks)
	}
}

// While a listing pass cannot read the Codex home (as when a rollout cache is busy before the home's first snapshot),
// a live app-server still says what holds for its threads (#26964): an archived thread does not come back from the last
// listing, and a thread with no rollout and no last row is listed from its owner rather than hidden.
func TestCodexOwnerThreadsWhileTheHomeCannotBeRead(t *testing.T) {
	n := remoteTestNode(t)
	home := n.codexHome()
	_, c := connectRemoteFixture(t, n, home, "one", remoteRaw)
	rows := n.codexSessions(map[string]bool{})
	if len(rows) != 1 || rows[0].SourceThreadID != remoteRaw {
		t.Fatalf("listed: %+v", rows)
	}
	id := rows[0].SessionID
	src, known := n.codexSource(id)
	if !known {
		t.Fatalf("no source for %s", id)
	}
	unreadable := func() []proto.Session {
		pass := newListRound()
		pass.rollouts.index = n.codices.index
		pass.rolloutFacts().markHomeUnavailable(src.home, codexhome.NewHomeFailure("rollout_cache_busy"))
		return n.codexSessionsIn(map[string]bool{}, pass)
	}

	params, _ := json.Marshal(map[string]any{"threadId": remoteRaw})
	c.message(agentexec.CodexMessage{Method: "thread/archived", Params: params})
	if rows := unreadable(); len(rows) != 0 {
		t.Fatalf("an archived thread came back from the last listing: %+v", rows)
	}
	if rows := n.codexSessions(map[string]bool{}); len(rows) != 0 { // the last listing now has no row for it
		t.Fatalf("archived thread listed: %+v", rows)
	}

	c.message(agentexec.CodexMessage{Method: "thread/unarchived", Params: params})
	rows = unreadable()
	if len(rows) != 1 || rows[0].SessionID != id || rows[0].SourceKind != "codex_app_server" || rows[0].SourceThreadID != remoteRaw ||
		rows[0].Status != proto.StatusIdle || rows[0].Title == "" {
		t.Fatalf("a live thread with no rollout, listed from its owner: %+v", rows)
	}
}
