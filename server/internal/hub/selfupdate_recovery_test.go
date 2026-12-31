//go:build !hub_shard || hub_update

package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/hub/updateprogram"
	"github.com/nwverse/persona/server/internal/hub/updateprogram/upgradetest"
	"github.com/nwverse/persona/server/internal/hubedge"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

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
	if err := update.BeginDevelopmentAdoption(u.Dir, p); err != nil {
		t.Fatal(err)
	}
	if err := update.PrepareDevelopmentAdoption(u.Dir, &p); err != nil {
		t.Fatal(err)
	}
	if err := u.PrepareControlled(&p, plan); err != nil {
		t.Fatal(err)
	}
	if err := u.DetachDevelopmentWeb(&p); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{update.PendingPath(u.Dir), update.DevelopmentAdoptionPath(u.Dir)} {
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
			u.Exec = func(string) error {
				t.Error("startup tried to roll back a confirmed development build")
				return nil
			}
			store := installState(u.Dir)
			var id installupgrade.AttemptID
			p := update.Pending{FromBuild: 1, ToBuild: 2,
				Target: filepath.Join(t.TempDir(), "personad")}
			if point != "ordinary confirmation" {
				store, p = prepareControlledAttemptTo(t, u.Dir, 202611021700)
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
			staged := filepath.Join(u.StagedDir(p.ToBuild), "packages")
			if err := os.MkdirAll(staged, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(staged, "manifest.json"), []byte("verified package fixture"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := update.Save(update.PendingPath(u.Dir), p); err != nil {
				t.Fatal(err)
			}
			adopting := update.DevelopmentAdoptionPath(u.Dir)
			if err := os.MkdirAll(filepath.Dir(adopting), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(update.PendingPath(u.Dir), adopting); err != nil {
				t.Fatal(err)
			}
			if point == "attempt resolved" || point == "packages published" {
				if err := store.Resolve(id); err != nil {
					t.Fatal(err)
				}
			}
			if point == "packages published" {
				if err := updateprogram.PublishDevelopmentPackages(u.Dir, p); err != nil {
					t.Fatal(err)
				}
				if err := u.Record(t.Context(), updateRecord{ToVersion: p.ToVersion, ToBuild: p.ToBuild,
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
			waitForUpdate(t, u, "confirmation cleanup", func() bool { return !u.AdoptionUnresolved() && u.View().State == "updated" })
			if status, err := store.Inspect(); err != nil || status.Phase() != installupgrade.NoAttempt() {
				t.Fatalf("confirmation left an active cutover: %v, %v", status.Phase(), err)
			}
			if program, err := os.ReadFile(p.Target); err != nil || string(program) != "confirmed program" {
				t.Fatalf("confirmed program was replaced: %q, %v", program, err)
			}
			retained := filepath.Join(u.PackageStore(), p.ToVersion, "manifest.json")
			if got, err := os.ReadFile(retained); err != nil || string(got) != "verified package fixture" {
				t.Fatalf("confirmation did not publish the staged packages: %q, %v", got, err)
			}
			if _, err := os.Stat(update.RolledBackPath(u.Dir)); !os.IsNotExist(err) {
				t.Fatalf("confirmed build recorded a rollback: %v", err)
			}
			u.Mu.Lock()
			defer u.Mu.Unlock()
			if len(u.Settings.History) != 1 || u.Settings.History[0].Result != "updated" {
				t.Fatalf("confirmation should have one history record: %+v", u.Settings.History)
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
		u.Dir = filepath.Join(root, "update")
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
		must(update.BeginDevelopmentAdoption(u.Dir, p))
		must(update.PrepareDevelopmentAdoption(u.Dir, &p))
		cut("prepared")
		must(update.InstallPrepared(p.Target, filepath.Join(root, "new")))
		cut("hub")
		for _, program := range p.Programs {
			must(update.InstallPrepared(program.Target, filepath.Join(root, "new")))
		}
		cut("programs")
		if os.Getenv("PERSONA_TEST_ADOPTION_CUT") == "web-intent" {
			p.Web = filepath.Join(u.h.cfg.dir, "web")
			p.WebPrev = filepath.Join(u.Dir, "development", "web-previous-2")
			must(update.Save(update.DevelopmentAdoptionPath(u.Dir), p))
			cut("web-intent")
		}
		must(u.DetachDevelopmentWeb(&p))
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
				u.Dir = filepath.Join(root, "update")
				executed := false
				u.Exec = func(path string) error {
					if path != target {
						t.Fatal("wrong restored executable", path)
					}
					executed = true
					return nil
				}
				var journal update.Pending
				if ok, err := update.Load(update.DevelopmentAdoptionPath(u.Dir), &journal); !ok || err != nil {
					t.Fatal(err)
				}
				if !journal.RecoveryReady || journal.Prev == "" || len(journal.Programs) != 2 {
					t.Fatal("incomplete recovery journal")
				}
				staged := u.StagedDir(2)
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
				for _, path := range []string{added, staged, update.DevelopmentAdoptionPath(u.Dir)} {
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

func TestDevelopmentFailedRestoreRetainsRecovery(t *testing.T) {
	h := newTestHub(t)
	u := h.upd
	target := filepath.Join(t.TempDir(), "personad")
	p := update.Pending{FromBuild: 1, ToBuild: 2, Target: target, Prev: target + ".prev",
		Development: &update.DevelopmentCandidate{Commit: strings.Repeat("a", 40)}}
	if err := os.WriteFile(target, []byte("new program"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := update.Save(update.PendingPath(u.Dir), p); err != nil {
		t.Fatal(err)
	}
	if err := update.BeginDevelopmentAdoption(u.Dir, p); err != nil {
		t.Fatal(err)
	}
	staged := u.StagedDir(p.ToBuild)
	if err := os.MkdirAll(staged, 0700); err != nil {
		t.Fatal(err)
	}
	artifact := filepath.Join(staged, "saved-node")
	if err := os.WriteFile(artifact, []byte("verified staged package"), 0600); err != nil {
		t.Fatal(err)
	}
	u.Exec = func(string) error { t.Fatal("executed after failed restore"); return nil }
	u.Rollback(p, "fixture: missing preimage")
	// A refused retry of the same build also must not delete retained staging.
	updateprogram.Install(context.Background(), u.InstallDeps(), &update.Published{Manifest: &update.Manifest{Build: p.ToBuild}, Development: p.Development}, false, nil)
	// A normal startup must not discard material retained by a failed restore.
	u.PruneDownloads(0)
	for _, path := range []string{update.PendingPath(u.Dir), update.DevelopmentAdoptionPath(u.Dir), artifact} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("lost recovery file %s: %v", filepath.Base(path), err)
		}
	}
	if _, err := os.Stat(update.RolledBackPath(u.Dir)); !os.IsNotExist(err) {
		t.Fatal("reported rollback before programs were restored", err)
	}
}

// pausingRelease is a release whose switch pauses the hub's writers first: it speaks another client protocol.
func pausingRelease(t *testing.T, edit func(*update.Manifest)) *fakePublisher {
	t.Helper()
	const program = "#!/bin/sh\nif [ \"$1\" = hub ]; then echo '{\"format\":1,\"checks\":[],\"checked_database_writes\":true}'; exit; fi\n" +
		"echo v2.0.0\necho 'channel release, build 202611021700'\n"
	return newPublisherWithProgram(t, "v2.0.0", 202611021700, program, func(m *update.Manifest) {
		m.Protocol++
		edit(m)
	})
}

// savedVersion makes h install development builds and returns a saved version to go back to, made under backup policy
// version policy.
func savedVersion(t *testing.T, h *Hub, policy int) *update.Published {
	t.Helper()
	u := h.upd
	u.Client = newUpdater(h).Client
	u.Loaded, u.Settings.Source, h.build.Commit = true, "web-dev", gitA
	h.cfg.Update.Development = &update.DevelopmentConfig{Backup: update.DevelopmentBackupConfig{Quiesce: []string{"pause"}, Resume: []string{"resume"}}}
	t.Setenv("PERSONA_NODE_BINARIES", t.TempDir())
	saved := update.DevelopmentVersion{ID: "snapshot-old", Version: "web-dev-old", Build: 202611010001, Commit: gitB}
	u.DevRun = savedVersionHelper(t, u, saved, policy)
	return &update.Published{Manifest: &update.Manifest{Version: saved.Version, Build: saved.Build, Commit: saved.Commit, Edition: h.build.Edition.Marker()},
		Development: &update.DevelopmentCandidate{Branch: "main", Commit: saved.Commit, BackupID: saved.ID}}
}

// installWhilePausing installs r and calls act once the installer has stopped admitting writes and waits for one under
// way: the recovery record is on disk and no program is replaced yet.
func installWhilePausing(t *testing.T, u *updater, r *update.Published, act func()) {
	t.Helper()
	quiesce, done := &u.h.quiesce, make(chan struct{})
	requireThat(t, quiesce.begin(), "writes were paused before the switch")
	go func() { defer close(done); updateprogram.Install(context.Background(), u.InstallDeps(), r, false, nil) }()
	waitForUpdate(t, u, "the writers to pause", func() bool { quiesce.mu.Lock(); defer quiesce.mu.Unlock(); return quiesce.paused })
	act()
	quiesce.end()
	awaitDone(t, done, 10*time.Second, "the failed switch did not end")
}

// requireRunningVersionKept checks what a failed switch leaves: the running program, no recovery record or download,
// one failure in the history that says why, and a hub that takes writes.
func requireRunningVersionKept(t *testing.T, u *updater, target, why string) {
	t.Helper()
	v := u.View()
	requireThat(t, v.State == "failed" && strings.Contains(v.Error, why), "state %q, error %q; want the failure to say %q", v.State, v.Error, why)
	requireThat(t, len(u.Settings.History) == 1 && u.Settings.History[0].Result == "failed", "history %+v", u.Settings.History)
	program, err := os.ReadFile(target)
	requireThat(t, err == nil && strings.Contains(string(program), "echo old"), "the running program was not put back: %q, %v", program, err)
	requireThat(t, !update.HasPendingRecovery(u.Dir) && !u.AdoptionUnresolved(), "a completed restore kept its recovery record")
	staged, _ := filepath.Glob(filepath.Join(u.Dir, "2026*"))
	requireThat(t, len(staged) == 0, "the failed update's downloads stayed: %v", staged)
	requireThat(t, u.h.quiesce.begin(), "writes stayed paused")
	u.h.quiesce.end()
}

func TestInstallGoesBackWhenTheRestartFails(t *testing.T) {
	h, _, target, _ := updatingHub(t, pausingRelease(t, func(*update.Manifest) {}), "release")
	h.upd.Exec = func(string) error {
		program, _ := os.ReadFile(target)
		requireThat(t, !strings.Contains(string(program), "echo old"), "restarted before the new program was in place")
		return errors.New("fixture: cannot run it")
	}
	r, err := h.upd.Check(t.Context())
	requireNoError(t, err)
	updateprogram.Install(t.Context(), h.upd.InstallDeps(), r, false, nil)
	requireRunningVersionKept(t, h.upd, target, "fixture: cannot run it")
}

// replaceWithDir blocks a file replacement even as root. Rollback can still remove the empty directory.
func replaceWithDir(path string) error {
	if err := os.Remove(path); err != nil {
		return err
	}
	return os.Mkdir(path, 0o700)
}

func TestInstallGoesBackWhenTheFinishedRecordCannotBeSaved(t *testing.T) {
	h, _, target, execs := updatingHub(t, pausingRelease(t, func(*update.Manifest) {}), "release")
	r, err := h.upd.Check(t.Context())
	requireNoError(t, err)
	installWhilePausing(t, h.upd, r, func() {
		requireThat(t, update.HasPendingRecovery(h.upd.Dir), "paused writers before the recovery record was saved")
		requireNoError(t, replaceWithDir(update.PendingPath(h.upd.Dir)))
	})
	requireRunningVersionKept(t, h.upd, target, "pending.json")
	requireThat(t, len(execs()) == 0, "restarted without a finished record")
}

// An open write that never ends cannot hold the switch forever. Giving up opens the hub for writes again.
func TestInstallGivesUpOnAWriteThatNeverEnds(t *testing.T) {
	p := pausingRelease(t, func(*update.Manifest) {})
	h, _, target, execs := updatingHub(t, p, "release")
	r, err := h.upd.Check(t.Context())
	requireNoError(t, err)
	h.upd.Client = newUpdater(h).Client // reads the release from files: an idle connection would hold the fake clock
	r.Source = "file://" + t.TempDir()
	requireNoError(t, os.WriteFile(filepath.Join(strings.TrimPrefix(r.Source, "file://"), r.Manifest.Files[runtime.GOOS+"-"+runtime.GOARCH].Remote()), gz(p.script), 0o600))
	synctest.Test(t, func(t *testing.T) {
		requireThat(t, h.quiesce.begin(), "writes were paused before the switch")
		h.upd.Running, h.upd.Now = true, true
		started := time.Now()
		updateprogram.Install(t.Context(), h.upd.InstallDeps(), r, false, nil)
		requireThat(t, time.Since(started) == developmentQuiesceWait, "gave up after %v, want %v", time.Since(started), developmentQuiesceWait)
		h.quiesce.end()
	})
	requireRunningVersionKept(t, h.upd, target, context.DeadlineExceeded.Error())
	requireThat(t, len(execs()) == 0, "restarted with a write under way")
}

func TestInstallRemovesABuildItCannotUse(t *testing.T) {
	h, _, _, _ := updatingHub(t, newPublisher(t, "unused", 202611021700), "release")
	r := savedVersion(t, h, update.MachineToolsBackupPolicyVersion)
	h.upd.Target = func() (string, error) { return "", errors.New("fixture: no program") }
	updateprogram.Install(t.Context(), h.upd.InstallDeps(), r, false, nil)
	left, err := os.ReadDir(filepath.Join(h.upd.Dir, "development"))
	requireThat(t, err == nil && len(left) == 0 && strings.Contains(h.upd.View().Error, "fixture: no program"), "left %v, %v after %q", left, err, h.upd.View().Error)
}

func TestInstallGoesBackWhenTheWebOverrideCannotMove(t *testing.T) {
	h, _, target, execs := updatingHub(t, newPublisher(t, "unused", 202611021700), "release")
	r := savedVersion(t, h, update.MachineToolsBackupPolicyVersion)
	web := filepath.Join(h.cfg.dir, "web", "index.html")
	requireNoError(t, os.MkdirAll(filepath.Dir(web), 0o700))
	requireNoError(t, os.WriteFile(web, []byte("old web"), 0o600))
	requireNoError(t, os.MkdirAll(filepath.Join(h.upd.Dir, "development", fmt.Sprintf("web-previous-%d", r.Manifest.Build)), 0o700))
	updateprogram.Install(t.Context(), h.upd.InstallDeps(), r, false, nil)
	requireRunningVersionKept(t, h.upd, target, "previous Web recovery directory already exists")
	page, err := os.ReadFile(web)
	requireThat(t, err == nil && string(page) == "old web" && len(execs()) == 0, "Web override %q, %v; restarts %v", page, err, execs())
}

// The tool layout goes back one extension at a time. When one of them cannot, those already moved return with the rest.
func TestInstallGoesBackWhenTheToolLayoutCannot(t *testing.T) {
	h, _, target, execs := updatingHub(t, newPublisher(t, "unused", 202611021700), "release")
	r := savedVersion(t, h, update.MachineToolsBackupPolicyVersion-1)
	tools := filepath.Join(h.cfg.dir, "extensions", "tools")
	program, record := filepath.Join(t.TempDir(), "fakenode"), filepath.Join(tools, "good", "versions", "1.0.0.json")
	requireNoError(t, os.WriteFile(program, []byte("#!/bin/sh\n"), 0o755))
	bin := filepath.Join(tools, "good", "machine-fakenode", "bin")
	requireNoError(t, errors.Join(os.MkdirAll(bin, 0o755), os.MkdirAll(filepath.Dir(record), 0o755), os.MkdirAll(filepath.Join(tools, "damaged"), 0o755),
		os.Symlink(program, filepath.Join(bin, "fakenode")), os.WriteFile(filepath.Join(tools, "damaged", "versions"), nil, 0o600)))
	reused, err := json.Marshal([]extension.ResolvedTool{{Name: "fakenode", Version: "1.0.0", Reused: true, Bin: bin, Path: program}})
	requireNoError(t, errors.Join(err, os.WriteFile(record, reused, 0o600)))
	extension.MigrateHubReusedTools(h.cfg.dir)
	current, err := os.ReadFile(record)
	requireThat(t, err == nil && strings.Contains(string(current), "machine-tools"), "the fixture is not in the current layout: %s, %v", current, err)

	updateprogram.Install(t.Context(), h.upd.InstallDeps(), r, false, nil)
	requireRunningVersionKept(t, h.upd, target, "is not a real directory")
	after, err := os.ReadFile(record)
	requireThat(t, err == nil && string(after) == string(current) && len(execs()) == 0, "tool layout %s, %v; restarts %v", after, err, execs())
}

func TestInstallGoesBackWhenAControlledSwitchCannotStart(t *testing.T) {
	for name, tc := range map[string]struct {
		why     string
		atPause func(dir string) error
	}{
		"no running hub to stop":   {why: "controlled update needs a running Hub to stop"},
		"finished record not kept": {why: "pending.json", atPause: func(dir string) error { return replaceWithDir(update.PendingPath(dir)) }},
		"directory not synced":     {why: os.ErrPermission.Error(), atPause: func(dir string) error { return os.Chmod(dir, 0o300) }},
	} {
		t.Run(name, func(t *testing.T) {
			if tc.why == os.ErrPermission.Error() && (runtime.GOOS == "windows" || os.Geteuid() == 0) {
				t.Skip("needs a directory the test cannot read")
			}
			h, _, target, execs := updatingHub(t, pausingRelease(t, func(m *update.Manifest) {
				m.HubPreflight = json.RawMessage(`{"format":1,"hub_from_generation":1}`)
			}), "release")
			u := h.upd
			releaseAdmissionDatabases(t, h, db.MigrationTrack{})
			upgradetest.OwnManager(t, os.Getenv(dbtest.Env), h.cfg.dir) // a controlled switch needs the Manager in a database of its own
			r, err := u.Check(t.Context())
			requireNoError(t, err)
			t.Cleanup(func() { os.Chmod(u.Dir, 0o700) })
			installWhilePausing(t, u, r, func() {
				status, err := installState(u.Dir).Inspect()
				requireThat(t, err == nil && status.Phase() == installupgrade.Prepared(), "paused writers in phase %v, %v", status.Phase(), err)
				if tc.atPause != nil {
					requireNoError(t, tc.atPause(u.Dir))
				}
			})
			requireNoError(t, os.Chmod(u.Dir, 0o700))
			if tc.why == os.ErrPermission.Error() {
				u.RemoveDownloads(u.StagedDir(r.Manifest.Build)) // the installer could not either: the fixture hid the directory
			}
			requireRunningVersionKept(t, u, target, tc.why)
			status, err := installState(u.Dir).Inspect()
			requireThat(t, err == nil && status.Phase() == installupgrade.NoAttempt(), "the attempt stayed in phase %v, %v", status.Phase(), err)
			requireThat(t, len(execs()) == 0 && u.cutoverShutdown.Load() == nil, "a refused switch went on")
		})
	}
}

// Fail closed, on purpose: the record is on disk but the system did not confirm its directory entry. No program was
// replaced, yet the record stays and holds back later updates until the next start settles it.
func TestInstallKeepsARecoveryRecordItCouldNotSync(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a directory the test cannot read")
	}
	h, _, target, execs := updatingHub(t, pausingRelease(t, func(*update.Manifest) {}), "release")
	u := h.upd
	r, err := u.Check(t.Context())
	requireNoError(t, err)
	requireNoError(t, os.MkdirAll(u.Dir, 0o700))
	requireNoError(t, os.Chmod(u.Dir, 0o300)) // entries can be made, but the directory cannot be opened to sync it
	t.Cleanup(func() { os.Chmod(u.Dir, 0o700) })
	updateprogram.Install(t.Context(), u.InstallDeps(), r, false, nil)
	requireNoError(t, os.Chmod(u.Dir, 0o700))
	requireThat(t, u.View().State == "failed" && strings.Contains(u.View().Error, os.ErrPermission.Error()), "update %+v", u.View())
	var record update.Pending
	ok, err := update.Load(update.PendingPath(u.Dir), &record)
	requireThat(t, ok && err == nil && record.RecoveryReady && !record.InstallComplete, "recovery record %+v, %v, %v", record, ok, err)
	before, _ := os.ReadFile(update.PendingPath(u.Dir))

	requireNoError(t, u.Begin(t.Context(), true))
	waitForUpdate(t, u, "the refused retry", func() bool { u.Mu.Lock(); defer u.Mu.Unlock(); return len(u.Settings.History) == 2 })
	requireThat(t, u.View().Error == su(h.userLang(), "broadcast_recovery"), "retry failed with %q", u.View().Error)
	after, _ := os.ReadFile(update.PendingPath(u.Dir))
	program, _ := os.ReadFile(target)
	requireThat(t, string(after) == string(before) && strings.Contains(string(program), "echo old") && len(execs()) == 0,
		"the retry changed the record or the program: %s, %s", after, program)
	requireThat(t, h.quiesce.begin(), "writes were paused although nothing was replaced")
	h.quiesce.end()
}

// Fail closed, on purpose: programs of two versions may be on disk after a restore that failed. The hub takes no
// writes from then on and keeps everything the next start needs to finish the restore.
func TestInstallKeepsWritesPausedAfterAFailedRestore(t *testing.T) {
	h, _, target, _ := updatingHub(t, pausingRelease(t, func(*update.Manifest) {}), "release")
	u := h.upd
	u.Exec = func(string) error {
		return errors.Join(os.Rename(target+".prev", target+".lost"), errors.New("fixture: cannot run it"))
	}
	r, err := u.Check(t.Context())
	requireNoError(t, err)
	updateprogram.Install(t.Context(), u.InstallDeps(), r, false, nil)
	requireThat(t, u.View().State == "failed" && strings.Contains(u.View().Error, "fixture: cannot run it"), "update %+v", u.View())
	requireThat(t, !h.quiesce.begin(), "a hub that could not restore its programs takes writes")
	var record update.Pending
	ok, err := update.Load(update.PendingPath(u.Dir), &record)
	requireThat(t, ok && err == nil && record.RecoveryReady && record.InstallComplete, "recovery record %+v, %v, %v", record, ok, err)
	_, err = os.Stat(u.StagedDir(r.Manifest.Build))
	requireNoError(t, err)

	requireNoError(t, os.Rename(target+".lost", target+".prev"))
	requireThat(t, !bootUpdater(t, u), "the previous version started in confirmation")
	program, _ := os.ReadFile(target)
	requireThat(t, strings.Contains(string(program), "echo old") && !update.HasPendingRecovery(u.Dir), "the next start did not finish the restore: %s", program)
}

// A development install that went back to waiting has passed the point of cancelling: its attempt ended with the
// adoption record, and only the wait's own limits stop it.
func TestDevelopmentCannotBeCancelledAfterGoingBackToWaiting(t *testing.T) {
	h, m, target, _ := updatingHub(t, newPublisher(t, "unused", 202611021700), "release")
	u := h.upd
	r := savedVersion(t, h, update.MachineToolsBackupPolicyVersion)
	var switches atomic.Int32
	handed, done := make(chan struct{}), make(chan struct{})
	u.Handover = func(context.Context, string, int64) error {
		requireThat(t, u.AdoptionUnresolved() && update.HasPendingRecovery(u.Dir), "handed over without a recovery record")
		if switches.Add(1) == 1 {
			setSessions(m, proto.Session{SessionID: "s1", Title: "Working turn", Status: proto.StatusWorking})
			return hubedge.ErrBusy
		}
		close(handed)
		return nil
	}
	u.ManualIdle = 30 * time.Second
	u.Mu.Lock()
	u.Running, u.Release = true, r
	u.ReserveDevelopmentLocked(context.Background())
	u.Mu.Unlock()
	go func() { defer close(done); updateprogram.Install(context.Background(), u.InstallDeps(), r, false, nil) }()
	waitForUpdate(t, u, "the wait after a busy switch", func() bool { return switches.Load() == 1 && u.View().State == "waiting_idle" })
	requireThat(t, !u.View().CanCancel && u.RequestCancel() != nil, "the retried switch can be cancelled")
	program, _ := os.ReadFile(target)
	requireThat(t, strings.Contains(string(program), "echo old") && !u.AdoptionUnresolved() && !update.HasPendingRecovery(u.Dir),
		"waiting again with %q in place or a recovery record", program)
	setSessions(m)
	awaitDone(t, handed, 5*time.Second, "the switch was not tried again")
	awaitDone(t, done, 5*time.Second, "the installer did not end after the handover")
}

// ordinaryConfirmation is a hub running an ordinary update that has only its last steps left, and what breaks them.
func ordinaryConfirmation(t *testing.T, failure string) (*updater, *updateSettingsErrorStore, update.Pending, string) {
	t.Helper()
	u, store, _ := updaterWithStoredSettings(t)
	u.h.build.Number, u.h.cfg.AutoUpdateNodes = 202611021800, true
	nodes := filepath.Join(t.TempDir(), "nodes")
	t.Setenv("PERSONA_NODE_BINARIES", nodes)
	p := update.Pending{FromBuild: 1, ToVersion: u.h.version, ToBuild: u.h.build.Number, Started: time.Now(), InstallComplete: true,
		Nodes: filepath.Join(u.StagedDir(u.h.build.Number), "nodes")}
	if err := errors.Join(os.MkdirAll(p.Nodes, 0o700), update.Save(update.PendingPath(u.Dir), p)); err != nil {
		t.Fatal(err)
	}
	if failure == "packages" {
		if err := os.WriteFile(nodes, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return u, store, p, nodes
}

func TestUnfinishedOrdinaryUpdateResumesAtStartAndCheck(t *testing.T) {
	first, store, p, nodes := ordinaryConfirmation(t, "packages")
	first.Confirm(t.Context(), p)
	h, _, _, execs := updatingHub(t, newPublisher(t, "v3-202611021900", 202611021900), "release")
	h.store, h.build.Number, h.cfg.AutoUpdateNodes = store, p.ToBuild, true
	h.version, h.build.Version = p.ToVersion, p.ToVersion
	u := h.upd
	u.Dir = first.Dir
	requireThat(t, !bootUpdater(t, u), "a confirmed update asked for another confirmation")
	u.start(t.Context())
	waitForUpdate(t, u, "the first try", func() bool { return u.View().Error != "" })
	_, err := u.Check(t.Context())
	requireNoError(t, err)
	v := u.View()
	requireThat(t, v.State == "updated" && v.Error == su(h.userLang(), "err_computer_packages") && v.Confirmed && u.AdoptionUnresolved(),
		"unfinished update after check: %q %q", v.State, v.Error)
	err = u.Begin(t.Context(), true)
	requireThat(t, err != nil && strings.Contains(err.Error(), "update/development/adopting.json"), "next update: %v", err)
	requireNoError(t, os.Remove(nodes))
	_, err = u.Check(t.Context())
	requireNoError(t, err)
	if history := u.Settings.History; u.AdoptionUnresolved() || len(history) != 2 || history[1].Result != "updated" || history[1].Reason != "" {
		t.Fatalf("the check did not finish the update: %+v", history)
	}
	requireNoError(t, u.Begin(t.Context(), true))
	waitForUpdate(t, u, "the next release", func() bool { return len(execs()) == 1 })
}

func TestOrdinaryConfirmationClaimsBeforeFinishing(t *testing.T) {
	for _, failure := range []string{"", "packages", "history"} {
		t.Run("failure="+failure, func(t *testing.T) {
			u, store, p, _ := ordinaryConfirmation(t, failure)
			if failure == "history" {
				store.writeErr = errors.New("database is down")
			}
			marker, err := os.Stat(update.PendingPath(u.Dir))
			requireNoError(t, err)
			claimed := false
			u.EdgeConfirmed = func() {
				receipt, err := os.Stat(update.DevelopmentAdoptionPath(u.Dir))
				claimed = err == nil && os.SameFile(marker, receipt) && !update.HasPendingRecovery(u.Dir) && update.OwnsAdoption(u.Dir, p)
			}
			u.Confirmed.Store(false)
			u.Confirm(t.Context(), p)
			_, err = os.Stat(u.StagedDir(p.ToBuild))
			v, retained := u.View(), failure != ""
			requireThat(t, claimed && v.State == "updated" && v.Confirmed && (v.Error != "") == retained &&
				u.AdoptionUnresolved() == retained && os.IsNotExist(err) == !retained,
				"claimed %t, state %q %q, downloads %v", claimed, v.State, v.Error, err)
		})
	}
}
