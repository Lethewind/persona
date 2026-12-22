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
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
)

func compatibilityHub(t *testing.T) (*Hub, string, func() []string) {
	t.Helper()
	commit := strings.Repeat("a", 40)
	publisher := newPublisherWith(t, "v2.0.0", 202611021700, func(manifest *update.Manifest) {
		manifest.MinClientProtocol, manifest.Commit = proto.MinClientProtocol+1, commit // one floor above current: tablet accepted now, newly incompatible
	})
	server, _, target, execs := updatingHub(t, publisher, update.Release)
	server.build.Commit = commit
	server.apps.byCred = map[string]assistantwire.ClientApp{
		"tablet": {Platform: "ios", Version: "1.0", Build: "10", ClientProtocol: proto.MinClientProtocol, MinHubProtocol: proto.Protocol, SeenAt: time.Now().Add(-time.Hour)},
	}
	return server, target, execs
}

func postCompatibility(t *testing.T, updater *updater, body string, want int) updateView {
	t.Helper()
	api := http.NewServeMux()
	updater.routes(api)
	response := httptest.NewRecorder()
	api.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/api/v1/hub/update", strings.NewReader(body)))
	var view updateView
	if response.Code != want || json.Unmarshal(response.Body.Bytes(), &view) != nil {
		t.Fatalf("update returned %d, want %d: %s", response.Code, want, response.Body)
	}
	return view
}

func TestClientCompatibilityPausesAutomaticUpdates(t *testing.T) {
	for _, online := range []bool{false, true} {
		t.Run(fmt.Sprintf("online=%t", online), func(t *testing.T) {
			server, _, execs := compatibilityHub(t)
			if online {
				addTestClient(server, &client{device: "tablet", role: roleFull, meta: clientMeta{Platform: "ios-app", Version: "1.0+10", ClientProtocol: proto.MinClientProtocol, MinHubProtocol: proto.Protocol}})
			}
			updater := server.upd
			var notices []string
			updater.notify = func(title, body string) { notices = append(notices, title+body) }
			for range 2 {
				if _, err := updater.check(t.Context()); err != nil {
					t.Fatal(err)
				}
				if updater.wantsAuto() {
					t.Fatal("automatic update accepted a client warning")
				}
				updater.noteHeld(t.Context())
			}
			if len(notices) != 1 || notices[0] == "" || strings.Contains(notices[0], "tablet") || len(execs()) != 0 || len(updater.settings.Bad) != 0 {
				t.Fatalf("automatic pause: notices=%v execs=%v bad=%v", notices, execs(), updater.settings.Bad)
			}
			view := postCompatibility(t, updater, `{"now":true}`, http.StatusConflict)
			if view.Upgrade == nil || len(view.Upgrade.AffectedClients) != 1 || view.Upgrade.AffectedClients[0].Online != online ||
				!online && (view.Upgrade.AffectedClients[0].LastSeen == "" || view.Upgrade.AffectedClients[0].Version != "1.0") {
				t.Fatalf("wrong client details: %+v", view.Upgrade)
			}
		})
	}
}

func TestClientCompatibilityNotifiesOnlyForNewImpact(t *testing.T) {
	server, _, _ := compatibilityHub(t)
	updater := server.upd
	var notices int
	updater.notify = func(string, string) { notices++ }
	old := server.apps.byCred["tablet"]
	old.MinHubProtocol = proto.Protocol + 1
	server.apps.byCred["tablet"] = old
	check := func(wantNotices int) {
		t.Helper()
		if _, err := updater.check(t.Context()); err != nil {
			t.Fatal(err)
		}
		updater.noteHeld(t.Context())
		if notices != wantNotices || updater.wantsAuto() != (wantNotices == 0) {
			t.Fatalf("unexpected automatic decision: notices=%d, status=%+v", notices, updater.view().Upgrade)
		}
	}
	check(0)
	if view := updater.view(); view.ConfirmClientCompat != "" || view.Upgrade.PreviouslyIncompatibleCount != 1 {
		t.Fatal("an already incompatible app prompted for confirmation")
	}
	old.MinHubProtocol = proto.Protocol // keep the current 2/1 pair; zero min-hub would already be previously incompatible
	server.apps.byCred["first"] = old
	check(1)
	check(1)
	server.apps.byCred["second"] = old
	check(2)
	check(2)
}

func TestClientCompatibilityConfirmationScope(t *testing.T) {
	server, _, execs := compatibilityHub(t)
	updater := server.upd
	check := func() string {
		t.Helper()
		if _, err := updater.check(t.Context()); err != nil {
			t.Fatal(err)
		}
		return postCompatibility(t, updater, `{"now":true}`, http.StatusConflict).ConfirmClientCompat
	}
	token := check()
	if token == "" || token != check() {
		t.Fatal("unchanged candidate and devices must preserve the challenge")
	}
	for _, malformed := range []string{`{"confirm_client_compat":true}`, `{"now":"yes","confirm_client_compat":"%s"}`, `{"confirm_client_compat":"%s"} {}`, `{"confirm_client_compat":false,"confirm_client_compat":"%s"}`} {
		postCompatibility(t, updater, strings.ReplaceAll(malformed, "%s", token), http.StatusBadRequest)
	}
	stale := func() {
		t.Helper()
		view := postCompatibility(t, updater, fmt.Sprintf(`{"now":true,"confirm_client_compat":%q}`, token), http.StatusConflict)
		if view.ConfirmClientCompat == "" || view.ConfirmClientCompat == token || len(execs()) != 0 {
			t.Fatal("stale credential accepted or not replaced")
		}
		token = view.ConfirmClientCompat
	}
	updater.clientConfirmation.expires = time.Now().Add(-time.Second)
	stale()
	server.apps.byCred["second"] = server.apps.byCred["tablet"]
	check()
	stale()
	delete(server.apps.byCred, "second")
	server.apps.byCred["other"] = server.apps.byCred["tablet"]
	check()
	stale()
	changed := server.apps.byCred["other"]
	changed.Build = "11"
	server.apps.byCred["other"] = changed
	check()
	stale()
	other := *updater.release
	manifest := *other.Manifest
	manifest.Files = map[string]update.File{"other": {SHA256: "replacement"}}
	other.Manifest = &manifest
	updater.release = &other
	updater.setPreflightLocked(&other, updater.candidatePreflight(t.Context(), &other, ""))
	stale()
	updater.setPreflightLocked(&other, newPreflightResult(append(updater.upgradeStatus.Checks, topologyFinding("upgrade_database"))))
	view := postCompatibility(t, updater, fmt.Sprintf(`{"confirm_client_compat":%q}`, token), http.StatusConflict)
	if view.CanUpdate || view.Upgrade.Risk != proto.HubUpgradeRiskHardBlock || view.ConfirmClientCompat != "" {
		t.Fatal("hard block was confirmable")
	}
}

func TestClientCompatibilityRechecksAtSwitch(t *testing.T) {
	server, _, execs := compatibilityHub(t)
	updater := server.upd
	if _, err := updater.check(t.Context()); err != nil {
		t.Fatal(err)
	}
	token := postCompatibility(t, updater, `{}`, http.StatusConflict).ConfirmClientCompat
	server.apps.byCred["new"] = server.apps.byCred["tablet"]
	postCompatibility(t, updater, fmt.Sprintf(`{"now":true,"confirm_client_compat":%q}`, token), http.StatusOK)
	waitForUpdate(t, updater, "changed impact", func() bool { return updater.view().State == "available" })
	view := updater.view()
	if view.ConfirmClientCompat == "" || view.ConfirmClientCompat == token || view.Upgrade.NewlyIncompatibleCount != 2 || len(execs()) != 0 || len(updater.settings.History) != 0 {
		t.Fatalf("new devices were not held: %+v", view.Upgrade)
	}
}

func TestClientCompatibilityCannotConvertAutomaticAttempt(t *testing.T) {
	server, _, execs := compatibilityHub(t)
	updater := server.upd
	apps := server.apps.byCred
	server.apps.byCred = nil
	if _, err := updater.check(t.Context()); err != nil || !updater.wantsAuto() {
		t.Fatal("compatible update not scheduled", err)
	}
	setSessions(server.machines[0], proto.Session{SessionID: "busy", Status: proto.StatusWorking})
	notified := make(chan struct{}, 1)
	updater.notify = func(string, string) { notified <- struct{}{} }
	go updater.install(t.Context(), true)
	waitForUpdate(t, updater, "automatic idle wait", func() bool { return updater.view().State == "waiting_idle" })
	server.apps.mu.Lock()
	server.apps.byCred = apps
	server.apps.mu.Unlock()
	postCompatibility(t, updater, `{"now":true,"confirm_client_compat":"old"}`, http.StatusConflict)
	postCompatibility(t, updater, `{"now":true}`, http.StatusOK)
	receiveWithin(t, notified, 5*time.Second, "no notification for a late automatic warning")
	if view := updater.view(); view.State != "available" || view.ConfirmClientCompat == "" || len(execs()) != 0 || len(updater.settings.History) != 0 {
		t.Fatalf("automatic attempt bypassed confirmation: %+v", view.Upgrade)
	}
}

func TestClientCompatibilityDoesNotOverrideLiveDatabaseBlock(t *testing.T) {
	server, _, execs := compatibilityHub(t)
	updater := server.upd
	if _, err := updater.check(t.Context()); err != nil {
		t.Fatal(err)
	}
	token := postCompatibility(t, updater, `{}`, http.StatusConflict).ConfirmClientCompat
	releaseAdmissionDatabases(t, server, db.HubMigrationTrack())
	postCompatibility(t, updater, fmt.Sprintf(`{"confirm_client_compat":%q}`, token), http.StatusOK)
	waitForUpdate(t, updater, "database refusal", func() bool { return updater.view().State == "failed" })
	view := updater.view()
	if view.CanUpdate || view.ConfirmClientCompat != "" || view.Upgrade.Risk != proto.HubUpgradeRiskHardBlock || len(execs()) != 0 || update.HasPendingRecovery(updater.dir) {
		t.Fatalf("database block was bypassed: %+v", view.Upgrade)
	}
}

func TestConfirmedClientUpgradeFailedSlot(t *testing.T) {
	server, target, execs := compatibilityHub(t)
	updater := server.upd
	if _, err := updater.check(t.Context()); err != nil {
		t.Fatal(err)
	}
	challenge := postCompatibility(t, updater, `{}`, http.StatusConflict).ConfirmClientCompat
	confirmed := fmt.Sprintf(`{"confirm_client_compat":%q}`, challenge)
	var standbyStarted bool
	updater.handover = func(ctx context.Context, program string, build int64) error {
		standbyStarted = program == target && build == 202611021700 && update.HasPendingRecovery(updater.dir)
		return errors.New("standby exited before it was ready")
	}
	postCompatibility(t, updater, confirmed, http.StatusOK)
	waitForUpdate(t, updater, "standby rollback", func() bool { return updater.view().State == "failed" })
	if !standbyStarted || len(execs()) != 0 || update.HasPendingRecovery(updater.dir) {
		t.Fatal("failed handover did not return control to the original slot")
	}
	if data, err := os.ReadFile(target); err != nil || string(data) != "#!/bin/sh\necho old\n" {
		t.Fatal("standby rollback did not restore the previous program", err)
	}
	for _, body := range []string{`{}`, confirmed} {
		if token := postCompatibility(t, updater, body, http.StatusConflict).ConfirmClientCompat; token == "" || token == challenge {
			t.Fatal("the surviving slot retained a consumed confirmation")
		}
	}
}

func TestConfirmedClientUpgradeWatchdogRollback(t *testing.T) {
	server, target, execs := compatibilityHub(t)
	updater := server.upd
	if _, err := updater.check(t.Context()); err != nil {
		t.Fatal(err)
	}
	challenge := postCompatibility(t, updater, `{}`, http.StatusConflict).ConfirmClientCompat
	if challenge == "" {
		t.Fatal("no confirmation credential")
	}
	confirmed := fmt.Sprintf(`{"now":false,"confirm_client_compat":%q}`, challenge)
	watch := make(chan string, 1)
	updater.startWatch = func(previous, pending string) error {
		if previous != target+".prev" {
			t.Errorf("watchdog did not start from previous program: %s", previous)
		}
		watch <- pending
		return nil
	}
	postCompatibility(t, updater, confirmed, http.StatusOK)
	waitForUpdate(t, updater, "confirmed update restart", func() bool { return len(execs()) == 1 })
	path := receiveWithin(t, watch, time.Second, "watchdog not started")
	var pending update.Pending
	if ok, err := update.Load(path, &pending); !ok || err != nil || !pending.InstallComplete || pending.Auto {
		t.Fatalf("pending update: %v, %v", ok, err)
	}
	if raw, err := os.ReadFile(path); err != nil || bytes.Contains(raw, []byte(challenge)) || bytes.Contains(raw, []byte("confirm_client_compat")) {
		t.Fatalf("confirmation persisted in journal: %v", err)
	}
	if data, err := os.ReadFile(target); err != nil || !bytes.Contains(data, []byte("v2.0.0")) {
		t.Fatal("confirmed upgrade did not replace the program", err)
	}
	unhealthy := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		fmt.Fprintf(writer, `{"build":%d,"update":{"confirmed":false}}`, pending.ToBuild)
	}))
	defer unhealthy.Close()
	pending.HealthURL = unhealthy.URL
	restarted := false
	err := update.Watch(t.Context(), unhealthy.Client(), pending, path, time.Now(), time.Second,
		func() error { return installState(updater.dir).CheckRollback(pending.ControlledAttempt) },
		func() error { return updater.restorePrograms(pending) }, func() error {
			restarted = true
			return nil
		})
	if err != nil || !restarted || update.HasPendingRecovery(updater.dir) {
		t.Fatal("watchdog did not finish recovery", err)
	}
	if data, err := os.ReadFile(target); err != nil || string(data) != "#!/bin/sh\necho old\n" {
		t.Fatalf("restored program: %q, %v", data, err)
	}
	restored := newUpdater(server)
	restored.dir, restored.target, restored.services = updater.dir, updater.target, updater.services
	restored.notify = func(string, string) {}
	server.upd = restored
	if bootUpdater(t, restored) {
		t.Fatal("restored program has a pending confirmation")
	}
	if _, err := restored.check(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(restored.settings.Bad, pending.ToBuild) || restored.wantsAuto() {
		t.Fatal("watchdog rollback did not suppress automatic retry")
	}
	for _, body := range []string{`{"now":true}`, confirmed} {
		if token := postCompatibility(t, restored, body, http.StatusConflict).ConfirmClientCompat; token == "" || token == challenge {
			t.Fatal("the restored build reused the old confirmation")
		}
	}
}
