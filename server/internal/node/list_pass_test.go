package node

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/resident/listpush"
	"github.com/nwverse/persona/server/internal/proto"
)

// One sessionList rebuild looks up the data directory, the assistant's project name and each Codex rollout's stat once
// (listRound), where every row's decoration did it again each second. With the data directory under the current
// name, under the former name, and under the former name as an alias of the current one (identity.DataDir), the list
// is byte for byte the one looking everything up per row gives: live and resting conversations, the assistant's (in
// its directory and in the other name's), the health check's, and a Codex thread.
func TestSessionListPassMatchesPerRowLookups(t *testing.T) {
	const (
		resting   = "0e000000-0000-4000-8000-000000000001"
		mine      = "0e000000-0000-4000-8000-000000000002"
		other     = "0e000000-0000-4000-8000-000000000003"
		health    = "0e000000-0000-4000-8000-000000000004"
		live      = "0e000000-0000-4000-8000-000000000005"
		thread    = "0e000000-0000-4000-8000-000000000006"
		working   = "0e000000-0000-4000-8000-000000000007"
		childless = "0e000000-0000-4000-8000-000000000008"
	)
	for _, layout := range []string{"current", "former", "alias"} {
		t.Run(layout, func(t *testing.T) {
			t.Setenv("PERSONA_HOME", "")
			n, _, home := herdrNode(t)
			n.codices = newCodexRegistry()
			n.codices.scan = func() []codexProcess { return nil }
			n.configureCodex(proto.CodexConfig{})
			current, former := filepath.Join(home, ".persona"), filepath.Join(home, compat.StateDir)
			switch layout {
			case "former":
				if err := os.MkdirAll(former, 0o700); err != nil {
					t.Fatal(err)
				}
			case "alias":
				if err := os.Symlink(current, former); err != nil {
					t.Fatal(err)
				}
			}
			wantData := map[string]string{"current": current, "former": former, "alias": current}[layout]
			if got := identity.DataDir(home); got != wantData {
				t.Fatalf("data directory %q, want %q", got, wantData)
			}
			work := filepath.Join(home, "work", "app")
			assistant, named := identity.AssistantDir(home), filepath.Join(current, "assistant")
			for _, d := range []string{work, assistant, named, identity.HealthDir(home)} {
				if err := os.MkdirAll(d, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			writeDrift(t, home, resting, work, work)
			writeDrift(t, home, mine, assistant, assistant)
			writeDrift(t, home, other, named, named)
			writeDrift(t, home, health, identity.HealthDir(home), identity.HealthDir(home))
			writeDrift(t, home, live, work, work)
			writeRollout(t, home, thread, work, time.Now(), time.Now(), event("task_started"), event("task_complete"))
			seedLiveAgent(n, live, host.Agent{Agent: "claude", AgentStatus: proto.StatusIdle, Cwd: work})
			seedLiveAgent(n, working, host.Agent{Agent: "claude", AgentStatus: proto.StatusWorking, Cwd: work})
			seedLiveAgent(n, childless, host.Agent{Agent: "claude", AgentStatus: proto.StatusIdle, Cwd: assistant})

			list := func(pass *listRound) string {
				t.Helper()
				b, err := json.Marshal(n.sessionListIn(context.Background(), false, pass))
				if err != nil {
					t.Fatal(err)
				}
				return string(b)
			}
			list(nil) // the first list fills the node's caches (quick metas, transcript paths); both below find them filled
			want := list(nil)
			pass := newListRound()
			if got := list(pass); got != want {
				t.Fatalf("the list differs with the pass\n got %s\nwant %s", got, want)
			}
			var rows []proto.Session
			if err := json.Unmarshal([]byte(want), &rows); err != nil {
				t.Fatal(err)
			}
			listed := map[string]bool{}
			for _, s := range rows {
				listed[s.SessionID] = true
				if s.SourceThreadID != "" {
					listed[s.SourceThreadID] = true
				}
			}
			for _, id := range []string{resting, live, working, thread} {
				if !listed[id] {
					t.Errorf("%s is not listed: %s", id, want)
				}
			}
			if pass.persona == nil || !pass.persona.assistantProject(n.assistantProject()) {
				t.Errorf("the pass did not keep this node's assistant directories (%v), want %q among them", pass.persona, n.assistantProject())
			}
		})
	}
}

// A Claude row's decoration finds the assistant's project through the pass: resolving the data directory (an Lstat of
// the former name's directory and up to two stats) and the regexp that names the project ran for every row each second.
func TestDecorateFindsTheAssistantProjectThroughThePass(t *testing.T) {
	t.Setenv("PERSONA_HOME", "")
	n, _, home := herdrNode(t)
	const id = "0e000000-0000-4000-8000-000000000011"
	work := filepath.Join(home, "work", "app")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	writeDrift(t, home, id, work, work)
	pass := newListRound()
	for range 3 {
		s := proto.Session{SessionID: id, Agent: "claude", Status: proto.StatusOffline, Cwd: work}
		n.decorateIn(&s, pass)
	}
	if pass.persona == nil || !pass.persona.assistantProject(n.assistantProject()) {
		t.Fatalf("the pass did not keep this node's assistant directories (%v), want %q among them", pass.persona, n.assistantProject())
	}
}

// Within one pass a Codex rollout is stat'ed once: the transcript lookup a row's decoration does (isAssistantSessionIn)
// takes the stat the list took. The rollout removed in between is still the pass's answer; without a pass it is gone.
func TestTranscriptPathTakesTheRolloutStatFromThePass(t *testing.T) {
	n := remoteTestNode(t)
	const thread = "0e000000-0000-4000-8000-000000000021"
	writeRollout(t, n.home, thread, "/work/app", time.Now(), time.Now(), event("task_started"))
	path := rolloutPath(n.codexHome(), thread)
	id := n.registerCodex(n.codexHome(), thread, path)
	if path == "" || id == "" {
		t.Fatalf("rollout %q registered as %q", path, id)
	}
	pass := newListRound()
	if got := n.transcriptPathIn(id, pass); got != path {
		t.Fatalf("transcript %q, want the rollout %q", got, path)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if got := n.transcriptPathIn(id, pass); got != path {
		t.Fatalf("within the pass the transcript is %q, want the rollout it stat'ed %q", got, path)
	}
	if got := n.transcriptPath(id); got != "" {
		t.Fatalf("without a pass the removed rollout is still found: %q", got)
	}
}

// One list holds the panes of every CLI, a companion's row and what is on disk. Each pane's row says what its own CLI
// can prove, a companion's row of a pane's conversation goes, and a rebuild with cold or warm caches lists the same.
func TestSessionListMixesEverySource(t *testing.T) {
	const pre = "0e000000-0000-4000-8000-00000000003"
	const claude, codex, trae, cursor, plugin, pi, resting, stopped = pre + "1", pre + "2", pre + "3", pre + "4", pre + "5", pre + "6", pre + "7", pre + "8"
	n, _, home := herdrNode(t)
	n.codices = newCodexRegistry()
	n.codices.scan = func() []codexProcess { return nil }
	n.configureCodex(proto.CodexConfig{})
	work := t.TempDir()
	writeDrift(t, home, claude, work, work)
	writeDrift(t, home, resting, work, work)
	for _, id := range []string{codex, stopped} {
		writeRollout(t, home, id, work, time.Now(), time.Now().Add(-time.Hour), event("task_started"), event("task_complete"))
	}
	n.runtimes = newRuntimeRegistry()
	companion := n.runtimes.add(nil)
	companion.ready, companion.hello.Runtime = true, agyAgent
	n.runtimes.setSessions(companion, []proto.Session{{SessionID: "agy-" + agyTestID, Agent: agyAgent, Cwd: home, Status: proto.StatusIdle},
		{SessionID: "desktop-agy-" + agyOtherTestID, Agent: "renamed-desktop", Status: proto.StatusIdle}})
	for id, agent := range map[string]string{claude: "claude", codex: "codex", trae: traexAgent, cursor: cursorAgent, plugin: opencodeAgent,
		pi: piAgent, "agy-w1-agy": agyAgent, "gemini-w1-gemini": "gemini"} {
		seedLiveAgent(n, id, host.Agent{Agent: agent, AgentStatus: proto.StatusWorking, Cwd: work, PaneID: "w1:" + agent, Title: "terminal"})
	}

	list := func(pass *listRound) (map[string]proto.Session, string) {
		t.Helper()
		rows := n.sessionListIn(context.Background(), false, pass)
		byID := map[string]proto.Session{}
		for _, s := range rows {
			byID[s.SessionID] = s
		}
		if len(byID) != len(rows) || pass != nil && n.sessionListIncomplete(pass, false) {
			t.Fatalf("an id is listed twice, or a list that read every source is incomplete: %+v", rows)
		}
		b, _ := json.Marshal(rows)
		return byID, string(b)
	}
	list(newListRound()) // the first list fills the caches the offline scan keeps for seconds
	rows, cold := list(newListRound())
	for _, pass := range []*listRound{n.newPollRound(), nil} {
		if _, got := list(pass); got != cold {
			t.Fatalf("the list differs with warm caches or without a round\n got %s\nwant %s", got, cold)
		}
	}
	for _, id := range []string{claude, codex, trae, cursor, plugin, pi, "agy-w1-agy", "gemini-w1-gemini", resting, stopped} {
		if rows[id].SessionID == "" {
			t.Errorf("%s is not listed: %s", id, cold)
		}
	}
	if app := rows["desktop-agy-"+agyOtherTestID]; app.Cwd != home || rows[codex].Status != proto.StatusDone {
		t.Errorf("an Antigravity app row under another name is in %q; a Codex whose rollout ended its turn is %q", app.Cwd, rows[codex].Status)
	}
	if rows[trae].CodexRoute != codexdaemon.RouteTerminal || rows[codex].CodexRoute == "" || rows[claude].CodexRoute != "" {
		t.Errorf("routes: trae %q, codex %q, claude %q", rows[trae].CodexRoute, rows[codex].CodexRoute, rows[claude].CodexRoute)
	}
	cur, ag := rows[cursor].Capabilities, rows["agy-w1-agy"].Capabilities
	if cur == nil || !cur.Send || cur.QueueSendNow != nil || ag == nil || !ag.Send || ag.QueueSendNow == nil || !*ag.QueueSendNow {
		t.Errorf("cursor capabilities %+v, agy's %+v", cur, ag)
	}
	if rows[plugin].ReadOnlyReason != opencodeNoPlugin || rows["gemini-w1-gemini"].ReadOnlyReason == "" || rows[claude].ReadOnlyReason != "" {
		t.Errorf("read-only reasons: opencode %q, gemini %q, claude %q", rows[plugin].ReadOnlyReason, rows["gemini-w1-gemini"].ReadOnlyReason, rows[claude].ReadOnlyReason)
	}
}

// One session id can be reached by a live pane and its offline transcript scan in the same rebuild. The list merge
// keeps a single row for it; a second row is the duplicate the dedup ledger exists to prevent.
func TestSessionListSameIDFromPaneAndTranscriptIsOneRow(t *testing.T) {
	const id = "0e000000-0000-4000-8000-000000000005"
	n, _, home := herdrNode(t)
	writeDrift(t, home, id, home, home)
	seedLiveAgent(n, id, host.Agent{Agent: "claude", AgentStatus: proto.StatusIdle, Cwd: home})
	for range 2 { // the offline scan cold, then cached
		if rows := n.sessionListIn(t.Context(), false, newListRound()); len(rows) != 1 || rows[0].SessionID != id {
			t.Fatalf("session %s: want exactly one row: %+v", id, rows)
		}
	}
}

func BenchmarkGuestDirChecks(b *testing.B) {
	for _, k := range []int{2, 20} {
		b.Run(fmt.Sprintf("K=%d", k), func(b *testing.B) {
			home, err := filepath.EvalSymlinks(b.TempDir())
			if err != nil {
				b.Fatal(err)
			}
			n := &Node{home: home, dir: filepath.Join(home, ".persona")}
			b.Setenv("PERSONA_HOME", n.dir)
			for i := range 150 {
				if err := os.WriteFile(filepath.Join(home, fmt.Sprintf("file-%d", i)), nil, 0o600); err != nil {
					b.Fatal(err)
				}
			}
			cwds := make([]string, 0, k)
			for i := range k {
				cwd := filepath.Join(n.dir, "guest", fmt.Sprintf("guest-%d", i))
				if err := os.MkdirAll(cwd, 0o700); err != nil {
					b.Fatal(err)
				}
				cwds = append(cwds, cwd)
			}
			b.ReportAllocs()
			for b.Loop() {
				dirs := n.guestPaths(newListRound())
				for _, cwd := range cwds {
					if !dirs.Extension(cwd) || dirs.Room(cwd) {
						b.Fatalf("%q should be an extension guest directory", cwd)
					}
				}
			}
		})
	}
}

// listKey computes the same key when there is no previous size to reuse.
func listKey(list []proto.Session) string { return listpush.ListKey(list, 0) }
