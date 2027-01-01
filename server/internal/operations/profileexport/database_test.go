package profileexport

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
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
)

func TestMain(m *testing.M) { os.Exit(dbtest.Main(m)) }

// migratedTemplate names an empty migrated database that every databaseFixture copies: migrating one takes seconds.
var migratedTemplate = sync.OnceValues(func() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	url, err := dbtest.Template(ctx, os.Getenv(dbtest.Env))
	if err != nil {
		return "", err
	}
	database, err := db.Open(ctx, url, db.AllSets)
	if err != nil {
		return "", err
	}
	database.Close()
	return db.DatabaseName(url), nil
})

func databaseFixture(t *testing.T, seed string) string {
	t.Helper()
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip("set PERSONA_TEST_DATABASE_URL for the disposable Postgres tests")
	}
	template, err := migratedTemplate()
	var refused *pgconn.PgError
	if errors.As(err, &refused) && refused.Code == "42501" { // insufficient_privilege
		t.Skip("the fixture requires permission to create a disposable database")
	}
	if err != nil {
		t.Fatal(err)
	}
	url, err := dbtest.Copy(t.Context(), base, template)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if err := dbtest.Return(dbtest.ForTest(ctx, t.Name()), base, url); err != nil {
			t.Logf("return test database: %v", err)
		}
	})
	conn, err := pgx.Connect(t.Context(), url)
	if err != nil {
		t.Fatal("connect to disposable database failed")
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(t.Context(), seed); err != nil {
		t.Fatal(err)
	}
	return url
}

const seedProfile = `
INSERT INTO settings(key,value) VALUES
 ('assistant','{"notes":"About the owner","machine_id":"old-computer","launcher":"local","timezone":"UTC","main":"omitted-session","permission_tier":"acceptEdits","default_permission_mode":"acceptEdits","orchestration_policy":"guided"}'),
 ('assistant.tasks','[{"title":"Briefing","repeat":"daily","session_id":"omitted-session","last_error":"omitted-error"}]'),
 ('assistant.directions','{"omitted-session":{"name":"Gardening","notes":"Plant herbs"}}'),
 ('assistant.places','[{"name":"Park","latitude":1,"longitude":2}]'),
 ('model_config.main','{"binding":{"provider":"local","model":"small","api_key":"omitted-key"}}'),
 ('launchers.managed','[{"name":"local","key_sealed":"omitted-sealed","env_sealed":"omitted-env"}]'),
 ('assistant.card_ledger','"omitted-log"'), ('node_model.local','"omitted-node"'),
 ('navigation','{"pages":["mail"]}'), ('inbox.rules','"Group receipts"'), ('look','"old"');
INSERT INTO hub_settings(key,value) VALUES ('look','"ocean"') ON CONFLICT(key) DO UPDATE SET value=excluded.value;
INSERT INTO todos(id,title,notes,priority,due_date,project,done_at) VALUES
 ('one','Buy seeds','Basil','high','2030-01-01','Garden',NULL),('two','Cook','','',NULL,'',NULL),('three','omitted-done','','',NULL,'',now());
INSERT INTO pt_items(todo_id,section,checklist,handoffs) VALUES ('one','Home','[{"title":"Shop","done":false}]','[{"session_id":"omitted-session"}]'),('three','','[]','[]');
INSERT INTO todo_category_assignments(todo_id,category_id,category_source) VALUES ('two','Kitchen','manual');
INSERT INTO mail_accounts(id,email,data,password_enc,oauth_enc) VALUES ('a','me@example.com','{"password":"omitted-pass"}','omitted-password','omitted-oauth');
INSERT INTO connector_secrets(connector,sealed) VALUES ('calendar','omitted-connector');
INSERT INTO plugins(id,public_id,source,version,manifest,config) VALUES ('old','garden','market','1.0','{"example":"omitted-manifest"}','{"color":"green","token":"omitted-token","auth":{"data":"omitted-auth"}}');
INSERT INTO plugin_secrets(plugin,name,sealed) VALUES ('old','garden-login','omitted-secret');
INSERT INTO assistant_external_watches(id,title,external_ref,on_match,session_id) VALUES ('w','Watch seeds','{"provider":"sample"}','notify','omitted-session');
INSERT INTO subscriptions(id,connector,source,revision,data,created_at,updated_at) VALUES ('s','garden','feed',1,'{"label":"Seasonal news","keep":{"runs":["omitted-run"]}}',now(),now());`

func TestReadOnlyProfile(t *testing.T) {
	url := databaseFixture(t, seedProfile)
	err := readOnly(t.Context(), url, db.ManagerSet, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `DELETE FROM settings WHERE false`)
		return err
	})
	var refused *pgconn.PgError
	if !errors.As(err, &refused) || refused.Code != "25006" {
		t.Fatalf("Postgres did not enforce read-only: %v", err)
	}
	profile := newProfile()
	if err := profile.load(t.Context(), source{managerURL: url, hubURL: url}, true); err != nil {
		t.Fatal(err)
	}
	if len(profile.todos) != 2 || profile.todos[0]["personal"] != true || profile.todos[1]["personal"] != false || profile.layout["look"] != "ocean" {
		t.Fatal("unexpected open items or hub layout")
	}
	data, err := json.Marshal([]any{profile.todos, profile.models, profile.routines, profile.preferences, profile.directions, profile.extensions, profile.checklist()})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "omitted-") {
		t.Fatal("credential or runtime state in profile")
	}
	for _, name := range []string{"Shop", "Home", "high", "2030-01-01", "Kitchen", "Gardening", "Briefing", "Park", "Group receipts", "Seasonal news", "Watch seeds", "garden-login", "calendar", "me@example.com", "Model provider", "green", "assistant.permission_tier", "default_permission_mode"} {
		if !strings.Contains(string(data), name) {
			t.Errorf("missing %q", name)
		}
	}
}

func put(t *testing.T, root, name, text string) {
	t.Helper()
	file := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestManagerDiscovery(t *testing.T) {
	// discover answers under the resolved home; a temp folder may be spelled otherwise (a short %TEMP% on Windows).
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PERSONA_DATABASE_URL", "")
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	put(t, home, "hub.json", `{"database_url":"postgres://localhost/hub"}`)
	put(t, home, "managers/assistant/manager.json", `{"database_name":"own","kb_dir":"archive"}`)
	put(t, home, "managers/m-side/manager.json", `{"id":"m-side","database_url":"postgres://localhost/side"}`)
	main, err := discover(home, options{managerID: "assistant"})
	if err != nil || main.managerURL != main.hubURL || main.kb != filepath.Join(home, "managers/assistant/archive") {
		t.Fatal("pre-move location", err)
	}
	put(t, home, "managers/assistant/manager.json", `{"database_name":"own","moved_to_own_database":{"at":"2026-10-01T00:00:00Z"}}`)
	main, err = discover(home, options{managerID: "assistant"})
	if err != nil || !strings.HasSuffix(main.managerURL, "/own") || main.kb != filepath.Join(home, "data") {
		t.Fatal("moved location", err)
	}
	side, err := discover(home, options{managerID: "m-side"})
	if err != nil || side.hubURL != "" || !strings.HasSuffix(side.managerURL, "/side") || side.memory == main.memory || side.kb != filepath.Join(home, "managers/m-side/data") || side.extensions != filepath.Join(home, "managers/m-side/extensions") {
		t.Fatal("independent location", err)
	}
	for _, id := range []string{"..", "../assistant", "/assistant", `..\assistant`, "unknown"} {
		if _, err := discover(home, options{managerID: id}); err == nil {
			t.Fatalf("accepted %q", id)
		}
	}
}
