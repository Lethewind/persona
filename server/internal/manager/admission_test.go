package manager

import (
	"context"
	"errors"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/managerconf"
	"github.com/nwverse/persona/server/internal/update"
	"github.com/nwverse/persona/server/internal/upgrade"
)

func assumeManagerDatabaseCompatible(t *testing.T) {
	t.Helper()
	probe := requireManagerDatabase
	t.Cleanup(func() { requireManagerDatabase = probe })
	requireManagerDatabase = func(upgrade.InstallState, context.Context, string, bool) error { return nil }
}

func TestManagerRejectsFutureGenerationBeforeBindingOrMovingConfig(t *testing.T) {
	isolate(t)
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip("requires a PostgreSQL test database")
	}
	url, done, err := dbtest.Own(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	if url == base {
		t.Skip("requires a role that can create a disposable database")
	}
	conn, err := pgx.Connect(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(t.Context(), `CREATE TABLE schema_migrations(version bigint, name text, part text);
		INSERT INTO schema_migrations VALUES(-2, 'upgrade:fixture_split', 'upgrade:manager')`); err != nil {
		t.Fatal(err)
	}
	j := &joinHub{}
	srv := httptest.NewServer(j)
	defer srv.Close()
	dir := t.TempDir()
	if err := Main(t.Context(), update.Build{}, []string{"run", "--dir", dir, "--join", srv.URL, "mi_good", "--database-url", url}, io.Discard); !errors.Is(err, db.ErrUnsupportedGeneration) || j.trades.Load() != 0 {
		t.Fatalf("joining a future generation: error %v, trades %d", err, j.trades.Load())
	}
	config := filepath.Join(dir, managerconf.File)
	if _, err := os.Stat(config); !os.IsNotExist(err) {
		t.Fatalf("run --join wrote manager.json: %v", err)
	}
	legacy := filepath.Join(dir, "hub.json")
	key := filepath.Join(dir, managerconf.SecretKey)
	files := map[string]string{config: `{"id":"work","hub":"` + srv.URL + `","token":"fixture","database_url":"` + url + `"}`,
		legacy: `{"extensions":{"enabled":true}}`, key: "original key"}
	for path, data := range files {
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := Main(t.Context(), update.Build{}, []string{"run", "--dir", dir}, io.Discard); !errors.Is(err, db.ErrUnsupportedGeneration) {
		t.Fatalf("starting against a future generation: %v", err)
	}
	for path, want := range files {
		if data, err := os.ReadFile(path); err != nil || string(data) != want {
			t.Fatalf("%s changed: %v", filepath.Base(path), err)
		}
	}
	data, err := os.ReadFile(filepath.Join(dir, "controlled-upgrade", "compatibility.json"))
	if err != nil || !strings.Contains(string(data), "generation 2") {
		t.Fatalf("compatibility diagnostic: %s, %v", data, err)
	}
	var migrations int
	if err := conn.QueryRow(t.Context(), `SELECT count(*) FROM schema_migrations`).Scan(&migrations); err != nil || migrations != 1 {
		t.Fatalf("ledger changed: %d, %v", migrations, err)
	}
	home := t.TempDir()
	if err := managerconf.WriteOwnDatabase(home, managerconf.OwnDatabase{URL: url, Container: "fixture-db"}); err != nil {
		t.Fatal(err)
	}
	if _, err := JoinBuiltin(t.Context(), JoinOptions{Hub: srv.URL, Code: "mi_good"}, home); !errors.Is(err, db.ErrUnsupportedGeneration) || j.trades.Load() != 0 {
		t.Fatalf("JoinBuiltin bound before checking its configured database: %v, trades %d", err, j.trades.Load())
	}
}

func TestJoinAcceptsAnAbsentDatabaseWithoutCreatingIt(t *testing.T) {
	isolate(t)
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip("requires a disposable PostgreSQL cluster")
	}
	url, err := db.WithDatabase(base, dbtest.Scratch(base))
	if err != nil {
		t.Fatal(err)
	}
	j := &joinHub{}
	srv := httptest.NewServer(j)
	defer srv.Close()
	_, c, err := Join(t.Context(), JoinOptions{Hub: srv.URL, Code: "mi_good", Dir: t.TempDir(), DatabaseURL: url})
	if err != nil || c.DatabaseURL != url || j.trades.Load() != 1 {
		t.Fatalf("initial join with a new database: %v, trades %d", err, j.trades.Load())
	}
	conn, err := pgx.Connect(t.Context(), url)
	if conn != nil {
		_ = conn.Close(t.Context())
	}
	var missing *pgconn.PgError
	if !errors.As(err, &missing) || missing.Code != "3D000" {
		t.Fatalf("joining created the database: %v", err)
	}
}

func TestRunJoinAndInstallRefuseRecoveryBeforeChangingManager(t *testing.T) {
	isolate(t)
	for _, phase := range []string{"may_commit", "unreadable"} {
		t.Run(phase, func(t *testing.T) {
			dir := t.TempDir()
			blockManagerInstall(t, dir, phase)
			j := &joinHub{}
			srv := httptest.NewServer(j)
			defer srv.Close()
			e := newEnv(io.Discard)
			e.docker = func(_ context.Context, _ []string, _ string, _ ...string) ([]byte, error) {
				t.Fatal("a blocked start reached Docker")
				return nil, nil
			}
			err := cmdRun(t.Context(), e, update.Build{}, []string{"--dir", dir, "--join", srv.URL, "mi_good"})
			if !errors.Is(err, upgrade.ErrInstallState) || j.trades.Load() != 0 {
				t.Fatalf("run --join: error %v, trades %d", err, j.trades.Load())
			}
			if _, err := os.Stat(filepath.Join(dir, managerconf.File)); !os.IsNotExist(err) {
				t.Fatalf("manager.json changed: %v", err)
			}
			if err := managerconf.WriteManagerConfig(dir, managerconf.ManagerConfig{ID: "work", Hub: srv.URL, Token: "fixture"}); err != nil {
				t.Fatal(err)
			}
			if err := cmdInstall(t.Context(), e, []string{"--dir", dir}); !errors.Is(err, upgrade.ErrInstallState) {
				t.Fatalf("install: %v", err)
			}
			if _, err := os.ReadFile(upgrade.InstallStateAt(dir).DiagnosticPath()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestJoinBuiltinRefusesRecoveryBeforeRedeeming(t *testing.T) {
	home := t.TempDir()
	blockManagerInstall(t, home, "may_commit")
	j := &joinHub{}
	srv := httptest.NewServer(j)
	defer srv.Close()
	_, err := JoinBuiltin(t.Context(), JoinOptions{Hub: srv.URL, Code: "mi_good"}, home)
	if !errors.Is(err, upgrade.ErrInstallState) || j.trades.Load() != 0 {
		t.Fatalf("JoinBuiltin: error %v, trades %d", err, j.trades.Load())
	}
	if _, err := os.Stat(managerconf.DefaultFile(home)); !os.IsNotExist(err) {
		t.Fatalf("binding changed: %v", err)
	}
}

func blockManagerInstall(t *testing.T, dir, phase string) {
	t.Helper()
	state := upgrade.InstallStateAt(dir)
	if phase == "unreadable" {
		parent := filepath.Dir(state.DiagnosticPath())
		if err := os.Mkdir(parent, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(parent, "attempt.json"), []byte(`{"version":999}`), 0600); err != nil {
			t.Fatal(err)
		}
		return
	}
	intent, err := upgrade.NewSwitchIntent(upgrade.NewCandidateID(), filepath.Join(dir, "snapshot"), []string{"manager"}, []string{filepath.Join(dir, "previous")})
	if err != nil {
		t.Fatal(err)
	}
	id, err := state.Begin(intent)
	if err != nil {
		t.Fatal(err)
	}
	if err := state.MarkMayCommit(id); err != nil {
		t.Fatal(err)
	}
}
