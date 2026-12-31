package node

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestPersonaStartedSessionsHideExternalCodexResume(t *testing.T) {
	withCodexLaunchers(t, map[string][]string{"cx": {"codex", "-m", "gpt-6"}})
	n, f, cwd := codexHistoryNode(t)
	if _, ok := byID(listSessions(t, n))[startThread]; !ok {
		t.Fatal("fixture lacks the external terminal thread")
	}
	if _, ok := recordtest.Get(n.state, startThread); ok {
		t.Fatal("external thread already had Persona state")
	}
	f.reset()
	file := resumeFile(f, cwd)
	if _, err := request(t, n, "session.start", map[string]any{"resume_session_id": startThread, "launcher": "cx"}); err != nil {
		t.Fatal(err)
	}
	if _, err := request(t, n, "node.configure", map[string]any{"persona_started_sessions_only": true}); err != nil {
		t.Fatal(err)
	}
	listed := byID(listSessions(t, n))
	ans, err := request(t, n, "sessions.history", map[string]any{"since": time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano), "source": "codex"})
	if err != nil {
		t.Fatal(err)
	}
	_, appears := listed[startThread]
	t.Logf("terminal command=%v; filtered list contains external thread=%v; filtered history=%v", file().Argv, appears, ans["rows"])
	if appears || len(ans["rows"].([]any)) != 0 {
		t.Fatal("resumed external thread should be absent from both filtered results")
	}
}

func TestPersonaStartedSessionsHaveSeparateOfflineQuota(t *testing.T) {
	n, _ := runtimeNode(t)
	const owned = "11111111-0000-4000-8000-000000000001"
	dir := filepath.Join(n.home, ".claude", "projects", "-src-app")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	writeHistoryTranscript(t, dir, owned, "Persona work", now.Add(-time.Hour))
	recordtest.Put(n.state, owned, recordtest.Row{Launcher: "claude", Cwd: "/src/app", StartedAt: now.Add(-time.Hour)})
	if _, err := nodeCall(t, n, "node.configure", map[string]any{"machine_id": "m1", "persona_started_sessions_only": true}); err != nil {
		t.Fatal(err)
	}
	if initial := listedSessions(t, n); len(initial) != 1 || initial[0].SessionID != owned {
		t.Fatalf("bad initial list: %+v", initial)
	}
	for i := 0; i < 80; i++ {
		writeHistoryTranscript(t, dir, fmt.Sprintf("22222222-0000-4000-8000-%012d", i), "External work", now.Add(-time.Duration(i+1)*time.Second))
	}
	forgetOfflineScan()
	filtered := listedSessions(t, n)
	hist := historyCall(t, n, map[string]any{"since": now.Add(-24 * time.Hour).Format(time.RFC3339Nano), "source": "claude"})
	t.Logf("filtered current rows before 80 external chats=1; afterwards=%d; filtered history rows=%d", len(filtered), len(hist.Rows))
	if len(filtered) != 1 || filtered[0].SessionID != owned {
		t.Fatal("new hidden chats displaced the only Persona session")
	}
}

func TestPersonaStartedSessionsKeepRuntimeAliasOfFork(t *testing.T) {
	n, _ := runtimeNode(t)
	const external = "11111111-0000-4000-8000-000000000002"
	dir := filepath.Join(n.home, ".claude", "projects", "-src-app")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	writeHistoryTranscript(t, dir, external, "Terminal work", time.Now().Add(-time.Minute))
	raw, err := nodeCall(t, n, "session.fork", map[string]string{"session_id": external})
	if err != nil {
		t.Fatal(err)
	}
	var fork struct {
		ID string `json:"session_id"`
	}
	if err := json.Unmarshal(raw, &fork); err != nil || fork.ID == "" {
		t.Fatal(string(raw), err)
	}
	if _, err := nodeCall(t, n, "node.configure", map[string]any{"persona_started_sessions_only": true}); err != nil {
		t.Fatal(err)
	}
	if rows := listedSessions(t, n); len(rows) != 1 || rows[0].SessionID != fork.ID {
		t.Fatal("fixture branch not listed", rows)
	}
	rt := dialRuntime(t, n, paseoHello())
	const rid = "paseo-a1"
	if err := rt.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{{"session_id": rid, "transcript": fork.ID, "agent": "claude", "status": "working", "cwd": "/src/app"}}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "runtime claimed fork", func() bool { return n.runtimes.TranscriptOf(rid) == fork.ID })
	filtered := listedSessions(t, n)
	if _, err := nodeCall(t, n, "node.configure", map[string]any{"persona_started_sessions_only": false}); err != nil {
		t.Fatal(err)
	}
	unfiltered := listed(t, n)
	t.Logf("filtered count before runtime takeover=1; after takeover=%d; default runtime entry=%s status=%s", len(filtered), unfiltered[rid].SessionID, unfiltered[rid].Status)
	if len(filtered) != 1 {
		t.Fatal("Persona-created branch disappeared after the runtime listed its transcript under its own ID")
	}
}

func TestPersonaStartedSessionsKeepShortForkAfterReconnect(t *testing.T) {
	n, _ := runtimeNode(t)
	dir := filepath.Join(n.home, ".claude", "projects", "-src-app")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	const source = "11111111-0000-4000-8000-000000000002"
	if err := os.WriteFile(filepath.Join(dir, source+".jsonl"), []byte(strings.ReplaceAll(forkLines, "\"S\"", "\""+source+"\"")), 0600); err != nil {
		t.Fatal(err)
	}
	raw, err := nodeCall(t, n, "session.fork", map[string]string{"session_id": source, "at_item_id": "a1#0"})
	if err != nil {
		t.Fatal(err)
	}
	var fork struct {
		ID string `json:"session_id"`
	}
	if err := json.Unmarshal(raw, &fork); err != nil || fork.ID == "" {
		t.Fatal(string(raw), err)
	}
	const opt = "persona_started_sessions_only"
	if _, err := nodeCall(t, n, "node.configure", map[string]any{"machine_id": "m1", opt: true}); err != nil {
		t.Fatal(err)
	}
	if before := listedSessions(t, n); len(before) != 1 || before[0].SessionID != fork.ID {
		t.Fatalf("unexpected initial list: %+v", before)
	}
	// Either copy's mtime can land in the query's own millisecond, which an implicit exclusive end omits.
	now := time.Now().UTC()
	query := map[string]any{"source": "claude", "since": now.Add(-time.Hour), "until": now.Add(time.Hour)}
	if prior := historyCall(t, n, query).Rows; len(prior) != 1 || prior[0].Session.SessionID != fork.ID {
		t.Fatalf("unexpected initial history rows=%d", len(prior))
	}
	st, ok := recordtest.Get(n.state, fork.ID)
	if !ok {
		t.Fatal("missing saved fork state")
	}
	data, err := os.ReadFile(filepath.Join(dir, fork.ID+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}

	next, hub := runtimeNode(t)
	nextDir := filepath.Join(next.home, ".claude", "projects", "-src-app")
	if err := os.MkdirAll(nextDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nextDir, fork.ID+".jsonl"), data, 0600); err != nil {
		t.Fatal(err)
	}
	hub.mu.Lock()
	hub.answer = func(m string, _ json.RawMessage) (any, error, bool) {
		if m == "state.load" {
			return map[string]any{"sessions": map[string]recordtest.Row{fork.ID: st}}, nil, true
		}
		return nil, nil, false
	}
	hub.mu.Unlock()
	if !next.loadState(t.Context()) {
		t.Fatal("failed to restore hub state")
	}
	if _, err := nodeCall(t, next, "node.configure", map[string]any{"machine_id": "m1", opt: true}); err != nil {
		t.Fatal(err)
	}
	rows := listedSessions(t, next)
	hist := historyCall(t, next, query).Rows
	if len(rows) != 1 || rows[0].SessionID != fork.ID || len(hist) != 1 || hist[0].Session.SessionID != fork.ID {
		t.Fatalf("missing or wrong restored branch (%d bytes): current=%d history=%d", len(data), len(rows), len(hist))
	}
}

func TestPersonaStartedSessionsHideExternalClaudeResume(t *testing.T) {
	n, f, home := herdrNode(t)
	noPaneEnv(t)
	outsideSession(t, home, startID)
	if row := byID(listSessions(t, n))[startID]; row.SessionID != startID || row.StartedByPersona {
		t.Fatalf("fixture should be a discovered external session: %s, Persona=%v", row.SessionID, row.StartedByPersona)
	}

	f.reset()
	f.reply("workspace.list", map[string]any{"workspaces": []any{}})
	f.reply("workspace.create", map[string]any{"workspace": map[string]any{"workspace_id": "w7"},
		"tab": map[string]any{"tab_id": "w7:t1"}, "root_pane": map[string]any{"pane_id": "w7:p1"}})
	startHerdr(f, "w7:p1", proto.StatusDone)
	f.setScreen("w7:p1", screenFixture(t, "claude-2.1.312-empty-162.txt"))
	res, err := request(t, n, "session.start", map[string]any{"resume_session_id": startID})
	if err != nil {
		t.Fatal(err)
	}
	if row := decodeSessions(t, []any{res["session"]})[0]; row.SessionID != startID {
		t.Fatalf("expected resume of the same external id, got %q", row.SessionID)
	}
	typedResume := false
	for _, call := range f.calls() {
		if call.Method == "pane.send_input" && strings.Contains(str(call.Params["text"]), "--resume "+startID) {
			typedResume = true
		}
	}
	if !typedResume {
		t.Fatalf("expected Claude --resume of the external session, got %v", f.trace())
	}
	if _, err := request(t, n, "node.configure", map[string]any{"machine_id": "m1", "persona_started_sessions_only": true}); err != nil {
		t.Fatal(err)
	}
	live := byID(listSessions(t, n))[startID]
	history, err := request(t, n, "sessions.history", map[string]any{
		"since": time.Now().Add(-2 * time.Hour).Format(time.RFC3339Nano), "source": "claude",
	})
	if err != nil {
		t.Fatal(err)
	}
	inHistory := false
	for _, raw := range history["rows"].([]any) {
		row := raw.(map[string]any)
		if row["session"].(map[string]any)["session_id"] == startID {
			inHistory = true
		}
	}
	if live.SessionID != "" || inHistory {
		t.Fatalf("resumed external session %s appeared in opt-in inventory=%v (started_by_persona=%v), history=%v; want absent from both", startID, live.SessionID != "", live.StartedByPersona, inHistory)
	}
}

func TestPersonaStartedSessionsKeepRuntimeTranscriptHistory(t *testing.T) {
	n, _ := runtimeNode(t)
	const transcriptID = "11111111-0000-4000-8000-000000000055"
	const runtimeID = "companion-started"
	project := filepath.Join(n.home, ".claude", "projects", "-src-app")
	if err := os.MkdirAll(project, 0700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	writeHistoryTranscript(t, project, transcriptID, "Persona created this", now.Add(-time.Minute))
	r := dialRuntime(t, n, dshHello())
	r.mu.Lock()
	r.answer = func(method string, _ json.RawMessage) (any, error) {
		return map[string]any{"session": map[string]any{"session_id": runtimeID, "transcript": transcriptID, "cwd": "/src/app", "launcher": "dsh", "status": "idle"}}, nil
	}
	r.mu.Unlock()
	waitFor(t, "companion launcher", func() bool { return n.runtimes.launcherRuntime("dsh") != nil })
	recorded := 0
	recordtest.OnSave(n.state, func(string, recordtest.Row) {
		if recorded++; n.runtimes.mu.TryLock() {
			n.runtimes.mu.Unlock()
			t.Error("the start was recorded after the registry let go of the session")
		}
		if !n.state.OwnsLaunch(transcriptID) {
			t.Error("the record is sent before its transcript names it")
		}
	})
	if _, err := nodeCall(t, n, "session.start", map[string]any{"launcher": "dsh", "cwd": "/src/app"}); err != nil || recorded != 1 {
		t.Fatalf("start: %v, recorded %d times", err, recorded)
	}
	recordtest.OnSave(n.state, nil)
	query := map[string]any{"source": "claude", "since": now.Add(-time.Hour).Format(time.RFC3339Nano)}
	before := historyCall(t, n, query)
	t.Logf("unfiltered source=claude history rows=%d", len(before.Rows))
	if len(before.Rows) != 1 {
		t.Fatalf("setup: expected one transcript: %+v", before)
	}
	if _, err := nodeCall(t, n, "node.configure", map[string]any{"persona_started_sessions_only": true}); err != nil {
		t.Fatal(err)
	}
	after := historyCall(t, n, query)
	t.Logf("filtered source=claude history rows=%d", len(after.Rows))
	if len(after.Rows) != 1 {
		t.Fatalf("Persona-created runtime session's local transcript disappeared: got %d rows, want 1", len(after.Rows))
	}
}
