// TestCodexGlobalStateSQLiteOverridesStaleJSON and
// TestCodexGlobalStateSQLiteWithoutJSONAndFallbacks moved verbatim to
// agentexec/codex/appdb/globalstate_whitebox_test.go (#33387, W10-1a3).

package node

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

const globalStateSQLiteSchema = `CREATE TABLE settings (
	scope TEXT NOT NULL,
	key TEXT NOT NULL,
	value TEXT NOT NULL,
	PRIMARY KEY (scope, key)
) WITHOUT ROWID;`

func writeGlobalStateSQLite(t *testing.T, home string, global map[string]any) string {
	t.Helper()
	p := filepath.Join(home, ".codex-global-state.sqlite")
	var sql strings.Builder
	sql.WriteString("CREATE TABLE IF NOT EXISTS settings (scope TEXT NOT NULL, key TEXT NOT NULL, value TEXT NOT NULL, PRIMARY KEY (scope, key)) WITHOUT ROWID;\n")
	sql.WriteString("DELETE FROM settings WHERE scope = 'global';\n")
	for k, v := range global {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		qk := "'" + strings.ReplaceAll(k, "'", "''") + "'"
		qv := "'" + strings.ReplaceAll(string(b), "'", "''") + "'"
		sql.WriteString("INSERT OR REPLACE INTO settings (scope, key, value) VALUES ('global', " + qk + ", " + qv + ");\n")
	}
	cmd := exec.Command(sqlite3WithJSON(t), p)
	cmd.Stdin = strings.NewReader(sql.String())
	hideCodexSQLiteWindow(cmd)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("sqlite3 global state: %v: %s", err, out)
	}
	return p
}

func TestCodexDesktopChatRecognizesUnarchivedStateDBThreadWithRollout(t *testing.T) {
	home, _ := startFakeCodexBus(t, "")
	if err := os.Remove(filepath.Join(home, ".codex-global-state.json")); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	const (
		activeDesktop    = "019a0000-0000-7000-8000-000000000301"
		activeWork       = "019a0000-0000-7000-8000-000000000302"
		archivedDesktop  = "019a0000-0000-7000-8000-000000000303"
		externalNoDBRow  = "019a0000-0000-7000-8000-000000000304"
		execRun          = "019a0000-0000-7000-8000-000000000305"
		subagentRun      = "019a0000-0000-7000-8000-000000000306"
		unlistedShared   = "019a0000-0000-7000-8000-000000000307"
		listedShared     = "019a0000-0000-7000-8000-000000000308"
		activeWithRollID = activeDesktop
	)

	cwd := t.TempDir()
	now := time.Now().Add(-time.Minute).Truncate(time.Millisecond)
	writeRollout := func(id, payload string) string {
		t.Helper()
		p := filepath.Join(home, id+".jsonl")
		if err := os.WriteFile(p, []byte(`{"type":"session_meta","payload":`+payload+"}\n"+
			`{"type":"event_msg","payload":{"type":"task_started"}}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}

	paths := map[string]string{
		activeDesktop:   writeRollout(activeDesktop, `{"id":"`+activeDesktop+`","cwd":"`+filepath.ToSlash(cwd)+`","originator":"Codex Desktop","source":"vscode","cli_version":"0.171.0-alpha.13.2"}`),
		activeWork:      writeRollout(activeWork, `{"id":"`+activeWork+`","cwd":"`+filepath.ToSlash(cwd)+`","originator":"codex_work_desktop","source":"vscode"}`),
		archivedDesktop: writeRollout(archivedDesktop, `{"id":"`+archivedDesktop+`","cwd":"`+filepath.ToSlash(cwd)+`","originator":"Codex Desktop","source":"vscode"}`),
		externalNoDBRow: writeRollout(externalNoDBRow, `{"id":"`+externalNoDBRow+`","cwd":"`+filepath.ToSlash(cwd)+`","originator":"Codex Desktop","source":"vscode"}`),
		execRun:         writeRollout(execRun, `{"id":"`+execRun+`","cwd":"`+filepath.ToSlash(cwd)+`","originator":"Codex Desktop","source":"exec"}`),
		subagentRun:     writeRollout(subagentRun, `{"id":"`+subagentRun+`","cwd":"`+filepath.ToSlash(cwd)+`","originator":"Codex Desktop","source":"vscode","thread_source":"subagent"}`),
		unlistedShared:  writeRollout(unlistedShared, `{"id":"`+unlistedShared+`","cwd":"`+filepath.ToSlash(cwd)+`","originator":"persona","source":"vscode"}`),
		listedShared:    writeRollout(listedShared, `{"id":"`+listedShared+`","cwd":"`+filepath.ToSlash(cwd)+`","originator":"persona","source":"vscode"}`),
	}

	// Global state is SQLite-only and lists only listedShared (not activeDesktop or activeWork).
	writeGlobalStateSQLite(t, home, map[string]any{
		"projectless-thread-ids": []string{listedShared},
	})
	projectSQL(t, home, codexAppSchema+
		codexAppRow(activeDesktop, paths[activeDesktop], cwd, "Resumed desktop chat", now, 0, "Codex Desktop")+
		codexAppRow(activeWork, paths[activeWork], cwd, "Work desktop chat", now, 0, "codex_work_desktop")+
		codexAppRow(archivedDesktop, paths[archivedDesktop], cwd, "Archived desktop chat", now, 1, "Codex Desktop")+
		codexAppRow(execRun, paths[execRun], cwd, "Exec run", now, 0, "Codex Desktop")+
		`UPDATE threads SET source = 'exec' WHERE id = '`+execRun+`';`+
		codexAppRow(subagentRun, paths[subagentRun], cwd, "Subagent", now, 0, "Codex Desktop")+
		codexAppRow(unlistedShared, paths[unlistedShared], cwd, "Unlisted shared", now, 0, "persona")+
		codexAppRow(listedShared, paths[listedShared], cwd, "Listed shared", now, 0, "persona"))
	codexAppDBs.Lock()
	clear(codexAppDBs.byHome)
	codexAppDBs.Unlock()

	for _, tc := range []struct {
		name, id string
		want     bool
	}{
		{"active Codex Desktop without thread_source", activeDesktop, true},
		{"active codex_work_desktop without thread_source", activeWork, true},
		{"archived Codex Desktop without thread_source", archivedDesktop, false},
		{"unlisted external process without state DB row", externalNoDBRow, false},
		{"exec run", execRun, false},
		{"subagent", subagentRun, false},
		{"unlisted shared stamp still needs sidebar", unlistedShared, false},
		{"listed shared stamp in sqlite", listedShared, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := codexDesktopChat(codexSource{home: home, thread: tc.id, path: paths[tc.id]})
			if got != tc.want {
				t.Fatalf("codexDesktopChat(%s) = %t, want %t", tc.id, got, tc.want)
			}
		})
	}

	// End-to-end session row check: active desktop chat with live app-server holder becomes writable Codex App row.
	n := remoteTestNode(t)
	n.home = filepath.Dir(home)
	n.configureCodex(proto.CodexConfig{})
	id := n.registerCodex(home, activeWithRollID, paths[activeWithRollID])
	n.codices.mu.Lock()
	if n.codices.liveRollouts == nil {
		n.codices.liveRollouts = map[string]string{}
	}
	n.codices.liveRollouts[id] = "app-server"
	n.codices.mu.Unlock()
	rows := rowsByThread(n.codexSessions(map[string]bool{}))
	row, ok := rows[activeWithRollID]
	if !ok {
		t.Fatalf("active desktop chat missing from codexSessions: %+v", rows)
	}
	if row.AgentName != "Codex App" || row.SpaceKind != "codex_app" || !row.Capabilities.Send || row.ReadOnlyReason != "" {
		t.Fatalf("active desktop chat misclassified as view-only: agent=%q space=%q send=%v reason=%q",
			row.AgentName, row.SpaceKind, row.Capabilities.Send, row.ReadOnlyReason)
	}
}
