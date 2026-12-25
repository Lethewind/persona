//go:build !node_shard || node_session

package node

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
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
	n.state.put(id, sessionState{Cwd: cwd, Launcher: "codex"})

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
	at := slices.IndexFunc(ans.Rows, func(r historywire.Row) bool { return r.Session.SessionID == id })
	if at < 0 {
		t.Fatalf("archived Codex assistant missing from assistant history: %+v", ans.Rows)
	}
	row := ans.Rows[at]
	if !row.Session.Archived {
		t.Error("the archived rollout must carry archived:true")
	}
	if !row.Session.Assistant {
		t.Error("the row must be marked Assistant")
	}
	if row.Session.UpdatedAt.Before(old.Add(-time.Minute)) || row.Session.UpdatedAt.After(old.Add(time.Minute)) {
		t.Errorf("real mtime not preserved: updated=%v want ~%v", row.Session.UpdatedAt, old)
	}

	agent := historyCall(t, n, map[string]any{"since": since, "limit": 200})
	for _, r := range agent.Rows {
		if r.Session.SessionID == id {
			t.Fatal("the assistant Codex conversation leaked into the default Agent history")
		}
	}
}

// B4: Claude Code assistant transcripts in this node's assistant project directory are listed by the assistant
// history window whatever their age, with the Assistant mark.
func TestAssistantHistoryListsClaudeAssistantTranscripts(t *testing.T) {
	n, _ := claudeHome(t)
	n.metas, n.bgScans = map[string]quickMeta{}, map[string]*bgScan{}
	dir := filepath.Join(n.home, ".claude", "projects", projectName(identity.AssistantDir(n.home)))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	const id = "11111111-0000-4000-8000-000000000071"
	writeHistoryTranscript(t, dir, id, "assistant work from 30 days ago", now.Add(-30*24*time.Hour))

	since := now.Add(-90 * 24 * time.Hour).UTC().Format(time.RFC3339Nano)
	ans := historyCall(t, n, map[string]any{"assistant": true, "since": since, "limit": 200})
	at := slices.IndexFunc(ans.Rows, func(r historywire.Row) bool { return r.Session.SessionID == id })
	if at < 0 {
		t.Fatalf("old Claude assistant transcript missing: %+v", ans.Rows)
	}
	found := ans.Rows[at]
	if !found.Session.Assistant || found.Source != historywire.SourceClaude {
		t.Errorf("row = assistant=%v source=%q", found.Session.Assistant, found.Source)
	}
	if found.Session.Cwd != identity.AssistantDir(n.home) {
		t.Errorf("cwd = %q, want %q", found.Session.Cwd, identity.AssistantDir(n.home))
	}
}

// B4: a history-capable runtime's rows are filtered to assistant conversations only in the assistant window;
// the runtime's own assistant marker is honored and ordinary Agent rows are dropped. Runtimes that never answer are
// marked failed and cost the page one wait, not one each: before, they lost the caller the whole computer's history.
func TestAssistantHistoryFiltersRuntimeRowsToAssistants(t *testing.T) {
	defer func(d time.Duration) { assistantRuntimesTimeout = d }(assistantRuntimesTimeout)
	assistantRuntimesTimeout = 2 * time.Second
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
	ans := historyCall(t, n, map[string]any{"assistant": true, "limit": 200,
		"since": now.Add(-30 * 24 * time.Hour).Format(time.RFC3339Nano), "until": now.Add(time.Hour).Format(time.RFC3339Nano)})
	if took := time.Since(start); took >= 2*assistantRuntimesTimeout {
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
