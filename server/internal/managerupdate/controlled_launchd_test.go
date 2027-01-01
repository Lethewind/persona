//go:build unix

package managerupdate

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/operations/backup"
	"github.com/nwverse/persona/server/internal/update"
	"github.com/nwverse/persona/server/internal/upgrade"
)

func TestLaunchdManagerCutoverRollbackVerdict(t *testing.T) {
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip("requires a disposable PostgreSQL cluster")
	}
	requireManagerDrillClients(t, base)
	useReferenceManager(t, "complete")
	for _, phase := range []string{"unacknowledged", "quiesced", "may_commit", "committed", "chain", "old_writer"} {
		t.Run(phase, func(t *testing.T) {
			c, p := fixture(t)
			url := prepareManagerDrillDB(t, base)
			if err := writeJSON(filepath.Join(p.Dir, "manager.json"), map[string]string{"id": p.ManagerID, "database_url": url}); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p.Binary, []byte("#!/bin/sh\nprintf 'v1.0.0\\nchannel release, build 1\\n'\n"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(p.Binary, 0700); err != nil {
				t.Fatal(err)
			}
			var err error
			p.ConfigSHA256, err = hashFile(filepath.Join(p.Dir, "manager.json"))
			if err != nil {
				t.Fatal(err)
			}
			p.PreviousSHA256, err = hashFile(p.Binary)
			if err != nil {
				t.Fatal(err)
			}
			if phase == "chain" || phase == "old_writer" {
				useReferenceManager(t, "chain")
				c.Exe, err = os.Executable()
				if err != nil {
					t.Fatal(err)
				}
				p.BinarySHA256, err = hashFile(c.Exe)
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv(managerDrill, "guardian")
				t.Setenv(launcherWaitEnv, "") // launchd starts the installed service without the package environment.
				t.Setenv("GORACE", "atexit_sleep_ms=0")
			}
			prepare(t, p)
			state := managerInstallState(p.Dir)
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			loaded, oldRestarts, stops := true, 0, 0
			override := c.Command
			c.Command = func(ctx context.Context, command string, args ...string) ([]byte, error) {
				if command != "/bin/launchctl" {
					return override(ctx, command, args...)
				}
				switch args[0] {
				case "print":
					if !loaded {
						return nil, errors.New("fixture launchd job is unloaded")
					}
				case "bootout":
					loaded = false
					stops++
					if stops == 1 {
						status, err := state.Inspect()
						if err != nil || status.Phase() != upgrade.Prepared() {
							t.Fatalf("first launchd stop before switch intent: %v, %v", status.Phase(), err)
						}
						if phase == "unacknowledged" {
							cancel()
							return nil, nil
						}
						conn, err := pgx.Connect(ctx, url)
						if err != nil {
							t.Fatal(err)
						}
						_, err = conn.Exec(ctx, `INSERT INTO reference_entries VALUES (2, 'second', 'shutdown')`)
						if err := errors.Join(err, conn.Close(ctx)); err != nil {
							t.Fatal(err)
						}
						if phase == "old_writer" {
							dropManagerDestination(t, state)
						}
						return nil, state.MarkQuiesced(status.AttemptID())
					}
					return nil, nil
				case "bootstrap":
					sum, err := hashFile(p.Binary)
					if err != nil {
						t.Fatal(err)
					}
					if sum == p.PreviousSHA256 {
						oldRestarts++
						loaded = true
						status, err := state.Inspect()
						if err != nil || status.Phase() != upgrade.NoAttempt() {
							t.Fatalf("previous program started before rollback resolved: %v, %v", status.Phase(), err)
						}
						return nil, nil
					}
					if sum != p.BinarySHA256 || loaded {
						t.Fatal("candidate replaced a live service or did not match the verified image")
					}
					if phase == "old_writer" {
						t.Fatal("the guardian launched after losing the chain destination")
					}
					if phase == "chain" {
						cmd := exec.CommandContext(ctx, p.Binary, "manager", "run", "--dir", p.Dir)
						if output, err := cmd.CombinedOutput(); err != nil {
							t.Fatalf("candidate: %v: %s", err, output)
						}
						loaded = true
						ready := Ready{ManagerID: p.ManagerID, RunID: p.RunID, PID: 777, Exe: p.Binary, Source: p.Source, Version: p.Version, NativeSHA256: p.BinarySHA256, ConfigSHA256: p.ConfigSHA256, Connected: true, StoresOpened: true, At: c.Now()}
						return nil, writeJSON(filepath.Join(txDir(p), "ready.json"), ready)
					}
					if phase != "quiesced" {
						status, err := state.Inspect()
						if err != nil || status.Phase() != upgrade.Quiesced() {
							t.Fatalf("candidate boot status: %v, %v", status.Phase(), err)
						}
						archive, err := backup.NewManagerControlledBackup(p.Dir, "v1.0.0", p.Version, developmentStatePath(p.Dir), i18n.En)
						if err != nil {
							t.Fatal(err)
						}
						target, err := backup.ControlledTarget(db.ManagerMigrationTrack().String(), url)
						if err != nil {
							t.Fatal(err)
						}
						var atCommit func()
						if phase == "may_commit" {
							atCommit = func() {
								// The independently running watchdog can lose its candidate as soon as commit
								// permission is published. Its actual rollback entry must respect that fence.
								r, err := c.rollback(ctx, p, errors.New("fixture guardian interrupted"))
								if err != nil || r.Phase != "recovery_blocked" || oldRestarts != 0 {
									t.Fatalf("may_commit rollback: receipt %s, restarts %d, error %v", r.Phase, oldRestarts, err)
								}
							}
						}
						if err := state.ExecuteCutover(ctx, status.AttemptID(), referenceManagerRegistry("complete"), standalonePublishedPolicy, referenceManagerCompatibility, []backup.Target{target}, archive, []update.Swapped{{Target: p.Binary, Prev: filepath.Join(txDir(p), "previous")}}, nil, atCommit, nil); err != nil {
							t.Fatal(err)
						}
						loaded = true
					}
					return nil, errors.New("fixture candidate failed to start serving")
				case "kickstart":
					t.Fatal("controlled update used the unchanged ordinary restart path")
				}
				return override(ctx, command, args...)
			}
			confirmed := make(chan error, 1)
			if phase == "chain" {
				go func() {
					tick := time.NewTicker(20 * time.Millisecond)
					defer tick.Stop()
					for {
						select {
						case <-ctx.Done():
							return
						case <-tick.C:
							if r, err := readReceipt(p); err == nil && r.Ready != nil {
								confirmed <- c.Acknowledge(ctx, p, "confirm")
								return
							}
						}
					}
				}()
			}
			r, err := c.Run(ctx, p)
			if err != nil {
				t.Fatal(err)
			}
			sum, err := hashFile(p.Binary)
			if err != nil {
				t.Fatal(err)
			}
			if phase == "chain" {
				if r.Phase != "confirmed" || !r.Controlled || sum != p.BinarySHA256 || oldRestarts != 0 {
					t.Fatalf("guardian failed to confirm: %+v", r)
				}
				if err := <-confirmed; err != nil {
					t.Fatal(err)
				}
				assertManagerChain(t, state, url)
			} else if phase == "unacknowledged" || phase == "quiesced" || phase == "old_writer" {
				if phase == "old_writer" && !strings.Contains(r.Error, "bridge release") {
					t.Fatalf("missing bridge advice: %+v", r)
				}
				if r.Phase != "rollback" || sum != p.PreviousSHA256 || oldRestarts != 1 || !loaded {
					t.Fatalf("pre-commit rollback: phase %s, old restarts %d, loaded %v", r.Phase, oldRestarts, loaded)
				}
			} else {
				if r.Phase != "recovery_blocked" || sum != p.BinarySHA256 || oldRestarts != 0 || loaded {
					t.Fatalf("post-boundary guard: phase %s, old restarts %d, loaded %v", r.Phase, oldRestarts, loaded)
				}
				if _, err := os.Stat(activePath(p)); err != nil {
					t.Fatal("recovery released the active transaction", err)
				}
				status, err := state.Inspect()
				if err != nil || status.Phase() != upgrade.RecoveryBlocked() {
					t.Fatalf("committed startup failure: %v, %v", status.Phase(), err)
				}
				root, _, _ := status.Intent().RecoveryMaterial()
				if _, err := os.Stat(filepath.Join(root, "manifest.json")); err != nil {
					t.Fatal(err)
				}
				if r, err := c.Run(t.Context(), p); err != nil || r.Phase != "recovery_blocked" || oldRestarts != 0 {
					t.Fatalf("restart of launchd guardian: receipt %s, restarts %d, error %v", r.Phase, oldRestarts, err)
				}
			}
		})
	}
}

func TestDevelopmentCutoverIgnoresAnOrdinaryPackage(t *testing.T) {
	if got, err := ManagerCutoverGeneration(nil); got != 0 || err != nil {
		t.Fatalf("absent package declaration selected a migration: %d, %v", got, err)
	}
	dir := t.TempDir()
	plan, _, err := selectManagerCutover(t.Context(), dir, 0, "")
	if err != nil || !plan.Empty() {
		t.Fatalf("ordinary package reached the database or provisioning: %v", err)
	}
	if ok, err := update.Load(developmentStatePath(dir), new(developmentState)); ok || err != nil {
		t.Fatalf("ordinary package wrote upgrade state: %v, %v", ok, err)
	}
}

// interruptDevelopmentCutover prepares a journal for the followed build and
// returns a check that recovery has moved past this prepared attempt.
func interruptDevelopmentCutover(t *testing.T, dir string, build update.Build, staged, next *DevelopmentImage) func() {
	t.Helper()
	pending, candidate := managerInstallState(dir), upgrade.NewCandidateID()
	intent, err := upgrade.NewSwitchIntent(candidate, pending.BackupPath(candidate, time.Now()), []string{"manager"}, []string{staged.binary(dir)})
	if err != nil {
		t.Fatal(err)
	}
	id, err := pending.Begin(intent)
	if err != nil {
		t.Fatal(err)
	}
	// Only a live database yields a cutover plan, so the journal gets the followed build's part here.
	journal := map[string]any{}
	if _, err := update.Load(pending.DiagnosticPath(), &journal); err != nil {
		t.Fatal(err)
	}
	journal["candidate_build"] = next.Target.Build
	journal["cutover"] = []map[string]any{{"part": "manager", "identity": "database", "from_generation": 1}}
	journal["standalone_manager"] = map[string]any{"path": next.binary(dir), "sha256": next.SHA256, "commit": next.Target.Commit,
		"from_version": build.Version, "to_version": next.Target.Version}
	if err := update.Save(pending.DiagnosticPath(), journal); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if status, err := pending.Inspect(); err != nil || status.AttemptID() == id && status.Phase() == upgrade.Prepared() {
			t.Fatalf("the interrupted cutover was not recovered: %v, %v", status.Phase(), err)
		}
	}
}

func TestManagerCutoverBindsTheServingDatabase(t *testing.T) {
	useReferenceManager(t, "complete")
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip("requires a disposable PostgreSQL cluster")
	}
	requireManagerDrillClients(t, base)
	dir := t.TempDir()
	configured := prepareManagerDrillDB(t, base)
	if err := writeJSON(filepath.Join(dir, "manager.json"), map[string]string{"database_url": configured}); err != nil {
		t.Fatal(err)
	}
	actual, err := db.Attach(t.Context(), prepareManagerDrillDB(t, base), db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer actual.Close()
	identity, err := actual.Identity(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if plan, _, err := selectManagerCutover(t.Context(), dir, 1, identity); err == nil || !plan.Empty() {
		t.Fatalf("package selected a different configured database: %v", err)
	}
	plan, _, err := selectManagerCutover(t.Context(), dir, 1, "")
	if err != nil || plan.Empty() {
		t.Fatalf("guardian selection: %v", err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	prior, next := update.Build{Version: "previous", Number: 1}, update.Build{Version: "next", Number: 2, Commit: strings.Repeat("b", 40)}
	if _, err := beginManagerCutover(dir, plan, next, prior.Version, exe, strings.Repeat("a", 64), update.Swapped{Target: exe, Prev: exe}); err != nil {
		t.Fatal(err)
	}
	if ack, err := ObserveManagerShutdown(dir, prior, actual); err == nil || ack != nil {
		t.Fatalf("guardian accepted a different active database: %v", err)
	}
	correct, err := db.Attach(t.Context(), configured, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	ack, err := ObserveManagerShutdown(dir, prior, correct)
	correct.Close()
	if err != nil || ack == nil {
		t.Fatalf("guardian refused the actual database: %v", err)
	}
	state := managerInstallState(dir)
	if status, err := state.Inspect(); err != nil || status.Phase() != upgrade.Prepared() {
		t.Fatalf("observing the writer acknowledged prematurely: %v, %v", status.Phase(), err)
	}
	if err := ack(); err != nil {
		t.Fatal(err)
	}
}

func TestStandaloneManagerPreflightBeforeStoppingWriters(t *testing.T) {
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip("requires a disposable PostgreSQL cluster")
	}
	requireManagerDrillClients(t, base)
	dir := t.TempDir()
	url := prepareManagerDrillDB(t, base)
	if err := writeJSON(filepath.Join(dir, "manager.json"), map[string]string{"database_url": url}); err != nil {
		t.Fatal(err)
	}
	active, err := db.Attach(t.Context(), url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer active.Close()
	conn, err := pgx.Connect(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(t.Context())
	runSQL := func(sql string) {
		t.Helper()
		if _, err := conn.Exec(t.Context(), sql); err != nil {
			t.Fatal(err)
		}
	}
	image := DevelopmentImage{FromGeneration: 1, SHA256: strings.Repeat("a", 64)}
	if err := image.preflightStandalone(t.Context(), dir, active); err != nil {
		t.Fatalf("online preflight rejected its own serving connection: %v", err)
	}
	if err := update.Save(developmentRetryPath(dir), developmentRetry{SHA256: image.SHA256, PostStopFailures: 2}); err != nil {
		t.Fatal(err)
	}
	path := os.Getenv("PATH")
	t.Setenv("PATH", t.TempDir())
	start := time.Now()
	ok, err := image.PreflightStandalone(t.Context(), dir, active)
	if ok || err == nil || !strings.Contains(err.Error(), "pg_dump") {
		t.Fatalf("missing backup tool was admitted: %v", err)
	}
	retry := requireDevelopmentRetry(t, dir, image.SHA256, 2, start, 20*time.Second)
	if !strings.Contains(err.Error(), retry.Until.Format(time.RFC3339Nano)) {
		t.Fatalf("preflight failure omitted the retry deadline: %v", err)
	}
	t.Setenv("PATH", path)
	if ok, err := image.PreflightStandalone(t.Context(), dir, active); ok || err != nil {
		t.Fatalf("same digest was admitted during its online backoff: %t, %v", ok, err)
	}
	image.SHA256 = strings.Repeat("b", 64)
	if ok, err := image.PreflightStandalone(t.Context(), dir, active); !ok || err != nil {
		t.Fatalf("a different digest was held: %t, %v", ok, err)
	}
	root := managerInstallState(dir).BackupRoot()
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := image.preflightStandalone(t.Context(), dir, active); err == nil || !strings.Contains(err.Error(), "space or permissions") {
		t.Fatalf("non-private backup directory was admitted: %v", err)
	}
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	runSQL(`CREATE SUBSCRIPTION manager_fixture CONNECTION 'host=127.0.0.1 port=1'
		PUBLICATION manager_fixture WITH (connect = false, slot_name = 'manager_fixture')`)
	defer runSQL(`DROP SUBSCRIPTION manager_fixture`)
	defer runSQL(`ALTER SUBSCRIPTION manager_fixture SET (slot_name = NONE)`)
	runSQL(`ALTER SUBSCRIPTION manager_fixture ENABLE`)
	err = image.preflightStandalone(t.Context(), dir, active)
	runSQL(`ALTER SUBSCRIPTION manager_fixture DISABLE`)
	if err == nil || !strings.Contains(err.Error(), "logical replication") {
		t.Fatalf("enabled logical subscription was admitted: %v", err)
	}
	if err := image.preflightStandalone(t.Context(), dir, active); err != nil {
		t.Fatalf("repaired environment refused the same candidate: %v", err)
	}
	if status, err := managerInstallState(dir).Inspect(); err != nil || status.Phase() != upgrade.NoAttempt() {
		t.Fatalf("online preflight opened a cutover attempt: %s, %v", status.Phase(), err)
	}
	target, err := backup.ControlledTarget("manager", url)
	if err != nil {
		t.Fatal(err)
	}
	if err := backup.QuiescedDatabase(t.Context(), target, target.Database, false); err == nil || !strings.Contains(err.Error(), "other connection") {
		t.Fatalf("stopped backup accepted an online Manager: %v", err)
	}
}

func TestInterruptedControlledGuardianRequiresARecordedRestore(t *testing.T) {
	for _, phase := range []string{"applied", "previous_restored"} {
		t.Run(phase, func(t *testing.T) {
			c, p := fixture(t)
			prepare(t, p)
			if err := copyExclusive(p.Binary, filepath.Join(txDir(p), "previous")); err != nil {
				t.Fatal(err)
			}
			if phase == "applied" {
				if err := replaceImage(c.Exe, p.Binary); err != nil {
					t.Fatal(err)
				}
			}
			saved := receipt(p, phase, nil)
			saved.Controlled = true
			if err := writeJSON(activePath(p), p); err != nil {
				t.Fatal(err)
			}
			if err := writeJSON(filepath.Join(txDir(p), "receipt.json"), saved); err != nil {
				t.Fatal(err)
			}
			boots := 0
			command := c.Command
			c.Command = func(ctx context.Context, cmd string, args ...string) ([]byte, error) {
				if cmd == "/bin/launchctl" && (args[0] == "bootstrap" || args[0] == "kickstart") {
					boots++
				}
				return command(ctx, cmd, args...)
			}
			r, err := c.Run(t.Context(), p)
			sum, hashErr := hashFile(p.Binary)
			if err != nil || hashErr != nil {
				t.Fatalf("inspect guardian: %v, %v", err, hashErr)
			}
			if phase == "applied" {
				if r.Phase != "recovery_blocked" || boots != 0 || sum != p.BinarySHA256 {
					t.Fatalf("lost journal granted rollback: %s, %d boots", r.Phase, boots)
				}
			} else if r.Phase != "rollback" || boots != 1 || sum != p.PreviousSHA256 {
				t.Fatalf("recorded pre-commit restoration did not resume: %s, %d boots", r.Phase, boots)
			}
		})
	}
}

func dropManagerDestination(t *testing.T, state upgrade.InstallState) {
	t.Helper()
	path := state.DiagnosticPath()
	var record map[string]any
	if ok, err := update.Load(path, &record); !ok || err != nil {
		t.Fatal(err)
	}
	change := record["cutover"].([]any)[0].(map[string]any)
	if change["to_generation"] != float64(3) {
		t.Fatalf("missing planned destination: %v", change)
	}
	delete(change, "to_generation")
	if err := writeJSON(path, record); err != nil {
		t.Fatal(err)
	}
}

func assertManagerChain(t *testing.T, state upgrade.InstallState, url string) {
	t.Helper()
	if status, err := state.Inspect(); err != nil || status.Phase() != upgrade.NoAttempt() {
		t.Fatalf("unconfirmed: %v, %v", status.Phase(), err)
	}
	paths, err := filepath.Glob(filepath.Join(state.BackupRoot(), "snapshot-*", "manifest.json"))
	if err != nil || len(paths) != 1 {
		t.Fatalf("expected one recovery set: %v %v", paths, err)
	}
	var manifest struct {
		Databases []struct {
			Part string
			From int64 `json:"from_generation"`
			To   int64 `json:"to_generation"`
		}
	}
	if ok, err := update.Load(paths[0], &manifest); !ok || err != nil {
		t.Fatal(err)
	}
	if d := manifest.Databases; len(d) != 1 || d[0].Part != "manager" || d[0].From != 1 || d[0].To != 3 {
		t.Fatalf("recovery set: %+v", d)
	}
	d, err := db.Attach(t.Context(), url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	ledger, err := db.ReadMigrationLedger(t.Context(), d)
	receipts := ledger.Receipts(db.ManagerMigrationTrack())
	if err != nil || len(receipts) != 2 || receipts[0].UnitID != "reference_manager_split" || receipts[1].UnitID != "reference_manager_finish" || receipts[1].Generation != 3 {
		t.Fatalf("Manager receipts: %+v, %v", receipts, err)
	}
}

func TestManagerCandidateRejectsBeforeCommit(t *testing.T) {
	useReferenceManager(t, "chain")
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip("requires a disposable PostgreSQL cluster")
	}
	ctx := t.Context()
	dir := t.TempDir()
	raw := prepareManagerDrillDB(t, base)
	// The same contents under another name, copied while nothing is connected to raw; raw's cleanup drops it too.
	twin, err := dbtest.Clone(ctx, base, db.DatabaseName(raw), dbtest.Scratch(raw))
	if err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(filepath.Join(dir, "manager.json"), map[string]string{"database_url": raw}); err != nil {
		t.Fatal(err)
	}
	plan, _, err := selectManagerCutover(ctx, dir, 2, "")
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	sum, err := hashFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	launcher := update.Build{Version: "previous", Number: 1}
	staged := stageReferenceManager(t, dir, exe, true)
	dbHandle, err := db.Attach(ctx, raw, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	staged.FromGeneration = 2
	staged.ActiveDatabase, err = dbHandle.Identity(ctx)
	dbHandle.Close()
	if err != nil {
		t.Fatal(err)
	}
	for _, checked := range []bool{false, true} {
		staged.CheckedChain = checked
		s := developmentState{Launcher: launcherIdentity(launcher)}
		if checked {
			s.Launcher = "different/1/"
		}
		cutover, err := prepareDevelopmentCutover(ctx, dir, launcher, &s, staged)
		if cutover.active() || !errors.Is(err, errManagerBridge) {
			t.Fatalf("unsafe launcher handoff: %v", err)
		}
	}
	build := developmentBuild(staged)
	id, err := beginManagerCutover(dir, plan, build, "previous", exe, sum, update.Swapped{Target: exe, Prev: exe})
	if err != nil {
		t.Fatal(err)
	}
	state := managerInstallState(dir)
	if err := state.MarkQuiesced(id); err != nil {
		t.Fatal(err)
	}
	reject := func(ctx context.Context, url string, want string) {
		t.Helper()
		ok, err := AdmitManagerStartup(ctx, dir, build, url)
		if ok || err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("candidate admission = %t, %v, want %q", ok, err, want)
		}
		status, err := state.Inspect()
		if err != nil || status.Phase() != upgrade.Quiesced() || status.BlocksRollback() {
			t.Fatalf("lost rollback: %v, %v", status.Phase(), err)
		}
	}
	short, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	reject(short, raw, "deadline exceeded")
	reject(ctx, twin, "no longer matches")
	conn, err := pgx.Connect(ctx, raw)
	if err != nil {
		t.Fatal(err)
	}
	_, err = conn.Exec(ctx, `CREATE SCHEMA alternate;
		CREATE TABLE alternate.schema_migrations (LIKE public.schema_migrations INCLUDING ALL);
		INSERT INTO alternate.schema_migrations SELECT * FROM public.schema_migrations;`)
	if err := errors.Join(err, conn.Close(ctx)); err != nil {
		t.Fatal(err)
	}
	other := managerSchemaURL(t, raw, "alternate")
	reject(ctx, other, "no longer matches")
	dropManagerDestination(t, state)
	reject(ctx, raw, "bridge release")
	if paths, err := filepath.Glob(filepath.Join(state.BackupRoot(), "snapshot-*")); err != nil || len(paths) != 0 {
		t.Fatalf("unexpected dump: %v, %v", paths, err)
	}
}

func managerSchemaURL(t *testing.T, raw, schema string) string {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	return u.String()
}

func TestManagerAuthorityAndSelectionRespectSchema(t *testing.T) {
	useReferenceManager(t, "chain")
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip("requires a disposable PostgreSQL cluster")
	}
	ctx := t.Context()
	raw := prepareManagerDrillDB(t, base)
	c, p := fixture(t)
	c.FileCheck = func(string, int) error { return nil }
	path := filepath.Join(p.Dir, "manager.json")
	configure := func(schema string) {
		t.Helper()
		if err := writeJSON(path, map[string]string{"id": p.ManagerID, "database_url": managerSchemaURL(t, raw, schema)}); err != nil {
			t.Fatal(err)
		}
		var err error
		p.ConfigSHA256, err = hashFile(path)
		if err != nil {
			t.Fatal(err)
		}
	}
	active, err := db.Attach(ctx, raw, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer active.Close()
	id, err := active.Identity(ctx)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, raw)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, `CREATE SCHEMA alternate;
		CREATE TABLE alternate.settings (LIKE public.settings INCLUDING ALL);
		INSERT INTO alternate.settings(key,value) VALUES ('assistant','{"main":"example","machine_id":"fixture"}')`); err != nil {
		t.Fatal(err)
	}
	configure("alternate,public")
	if _, err := c.ReadAuthority(ctx, p); err == nil {
		t.Fatal("accepted authority from a shadow table")
	}
	configure("alternate")
	if _, err := conn.Exec(ctx, "CREATE TABLE alternate.schema_migrations (LIKE public.schema_migrations INCLUDING ALL)"); err != nil {
		t.Fatal(err)
	}
	if a, err := c.ReadAuthority(ctx, p); err != nil || a.Main != "example" {
		t.Fatalf("private authority: %+v, %v", a, err)
	}
	if _, _, err := selectManagerCutover(ctx, p.Dir, 2, id); err == nil || !strings.Contains(err.Error(), "configured database changed") {
		t.Fatalf("different serving schema: %v", err)
	}
	configure("public")
	if _, err := conn.Exec(ctx, "CREATE TABLE alternate.device_tokens(id int)"); err != nil {
		t.Fatal(err)
	}
	for _, current := range []string{"", id} {
		if _, _, err := selectManagerCutover(ctx, p.Dir, 2, current); err == nil || !strings.Contains(err.Error(), "separate database") {
			t.Fatalf("admitted a shared database: %v", err)
		}
	}
}

// TestStandaloneManagerPreflightRejectsZstdLessClient verifies that a
// pg_dump without zstd support blocks the Manager preflight before writers stop
// and before any backup root or cutover attempt is created.
func TestStandaloneManagerPreflightRejectsZstdLessClient(t *testing.T) {
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip("requires a disposable PostgreSQL cluster")
	}
	requireManagerDrillClients(t, base)
	dir := t.TempDir()
	url := prepareManagerDrillDB(t, base)
	if err := writeJSON(filepath.Join(dir, "manager.json"), map[string]string{"database_url": url}); err != nil {
		t.Fatal(err)
	}
	active, err := db.Attach(t.Context(), url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer active.Close()
	image := DevelopmentImage{FromGeneration: 1, SHA256: strings.Repeat("a", 64)}
	if err := image.preflightStandalone(t.Context(), dir, active); err != nil {
		t.Fatalf("real client must pass preflight: %v", err)
	}

	tools := t.TempDir()
	marker := filepath.Join(tools, "dump-called")
	pgDump := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$@" > %q
for arg in "$@"; do
  case "$arg" in
    --compress=zstd*) echo "compression algorithm zstd is unsupported" >&2; exit 1 ;;
  esac
done
exit 0
`, marker)
	for name, content := range map[string]string{
		"pg_dump":    pgDump,
		"pg_restore": "#!/bin/sh\nexit 0\n",
		"psql":       "#!/bin/sh\nexit 0\n",
	} {
		if err := os.WriteFile(filepath.Join(tools, name), []byte(content), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", tools)
	ok, err := image.PreflightStandalone(t.Context(), dir, active)
	if ok || err == nil || !strings.Contains(err.Error(), "pg_dump") || !strings.Contains(err.Error(), "zstd") {
		t.Fatalf("zstd-less pg_dump was admitted: ok=%v err=%v", ok, err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("probe did not invoke pg_dump: %v", err)
	}
	root := managerInstallState(dir).BackupRoot()
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("preflight created the backup root %s: %v", root, err)
	}
	if status, err := managerInstallState(dir).Inspect(); err != nil || status.Phase() != upgrade.NoAttempt() {
		t.Fatalf("preflight opened a cutover attempt: phase=%s err=%v", status.Phase(), err)
	}
}
