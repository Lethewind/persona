//go:build !node_shard || node_codex

package node

import (
	"errors"
	"fmt"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/identity"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestOfflineCodexAssistantRejectsUnprovenOwnership(t *testing.T) {
	const id = "019a0000-2000-7000-8000-333333333303"
	cases := []struct {
		name    string
		payload map[string]any
		alter   func(*testing.T, *Node, string)
	}{
		{name: "bare rollout", alter: func(_ *testing.T, n *Node, _ string) { n.state.AbandonStart(id) }},
		{name: "stored pane", alter: func(_ *testing.T, n *Node, _ string) {
			recordtest.Edit(n.state, id, func(st *recordtest.Row) bool { st.Pane = "pane"; return true })
		}},
		{name: "live agent", alter: func(_ *testing.T, n *Node, _ string) { seedLiveAgent(n, id, host.Agent{PaneID: "pane"}) }},
		{name: "live rollout", alter: func(_ *testing.T, n *Node, path string) {
			n.codices.liveRollouts = map[string]string{id: path}
		}},
		{name: "cold external owner", alter: func(_ *testing.T, n *Node, _ string) {
			delete(n.codices.threads, id)
			n.codices.remotes["external"] = &codexRemote{
				spec: proto.CodexServer{Home: n.codexInventory().LegacyHome}, ready: true,
				threads: map[string]remoteThread{id: {}},
			}
		}},
		{name: "external resume", alter: func(_ *testing.T, n *Node, _ string) {
			recordtest.Edit(n.state, id, func(st *recordtest.Row) bool { st.ExternalResume = true; return true })
		}},
		{name: "runtime owner", alter: func(_ *testing.T, n *Node, _ string) {
			n.runtimes = newRuntimeRegistry()
			n.runtimes.owner[id] = n.runtimes.add(nil)
		}},
		{name: "stored runtime owner", alter: func(_ *testing.T, n *Node, _ string) {
			recordtest.Edit(n.state, id, func(st *recordtest.Row) bool { st.EngineRuntime = proto.EnginePaseo; return true })
		}},
		{name: "stored companion transcript", alter: func(_ *testing.T, n *Node, _ string) {
			recordtest.Edit(n.state, id, func(st *recordtest.Row) bool { st.LaunchTranscript = id; return true })
		}},
		{name: "stored round fork", alter: func(_ *testing.T, n *Node, _ string) {
			recordtest.Edit(n.state, id, func(st *recordtest.Row) bool { st.RoundForkOf = "parent"; return true })
		}},
		{name: "ordinary directory", payload: map[string]any{"cwd": "/project"}},
		{name: "other manager", alter: func(t *testing.T, n *Node, path string) {
			writeOfflineAssistantHeaderAt(t, path, id, filepath.Join(n.dir, "assistant-m-aaaa"), nil)
		}},
		{name: "nested node root", alter: func(t *testing.T, n *Node, path string) {
			writeOfflineAssistantHeaderAt(t, path, id, filepath.Join(n.dir, "isolated", ".persona", "health"), nil)
		}},
		{name: "other node root", payload: map[string]any{"cwd": "/other/.persona/health"}},
		{name: "missing thread id", payload: map[string]any{"id": ""}},
		{name: "different thread id", payload: map[string]any{"id": "019a0000-2000-7000-8000-333333333304"}},
		{name: "desktop", payload: map[string]any{"originator": "Codex Desktop", "source": "vscode"}},
		{name: "CLI", payload: map[string]any{"source": "cli"}},
		{name: "subagent", payload: map[string]any{"thread_source": "subagent"}},
		{name: "guardian", payload: map[string]any{"source": map[string]any{"subagent": map[string]string{"other": "guardian"}}}},
		{name: "identity conflict", alter: func(_ *testing.T, n *Node, _ string) {
			n.configureCodex(proto.CodexConfig{BlockedIDs: []string{id}})
		}},
		{name: "Claude identity conflict", alter: func(t *testing.T, n *Node, _ string) {
			writeFile(t, filepath.Join(n.home, ".claude", "projects", "project", id+".jsonl"), "{}\n")
		}},
		{name: "deleted", alter: func(t *testing.T, _ *Node, path string) {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "archived", alter: func(t *testing.T, n *Node, path string) {
			dir := filepath.Join(n.codexHome(), "archived_sessions")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(path, filepath.Join(dir, filepath.Base(path))); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, pass := range []*listRound{nil, newListRound()} {
				n := remoteAssistantTestNode(t)
				path := writeOfflineAssistantHeader(t, n.home, id, identity.HealthDir(n.home), tc.payload)
				n.registerCodex(n.codexHome(), id, path)
				recordtest.Put(n.state, id, recordtest.Row{Launcher: "codex", Tasks: []string{"should stay untouched"}})
				if tc.alter != nil {
					tc.alter(t, n, path)
				}
				if dir := n.resolvedCodexAssistantDir(id, "", pass.codexFacts()); dir != "" {
					t.Fatalf("restored %q with pass = %t", dir, pass != nil)
				}
				if rows := n.codexAssistantsAtRestIn(nil, pass); len(rows) != 0 {
					t.Fatalf("listed an unverified assistant: %+v", rows)
				}
				n.recoverAssistantTasks(func(_, _ string) error {
					t.Fatal("recovered tasks for an unverified assistant")
					return nil
				})
				got, _ := recordtest.Get(n.state, id)
				if got.Cwd != "" {
					t.Fatalf("unverified directory was persisted: %+v", got)
				}
			}
		})
	}
}

func TestOfflineCodexAssistantArchivedAfterBackfill(t *testing.T) {
	const id = "019a0000-2000-7000-8000-333333333305"
	n := remoteAssistantTestNode(t)
	cwd := identity.HealthDir(n.home)
	path := writeOfflineAssistantHeader(t, n.home, id, cwd, nil)
	recordtest.Put(n.state, id, recordtest.Row{Launcher: "codex"})
	if rows := n.codexAssistantsAtRestIn(nil, newListRound()); len(rows) != 1 || rows[0].Cwd != cwd {
		t.Fatalf("rows before archive = %+v", rows)
	}
	dir := filepath.Join(n.codexHome(), "archived_sessions")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path, filepath.Join(dir, filepath.Base(path))); err != nil {
		t.Fatal(err)
	}
	if rows := n.codexAssistantsAtRestIn(nil, newListRound()); len(rows) != 0 {
		t.Fatalf("listed the archived assistant: %+v", rows)
	}
}

func TestOfflineCodexAssistantRetentionAndDeduplication(t *testing.T) {
	n := remoteAssistantTestNode(t)
	cwd := identity.AssistantDir(n.home)
	now := time.Now()
	const (
		kept    = "019a0000-2000-7000-8000-333333333306"
		old     = "019a0000-2000-7000-8000-333333333307"
		clipped = "019a0000-2000-7000-8000-333333333308"
		seen    = "019a0000-2000-7000-8000-333333333309"
	)
	for index := range maxAssistantOffline {
		id := fmt.Sprintf("019a0000-2000-7000-8000-%012x", index)
		writeRollout(t, n.home, id, cwd, now, now.Add(-time.Minute))
		recordtest.Put(n.state, id, recordtest.Row{Cwd: cwd, Launcher: "codex"})
	}
	for id, modified := range map[string]time.Time{
		kept: now.Add(-2 * offlineWindow), old: now.Add(-2 * offlineWindow),
		clipped: now.Add(-time.Hour), seen: now,
	} {
		path := writeOfflineAssistantHeader(t, n.home, id, cwd, nil)
		if err := os.Chtimes(path, modified, modified); err != nil {
			t.Fatal(err)
		}
		recordtest.Put(n.state, id, recordtest.Row{Launcher: "codex"})
	}
	n.setKept([]string{kept})
	rows := n.codexAssistantsAtRestIn(map[string]bool{seen: true}, newListRound())
	if len(rows) != maxAssistantOffline+1 {
		t.Fatalf("got %d rows, want %d plus the kept assistant", len(rows), maxAssistantOffline)
	}
	foundKept := false
	for _, row := range rows {
		switch row.SessionID {
		case kept:
			foundKept = row.Cwd == cwd
		case old, clipped, seen:
			t.Errorf("unexpected assistant in the offline list: %s", row.SessionID)
		}
	}
	if !foundKept {
		t.Fatal("older kept assistant with recovered cwd is missing")
	}
}

func TestOfflineCodexAssistantScopedManager(t *testing.T) {
	const own = "019a0000-2000-7000-8000-33333333330a"
	const other = "019a0000-2000-7000-8000-33333333330b"
	for _, pass := range []*listRound{nil, newListRound()} {
		n := scopedTestNode(t)
		n.codices.checked = func() ([]codexProcess, bool) { return nil, true }
		fixtureCodexIndex(n.codices)
		n.sessionScope.dir = filepath.Join(n.dir, ".persona", "assistant-m-abcdef")
		now := time.Now()
		day := filepath.Join(n.sessionScope.codex, "sessions", filepath.FromSlash(now.Format("2006/01/02")))
		if err := os.MkdirAll(day, 0o700); err != nil {
			t.Fatal(err)
		}
		for id, cwd := range map[string]string{
			own: n.sessionScope.dir, other: filepath.Join(n.dir, ".persona", "assistant-m-123def"),
		} {
			path := filepath.Join(day, "rollout-"+now.Format("2006-01-02T15-04-05")+"-"+id+".jsonl")
			writeOfflineAssistantHeaderAt(t, path, id, cwd, nil)
			recordtest.Put(n.state, id, recordtest.Row{Launcher: "codex"})
		}
		if got := n.resolvedCodexAssistantDir(other, "", pass.codexFacts()); got != "" {
			t.Fatalf("claimed another manager's directory %q with pass=%t", got, pass != nil)
		}
		if got := n.resolvedCodexAssistantDir(own, "", pass.codexFacts()); !sameOnDisk(got, n.sessionScope.dir) { // as found on disk
			t.Fatalf("scoped directory = %q with pass=%t, want %q", got, pass != nil, n.sessionScope.dir)
		}
	}
}

func TestOfflineCodexAssistantConfiguredManager(t *testing.T) {
	const manager = "m-abcdef"
	const own = "019a0000-2000-7000-8000-33333333330c"
	const builtin = "019a0000-2000-7000-8000-33333333330d"
	n := remoteTestNode(t)
	n.sessionConfigReady = make(chan struct{})
	n.sessionListingPending.Store(true)
	cwd := filepath.Join(n.dir, identity.HealthDirName(manager))
	for id, dir := range map[string]string{own: cwd, builtin: identity.HealthDir(n.home)} {
		writeOfflineAssistantHeader(t, n.home, id, dir, nil)
		recordtest.Put(n.state, id, recordtest.Row{Launcher: "codex"})
	}
	if got := n.resolvedCodexAssistantDir(builtin, "", nil); got != "" {
		t.Fatalf("claimed %q before node.configure", got)
	}
	if _, err := request(t, n, "node.configure", map[string]any{"machine_id": "box"}); err != nil {
		t.Fatal(err)
	}
	if got := n.resolvedCodexAssistantDir(builtin, "", nil); got != "" {
		t.Fatalf("missing manager_id claimed an unproven built-in directory: %q", got)
	}
	if got := n.resolvedCodexAssistantDir(own, "", nil); got != "" {
		t.Fatalf("missing manager_id claimed another manager's directory: %q", got)
	}
	if _, err := request(t, n, "node.configure", map[string]any{"machine_id": "box", "manager_id": ""}); err != nil {
		t.Fatal(err)
	}
	if got := n.assistantManagerID.Load(); got == nil || *got != "assistant" {
		t.Fatalf("explicit empty manager ID was not normalized to the built-in manager: %v", got)
	}
	if got := n.resolvedCodexAssistantDir(builtin, "", nil); got != identity.HealthDir(n.home) {
		t.Fatalf("built-in manager directory = %q", got)
	}
	if _, err := request(t, n, "node.configure", map[string]any{"machine_id": "box", "manager_id": manager}); err != nil {
		t.Fatal(err)
	}
	if got := n.resolvedCodexAssistantDir(own, "", newListRound().codexFacts()); got != cwd {
		t.Fatalf("directory after manager handoff = %q, want %q", got, cwd)
	}
	if got := n.resolvedCodexAssistantDir(builtin, "", nil); got != "" {
		t.Fatalf("claimed the built-in manager's directory after handoff: %q", got)
	}
	recordtest.Edit(n.state, own, func(st *recordtest.Row) bool {
		st.Tasks = []string{"keep this task after revocation"}
		return true
	})
	rows := n.codexAssistantsAtRestIn(nil, newListRound())
	if len(rows) != 1 || rows[0].SessionID != own || rows[0].Cwd != cwd {
		t.Fatalf("configured manager rows = %+v", rows)
	}
	if _, err := request(t, n, "node.configure", map[string]any{"machine_id": "box", "manager_id": nil}); err != nil {
		t.Fatal(err)
	}
	if got := n.resolvedCodexAssistantDir(own, "", nil); got != "" {
		t.Fatalf("an unowned connection claimed %q", got)
	}
	if rows := n.codexAssistantsAtRestIn(nil, newListRound()); len(rows) != 0 {
		t.Fatalf("listed an already backfilled assistant after revocation: %+v", rows)
	}
	n.recoverAssistantTasks(func(id, _ string) error {
		t.Fatalf("attempted startup recovery for %s after ownership revocation", id)
		return nil
	})
	if st, _ := recordtest.Get(n.state, own); st.Cwd != cwd || len(st.Tasks) != 1 {
		t.Fatalf("revocation changed persisted state: %+v", st)
	}
}

func TestOfflineCodexAssistantOldManagerStoredDirectories(t *testing.T) {
	n, trace := offlineCodexProcessTest(t, testThread)
	n.assistantManagerID.Store(nil)
	n.configureCodex(proto.CodexConfig{})
	if _, err := request(t, n, "node.configure", map[string]any{"machine_id": "box"}); err != nil {
		t.Fatal(err)
	}
	const other = "m-abcdef"
	owned := identity.HealthDir(n.home)
	for _, cwd := range []string{
		filepath.Join(n.dir, identity.AssistantDirName(other)),
		filepath.Join(n.dir, identity.HealthDirName(other)),
		filepath.Join(n.dir, identity.TracksDirName(other), "daily-notes"),
		filepath.Join(t.TempDir(), ".persona", identity.HealthDirName("")),
	} {
		t.Run(filepath.Base(cwd), func(t *testing.T) {
			recordtest.Put(n.state, testThread, recordtest.Row{Launcher: "codex", Cwd: cwd, OriginKnown: true})
			if got := n.resolvedCodexAssistantDir(testThread, cwd, nil); got != "" {
				t.Fatalf("omitted manager_id accepted stored directory %q", got)
			}
			if _, err := request(t, n, "session.send", map[string]any{"session_id": testThread, "text": "continue"}); !errors.Is(err, codexhome.ErrAssistantDirectoryUnverified) {
				t.Fatalf("send returned %v", err)
			}
			requireNoOfflineCodexFrames(t, trace)
		})
	}
	writeOfflineAssistantHeader(t, n.home, testThread, owned, nil)
	recordtest.Put(n.state, testThread, recordtest.Row{Launcher: "codex", OriginKnown: true})
	if got := n.resolvedCodexAssistantDir(testThread, "", nil); got != "" {
		t.Fatalf("a legacy connection without a manager attestation backfilled missing cwd %q", got)
	}
	recordtest.Put(n.state, testThread, recordtest.Row{Launcher: "codex", Cwd: owned, OriginKnown: true})
	if _, err := request(t, n, "session.send", map[string]any{"session_id": testThread, "text": "continue in the built-in directory"}); err != nil {
		t.Fatal(err)
	}
	requireOfflineCodexFrame(t, trace, "thread-resume", map[string]string{"threadId": testThread, "cwd": nodeassistant.ScopePath(owned)})
	requireOfflineCodexFrame(t, trace, "turn-start", map[string]string{"threadId": testThread})
}
