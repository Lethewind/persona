package appdb_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/codex/appdb"
)

// These suites moved verbatim from server/internal/node/codex_projectsdb_test.go
// (#33387, W10-1a3). Every Test* name and assertion is preserved; only the
// node entry points (codexDesktopProjects / codexDesktopProjectSnapshot /
// readCodexNativeProjects) are replaced by the node-free appdb readers and the
// appdb.Catalog cache with injected sqlite3 program/clock ports.

const dbNativeProjectSchema = `CREATE TABLE projects (id TEXT PRIMARY KEY, name TEXT NOT NULL, position INTEGER);
CREATE TABLE project_roots (project_id TEXT NOT NULL, position INTEGER NOT NULL, path TEXT NOT NULL);`

const dbNativeProjectThreadSchema = `CREATE TABLE threads (id TEXT PRIMARY KEY, project_id TEXT, archived INTEGER NOT NULL DEFAULT 0);`

func dbProjectState(t *testing.T, home string, state any) string {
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

func dbProjectSQL(t *testing.T, home, sql string) string {
	t.Helper()
	sqlite := coreProjectSQLite(t)
	p := filepath.Join(home, "state_5.sqlite")
	cmd := exec.Command(sqlite, p)
	cmd.Stdin = strings.NewReader(sql)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("sqlite3: %v: %s", err, out)
	}
	return p
}

func coreProjectSQLite(t *testing.T) string {
	t.Helper()
	sqlite, err := exec.LookPath("sqlite3")
	if err != nil {
		t.Skip("no sqlite3 here: run these on a machine with sqlite3")
	}
	out, err := exec.Command(sqlite, "-json", ":memory:", "SELECT 1 AS n").CombinedOutput()
	if err != nil || !strings.Contains(string(out), `"n"`) {
		t.Skipf("sqlite3 at %s has no -json (SQLite 3.33 or newer): %s", sqlite, strings.TrimSpace(string(out)))
	}
	return sqlite
}

// dbStamp composes the same source stamp the node cache used.
func dbStamp(home string) string {
	stateDB := filepath.Join(home, appdb.GlobalStateSQLiteName)
	stateJSON := filepath.Join(home, appdb.GlobalStateJSONName)
	db := dbStatePath(home)
	return dbFileStamp(stateDB) + dbFileStamp(stateDB+"-wal") + dbFileStamp(stateJSON) + db +
		dbFileStamp(db) + dbFileStamp(db+"-wal")
}

func dbStatePath(home string) string {
	return appdb.StateDBPath(home, filepath.Glob)
}

func dbFileStamp(path string) string {
	st, err := os.Stat(path)
	if err != nil {
		return "-;"
	}
	return fmt.Sprintf("%d.%d;", st.ModTime().UnixNano(), st.Size())
}

type projectHarness struct {
	catalog *appdb.Catalog
	sqlite  string
	clock   *time.Time
}

func newProjectHarness(t *testing.T) *projectHarness {
	t.Helper()
	sqlite := coreProjectSQLite(t)
	h := &projectHarness{sqlite: sqlite}
	now := time.Unix(1_700_000_000, 0)
	h.clock = &now
	h.catalog = appdb.NewCatalog(5*time.Second, func() time.Time { return *h.clock },
		func(ctx context.Context, home string) (appdb.Snapshot, error) {
			stateDB := filepath.Join(home, appdb.GlobalStateSQLiteName)
			stateJSON := filepath.Join(home, appdb.GlobalStateJSONName)
			db := dbStatePath(home)
			return appdb.ReadDesktopSnapshot(ctx, home, stateDB, stateJSON, db, func() (string, error) {
				return h.sqlite, nil
			})
		}, dbStamp)
	return h
}

func (h *projectHarness) projects(home string) (map[string]appdb.CodexAppProject, []string, error) {
	snap, err := h.catalog.Get(context.Background(), home)
	return snap.Projects(), snap.Order(), err
}

func (h *projectHarness) snapshot(home string) (appdb.Snapshot, error) {
	return h.catalog.Get(context.Background(), home)
}

func (h *projectHarness) expire(home string) { h.catalog.Expire(home) }

func TestCodexDesktopProjectsLegacyAndEmptySources(t *testing.T) {
	h := newProjectHarness(t)
	home := t.TempDir()
	p, order, err := h.projects(home)
	if err != nil || p != nil || order != nil {
		t.Fatalf("absent source = %v, %v, %v", p, order, err)
	}
	dbProjectState(t, home, map[string]any{"local-projects": map[string]any{}})
	p, order, err = h.projects(home)
	if err != nil || p == nil || len(p) != 0 || len(order) != 0 {
		t.Fatalf("empty source = %v, %v, %v", p, order, err)
	}
	dbProjectState(t, home, map[string]any{
		"local-projects": map[string]any{"z": appdb.NewCodexAppProject("Last", nil), "a": appdb.NewCodexAppProject("First", nil)},
		"project-order":  []string{"z", "z", "gone"},
	})
	p, order, err = h.projects(home)
	if err != nil || len(p) != 2 || !reflect.DeepEqual(order, []string{"z", "a"}) {
		t.Fatalf("legacy projects = %v, %v, %v", p, order, err)
	}
}

func TestCodexDesktopProjectsMergeNativeAndPending(t *testing.T) {
	h := newProjectHarness(t)
	home := t.TempDir()
	root, other := filepath.Join(home, "project with spaces"), filepath.Join(home, "other")
	q := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
	state := dbProjectState(t, home, map[string]any{
		"local-projects": map[string]any{
			"legacy":  appdb.NewCodexAppProject("Old name", []string{filepath.Join(home, "old")}),
			"pending": appdb.NewCodexAppProject("Pending", []string{other}),
		},
		"project-order": []string{"legacy", "pending"},
		"app-server-project-id-by-legacy-project-id-by-host": map[string]any{
			"local:" + home: map[string]string{"legacy": "native"},
			"remote:other":  map[string]string{"pending": "empty"},
		},
	})
	db := dbProjectSQL(t, home, dbNativeProjectSchema+
		`INSERT INTO projects VALUES ('native', 'Renamed', 4), ('empty', 'No roots yet', 2), ('new', 'Native only', 9);`+
		`INSERT INTO project_roots VALUES ('native', 1, `+q(other)+`), ('native', 0, `+q(root)+`), ('new', 0, `+q(other)+`);`)
	beforeState, _ := os.ReadFile(state)
	beforeDB, _ := os.ReadFile(db)
	p, order, err := h.projects(home)
	if err != nil || len(p) != 4 || !reflect.DeepEqual(order, []string{"empty", "legacy", "new", "pending"}) {
		t.Fatalf("merged = %v, %v, %v", p, order, err)
	}
	if p["legacy"].Name() != "Renamed" || !reflect.DeepEqual(p["legacy"].RootPaths(), []string{root, other}) {
		t.Fatalf("native values did not replace mapped row: %+v", p["legacy"])
	}
	if _, duplicate := p["native"]; duplicate || p["pending"].Name() != "Pending" || p["empty"].Name() != "No roots yet" {
		t.Fatalf("migration lost or duplicated project: %v", p)
	}
	afterState, _ := os.ReadFile(state)
	afterDB, _ := os.ReadFile(db)
	if string(beforeState) != string(afterState) || string(beforeDB) != string(afterDB) {
		t.Fatal("reading projects changed source state")
	}
}

func TestCodexDesktopProjectsIgnoreOtherHomeMapping(t *testing.T) {
	h := newProjectHarness(t)
	home := t.TempDir()
	dbProjectState(t, home, map[string]any{
		"local-projects": map[string]any{"legacy": appdb.NewCodexAppProject("Unmigrated", nil)},
		"app-server-project-id-by-legacy-project-id-by-host": map[string]any{"local:" + t.TempDir(): map[string]string{"legacy": "native"}},
	})
	dbProjectSQL(t, home, dbNativeProjectSchema+`INSERT INTO projects VALUES ('native', 'This home', 0);`)
	p, _, err := h.projects(home)
	if err != nil || len(p) != 2 || p["legacy"].Name() != "Unmigrated" || p["native"].Name() != "This home" {
		t.Fatalf("borrowed another home's mapping: %v, %v", p, err)
	}
}

func TestCodexDesktopProjectsNativeWithoutLegacyState(t *testing.T) {
	h := newProjectHarness(t)
	home := t.TempDir()
	dbProjectSQL(t, home, dbNativeProjectSchema+`INSERT INTO projects VALUES ('empty', 'Empty project', 0);`)
	p, order, err := h.projects(home)
	if err != nil || len(p) != 1 || p["empty"].Name() != "Empty project" || !reflect.DeepEqual(order, []string{"empty"}) {
		t.Fatalf("native-only projects = %v, %v, %v", p, order, err)
	}
}

func TestCodexDesktopProjectsOldSchemaKeepsLegacy(t *testing.T) {
	h := newProjectHarness(t)
	home := t.TempDir()
	dbProjectState(t, home, map[string]any{"local-projects": map[string]any{"legacy": appdb.NewCodexAppProject("Still here", nil)}})
	dbProjectSQL(t, home, `CREATE TABLE threads (id TEXT);`)
	p, order, err := h.projects(home)
	if err != nil || len(p) != 1 || p["legacy"].Name() != "Still here" || !reflect.DeepEqual(order, []string{"legacy"}) {
		t.Fatalf("old schema = %v, %v, %v", p, order, err)
	}
}

func TestCodexNativeProjectsRootSchemasAndOptionalPositions(t *testing.T) {
	sqlite := coreProjectSQLite(t)
	for _, rootColumn := range []string{"root", "path"} {
		for _, positions := range []struct {
			name          string
			project, root bool
		}{
			{name: "unordered"},
			{name: "project order", project: true},
			{name: "root order", root: true},
			{name: "both orders", project: true, root: true},
		} {
			t.Run(rootColumn+"/"+positions.name, func(t *testing.T) {
				home := t.TempDir()
				firstRoot, lastRoot := filepath.Join(home, "A root"), filepath.Join(home, "Z 中文")
				quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
				projectColumn, rootPositionColumn := "", ""
				projectA, projectB, rootA, rootB := "", "", "", ""
				if positions.project {
					projectColumn, projectA, projectB = ", position INTEGER", ", 2", ", 1"
				}
				if positions.root {
					rootPositionColumn, rootA, rootB = ", position INTEGER", ", 1", ", 0"
				}
				db := dbProjectSQL(t, home, fmt.Sprintf(
					`CREATE TABLE projects (id TEXT PRIMARY KEY, name TEXT%s);
CREATE TABLE project_roots (project_id TEXT, %s TEXT%s);
INSERT INTO projects VALUES ('a', 'Empty project'%s), ('b', 'Several roots'%s);
INSERT INTO project_roots VALUES ('b', %s%s), ('b', %s%s);`,
					projectColumn, rootColumn, rootPositionColumn, projectA, projectB,
					quote(lastRoot), rootB, quote(firstRoot), rootA))
				projects, order, supported, err := appdb.ReadNativeProjects(context.Background(), db, func() (string, error) {
					return sqlite, nil
				})
				wantOrder, wantRoots := []string{"a", "b"}, []string{firstRoot, lastRoot}
				if positions.project {
					wantOrder = []string{"b", "a"}
				}
				if positions.root {
					wantRoots = []string{lastRoot, firstRoot}
				}
				if err != nil || !supported || len(projects) != 2 || !reflect.DeepEqual(order, wantOrder) ||
					!reflect.DeepEqual(projects["b"].RootPaths(), wantRoots) || projects["a"].Name() != "Empty project" {
					t.Fatalf("schema %s = %v, %v, supported %v, %v", rootColumn, projects, order, supported, err)
				}
			})
		}
	}
}

func TestCodexDesktopProjectsFailedRefreshKeepsLastCatalog(t *testing.T) {
	h := newProjectHarness(t)
	home := t.TempDir()
	dbProjectSQL(t, home, dbNativeProjectSchema+`INSERT INTO projects VALUES ('native', 'Keep me', 0);`)
	if _, _, err := h.projects(home); err != nil {
		t.Fatal(err)
	}
	dbProjectSQL(t, home, `ALTER TABLE projects RENAME COLUMN name TO other_name;`)
	h.expire(home)
	p, order, err := h.projects(home)
	if err == nil || p["native"].Name() != "Keep me" || !reflect.DeepEqual(order, []string{"native"}) {
		t.Fatalf("failed refresh = %v, %v, %v", p, order, err)
	}
	dbProjectSQL(t, home, `ALTER TABLE projects RENAME COLUMN other_name TO name; UPDATE projects SET name = 'Recovered';`)
	h.expire(home)
	p, _, err = h.projects(home)
	if err != nil || p["native"].Name() != "Recovered" {
		t.Fatalf("recovered refresh = %v, %v", p, err)
	}
}

func TestCodexNativeProjectsMissingProgramKeepsLegacy(t *testing.T) {
	home := t.TempDir()
	dbProjectState(t, home, map[string]any{"local-projects": map[string]any{"legacy": appdb.NewCodexAppProject("Available", nil)}})
	db := filepath.Join(home, "state_5.sqlite")
	// Seed the schema through a real sqlite when available; the resolver below
	// nevertheless reports the program missing, which is the rule under test.
	if sqlite, err := exec.LookPath("sqlite3"); err == nil {
		if out, err := exec.Command(sqlite, db, dbNativeProjectSchema).CombinedOutput(); err != nil {
			t.Fatalf("seed schema: %v: %s", err, out)
		}
	}
	missing := func() (string, error) { return "", &exec.Error{Name: "sqlite3", Err: exec.ErrNotFound} }
	if _, _, supported, err := appdb.ReadNativeProjects(context.Background(), db, missing); supported || err != nil {
		t.Fatalf("missing sqlite = %v, %v", supported, err)
	}
	snap, err := appdb.ReadDesktopSnapshot(context.Background(), home,
		filepath.Join(home, appdb.GlobalStateSQLiteName), filepath.Join(home, appdb.GlobalStateJSONName), db, missing)
	if err != nil {
		t.Fatal(err)
	}
	if p := snap.Projects(); p["legacy"].Name() != "Available" {
		t.Fatalf("legacy without sqlite = %v", p)
	}
}

func TestCodexDesktopProjectsCacheAndCorruptState(t *testing.T) {
	h := newProjectHarness(t)
	home := t.TempDir()
	state := dbProjectState(t, home, map[string]any{"local-projects": map[string]any{"legacy": appdb.NewCodexAppProject("Keep me", nil)}})
	p, _, err := h.projects(home)
	if err != nil || p["legacy"].Name() != "Keep me" {
		t.Fatal(p, err)
	}
	before := h.catalog.At(home)
	h.projects(home)
	after := h.catalog.At(home)
	if !before.Equal(after) {
		t.Fatal("unchanged catalog read again within refresh window")
	}
	if err := os.WriteFile(state, []byte(`{"local-projects":`), 0o600); err != nil {
		t.Fatal(err)
	}
	p, _, err = h.projects(home)
	if err == nil || p["legacy"].Name() != "Keep me" {
		t.Fatalf("corrupt state discarded last catalog: %v, %v", p, err)
	}
}

func TestCodexDesktopProjectsMissingRootsKeepsLastCatalog(t *testing.T) {
	h := newProjectHarness(t)
	home := t.TempDir()
	dbProjectSQL(t, home, dbNativeProjectSchema+`INSERT INTO projects VALUES ('native', 'Keep me', 0);`)
	if _, _, err := h.projects(home); err != nil {
		t.Fatal(err)
	}
	dbProjectSQL(t, home, `DROP TABLE project_roots;`)
	h.expire(home)
	p, order, err := h.projects(home)
	if err == nil || p["native"].Name() != "Keep me" || !reflect.DeepEqual(order, []string{"native"}) {
		t.Fatalf("partial schema discarded last catalog = %v, %v, %v", p, order, err)
	}
}

func TestCodexDesktopProjectSnapshotNativeAssignments(t *testing.T) {
	h := newProjectHarness(t)
	home := t.TempDir()
	dbProjectState(t, home, map[string]any{
		"local-projects": map[string]any{"legacy": appdb.NewCodexAppProject("Before migration", nil)},
		"app-server-project-id-by-legacy-project-id-by-host": map[string]any{
			"local:" + home: map[string]string{"legacy": "native"},
		},
	})
	dbProjectSQL(t, home, dbNativeProjectSchema+dbNativeProjectThreadSchema+
		`INSERT INTO projects VALUES ('native', 'Migrated', 0), ('new', 'Native only', 1);`+
		`INSERT INTO threads VALUES ('migrated', 'native', 0), ('native-only', 'new', 0), ('archived', 'native', 1), `+
		`('unknown-project', 'gone', 0), ('empty-project', '', 0), ('null-project', NULL, 0);`)
	snapshot, err := h.snapshot(home)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Stamp() == "" || len(snapshot.Projects()) != 2 || !reflect.DeepEqual(snapshot.Order(), []string{"legacy", "new"}) {
		t.Fatalf("merged snapshot = %+v", snapshot)
	}
	if !reflect.DeepEqual(snapshot.NativeProjectIDs(), map[string]string{"native": "legacy", "new": "new"}) {
		t.Fatalf("native project aliases = %v", snapshot.NativeProjectIDs())
	}
	if !reflect.DeepEqual(snapshot.ThreadProjects(), map[string]string{"migrated": "legacy", "native-only": "new"}) {
		t.Fatalf("active project assignments = %v", snapshot.ThreadProjects())
	}
}

func TestCodexDesktopProjectSnapshotOldThreadSchemas(t *testing.T) {
	for _, tc := range []struct {
		name, schema string
	}{
		{name: "no threads table"},
		{name: "no project column", schema: `CREATE TABLE threads (id TEXT PRIMARY KEY, archived INTEGER); INSERT INTO threads VALUES ('old', 0);`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newProjectHarness(t)
			home := t.TempDir()
			dbProjectSQL(t, home, dbNativeProjectSchema+tc.schema+`INSERT INTO projects VALUES ('native', 'Still available', 0);`)
			snapshot, err := h.snapshot(home)
			if err != nil || snapshot.Projects()["native"].Name() != "Still available" || len(snapshot.ThreadProjects()) != 0 {
				t.Fatalf("old assignment schema = %+v, %v", snapshot, err)
			}
		})
	}
}

func TestCodexDesktopProjectSnapshotRefreshNativeAssignments(t *testing.T) {
	h := newProjectHarness(t)
	home := t.TempDir()
	dbProjectSQL(t, home, dbNativeProjectSchema+dbNativeProjectThreadSchema+
		`INSERT INTO projects VALUES ('first', 'First', 0), ('second', 'Second', 1); INSERT INTO threads VALUES ('thread', 'first', 0);`)
	before, err := h.snapshot(home)
	if err != nil || before.ThreadProjects()["thread"] != "first" {
		t.Fatalf("initial assignment = %+v, %v", before, err)
	}
	dbProjectSQL(t, home, `UPDATE threads SET project_id = 'second';`)
	after, err := h.snapshot(home)
	if err != nil || after.ThreadProjects()["thread"] != "second" || after.Stamp() == before.Stamp() {
		t.Fatalf("database update did not refresh snapshot = %+v, %v", after, err)
	}
	if before.ThreadProjects()["thread"] != "first" {
		t.Fatal("refresh mutated the previous snapshot")
	}
	dbProjectSQL(t, home, `UPDATE threads SET archived = 1;`)
	archived, err := h.snapshot(home)
	if err != nil || len(archived.ThreadProjects()) != 0 || archived.Stamp() == after.Stamp() {
		t.Fatalf("archive did not refresh assignments = %+v, %v", archived, err)
	}
}

// Unchanged sources are not read again, however long ago they were read (#19124: four sqlite3 runs every 5 s on every
// Mac with the Codex App); a change to the database is read at once.
func TestCodexDesktopProjectSnapshotReadsOnlyChanges(t *testing.T) {
	h := newProjectHarness(t)
	home := t.TempDir()
	dbProjectSQL(t, home, dbNativeProjectSchema+`INSERT INTO projects VALUES ('native', 'First', 0);`)
	first, err := h.snapshot(home)
	if err != nil || first.Projects()["native"].Name() != "First" {
		t.Fatalf("first read = %+v, %v", first, err)
	}
	h.expire(home)
	if again, err := h.snapshot(home); err != nil || again.Revision() != first.Revision() {
		t.Fatalf("unchanged sources read again: revision %d → %d, %v", first.Revision(), again.Revision(), err)
	}
	dbProjectSQL(t, home, `UPDATE projects SET name = 'Second';`)
	changed, err := h.snapshot(home)
	if err != nil || changed.Projects()["native"].Name() != "Second" || changed.Revision() == first.Revision() {
		t.Fatalf("changed database not read = %+v, %v", changed, err)
	}
}

func TestCodexDesktopProjectSnapshotFailedAssignmentRefreshKeepsSnapshot(t *testing.T) {
	h := newProjectHarness(t)
	home := t.TempDir()
	dbProjectSQL(t, home, dbNativeProjectSchema+dbNativeProjectThreadSchema+
		`INSERT INTO projects VALUES ('native', 'Keep me', 0); INSERT INTO threads VALUES ('thread', 'native', 0);`)
	before, err := h.snapshot(home)
	if err != nil {
		t.Fatal(err)
	}
	dbProjectSQL(t, home, `ALTER TABLE threads RENAME COLUMN archived TO broken_archived; UPDATE projects SET name = 'Not yet';`)
	after, err := h.snapshot(home)
	if err == nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("assignment schema failure discarded previous snapshot = %+v, %v", after, err)
	}
	dbProjectSQL(t, home, `ALTER TABLE threads RENAME COLUMN broken_archived TO archived; UPDATE projects SET name = 'Recovered';`)
	recovered, err := h.snapshot(home)
	if err != nil || recovered.Projects()["native"].Name() != "Recovered" || recovered.ThreadProjects()["thread"] != "native" || recovered.Stamp() == before.Stamp() {
		t.Fatalf("snapshot did not recover = %+v, %v", recovered, err)
	}
}

func TestCodexDesktopProjectSnapshotProjectlessMigrationAuthority(t *testing.T) {
	h := newProjectHarness(t)
	home := t.TempDir()
	dbProjectSQL(t, home, dbNativeProjectSchema+dbNativeProjectThreadSchema+
		`INSERT INTO projects VALUES ('native', 'Native', 0);`+
		`INSERT INTO threads VALUES ('legacy-null', NULL, 0), ('legacy-empty', '', 0), ('projectless-null', NULL, 0), `+
		`('live-native', 'native', 0), ('unrelated-null', NULL, 0), ('unrelated-empty', '', 0), `+
		`('archived', NULL, 1), ('missing-project', 'gone', 0);`)
	complete := appdb.NewMigration(true, true, nil)
	for _, tc := range []struct {
		name     string
		host     string
		marker   appdb.Migration
		explicit []string
	}{
		{name: "no migration marker"},
		{name: "assignment migration only", host: "local:" + home, marker: appdb.NewMigration(true, false, nil)},
		{name: "read migration only", host: "local:" + home, marker: appdb.NewMigration(false, true, nil)},
		{name: "complete migration", host: "local:" + home, marker: complete, explicit: []string{"legacy-null", "legacy-empty", "projectless-null"}},
		{name: "pending memberships", host: "local:" + home, marker: appdb.NewMigration(true, true, []string{"legacy-null", "projectless-null"}), explicit: []string{"legacy-empty"}},
		{name: "other local home", host: "local:" + t.TempDir(), marker: complete},
		{name: "remote host", host: "remote:" + home, marker: complete},
		{name: "relative home", host: "local:relative", marker: complete},
	} {
		t.Run(tc.name, func(t *testing.T) {
			migration := map[string]appdb.Migration{}
			if tc.host != "" {
				migration[tc.host] = tc.marker
			}
			dbProjectState(t, home, map[string]any{
				"local-projects": map[string]any{"legacy": appdb.NewCodexAppProject("Legacy", nil)},
				"thread-project-assignments": map[string]any{
					"legacy-null":  map[string]string{"projectKind": "local", "projectId": "legacy"},
					"legacy-empty": map[string]string{"projectKind": "local", "projectId": "legacy"},
					"archived":     map[string]string{"projectKind": "local", "projectId": "legacy"},
				},
				"projectless-thread-ids":                []string{"projectless-null"},
				"app-server-projects-migration-by-host": migration,
			})
			snapshot, err := h.snapshot(home)
			if err != nil {
				t.Fatal(err)
			}
			want := map[string]string{"live-native": "native"}
			for _, thread := range tc.explicit {
				want[thread] = ""
			}
			if !reflect.DeepEqual(snapshot.ThreadProjects(), want) {
				t.Fatalf("projectless authority = %v, want %v", snapshot.ThreadProjects(), want)
			}
		})
	}
}

func TestCodexDesktopProjectSnapshotLegacyMigrationMarkers(t *testing.T) {
	for _, tc := range []struct {
		name     string
		local    any
		complete bool
	}{
		{name: "legacy numeric host"},
		{name: "numeric current host", local: 1},
		{name: "unknown current host format", local: []any{true}},
		{name: "malformed current host fields", local: map[string]any{"threadAssignmentsMigrated": "yes"}},
		{name: "complete current host ignores foreign markers", local: appdb.NewMigration(true, true, nil), complete: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newProjectHarness(t)
			home := t.TempDir()
			markers := map[string]any{
				"local": 1, "remote:example": []any{1}, "local:" + t.TempDir(): "legacy",
			}
			if tc.local != nil {
				markers["local:"+home] = tc.local
			}
			dbProjectState(t, home, map[string]any{
				"local-projects":                        map[string]any{"legacy": appdb.NewCodexAppProject("Keep assignment", nil)},
				"thread-project-assignments":            map[string]any{"old-null": map[string]string{"projectId": "legacy"}},
				"app-server-projects-migration-by-host": markers,
			})
			dbProjectSQL(t, home, dbNativeProjectSchema+dbNativeProjectThreadSchema+
				`INSERT INTO projects VALUES ('native', 'Native project', 0);
INSERT INTO threads VALUES ('old-null', NULL, 0), ('native-chat', 'native', 0);`)
			snapshot, err := h.snapshot(home)
			if err != nil || snapshot.Projects()["legacy"].Name() != "Keep assignment" || snapshot.Projects()["native"].Name() != "Native project" {
				t.Fatalf("markers discarded project catalog = %+v, %v", snapshot, err)
			}
			want := map[string]string{"native-chat": "native"}
			if tc.complete {
				want["old-null"] = ""
			}
			if !reflect.DeepEqual(snapshot.ThreadProjects(), want) {
				t.Fatalf("marker authority = %v, want %v", snapshot.ThreadProjects(), want)
			}
		})
	}
}
