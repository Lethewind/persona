package hub

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
)

// fakePublisher serves a release whose binary is a shell script answering `version -v` as the real one does.
type fakePublisher struct {
	srv     *httptest.Server
	corrupt bool // serve another file than the one in the manifest
	script  []byte
	extra   map[string][]byte // more downloads by path (a program's)
	asked   func(path string) // every request's path, if set (tests that count downloads)
}

func newPublisher(t *testing.T, version string, build int64) *fakePublisher {
	return newPublisherWith(t, version, build, func(*update.Manifest) {})
}

func testFeedPath() string {
	return "/dl/" + update.FeedName(update.ThisEdition)
}

// newPublisherWith is newPublisher with the manifest changed first (its commit and ancestors).
func newPublisherWith(t *testing.T, version string, build int64, edit func(*update.Manifest)) *fakePublisher {
	t.Helper()
	program := fmt.Sprintf("#!/bin/sh\necho %s\necho 'channel release, build %d'\n", version, build)
	return newPublisherWithProgram(t, version, build, program, edit)
}

func newPublisherWithProgram(t *testing.T, version string, build int64, program string, edit func(*update.Manifest)) *fakePublisher {
	t.Helper()
	p := &fakePublisher{script: []byte(program)}
	gz := gz(p.script)
	outer, inner := sha256.Sum256(gz), sha256.Sum256(p.script)
	name := "personad-" + runtime.GOOS + "-" + runtime.GOARCH + ".gz"
	m := update.Manifest{Version: version, Build: build, Protocol: proto.Protocol, Released: time.Now().UTC().Truncate(time.Second),
		Files: map[string]update.File{runtime.GOOS + "-" + runtime.GOARCH: {Name: name, Size: int64(len(gz)),
			SHA256: hex.EncodeToString(outer[:]), BinarySHA256: hex.EncodeToString(inner[:])}}}
	edit(&m)
	// The fixture is a release of the binary under test: a core-only hub reads and accepts only the core feed.
	m.Edition = update.ThisEdition.Marker()
	plat := runtime.GOOS + "-" + runtime.GOARCH
	file := m.Files[plat]
	if update.ThisEdition.Marker() != "" {
		file.Served = update.ThisEdition.Served(file.Name)
	}
	m.Files[plat] = file
	data, _ := json.Marshal(m)
	p.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p.asked != nil {
			p.asked(r.URL.Path)
		}
		switch r.URL.Path {
		case testFeedPath():
			w.Write(data)
		case "/dl/" + file.Remote():
			if p.corrupt {
				w.Write(bytes.Repeat([]byte{0}, len(gz)))
				return
			}
			w.Write(gz)
		default:
			if b, ok := p.extra[r.URL.Path]; ok {
				w.Write(b)
				return
			}
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(p.srv.Close)
	return p
}

func gz(b []byte) []byte {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	zw.Write(b)
	zw.Close()
	return buf.Bytes()
}

func TestPlannedSwitchRequiresReportedEmptyFleet(t *testing.T) {
	h := newTestHub(t)
	if h.verifyIdleRoster(true) {
		t.Fatal("no inventory report")
	}
	h.devices.upOpen = map[string]bool{h.devicesOwner(): true}
	if !h.verifyIdleRoster(true) {
		t.Fatal("stable, explicitly empty fleet blocked")
	}
	h.cfg.Machines = []MachineConfig{{ID: "missing"}}
	if h.verifyIdleRoster(true) {
		t.Fatal("missing configured peer")
	}
}

func TestUpdateWithoutEdgeNeedsNativeProof(t *testing.T) {
	for _, stage := range []string{"before install", "at watchdog start"} {
		t.Run(stage, func(t *testing.T) {
			p := newPublisher(t, "v2-202611021700", 202611021700)
			h, m, target, execs := updatingHub(t, p, "release")
			setSessions(m, proto.Session{SessionID: "s", Status: proto.StatusIdle})
			var watched atomic.Bool
			if stage == "before install" {
				m.peer = nil
			}
			h.upd.startWatch = func(string, string) error {
				watched.Store(true)
				m.mu.Lock()
				m.peer = nil
				m.mu.Unlock()
				return nil
			}
			ctx := context.Background()
			h.upd.manualIdle = 300 * time.Millisecond
			if _, err := h.upd.check(ctx); err != nil {
				t.Fatal(err)
			}
			if err := h.upd.begin(ctx, false); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "deferred or exec", func() bool { return h.upd.view().State == "failed" || len(execs()) != 0 })
			if len(execs()) != 0 {
				t.Fatal("standalone restart accepted a display-only list without a native check")
			}
			if watched.Load() != (stage == "at watchdog start") {
				t.Fatalf("unexpected watchdog state %v", watched.Load())
			}
			if b, _ := os.ReadFile(target); string(b) != "#!/bin/sh\necho old\n" {
				t.Fatal("replaced the serving program")
			}
			if _, err := os.Stat(update.PendingPath(h.upd.dir)); !os.IsNotExist(err) {
				t.Fatalf("pending marker after refusal: %v", err)
			}
		})
	}
}

func TestUpdateViewReleaseTimestamp(t *testing.T) {
	for _, tc := range []struct {
		name     string
		released time.Time
		wantJSON string
	}{
		{name: "omitted"},
		{name: "published", released: time.Date(2026, 11, 20, 15, 4, 5, 0, time.UTC), wantJSON: `"2026-11-20T15:04:05Z"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newTestHub(t)
			h.upd.release = &update.Published{Manifest: &update.Manifest{Version: "v1.0.0", Build: 202611201504, Released: tc.released}}
			data, err := json.Marshal(h.upd.view())
			if err != nil {
				t.Fatal(err)
			}
			var status struct {
				Latest map[string]json.RawMessage `json:"latest"`
			}
			if err := json.Unmarshal(data, &status); err != nil {
				t.Fatal(err)
			}
			if status.Latest == nil {
				t.Fatal("latest release missing from update status")
			}
			if got := string(status.Latest["released"]); got != tc.wantJSON {
				t.Errorf("latest.released = %q, want %q", got, tc.wantJSON)
			}
		})
	}
}

// Nothing restarts while a conversation is working or waiting for the user; once all is idle the new binary is in
// place, the old one kept, the marker written, and the hub runs the new one.
func TestUpdateWaitsForIdle(t *testing.T) {
	p := newPublisher(t, "v2-202611021700", 202611021700)
	h, m, target, execs := updatingHub(t, p, "release")
	setSessions(m, proto.Session{SessionID: "s1", Title: "migrate the db", Status: proto.StatusWorking})
	ctx := context.Background()
	if _, err := h.upd.check(ctx); err != nil {
		t.Fatal(err)
	}
	if err := h.upd.begin(ctx, false); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "waiting for idle", func() bool { v := h.upd.view(); return v.State == "waiting_idle" && len(v.Busy) == 1 })
	if b, _ := os.ReadFile(target); string(b) != "#!/bin/sh\necho old\n" {
		t.Fatal("replaced while an agent was working")
	}
	if v := h.upd.view(); v.Busy[0].Title == "" || v.Busy[0].MachineID != "box" {
		t.Fatalf("busy %+v", v.Busy)
	}
	setSessions(m, proto.Session{SessionID: "s1", Status: proto.StatusIdle})
	waitFor(t, "the restart", func() bool { return len(execs()) == 1 })
	if b, _ := os.ReadFile(target); !bytes.Equal(b, p.script) {
		t.Fatal("the new binary is not in place")
	}
	if b, _ := os.ReadFile(target + ".prev"); string(b) != "#!/bin/sh\necho old\n" {
		t.Fatal("the old binary was not kept")
	}
	var pend update.Pending
	if ok, _ := update.Load(update.PendingPath(h.upd.dir), &pend); !ok || pend.ToBuild != 202611021700 || !slices.Equal(pend.Online, []string{"box"}) {
		t.Fatalf("pending %+v", pend)
	}
}

// "Update now" (the second confirmation) does not wait.
func TestUpdateNowSkipsTheWait(t *testing.T) {
	p := newPublisher(t, "v2-202611021700", 202611021700)
	h, m, _, execs := updatingHub(t, p, "release")
	setSessions(m, proto.Session{SessionID: "s1", Status: proto.StatusWorking})
	if _, err := h.upd.check(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := h.upd.begin(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the restart", func() bool { return len(execs()) == 1 })
}

// A download that does not match the manifest leaves the binary as it is, and the history says why.
func TestUpdateBadDownloadChangesNothing(t *testing.T) {
	p := newPublisher(t, "v2-202611021700", 202611021700)
	p.corrupt = true
	h, _, target, execs := updatingHub(t, p, "release")
	h.upd.check(context.Background())
	if err := h.upd.begin(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the failure", func() bool { return h.upd.view().State == "failed" })
	if b, _ := os.ReadFile(target); string(b) != "#!/bin/sh\necho old\n" || len(execs()) != 0 {
		t.Fatal("a bad download replaced the binary")
	}
	if hs := h.upd.settings.History; len(hs) != 1 || hs[0].Result != "failed" {
		t.Fatalf("history %+v", hs)
	}
}

// An update that fails once its files are downloaded (here the new binary says another version than the release's)
// leaves none of them in update/<build>/: not the hub's binary, its .gz or the node binaries staged beside it.
func TestUpdateFailureLeavesNoDownload(t *testing.T) {
	p := newPublisherWith(t, "v2-202611021700", 202611021700, func(m *update.Manifest) {
		m.Version = "v2-202611021700-other" // the binary says v2-202611021700: not the release's
	})
	h, _, target, execs := updatingHub(t, p, "release")
	h.cfg.AutoUpdateNodes = true // the node binaries are staged before the check
	ctx := context.Background()
	if _, err := h.upd.check(ctx); err != nil {
		t.Fatal(err)
	}
	if err := h.upd.begin(ctx, true); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the failure", func() bool { return h.upd.view().State == "failed" })
	if b, _ := os.ReadFile(target); string(b) != "#!/bin/sh\necho old\n" || len(execs()) != 0 {
		t.Fatal("a binary that is not the release's was installed")
	}
	if !strings.Contains(h.upd.view().Error, "v2-202611021700-other") {
		t.Fatalf("failed for another reason: %q", h.upd.view().Error)
	}
	if left, err := os.ReadDir(filepath.Join(h.upd.dir, "202611021700")); !os.IsNotExist(err) {
		t.Fatalf("the failed update's downloads stayed: %v (%v)", left, err)
	}
}

// The new version's downloads go once nothing reads them any more: after it is confirmed (the node binaries are in
// NodeBinaryDir by then), and after it goes back.
func TestUpdateConfirmRemovesStagedDownload(t *testing.T) {
	for _, back := range []bool{false, true} {
		t.Run(map[bool]string{false: "confirmed", true: "rolled back"}[back], func(t *testing.T) {
			nodes := t.TempDir()
			t.Setenv("PERSONA_NODE_BINARIES", nodes)
			p := newPublisher(t, "v2-202611021700", 202611021700)
			h, m, target, execs := updatingHub(t, p, "release")
			h.build = update.Make("v2-202611021700", "release", "202611021700", p.srv.URL+"/dl")
			h.version = h.build.Version
			h.cfg.AutoUpdateNodes = true
			if back {
				m.mu.Lock()
				m.online = false // it does not come back: the update goes back
				m.mu.Unlock()
			}
			os.WriteFile(target+".prev", []byte("#!/bin/sh\necho old\n"), 0o755)
			os.WriteFile(target, p.script, 0o755)
			staged := filepath.Join(h.upd.dir, "202611021700")
			for name, body := range map[string]string{
				"personad-" + runtime.GOOS + "-" + runtime.GOARCH:                     string(p.script),
				"personad-" + runtime.GOOS + "-" + runtime.GOARCH + ".gz":             "the download",
				"nodes/personad-darwin-arm64":                                         "node for macs",
				"nodes/personad-darwin-arm64.gz":                                      "its download",
				"programs/persona-examplechat-" + runtime.GOOS + "-" + runtime.GOARCH: "a program",
			} {
				path := filepath.Join(staged, filepath.FromSlash(name))
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			pending := update.Pending{FromVersion: "v1-202611021500", FromBuild: 202611021500, ToVersion: "v2-202611021700",
				ToBuild: 202611021700, Target: target, Prev: target + ".prev", Online: []string{"box"}, Started: time.Now(),
				Nodes: filepath.Join(staged, "nodes")}
			if err := update.Save(update.PendingPath(h.upd.dir), pending); err != nil {
				t.Fatal(err)
			}
			h.upd.confirm(context.Background(), pending)
			if back {
				if b, _ := os.ReadFile(target); string(b) != "#!/bin/sh\necho old\n" || len(execs()) != 1 {
					t.Fatal("did not go back to the old binary")
				}
			} else {
				if !h.upd.view().Confirmed {
					t.Fatal("not confirmed")
				}
				if b, _ := os.ReadFile(filepath.Join(nodes, "personad-darwin-arm64")); string(b) != "node for macs" {
					t.Fatalf("node binary %q", b)
				}
			}
			if left, err := os.ReadDir(staged); !os.IsNotExist(err) {
				t.Fatalf("the update's downloads stayed: %v (%v)", left, err)
			}
		})
	}
}

// A start removes the downloads of every update but the one this process is confirming: an older update's (one
// that went back through the watchdog or the edge, which run the old build) and anything an older build left.
// The markers, the logs and what is not an update's download stay.
func TestUpdateStartPrunesOldDownloads(t *testing.T) {
	p := newPublisher(t, "v2-202611021700", 202611021700)
	h, m, target, _ := updatingHub(t, p, "release")
	h.build = update.Make("v2-202611021700", "release", "202611021700", p.srv.URL+"/dl")
	h.version = h.build.Version
	m.mu.Lock()
	m.online = false // the update stays being confirmed while the test looks
	m.mu.Unlock()
	h.upd.confirmIn = time.Hour
	dir := h.upd.dir
	older, current, other := filepath.Join(dir, "202611011200"), filepath.Join(dir, "202611021700"), filepath.Join(dir, "notes")
	for _, d := range []string{filepath.Join(older, "nodes"), filepath.Join(current, "nodes"), other} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "personad-darwin-arm64"), []byte("a binary"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "watch.log"), []byte("log"), 0o600); err != nil {
		t.Fatal(err)
	}
	pending := update.Pending{FromBuild: 202611021500, ToBuild: 202611021700, Target: target, Prev: target + ".prev",
		Online: []string{"box"}, Nodes: filepath.Join(current, "nodes")}
	if err := update.Save(update.PendingPath(dir), pending); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	h.upd.start(ctx)
	if _, err := os.Stat(older); !os.IsNotExist(err) {
		t.Fatalf("an older update's downloads stayed: %v", err)
	}
	for _, keep := range []string{filepath.Join(current, "nodes", "personad-darwin-arm64"), filepath.Join(other, "personad-darwin-arm64"),
		filepath.Join(dir, "watch.log"), update.PendingPath(dir)} {
		if _, err := os.Stat(keep); err != nil {
			t.Fatalf("%s went: %v", keep, err)
		}
	}
}

// The new version confirms once the machines are back; when one does not come back it goes back to the old binary,
// which records it, and that build is not installed automatically again.
func TestUpdateConfirmOrRollBack(t *testing.T) {
	p := newPublisher(t, "v2-202611021700", 202611021700)
	// Running as the new version (build 202611021700) after the restart.
	h, m, target, execs := updatingHub(t, p, "release")
	h.build = update.Make("v2-202611021700", "release", "202611021700", p.srv.URL+"/dl")
	h.version = h.build.Version
	os.WriteFile(target+".prev", []byte("#!/bin/sh\necho old\n"), 0o755)
	os.WriteFile(target, p.script, 0o755)
	pending := update.Pending{FromVersion: "v1-202611021500", FromBuild: 202611021500, ToVersion: "v2-202611021700", ToBuild: 202611021700,
		Target: target, Prev: target + ".prev", Online: []string{"box"}, Started: time.Now(), Auto: true}
	update.Save(update.PendingPath(h.upd.dir), pending)
	var told []string
	h.upd.notify = func(title, body string) { told = append(told, title) }
	bootUpdater(t, h.upd)
	if h.upd.view().Confirmed {
		t.Fatal("confirmed before checking")
	}
	h.upd.confirm(context.Background(), pending)
	if !h.upd.view().Confirmed || h.upd.settings.History[0].Result != "updated" {
		t.Fatalf("a good update was not confirmed: %+v", h.upd.settings.History)
	}
	if len(told) != 1 || !strings.Contains(told[0], "v2-202611021700") {
		t.Fatalf("an automatic update did not tell the phones: %v", told)
	}
	if _, err := os.Stat(update.PendingPath(h.upd.dir)); !os.IsNotExist(err) {
		t.Fatal("the pending marker stayed")
	}

	// Again, but the machine does not come back.
	m.mu.Lock()
	m.online = false
	m.mu.Unlock()
	update.Save(update.PendingPath(h.upd.dir), pending)
	h.upd.confirm(context.Background(), pending)
	if b, _ := os.ReadFile(target); string(b) != "#!/bin/sh\necho old\n" || len(execs()) != 1 || execs()[0] != target {
		t.Fatal("did not go back to the old binary")
	}
	// The old version starts and records it.
	old := newTestHub(t)
	old.build, old.version = update.Make("v1-202611021500", "release", "202611021500", p.srv.URL+"/dl"), "v1-202611021500"
	old.upd.dir, old.upd.client = h.upd.dir, p.srv.Client()
	var oldTold []string
	old.upd.notify = func(title, body string) { oldTold = append(oldTold, body) }
	old.upd.start(context.Background())
	waitFor(t, "the record", func() bool { return len(old.upd.view().Error) > 0 })
	if len(oldTold) != 1 || !strings.Contains(oldTold[0], "box") {
		t.Fatalf("going back did not tell the phones why: %v", oldTold)
	}
	hs := old.upd.settings.History
	if len(hs) != 1 || hs[0].Result != "rolled_back" || !strings.Contains(hs[0].Reason, "box") || !slices.Contains(old.upd.settings.Bad, int64(202611021700)) {
		t.Fatalf("history %+v, bad %v", hs, old.upd.settings.Bad)
	}
	old.upd.check(context.Background())
	if old.upd.wantsAuto() {
		t.Fatal("the build that went back would be installed automatically again")
	}
	if !old.upd.view().Latest.Bad {
		t.Fatal("the app is not told this build went back")
	}
}

// A confirm that finds the marker claimed by the watchdog (update.Watch reached its deadline first) leaves the update
// to it: nothing is recorded as updated and nobody is told, so the rollback the old version records stands alone.
func TestUpdateConfirmLeavesAClaimedUpdateToTheWatchdog(t *testing.T) {
	p := newPublisher(t, "v2-202611021700", 202611021700)
	h, _, target, _ := updatingHub(t, p, "release")
	h.build = update.Make("v2-202611021700", "release", "202611021700", p.srv.URL+"/dl")
	told := 0
	h.upd.notify = func(string, string) { told++ }
	h.upd.edgeConfirmed = func() { told++ }
	pending := update.Pending{FromBuild: 202611021500, ToBuild: 202611021700, Target: target, Prev: target + ".prev", Online: []string{"box"}, Auto: true}
	update.Save(update.PendingPath(h.upd.dir), pending)
	bootUpdater(t, h.upd)
	os.Rename(update.PendingPath(h.upd.dir), update.PendingPath(h.upd.dir)+".watch") // the watchdog's claim
	h.upd.confirm(context.Background(), pending)
	if h.upd.view().Confirmed || len(h.upd.settings.History) != 0 || told != 0 {
		t.Fatalf("confirmed an update the watchdog is undoing: history %+v, told %d", h.upd.settings.History, told)
	}
}

// A watchdog that died while it held the claim (power loss, or a stop of the hub's unit, whose cgroup it shares)
// leaves pending.json.watch: the next start takes it as the marker. The new build counts its start and confirms; the
// old build records the rollback, so the build is marked bad.
func TestUpdateBootTakesBackAWatchdogsClaim(t *testing.T) {
	pending := update.Pending{FromVersion: "v1-202611021500", FromBuild: 202611021500, ToVersion: "v2-202611021700", ToBuild: 202611021700, Online: []string{"box"}}
	t.Run("new build", func(t *testing.T) {
		p := newPublisher(t, "v2-202611021700", 202611021700)
		h, _, target, execs := updatingHub(t, p, "release")
		h.build = update.Make("v2-202611021700", "release", "202611021700", p.srv.URL+"/dl")
		pending.Target, pending.Prev = target, target+".prev"
		update.Save(update.PendingPath(h.upd.dir)+".watch", pending)
		if !bootUpdater(t, h.upd) || len(execs()) != 0 {
			t.Fatalf("the new build has no update to confirm (execd %v)", execs())
		}
		var back update.Pending
		if ok, _ := update.Load(update.PendingPath(h.upd.dir), &back); !ok || back.Starts != 1 {
			t.Fatalf("the start is not counted: %v %+v", ok, back)
		}
		if _, err := os.Stat(update.PendingPath(h.upd.dir) + ".watch"); !os.IsNotExist(err) {
			t.Fatal("the claim stayed")
		}
	})
	t.Run("old build", func(t *testing.T) {
		p := newPublisher(t, "v2-202611021700", 202611021700)
		h, _, target, _ := updatingHub(t, p, "release")
		pending.Target, pending.Prev = target, target+".prev"
		update.Save(update.PendingPath(h.upd.dir)+".watch", pending)
		if bootUpdater(t, h.upd) {
			t.Fatal("the old build thinks it has an update to confirm")
		}
		var rb update.RolledBack
		if ok, _ := update.Load(update.RolledBackPath(h.upd.dir), &rb); !ok || rb.ToBuild != 202611021700 {
			t.Fatal("the rollback is not written down")
		}
		if left, _ := filepath.Glob(update.PendingPath(h.upd.dir) + "*"); len(left) != 0 {
			t.Fatalf("left %v behind", left)
		}
	})
}

// A build deployed straight from master during an update's checks clears the marker without calling it a failure.
func TestUpdateDirectDeployIsNotARollback(t *testing.T) {
	p := newPublisher(t, "v2-202611021700", 202611021700)
	h, _, target, execs := updatingHub(t, p, "release")
	h.build = update.Make("deployed-202611021800", "release", "202611021800", p.srv.URL+"/dl")
	update.Save(update.PendingPath(h.upd.dir), update.Pending{FromBuild: 202611021500, ToBuild: 202611021700, Target: target, Prev: target + ".prev"})
	bootUpdater(t, h.upd)
	if _, err := os.Stat(update.RolledBackPath(h.upd.dir)); !os.IsNotExist(err) {
		t.Fatal("a direct deploy was recorded as a rollback (its release would be marked bad)")
	}
	if _, err := os.Stat(update.PendingPath(h.upd.dir)); !os.IsNotExist(err) || len(execs()) != 0 {
		t.Fatal("the marker stayed, or it restarted")
	}
}

// Each start is counted once: the third failed start of a new version still runs it, the fourth goes back.
func TestUpdateStartsCountedOnce(t *testing.T) {
	p := newPublisher(t, "v2-202611021700", 202611021700)
	h, _, target, execs := updatingHub(t, p, "release")
	h.build = update.Make("v2-202611021700", "release", "202611021700", p.srv.URL+"/dl")
	os.WriteFile(target+".prev", []byte("old"), 0o755)
	update.Save(update.PendingPath(h.upd.dir), update.Pending{ToBuild: 202611021700, Target: target, Prev: target + ".prev"})
	for i := 1; i <= updateMaxStarts; i++ {
		if !bootUpdater(t, h.upd) || len(execs()) != 0 {
			t.Fatalf("start %d went back already", i)
		}
	}
	bootUpdater(t, h.upd)
	if len(execs()) != 1 {
		t.Fatal("start 4 did not go back")
	}
}

// A new version that keeps dying in a service manager's restart loop goes back on its next start.
func TestUpdateCrashLoopGoesBack(t *testing.T) {
	p := newPublisher(t, "v2-202611021700", 202611021700)
	h, _, target, execs := updatingHub(t, p, "release")
	h.build = update.Make("v2-202611021700", "release", "202611021700", p.srv.URL+"/dl")
	os.WriteFile(target+".prev", []byte("old"), 0o755)
	update.Save(update.PendingPath(h.upd.dir), update.Pending{ToBuild: 202611021700, Target: target, Prev: target + ".prev", Starts: updateMaxStarts})
	bootUpdater(t, h.upd)
	if b, _ := os.ReadFile(target); string(b) != "old" || len(execs()) != 1 {
		t.Fatal("a crash loop did not go back")
	}
}

// A start count that cannot be saved (full or read-only disk, wrong owner) would leave a crash loop uncounted
// forever: the new version goes back on that start instead, and says why in the log.
func TestUpdateUnsavedStartCountGoesBack(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a directory the test cannot write to")
	}
	p := newPublisher(t, "v2-202611021700", 202611021700)
	h, _, target, execs := updatingHub(t, p, "release")
	var logs bytes.Buffer
	h.logger = log.New(&logs, "", 0)
	h.build = update.Make("v2-202611021700", "release", "202611021700", p.srv.URL+"/dl")
	os.WriteFile(target+".prev", []byte("old"), 0o755)
	if err := update.Save(update.PendingPath(h.upd.dir), update.Pending{ToBuild: 202611021700, Target: target, Prev: target + ".prev", Starts: 1}); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(h.upd.dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(h.upd.dir, 0o700) })
	bootUpdater(t, h.upd)
	if b, _ := os.ReadFile(target); string(b) != "old" || len(execs()) != 1 {
		t.Fatalf("an unsaved start count kept the new version (execd %v)", execs())
	}
	// Why: the directory's own error.
	if !strings.Contains(logs.String(), os.ErrPermission.Error()) {
		t.Errorf("the log does not say why:\n%s", logs.String())
	}
}

// Only a release build updates itself: a dev build and the Docker image never replace their binary, whatever is out.
func TestUpdateNeverOnDevOrDocker(t *testing.T) {
	p := newPublisher(t, "v2-202611021700", 202611021700)
	for _, ch := range []string{"dev", "docker"} {
		h, _, _, _ := updatingHub(t, p, ch)
		srv := httptest.NewServer(h.routes())
		req, _ := http.NewRequest("POST", srv.URL+"/api/v1/hub/update", strings.NewReader(`{"now":true}`))
		req.Header = http.Header{"Authorization": {"Bearer " + h.cfg.Token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var body struct {
			Error string `json:"error"`
		}
		json.NewDecoder(resp.Body).Decode(&body)
		resp.Body.Close()
		srv.Close()
		if resp.StatusCode != http.StatusConflict {
			t.Fatalf("%s: %d", ch, resp.StatusCode)
		}
		if ch == "docker" && !strings.Contains(body.Error, "docker compose") {
			t.Fatalf("docker: %q", body.Error)
		}
		if v := h.upd.view(); v.CanUpdate || v.Auto || v.AutoNotice {
			t.Fatalf("%s: %+v", ch, v)
		}
	}
}

// A build deployed from master (its build number its build time) is never replaced by an older or equal release.
func TestUpdateNoDowngrade(t *testing.T) {
	p := newPublisher(t, "v2-202611021700", 202611021700)
	h, _, _, _ := updatingHub(t, p, "release")
	h.build = update.Make("deployed-202611021800", "release", "202611021800", p.srv.URL+"/dl")
	h.upd.check(context.Background())
	if v := h.upd.view(); v.State != "idle" || v.Latest.Newer {
		t.Fatalf("an older release looks newer: %+v %+v", v.State, v.Latest)
	}
	if err := h.upd.begin(context.Background(), false); !errors.Is(err, errNoUpdate) {
		t.Fatalf("downgrade: %v", err)
	}
	if h.upd.wantsAuto() {
		t.Fatal("would downgrade automatically")
	}
}

// Commits for the anti-rollback tests: the release is published from b (a before it); a hub deployed straight
// from master runs d, which came after b.
const (
	gitA = "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"
	gitB = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"
	gitD = "d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4"
)

func publishedAtB(t *testing.T) *fakePublisher {
	return newPublisherWith(t, "v2-202611021700", 202611021700, func(m *update.Manifest) {
		m.Commit = gitB
		m.Ancestors, _ = update.EncodeAncestors([]string{gitB, gitA})
	})
}

// A release whose code does not contain the commit the hub runs is newer by its number only: it is offered, with
// the reason, but not installed by itself, and the history says so once; the user can still install it.
func TestUpdateHeldWhenTheReleaseIsBehind(t *testing.T) {
	p := publishedAtB(t)
	h, _, _, execs := updatingHub(t, p, "release")
	h.build.Commit = gitD
	ctx := context.Background()
	if _, err := h.upd.check(ctx); err != nil {
		t.Fatal(err)
	}
	v := h.upd.view()
	if v.State != "available" || !v.Latest.Newer || !strings.Contains(v.Latest.Held, "不包含") {
		t.Fatalf("view %+v %+v", v.State, v.Latest)
	}
	if h.upd.wantsAuto() {
		t.Fatal("would install a release behind this hub's code by itself")
	}
	h.upd.noteHeld(ctx)
	h.upd.noteHeld(ctx) // the next check, an hour on: written once
	var held []updateRecord
	for _, r := range h.upd.settings.History {
		if r.Result == "held" {
			held = append(held, r)
		}
	}
	if len(held) != 1 || held[0].ToBuild != 202611021700 || !held[0].Auto || !strings.Contains(held[0].Reason, gitB[:8]) {
		t.Fatalf("history %+v", h.upd.settings.History)
	}
	if err := h.upd.begin(ctx, true); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the update the user asked for", func() bool { return len(execs()) == 1 })
}

// A release that contains the hub's commit installs by itself as before, and nothing is held.
func TestUpdateAutoWhenTheReleaseContainsIt(t *testing.T) {
	p := publishedAtB(t)
	h, _, _, _ := updatingHub(t, p, "release")
	h.build.Commit = gitA
	ctx := context.Background()
	if _, err := h.upd.check(ctx); err != nil {
		t.Fatal(err)
	}
	if v := h.upd.view(); v.Latest.Held != "" || !h.upd.wantsAuto() {
		t.Fatalf("held %q, auto %v", v.Latest.Held, h.upd.wantsAuto())
	}
	h.upd.noteHeld(ctx)
	if len(h.upd.settings.History) != 0 {
		t.Fatalf("history %+v", h.upd.settings.History)
	}
}

// With auto-update off nothing would install by itself anyway: no held record either.
func TestUpdateHeldNotNotedWithAutoOff(t *testing.T) {
	p := publishedAtB(t)
	h, _, _, _ := updatingHub(t, p, "release")
	h.build.Commit = gitD
	off := false
	h.upd.settings.Auto = &off
	h.upd.check(context.Background())
	h.upd.noteHeld(context.Background())
	if len(h.upd.settings.History) != 0 {
		t.Fatalf("history %+v", h.upd.settings.History)
	}
}

// Auto-update is on by default and the app is told once; turning it off sticks and counts as told.
func TestUpdateSettings(t *testing.T) {
	p := newPublisher(t, "v2-202611021700", 202611021700)
	h, _, _, _ := updatingHub(t, p, "release")
	srv := httptest.NewServer(h.routes())
	defer srv.Close()
	call := func(method, path, body string) updateView {
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		req.Header = http.Header{"Authorization": {"Bearer " + h.cfg.Token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var v updateView
		json.NewDecoder(resp.Body).Decode(&v)
		return v
	}
	if v := call("GET", "/api/v1/hub/update", ""); !v.Auto || !v.AutoNotice || !v.CanUpdate || v.Channel != "release" {
		t.Fatalf("defaults %+v", v)
	}
	if v := call("PUT", "/api/v1/hub/update/settings", `{"auto":false}`); v.Auto || v.AutoNotice {
		t.Fatalf("turned off %+v", v)
	}
	h.upd.check(context.Background())
	if h.upd.wantsAuto() {
		t.Fatal("updates automatically with auto off")
	}
}

// Once confirmed, the release's node binaries go where "Redeploy" takes them (deploy.go), and only machines whose
// node is another build, reached through the hub, are redeployed: never the hub's own machine.
func TestUpdateNodesBinariesInPlace(t *testing.T) {
	nodes := t.TempDir()
	t.Setenv("PERSONA_NODE_BINARIES", nodes)
	staged := t.TempDir()
	os.WriteFile(filepath.Join(staged, "personad-darwin-arm64"), []byte("node for macs"), 0o755)
	os.WriteFile(filepath.Join(staged, "personad-darwin-arm64.gz"), []byte("the download"), 0o644)
	os.WriteFile(filepath.Join(nodes, "personad-darwin-arm64"), []byte("old node"), 0o755)
	// What the old one was said to be (docs/operations/docker.md "Node builds"): not the release's, so it goes with it.
	os.WriteFile(filepath.Join(nodes, "personad-darwin-arm64.version"), []byte("v1-202611010000\n"), 0o644)
	h := newTestHub(t)
	h.version = "v2"
	h.cfg.AutoUpdateNodes = true
	local := newMachine(h, MachineConfig{ID: "hub", Name: "Hub", Kind: "local"})
	local.online, local.info.Version = true, "v1" // the hub's own: runs the hub's binary, never deployed to
	h.machines, h.byID["hub"] = []*Machine{local}, local
	h.upd.updateNodes(update.Pending{Nodes: staged})
	if b, _ := os.ReadFile(filepath.Join(nodes, "personad-darwin-arm64")); string(b) != "node for macs" {
		t.Fatalf("node binary %q", b)
	}
	if _, err := os.Stat(filepath.Join(nodes, "personad-darwin-arm64.gz")); !os.IsNotExist(err) {
		t.Fatal("the download itself went in with the binaries")
	}
	if b, err := os.ReadFile(filepath.Join(nodes, "personad-darwin-arm64.version")); err != nil || string(b) != "v2\n" {
		t.Fatalf("package version = %q, %v", b, err)
	}
	_ = local // the manager decides what to redeploy (internal/devices TestUpdateNodesSkipsTheHubsOwn)
}

// The release publishes a node binary for every platform it has. The hub downloads all of them, not only those of the
// machines it happens to know: a machine added later, or one that had not connected in this hub's life when it
// updated, is deployed to from these files (internal/devices nodeBinary), and nothing else fetches its platform.
func TestUpdateDownloadsEveryNodePlatformInTheRelease(t *testing.T) {
	nodes := t.TempDir()
	t.Setenv("PERSONA_NODE_BINARIES", nodes)
	script := []byte("#!/bin/sh\necho v2\n")
	known, unknown := "plan9-386", "plan9-arm"
	served := map[string][]byte{} // path -> the .gz
	p := newPublisherWith(t, "v2-202611021700", 202611021700, func(m *update.Manifest) {
		for _, plat := range []string{known, unknown} {
			body := gz(script)
			sum, binSum := sha256.Sum256(body), sha256.Sum256(script)
			name := "personad-" + plat + ".gz"
			f := update.File{Name: name, Size: int64(len(body)),
				SHA256: hex.EncodeToString(sum[:]), BinarySHA256: hex.EncodeToString(binSum[:])}
			if update.ThisEdition.Marker() != "" {
				f.Served = update.ThisEdition.Served(name)
			}
			m.Files[plat] = f
			served["/dl/"+f.Remote()] = body
		}
		// A Windows build keeps its .exe (#10968): releases up to 0.9.1 left it out, and the hub kept the old one.
		body := gz(script)
		sum, binSum := sha256.Sum256(body), sha256.Sum256(script)
		f := update.File{Name: "personad-windows-amd64.exe.gz", Size: int64(len(body)),
			SHA256: hex.EncodeToString(sum[:]), BinarySHA256: hex.EncodeToString(binSum[:])}
		if update.ThisEdition.Marker() != "" {
			f.Served = update.ThisEdition.Served(f.Name)
		}
		m.Files["windows-amd64"] = f
		served["/dl/"+f.Remote()] = body
	})
	p.extra = served
	var mu sync.Mutex
	asked := map[string]int{} // path -> how many times it was fetched
	p.asked = func(path string) { mu.Lock(); asked[path]++; mu.Unlock() }
	h, m, _, execs := updatingHub(t, p, "release")
	h.cfg.AutoUpdateNodes = true
	m.mu.Lock()
	m.info.OS, m.info.Arch = "plan9", "386" // a machine that has connected: the hub knows its platform
	m.mu.Unlock()
	// One added since, never connected: it has not reported its os and arch yet.
	fresh := newMachine(h, MachineConfig{ID: "fresh", Name: "Fresh", Kind: "ssh"})
	h.machines, h.byID["fresh"] = append(h.machines, fresh), fresh

	if _, err := h.upd.check(context.Background()); err != nil {
		t.Fatal(err)
	}
	// A never-connected machine cannot prove idle. Exercise the platform
	// download contract with the operator-confirmed path instead.
	if h.verifyIdleRoster(true) {
		t.Fatal("a never-connected node authorized a planned restart")
	}
	if err := h.upd.begin(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the restart", func() bool { return len(execs()) == 1 })

	// The hub's own platform is here too: its binary is that platform's node binary, and a machine on the hub's
	// platform added later is deployed to from this file.
	own := runtime.GOOS + "-" + runtime.GOARCH
	want := []string{known, unknown, own}
	staged := filepath.Join(h.upd.dir, fmt.Sprint(int64(202611021700)), "nodes")
	for _, plat := range want {
		if _, err := os.Stat(filepath.Join(staged, "personad-"+plat)); err != nil {
			t.Fatalf("the release's node binary for %s was not downloaded: %v", plat, err)
		}
	}
	// Each one is fetched once and only once: the hub's own platform comes from the binary the update already
	// downloaded (its .gz is asked for once, for the hub itself), not from a second download of the same file.
	mu.Lock()
	counts := map[string]int{}
	for path, n := range asked {
		counts[path] = n
	}
	mu.Unlock()
	for _, plat := range want {
		path := "/dl/" + update.ThisEdition.Served("personad-"+plat+".gz")
		if counts[path] != 1 {
			t.Fatalf("%s was fetched %d times, want 1 (all fetches: %v)", path, counts[path], counts)
		}
	}
	// And what is in nodes/ is the binary, not the .gz it was downloaded as: a machine is sent the file as it is
	// (internal/devices), so a copy of the .gz would be a broken node binary for the hub's own platform.
	if b, err := os.ReadFile(filepath.Join(staged, "personad-"+own)); err != nil {
		t.Fatal(err)
	} else if !bytes.Equal(b, p.script) {
		t.Fatalf("the node binary for %s is not the hub's binary: %d bytes, gzip %v", own, len(b), len(b) > 1 && b[0] == 0x1f && b[1] == 0x8b)
	}
	if _, err := os.Stat(filepath.Join(staged, "personad-windows-amd64.exe")); err != nil {
		t.Fatalf("the release's Windows node build was not downloaded: %v", err)
	}
	// What the new hub does with them: "Redeploy" takes them from NodeBinaryDir (internal/devices nodeBinary).
	if err := os.WriteFile(filepath.Join(nodes, "personad-windows-amd64.exe"), []byte("the old Windows build"), 0o755); err != nil {
		t.Fatal(err)
	}
	h.upd.updateNodes(update.Pending{Nodes: staged})
	for _, plat := range want {
		if _, err := os.Stat(filepath.Join(nodes, "personad-"+plat)); err != nil {
			t.Fatalf("no node binary for %s in NodeBinaryDir: %v", plat, err)
		}
	}
	if b, err := os.ReadFile(filepath.Join(nodes, "personad-windows-amd64.exe")); err != nil || !bytes.Equal(b, script) {
		t.Fatalf("the Windows node build was not replaced: %q %v", b, err)
	}
}

// A Docker hub never replaces itself, but it looks up its image's tags and says when a newer release is out, and how
// to get it (a pinned tag is changed in .env); a private image without a token says what to set.
func TestUpdateDockerSaysNewImage(t *testing.T) {
	private := false
	reg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if private {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path != "/v2/owner/persona/tags/list" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, `{"name":"owner/persona","tags":["0.3.0","0.4.0","0.5.0-rc1","edge","latest"]}`)
	}))
	defer reg.Close()
	host := strings.TrimPrefix(reg.URL, "http://")
	h := newTestHub(t)
	h.build, h.version = update.Make("0.3.0", "docker", "", ""), "0.3.0"
	h.upd.client = reg.Client()
	ctx := context.Background()

	t.Setenv("PERSONA_IMAGE", host+"/owner/persona:latest")
	if _, err := h.upd.check(ctx); err != nil {
		t.Fatal(err)
	}
	v := h.upd.view()
	if v.State != "available" || v.Latest == nil || v.Latest.Version != "0.4.0" || !v.Latest.Newer || v.CanUpdate {
		t.Fatalf("a newer image is not offered: %+v %+v", v, v.Latest)
	}
	if v.Image == nil || v.Image.Name != host+"/owner/persona" || v.Image.Tag != "latest" || v.Image.Pinned {
		t.Fatalf("image %+v", v.Image)
	}
	t.Setenv("PERSONA_IMAGE", host+"/owner/persona:0.3.0")
	if v := h.upd.view(); v.Image == nil || !v.Image.Pinned {
		t.Fatalf("a pinned tag: %+v", v.Image)
	}

	h.version = "0.4.0"
	h.upd.check(ctx)
	if v := h.upd.view(); v.State != "idle" || v.Latest.Newer {
		t.Fatalf("the newest image offered again: %+v", v)
	}

	private = true
	h.upd.check(ctx)
	if v := h.upd.view(); !strings.Contains(v.Error, "PERSONA_REGISTRY_TOKEN") {
		t.Fatalf("a private image does not say what to set: %q", v.Error)
	}

	t.Setenv("PERSONA_IMAGE", "")
	if _, err := h.upd.check(ctx); err == nil || !strings.Contains(h.upd.view().Error, "PERSONA_IMAGE") {
		t.Fatalf("no image to look at: %v, %q", err, h.upd.view().Error)
	}
	h.build.Image = host + "/owner/persona"
	private = false
	if _, err := h.upd.check(ctx); err != nil || h.upd.view().Image.Tag != "latest" {
		t.Fatalf("the image it was built as: %v %+v", err, h.upd.view().Image)
	}
}

// A release with a program the hub runs beside it (persona-examplechat): the program is checked and put next to the
// hub's binary with it, and going back takes it away again (it was new here).
func TestUpdateSwapsPrograms(t *testing.T) {
	programs := update.ProgramNames
	update.ProgramNames = append(append([]string(nil), programs...), "persona-examplechat")
	t.Cleanup(func() { update.ProgramNames = programs })
	plat := runtime.GOOS + "-" + runtime.GOARCH
	prog := []byte("#!/bin/sh\necho v2-202611021700\necho 'channel release, build 202611021700'\n")
	pgz := gz(prog)
	outer, inner := sha256.Sum256(pgz), sha256.Sum256(prog)
	pf := update.File{Name: "persona-examplechat-" + plat + ".gz", Size: int64(len(pgz)), SHA256: hex.EncodeToString(outer[:]), BinarySHA256: hex.EncodeToString(inner[:])}
	p := newPublisherWith(t, "v2-202611021700", 202611021700, func(m *update.Manifest) {
		m.Programs = map[string]map[string]update.File{"persona-examplechat": {plat: pf}}
	})
	p.extra = map[string][]byte{"/dl/" + pf.Name: pgz}
	h, _, target, execs := updatingHub(t, p, "release")
	ctx := context.Background()
	if _, err := h.upd.check(ctx); err != nil {
		t.Fatal(err)
	}
	if err := h.upd.begin(ctx, true); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the restart", func() bool { return len(execs()) == 1 })
	placed := filepath.Join(filepath.Dir(target), "persona-examplechat")
	if b, _ := os.ReadFile(placed); !bytes.Equal(b, prog) {
		t.Fatal("the program is not next to the hub's binary")
	}
	var pend update.Pending
	if ok, _ := update.Load(update.PendingPath(h.upd.dir), &pend); !ok || !pend.RecoveryReady || !pend.InstallComplete ||
		len(pend.Programs) != 1 || pend.Programs[0].Target != placed || pend.Programs[0].Prev != "" {
		t.Fatalf("pending %+v", pend)
	}
	h.upd.rollback(pend, "test")
	if _, err := os.Stat(placed); !os.IsNotExist(err) {
		t.Fatal("going back left the new program")
	}
	if b, _ := os.ReadFile(target); string(b) != "#!/bin/sh\necho old\n" {
		t.Fatal("going back did not restore the hub's binary")
	}
}

// A program's download that is not the release's build stops the update before anything is swapped.
func TestUpdateRefusesAWrongProgram(t *testing.T) {
	programs := update.ProgramNames
	update.ProgramNames = append(append([]string(nil), programs...), "persona-examplechat")
	t.Cleanup(func() { update.ProgramNames = programs })
	plat := runtime.GOOS + "-" + runtime.GOARCH
	prog := []byte("#!/bin/sh\necho v1-old\necho 'channel release, build 1'\n") // says another build
	pgz := gz(prog)
	outer, inner := sha256.Sum256(pgz), sha256.Sum256(prog)
	pf := update.File{Name: "persona-examplechat-" + plat + ".gz", Size: int64(len(pgz)), SHA256: hex.EncodeToString(outer[:]), BinarySHA256: hex.EncodeToString(inner[:])}
	p := newPublisherWith(t, "v2-202611021700", 202611021700, func(m *update.Manifest) {
		m.Programs = map[string]map[string]update.File{"persona-examplechat": {plat: pf}}
	})
	p.extra = map[string][]byte{"/dl/" + pf.Name: pgz}
	h, _, target, execs := updatingHub(t, p, "release")
	ctx := context.Background()
	h.upd.check(ctx)
	if err := h.upd.begin(ctx, true); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the failure", func() bool { return h.upd.view().State == "failed" })
	if len(execs()) != 0 {
		t.Fatal("restarted")
	}
	if b, _ := os.ReadFile(target); string(b) != "#!/bin/sh\necho old\n" {
		t.Fatal("the hub's binary was swapped")
	}
	if !strings.Contains(h.upd.view().Error, "persona-examplechat") {
		t.Fatalf("error %q", h.upd.view().Error)
	}
}

func TestUpdateDelayedProbeCannotForceAnotherAttempt(t *testing.T) {
	h := serviceCase{programs: []string{"persona-manager"}, files: map[string]string{"user/old.service": unitRunningHub}}.hub(t)
	u := h.upd
	if _, err := u.check(context.Background()); err != nil {
		t.Fatal(err)
	}
	setSessions(h.machine, proto.Session{SessionID: "busy", Status: proto.StatusWorking})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	probing, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	defer once.Do(func() { close(release) })
	var calls atomic.Int32
	u.services = u.services.WithState(func(bool, string) (bool, bool) {
		if calls.Add(1) == 1 {
			close(probing)
			<-release
		}
		return false, true
	})
	done := make(chan error, 1)
	go func() { done <- u.begin(ctx, true) }()
	select {
	case <-probing:
	case <-time.After(time.Second):
		t.Fatal("delayed request did not reach service discovery")
	}
	if err := u.begin(ctx, false); err != nil {
		t.Fatal(err)
	}
	u.mu.Lock()
	acceptedNormally := u.running && !u.now
	u.mu.Unlock()
	if !acceptedNormally {
		t.Fatal("ordinary attempt was not reserved with its own idle policy")
	}
	once.Do(func() { close(release) })
	select {
	case err := <-done:
		u.mu.Lock()
		forced := u.now
		u.mu.Unlock()
		if !errors.Is(err, errUpdateBusy) || forced {
			t.Fatalf("delayed request changed another attempt: err=%v now=%v", err, forced)
		}
	case <-time.After(time.Second):
		t.Fatal("delayed request did not finish")
	}
	cancel()
	waitFor(t, "cancelled ordinary attempt", func() bool { u.mu.Lock(); defer u.mu.Unlock(); return !u.running })
}

func TestRestoreUpdateFailureRetainsRecovery(t *testing.T) {
	for _, failure := range []string{"hub", "companion", "web"} {
		t.Run(failure, func(t *testing.T) {
			h := newTestHub(t)
			u := h.upd
			if err := os.MkdirAll(u.dir, 0700); err != nil {
				t.Fatal(err)
			}
			target, companion := filepath.Join(u.dir, "personad"), filepath.Join(u.dir, "persona-hub")
			write := func(path, data string) {
				t.Helper()
				if err := os.WriteFile(path, []byte(data), 0700); err != nil {
					t.Fatal(err)
				}
			}
			for _, path := range []string{target, companion} {
				write(path, "new")
				write(path+".prev", "old")
			}
			p := update.Pending{FromBuild: 1, ToBuild: 2, Target: target, Prev: target + ".prev", Run: companion,
				Programs: []update.Swapped{{Target: companion, Prev: companion + ".prev"}}, RecoveryReady: true,
				Development: &update.DevelopmentCandidate{Commit: gitA}}
			if failure == "web" {
				p.Web, p.WebPrev = filepath.Join(u.dir, "web"), filepath.Join(u.dir, "web-previous")
				for _, path := range []string{p.Web, p.WebPrev} {
					if err := os.Mkdir(path, 0700); err != nil {
						t.Fatal(err)
					}
					write(filepath.Join(path, "index.html"), "Web")
				}
			} else {
				missing := p.Prev
				if failure == "companion" {
					missing = companion + ".prev"
				}
				if err := os.Remove(missing); err != nil {
					t.Fatal(err)
				}
			}
			if err := update.Save(update.PendingPath(u.dir), p); err != nil {
				t.Fatal(err)
			}
			if err := update.BeginDevelopmentAdoption(u.dir, p); err != nil {
				t.Fatal(err)
			}
			staged := u.stagedDir(2)
			if err := os.MkdirAll(staged, 0700); err != nil {
				t.Fatal(err)
			}
			write(filepath.Join(staged, "node"), "retained package")
			before := map[string][]byte{}
			for _, path := range []string{update.PendingPath(u.dir), update.DevelopmentAdoptionPath(u.dir)} {
				before[path], _ = os.ReadFile(path)
			}
			if bin, ok, err := restoreUpdateIn(u.dir, 2, errors.New("fixture activation failure")); err == nil || ok || bin != "" {
				t.Fatalf("failed restore selected executable %q %v", bin, ok)
			}
			u.pruneDownloads(0)
			for path, want := range before {
				if got, err := os.ReadFile(path); err != nil || string(got) != string(want) {
					t.Fatal("failed recovery changed journal", path, err)
				}
			}
			if _, err := os.Stat(filepath.Join(staged, "node")); err != nil {
				t.Fatal("staging lost", err)
			}
			if _, err := os.Stat(update.RolledBackPath(u.dir)); !os.IsNotExist(err) {
				t.Fatal("failed restore reported rollback", err)
			}
			if failure == "web" {
				if err := os.Rename(p.Web, p.Web+".conflict"); err != nil {
					t.Fatal(err)
				}
			} else {
				write(p.Prev, "old")
				write(companion+".prev", "old")
			}
			if bin, ok, err := restoreUpdateIn(u.dir, 2, nil); err != nil || !ok || bin != companion {
				t.Fatal("repaired recovery did not select restored Hub", bin, ok)
			}
			for _, path := range []string{target, companion} {
				if got, err := os.ReadFile(path); err != nil || string(got) != "old" {
					t.Fatal("program not restored", path, err)
				}
			}
			for path := range before {
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Fatal("successful recovery kept journal", path, err)
				}
			}
		})
	}
}

func TestUpdateSourceRejectsEveryInvalidValueWithoutSideEffects(t *testing.T) {
	for _, active := range []bool{false, true} {
		for _, current := range []string{"", "release", "web-dev", "invalid-existing"} {
			for _, invalid := range []string{"", "invalid-existing", "Release", " web-dev"} {
				t.Run(fmt.Sprintf("active=%v/current=%q/input=%q", active, current, invalid), func(t *testing.T) {
					u, st, _ := updaterWithStoredSettings(t)
					u.h.cfg.Update.Development = &update.DevelopmentConfig{Backup: update.DevelopmentBackupConfig{Quiesce: []string{"pause"}, Resume: []string{"resume"}}}
					if err := u.load(context.Background()); err != nil {
						t.Fatal(err)
					}
					u.settings.Source = current
					u.running = active
					before := u.settings
					stored := append([]byte(nil), st.vals[updateSettingsKey]...)
					candidate := &update.Published{Manifest: &update.Manifest{Version: "selected", Build: 2}}
					u.release = candidate
					body, _ := json.Marshal(map[string]any{"source": invalid, "auto": true, "auto_update_nodes": true})
					w := nodePolicyRequest(t, u, http.MethodPut, string(body))
					if w.Code != http.StatusConflict || !reflect.DeepEqual(u.settings, before) || string(st.vals[updateSettingsKey]) != string(stored) || u.release != candidate {
						t.Fatalf("invalid source changed settings/selection: status=%d before=%+v after=%+v", w.Code, before, u.settings)
					}
				})
			}
		}
	}
}

func TestUpdateNowConfirmsAcceptedWaitingAttempt(t *testing.T) {
	p := newPublisher(t, "v2-202611021700", 202611021700)
	h, m, _, execs := updatingHub(t, p, "release")
	setSessions(m, proto.Session{SessionID: "busy", Status: proto.StatusWorking})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := h.upd.check(ctx); err != nil {
		t.Fatal(err)
	}
	if err := h.upd.begin(ctx, false); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "accepted idle wait", func() bool { return h.upd.view().State == "waiting_idle" })
	if len(execs()) != 0 {
		t.Fatal("ordinary attempt interrupted a busy session")
	}
	if err := h.upd.begin(ctx, true); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "explicitly confirmed restart", func() bool { return len(execs()) == 1 })
}

func TestFinishConfirmationPrunesStaleDeployedCommits(t *testing.T) {
	oldSHA := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	curSHA := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

	h := newTestHub(t)
	h.build.Commit = curSHA
	h.build.Version = "v1.0.0-202612090400"
	h.build.Number = 202612090400

	binDir := filepath.Join(h.cfg.dir, "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	stalePath := filepath.Join(binDir, update.DeployedCommitsName)
	staleBody := update.DeployedCommitsHeader + "\n# repo: example/persona\n" + oldSHA + " fix: prior direct deploy (#10)\n"
	if err := os.WriteFile(stalePath, []byte(staleBody), 0o600); err != nil {
		t.Fatal(err)
	}
	matchPath := filepath.Join(h.cfg.dir, update.DeployedCommitsName)
	matchBody := update.DeployedCommitsHeader + "\n# repo: example/persona\n" + curSHA + " fix: current release (#11)\n"
	if err := os.WriteFile(matchPath, []byte(matchBody), 0o600); err != nil {
		t.Fatal(err)
	}

	h.upd.finishConfirmation(context.Background(), update.Pending{
		FromVersion: "v1.0.0-202612090300",
		ToVersion:   h.build.Version,
		ToBuild:     h.build.Number,
		Started:     time.Now().Add(-time.Second),
	})

	if _, err := os.Stat(stalePath); !os.IsNotExist(err) {
		t.Fatalf("expected stale deployed-commits.txt to be removed, err=%v", err)
	}
	if _, err := os.Stat(matchPath); err != nil {
		t.Fatalf("expected matching deployed-commits.txt to remain, err=%v", err)
	}
}
