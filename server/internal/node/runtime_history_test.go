//go:build !node_shard || node_runtime

package node

import (
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/appdb"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionhistory/historywire"
)

// traexHistory lists the full uncapped TRAE thread catalog through sessions.history: a thread older than the live
// list's recent window is returned with the traex agent and source and its real update time, and the source is
// reported honored/complete. The paginated thread enumeration is indirected via traexThreadsForHome, so the test
// feeds synthetic threads without a SQLite CLI or database.
func TestTraexHistoryUncappedAndReported(t *testing.T) {
	t.Setenv("PI_CODING_AGENT_DIR", "")
	n, _, _ := herdrNode(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	oldMS := now.Add(-45 * 24 * time.Hour).UnixMilli()
	recentMS := now.Add(-time.Minute).UnixMilli()
	oldID := "01a10000-0000-7000-8000-000000000081"
	recentID := "01a10000-0000-7000-8000-000000000082"
	subID := "01a10000-0000-7000-8000-000000000083"

	oldThreads := traexThreadsForHome
	traexThreadsForHome = func(string) map[string]appdb.Thread {
		return map[string]appdb.Thread{
			oldID:    {ID: oldID, Title: "synthetic old traex", Cwd: "/synthetic/trae-old", Source: "cli", UpdatedAtMs: oldMS},
			recentID: {ID: recentID, Title: "synthetic recent traex", Cwd: "/synthetic/trae-new", Source: "cli", UpdatedAtMs: recentMS},
			subID:    {ID: subID, Title: "synthetic subagent", Cwd: "/synthetic/trae-sub", Source: `{"subagent":true}`, UpdatedAtMs: oldMS},
		}
	}
	t.Cleanup(func() { traexThreadsForHome = oldThreads })

	since := now.Add(-90 * 24 * time.Hour).Format(time.RFC3339Nano)
	ans := historyCall(t, n, map[string]any{"since": since, "limit": 200})
	rows := map[string]historywire.Row{}
	for _, r := range ans.Rows {
		rows[r.Session.SessionID] = r
	}
	old, ok := rows[oldID]
	if !ok {
		t.Fatal("the 40+ day-old TRAE thread is absent from sessions.history")
	}
	if old.Session.Agent != traexAgent || old.Source != historySourceTraex {
		t.Fatalf("old traex row mislabeled: agent=%q source=%q", old.Session.Agent, old.Source)
	}
	if !old.ActiveAt.Equal(time.UnixMilli(oldMS).UTC()) {
		t.Fatalf("traex ActiveAt = %v, want %v", old.ActiveAt, time.UnixMilli(oldMS))
	}
	if _, ok := rows[recentID]; !ok {
		t.Fatal("the recent TRAE thread is absent")
	}
	if _, ok := rows[subID]; ok {
		t.Fatal("a TRAE subagent thread was listed as an independent conversation")
	}
	var state *historywire.SourceState
	for i := range ans.Sources {
		if ans.Sources[i].Source == historySourceTraex {
			state = &ans.Sources[i]
		}
	}
	if state == nil || !state.Honored || !state.Complete {
		t.Fatalf("traex source state not honored/complete: %+v", state)
	}

	// A window after the old thread's time excludes it.
	q, err := historywire.Parse(now.Add(-24*time.Hour).Format(time.RFC3339Nano), "", "", 200, now)
	if err != nil {
		t.Fatal(err)
	}
	items := n.traexHistory(q, false)
	for _, it := range items {
		if it.V.Session.SessionID == oldID {
			t.Fatal("the old traex thread inside a 1-day window")
		}
	}
}

// Regression: a warm Claude headless assistant process (the Persona assistant / scheduled / direction
// conversations whose spare process stays registered, and which has no Codex cx context) must emit a non-empty,
// accurate Agent on sessions.list. The old code set Agent only when p.cx != nil, leaving these rows empty.
func TestAssistantSessionsNamesClaudeProcAgent(t *testing.T) {
	n, _, _ := herdrNode(t)
	id := "01a10000-0000-7000-8000-000000000091"
	n.mu.Lock()
	n.processes.Register(id, "", testProc(agentexec.ProcessStart{ID: agentexec.SessionID(id), Agent: "claude", Launcher: "claude", Cwd: "/synthetic/assistant"}))
	n.mu.Unlock()

	rows := n.assistantSessionsIn(nil)
	var found *proto.Session
	for i := range rows {
		if rows[i].SessionID == id {
			found = &rows[i]
		}
	}
	if found == nil {
		t.Fatalf("the injected claude assistant proc was not listed: %+v", rows)
	}
	if found.Agent != "claude" {
		t.Fatalf("assistant proc row Agent = %q, want %q (empty Agent regression)", found.Agent, "claude")
	}

	// Through the full sessions.list path the same invariant holds.
	list := listSessions(t, n)
	if s := onlyRow(t, list, id); s.Agent != "claude" {
		t.Fatalf("sessions.list row Agent = %q, want claude", s.Agent)
	}
}

func TestTraexLiveAndHistoryLaunchOrigin(t *testing.T) {
	n, _, _ := herdrNode(t)
	now := time.Now().UTC()
	const owned = "01a10000-0000-7000-8000-000000000101"
	const resumed = "01a10000-0000-7000-8000-000000000102"
	const older = "01a10000-0000-7000-8000-000000000103"
	const external = "01a10000-0000-7000-8000-000000000104"
	want := map[string]bool{owned: true, resumed: false, older: true, external: false}
	threads := map[string]appdb.Thread{}
	for id := range want {
		threads[id] = appdb.Thread{ID: id, Source: "cli", Cwd: "/synthetic/project", UpdatedAtMs: now.Add(-time.Minute).UnixMilli()}
	}
	previous := traexThreadsForHome
	traexThreadsForHome = func(string) map[string]appdb.Thread { return threads }
	t.Cleanup(func() { traexThreadsForHome = previous })
	recordtest.Put(n.state, owned, recordtest.Row{Launcher: "traex"})
	recordtest.Put(n.state, resumed, recordtest.Row{Launcher: "traex", ExternalResume: true})
	n.state.RememberOlderStarts([]string{older})

	for _, only := range []bool{false, true} {
		n.personaStartedSessionsOnly.Store(only)
		live := map[string]bool{}
		for _, row := range n.visibleSessions(n.traexSessionsIn(nil, nil)) {
			live[row.SessionID] = row.StartedByPersona
		}
		history := map[string]bool{}
		ans := historyCall(t, n, map[string]any{"source": historySourceTraex, "since": now.Add(-time.Hour).Format(time.RFC3339Nano)})
		for _, row := range ans.Rows {
			history[row.Session.SessionID] = row.Session.StartedByPersona
		}
		for source, rows := range map[string]map[string]bool{"live": live, "history": history} {
			for id, origin := range want {
				if got, present := rows[id]; present != (!only || origin) || got != origin {
					t.Errorf("%s only=%v id=%s: present=%v origin=%v, want present=%v origin=%v", source, only, id, present, got, !only || origin, origin)
				}
			}
		}
	}
}
