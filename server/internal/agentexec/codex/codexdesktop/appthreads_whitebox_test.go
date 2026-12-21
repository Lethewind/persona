package codexdesktop

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The app-source discovery suite moved from the node root
// codex_appdb_sources_test.go (#33387, W10-1a2). It exercises the real
// sqlite3 CLI against synthetic state_5.sqlite databases; the discovery
// filter and source classification are node-free rules now owned by
// codexdesktop.ReadDiscoverableAppThreads. Assertions are unchanged.

const coreAppSchema = `CREATE TABLE threads (id TEXT PRIMARY KEY, rollout_path TEXT NOT NULL, created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL, source TEXT NOT NULL, cwd TEXT NOT NULL, title TEXT NOT NULL,
	archived INTEGER NOT NULL DEFAULT 0, updated_at_ms INTEGER, name TEXT, originator TEXT);`

func coreSQLiteWithJSON(t *testing.T) string {
	t.Helper()
	sqlite, err := exec.LookPath("sqlite3")
	if err != nil {
		t.Skip("no sqlite3 here: run these on a machine with sqlite3")
	}
	out, err := exec.Command(sqlite, "-json", ":memory:", "SELECT 1 AS n").CombinedOutput()
	if err != nil || !strings.Contains(string(out), `"n"`) {
		t.Skipf("sqlite3 at %s has no -json: %s", sqlite, strings.TrimSpace(string(out)))
	}
	return sqlite
}

func coreAppRow(id, cwd, name, origin string, updated time.Time, archived int) string {
	q := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
	return fmt.Sprintf("INSERT INTO threads VALUES (%s, '', 0, %d, 'vscode', %s, 'auto title', %d, %d, %s, %s);",
		q(id), updated.Unix(), q(cwd), archived, updated.UnixMilli(), q(name), q(origin))
}

func TestCodexAppMigratedDiscoveryKeepsDesktopAndTerminalSources(t *testing.T) {
	cases := []struct {
		name, origin, source string
		archived             int
		inferred, explicit   bool
	}{
		{name: "desktop conversation", origin: "Codex Desktop", source: "vscode", inferred: true},
		{name: "work conversation", origin: "codex_work_desktop", source: "vscode", inferred: true},
		{name: "desktop background run", origin: "Codex Desktop", source: "exec", explicit: true},
		{name: "work background run", origin: "codex_work_desktop", source: "exec"},
		{name: "subagent source", origin: "Codex Desktop", source: "subagent", inferred: true},
		{name: "spawned subagent", origin: "Codex Desktop", source: `{"subagent":{"thread_spawn":{"parent_thread_id":"parent","depth":1}}}`, inferred: true},
		{name: "work guardian", origin: "codex_work_desktop", source: `{"subagent":{"other":"guardian"}}`, inferred: true},
		{name: "CLI conversation", origin: "codex-tui", source: "cli", inferred: true, explicit: true},
		{name: "CLI vscode source", origin: "codex-tui", source: "vscode", inferred: true},
		{name: "desktop CLI source", origin: "Codex Desktop", source: "cli", inferred: true},
		{name: "trimmed CLI source", origin: "Codex Desktop", source: " cli ", inferred: true},
		{name: "SDK vscode source", origin: "codex_sdk_test", source: "vscode"},
		{name: "unknown source", origin: "Codex Desktop", source: "unknown"},
		{name: "unrelated object source", origin: "Codex Desktop", source: `{"kind":"job"}`},
		{name: "malformed subagent source", origin: "Codex Desktop", source: `{"subagent":`},
		{name: "empty source", origin: "Codex Desktop"},
		{name: "archived conversation", origin: "Codex Desktop", source: "vscode", archived: 1, explicit: true},
	}
	sqlite := coreSQLiteWithJSON(t)
	db := filepath.Join(t.TempDir(), "state_5.sqlite")
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
	var sql strings.Builder
	sql.WriteString(coreAppSchema)
	ids := make([]string, len(cases))
	var explicit []string
	for i, tc := range cases {
		id := fmt.Sprintf("019a0000-0000-7000-8000-%012d", i+1)
		ids[i] = id
		if tc.explicit {
			explicit = append(explicit, id)
		}
		sql.WriteString(coreAppRow(id, filepath.Dir(db), tc.name, tc.origin, time.Unix(1, 0), tc.archived))
		fmt.Fprintf(&sql, "UPDATE threads SET source = %s WHERE id = %s;", quote(tc.source), quote(id))
	}
	if out, err := exec.Command(sqlite, db, sql.String()).CombinedOutput(); err != nil {
		t.Fatalf("sqlite3: %v: %s", err, out)
	}
	resolve := func() (string, error) { return sqlite, nil }
	for _, withExplicit := range []bool{false, true} {
		t.Run(fmt.Sprintf("explicit_sidebar=%v", withExplicit), func(t *testing.T) {
			var sidebar []string
			if withExplicit {
				sidebar = explicit
			}
			got, err := ReadDiscoverableAppThreads(context.Background(), db, sidebar, resolve)
			if err != nil {
				t.Fatal(err)
			}
			wantCount := 0
			for i, tc := range cases {
				want := tc.archived == 0 && (tc.inferred || withExplicit && tc.explicit)
				if want {
					wantCount++
				}
				row, found := got[ids[i]]
				if found && (row.Originator() != tc.origin || row.Running() != (tc.origin == "codex-tui" || strings.TrimSpace(tc.source) == "cli")) {
					t.Errorf("%s origin/running = %q/%v", tc.name, row.Originator(), row.Running())
				}
				if found != want {
					t.Errorf("%s discovered = %v, want %v", tc.name, found, want)
				}
			}
			if len(got) != wantCount {
				t.Fatalf("discovered %d rows, want %d", len(got), wantCount)
			}
		})
	}
}

func TestCodexAppDatabaseWithoutOriginatorKeepsSidebar(t *testing.T) {
	sqlite := coreSQLiteWithJSON(t)
	db := filepath.Join(t.TempDir(), "state_5.sqlite")
	const appChat = "019a0000-0000-7000-8000-000000000001"
	setup := coreAppSchema + coreAppRow(appChat, "/w", "Old schema", "Codex Desktop", time.Now(), 0) +
		"ALTER TABLE threads DROP COLUMN originator;"
	if out, err := exec.Command(sqlite, db, setup).CombinedOutput(); err != nil {
		t.Fatalf("sqlite3: %v: %s", err, out)
	}
	rows, err := ReadDiscoverableAppThreads(context.Background(), db, []string{appChat}, func() (string, error) { return sqlite, nil })
	if err != nil || rows[appChat].Title() != "Old schema" {
		t.Fatalf("legacy sidebar = %+v, %v", rows, err)
	}
}
