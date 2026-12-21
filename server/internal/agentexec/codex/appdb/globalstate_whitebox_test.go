package appdb_test

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/codex/appdb"
	"github.com/nwverse/persona/server/internal/agentexec/codex/codexdesktop"
)

// The global-state SQLite override/fallback suites moved verbatim from
// server/internal/node/codex_global_state_sqlite_test.go (#33387, W10-1a3).
// They exercise the same appdb reader + Catalog cache and the
// codexdesktop.BuildAppState projection the node loadCodexAppState adapter uses.

const globalStateSQLiteSchema = `CREATE TABLE settings (
	scope TEXT NOT NULL,
	key TEXT NOT NULL,
	value TEXT NOT NULL,
	PRIMARY KEY (scope, key)
) WITHOUT ROWID;`

func writeGlobalStateSQLite(t *testing.T, home string, global map[string]any) string {
	t.Helper()
	sqlite := coreProjectSQLite(t)
	p := filepath.Join(home, appdb.GlobalStateSQLiteName)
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
	cmd := exec.Command(sqlite, p)
	cmd.Stdin = strings.NewReader(sql.String())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("sqlite3 global state: %v: %s", err, out)
	}
	return p
}

func appStateBuild(t *testing.T, snap appdb.Snapshot) codexdesktop.AppStateBuild {
	t.Helper()
	return codexdesktop.BuildAppState(snap, 1000)
}

func TestCodexGlobalStateSQLiteOverridesStaleJSON(t *testing.T) {
	h := newProjectHarness(t)
	home := t.TempDir()
	const (
		threadAssigned    = "019a0000-0000-7000-8000-000000000101"
		threadProjectless = "019a0000-0000-7000-8000-000000000102"
		threadUnread      = "019a0000-0000-7000-8000-000000000103"
		threadCleared     = "019a0000-0000-7000-8000-000000000104"
		threadStaleOnly   = "019a0000-0000-7000-8000-000000000105"
	)

	// Stale JSON frozen before Codex Desktop moved global state into SQLite.
	dbProjectState(t, home, map[string]any{
		"local-projects":             map[string]appdb.CodexAppProject{"stale": appdb.NewCodexAppProject("Stale JSON", nil)},
		"project-order":              []string{"stale"},
		"projectless-thread-ids":     []string{threadStaleOnly},
		"thread-project-assignments": map[string]any{threadAssigned: map[string]string{"projectId": "stale"}},
		"electron-thread-read-state-v1": map[string]any{
			"version": 1,
			"unreadByIdentity": map[string]any{
				"acct": map[string]any{"local:h": []string{threadStaleOnly}},
			},
		},
	})

	// Current SQLite global state with owner-scoped migration marker.
	ownerMigrationKey := "electron-owner-value:app-server-projects-migration-by-host:owner-hash"
	writeGlobalStateSQLite(t, home, map[string]any{
		"local-projects": map[string]appdb.CodexAppProject{
			"legacy": appdb.NewCodexAppProject("Old SQLite Name", []string{filepath.Join(home, "alpha")}),
			"second": appdb.NewCodexAppProject("Beta", []string{filepath.Join(home, "beta")}),
		},
		"project-order":          []string{"second", "legacy"},
		"projectless-thread-ids": []string{threadProjectless},
		"thread-project-assignments": map[string]any{
			threadAssigned: map[string]string{"projectKind": "local", "projectId": "legacy"},
			threadCleared:  map[string]string{"projectKind": "local", "projectId": "legacy"},
		},
		"electron-thread-read-state-v1": map[string]any{
			"version": 1,
			"unreadByIdentity": map[string]any{
				"acct": map[string]any{
					"local:h":  []string{threadUnread},
					"remote:x": []string{threadAssigned},
				},
			},
		},
		"app-server-project-id-by-legacy-project-id-by-host": map[string]any{
			"local:" + home: map[string]string{"legacy": "native"},
		},
		ownerMigrationKey: map[string]any{
			"local:" + home: appdb.NewMigration(true, true, nil),
		},
	})
	dbProjectSQL(t, home, dbNativeProjectSchema+dbNativeProjectThreadSchema+
		`INSERT INTO projects VALUES ('native', 'Renamed Native', 0);`+
		`INSERT INTO threads VALUES ('`+threadCleared+`', NULL, 0);`)

	snap, err := h.snapshot(home)
	if err != nil {
		t.Fatal(err)
	}
	if _, hasStale := snap.Projects()["stale"]; hasStale {
		t.Fatalf("stale JSON project leaked into SQLite snapshot: %+v", snap.Projects())
	}
	if !reflect.DeepEqual(snap.Order(), []string{"legacy", "second"}) || snap.Projects()["legacy"].Name() != "Renamed Native" {
		t.Fatalf("projects/order = %+v, %v", snap.Projects(), snap.Order())
	}

	app := appStateBuild(t, snap)
	assigned, projectless, unread := app.Assigned(), app.Projectless(), app.Unread()
	if assigned[threadAssigned] != "legacy" || !containsString(app.Sidebar(), threadAssigned) {
		t.Fatalf("assigned thread from sqlite = %q, listed=%v", assigned[threadAssigned], app.Sidebar())
	}
	if !projectless[threadProjectless] || !containsString(app.Sidebar(), threadProjectless) {
		t.Fatalf("projectless thread from sqlite missing: %+v", projectless)
	}
	if !unread[threadUnread] || unread[threadStaleOnly] || unread[threadAssigned] {
		t.Fatalf("unread threads = %+v", unread)
	}
	if containsString(app.Sidebar(), threadStaleOnly) {
		t.Fatal("stale JSON thread leaked when SQLite global state is present")
	}
	if assigned[threadCleared] != "" || !projectless[threadCleared] {
		t.Fatalf("owner-scoped migration marker did not clear unassigned thread: assigned=%q projectless=%v",
			assigned[threadCleared], projectless)
	}

	// Unchanged SQLite global state must not be re-read after the cache refresh window.
	h.expire(home)
	again, err := h.snapshot(home)
	if err != nil || again.Revision() != snap.Revision() {
		t.Fatalf("unchanged sqlite global state re-read: rev %d -> %d, err=%v", snap.Revision(), again.Revision(), err)
	}

	// Updating SQLite global state refreshes immediately.
	const threadAdded = "019a0000-0000-7000-8000-000000000106"
	writeGlobalStateSQLite(t, home, map[string]any{
		"local-projects":         map[string]appdb.CodexAppProject{"second": appdb.NewCodexAppProject("Beta Updated", nil)},
		"projectless-thread-ids": []string{threadProjectless, threadAdded},
	})
	updatedSnap, err := h.snapshot(home)
	if err != nil || updatedSnap.Revision() == snap.Revision() {
		t.Fatalf("updated sqlite global state did not refresh: rev %d -> %d", snap.Revision(), updatedSnap.Revision())
	}
	updatedApp := appStateBuild(t, updatedSnap)
	if !containsString(updatedApp.Sidebar(), threadAdded) || updatedSnap.Projects()["second"].Name() != "Beta Updated" {
		t.Fatalf("updated app state = %+v", updatedApp)
	}

	// Corrupting SQLite global state keeps the last good snapshot instead of silently reverting to stale JSON.
	sqlite := coreProjectSQLite(t)
	cmd := exec.Command(sqlite, filepath.Join(home, appdb.GlobalStateSQLiteName),
		`UPDATE settings SET value = '{bad json' WHERE scope = 'global' AND key = 'local-projects';`)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("corrupt sqlite: %v: %s", err, out)
	}
	if kept, err := h.snapshot(home); err == nil || kept.Projects()["second"].Name() != "Beta Updated" {
		t.Fatalf("corrupt sqlite did not keep last snapshot: %+v, err=%v", kept, err)
	}
}

func containsString(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

func TestCodexGlobalStateSQLiteWithoutJSONAndFallbacks(t *testing.T) {
	t.Run("sqlite only without json", func(t *testing.T) {
		h := newProjectHarness(t)
		home := t.TempDir()
		const sharedThread = "019a0000-0000-7000-8000-000000000201"
		writeGlobalStateSQLite(t, home, map[string]any{
			"local-projects":             map[string]appdb.CodexAppProject{"p1": appdb.NewCodexAppProject("SQLite Only", nil)},
			"thread-project-assignments": map[string]any{sharedThread: map[string]string{"projectKind": "local", "projectId": "p1"}},
		})
		rollout := filepath.Join(home, sharedThread+".jsonl")
		if err := os.WriteFile(rollout, []byte(`{"type":"session_meta","payload":{"originator":"persona","source":"vscode"}}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		snap, err := h.snapshot(home)
		if err != nil {
			t.Fatal(err)
		}
		if snap.Projects()["p1"].Name() != "SQLite Only" {
			t.Fatalf("sqlite-only project missing: %+v", snap.Projects())
		}
	})

	t.Run("missing sqlite3 falls back to json and recovers", func(t *testing.T) {
		home := t.TempDir()
		dbProjectState(t, home, map[string]any{
			"local-projects": map[string]appdb.CodexAppProject{"json": appdb.NewCodexAppProject("From JSON", nil)},
		})
		writeGlobalStateSQLite(t, home, map[string]any{
			"local-projects": map[string]appdb.CodexAppProject{"sqlite": appdb.NewCodexAppProject("From SQLite", nil)},
		})
		missing := func() (string, error) { return "", exec.ErrNotFound }
		// With the resolver reporting sqlite3 absent, the SQLite reader is a
		// non-found source and the JSON state wins.
		snap, err := appdb.ReadDesktopSnapshot(context.Background(), home,
			filepath.Join(home, appdb.GlobalStateSQLiteName), filepath.Join(home, appdb.GlobalStateJSONName),
			dbStatePath(home), missing)
		if err != nil {
			t.Fatal(err)
		}
		if snap.Projects()["json"].Name() != "From JSON" {
			t.Fatalf("fallback without sqlite3 = %+v", snap.Projects())
		}
		// The node cache re-resolves on recovery; here a real resolver reads the SQLite source.
		h := newProjectHarness(t)
		h.catalog = appdb.NewCatalog(5*time.Second, func() time.Time { return time.Now() },
			func(ctx context.Context, home string) (appdb.Snapshot, error) {
				return appdb.ReadDesktopSnapshot(ctx, home,
					filepath.Join(home, appdb.GlobalStateSQLiteName), filepath.Join(home, appdb.GlobalStateJSONName),
					dbStatePath(home), func() (string, error) { return h.sqlite, nil })
			}, dbStamp)
		recovered, err := h.snapshot(home)
		if err != nil {
			t.Fatal(err)
		}
		if recovered.Projects()["sqlite"].Name() != "From SQLite" {
			t.Fatalf("did not recover to sqlite when sqlite3 returned: %+v", recovered.Projects())
		}
	})

	t.Run("sqlite without settings table falls back to json", func(t *testing.T) {
		home := t.TempDir()
		dbProjectState(t, home, map[string]any{
			"local-projects": map[string]appdb.CodexAppProject{"json": appdb.NewCodexAppProject("From JSON", nil)},
		})
		sqlite := coreProjectSQLite(t)
		cmd := exec.Command(sqlite, filepath.Join(home, appdb.GlobalStateSQLiteName), `CREATE TABLE unrelated (id INTEGER);`)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("sqlite3 unrelated: %v: %s", err, out)
		}
		snap, err := appdb.ReadDesktopSnapshot(context.Background(), home,
			filepath.Join(home, appdb.GlobalStateSQLiteName), filepath.Join(home, appdb.GlobalStateJSONName),
			dbStatePath(home), func() (string, error) { return sqlite, nil })
		if err != nil {
			t.Fatal(err)
		}
		if snap.Projects()["json"].Name() != "From JSON" {
			t.Fatalf("missing settings table did not fall back to JSON: %+v", snap.Projects())
		}
	})

	t.Run("wal mode without shm reads cleanly", func(t *testing.T) {
		home := t.TempDir()
		dbPath := writeGlobalStateSQLite(t, home, map[string]any{
			"local-projects": map[string]appdb.CodexAppProject{"wal": appdb.NewCodexAppProject("WAL Project", nil)},
		})
		sqlite := coreProjectSQLite(t)
		cmd := exec.Command(sqlite, dbPath, `PRAGMA journal_mode=WAL;`)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("enable wal: %v: %s", err, out)
		}
		// Closing sqlite3 removes -wal and -shm while leaving the WAL header bytes in the main file.
		_ = os.Remove(dbPath + "-shm")
		_ = os.Remove(dbPath + "-wal")
		snap, err := appdb.ReadDesktopSnapshot(context.Background(), home, dbPath,
			filepath.Join(home, appdb.GlobalStateJSONName), dbStatePath(home), func() (string, error) { return sqlite, nil })
		if err != nil {
			t.Fatal(err)
		}
		if snap.Projects()["wal"].Name() != "WAL Project" {
			t.Fatalf("wal global state without shm = %+v", snap.Projects())
		}
	})
}
