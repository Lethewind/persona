//go:build !hub_shard || hub_update

package hub

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/update"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

func TestOrdinaryReleaseRecoversAnIncompleteProgramSet(t *testing.T) {
	for _, build := range []int64{1, 2} {
		t.Run(fmt.Sprintf("build-%d", build), func(t *testing.T) {
			h := newTestHub(t)
			h.build.Number = build
			u := h.upd
			root := t.TempDir()
			target := filepath.Join(root, "personad")
			manager := filepath.Join(root, "persona-manager")
			added := filepath.Join(root, "persona-hub")
			next := filepath.Join(root, "candidate")
			for path, body := range map[string]string{target: "old hub", manager: "old manager", next: "new program"} {
				if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			p := update.Pending{FromBuild: 1, ToBuild: 2, Target: target,
				Programs: []update.Swapped{{Target: added}, {Target: manager}}}
			if err := update.PrepareProgramRecovery(&p); err != nil {
				t.Fatal(err)
			}
			if err := update.Save(update.PendingPath(u.dir), p); err != nil {
				t.Fatal(err)
			}
			// The main program and one split program were replaced before the installer stopped.
			for _, path := range []string{target, added} {
				if err := update.InstallPrepared(path, next); err != nil {
					t.Fatal(err)
				}
			}
			executed := false
			u.exec = func(path string) error {
				if path != target {
					t.Fatalf("wrong restored program: %s", path)
				}
				executed = true
				return nil
			}
			if bootUpdater(t, u) != (build == 2) || executed != (build == 2) {
				t.Fatal("startup did not take the recovery path for this build")
			}
			for path, want := range map[string]string{target: "old hub", manager: "old manager"} {
				if got, err := os.ReadFile(path); err != nil || string(got) != want {
					t.Errorf("%s: got %q, %v, want %q", filepath.Base(path), got, err, want)
				}
			}
			for _, path := range []string{added, update.PendingPath(u.dir)} {
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Errorf("recovery left %s: %v", filepath.Base(path), err)
				}
			}
		})
	}
}

func TestControlledDevelopmentBindsAdoptionWithoutWebOverride(t *testing.T) {
	h := newTestHub(t)
	u := h.upd
	releaseAdmissionDatabases(t, h, db.MigrationTrack{})
	hub, err := db.Attach(t.Context(), h.cfg.DatabaseURL, db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	var plan installupgrade.CutoverPlan
	ledger, err := db.ReadMigrationLedger(t.Context(), hub)
	if err != nil {
		t.Fatal(err)
	}
	if err := plan.Select(t.Context(), hub, ledger, db.HubMigrationTrack(), db.BaselineGeneration); err != nil {
		t.Fatal(err)
	}
	p := update.Pending{FromBuild: 1, ToBuild: 2, Target: filepath.Join(t.TempDir(), "personad"),
		Development: &update.DevelopmentCandidate{Commit: strings.Repeat("a", 40)}}
	if err := os.WriteFile(p.Target, []byte("old program"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := update.BeginDevelopmentAdoption(u.dir, p); err != nil {
		t.Fatal(err)
	}
	if err := update.PrepareDevelopmentAdoption(u.dir, &p); err != nil {
		t.Fatal(err)
	}
	if err := u.prepareControlled(&p, plan); err != nil {
		t.Fatal(err)
	}
	if err := u.detachDevelopmentWeb(&p); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{update.PendingPath(u.dir), update.DevelopmentAdoptionPath(u.dir)} {
		var journal update.Pending
		if ok, err := update.Load(path, &journal); err != nil || !ok ||
			journal.ControlledAttempt == "" || journal.ControlledAttempt != p.ControlledAttempt || journal.Web != "" {
			t.Fatalf("%s was not bound to the cutover: %v", filepath.Base(path), err)
		}
	}
}

func TestConfirmedDevelopmentAdoptionResumesAfterRestart(t *testing.T) {
	for _, point := range []string{"ordinary confirmation", "pending claimed", "attempt resolved", "packages published"} {
		t.Run(point, func(t *testing.T) {
			h := newTestHub(t)
			u := h.upd
			t.Setenv("PERSONA_NODE_BINARIES", t.TempDir())
			u.exec = func(string) error {
				t.Error("startup tried to roll back a confirmed development build")
				return nil
			}
			store := installState(u.dir)
			var id installupgrade.AttemptID
			p := update.Pending{FromBuild: 1, ToBuild: 2,
				Target: filepath.Join(t.TempDir(), "personad")}
			if point != "ordinary confirmation" {
				store, p = prepareControlledAttemptTo(t, u.dir, 202611021700)
				var err error
				id, err = installupgrade.ParseAttemptID(p.ControlledAttempt)
				if err != nil {
					t.Fatal(err)
				}
				for _, step := range []func(installupgrade.AttemptID) error{store.MarkMayCommit, store.RecordCommitted} {
					if err := step(id); err != nil {
						t.Fatal(err)
					}
				}
				p.ControlledReady = true
			}
			p.FromBuild, p.ToBuild = 202611021500, 202611021700
			p.FromVersion, p.ToVersion, p.Started = "v1.0.0", "web-dev-aaaaaaaaaaaa-202611021700", time.Now()
			p.Development = &update.DevelopmentCandidate{Commit: strings.Repeat("a", 40)}
			p.Prev = p.Target + ".prev"
			p.RecoveryReady, p.InstallComplete = true, true
			h.build.Number, h.build.Commit, h.version = p.ToBuild, p.Development.Commit, p.ToVersion
			for path, body := range map[string]string{p.Target: "confirmed program", p.Prev: "previous program"} {
				if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			staged := filepath.Join(u.stagedDir(p.ToBuild), "packages")
			if err := os.MkdirAll(staged, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(staged, "manifest.json"), []byte("verified package fixture"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := update.Save(update.PendingPath(u.dir), p); err != nil {
				t.Fatal(err)
			}
			adopting := update.DevelopmentAdoptionPath(u.dir)
			if err := os.MkdirAll(filepath.Dir(adopting), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(update.PendingPath(u.dir), adopting); err != nil {
				t.Fatal(err)
			}
			if point == "attempt resolved" || point == "packages published" {
				if err := store.Resolve(id); err != nil {
					t.Fatal(err)
				}
			}
			if point == "packages published" {
				if err := u.publishDevelopmentPackages(p); err != nil {
					t.Fatal(err)
				}
				if err := u.record(t.Context(), updateRecord{ToVersion: p.ToVersion, ToBuild: p.ToBuild,
					Commit: p.Development.Commit, Started: p.Started, Result: "updated", Source: "web-dev"}); err != nil {
					t.Fatal(err)
				}
			}
			if updating, err := u.boot(); updating != (point == "pending claimed") || err != nil {
				t.Fatalf("confirmed build did not resume startup: updating=%t, %v", updating, err)
			}
			if point == "pending claimed" {
				h.bus.mu.Lock()
				h.bus.current = map[string]*busConn{busAssistant: {presence: busPresence{Version: p.ToVersion}}}
				h.bus.mu.Unlock()
			}
			u.start(t.Context())
			waitForUpdate(t, u, "confirmation cleanup", func() bool { return !u.adoptionUnresolved() && u.view().State == "updated" })
			if status, err := store.Inspect(); err != nil || status.Phase() != installupgrade.NoAttempt() {
				t.Fatalf("confirmation left an active cutover: %v, %v", status.Phase(), err)
			}
			if program, err := os.ReadFile(p.Target); err != nil || string(program) != "confirmed program" {
				t.Fatalf("confirmed program was replaced: %q, %v", program, err)
			}
			retained := filepath.Join(u.packageStore(), p.ToVersion, "manifest.json")
			if got, err := os.ReadFile(retained); err != nil || string(got) != "verified package fixture" {
				t.Fatalf("confirmation did not publish the staged packages: %q, %v", got, err)
			}
			if _, err := os.Stat(update.RolledBackPath(u.dir)); !os.IsNotExist(err) {
				t.Fatalf("confirmed build recorded a rollback: %v", err)
			}
			u.mu.Lock()
			defer u.mu.Unlock()
			if len(u.settings.History) != 1 || u.settings.History[0].Result != "updated" {
				t.Fatalf("confirmation should have one history record: %+v", u.settings.History)
			}
		})
	}
}

// Abruptly exit a separate process at the real adoption boundaries: no deferred
// cleanup or in-memory pending record may assist the subsequent boot.
func TestDevelopmentCrashRecovery(t *testing.T) {
	if root := os.Getenv("PERSONA_TEST_ADOPTION_ROOT"); root != "" {
		var p update.Pending
		if ok, err := update.Load(filepath.Join(root, "fixture.json"), &p); !ok || err != nil {
			t.Fatal(err)
		}
		u := newUpdater(&Hub{cfg: &Config{dir: filepath.Join(root, "runtime")}})
		u.dir = filepath.Join(root, "update")
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		cut := func(point string) {
			if os.Getenv("PERSONA_TEST_ADOPTION_CUT") == point {
				os.Exit(23)
			}
		}
		must(update.BeginDevelopmentAdoption(u.dir, p))
		must(update.PrepareDevelopmentAdoption(u.dir, &p))
		cut("prepared")
		must(update.InstallPrepared(p.Target, filepath.Join(root, "new")))
		cut("hub")
		for _, program := range p.Programs {
			must(update.InstallPrepared(program.Target, filepath.Join(root, "new")))
		}
		cut("programs")
		if os.Getenv("PERSONA_TEST_ADOPTION_CUT") == "web-intent" {
			p.Web = filepath.Join(u.h.cfg.dir, "web")
			p.WebPrev = filepath.Join(u.dir, "development", "web-previous-2")
			must(update.Save(update.DevelopmentAdoptionPath(u.dir), p))
			cut("web-intent")
		}
		must(u.detachDevelopmentWeb(&p))
		cut("web") // after rename, before pending.json
		t.Fatal("unknown crash point")
	}
	for _, point := range []string{"prepared", "hub", "programs", "web-intent", "web"} {
		for _, runningBuild := range []int64{1, 2} {
			t.Run(fmt.Sprintf("%s/build-%d", point, runningBuild), func(t *testing.T) {
				root := t.TempDir()
				web := filepath.Join(root, "runtime", "web", "index.html")
				target := filepath.Join(root, "personad")
				program := filepath.Join(root, "persona-hub")
				added := filepath.Join(root, "persona-manager")
				data := filepath.Join(root, "runtime", "history")
				for path, content := range map[string]string{target: "old hub", program: "old program", web: "old Web", data: "current history", filepath.Join(root, "new"): "new program"} {
					if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(path, []byte(content), 0700); err != nil {
						t.Fatal(err)
					}
				}
				p := update.Pending{FromBuild: 1, ToBuild: 2, Target: target,
					Programs:    []update.Swapped{{Target: program}, {Target: added}},
					Development: &update.DevelopmentCandidate{Commit: strings.Repeat("a", 40)}}
				if err := update.Save(filepath.Join(root, "fixture.json"), p); err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestDevelopmentCrashRecovery$")
				command.Env = append(os.Environ(), "PERSONA_TEST_ADOPTION_ROOT="+root, "PERSONA_TEST_ADOPTION_CUT="+point)
				if out, err := command.CombinedOutput(); err == nil || command.ProcessState == nil || command.ProcessState.ExitCode() != 23 {
					t.Fatalf("crash fixture: %v %s", err, out)
				}
				h := newTestHub(t)
				h.build.Number = runningBuild
				u := h.upd
				u.dir = filepath.Join(root, "update")
				executed := false
				u.exec = func(path string) error {
					if path != target {
						t.Fatal("wrong restored executable", path)
					}
					executed = true
					return nil
				}
				var journal update.Pending
				if ok, err := update.Load(update.DevelopmentAdoptionPath(u.dir), &journal); !ok || err != nil {
					t.Fatal(err)
				}
				if !journal.RecoveryReady || journal.Prev == "" || len(journal.Programs) != 2 {
					t.Fatal("incomplete recovery journal")
				}
				staged := u.stagedDir(2)
				if err := os.MkdirAll(staged, 0700); err != nil {
					t.Fatal(err)
				}
				if pending := bootUpdater(t, u); pending != (runningBuild == 2) || executed != (runningBuild == 2) {
					t.Fatal("wrong recovery/re-exec disposition", pending, executed)
				}
				for path, want := range map[string]string{target: "old hub", program: "old program", web: "old Web", data: "current history"} {
					if got, err := os.ReadFile(path); err != nil || string(got) != want {
						t.Errorf("%s: %q %v", filepath.Base(path), got, err)
					}
				}
				for _, path := range []string{added, staged, update.DevelopmentAdoptionPath(u.dir)} {
					if _, err := os.Stat(path); !os.IsNotExist(err) {
						t.Errorf("recovery did not finish %s: %v", path, err)
					}
				}
				// A retry after recovery (or a crash between restoring Web and clearing
				// the journal) must not damage the already restored override.
				if err := update.RestoreAll(journal); err != nil {
					t.Fatal(err)
				}
				if bootUpdater(t, u) {
					t.Fatal("second boot replayed adoption")
				}
			})
		}
	}
}

func TestDevelopmentUnknownRecoveryIsRetained(t *testing.T) {
	for _, journal := range []string{"unready", "{", "{}"} {
		t.Run(journal, func(t *testing.T) {
			h := newTestHub(t)
			u := h.upd
			p := update.Pending{FromBuild: h.build.Number, ToBuild: 2, Target: filepath.Join(t.TempDir(), "personad"),
				Development: &update.DevelopmentCandidate{Commit: strings.Repeat("a", 40)}}
			if err := os.WriteFile(p.Target, []byte("untouched"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := update.BeginDevelopmentAdoption(u.dir, p); err != nil {
				t.Fatal(err)
			}
			if journal != "unready" {
				if err := os.WriteFile(update.DevelopmentAdoptionPath(u.dir), []byte(journal), 0600); err != nil {
					t.Fatal(err)
				}
			}
			staged := u.stagedDir(p.ToBuild)
			if err := os.MkdirAll(staged, 0700); err != nil {
				t.Fatal(err)
			}
			if bootUpdater(t, u) {
				t.Fatal("unknown adoption replayed")
			}
			u.pruneDownloads(0)
			if got, _ := os.ReadFile(p.Target); string(got) != "untouched" {
				t.Fatal("unknown preimage restored")
			}
			if !u.adoptionUnresolved() {
				t.Fatal("unknown journal cleared")
			}
			if _, err := os.Stat(staged); err != nil {
				t.Fatal("unknown staging removed", err)
			}
		})
	}
}

func TestDevelopmentFailedRestoreRetainsRecovery(t *testing.T) {
	h := newTestHub(t)
	u := h.upd
	target := filepath.Join(t.TempDir(), "personad")
	p := update.Pending{FromBuild: 1, ToBuild: 2, Target: target, Prev: target + ".prev",
		Development: &update.DevelopmentCandidate{Commit: strings.Repeat("a", 40)}}
	if err := os.WriteFile(target, []byte("new program"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := update.Save(update.PendingPath(u.dir), p); err != nil {
		t.Fatal(err)
	}
	if err := update.BeginDevelopmentAdoption(u.dir, p); err != nil {
		t.Fatal(err)
	}
	staged := u.stagedDir(p.ToBuild)
	if err := os.MkdirAll(staged, 0700); err != nil {
		t.Fatal(err)
	}
	artifact := filepath.Join(staged, "saved-node")
	if err := os.WriteFile(artifact, []byte("verified staged package"), 0600); err != nil {
		t.Fatal(err)
	}
	u.exec = func(string) error { t.Fatal("executed after failed restore"); return nil }
	u.rollback(p, "fixture: missing preimage")
	// A refused retry of the same build also must not delete retained staging.
	u.installCandidate(context.Background(), false, &update.Published{
		Manifest: &update.Manifest{Build: p.ToBuild}, Development: p.Development}, nil)
	// A normal startup must not discard material retained by a failed restore.
	u.pruneDownloads(0)
	for _, path := range []string{update.PendingPath(u.dir), update.DevelopmentAdoptionPath(u.dir), artifact} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("lost recovery file %s: %v", filepath.Base(path), err)
		}
	}
	if _, err := os.Stat(update.RolledBackPath(u.dir)); !os.IsNotExist(err) {
		t.Fatal("reported rollback before programs were restored", err)
	}
}

func TestDevelopmentCrashRecoveryFailureBlocksAttemptedBuild(t *testing.T) {
	for _, failure := range []string{"preimage", "exec"} {
		t.Run(failure, func(t *testing.T) {
			h := newTestHub(t)
			h.build.Number = 2
			u := h.upd
			target := filepath.Join(t.TempDir(), "personad")
			p := update.Pending{FromBuild: 1, ToBuild: 2, Target: target, Prev: target + ".prev", RecoveryReady: true,
				Development: &update.DevelopmentCandidate{Commit: strings.Repeat("a", 40)}}
			if err := os.WriteFile(target, []byte("attempted program"), 0700); err != nil {
				t.Fatal(err)
			}
			if failure == "exec" {
				if err := os.WriteFile(p.Prev, []byte("previous program"), 0700); err != nil {
					t.Fatal(err)
				}
			}
			if err := update.BeginDevelopmentAdoption(u.dir, p); err != nil {
				t.Fatal(err)
			}
			staged := u.stagedDir(2)
			if err := os.MkdirAll(staged, 0700); err != nil {
				t.Fatal(err)
			}
			executed := false
			u.exec = func(string) error { executed = true; return fmt.Errorf("fixture exec failed") }
			if pending, err := u.boot(); pending || err == nil {
				t.Fatal("failed crash recovery allowed attempted build startup", pending, err)
			}
			if executed != (failure == "exec") {
				t.Fatal("wrong restoration/exec boundary", executed)
			}
			u.pruneDownloads(0)
			if !u.adoptionUnresolved() {
				t.Fatal("failed recovery discarded adoption journal")
			}
			if _, err := os.Stat(staged); err != nil {
				t.Fatal("failed recovery discarded staging", err)
			}
			if err := os.WriteFile(p.Prev, []byte("previous program"), 0700); err != nil {
				t.Fatal(err)
			}
			u.exec = func(string) error { return nil }
			if !bootUpdater(t, u) || u.adoptionUnresolved() {
				t.Fatal("repaired recovery could not finish")
			}
			if _, err := os.Stat(staged); !os.IsNotExist(err) {
				t.Fatal("successful recovery kept obsolete staging", err)
			}
		})
	}
}
