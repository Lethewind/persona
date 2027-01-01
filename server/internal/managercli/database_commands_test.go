package managercli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/assistant/owndb"
	"github.com/nwverse/persona/server/internal/clitext"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/managerconf"
	"github.com/nwverse/persona/server/internal/update"
)

// The built-in manager's database maintenance commands against real throwaway databases: search-reindex asks for an
// online rebuild where the manager runs (the hub's until its data moved, its own afterwards), and drop-shared-tables
// previews the hub's stale manager tables before --yes drops them.

// commandDatabase makes a scratch database on the test server and migrates sets (0: an empty old database), and drops
// it when the test ends. The database is made directly, not copied from a template: these tests change which database
// a command addresses and, for the old database, must make no tables at all.
func commandDatabase(t *testing.T, sets db.Sets) string {
	t.Helper()
	return commandDatabases(t, sets)[0]
}

// commandDatabases makes one such database for each of sets, all at the same time.
func commandDatabases(t *testing.T, sets ...db.Sets) []string {
	t.Helper()
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip(dbtest.Env + " not set")
	}
	urls, errs := make([]string, len(sets)), make([]error, len(sets))
	var wg sync.WaitGroup
	for i, set := range sets {
		name := dbtest.Scratch(base)
		dropCommandDatabase(t, base, name)
		wg.Go(func() { urls[i], errs[i] = makeCommandDatabase(context.Background(), base, name, set) })
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
	return urls
}

func makeCommandDatabase(ctx context.Context, base, name string, sets db.Sets) (string, error) {
	url, err := db.WithDatabase(base, name)
	if err != nil {
		return "", err
	}
	if _, err := db.EnsureDatabase(ctx, url); err != nil {
		return "", err
	}
	if sets != 0 {
		d, err := db.Open(ctx, url, sets)
		if err != nil {
			return "", err
		}
		d.Close()
	}
	return url, nil
}

// dropCommandDatabase drops the database when the test ends.
func dropCommandDatabase(t *testing.T, base, name string) {
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		admin, err := pgx.Connect(ctx, base)
		if err != nil {
			return
		}
		defer admin.Close(context.WithoutCancel(ctx))
		_, _ = admin.Exec(ctx, `DROP DATABASE IF EXISTS `+pgx.Identifier{name}.Sanitize()+` WITH (FORCE)`)
	})
}

// commandHome points the commands at hub.json naming shared; PERSONA_DATABASE_URL, which overrides it in the
// assistant start and here, is cleared.
func commandHome(t *testing.T, shared string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("PERSONA_HOME", home)
	t.Setenv("PERSONA_DATABASE_URL", "")
	raw, err := json.Marshal(map[string]string{"database_url": shared})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "hub.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return home
}

func writeOwnDatabase(t *testing.T, home, url string, moved bool) {
	t.Helper()
	if err := os.MkdirAll(managerconf.DefaultDir(home), 0o700); err != nil {
		t.Fatal(err)
	}
	own := managerconf.OwnDatabase{URL: url, Container: "persona-mgr-command-test-pg"}
	if moved {
		own.Moved = time.Now()
	}
	if err := managerconf.WriteOwnDatabase(home, own); err != nil {
		t.Fatal(err)
	}
}

// `assistant search-reindex` on a hub whose built-in manager has not moved: the reset is counted and an online
// staged rebuild is requested while the live index keeps serving searches (a running manager rebuilds and swaps the
// stage in, searchindex); a database without the index (a manager from before chat search) is refused and left as it
// is.
func TestSearchReindexEmptiesTheIndex(t *testing.T) {
	ctx := context.Background()
	url := commandDatabase(t, db.ManagerSet)
	d, err := db.Open(ctx, url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := d.PutSearchItems(ctx, "server", "trip", "h1", 2, []db.SearchItemRow{
		{Seq: 1, ItemID: "i1#0", Role: "user", Body: "BlueLane", Folded: "bluelane"},
	}, false); err != nil {
		t.Fatal(err)
	}
	commandHome(t, url)
	var out, stderr strings.Builder
	if err := searchReindexCommand(ctx, nil, &out, &stderr); err != nil {
		t.Fatal(err)
	}
	if cursors, err := d.SearchCursors(ctx); err != nil || len(cursors) != 1 {
		t.Fatalf("live cursors after search-reindex: %+v, %v", cursors, err)
	}
	if hits, err := d.SearchAssistantItems(ctx, []string{"server"}, []string{"trip"}, []string{"bluelane"}, 3); err != nil || len(hits) != 1 {
		t.Fatalf("live hits after search-reindex: %+v, %v", hits, err)
	}
	if n, err := d.SearchReset(ctx); err != nil || n != 1 {
		t.Fatalf("resets %d, %v; want 1", n, err)
	}
	if rb, ok, err := d.SearchRebuildState(ctx); err != nil || !ok || rb.TargetReset != 1 || rb.Generation != "reset-1" {
		t.Fatalf("rebuild state %+v ok=%v err=%v; want reset-1", rb, ok, err)
	}
	if s := out.String(); !strings.Contains(s, "the built-in manager (database "+db.DatabaseName(url)+")") || !strings.Contains(s, "online rebuild") {
		t.Fatalf("said %q", s)
	}
	if strings.Contains(out.String(), "@") || strings.Contains(out.String(), "postgres://") {
		t.Fatalf("said the database's address: %q", out.String())
	}
	if err := searchReindexCommand(ctx, []string{"--purge"}, &out, &stderr); err == nil {
		t.Fatal("an unknown flag was taken")
	}

	bare := commandDatabase(t, 0)
	out.Reset()
	err = owndb.ResetChatSearch(ctx, bare, "manager m1", &out)
	if err == nil || !strings.Contains(err.Error(), "manager m1's database "+db.DatabaseName(bare)+" has no chat search index yet") {
		t.Fatalf("a database without the index: %v", err)
	}
	if out.Len() != 0 {
		t.Fatalf("said %q on a database without the index", out.String())
	}
	b, err := db.Attach(ctx, bare, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if tables, err := b.Tables(ctx); err != nil || len(tables) != 0 {
		t.Fatalf("tables made in a database without the index: %v, %v", tables, err)
	}
}

// Once its data moved, search-reindex addresses the manager's own database from manager.json, not hub.json's shared
// one (which is unreachable here: using it fails).
func TestSearchReindexCommandUsesTheMovedDatabase(t *testing.T) {
	ctx := context.Background()
	ownURL := commandDatabase(t, db.ManagerSet)
	home := commandHome(t, "postgres://127.0.0.1:1/persona_unreachable?sslmode=disable&connect_timeout=1")
	writeOwnDatabase(t, home, ownURL, true)
	var out, stderr strings.Builder
	if err := searchReindexCommand(ctx, nil, &out, &stderr); err != nil {
		t.Fatal(err)
	}
	d, err := db.Attach(ctx, ownURL, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if n, err := d.SearchReset(ctx); err != nil || n != 1 {
		t.Fatalf("resets in the manager's own database %d, %v; want 1", n, err)
	}
	if !strings.Contains(out.String(), db.DatabaseName(ownURL)) {
		t.Fatalf("said %q; want the own database's name", out.String())
	}
}

// The two database maintenance entries are commands of the built-in manager, not usage mistakes of the top-level
// `assistant` dispatcher: an argument they do not take is their own error (both personad and persona-manager reach
// this same dispatch).
func TestAssistantSearchReindexIsACommand(t *testing.T) {
	assertAssistantCommandTakesNoArguments(t, "search-reindex", "search-reindex takes no arguments")
}

func TestAssistantDropSharedTablesIsACommand(t *testing.T) {
	assertAssistantCommandTakesNoArguments(t, "drop-shared-tables", "drop-shared-tables takes no arguments")
}

func assertAssistantCommandTakesNoArguments(t *testing.T, command, message string) {
	t.Helper()
	t.Setenv("PERSONA_HOME", t.TempDir())
	err := Assistant(context.Background(), update.Build{}, []string{command, "extra"}, nil)
	var ue clitext.UsageError
	if err == nil || errors.As(err, &ue) || !strings.Contains(err.Error(), message) {
		t.Fatalf("assistant %s extra: %v", command, err)
	}
}

// drop-shared-tables refuses before the move, previews by default, and drops only with --yes; the hub's own tables and
// the manager's database stay. An argument and an unknown flag are its own usage errors.
func TestDropSharedCommandPreviewsThenDrops(t *testing.T) {
	ctx := context.Background()
	made := commandDatabases(t, db.AllSets, db.ManagerSet)
	shared, own := made[0], made[1]
	home := commandHome(t, shared)
	var out, stderr strings.Builder
	if err := dropSharedCommand(ctx, nil, &out, &stderr); err == nil || !strings.Contains(err.Error(), "has not moved") {
		t.Fatalf("before the move: %v", err)
	}
	provision := func(context.Context, string, string, managerconf.OwnDatabase) (managerconf.OwnDatabase, bool, error) {
		return managerconf.OwnDatabase{URL: own, Container: "persona-mgr-command-test-pg"}, false, nil
	}
	if url, _, err := owndb.BuiltinDatabase(ctx, home, shared, provision, t.Logf); err != nil || url != own {
		t.Fatalf("move: %q %v", url, err)
	}
	if err := dropSharedCommand(ctx, []string{"extra"}, &out, &stderr); err == nil ||
		!strings.Contains(err.Error(), "drop-shared-tables takes no arguments") {
		t.Fatalf("an argument: %v", err)
	}
	if err := dropSharedCommand(ctx, []string{"--bogus"}, &out, &stderr); err == nil {
		t.Fatal("an unknown flag was taken")
	}
	out.Reset()
	if err := dropSharedCommand(ctx, nil, &out, &stderr); err != nil || !strings.Contains(out.String(), "todos") ||
		!strings.Contains(out.String(), "Nothing dropped") {
		t.Fatalf("preview: %v\n%s", err, out.String())
	}
	assertTables := func(raw string, sets db.Sets, want map[string]bool) {
		t.Helper()
		d, err := db.Attach(ctx, raw, sets)
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close()
		tables, err := d.Tables(ctx)
		if err != nil {
			t.Fatal(err)
		}
		has := map[string]bool{}
		for _, table := range tables {
			has[table] = true
		}
		for table, present := range want {
			if has[table] != present {
				t.Errorf("%s present=%v, want %v", table, has[table], present)
			}
		}
	}
	assertTables(shared, db.HubSet, map[string]bool{"todos": true})
	out.Reset()
	if err := dropSharedCommand(ctx, []string{"--yes"}, &out, &stderr); err != nil || !strings.Contains(out.String(), "Dropped") {
		t.Fatalf("drop: %v\n%s", err, out.String())
	}
	assertTables(shared, db.HubSet, map[string]bool{"todos": false, "settings": false, "hub_settings": true,
		"devices": true, "manager_moved": true})
	assertTables(own, db.ManagerSet, map[string]bool{"todos": true})
}
