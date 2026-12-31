package node

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/appdb"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/codexapptest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sqlitecli"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// Universal codexapp shard helpers (Refs #33387); helpers only, no Test/Benchmark/Fuzz/Example.

func projectSQL(t *testing.T, home, sql string) string {
	t.Helper()
	p := filepath.Join(home, "state_5.sqlite")
	cmd := exec.Command(sqlite3WithJSON(t), p)
	// Read SQL as UTF-8 bytes; Windows sqlite builds may decode command-line SQL with the active code page.
	cmd.Stdin = strings.NewReader(sql)
	sqlitecli.HideWindow(cmd)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("sqlite3: %v: %s", err, out)
	}
	return p
}

// fixtureCodexIndex gives a fixture node's Codex home index room to finish a cold scan of a healthy test home, which can
// invoke several sqlite3 subprocesses (desktop projects and sidebar threads). Under multi-shard CPU contention that
// scan can outlast the production 100ms/300ms budgets, and a list that stops waiting leaves the home's threads out of
// its rows (#15981, #15990). Stall-isolation tests use boundedTestNode to keep the production budgets.
func fixtureCodexIndex(r *codexRegistry) {
	r.index = codexhome.NewHomeIndex(5*time.Second, 5*time.Second, 0)
}

const (
	appChat     = "019a0000-0000-7000-8000-000000000001" // in a project; its rollout is gone
	appOld      = "019a0000-0000-7000-8000-000000000002" // without a project; its rollout is older than two weeks
	appDeleted  = "019a0000-0000-7000-8000-000000000003" // still in the sidebar's list, deleted from the database
	appArchived = "019a0000-0000-7000-8000-000000000004"
	appExec     = "019a0000-0000-7000-8000-000000000005" // in the database, not in the sidebar
	appMigrated = "019a0000-0000-7000-8000-000000000006" // in the database only: the migrated App writes no legacy keys
)

const codexAppSchema = `CREATE TABLE threads (id TEXT PRIMARY KEY, rollout_path TEXT NOT NULL, created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL, source TEXT NOT NULL, cwd TEXT NOT NULL, title TEXT NOT NULL,
	archived INTEGER NOT NULL DEFAULT 0, updated_at_ms INTEGER, name TEXT, originator TEXT);`

// writeCodexApp writes the App's sidebar (appChat in project Alpha at project; appOld, appDeleted and appArchived without
// one) and runs sql against its state database in home.
func writeCodexApp(t *testing.T, home, project, sql string) {
	t.Helper()
	state := fmt.Sprintf(`{"projectless-thread-ids": [%q, %q, %q, "not-an-id"],
		"thread-project-assignments": {%q: {"projectKind": "local", "projectId": "p1"}},
		"local-projects": {"p1": {"name": "Alpha", "rootPaths": [%q]}}}`, appOld, appDeleted, appArchived, appChat, project)
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".codex-global-state.json"), []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
	sqliteWrite(t, filepath.Join(home, "state_5.sqlite"), sql)
	appdb.StateRows.Reset()
}

func codexAppRow(id, rollout, cwd, name string, updated time.Time, archived int, originator ...string) string {
	q := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
	o := "Codex Desktop"
	if len(originator) > 0 {
		o = originator[0]
	}
	return fmt.Sprintf("INSERT INTO threads VALUES (%s, %s, 0, %d, 'vscode', %s, 'auto title', %d, %d, %s, %s);",
		q(id), q(rollout), updated.Unix(), q(cwd), archived, updated.UnixMilli(), q(name), q(o))
}

// writeAppRollout writes a Codex App rollout (originator Codex Desktop) under home, last written at written.
func writeAppRollout(t *testing.T, home, id, cwd string, written time.Time) string {
	return codexapptest.WriteAppRollout(t, home, id, cwd, written)
}

func rowsByThread(rows []proto.Session) map[string]proto.Session {
	out := map[string]proto.Session{}
	for _, s := range rows {
		out[s.SourceThreadID] = s
	}
	return out
}

// codexHistoryNode is a herdr node whose ~/.codex has one rollout, of a Codex CLI started outside Persona in cwd and
// since closed: listed as a Codex history row.
func codexHistoryNode(t *testing.T) (*Node, *fakeHerdr, string) {
	t.Helper()
	n, f, home := herdrNode(t)
	cwd := mkdir(t, filepath.Join(home, "proj"))
	day := time.Now()
	dir := mkdir(t, filepath.Join(home, ".codex", "sessions", day.Format("2006"), day.Format("01"), day.Format("02")))
	meta, _ := json.Marshal(map[string]any{"timestamp": day.UTC().Format(time.RFC3339Nano), "type": "session_meta",
		"payload": map[string]any{"id": startThread, "cwd": cwd, "originator": "codex-tui", "source": "cli"}})
	if err := os.WriteFile(filepath.Join(dir, "rollout-2026-11-02T10-00-00-"+startThread+".jsonl"), append(meta, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	n.codices = newCodexRegistry()
	n.codices.scan = func() []codexProcess { return nil }
	n.codices.checked = func() ([]codexProcess, bool) { return nil, true }
	fixtureCodexIndex(n.codices)
	n.configureCodex(proto.CodexConfig{}) // ~/.codex is the legacy home: its thread ids are the session ids
	return n, f, cwd
}

func forgetMetas(n *Node) {
	n.mu.Lock()
	n.transcriptMetaCache.Metas().Clear()
	n.mu.Unlock()
}

// codexAppNode is a node whose Codex home has the App's bus (one window owning nothing yet: the App opens a chat at
// codex://threads/<id> and owns it from then on), with the App's codex and its chat start faked.
func codexAppNode(t *testing.T) (*Node, *fakeCodexBus, *fakeCodexAppSeed, *[]string) {
	t.Helper()
	busHome, bus := startFakeCodexBus(t, "")
	n, _ := testNode(t)
	n.dir, n.home = t.TempDir(), filepath.Dir(busHome)
	n.transcriptMetaCache.ClearMetaAndScans()
	shellLaunchers(t)
	cli := writeExecutable(t, filepath.Join(t.TempDir(), "codex"), "#!/bin/sh\n")
	seed := &fakeCodexAppSeed{}
	opened := &[]string{}
	oldCLI, oldSeed, oldOpen := codexAppCLI, seedCodexAppChat, codexdesktop.OpenCodexThread
	codexAppCLI = func() (string, error) { return cli, nil }
	seedCodexAppChat = func(_ context.Context, cli, home, dir, title string) (string, error) {
		seed.mu.Lock()
		defer seed.mu.Unlock()
		if seed.fail != nil {
			return "", seed.fail
		}
		thread := newUUID()
		seed.seeds = append(seed.seeds, codexAppSeed{cli, home, dir, title, thread})
		writeCodexAppRollout(t, home, thread, codexAppClient, dir)
		bus.later = thread
		return thread, nil
	}
	var mu sync.Mutex
	codexdesktop.OpenCodexThread = func(thread string) error {
		mu.Lock()
		*opened = append(*opened, thread)
		mu.Unlock()
		bus.opened.Store(true)
		return nil
	}
	t.Cleanup(func() { codexAppCLI, seedCodexAppChat, codexdesktop.OpenCodexThread = oldCLI, oldSeed, oldOpen })
	return n, bus, seed, opened
}

func startCodexApp(t *testing.T, n *Node, params map[string]any) (proto.Session, error) {
	t.Helper()
	b, _ := json.Marshal(params)
	res, err := n.handle(context.Background(), "session.start", b)
	if err != nil {
		return proto.Session{}, err
	}
	out, _ := json.Marshal(res)
	var r struct {
		Session proto.Session `json:"session"`
	}
	if err := json.Unmarshal(out, &r); err != nil {
		t.Fatal(err)
	}
	return r.Session, nil
}

// cxModelsCache is the Codex home's models_cache.json in these tests: gpt-a takes low to high, gpt-b low, medium and
// max (low its default), gpt-c no level at all.
const cxModelsCache = `{"models":[
{"slug":"gpt-a","default_reasoning_level":"medium","supported_reasoning_levels":[{"effort":"low"},{"effort":"medium"},{"effort":"high"}]},
{"slug":"gpt-b","default_reasoning_level":"low","supported_reasoning_levels":[{"effort":"low"},{"effort":"medium"},{"effort":"max"}]},
{"slug":"gpt-c","supported_reasoning_levels":[]}]}`

// cxSettingsLine is the thread_settings_applied Codex writes when it applies model and effort ("" effort: null).
func cxSettingsLine(model, effort string) string {
	var e any
	if effort != "" {
		e = effort
	}
	b, _ := json.Marshal(map[string]any{"timestamp": time.Now().UTC().Format(time.RFC3339Nano), "type": "event_msg",
		"payload": map[string]any{"type": "thread_settings_applied", "thread_id": cxID,
			"thread_settings": map[string]any{"model": model, "reasoning_effort": e, "approval_policy": "on-request"}}})
	return string(b)
}

type historyTurn struct {
	thread, id, status string
	ordinal            int
	errJSON            string
	items              [][2]string // kind, JSON
}

// writeCodexHistory inserts items in reverse order to exercise ordinal-based reads.
func writeCodexHistory(t *testing.T, home string, turns []historyTurn) {
	t.Helper()
	q := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
	var b strings.Builder
	b.WriteString(`CREATE TABLE IF NOT EXISTS thread_turns (thread_id TEXT NOT NULL, turn_id TEXT NOT NULL, rollout_ordinal INTEGER NOT NULL,
		status TEXT NOT NULL, error_json TEXT, duration_ms INTEGER, PRIMARY KEY (thread_id, turn_id));
		CREATE TABLE IF NOT EXISTS thread_items (thread_id TEXT NOT NULL, turn_id TEXT NOT NULL, item_id TEXT NOT NULL,
		rollout_ordinal INTEGER NOT NULL, created_at_ms INTEGER NOT NULL, item_json TEXT NOT NULL, item_type TEXT NOT NULL DEFAULT '',
		PRIMARY KEY (thread_id, turn_id, item_id)); DELETE FROM thread_turns; DELETE FROM thread_items;`)
	n := 0
	var rows []string
	for _, turn := range turns {
		errJSON := "NULL"
		if turn.errJSON != "" {
			errJSON = q(turn.errJSON)
		}
		fmt.Fprintf(&b, "INSERT INTO thread_turns VALUES (%s, %s, %d, %s, %s, 1200);", q(turn.thread), q(turn.id), turn.ordinal, q(turn.status), errJSON)
		for _, it := range turn.items {
			// Item ids sort against their ordinals (z…a): neither the rows' order nor the key's is the history's.
			rows = append(rows, fmt.Sprintf("INSERT INTO thread_items VALUES (%s, %s, 'i%04d', %d, %d, %s, %s);", q(turn.thread), q(turn.id), 9999-n, n,
				time.Date(2026, 11, 1, 10, 0, n, 0, time.UTC).UnixMilli(), q(it[1]), q(it[0])))
			n++
		}
	}
	for i := len(rows) - 1; i >= 0; i-- {
		b.WriteString(rows[i])
	}
	sqliteWrite(t, filepath.Join(home, "thread_history_1.sqlite"), b.String())
}

func userItem(id, text string) [2]string {
	return [2]string{"userMessage", fmt.Sprintf(`{"type":"userMessage","id":%q,"content":[{"type":"text","text":%q,"text_elements":[]}]}`, id, text)}
}

func answerItem(id, text string) [2]string {
	return [2]string{"agentMessage", fmt.Sprintf(`{"type":"agentMessage","id":%q,"text":%q,"phase":"final_answer"}`, id, text)}
}

func historyText(list []proto.Item) string {
	var parts []string
	for _, it := range list {
		parts = append(parts, it.Role+":"+string(it.Kind)+":"+it.Text)
	}
	return strings.Join(parts, " | ")
}

func statOf(t *testing.T, p string) os.FileInfo {
	t.Helper()
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// readChat lists the chats and reads one's transcript afresh.
func readChat(t *testing.T, n *Node, thread string) (string, string) {
	t.Helper()
	var id string
	for _, s := range n.codexSessions(map[string]bool{}) {
		if s.SourceThreadID == thread {
			id = s.SessionID
		}
	}
	f, err := n.file(id)
	if err != nil {
		return id, ""
	}
	got, err := f.Refresh()
	if err != nil {
		t.Fatal(err)
	}
	return id, historyText(got)
}

// --- W10-1e5 codex cluster shared helpers (Refs #33387) ---
// Moved, not copied, from codex* shard-tagged test files so every shard compiles them.

// fakeCodexAppSeed stands in for the App's codex starting a chat: it records what it was asked and writes the chat's
// rollout (as thread/name/set has the app-server do) under the App's home, with the originator Persona's chats carry.
type fakeCodexAppSeed struct {
	mu    sync.Mutex
	seeds []codexAppSeed
	fail  error
}

type codexAppSeed struct{ cli, home, dir, title, thread string }

func (f *fakeCodexAppSeed) seeded() []codexAppSeed {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]codexAppSeed(nil), f.seeds...)
}

func writeCodexAppRollout(t *testing.T, home, thread, originator, cwd string) string {
	t.Helper()
	dir := filepath.Join(home, "sessions", "2026", "11", "12")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "rollout-2026-11-12T09-00-00-"+thread+".jsonl")
	meta := fmt.Sprintf(`{"timestamp":"2026-11-12T09:00:00Z","type":"session_meta","payload":{"id":%q,"originator":%q,"source":"vscode","cwd":%q}}`, thread, originator, cwd)
	if err := os.WriteFile(p, []byte(meta+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}
