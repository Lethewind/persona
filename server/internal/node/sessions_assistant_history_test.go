//go:build !node_shard || node_session

package node

import (
	"os"
	"path/filepath"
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
	var row *historywire.Row
	for i := range ans.Rows {
		if ans.Rows[i].Session.SessionID == id {
			row = &ans.Rows[i]
		}
	}
	if row == nil {
		t.Fatalf("archived Codex assistant missing from assistant history: %+v", ans.Rows)
	}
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

	ans := historyCall(t, n, map[string]any{
		"assistant": true,
		"since":     now.Add(-90 * 24 * time.Hour).UTC().Format(time.RFC3339Nano),
		"limit":     200,
	})
	var found *historywire.Row
	for i := range ans.Rows {
		if ans.Rows[i].Session.SessionID == id {
			found = &ans.Rows[i]
		}
	}
	if found == nil {
		t.Fatalf("old Claude assistant transcript missing: %+v", ans.Rows)
	}
	if !found.Session.Assistant || found.Source != historywire.SourceClaude {
		t.Errorf("row = assistant=%v source=%q", found.Session.Assistant, found.Source)
	}
	if found.Session.Cwd != identity.AssistantDir(n.home) {
		t.Errorf("cwd = %q, want %q", found.Session.Cwd, identity.AssistantDir(n.home))
	}
}

// B4: a history-capable runtime's rows are filtered to assistant conversations only in the assistant window;
// the runtime's own assistant marker is honored and ordinary Agent rows are dropped.
func TestAssistantHistoryFiltersRuntimeRowsToAssistants(t *testing.T) {
	n, _ := runtimeNode(t)
	now := time.Now().UTC().Add(-time.Minute)
	rows := []map[string]any{
		{
			"session_id": "agy-assistant-1", "status": "offline", "assistant": true,
			"cwd": "/home/tester/.persona/assistant", "updated_at": now.Add(-2 * 24 * time.Hour).Format(time.RFC3339Nano),
		},
		{
			"session_id": "agy-agent-1", "status": "offline",
			"cwd": "/work/project", "updated_at": now.Add(-2 * 24 * time.Hour).Format(time.RFC3339Nano),
		},
	}
	hello := dshHello()
	hello["runtime"] = "agy"
	hello["agent"] = "agy"
	hello["caps"].(map[string]any)["history"] = true
	host := dialRuntime(t, n, hello)
	host.mu.Lock()
	host.answer = historyRuntime(rows)
	host.mu.Unlock()
	waitFor(t, "runtime ready", func() bool { return len(n.runtimes.ready()) == 1 })

	ans := historyCall(t, n, map[string]any{
		"assistant": true,
		"since":     now.Add(-30 * 24 * time.Hour).Format(time.RFC3339Nano),
		"until":     now.Add(time.Hour).Format(time.RFC3339Nano),
		"limit":     200,
	})
	var ids []string
	for _, r := range ans.Rows {
		ids = append(ids, r.Session.SessionID)
		if r.Session.SessionID == "agy-assistant-1" && !r.Session.Assistant {
			t.Error("the runtime-marked assistant row keeps Assistant=true")
		}
	}
	if len(ids) != 1 || ids[0] != "agy-assistant-1" {
		t.Fatalf("assistant runtime rows = %v, want [agy-assistant-1]", ids)
	}
}
