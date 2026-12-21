package node

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Shared fixtures for the Codex Desktop project/global-state suites. The
// pure reader/cache rules live in agentexec/codex/appdb; these writers seed
// the on-disk JSON/SQLite sources the node-bound tests use (#33387, W10-1a3).
// The moved appdb suites carry their own equivalent fixtures because the
// execution-domain core cannot import the node package.

const nativeProjectSchema = `CREATE TABLE projects (id TEXT PRIMARY KEY, name TEXT NOT NULL, position INTEGER);
CREATE TABLE project_roots (project_id TEXT NOT NULL, position INTEGER NOT NULL, path TEXT NOT NULL);`

const nativeProjectThreadSchema = `CREATE TABLE threads (id TEXT PRIMARY KEY, project_id TEXT, archived INTEGER NOT NULL DEFAULT 0);`

func projectState(t *testing.T, home string, state any) string {
	t.Helper()
	b, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(home, ".codex-global-state.json")
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func projectSQL(t *testing.T, home, sql string) string {
	t.Helper()
	p := filepath.Join(home, "state_5.sqlite")
	cmd := exec.Command(sqlite3WithJSON(t), p)
	// Read SQL as UTF-8 bytes; Windows sqlite builds may decode command-line SQL with the active code page.
	cmd.Stdin = strings.NewReader(sql)
	hideCodexSQLiteWindow(cmd)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("sqlite3: %v: %s", err, out)
	}
	return p
}

// expireProjectCatalog makes the next catalog read reconsider its refresh
// window. The source stamp is retained, so an unchanged healthy catalog is
// still served from the cache exactly as before.
func expireProjectCatalog(home string) {
	codexProjectCatalog.Expire(home)
}
