//go:build !hub_shard || hub_update

package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/updateprogram"
	"github.com/nwverse/persona/server/internal/hubedge"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/operations/backup"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
	"github.com/nwverse/persona/server/internal/update/updatetest"
)

// assertDevelopmentBinaryEditions runs the installer check against real full and core executables of the manifest's
// version. Its own edition passes; the other is refused in either direction.
func assertDevelopmentBinaryEditions(t *testing.T, m *update.Manifest) {
	t.Helper()
	line := fmt.Sprintf("%s\nchannel release, build %d", m.Version, m.Build)
	source := fmt.Sprintf("package main\n\nimport \"fmt\"\n\nfunc main() { fmt.Print(%q) }\n", line)
	full := updatetest.ProgramSource(t, nodeproto.ProgramPersonad, "", "", source)
	core := updatetest.CoreProgramSource(t, nodeproto.ProgramPersonad, "", "", source)
	for _, tc := range []struct {
		name    string
		bin     string
		edition nodeproto.Edition
	}{{"full", full, nodeproto.EditionFull}, {"core", core, nodeproto.EditionCore}} {
		err := update.CheckBinary(context.Background(), tc.bin, m)
		if tc.edition.Marker() == m.Edition && err != nil {
			t.Fatalf("a %s hub refused its own %s build: %v", m.Edition, tc.name, err)
		}
		if tc.edition.Marker() != m.Edition && (err == nil || !strings.Contains(err.Error(), "edition")) {
			t.Fatalf("manifest edition %q accepted a %s build: %v", m.Edition, tc.name, err)
		}
	}
}

func TestDevelopmentCheckManifestKeepsHubEdition(t *testing.T) {
	for _, edition := range []nodeproto.Edition{nodeproto.EditionFull, nodeproto.EditionCore} {
		t.Run(string(edition), func(t *testing.T) {
			h := newTestHub(t)
			h.build.Edition = edition
			u := h.upd
			h.cfg.Update.Development = &update.DevelopmentConfig{Backup: update.DevelopmentBackupConfig{Quiesce: []string{"pause"}, Resume: []string{"resume"}}}
			addTestClient(h, &client{device: "old", role: roleFull, meta: clientMeta{Platform: "ios-app", Version: "1.0+2", ClientProtocol: proto.MinClientProtocol, MinHubProtocol: proto.Protocol}})
			candidate := &update.DevelopmentCandidate{Branch: "main", Commit: strings.Repeat("b", 40), Protocol: proto.Protocol + 1, MinClientProtocol: proto.MinClientProtocol + 1}
			u.DevRun = func(_ context.Context, _ *update.DevelopmentConfig, _, _ string, _ map[string]any, result any, _ func(), _ func(update.DevelopmentProgress)) error {
				*result.(*update.DevelopmentCandidate) = *candidate
				return nil
			}
			r, err := u.CheckDevelopment(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if r.Manifest.Edition != edition.Marker() || r.Manifest.Protocol != proto.Protocol+1 || r.Manifest.MinClientProtocol != proto.MinClientProtocol+1 {
				t.Fatalf("development manifest %+v lost edition %q or resolve floors", r.Manifest, edition.Marker())
			}
			if v := u.View(); v.Upgrade == nil || v.Upgrade.Risk != proto.HubUpgradeRiskClientCompatWarning || len(v.Upgrade.AffectedClients) != 1 || u.ClientConfirmation == nil {
				t.Fatalf("pre-build client compat warning/confirmation missing: %+v", v.Upgrade)
			}
			assertDevelopmentBinaryEditions(t, r.Manifest)
		})
	}
}

func TestDevelopmentBackupManifestKeepsHubEdition(t *testing.T) {
	for _, edition := range []nodeproto.Edition{nodeproto.EditionFull, nodeproto.EditionCore} {
		t.Run(string(edition), func(t *testing.T) {
			h := newTestHub(t)
			h.build.Edition = edition
			u := h.upd
			u.Loaded, u.Settings.Source = true, "web-dev"
			h.cfg.Update.Development = &update.DevelopmentConfig{Backup: update.DevelopmentBackupConfig{Quiesce: []string{"pause"}, Resume: []string{"resume"}}}
			chosen := update.DevelopmentVersion{ID: "snapshot-fixture", Version: "web-dev-backup", Build: 202611010001,
				Commit: strings.Repeat("b", 40), UpdatedAt: "2026-11-01T10:00:00Z"}
			started, unblock := make(chan struct{}), make(chan struct{})
			u.DevRun = func(_ context.Context, _ *update.DevelopmentConfig, _, operation string, _ map[string]any, result any, _ func(), _ func(update.DevelopmentProgress)) error {
				if operation == "prepare_backup" {
					close(started)
					<-unblock
					return errors.New("stop after capturing the restore manifest")
				}
				if operation == "preflight" {
					return nil
				}
				if operation != "backups" {
					return fmt.Errorf("unexpected operation %s", operation)
				}
				encoded, _ := json.Marshal(map[string]any{"backups": []update.DevelopmentVersion{chosen}})
				return json.Unmarshal(encoded, result)
			}
			if err := u.BeginDevelopmentRestore(context.Background(), chosen.ID); err != nil {
				t.Fatal(err)
			}
			<-started
			u.Mu.Lock()
			manifest := *u.Release.Manifest
			u.Mu.Unlock()
			close(unblock)
			waitFor(t, "the fixture restore to stop", func() bool { return u.View().State == "failed" })
			if manifest.Edition != edition.Marker() {
				t.Fatalf("backup manifest edition %q, hub %q", manifest.Edition, edition)
			}
			assertDevelopmentBinaryEditions(t, &manifest)
		})
	}
}

// prepareOnly runs the installer's staging of r and nothing after it.
func prepareOnly(u *updater, r *update.Published) error {
	u.Services = serviceFinder{} // not this computer's
	selected := updateprogram.NewSelection(r)
	_, err := updateprogram.Prepare(context.Background(), selected, updateprogram.PolicyFor(selected), false, u.PrepareDeps())
	return err
}

func TestDevelopmentBuildForwardsReleaseURL(t *testing.T) {
	for _, tc := range []struct {
		name, version, embedded, configured, wantURL string
		privateOnly                                  bool
	}{
		{name: "first Web development build", version: "v0.7.0", wantURL: "https://github.com/nwverse/persona/releases/latest/download"},
		{name: "existing Web development build", version: "web-dev-fixture", wantURL: "https://github.com/nwverse/persona/releases/latest/download"},
		{name: "embedded source", version: "web-dev-fixture", embedded: "https://mirror.example.com/dl", wantURL: "https://mirror.example.com/dl"},
		{name: "configured source", version: "web-dev-fixture", embedded: "https://mirror.example.com/dl", configured: "file:///opt/persona-mirror", wantURL: "file:///opt/persona-mirror"},
		{name: "invalid source", version: "web-dev-fixture", configured: "https://mirror.example.com/dl/latest.json"},
		{name: "private network", version: "web-dev-fixture", privateOnly: true},
		{name: "private network with a mirror", version: "web-dev-fixture", configured: "file:///opt/persona-mirror", wantURL: "file:///opt/persona-mirror", privateOnly: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newTestHub(t)
			h.version = tc.version
			h.build = update.Make(h.version, update.Release, "202611171200", tc.embedded)
			h.cfg.Update.URL = tc.configured
			h.cfg.Security.PrivateNetworkOnly = tc.privateOnly
			if got := h.upd.PrepareDeps().ReleaseURL(); got != tc.wantURL {
				t.Fatalf("a development build goes on with %q, want %q", got, tc.wantURL)
			}
		})
	}
}

func TestDevelopmentProgressStatusAndCleanup(t *testing.T) {
	for _, c := range []struct{ operation, first, step, next string }{
		{"build", "fetch", "go_build", "downloading"},
		{"backup", "quiesce", "archive_files", "updated"},
		{"prepare_backup", "verify_snapshot", "prepare_artifacts", "rolled_back"},
	} {
		t.Run(c.operation, func(t *testing.T) {
			h, _, _, _ := updatingHub(t, newPublisher(t, "unused", 202611021700), update.Release)
			u := h.upd
			first := update.DevelopmentStep(c.operation, c.first)
			u.StartDevelopmentPhase(first, "legacy")
			if v, _ := getUpdate(t, u); v.DevelopmentProgress == nil || v.DevelopmentProgress.Step != c.first {
				t.Fatalf("missing initial development step: %+v", v.DevelopmentProgress)
			}
			var late func(update.DevelopmentProgress)
			p := update.DevelopmentStep(c.operation, c.step)
			done, total := int64(0), int64(3)
			p.ItemDone, p.ItemTotal, p.ElapsedSeconds = &done, &total, 29
			u.DevRun = func(_ context.Context, _ *update.DevelopmentConfig, _, _ string, _ map[string]any, _ any, _ func(), report func(update.DevelopmentProgress)) error {
				late = report
				report(p)
				v, raw := getUpdate(t, u)
				if got := v.DevelopmentProgress; got == nil || got.Step != c.step || got.Phase != first.Phase ||
					got.ItemDone == nil || *got.ItemDone != 0 || got.ElapsedSeconds != p.ElapsedSeconds || raw["progress"] != "legacy" {
					t.Fatalf("wrong in-flight status: %+v", v)
				}
				return nil
			}
			if err := u.RunDevelopment(context.Background(), c.operation, nil, nil, nil); err != nil {
				t.Fatal(err)
			}
			u.Set(c.next, "next", "")
			late(p)
			if v, raw := getUpdate(t, u); v.State != c.next || raw["development_progress"] != nil || raw["progress"] != "next" {
				t.Fatalf("stale progress after the phase: %+v", v)
			}
		})
	}
}

func TestDevelopmentAppliesOlderProgramBackupThroughSharedInstaller(t *testing.T) {
	for _, test := range []string{"ordinary", "damaged", "blocked", "advanced Manager"} {
		t.Run(test, func(t *testing.T) {
			corrupt, blocked, advanced := test == "damaged", test == "blocked", test == "advanced Manager"
			p := newPublisher(t, "unused", 202611021700)
			h, machine, target, execs := updatingHub(t, p, "release")
			if advanced {
				releaseAdmissionDatabases(t, h, db.ManagerMigrationTrack())
			}
			u := h.upd
			u.Client = newUpdater(h).Client
			nodes := t.TempDir()
			t.Setenv("PERSONA_NODE_BINARIES", nodes)
			stale := filepath.Join(nodes, "personad-windows-amd64")
			os.WriteFile(stale, []byte("newer package before rollback"), 0600)
			u.Loaded, u.Settings.Source, u.Settings.DevelopmentAuto = true, "web-dev", true
			h.build.Commit = strings.Repeat("a", 40)
			h.cfg.Update.Development = &update.DevelopmentConfig{Backup: update.DevelopmentBackupConfig{Quiesce: []string{"pause"}, Resume: []string{"resume"}}}
			data := filepath.Join(h.cfg.dir, "current-history")
			os.WriteFile(data, []byte("messages created after the backup"), 0600)
			version := update.DevelopmentVersion{ID: "snapshot-fixture", Version: "web-dev-older", Build: 202611010001, Commit: strings.Repeat("b", 40), UpdatedAt: "2026-11-01T10:00:00Z"}
			prepared := filepath.Join(u.Dir, "development", "prepare_backup-fixture", "artifacts")
			phases := make(chan string, 8)
			u.DevRun = func(ctx context.Context, cfg *update.DevelopmentConfig, dir, operation string, input map[string]any, result any, _ func(), report func(update.DevelopmentProgress)) error {
				phases <- operation
				var response any
				switch operation {
				case "preflight":
					return nil
				case "backups":
					response = map[string]any{"backups": []update.DevelopmentVersion{version}}
				case "prepare_backup":
					if corrupt {
						report(update.DevelopmentStep(operation, "verify_snapshot"))
						return errors.New("corrupt snapshot at /fixture/private/snapshot")
					}
					if input["backup_id"] != version.ID {
						return errors.New("wrong backup")
					}
					artifacts := prepared
					if err := os.MkdirAll(artifacts, 0700); err != nil {
						return err
					}
					script := []byte(fmt.Sprintf("#!/bin/sh\necho %s\necho 'channel release, build %d'\n", version.Version, version.Build))
					os.WriteFile(filepath.Join(artifacts, "personad-"+runtime.GOOS+"-"+runtime.GOARCH+".gz"), gz(script), 0600)
					selection := map[string]any{"artifacts": artifacts}
					if blocked {
						selection["hub_preflight"] = json.RawMessage(`{"format":1,"client":{"min_app_build":1}}`)
					}
					response = selection
				case "backup":
					response = update.DevelopmentBackup{ID: "snapshot-current", Retained: 3}
				default:
					return fmt.Errorf("unexpected Git/build phase: %s", operation)
				}
				encoded, _ := json.Marshal(response)
				return json.Unmarshal(encoded, result)
			}
			setSessions(machine, proto.Session{SessionID: "busy", Status: proto.StatusWorking})
			api := h.routes()
			request := func(path string) *httptest.ResponseRecorder {
				return admissionRequest(api, http.MethodPost, path, h.cfg.Token, nil)
			}
			if w := request("/api/v1/hub/update/backups/missing/apply"); w.Code != 409 {
				t.Fatal(w.Code)
			}
			if !u.View().Auto {
				t.Fatal("missing selection changed automatic policy")
			}
			if w := request("/api/v1/hub/update/backups/" + version.ID + "/apply"); w.Code != 200 {
				t.Fatal(w.Body.String())
			}
			if u.View().Auto {
				t.Fatal("backup application left automatic upgrades on")
			}
			if corrupt {
				waitFor(t, "preparation failure", func() bool { return u.View().State == "failed" })
				v, raw := getUpdate(t, u)
				want := su(u.h.requestLang(httptest.NewRequest(http.MethodGet, "/", nil)), "development_step_verify_snapshot")
				if raw["development_progress"] != nil || !strings.Contains(v.Error, "prepare_backup.log") ||
					!strings.Contains(v.Error, want) || strings.Contains(v.Error, "/fixture/private") {
					t.Fatalf("failure did not clear progress or safely name the step: %v", raw)
				}
				if len(execs()) != 0 {
					t.Fatal("restarted with corrupt backup")
				}
				old, _ := os.ReadFile(target)
				if !strings.Contains(string(old), "echo old") {
					t.Fatal("current program changed")
				}
			} else if blocked || advanced {
				setSessions(machine)
				waitForUpdate(t, u, "backup preflight refusal", func() bool { return u.View().State == "failed" || len(execs()) != 0 })
				view := u.View()
				if view.Upgrade == nil || !preflightBlocked(view.Upgrade.Checks) || len(execs()) != 0 {
					t.Fatalf("backup passed an invalid preflight: %+v", view)
				}
				if advanced && view.Upgrade.Checks[0].Code != proto.HubUpgradeCodeDatabaseIncompatible {
					t.Fatalf("backup refusal did not report database incompatibility: %+v", view.Upgrade.Checks)
				}
				if old, err := os.ReadFile(target); err != nil || !strings.Contains(string(old), "echo old") {
					t.Fatalf("blocked backup changed the running binary: %v", err)
				}
			} else {
				waitFor(t, "idle wait", func() bool {
					v := u.View()
					if v.State == "failed" {
						t.Fatalf("preparation failed: %s", v.Error)
					}
					return v.State == "waiting_idle"
				})
				if u.View().Latest.Newer || u.View().Latest.Released != nil {
					t.Fatal("historical backup advertised as a new release")
				}
				if _, err := os.Stat(prepared); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("owned build scratch was not removed", err)
				}
				if _, err := os.Stat(filepath.Join(u.StagedDir(version.Build), "personad-"+runtime.GOOS+"-"+runtime.GOARCH)); err != nil {
					t.Fatal("idle wait lost the staged program", err)
				}
				if w := request("/api/v1/hub/update/backups/" + version.ID + "/apply"); w.Code != 409 {
					t.Fatal("duplicate application accepted")
				}
				setSessions(machine)
				waitForUpdate(t, u, "shared restart", func() bool { return len(execs()) == 1 })
				var pending update.Pending
				if ok, err := update.Load(update.PendingPath(u.Dir), &pending); !ok || err != nil {
					t.Fatal(err)
				}
				if pending.ToBuild >= pending.FromBuild || pending.Backup == nil || pending.Development.BackupID != version.ID || pending.Auto {
					t.Fatalf("wrong restoration journal: %+v", pending)
				}
				h.version, h.build.Number, h.build.Commit = pending.ToVersion, pending.ToBuild, version.Commit
				u.Confirm(context.Background(), pending)
				if data, _ := os.ReadFile(filepath.Join(nodes, "personad-"+runtime.GOOS+"-"+runtime.GOARCH)); !strings.Contains(string(data), version.Version) {
					t.Fatal("rollback lost the staged historical Node package")
				}
				if u.nodesEnabled() {
					t.Fatal("fixture requires fleet auto-update off")
				}
				if data, err := os.ReadFile(stale); err != nil || string(data) != "newer package before rollback" {
					t.Fatal("backup confirmation removed an unstaged platform package", err)
				}
				if data, err := os.ReadFile(stale + ".version"); err != nil || strings.TrimSpace(string(data)) != pending.FromVersion {
					t.Fatal("retained package must keep its original version identity", err)
				}
				if u.View().State != "updated" || u.View().Development.CurrentUpdatedAt == "" {
					t.Fatal("missing successful installation time")
				}
			}
			if got, _ := os.ReadFile(data); string(got) != "messages created after the backup" {
				t.Fatal("current history overwritten")
			}
			close(phases)
			var got []string
			for phase := range phases {
				got = append(got, phase)
			}
			if slices.Contains(got, "build") || slices.Contains(got, "resolve") {
				t.Fatal(got)
			}
			if slices.Contains(got, "backup") != (!corrupt && !blocked && !advanced) {
				t.Fatalf("unexpected pre-switch backup disposition: %v", got)
			}
		})
	}
}

// savedVersionHelper answers the development helper's phases for installing the saved version, whose snapshot was made
// under backup policy version policy.
func savedVersionHelper(t *testing.T, u *updater, saved update.DevelopmentVersion, policy int) func(context.Context, *update.DevelopmentConfig, string, string, map[string]any, any, func(), func(update.DevelopmentProgress)) error {
	return func(_ context.Context, _ *update.DevelopmentConfig, _, operation string, _ map[string]any, result any, _ func(), _ func(update.DevelopmentProgress)) error {
		var response any
		switch operation {
		case "backups":
			response = map[string]any{"backups": []update.DevelopmentVersion{saved}}
		case "prepare_backup":
			artifacts := filepath.Join(u.Dir, "development", "prepare_backup-fixture", "artifacts")
			requireNoError(t, os.MkdirAll(artifacts, 0o700))
			script := fmt.Appendf(nil, "#!/bin/sh\necho %s\necho 'channel release, build %d'\n", saved.Version, saved.Build)
			requireNoError(t, os.WriteFile(filepath.Join(artifacts, "personad-"+runtime.GOOS+"-"+runtime.GOARCH+".gz"), gz(script), 0o600))
			response = map[string]any{"artifacts": artifacts, "backup_policy_version": policy}
		case "backup":
			response = update.DevelopmentBackup{ID: "snapshot-now", Retained: 3}
		default:
			return nil
		}
		encoded, err := json.Marshal(response)
		return errors.Join(err, json.Unmarshal(encoded, result))
	}
}

// A version saved before backup policy 11 needs the built-in assistant stopped before the switch, and its computers
// can only be asked through it (#42150): they answer and take no new work first. Whatever goes wrong afterwards, the
// assistant runs again.
func TestSavedVersionAsksBeforeTheAssistantStops(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("development updates are unsupported on Windows")
	}
	once := []string{"assistant runs", "Box takes no work", "assistant stopped", "switch"}
	for name, tc := range map[string]struct {
		waitsFor string // the computer that the status names while it is busy
		want     []string
	}{
		"every computer is idle":          {want: append(slices.Clone(once), "Other takes no work", "switched")},
		"work starts before it stops":     {waitsFor: "Box", want: append(slices.Clone(once), "Other takes no work", "switched")},
		"another manager's computer busy": {waitsFor: "Other", want: append(slices.Concat(once, once), "Other takes no work", "switched")},
		"the switch fails":                {want: append(slices.Clone(once), "assistant runs")},
	} {
		t.Run(name, func(t *testing.T) {
			h, box, target, _ := updatingHub(t, newPublisher(t, "unused", 202611021700), "release")
			u := h.upd
			u.Client = newUpdater(h).Client
			u.Loaded, u.Settings.Source, h.build.Commit = true, "web-dev", strings.Repeat("a", 40)
			u.ManualIdle = 30 * time.Second // the waits below end by themselves, also on a busy machine
			h.cfg.Update.Development = &update.DevelopmentConfig{Backup: update.DevelopmentBackupConfig{Quiesce: []string{"pause"}, Resume: []string{"resume"}}}
			t.Setenv("PERSONA_NODE_BINARIES", t.TempDir())
			var mu sync.Mutex
			var log []string
			say := func(what string) { mu.Lock(); log = append(log, what); mu.Unlock() }
			said := func() []string { mu.Lock(); defer mu.Unlock(); return slices.Clone(log) }

			var runs, boxBusy, otherBusy, worked atomic.Bool
			go func() { // superviseAssistant
				for h.assistantProc.WaitResumed(t.Context()) {
					stop := make(chan struct{})
					if !h.assistantProc.Register(make(chan struct{}), sync.OnceFunc(func() { close(stop) })) {
						continue
					}
					say("assistant runs")
					runs.Store(true)
					select {
					case <-stop:
					case <-t.Context().Done():
						return
					}
					runs.Store(false)
					say("assistant stopped")
					h.assistantProc.Unregister()
				}
			}()
			other := newMachine(h, MachineConfig{ID: "other", Name: "Other", Kind: "ssh"})
			other.online, other.listedOnce, other.owner, other.info = true, true, "m-other", box.info
			other.info.MachineUID = "other"
			h.machines, h.byID["other"] = append(h.machines, other), other
			answers := func(m *Machine, up func() bool, busy *atomic.Bool) {
				m.peer, _ = testRPCPair(t, nil, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
					var req map[string]string
					switch {
					case method != nodeproto.MethodUpdateCheckIdle || json.Unmarshal(raw, &req) != nil || !up():
						return nil, errors.New("nobody passes this on")
					case req["confirm"] != "":
						say(m.name() + " takes no work")
						return map[string]bool{"held": true}, nil
					case busy.Load():
						return map[string]string{"proof": ""}, nil
					}
					if m == box && tc.waitsFor == "Box" && !worked.Swap(true) {
						defer busy.Store(true) // right after the first answer
					}
					return map[string]string{"proof": "quiet"}, nil
				}, nil)
			}
			answers(box, runs.Load, &boxBusy)
			answers(other, func() bool { return true }, &otherBusy)

			idle, release := u.FrontWait.Watch(u.CanHandoverIdle), u.FrontWait.Watch(func() error { return h.verifyIdleRoster(true) })
			u.Handover = func(context.Context, string, int64) error {
				say("switch")
				if name == "the switch fails" {
					return errors.New("it does not start")
				}
				if tc.waitsFor == "Other" && len(said()) == len(once) {
					otherBusy.Store(true)
				}
				err := idle() // what the edge asks
				if err == nil {
					err = release()
				}
				if err != nil {
					return fmt.Errorf("%w: %v", hubedge.ErrBusy, err)
				}
				say("switched")
				return nil
			}
			saved := update.DevelopmentVersion{ID: "snapshot-old", Version: "web-dev-old", Build: 202611010001, Commit: strings.Repeat("b", 40)}
			u.DevRun = savedVersionHelper(t, u, saved, 0)
			waitFor(t, "the assistant", runs.Load)
			if w := admissionRequest(h.routes(), http.MethodPost, "/api/v1/hub/update/backups/"+saved.ID+"/apply", h.cfg.Token, nil); w.Code != http.StatusOK {
				t.Fatal(w.Body.String())
			}
			if tc.waitsFor != "" {
				waitForUpdate(t, u, "the status to name "+tc.waitsFor, func() bool {
					return slices.ContainsFunc(u.View().Busy, func(b busyItem) bool { return b.Machine == tc.waitsFor })
				})
				boxBusy.Store(false)
				otherBusy.Store(false)
			}
			if name == "the switch fails" {
				waitFor(t, "the assistant to run again", func() bool { return u.View().State == "failed" && runs.Load() })
				if why := u.View().Error; !strings.Contains(why, "it does not start") {
					t.Errorf("failed for another reason: %s", why)
				}
				if b, _ := os.ReadFile(target); !strings.Contains(string(b), "echo old") {
					t.Error("the program was not put back")
				}
			} else {
				waitForUpdate(t, u, "the switch", func() bool { return slices.Equal(said(), tc.want) })
			}
			if got := said(); !slices.Equal(got, tc.want) {
				t.Errorf("got  %q\nwant %q", got, tc.want)
			}
		})
	}
}

func TestDevelopmentAvailableWithBuiltInQuiesce(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("development updates are unsupported on Windows")
	}
	h := newTestHub(t)
	u := h.upd
	// No hub.json development section: the hub pauses its own writers.
	h.cfg.Update.Development = nil
	if !u.DevelopmentAvailable() {
		t.Fatal("built-in pause did not make development updates available")
	}
	v, _ := getUpdate(t, u)
	if !v.Development.Configured || v.Development.Why != "" {
		t.Fatalf("development view: %+v", v.Development)
	}
	// Hooks are an override and must be a pair.
	h.cfg.Update.Development = &update.DevelopmentConfig{Backup: update.DevelopmentBackupConfig{Quiesce: []string{"pause"}}}
	if u.DevelopmentAvailable() {
		t.Fatal("a quiesce without resume was accepted")
	}
	if v, _ := getUpdate(t, u); v.Development.Configured || v.Development.Why == "" {
		t.Fatalf("half-configured override: %+v", v.Development)
	}
	h.cfg.Update.Development.Backup = update.DevelopmentBackupConfig{Quiesce: []string{"pause"}, Resume: []string{"resume"}}
	if !u.DevelopmentAvailable() {
		t.Fatal("a complete hook pair was refused")
	}
	if v, _ := getUpdate(t, u); v.Development.BuiltinQuiesce {
		t.Fatal("external hooks still reported as the built-in pause")
	}
}

func TestDevelopmentBackupSettingsAreValidatedAndExposed(t *testing.T) {
	h := newTestHub(t)
	u := h.upd
	dir := filepath.Join(t.TempDir(), "snapshots")
	w := nodePolicyRequest(t, u, http.MethodPut, fmt.Sprintf(`{"development_backup_directory":%q,"development_backup_retain":5}`, dir))
	if w.Code != http.StatusOK {
		t.Fatal(w.Body.String())
	}
	v, raw := getUpdate(t, u)
	// Directories come back with symlinks resolved (on macOS /tmp and /var are /private/…): compare them as the hub does.
	if !backup.SamePath(v.Development.BackupDirectory, dir) || v.Development.BackupRetain != 5 || !v.Development.BuiltinQuiesce {
		t.Fatalf("settings not exposed: %+v", v.Development)
	}
	if !backup.SamePath(v.Development.BackupDefaultDirectory, filepath.Join(h.cfg.dir, "update", "development-backups")) {
		t.Fatalf("recommended directory = %q", v.Development.BackupDefaultDirectory)
	}
	if raw["development"].(map[string]any)["backup_retain"] != float64(5) {
		t.Fatal("retention missing from the JSON view")
	}
	// Empty restores the recommended folder.
	if w := nodePolicyRequest(t, u, http.MethodPut, `{"development_backup_directory":""}`); w.Code != http.StatusOK {
		t.Fatal(w.Body.String())
	}
	if v, _ := getUpdate(t, u); v.Development.BackupDirectory != v.Development.BackupDefaultDirectory {
		t.Fatalf("reset directory = %q", v.Development.BackupDirectory)
	}
	// An omitted field keeps the stored folder, including across a retention change.
	if w := nodePolicyRequest(t, u, http.MethodPut, `{"development_backup_retain":4}`); w.Code != http.StatusOK {
		t.Fatal(w.Body.String())
	}
	if v, _ := getUpdate(t, u); v.Development.BackupDirectory != v.Development.BackupDefaultDirectory || v.Development.BackupRetain != 4 {
		t.Fatalf("omitted folder changed it: %+v", v.Development)
	}
	// Collected data, relative paths and an out-of-range count are refused
	// without changing the stored settings.
	inside := filepath.Join(h.cfg.dir, "data", "snapshots")
	for _, body := range []string{
		fmt.Sprintf(`{"development_backup_directory":%q}`, inside),
		`{"development_backup_directory":"relative/dir"}`,
		`{"development_backup_retain":51}`,
		`{"development_backup_retain":0}`,
		`{"development_backup_retain":-1}`,
	} {
		if w := nodePolicyRequest(t, u, http.MethodPut, body); w.Code != http.StatusConflict {
			t.Fatalf("%s -> %d: %s", body, w.Code, w.Body.String())
		}
	}
	if v, _ := getUpdate(t, u); v.Development.BackupRetain != 4 {
		t.Fatalf("refused request changed the retention: %+v", v.Development)
	}
}

// An explicit Web choice of the recommended folder wins over hub.json's
// directory, while an omitted field keeps hub.json's.
func TestDevelopmentRecommendedFolderOverridesHubConfig(t *testing.T) {
	h := newTestHub(t)
	u := h.upd
	custom := filepath.Join(t.TempDir(), "hub-config-snapshots")
	h.cfg.Update.Development = &update.DevelopmentConfig{Backup: update.DevelopmentBackupConfig{Directory: custom}}
	if v, _ := getUpdate(t, u); v.Development.BackupDirectory != custom {
		t.Fatalf("hub.json directory = %q", v.Development.BackupDirectory)
	}
	if v, _ := getUpdate(t, u); v.Development.BackupDirectory == v.Development.BackupDefaultDirectory {
		t.Fatal("fixture has no hub.json directory")
	}
	// Omitting the field keeps hub.json's directory.
	if w := nodePolicyRequest(t, u, http.MethodPut, `{"development_backup_retain":2}`); w.Code != http.StatusOK {
		t.Fatal(w.Body.String())
	}
	if v, _ := getUpdate(t, u); v.Development.BackupDirectory != custom {
		t.Fatalf("omitted field lost hub.json's directory: %q", v.Development.BackupDirectory)
	}
	// "Use recommended" (an explicit empty value) selects the recommended one.
	if w := nodePolicyRequest(t, u, http.MethodPut, `{"development_backup_directory":""}`); w.Code != http.StatusOK {
		t.Fatal(w.Body.String())
	}
	v, _ := getUpdate(t, u)
	if v.Development.BackupDirectory != v.Development.BackupDefaultDirectory {
		t.Fatalf("explicit recommended folder = %q, want %q", v.Development.BackupDirectory, v.Development.BackupDefaultDirectory)
	}
	u.Mu.Lock()
	got := u.DevelopmentBackupConfigLocked().Directory
	u.Mu.Unlock()
	if got != v.Development.BackupDefaultDirectory {
		t.Fatalf("snapshot folder = %q, want %q", got, v.Development.BackupDefaultDirectory)
	}
}

// Snapshots that still need recovery keep the folder they are in: changing it
// would pause and dump writers again past the helper's fail-closed gates.
func TestDevelopmentFolderChangeRefusedWhileRecoveryPending(t *testing.T) {
	h := newTestHub(t)
	u := h.upd
	current := filepath.Join(t.TempDir(), "current")
	if w := nodePolicyRequest(t, u, http.MethodPut, fmt.Sprintf(`{"development_backup_directory":%q}`, current)); w.Code != http.StatusOK {
		t.Fatal(w.Body.String())
	}
	if err := os.WriteFile(filepath.Join(current, "coordination-pending.json"), []byte(`{"phase":"quiescing"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(t.TempDir(), "other")
	w := nodePolicyRequest(t, u, http.MethodPut, fmt.Sprintf(`{"development_backup_directory":%q}`, other))
	if w.Code != http.StatusConflict {
		t.Fatalf("folder changed with a coordination marker: %d %s", w.Code, w.Body.String())
	}
	if v, _ := getUpdate(t, u); !backup.SamePath(v.Development.BackupDirectory, current) {
		t.Fatalf("refused change moved the folder: %q", v.Development.BackupDirectory)
	}
	if err := os.Remove(filepath.Join(current, "coordination-pending.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(current, ".incomplete-fixture"), 0o700); err != nil {
		t.Fatal(err)
	}
	if w := nodePolicyRequest(t, u, http.MethodPut, fmt.Sprintf(`{"development_backup_directory":%q}`, other)); w.Code != http.StatusConflict {
		t.Fatalf("folder changed with an incomplete snapshot: %d %s", w.Code, w.Body.String())
	}
	if err := os.RemoveAll(filepath.Join(current, ".incomplete-fixture")); err != nil {
		t.Fatal(err)
	}
	if w := nodePolicyRequest(t, u, http.MethodPut, fmt.Sprintf(`{"development_backup_directory":%q}`, other)); w.Code != http.StatusOK {
		t.Fatal(w.Body.String())
	}
	if v, _ := getUpdate(t, u); !backup.SamePath(v.Development.BackupDirectory, other) {
		t.Fatalf("folder after recovery = %q", v.Development.BackupDirectory)
	}
}

func TestDevelopmentBuiltInQuiescePausesWritesUntilResume(t *testing.T) {
	h := newTestHub(t)
	var ran bool
	gated := h.quiesceGate(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { ran = true }))
	serve := func(method string) int {
		ran = false
		w := httptest.NewRecorder()
		gated.ServeHTTP(w, httptest.NewRequest(method, "/api/v1/example", nil))
		return w.Code
	}
	resume, err := h.upd.QuiesceDevelopmentWriters(context.Background(), update.DevelopmentBackupConfig{Builtin: true})
	if err != nil {
		t.Fatal(err)
	}
	if code := serve(http.MethodPost); code != http.StatusServiceUnavailable || ran {
		t.Fatalf("write during pause: %d ran=%v", code, ran)
	}
	if code := serve(http.MethodGet); code != http.StatusOK || !ran {
		t.Fatalf("read during pause: %d ran=%v", code, ran)
	}
	resume()
	if code := serve(http.MethodPost); code != http.StatusOK || !ran {
		t.Fatalf("write after resume: %d ran=%v", code, ran)
	}
	// A second resume is harmless.
	resume()

	// hub.json hooks are the helper's to run: the hub stays open.
	resume, err = h.upd.QuiesceDevelopmentWriters(context.Background(),
		update.DevelopmentBackupConfig{Quiesce: []string{"pause"}, Resume: []string{"resume"}})
	if err != nil {
		t.Fatal(err)
	}
	if code := serve(http.MethodPost); code != http.StatusOK || !ran {
		t.Fatalf("external hooks paused the hub: %d ran=%v", code, ran)
	}
	resume()

	// A half-configured override is never replaced by the built-in pause.
	if _, err := h.upd.QuiesceDevelopmentWriters(context.Background(),
		update.DevelopmentBackupConfig{Quiesce: []string{"pause"}}); err == nil {
		t.Fatal("half-configured hooks paused the hub")
	}
	if code := serve(http.MethodPost); code != http.StatusOK {
		t.Fatal("refused quiesce left the hub paused")
	}
}

func TestDevelopmentBackupsAPIDistinguishesFailureFromEmptyList(t *testing.T) {
	h := newTestHub(t)
	u := h.upd
	u.Loaded, u.Settings.Source = true, "web-dev"
	h.cfg.Update.Development = &update.DevelopmentConfig{Backup: update.DevelopmentBackupConfig{Quiesce: []string{"pause"}, Resume: []string{"resume"}}}
	failed := true
	u.DevRun = func(_ context.Context, _ *update.DevelopmentConfig, _, _ string, _ map[string]any, _ any, _ func(), _ func(update.DevelopmentProgress)) error {
		if failed {
			return errors.New("fixture unavailable backup directory")
		}
		return nil
	}
	api := updateTestMux(u)
	for _, want := range []int{http.StatusConflict, http.StatusOK} {
		w := httptest.NewRecorder()
		api.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/hub/update/backups", nil))
		if w.Code != want {
			t.Fatalf("%d: %s", w.Code, w.Body.String())
		}
		if !failed && strings.TrimSpace(w.Body.String()) != `{"backups":[]}` {
			t.Fatal(w.Body.String())
		}
		failed = false
	}
}

func TestDevelopmentPlatformsFollowRegisteredMachines(t *testing.T) {
	store := newMemManagerStore()
	previous := newTestHub(t)
	previous.bus.idents = store
	for _, peer := range []busPresence{
		{ID: "offline", Role: bus.RoleManager, OS: "linux", Arch: "ppc64le"},
		{ID: "same", Role: bus.RoleManager, OS: "windows", Arch: "amd64"},
		{ID: "remote", Role: bus.RoleManager, OS: "linux", Arch: "386"},
		{ID: "partial", Role: bus.RoleManager, OS: "linux"},
		{ID: "component", Role: bus.RoleComponent, OS: "linux", Arch: "s390x"},
		{ID: assistantwire.AssistantID, Role: bus.RoleManager, OS: "darwin", Arch: "arm64"},
	} {
		store.byID[peer.ID] = db.BusIdentity{ID: peer.ID, Role: peer.Role}
		previous.busSeen(t.Context(), peer.ID, peer.where())
		previous.busSeen(t.Context(), peer.ID, nil)
	}
	h := newTestHub(t)
	h.bus.idents = store
	own := runtime.GOOS + "-" + runtime.GOARCH
	if got := h.developmentComputerPlatforms(true); !slices.Equal(got, []string{own}) {
		t.Fatalf("Hub-only platforms: %v", got)
	}
	for _, c := range []struct {
		id, os, arch string
		offline      bool
		registered   bool
	}{
		{"mac", "darwin", "arm64", false, true},
		{"same-platform", "darwin", "arm64", false, true},
		{"remote-only", "linux", "riscv64", true, true},
		{"offline", "linux", "arm64", true, true},
		{"never-seen", "", "", true, true},
		{"partial", "linux", "", true, true},
		{"other-hub", "windows", "amd64", false, false},
	} {
		mc := MachineConfig{ID: c.id, Kind: "ssh"}
		if c.registered {
			h.cfg.Machines = append(h.cfg.Machines, mc)
		}
		m := newMachine(h, mc)
		m.online = !c.offline
		if c.offline {
			m.snap = &proto.Machine{OS: c.os, Arch: c.arch}
		} else {
			m.info = proto.NodeInfo{OS: c.os, Arch: c.arch}
		}
		h.machines, h.byID[c.id] = append(h.machines, m), m
	}
	for mid, owner := range map[string]string{"mac": "remote", "remote-only": "remote"} {
		_ = h.devices.owners.Transfer(context.Background(), nil, mid, owner, "")
	}
	if h.entryOwner("mac") != "remote" || !h.upd.DevelopmentAvailable() {
		t.Fatal("a remote assistant owning a computer should allow built-in quiesce")
	}
	h.bus.current = map[string]*busConn{
		"remote": {presence: busPresence{ID: "remote", Role: bus.RoleManager, OS: "windows", Arch: "amd64"}},
		"second": {presence: busPresence{ID: "second", Role: bus.RoleManager, OS: "darwin", Arch: "amd64"}},
	}
	var request map[string]any
	h.upd.DevRun = func(_ context.Context, _ *update.DevelopmentConfig, _, operation string, input map[string]any, _ any, _ func(), _ func(update.DevelopmentProgress)) error {
		if operation == "preflight" {
			return nil
		}
		request = input
		return context.Canceled
	}
	candidate := &update.Published{Manifest: &update.Manifest{}, Development: &update.DevelopmentCandidate{}}
	if err := prepareOnly(h.upd, candidate); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	want := []string{own, "darwin-arm64", "linux-arm64", "linux-riscv64"}
	slices.Sort(want)
	if got := request["platforms"].([]string); !slices.Equal(got, slices.Compact(want)) {
		t.Fatalf("platforms %v, want %v", got, want)
	}
	if got := request["manager_platforms"].([]string); !slices.Equal(got, []string{"darwin-amd64", "linux-ppc64le", "windows-amd64"}) {
		t.Fatalf("independent manager platforms: %v", got)
	}
}

func TestDevelopmentBuildStopsOnManagerRosterError(t *testing.T) {
	h := newTestHub(t)
	h.bus.idents = &rosterReadErrorStore{newMemManagerStore()}
	h.upd.DevRun = func(_ context.Context, _ *update.DevelopmentConfig, _, operation string, _ map[string]any, _ any, _ func(), _ func(update.DevelopmentProgress)) error {
		requireThat(t, operation == "preflight", "started a build without the manager roster")
		return nil
	}
	candidate := &update.Published{Manifest: &update.Manifest{}, Development: &update.DevelopmentCandidate{}}
	if err := prepareOnly(h.upd, candidate); !errors.Is(err, context.Canceled) {
		t.Fatalf("manager roster error: %v", err)
	}
}

func TestDevelopmentBackupIsNotAStoppedReleaseSource(t *testing.T) {
	p := newPublisher(t, "v0.1.17-177-g563f7fde5b-202611071005", 202611071005)
	h, _ := behindHub(t, p)
	u := h.upd
	if _, err := u.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !u.View().SourceBehind {
		t.Fatal("fixture does not exercise a stopped release source")
	}
	// A saved program version can predate the current release. Selecting it
	// under Web development says nothing about the health of the Git source.
	u.Settings.Source = "web-dev"
	u.Release.Development = &update.DevelopmentCandidate{Commit: strings.Repeat("b", 40), BackupID: "snapshot-fixture"}
	v, raw := getUpdate(t, u)
	if v.SourceBehind || raw["source_behind"] != nil {
		t.Fatal("historical backup reported as stopped update source")
	}
	if v.Latest == nil || v.Latest.Newer || v.Latest.BackupID != "snapshot-fixture" {
		t.Fatal("backup selection was lost")
	}
}

func TestDevelopmentSettingsOptInAndActiveChannelGuard(t *testing.T) {
	u, _, _ := updaterWithStoredSettings(t)
	u.h.cfg.Update.Development = &update.DevelopmentConfig{}
	if w := nodePolicyRequest(t, u, http.MethodPut, `{"source":"web-dev"}`); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	if u.View().Auto || u.WantsAuto() {
		t.Fatal("inherited release automatic updates")
	}
	if v := u.View(); !v.Development.Configured || v.Development.Branch != "main" {
		t.Fatalf("unexpected development source: %+v", v.Development)
	}
	u.Running = true
	if w := nodePolicyRequest(t, u, http.MethodPut, `{"source":"release"}`); w.Code != 409 {
		t.Fatal("switched during an update")
	}
	u.Running = false
	// The hub pauses its own writers, so no hub.json hook is needed.
	if w := nodePolicyRequest(t, u, http.MethodPut, `{"auto":true}`); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	// A half-configured override is refused, not silently replaced by the
	// built-in pause.
	u.h.cfg.Update.Development.Backup = update.DevelopmentBackupConfig{Quiesce: []string{"pause"}}
	if u.DevelopmentAvailable() {
		t.Fatal("availability accepted a quiesce without resume")
	}
	if w := nodePolicyRequest(t, u, http.MethodPut, `{"auto":true}`); w.Code != 409 {
		t.Fatal("enabled automatic updates with a half-configured override")
	}
	u.h.cfg.Update.Development.Backup = update.DevelopmentBackupConfig{Quiesce: []string{"pause"}, Resume: []string{"resume"}}
	if w := nodePolicyRequest(t, u, http.MethodPut, `{"auto":true}`); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	if !u.Settings.DevelopmentAuto {
		t.Fatal("explicit automatic choice lost")
	}
	for _, source := range []string{"release", "web-dev"} {
		u.Settings.DevelopmentBackup = &update.DevelopmentBackup{ID: "previous-channel"}
		if w := nodePolicyRequest(t, u, http.MethodPut, fmt.Sprintf(`{"source":%q}`, source)); w.Code != 200 {
			t.Fatal(w.Body.String())
		}
		if u.Settings.DevelopmentBackup != nil {
			t.Fatal("channel switch retained the previous backup receipt")
		}
	}
	if u.Settings.DevelopmentAuto {
		t.Fatal("channel switch retained development opt-in")
	}
	fence := update.Pending{ToBuild: 202611130000, Development: &update.DevelopmentCandidate{Commit: strings.Repeat("b", 40)}}
	if err := update.BeginDevelopmentAdoption(u.Dir, fence); err != nil {
		t.Fatal(err)
	}
	if w := nodePolicyRequest(t, u, http.MethodPut, `{"source":"release"}`); w.Code != 409 {
		t.Fatal("changed source across unresolved effects")
	}
}

func TestDevelopmentRepeatedCheckDoesNotMutatePublishedCandidate(t *testing.T) {
	for _, active := range []bool{false, true} {
		t.Run(fmt.Sprint(active), func(t *testing.T) {
			h := newTestHub(t)
			u := h.upd
			h.cfg.Update.Development = &update.DevelopmentConfig{Backup: update.DevelopmentBackupConfig{Quiesce: []string{"pause"}, Resume: []string{"resume"}}}
			candidate := &update.DevelopmentCandidate{Branch: "main", Commit: strings.Repeat("b", 40)}
			published := &update.Published{Manifest: &update.Manifest{Version: "frozen", Build: 202611130001}, Development: candidate}
			u.Release, u.Running = published, active
			u.Settings.History = []updateRecord{{Source: "web-dev", Commit: candidate.Commit, Result: "rolled_back", ToBuild: 202611120001, ToVersion: "previous-attempt"}}
			u.DevRun = func(_ context.Context, _ *update.DevelopmentConfig, _, _ string, _ map[string]any, result any, _ func(), _ func(update.DevelopmentProgress)) error {
				*result.(*update.DevelopmentCandidate) = *candidate
				return nil
			}
			r, err := u.CheckDevelopment(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if published.Manifest.Version != "frozen" || published.Manifest.Build != 202611130001 {
				t.Fatal("check rewrote the published/installing manifest")
			}
			if r.Manifest.Version != "previous-attempt" {
				t.Fatal("rollback attempt identity was lost")
			}
			if active && u.Release != published {
				t.Fatal("active candidate was replaced")
			}
		})
	}
}

func TestDevelopmentHeldHistorySkipsUnbuiltBadAndUnresolvedCandidates(t *testing.T) {
	for _, scenario := range []string{"unbuilt", "known-bad", "unresolved", "held"} {
		t.Run(scenario, func(t *testing.T) {
			h := newTestHub(t)
			u := h.upd
			u.Loaded, u.Settings.Source, u.Settings.DevelopmentAuto = true, "web-dev", true
			h.build.Commit = strings.Repeat("a", 40)
			commit := strings.Repeat("b", 40)
			ancestors, _ := update.EncodeAncestors([]string{commit})
			u.Release = &update.Published{Manifest: &update.Manifest{Version: "candidate", Build: 202611130001, Ancestors: ancestors}, Development: &update.DevelopmentCandidate{Commit: commit}}
			switch scenario {
			case "unbuilt":
				u.Release.Manifest.Ancestors = ""
			case "known-bad":
				u.Settings.DevelopmentBad = []string{commit}
			case "unresolved":
				if err := update.BeginDevelopmentAdoption(u.Dir, update.Pending{ToBuild: 202611130001, Development: u.Release.Development}); err != nil {
					t.Fatal(err)
				}
			}
			u.NoteHeld(context.Background())
			if scenario == "held" {
				if len(u.Settings.History) != 1 || u.Settings.History[0].Source != "web-dev" || u.Settings.History[0].Commit != commit {
					t.Fatal("missing attributed hold", u.Settings.History)
				}
			} else if len(u.Settings.History) != 0 {
				t.Fatal("false held reason", u.Settings.History)
			}
		})
	}
}

func TestDevelopmentUsesSharedInstallAndPreservesRecovery(t *testing.T) {
	for _, failure := range []string{"", "automatic", "preflight", "build", "backup", "adopt", "preimage", "partial", "restore", "upgrade_policy"} {
		t.Run(failure, func(t *testing.T) {
			p := newPublisher(t, "unused", 202611021700)
			h, machine, target, execs := updatingHub(t, p, "release")
			machine.info.OS, machine.info.Arch = "plan9", "arm"
			h.cfg.Machines = append(h.cfg.Machines, machine.cfg)
			u := h.upd
			u.Client = newUpdater(h).Client
			nodes := filepath.Join(t.TempDir(), "nodes")
			t.Setenv("PERSONA_NODE_BINARIES", nodes)
			os.MkdirAll(nodes, 0755)
			stale := filepath.Join(nodes, "personad-windows-amd64")
			os.WriteFile(stale, []byte("older unused platform"), 0600)
			u.Settings.Source = "web-dev"
			u.Loaded = true
			u.h.build.Commit = strings.Repeat("a", 40)
			cfg := &update.DevelopmentConfig{Backup: update.DevelopmentBackupConfig{Quiesce: []string{"fixture-pause"}, Resume: []string{"fixture-resume"}}}
			u.h.cfg.Update.Development = cfg
			web := filepath.Join(h.cfg.dir, "web")
			os.MkdirAll(web, 0700)
			os.WriteFile(filepath.Join(web, "index.html"), []byte("old web"), 0600)
			program := filepath.Join(filepath.Dir(target), "persona-hub")
			os.WriteFile(program, []byte("old companion"), 0700)
			if failure == "preimage" {
				os.Mkdir(program+".prev", 0700)
			}
			var phases []string
			u.DevRun = func(ctx context.Context, c *update.DevelopmentConfig, dir, operation string, input map[string]any, result any, _ func(), _ func(update.DevelopmentProgress)) error {
				phases = append(phases, operation)
				if operation == "preflight" && failure == "preflight" {
					// Run the embedded helper against a synthetic installation.
					home := t.TempDir()
					if err := os.WriteFile(filepath.Join(home, "hub.json"), []byte(`{"database_url":"fixture-secret"}`), 0600); err != nil {
						t.Fatal(err)
					}
					c.Backup.Directory = t.TempDir()
					if err := os.Chmod(c.Backup.Directory, 0700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(c.Backup.Directory, "coordination-pending.json"), nil, 0600); err != nil {
						t.Fatal(err)
					}
					input["runtime"], input["hub_database"] = home, "fixture-secret"
					return update.DevelopmentRequest(ctx, c, dir, operation, input, result, nil, nil)
				}
				if operation == failure {
					return errors.New("fixture phase failed")
				}
				var response any
				switch operation {
				case "resolve":
					response = update.DevelopmentCandidate{Branch: "main", Commit: strings.Repeat("b", 40), UpdatedAt: "2026-11-13T10:00:00Z"}
				case "build":
					wantPlatforms := []string{runtime.GOOS + "-" + runtime.GOARCH, "plan9-arm"}
					slices.Sort(wantPlatforms)
					if got := input["platforms"].([]string); !slices.Equal(got, wantPlatforms) {
						t.Fatalf("unexpected build platforms: %v", got)
					}
					artifacts := filepath.Join(dir, "build-fixture", "artifacts")
					if err := os.MkdirAll(artifacts, 0700); err != nil {
						return err
					}
					script := []byte(fmt.Sprintf("#!/bin/sh\necho %s\necho 'channel release, build %d'\n", input["version"], input["build"]))
					if failure != "upgrade_policy" {
						script = bytes.Replace(script, []byte("#!/bin/sh\n"), []byte("#!/bin/sh\nif [ \"$1\" = hub ]; then echo '{\"format\":1,\"checks\":[]}'; exit; fi\n"), 1)
					}
					os.WriteFile(filepath.Join(artifacts, "personad-"+runtime.GOOS+"-"+runtime.GOARCH+".gz"), gz(script), 0600)
					// Prepared feed includes another computer's platform from this build even when fleet auto-update is off.
					os.WriteFile(filepath.Join(artifacts, "personad-plan9-arm.gz"), gz([]byte("development node")), 0600)
					for _, name := range update.ProgramNames {
						os.WriteFile(filepath.Join(artifacts, name+"-"+runtime.GOOS+"-"+runtime.GOARCH+".gz"), gz(script), 0600)
					}
					manifest, err := update.BuildManifest(artifacts, update.Manifest{Version: input["version"].(string), Build: input["build"].(int64), Commit: strings.Repeat("b", 40)})
					if err != nil {
						return err
					}
					manifest.Protocol, manifest.HubPreflight = proto.Protocol, json.RawMessage(`{"format":1}`)
					if failure == "upgrade_policy" {
						manifest.HubPreflight = json.RawMessage(`{"format":1,"client":{"min_app_build":1}}`)
					}
					if err := update.Save(filepath.Join(artifacts, "manifest.json"), manifest); err != nil {
						return err
					}
					response = map[string]any{"artifacts": artifacts, "ancestors": []string{h.build.Commit, strings.Repeat("b", 40)}}
				case "backup":
					if failure == "partial" {
						// Make the verified manager unreadable during its copy, after both hub programs are replaced.
						manager := update.PackageName("persona-manager", input["platform"].(string))
						requireNoError(t, replaceWithDir(filepath.Join(u.StagedDir(u.Release.Manifest.Build), "programs", manager)))
					}
					response = update.DevelopmentBackup{ID: "snapshot-fixture", Retained: 3, Pruned: []string{"snapshot-old-fixture"}}
				}
				data, _ := json.Marshal(response)
				return json.Unmarshal(data, result)
			}
			if failure == "adopt" {
				u.Handover = func(context.Context, string, int64) error { return errors.New("fixture standby failed") }
			}
			if failure == "restore" {
				u.Handover = func(context.Context, string, int64) error {
					if err := os.Remove(target + ".prev"); err != nil {
						return err
					}
					return errors.New("fixture preimage lost before standby failed")
				}
			}
			if _, err := u.Check(context.Background()); err != nil {
				t.Fatal(err)
			}
			if u.View().Latest.UpdatedAt != "2026-11-13T10:00:00Z" {
				t.Fatal("latest commit date missing from the update view")
			}
			if u.WantsAuto() {
				t.Fatal("automatic adoption before opting in")
			}
			automatic := failure == "automatic"
			if automatic {
				u.Settings.DevelopmentAuto = true
				if !u.WantsAuto() {
					t.Fatal("explicit automatic update not scheduled")
				}
			}
			if failure == "upgrade_policy" {
				if err := u.BeginTarget(t.Context(), true, "latest", ""); err != nil {
					t.Fatal(err)
				}
				waitForUpdate(t, u, "latest preflight refusal", func() bool { return u.View().State == "failed" })
				if view := u.View(); view.Upgrade == nil || !preflightBlocked(view.Upgrade.Checks) || slices.Contains(phases, "backup") {
					t.Fatalf("latest candidate passed an invalid preflight: %+v, %v", view, phases)
				}
			} else {
				u.Install(context.Background(), automatic)
			}
			if failure == "restore" {
				var pending update.Pending
				if ok, err := update.Load(update.PendingPath(u.Dir), &pending); !ok || err != nil {
					t.Fatal("lost pending after failed restore", err)
				}
				if !u.AdoptionUnresolved() || u.View().State != "failed" {
					t.Fatal("lost recovery fence")
				}
				u.PruneDownloads(0)
				if _, err := os.Stat(pending.Nodes); err != nil {
					t.Fatal("lost staged Nodes", err)
				}
				if _, err := os.Stat(filepath.Join(u.StagedDir(pending.ToBuild), "programs")); err != nil {
					t.Fatal("lost staged programs", err)
				}
				// Restore the unavailable preimage and simulate a fresh old-build
				// startup. Web was already restored by the first attempt.
				os.WriteFile(target+".prev", []byte("#!/bin/sh\necho old\n"), 0700)
				if bootUpdater(t, u) || u.AdoptionUnresolved() {
					t.Fatal("recovery could not be retried")
				}
				data, _ := os.ReadFile(target)
				if !strings.Contains(string(data), "echo old") {
					t.Fatal("old hub not restored")
				}
				return
			}
			if failure != "" && !automatic {
				requireThat(t, u.View().State == "failed", "state %+v", u.View())
				if failure == "partial" {
					requireThat(t, strings.Contains(u.View().Error, "persona-manager:"), "wrong failure: %s", u.View().Error)
				}
				data, _ := os.ReadFile(target)
				if !strings.Contains(string(data), "echo old") {
					t.Fatal("old binary lost")
				}
				data, _ = os.ReadFile(filepath.Join(web, "index.html"))
				if string(data) != "old web" {
					t.Fatal("old Web lost")
				}
				if len(execs()) != 0 {
					t.Fatal("restarted on failed preparation")
				}
				if data, _ := os.ReadFile(program); string(data) != "old companion" {
					t.Fatal("old companion lost")
				}
				if u.AdoptionUnresolved() {
					t.Fatal("fully restored attempt kept an unresolved fence")
				}
				if slices.Contains([]string{"adopt", "preimage", "partial"}, failure) && u.Release != nil {
					t.Fatal("a failed build whose files are gone is still offered")
				}
				if failure == "preflight" {
					want := su(h.userLang(), "backup_reason_coordination")
					if !slices.Equal(phases, []string{"resolve", "preflight"}) || !strings.Contains(u.View().Error, want) || strings.Contains(u.View().Error, "fixture-secret") ||
						!strings.Contains(u.View().Error, su(h.userLang(), "development_step_preflight")) {
						t.Fatalf("wrong preflight failure: %v, %s", phases, u.View().Error)
					}
				}
				if failure == "build" && !slices.Equal(phases, []string{"resolve", "preflight", "build"}) {
					t.Fatal("backup ran after failed build")
				}
				return
			}
			if len(execs()) != 1 {
				t.Fatal("shared restart not used")
			}
			var pending update.Pending
			if ok, err := update.Load(update.PendingPath(u.Dir), &pending); !ok || err != nil {
				t.Fatal(err)
			}
			if pending.Development == nil || pending.Backup == nil || pending.Nodes == "" || pending.WebPrev == "" {
				t.Fatalf("missing recovery state %+v", pending)
			}
			if pending.Auto != automatic {
				t.Fatal("manual/automatic attribution lost")
			}
			// Simulate the next process's confirmation without touching a real service.
			h.build.Number = pending.ToBuild
			h.version = pending.ToVersion
			h.build.Commit = pending.Development.Commit
			if offered, _ := u.ConfirmedDevelopment(); offered != nil {
				t.Fatal("packages advertised while the watchdog owns the adoption")
			}
			u.Confirm(context.Background(), pending)
			offered, held := u.ConfirmedDevelopment()
			if offered == nil || held || offered.Commit != pending.Development.Commit {
				t.Fatal("confirmed adoption was not offered", offered)
			}
			var hosted update.Manifest
			if ok, err := update.Load(filepath.Join(u.PackageStore(), offered.Version, "manifest.json"), &hosted); !ok || err != nil || hosted.Commit != offered.Commit || hosted.Files["plan9-arm"].BinarySHA256 == "" {
				t.Fatal("confirmed packages did not survive staging cleanup", err)
			}
			if _, err := os.Stat(filepath.Join(nodes, "personad-"+runtime.GOOS+"-"+runtime.GOARCH)); err != nil {
				t.Fatal("manual node package missing with automatic fleet updates off", err)
			}
			if data, err := os.ReadFile(filepath.Join(nodes, "personad-plan9-arm")); err != nil || string(data) != "development node" {
				t.Fatal("another platform did not use the prepared development feed", err)
			}
			if _, err := os.Stat(stale); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("unrebuilt package would claim the new Hub version", err)
			}
			if data, err := os.ReadFile(stale + ".prev"); err != nil || string(data) != "older unused platform" {
				t.Fatal("unrebuilt package was not preserved", err)
			}
			if u.View().State != "updated" {
				t.Fatal(u.View().State)
			}
		})
	}
}

// Finding #3: built-in quiesce mode refuses extra_databases, extra_roots, and
// other local managers (even owning no machines) when no external quiesce/resume
// hook pair is configured, and explains why in availability/reporting.
func TestDevelopmentRequiresExternalHooksForExtrasAndOtherLocalManagers(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("development updates are unsupported on Windows")
	}
	hooks := update.DevelopmentBackupConfig{Quiesce: []string{"pause"}, Resume: []string{"resume"}}

	t.Run("extra_databases", func(t *testing.T) {
		h := newTestHub(t)
		u := h.upd
		h.cfg.Update.Development = &update.DevelopmentConfig{
			Backup: update.DevelopmentBackupConfig{ExtraDatabases: []string{"postgres://localhost/extra"}},
		}
		if u.DevelopmentAvailable() {
			t.Fatal("built-in mode accepted extra_databases without external hooks")
		}
		v := u.ViewIn(i18n.En)
		if v.Development.Configured || v.Development.BuiltinQuiesce || !strings.Contains(v.Development.Why, "extra databases") {
			t.Fatalf("development view did not explain extra_databases requirement: %+v", v.Development)
		}
		if _, err := u.QuiesceDevelopmentWriters(context.Background(), h.cfg.Update.Development.Backup); err == nil {
			t.Fatal("quiesceDevelopmentWriters accepted extra_databases without hooks")
		}
		withHooks := hooks
		withHooks.ExtraDatabases = []string{"postgres://localhost/extra"}
		h.cfg.Update.Development.Backup = withHooks
		if !u.DevelopmentAvailable() {
			t.Fatal("extra_databases with external hooks was refused")
		}
		if v, _ := getUpdate(t, u); !v.Development.Configured || v.Development.BuiltinQuiesce {
			t.Fatalf("unexpected development view with hooks: %+v", v.Development)
		}
	})

	t.Run("extra_roots", func(t *testing.T) {
		h := newTestHub(t)
		u := h.upd
		h.cfg.Update.Development = &update.DevelopmentConfig{
			Backup: update.DevelopmentBackupConfig{ExtraRoots: []string{"/srv/extra"}},
		}
		if u.DevelopmentAvailable() {
			t.Fatal("built-in mode accepted extra_roots without external hooks")
		}
		v := u.ViewIn(i18n.En)
		if v.Development.Configured || v.Development.BuiltinQuiesce || !strings.Contains(v.Development.Why, "extra roots") {
			t.Fatalf("development view did not explain extra_roots requirement: %+v", v.Development)
		}
		withHooks := hooks
		withHooks.ExtraRoots = []string{"/srv/extra"}
		h.cfg.Update.Development.Backup = withHooks
		if !u.DevelopmentAvailable() {
			t.Fatal("extra_roots with external hooks was refused")
		}
	})

	t.Run("other local manager with no owned machines", func(t *testing.T) {
		h := newTestHub(t)
		u := h.upd
		// Built-in assistant manager.json alone still permits built-in quiesce.
		asstDir := filepath.Join(h.cfg.dir, "managers", "assistant")
		if err := os.MkdirAll(asstDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(asstDir, "manager.json"), []byte(`{}`), 0o600); err != nil {
			t.Fatal(err)
		}
		// Stray regular files (e.g. .DS_Store or README) and symlinks to files
		// under managers/ must not be mistaken for another local manager.
		if err := os.WriteFile(filepath.Join(h.cfg.dir, "managers", ".DS_Store"), []byte("junk"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(h.cfg.dir, "managers", "README.txt"), []byte("note"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(h.cfg.dir, "managers", "README.txt"), filepath.Join(h.cfg.dir, "managers", "readme-link")); err != nil {
			t.Fatal(err)
		}
		if !u.DevelopmentAvailable() {
			t.Fatal("built-in assistant manager.json or stray files under managers/ blocked built-in quiesce")
		}

		// Adding another local manager with no owned machines refuses built-in mode.
		otherDir := filepath.Join(h.cfg.dir, "managers", "m-other")
		if err := os.MkdirAll(otherDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(otherDir, "manager.json"), []byte(`{"database_url":"postgres://localhost/other"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if u.DevelopmentAvailable() {
			t.Fatal("built-in mode accepted another local manager without external hooks")
		}
		v := u.ViewIn(i18n.En)
		if v.Development.Configured || v.Development.BuiltinQuiesce || !strings.Contains(v.Development.Why, "local manager") {
			t.Fatalf("development view did not explain local manager requirement: %+v", v.Development)
		}
		if _, err := u.QuiesceDevelopmentWriters(context.Background(), update.DevelopmentBackupConfig{Builtin: true}); err == nil {
			t.Fatal("quiesceDevelopmentWriters accepted another local manager in built-in mode")
		}
		// Configuring external hooks restores availability.
		h.cfg.Update.Development = &update.DevelopmentConfig{Backup: hooks}
		if !u.DevelopmentAvailable() {
			t.Fatal("another local manager with external hooks was refused")
		}
		if v, _ := getUpdate(t, u); !v.Development.Configured || v.Development.BuiltinQuiesce {
			t.Fatalf("unexpected development view with hooks: %+v", v.Development)
		}
	})
}

// Finding #6: changing development_backup_directory or development_backup_retain
// is refused with err_busy while an update or check is active, or if the
// effective folder changed before u.mu was re-acquired.
func TestDevelopmentBackupSettingsRefusedWhileActiveOrFolderChanged(t *testing.T) {
	t.Run("active update or check", func(t *testing.T) {
		for _, mode := range []string{"running", "checking", "unconfirmed"} {
			t.Run(mode, func(t *testing.T) {
				h := newTestHub(t)
				u := h.upd
				switch mode {
				case "running":
					u.Running = true
				case "checking":
					u.Checking = true
				case "unconfirmed":
					u.Confirmed.Store(false)
				}
				candidate := filepath.Join(t.TempDir(), "should-not-be-created")
				if w := nodePolicyRequest(t, u, http.MethodPut, fmt.Sprintf(`{"development_backup_directory":%q}`, candidate)); w.Code != http.StatusConflict {
					t.Fatalf("folder change during %s -> %d: %s", mode, w.Code, w.Body.String())
				}
				if _, err := os.Lstat(candidate); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("refused folder change during %s created directory: %v", mode, err)
				}
				if w := nodePolicyRequest(t, u, http.MethodPut, `{"development_backup_retain":9}`); w.Code != http.StatusConflict {
					t.Fatalf("retain change during %s -> %d: %s", mode, w.Code, w.Body.String())
				}
				if v, _ := getUpdate(t, u); v.Development.BackupRetain != updateprogram.DevelopmentBackupRetainDefault {
					t.Fatalf("retain changed during %s: %d", mode, v.Development.BackupRetain)
				}
			})
		}
	})

	t.Run("effective folder changed before save re-acquires lock", func(t *testing.T) {
		for _, race := range []string{"folder-changed", "update-started"} {
			t.Run(race, func(t *testing.T) {
				u, _, _ := updaterWithStoredSettings(t)
				initial := filepath.Join(t.TempDir(), "initial")
				next := filepath.Join(t.TempDir(), "next")
				other := filepath.Join(t.TempDir(), "other")
				u.Mu.Lock()
				u.Settings.DevelopmentBackupDirectory = &initial
				u.Loaded = true
				u.Mu.Unlock()
				u.TestAfterBackupRecoveryCheck = func() {
					u.Mu.Lock()
					if race == "folder-changed" {
						u.Settings.DevelopmentBackupDirectory = &other
					} else {
						u.Running = true
					}
					u.Mu.Unlock()
				}
				if w := nodePolicyRequest(t, u, http.MethodPut, fmt.Sprintf(`{"development_backup_directory":%q}`, next)); w.Code != http.StatusConflict {
					t.Fatalf("race %s was not refused -> %d: %s", race, w.Code, w.Body.String())
				}
				u.Mu.Lock()
				got := ""
				if u.Settings.DevelopmentBackupDirectory != nil {
					got = *u.Settings.DevelopmentBackupDirectory
				}
				u.Mu.Unlock()
				want := initial
				if race == "folder-changed" {
					want = other
				}
				if got != want {
					t.Fatalf("saved directory after %s = %q, want %q", race, got, want)
				}
			})
		}
	})

	t.Run("combined source and folder change keeps settings intact on race refusal", func(t *testing.T) {
		for _, race := range []string{"folder-changed", "update-started"} {
			t.Run(race, func(t *testing.T) {
				u, _, _ := updaterWithStoredSettings(t)
				initial := filepath.Join(t.TempDir(), "initial")
				next := filepath.Join(t.TempDir(), "next")
				other := filepath.Join(t.TempDir(), "other")
				receipt := &update.DevelopmentBackup{ID: "keep-receipt"}
				u.Mu.Lock()
				u.Settings.Source = "web-dev"
				u.Settings.DevelopmentAuto = true
				u.Settings.DevelopmentBackup = receipt
				u.Settings.DevelopmentBackupDirectory = &initial
				u.Loaded = true
				u.Mu.Unlock()
				u.TestAfterBackupRecoveryCheck = func() {
					u.Mu.Lock()
					if race == "folder-changed" {
						u.Settings.DevelopmentBackupDirectory = &other
					} else {
						u.Running = true
					}
					u.Mu.Unlock()
				}
				body := fmt.Sprintf(`{"source":"release","development_backup_directory":%q}`, next)
				if w := nodePolicyRequest(t, u, http.MethodPut, body); w.Code != http.StatusConflict {
					t.Fatalf("combined race %s was not refused -> %d: %s", race, w.Code, w.Body.String())
				}
				u.Mu.Lock()
				gotSource := u.Settings.Source
				gotDevAuto := u.Settings.DevelopmentAuto
				gotBackup := u.Settings.DevelopmentBackup
				gotDir := ""
				if u.Settings.DevelopmentBackupDirectory != nil {
					gotDir = *u.Settings.DevelopmentBackupDirectory
				}
				u.Mu.Unlock()
				wantDir := initial
				if race == "folder-changed" {
					wantDir = other
				}
				if gotSource != "web-dev" || !gotDevAuto || gotBackup == nil || gotBackup.ID != "keep-receipt" || gotDir != wantDir {
					t.Fatalf("rejected combined request mutated settings after %s: source=%q devAuto=%v backup=%+v dir=%q (want dir %q)",
						race, gotSource, gotDevAuto, gotBackup, gotDir, wantDir)
				}
			})
		}
	})

	t.Run("ABA update failure or late recovery marker before save re-acquires lock", func(t *testing.T) {
		for _, race := range []string{"update-failed-with-incomplete-marker", "incomplete-marker-without-active-flag", "update-ran-and-finished"} {
			t.Run(race, func(t *testing.T) {
				u, _, _ := updaterWithStoredSettings(t)
				initial := filepath.Join(t.TempDir(), "initial")
				if err := os.Mkdir(initial, 0o700); err != nil {
					t.Fatal(err)
				}
				next := filepath.Join(t.TempDir(), "next")
				u.Mu.Lock()
				u.Settings.DevelopmentBackupDirectory = &initial
				u.Loaded = true
				u.Mu.Unlock()
				u.TestAfterBackupRecoveryCheck = func() {
					switch race {
					case "update-failed-with-incomplete-marker":
						u.Mu.Lock()
						u.Running = true
						u.OpGen++
						u.Mu.Unlock()
						if err := os.Mkdir(filepath.Join(initial, ".incomplete-aba"), 0o700); err != nil {
							t.Fatal(err)
						}
						u.Mu.Lock()
						u.Running = false
						u.Checking = false
						u.Mu.Unlock()
					case "incomplete-marker-without-active-flag":
						if err := os.Mkdir(filepath.Join(initial, ".incomplete-late"), 0o700); err != nil {
							t.Fatal(err)
						}
					case "update-ran-and-finished":
						u.Mu.Lock()
						u.Running = true
						u.OpGen++
						u.Running = false
						u.Checking = false
						u.Mu.Unlock()
					}
				}
				w := nodePolicyRequest(t, u, http.MethodPut, fmt.Sprintf(`{"development_backup_directory":%q}`, next))
				if w.Code != http.StatusConflict {
					t.Fatalf("ABA race %s was not refused -> %d: %s", race, w.Code, w.Body.String())
				}
				if race != "update-ran-and-finished" && !strings.Contains(w.Body.String(), "incomplete") {
					t.Fatalf("ABA race %s body = %s, want incomplete recovery refusal", race, w.Body.String())
				}
				u.Mu.Lock()
				got := ""
				if u.Settings.DevelopmentBackupDirectory != nil {
					got = *u.Settings.DevelopmentBackupDirectory
				}
				u.Mu.Unlock()
				if got != initial {
					t.Fatalf("saved directory after %s = %q, want %q", race, got, initial)
				}
			})
		}
	})
}

// Finding #7: POSIX backslash paths are refused by the settings API before
// creation, and a valid saved folder round-trips through webdev.py's backups
// list operation cleanly.
func TestDevelopmentBackupPathRoundTripWithHelper(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("development updates are unsupported on Windows")
	}
	h := newTestHub(t)
	u := h.upd
	bad := filepath.Join(t.TempDir(), `bad\dir`)
	if w := nodePolicyRequest(t, u, http.MethodPut, fmt.Sprintf(`{"development_backup_directory":%q}`, bad)); w.Code != http.StatusConflict {
		t.Fatalf("backslash path accepted: %d %s", w.Code, w.Body.String())
	}
	if _, err := os.Lstat(bad); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("backslash path created directory: %v", err)
	}

	good := filepath.Join(t.TempDir(), "roundtrip-snapshots")
	if w := nodePolicyRequest(t, u, http.MethodPut, fmt.Sprintf(`{"development_backup_directory":%q}`, good)); w.Code != http.StatusOK {
		t.Fatalf("valid path refused: %d %s", w.Code, w.Body.String())
	}
	u.Mu.Lock()
	u.Settings.Source = "web-dev"
	u.Mu.Unlock()
	u.DevRun = update.DevelopmentRequest
	versions, err := u.DevelopmentBackups(context.Background())
	if err != nil {
		t.Fatalf("webdev.py backups failed for API-saved directory %q: %v", good, err)
	}
	if len(versions) != 0 {
		t.Fatalf("unexpected backups in fresh folder: %+v", versions)
	}
}

// Finding #8b: backup_default_directory is canonicalized through symlinks and
// backup_directory_is_default stays true even when hub.json or cfg.dir uses a
// symlinked path.
func TestDevelopmentRecommendedDirectoryMatchesThroughSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks require privileges on Windows")
	}
	realHome := filepath.Join(t.TempDir(), "real-home")
	if err := os.MkdirAll(realHome, 0o700); err != nil {
		t.Fatal(err)
	}
	linkHome := filepath.Join(t.TempDir(), "link-home")
	if err := os.Symlink(realHome, linkHome); err != nil {
		t.Fatal(err)
	}
	h := newTestHub(t)
	h.cfg.dir = linkHome
	u := h.upd

	resolvedHome, err := filepath.EvalSymlinks(realHome)
	if err != nil {
		t.Fatal(err)
	}
	wantDefault := filepath.Join(resolvedHome, "update", "development-backups")

	v, _ := getUpdate(t, u)
	if v.Development.BackupDefaultDirectory != wantDefault {
		t.Fatalf("BackupDefaultDirectory = %q, want %q", v.Development.BackupDefaultDirectory, wantDefault)
	}
	if !v.Development.BackupDirectoryIsDefault {
		t.Fatalf("expected BackupDirectoryIsDefault=true initially: %+v", v.Development)
	}

	// "Use recommended" stores the resolved path and keeps BackupDirectoryIsDefault true.
	if w := nodePolicyRequest(t, u, http.MethodPut, `{"development_backup_directory":""}`); w.Code != http.StatusOK {
		t.Fatal(w.Body.String())
	}
	v, _ = getUpdate(t, u)
	if v.Development.BackupDirectory != wantDefault || !v.Development.BackupDirectoryIsDefault {
		t.Fatalf("after Use recommended: %+v", v.Development)
	}

	// Custom directory flips BackupDirectoryIsDefault to false.
	custom := filepath.Join(t.TempDir(), "custom-snapshots")
	if w := nodePolicyRequest(t, u, http.MethodPut, fmt.Sprintf(`{"development_backup_directory":%q}`, custom)); w.Code != http.StatusOK {
		t.Fatal(w.Body.String())
	}
	v, _ = getUpdate(t, u)
	if v.Development.BackupDirectoryIsDefault {
		t.Fatalf("custom folder reported as default: %+v", v.Development)
	}

	// hub.json pointing to the unresolved symlinked recommended path still
	// reports BackupDirectoryIsDefault=true when Web override is unset.
	u.Mu.Lock()
	u.Settings.DevelopmentBackupDirectory = nil
	u.Mu.Unlock()
	h.cfg.Update.Development = &update.DevelopmentConfig{
		Backup: update.DevelopmentBackupConfig{Directory: filepath.Join(linkHome, "update", "development-backups")},
	}
	v, _ = getUpdate(t, u)
	if !v.Development.BackupDirectoryIsDefault {
		t.Fatalf("symlinked hub.json recommended path reported as non-default: %+v", v.Development)
	}
}
