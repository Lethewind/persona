//go:build !node_shard || node_session

package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/sessionhistory/historywire"
)

// B4: the assistant history window (sessions.history with assistant:true) must list the Codex assistant
// conversation the live at-rest scan hard-skips after the Codex app moves its rollout to archived_sessions,
// with the archived mark and its real (old) timestamp. The default Agent history still excludes the assistant
// conversation.
func TestAssistantHistoryIncludesArchivedCodexAssistant(t *testing.T) {
	n := remoteAssistantTestNode(t)
	cwd := identity.AssistantDir(n.home)
	const id = "019a0000-2000-7000-8000-333333333310"

	path := writeOfflineAssistantHeader(t, n.home, id, cwd, nil)
	old := time.Now().Add(-30 * 24 * time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	n.registerCodex(n.codexHome(), id, path)
	// The node persisted the assistant cwd while the conversation was active (the stored-Cwd path the live
	// scan reaches before its archived/window skip).
	recordtest.Put(n.state, id, recordtest.Row{Cwd: cwd, Launcher: "codex"})

	// The Codex app archives the rollout: move it under archived_sessions and re-register the new path.
	archDir := filepath.Join(n.codexHome(), "archived_sessions")
	if err := os.MkdirAll(archDir, 0o700); err != nil {
		t.Fatal(err)
	}
	archPath := filepath.Join(archDir, filepath.Base(path))
	if err := os.Rename(path, archPath); err != nil {
		t.Fatal(err)
	}
	n.registerCodex(n.codexHome(), id, archPath)
	if err := os.Chtimes(archPath, old, old); err != nil {
		t.Fatal(err)
	}

	since := time.Now().Add(-120 * 24 * time.Hour).UTC().Format(time.RFC3339Nano)
	ans := historyCall(t, n, map[string]any{"assistant": true, "since": since, "limit": 200})
	if n.transcriptMetaCache.Scans().Len() != 0 {
		t.Fatalf("codex assistant history triggered bgScan: %d scans", n.transcriptMetaCache.Scans().Len())
	}
	at := slices.IndexFunc(ans.Rows, func(r historywire.Row) bool { return r.Session.SessionID == id })
	if at < 0 {
		t.Fatalf("archived Codex assistant missing from assistant history: %+v", ans.Rows)
	}
	row := ans.Rows[at]
	if !row.Session.Archived || !row.Session.Assistant || row.Session.UpdatedAt.Before(old.Add(-time.Minute)) || row.Session.UpdatedAt.After(old.Add(time.Minute)) {
		t.Errorf("unexpected archived Codex row: %+v (want ~%v)", row.Session, old)
	}
	for _, r := range historyCall(t, n, map[string]any{"since": since, "limit": 200}).Rows {
		if r.Session.SessionID == id {
			t.Fatal("the assistant Codex conversation leaked into the default Agent history")
		}
	}
}

// B4: Claude assistant transcripts in this node's project dir are listed by assistant history without bgScan.
func TestAssistantHistoryListsClaudeAssistantTranscripts(t *testing.T) {
	n, _ := claudeHome(t)
	n.transcriptMetaCache.ClearMetaAndScans()
	dir := filepath.Join(n.home, ".claude", "projects", projectName(identity.AssistantDir(n.home)))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	since := time.Now().Add(-90 * 24 * time.Hour).Truncate(time.Second)
	const id = "11111111-0000-4000-8000-000000000071"
	writeHistoryTranscript(t, dir, id, "At the boundary", since)
	writeHistoryTranscript(t, dir, id+"2", "Inside the window", since.Add(time.Hour))
	writeHistoryTranscript(t, dir, id+"3", "Before the window", since.Add(-time.Second))

	ans := historyCall(t, n, map[string]any{"assistant": true, "since": since.Format(time.RFC3339Nano), "limit": 200})
	if n.transcriptMetaCache.Scans().Len() != 0 {
		t.Fatalf("claude assistant history triggered bgScan: %d scans", n.transcriptMetaCache.Scans().Len())
	}
	if _, stale := n.transcriptMetaCache.Metas().Get(filepath.Join(dir, id+"3.jsonl")); stale || len(ans.Rows) != 2 ||
		ans.Rows[0].Session.SessionID != id+"2" || ans.Rows[1].Session.SessionID != id {
		t.Fatalf("read stale metadata=%v, history=%+v", stale, ans.Rows)
	}
	for _, r := range ans.Rows {
		if !r.Session.Assistant || r.Source != historywire.SourceClaude || r.Session.Cwd != identity.AssistantDir(n.home) || r.Session.Title == "" {
			t.Errorf("unexpected assistant row: %+v", r)
		}
	}
}

// B4: a history-capable runtime's rows are filtered to assistant conversations only in the assistant window;
// the runtime's own assistant marker is honored and ordinary Agent rows are dropped. Runtimes that never answer are
// marked failed and cost the page one wait, not one each: before, they lost the caller the whole computer's history.
func TestAssistantHistoryFiltersRuntimeRowsToAssistants(t *testing.T) {
	const budget = 2 * time.Second
	n, _ := runtimeNode(t)
	now, stuck := time.Now().UTC().Add(-time.Minute), make(chan struct{})
	t.Cleanup(func() { close(stuck) })
	at := now.Add(-2 * 24 * time.Hour).Format(time.RFC3339Nano)
	answer := historyRuntime([]map[string]any{
		{"session_id": "agy-assistant-1", "status": "offline", "assistant": true, "cwd": "/home/tester/.persona/assistant", "updated_at": at},
		{"session_id": "agy-agent-1", "status": "offline", "cwd": "/work/project", "updated_at": at},
	})
	for _, name := range []string{"stuck-1", "stuck-2", "agy"} {
		hello := dshHello()
		hello["runtime"], hello["agent"] = name, name
		hello["caps"].(map[string]any)["history"] = true
		host := dialRuntime(t, n, hello)
		host.mu.Lock()
		host.answer = func(method string, params json.RawMessage) (any, error) {
			if method == "sessions.history" && name != "agy" {
				<-stuck
			}
			return answer(method, params)
		}
		host.mu.Unlock()
	}
	waitFor(t, "runtimes ready", func() bool { return len(n.runtimes.ready()) == 3 })

	start := time.Now()
	ctx, cancel := context.WithTimeout(t.Context(), budget)
	defer cancel()
	ans, err := n.sessionsHistory(ctx, mustHistoryJSON(t, map[string]any{"assistant": true, "limit": 200,
		"since": now.Add(-30 * 24 * time.Hour).Format(time.RFC3339Nano), "until": now.Add(time.Hour).Format(time.RFC3339Nano)}))
	if err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took >= 2*budget {
		t.Errorf("the stuck runtimes were waited for one after the other: %s", took)
	}
	if len(ans.Rows) != 1 || ans.Rows[0].Session.SessionID != "agy-assistant-1" || !ans.Rows[0].Session.Assistant || ans.Complete {
		t.Fatalf("assistant runtime rows = %+v (complete %v), want agy-assistant-1, marked Assistant, incomplete", ans.Rows, ans.Complete)
	}
	for _, s := range ans.Sources {
		if s.Honored == strings.HasPrefix(s.Runtime, "stuck") {
			t.Errorf("source %+v: only the stuck runtimes fail", s)
		}
	}
}
