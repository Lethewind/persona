package hub

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/hub/upgradetest"
	"github.com/nwverse/persona/server/internal/managerconf"
	"github.com/nwverse/persona/server/internal/operations/backup"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
	"github.com/nwverse/persona/server/internal/upgrade/cutovertrace"
)

const (
	cutoverPrevious = "persona-cutover-drill-build-1"
	cutoverNext     = "persona-cutover-drill-build-2"
	cutoverToken    = "cutover-drill-access"
	cutoverFixture  = "PERSONA_CUTOVER_DRILL_CANDIDATE"
	cutoverPolicy   = "PERSONA_CUTOVER_DRILL_POLICY"
)

func referenceBuild(stamp string) update.Build {
	if stamp == cutoverNext {
		b := update.Make("v2.0.0", update.Release, "202611021501", "")
		b.Commit = strings.Repeat("a", 40)
		return b
	}
	b := update.Make("v1.0.0", update.Release, "202611021500", "")
	b.Commit = strings.Repeat("a", 40)
	return b
}

// runCutoverFixture dispatches the stamped previous program and the candidate's launcher. Both run the actual Hub
// and Edge entry points. The child uses the database compatibility and installation gates of a built-in Manager.
func runCutoverFixture() (int, bool) {
	if len(os.Args) < 2 {
		return 0, false
	}
	version := os.Getenv(cutoverFixture)
	if version != cutoverNext && !isDrillPreviousProgram() {
		return 0, false
	}
	build := referenceBuild(version)
	var err error
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	hubCutoverRegistry, hubCutoverPolicy = referenceSplitRegistry, func() (json.RawMessage, error) { return []byte(os.Getenv(cutoverPolicy)), nil }
	hubCutoverCompatibility = referenceSplitCompatibility
	assistantCommand = func(ctx context.Context) (*exec.Cmd, error) {
		program, err := os.Executable()
		if err != nil {
			return nil, err
		}
		return exec.CommandContext(ctx, program, "assistant"), nil
	}
	switch os.Args[1] {
	case "version":
		fmt.Printf("%s\nchannel %s, build %d\n", build.Version, build.Channel, build.Number)
	case "hub":
		switch os.Args[2] {
		case "preflight":
			err = installupgrade.ServeHubPreflightWithRegistry(ctx, os.Stdin, os.Stdout, build.Number,
				[]byte(os.Getenv(cutoverPolicy)), referenceSplitRegistry(), referenceSplitCompatibility)
		case "run":
			err = Serve(ctx, build)
		case "slot":
			err = RunSlot(ctx, build)
		default:
			err = errors.New("unknown reference Hub command")
		}
	case "assistant":
		err = runReferenceManager(ctx, stop, build)
	case "update-watch":
		var p update.Pending
		ok, loadErr := update.Load(os.Args[2], &p)
		if loadErr != nil || !ok {
			err = loadErr
			break
		}
		state := installState(filepath.Dir(os.Args[2]))
		err = update.Watch(ctx, &http.Client{Timeout: time.Second}, p, os.Args[2], time.Now().Add(30*time.Second),
			100*time.Millisecond, func() error { return state.CheckRollback(p.ControlledAttempt) }, func() error {
				return state.RollbackPrograms(p.ControlledAttempt, func() error { return update.RestoreAll(p) })
			},
			func() error { return errors.New("the candidate failed to confirm in the reference drill") })
	default:
		err = errors.New("unknown reference program command")
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1, true
	}
	return 0, true
}

func isDrillPreviousProgram() bool {
	program, err := os.Open(os.Args[0])
	if err != nil {
		return false
	}
	defer program.Close()
	var stamp [len(cutoverPrevious)]byte
	if _, err := program.Seek(-int64(len(stamp)), io.SeekEnd); err != nil {
		return false
	}
	_, err = io.ReadFull(program, stamp[:])
	return err == nil && string(stamp[:]) == cutoverPrevious
}

// A breaking consumer declares an additive prerequisite, the transform, and an assertion. All three tables and
// the generation receipt change in the same transaction. Only the candidate composes these test units.
func referenceSplitRegistry() installupgrade.Registry {
	var registry installupgrade.Registry
	for _, spec := range []struct {
		track         db.MigrationTrack
		prerequisites []string
	}{{db.HubMigrationTrack(), nil}, {db.ManagerMigrationTrack(), []string{"0428_manager_moved.sql"}}} {
		unit := installupgrade.NewMigrationUnit(db.ControlledMigration{
			Track: spec.track, ID: "split-drill-entries", FromGeneration: db.CurrentCompatibility(spec.track).Write.Max,
			RequiredMigrations: spec.prerequisites,
			Transform: func(ctx context.Context, sql db.MigrationSQL) error {
				_, err := sql.Exec(ctx, `CREATE TABLE upgrade_drill_headers (id int PRIMARY KEY);
					CREATE TABLE upgrade_drill_bodies (id int PRIMARY KEY REFERENCES upgrade_drill_headers, body text NOT NULL);
					INSERT INTO upgrade_drill_headers SELECT id FROM upgrade_drill_entries;
					INSERT INTO upgrade_drill_bodies SELECT id, body FROM upgrade_drill_entries;
					DROP TABLE upgrade_drill_entries`)
				return err
			},
			Assert: func(ctx context.Context, sql db.MigrationSQL) error {
				var count int
				if err := sql.QueryRow(ctx, `SELECT count(*) FROM upgrade_drill_headers JOIN upgrade_drill_bodies USING (id)`).Scan(&count); err != nil {
					return err
				}
				if count == 0 || (spec.track == db.ManagerMigrationTrack() && os.Getenv("PERSONA_CUTOVER_DRILL_ASSERT") == "fail") {
					return errors.New("split-table assertion failed")
				}
				return nil
			},
		}, true)
		if err := registry.RegisterMigration(unit); err != nil {
			panic(err)
		}
	}
	return registry
}

func referenceSplitCompatibility(track db.MigrationTrack) db.CompatibilityPolicy {
	p := db.CurrentCompatibility(track)
	p.Read.Max, p.Write.Max = p.Read.Max+1, p.Write.Max+1
	if track == db.ManagerMigrationTrack() {
		p.Read.Min, p.Write.Min = 2, 2
	}
	return p
}

func runReferenceManager(ctx context.Context, stop context.CancelFunc, build update.Build) error {
	stdin := bufio.NewReader(os.Stdin)
	token, err := stdin.ReadString('\n')
	if err != nil {
		return err
	}
	cfg, err := runningHubConfig()
	if err != nil {
		return err
	}
	if err := installupgrade.InstallStateAt(cfg.dir).AdmitBuiltin(build.Number); err != nil {
		return err
	}
	target, err := controlledDatabaseTarget(cfg, "manager")
	if err != nil {
		return err
	}
	compatibility := db.CurrentCompatibility(db.ManagerMigrationTrack())
	table := "upgrade_drill_entries"
	if build.Version == "v2.0.0" {
		compatibility = referenceSplitCompatibility(db.ManagerMigrationTrack())
		table = "upgrade_drill_bodies"
	}
	d, err := db.Open(ctx, target.URL, db.ManagerSet, db.WithMigrationCompatibility(compatibility))
	if err != nil {
		return err
	}
	defer d.Close()
	var data string
	if err := d.QueryRow(ctx, "SELECT string_agg(body, ',' ORDER BY id) FROM "+table).Scan(&data); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(cfg.dir, "manager-"+build.Version), []byte(data), 0o600); err != nil {
		return err
	}
	go func() { _, _ = io.Copy(io.Discard, stdin); stop() }()
	client := &bus.Client{Hub: managerconf.LocalHubURL(cfg.Listen), Token: strings.TrimSpace(token), HelloMethod: busHello,
		HelloParams: func() any { return busManagerHello{ID: busAssistant, Version: build.Version, Deploy: "child"} }}
	if err := client.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	if table == "upgrade_drill_entries" {
		// This write happens on shutdown, after the old Hub accepted the update and closed admission.
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		return d.Transaction(ctx, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `INSERT INTO upgrade_drill_entries VALUES (2, 'last') ON CONFLICT DO NOTHING`)
			return err
		})
	}
	return nil
}

func TestReferenceHubBuiltinSplitTableCutover(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the process fixture stamps ELF executables")
	}
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip(dbtest.Env + " is required for the PostgreSQL recovery drill")
	}
	if err := backup.CheckControlledClients(); err != nil {
		t.Skipf("the PostgreSQL client tools are required: %v", err)
	}
	requireDrillClients(t, base)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	binary, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	previous := append(binary, cutoverPrevious...)

	for _, tc := range []struct {
		name                                string
		hub, dumpFails, assertFails, noEdge bool
	}{
		{name: "completed"},
		{name: "completed_without_edge", noEdge: true},
		{name: "backup_failure_rolls_back", dumpFails: true},
		{name: "assertion_failure_leaves_commit_unknown", assertFails: true},
		{name: "committed_restore_starts_previous_program", hub: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Publishing a launcher keeps the release fixture small even when the test program has race instrumentation.
			// The launcher execs the candidate Hub in the same process that the real Edge or Watchdog starts.
			launcher := []byte("#!/bin/sh\nexport " + cutoverFixture + "=" + cutoverNext + " GORACE=atexit_sleep_ms=0\nexport " +
				cutoverPolicy + "='" + upgradetest.DrillRequirements(tc.hub) + "'\nexec '" + strings.ReplaceAll(exe, "'", "'\"'\"'") + "' \"$@\"\n")
			digest := fmt.Sprintf("%x", sha256.Sum256(launcher))
			runSplitTableDrill(t, base, previous, gz(launcher), digest, tc.hub, tc.dumpFails, tc.assertFails, tc.noEdge)
		})
	}
}

func requireDrillClients(t *testing.T, base string) {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(t.Context())
	var pgMajor int
	if err := conn.QueryRow(t.Context(), "SELECT current_setting('server_version_num')::int / 10000").Scan(&pgMajor); err != nil {
		t.Fatal(err)
	}
	out, err := exec.CommandContext(t.Context(), "pg_dump", "--version").Output()
	if err != nil {
		t.Fatal(err)
	}
	var dumpMajor int
	if _, err := fmt.Sscanf(string(out), "pg_dump (PostgreSQL) %d", &dumpMajor); err != nil || dumpMajor < pgMajor {
		t.Skipf("drill needs pg_dump for PostgreSQL %d or newer, found %q", pgMajor, strings.TrimSpace(string(out)))
	}
}

func runSplitTableDrill(t *testing.T, base string, previous, compressed []byte, digest string, includeHub, dumpFails, assertFails, noEdge bool) {
	t.Helper()
	trace := cutovertrace.Open(fmt.Sprintf("hub_ref_hub%d_dump%d_assert%d_edge%d", cutovertrace.BoolInt(includeHub), cutovertrace.BoolInt(dumpFails), cutovertrace.BoolInt(assertFails), cutovertrace.BoolInt(!noEdge)))
	defer trace.Close()
	policy := db.CurrentCompatibility(db.HubMigrationTrack())
	policy.Write.Min = policy.Write.Max
	hubURL, hubID := upgradetest.Database(t, base, db.HubSet, db.WithMigrationCompatibility(policy))
	managerURL, managerID := upgradetest.Database(t, base, db.ManagerSet)
	root, err := os.MkdirTemp("", "cutover-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	target := filepath.Join(root, "bin", "personad")
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, previous, 0o700); err != nil {
		t.Fatal(err)
	}
	address := upgradetest.Address(t)
	source := drillPublisher(t, includeHub, compressed, digest)
	config, err := json.Marshal(map[string]any{
		"listen": address, "public_url": "http://" + address, "token": cutoverToken, "database_url": hubURL,
		"update": map[string]any{"url": source + "/dl"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "hub.json"), config, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, managerconf.SecretKey), make([]byte, 32), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := managerconf.WriteOwnDatabase(root, managerconf.OwnDatabase{Name: db.DatabaseName(managerURL), Moved: time.Now()}); err != nil {
		t.Fatal(err)
	}
	env := []string{"HOME=" + root, "PERSONA_HOME=" + root, "PATH=" + os.Getenv("PATH"), "GORACE=atexit_sleep_ms=0"}
	if noEdge {
		env = append(env, "PERSONA_HUB_EDGE=0")
	}
	if dumpFails {
		bindir := filepath.Join(root, "blocked-dump")
		if err := os.Mkdir(bindir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(bindir, "pg_dump"), []byte("#!/bin/sh\nexit 17\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		env[2] = "PATH=" + bindir + string(os.PathListSeparator) + os.Getenv("PATH")
	}
	if assertFails {
		env = append(env, "PERSONA_CUTOVER_DRILL_ASSERT=fail")
	}
	client := &http.Client{Timeout: updateRequestLimit + 10*time.Second}
	httpBase := "http://" + address
	run := upgradetest.StartProgram(t, target, env)
	waitDrillBuild(t, client, httpBase, referenceBuild(cutoverPrevious).Number, true)
	waitDrillFile(t, filepath.Join(root, "manager-v1.0.0"), "first")
	drillRequest(t, client, httpBase+"/api/v1/hub/update/check", `{}`)
	drillRequest(t, client, httpBase+"/api/v1/hub/update", `{"now":true}`)
	state := installupgrade.InstallStateAt(root)
	if dumpFails {
		waitDrill(t, func() bool {
			_, err := os.Stat(update.RolledBackPath(filepath.Join(root, "update")))
			if err == nil {
				return true
			}
			raw, _ := readDrillGET(client, httpBase+"/api/v1/hub/update")
			return bytes.Contains(raw, []byte(`"rolled_back"`))
		})
		waitDrillBuild(t, client, httpBase, referenceBuild(cutoverPrevious).Number, true)
		waitDrillFile(t, filepath.Join(root, "manager-v1.0.0"), "first,last")
		if status, err := state.Inspect(); err != nil || status.Phase() != installupgrade.NoAttempt() {
			t.Fatalf("rollback left an active intent: %s %v", status.Phase(), err)
		}
		trace.Seed("Pair", "resolved", "old", "end", "rollback")
		if manifests, _ := filepath.Glob(filepath.Join(state.BackupRoot(), "*", "manifest.json")); len(manifests) != 0 {
			t.Fatalf("published %d incomplete archives", len(manifests))
		}
		return
	}

	if !includeHub && !assertFails {
		waitDrillBuild(t, client, httpBase, referenceBuild(cutoverNext).Number, true)
		waitDrillFile(t, filepath.Join(root, "manager-v2.0.0"), "first,last")
		if status, err := state.Inspect(); err != nil || status.Phase() != installupgrade.NoAttempt() {
			t.Fatalf("confirmation left an active intent: %s %v", status.Phase(), err)
		}
		manifest, _ := upgradetest.ReadManifest(t, state.BackupRoot())
		upgradetest.CheckDatabases(t, manifest, map[string]string{"manager": managerID})
		d, err := db.Attach(t.Context(), managerURL, db.ManagerSet)
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close()
		ledger, err := db.ReadMigrationLedger(t.Context(), d)
		if err != nil {
			t.Fatal(err)
		}
		receipt, ok := ledger.Receipt(db.ManagerMigrationTrack(), "split-drill-entries")
		if !ok || receipt.Generation != 2 {
			t.Fatalf("receipt = %+v, %t", receipt, ok)
		}
		trace.Seed("Pair", "resolved", "new", "end", "none")
		return
	}

	run.WaitExit(t)
	status, err := state.Inspect()
	wantPhase := installupgrade.Committed()
	if assertFails {
		wantPhase = installupgrade.CommitUnknown()
	}
	if err != nil || status.Phase() != wantPhase {
		t.Fatalf("expected %s, got %s: %v", wantPhase, status.Phase(), err)
	}
	if verdict, err := state.ClaimRollback(status.AttemptID()); err != nil || verdict != installupgrade.RollbackBlocked() {
		t.Fatalf("old program rollback was permitted: %v %v", verdict, err)
	}
	manifest, destination := upgradetest.ReadManifest(t, state.BackupRoot())
	expected := map[string]string{"manager": managerID}
	if includeHub {
		expected["hub"] = hubID
	}
	upgradetest.CheckDatabases(t, manifest, expected)
	if assertFails {
		trace.Seed("Pair", "commit_unknown", "", "off", "")
		upgradetest.CheckOldRows(t, managerURL)
		return
	}
	trace.Seed("Pair", "committed", "", "off", "")

	// Try the previous Hub while the fence is still active. It must refuse before opening or serving its database.
	refused := exec.CommandContext(t.Context(), target+".prev", "hub", "run")
	refused.Env = append(env, "PERSONA_HUB_EDGE=0")
	if out, err := refused.CombinedOutput(); err == nil || !bytes.Contains(out, []byte(installupgrade.ErrInstallState.Error())) {
		t.Fatalf("previous program accepted before restore: %v %s", err, out)
	}
	upgradetest.Restore(t, base, root, target, destination, manifest)
	assertDrillShutdownEvent(t, hubURL)
	upgradetest.CheckOldRows(t, managerURL)
	if err := os.Remove(filepath.Join(root, "manager-v1.0.0")); err != nil {
		t.Fatal(err)
	}
	upgradetest.StartProgram(t, target, env)
	waitDrillBuild(t, client, httpBase, referenceBuild(cutoverPrevious).Number, true)
	waitDrillFile(t, filepath.Join(root, "manager-v1.0.0"), "first,last")
}

func drillPublisher(t *testing.T, includeHub bool, compressed []byte, digest string) string {
	t.Helper()
	build := referenceBuild(cutoverNext)
	requirements := upgradetest.DrillRequirements(includeHub)
	file := update.File{Name: "personad-linux-" + runtime.GOARCH + ".gz", Size: int64(len(compressed)),
		SHA256: fmt.Sprintf("%x", sha256.Sum256(compressed)), BinarySHA256: digest}
	file.Served = update.ThisEdition.Served(file.Name)
	m := update.Manifest{Version: build.Version, Build: build.Number, Commit: build.Commit, Protocol: proto.Protocol, MinClientProtocol: proto.MinClientProtocol,
		Edition: update.ThisEdition.Marker(), Released: time.Now().UTC(), HubPreflight: json.RawMessage(requirements),
		Files: map[string]update.File{"linux-" + runtime.GOARCH: file}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case testFeedPath():
			_ = json.NewEncoder(w).Encode(m)
		case "/dl/" + file.Remote():
			_, _ = w.Write(compressed)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func assertDrillShutdownEvent(t *testing.T, hubURL string) {
	t.Helper()
	d, err := db.Attach(t.Context(), hubURL, db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	var eventLog savedEventLog
	ok, err := d.Setting(t.Context(), eventLogKey, &eventLog)
	if !ok || err != nil {
		t.Fatalf("old Hub shutdown event log missing from restored snapshot: %t %v", ok, err)
	}
	for _, entry := range eventLog.Events {
		if bytes.Contains(entry.Body, []byte(`"backing_up"`)) {
			if bytes.Contains(entry.Body, []byte(hubURL)) || bytes.Contains(entry.Body, []byte(cutoverToken)) ||
				bytes.Contains(entry.Body, []byte("manifest.json")) || bytes.Contains(entry.Body, []byte("controlled-upgrade")) {
				t.Fatal("private data leaked into the progress event")
			}
			return
		}
	}
	t.Fatal("no controlled progress was saved before the old Hub stopped")
}

func waitDrill(t *testing.T, predicate func() bool) {
	t.Helper()
	deadline := time.NewTimer(25 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		if predicate() {
			return
		}
		select {
		case <-deadline.C:
			t.Fatal("timed out waiting for the recovery drill")
		case <-tick.C:
		}
	}
}

func waitDrillBuild(t *testing.T, client *http.Client, address string, build int64, confirmed bool) {
	t.Helper()
	waitDrill(t, func() bool {
		raw, err := readDrillGET(client, address+"/api/v1/health")
		var health update.Health
		return err == nil && json.Unmarshal(raw, &health) == nil && health.Build == build && health.Update.Confirmed == confirmed
	})
}

func waitDrillFile(t *testing.T, path, want string) {
	t.Helper()
	waitDrill(t, func() bool { data, err := os.ReadFile(path); return err == nil && string(data) == want })
}

func readDrillGET(client *http.Client, url string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	req.Header = http.Header{"Authorization": {"Bearer " + cutoverToken}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	return io.ReadAll(res.Body)
}

func drillRequest(t *testing.T, client *http.Client, url, body string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header = http.Header{"Authorization": {"Bearer " + cutoverToken}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		raw, _ := io.ReadAll(res.Body)
		t.Fatalf("controlled update request: %d %s", res.StatusCode, raw)
	}
}
