//go:build !hub_shard || hub_update

package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/hub/upgradetest"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/managerconf"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

func preflightBlocked(checks []proto.HubUpgradeCheck) bool {
	return installupgrade.DecideHubUpgrade(checks, nil) != ""
}

func TestUndeclaredCandidatePreflightDoesNoWork(t *testing.T) {
	// A bare updater has no network, configuration, client inventory, executable or database.
	u := new(updater)
	r := &update.Published{Manifest: &update.Manifest{Protocol: 99}}
	ctx := t.Context()
	if result := u.candidatePreflight(ctx, r, ""); len(result.Checks()) != 0 || result.Problem() != "" {
		t.Fatalf("ordinary update: %+v", result)
	}
	if n := testing.AllocsPerRun(100, func() { _ = u.candidatePreflight(ctx, r, "") }); n != 0 {
		t.Fatalf("ordinary update allocated %g times", n)
	}
}

func TestExplicitClientFloorRequiresConfirmationAndLeavesControlsReachable(t *testing.T) {
	t.Parallel()
	commit := strings.Repeat("a", 40)
	p := newPublisherWith(t, "v2.0.0", 202611021700, func(m *update.Manifest) {
		m.MinAppBuild, m.Commit = 20, commit
	})
	h, _, target, execs := updatingHub(t, p, update.Release)
	h.build.Commit = commit
	u := h.upd
	h.apps.byCred = map[string]assistantwire.ClientApp{
		"from-request": {Platform: "ios", Version: "1.2", Build: "12", ClientProtocol: proto.MinClientProtocol, MinHubProtocol: proto.Protocol, SeenAt: time.Now()},
		"offline":      {Platform: "android", Version: "1.1", Build: "5", ClientProtocol: proto.MinClientProtocol, MinHubProtocol: proto.Protocol, SeenAt: time.Now()},
	}
	var downloads atomic.Int64
	p.asked = func(path string) {
		if strings.HasSuffix(path, ".gz") {
			downloads.Add(1)
		}
	}
	api := http.NewServeMux()
	u.routes(api)
	ctx := context.WithValue(t.Context(), principalKey{}, principal{ID: "from-request", Role: roleFull, registeredDevice: true})
	ctx = context.WithValue(ctx, requestClientKey{}, requestClient{Platform: "ios-app", Version: "1.2+12"})
	check := httptest.NewRequest(http.MethodPost, "/api/v1/hub/update/check", strings.NewReader(`{}`)).WithContext(ctx)
	w := httptest.NewRecorder()
	api.ServeHTTP(w, check)
	var v updateView
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &v) != nil || v.Upgrade == nil || !v.CanUpdate ||
		v.Upgrade.Risk != proto.HubUpgradeRiskClientCompatWarning || u.wantsAuto() {
		t.Fatalf("active floor was not enforced: %d %s", w.Code, w.Body)
	}
	findings := v.Upgrade.Checks
	if len(findings) != 2 || findings[0].Affected[0] != proto.HubUpgradeAffectedInitiatingClient ||
		findings[0].Severity != proto.HubUpgradeSeverityWarning || findings[1].Severity != proto.HubUpgradeSeverityWarning ||
		findings[1].Affected[0] != proto.HubUpgradeAffectedOfflineClients {
		t.Fatalf("client findings: %+v", findings)
	}
	for _, body := range []string{`{}`, `{"now":true}`} {
		w = httptest.NewRecorder()
		api.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/hub/update", strings.NewReader(body)).WithContext(ctx))
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "client_incompatible") {
			t.Fatalf("%s switched despite active client: %d %s", body, w.Code, w.Body)
		}
	}
	if data, err := os.ReadFile(target); err != nil || !strings.Contains(string(data), "echo old") || len(execs()) != 0 || downloads.Load() != 0 {
		t.Fatalf("initiating client's check did not preserve the installed program: %v", err)
	}
	app := wsApp(t, h)
	if app == nil {
		t.Fatal("could not receive hello")
	}
	w = httptest.NewRecorder()
	api.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/hub/update", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("update status: %d %s", w.Code, w.Body)
	}
}

func TestPreflightRequestersNowByLockedConcurrentRace(t *testing.T) {
	u := &updater{h: &Hub{}}
	ctx := context.WithValue(context.WithValue(t.Context(), principalKey{}, principal{ID: "phone"}), requestClientKey{}, requestClient{Platform: "android"})
	var gotID string
	var requesting bool
	u.visitUpgradeClients(ctx, map[string]assistantwire.ClientApp{}, func(id string, _ assistantwire.ClientApp, _, req bool) { gotID, requesting = id, req })
	if gotID != "phone" || !requesting {
		t.Fatalf("no-job context requester missing: id=%q requesting=%v", gotID, requesting)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 100 {
			u.mu.Lock()
			u.nowBy = upgradeRequestedBy(ctx)
			u.mu.Unlock()
		}
	}()
	for range 100 {
		_ = u.preflightRequesters(ctx)
		u.visitUpgradeClients(ctx, nil, func(string, assistantwire.ClientApp, bool, bool) {})
	}
	<-done
}

func TestClientHelloFeedsUpdatePreflightAndCanRenegotiate(t *testing.T) {
	t.Parallel()
	p := newPublisherWith(t, "v2.0.0", 202611021700, func(m *update.Manifest) {
		m.MinClientProtocol = proto.MinClientProtocol + 1
	})
	h, _, _, _ := updatingHub(t, p, update.Release)
	token := "jd_" + randomHex(24)
	store := newMeshStore()
	if err := store.CreateDeviceToken(t.Context(), db.DeviceToken{ID: "dev_update", Name: "Test phone", Role: roleFull, Kind: "phone"}, hashToken(token)); err != nil {
		t.Fatal(err)
	}
	h.store = store
	api := httptest.NewServer(h.routes())
	t.Cleanup(api.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	auth := "Bearer " + token
	conn, _, err := websocket.Dial(ctx, api.URL+"/api/v1/ws", &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {auth}, "X-Persona-Client-Protocol": {fmt.Sprint(proto.MinClientProtocol)}, "X-Persona-Min-Hub-Protocol": {fmt.Sprint(proto.Protocol)}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = conn.CloseNow()
		h.wsHandlers.Wait()
	}()
	waitFrame := func(want string) {
		t.Helper()
		for frameType(readFrame(t, ctx, conn)) != want {
		}
	}
	negotiated := proto.MinClientProtocol
	hello := func(protocol int) {
		t.Helper()
		negotiated = protocol
		frame := fmt.Sprintf(`{"type":"client_hello","platform":"ios-app","version":"1.2+12","client_protocol":%d,"min_hub_protocol":1}`, protocol)
		if err := conn.Write(ctx, websocket.MessageText, []byte(frame)); err != nil {
			t.Fatal(err)
		}
		waitFrame("client_hello_ack")
	}
	request := func(method, path, body string, status int) updateView {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, api.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		// Track the hello-negotiated protocol and same build so the live client stays the initiating one.
		req.Header = http.Header{"Authorization": {auth}, "Content-Type": {"application/json"}, "X-Persona-Client": {"ios-app/1.2+12"}, "X-Persona-Client-Protocol": {fmt.Sprint(negotiated)}, "X-Persona-Min-Hub-Protocol": {fmt.Sprint(proto.Protocol)}}
		resp, err := api.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var view updateView
		if err := json.NewDecoder(resp.Body).Decode(&view); err != nil || resp.StatusCode != status {
			t.Fatalf("%s %s returned %d, want %d: %+v (%v)", method, path, resp.StatusCode, status, view, err)
		}
		return view
	}

	waitFrame("hello")
	hello(proto.MinClientProtocol)
	const updatePath = "/api/v1/hub/update"
	check := request(http.MethodPost, updatePath+"/check", `{"preview":true}`, http.StatusOK)
	if !check.CanUpdate || check.Upgrade == nil || check.Upgrade.Risk != proto.HubUpgradeRiskClientCompatWarning || len(check.Upgrade.Checks) != 1 {
		t.Fatalf("older client preflight: %+v", check)
	}
	finding := check.Upgrade.Checks[0]
	if finding.Code != proto.HubUpgradeCodeClientIncompatible || finding.Severity != proto.HubUpgradeSeverityWarning ||
		len(finding.Affected) != 1 || finding.Affected[0] != proto.HubUpgradeAffectedInitiatingClient {
		t.Fatalf("older client finding: %+v", finding)
	}
	conflict := request(http.MethodPost, updatePath, `{"now":true}`, http.StatusConflict)
	details := request(http.MethodGet, updatePath, "", http.StatusOK)
	for _, view := range []updateView{check, conflict, details} {
		status := view.Upgrade
		if view.ConfirmClientCompat == "" || view.ConfirmClientCompat != conflict.ConfirmClientCompat || status == nil || status.NewlyIncompatibleCount != 1 || len(status.AffectedClients) != 1 ||
			status.AffectedClients[0].Name != "Test phone" || !status.AffectedClients[0].Online || status.AffectedClients[0].Build != "12" {
			t.Fatalf("missing authorized device details: %+v", status)
		}
	}
	watch := "jd_" + randomHex(24)
	if err := store.CreateDeviceToken(t.Context(), db.DeviceToken{ID: "dev_watch", Role: roleAnswer, Kind: "watch"}, hashToken(watch)); err != nil {
		t.Fatal(err)
	}
	auth = "Bearer " + watch
	request(http.MethodGet, updatePath, "", http.StatusForbidden)
	request(http.MethodPost, updatePath+"/check", `{}`, http.StatusForbidden)
	auth = "Bearer " + token

	// The same authenticated connection can still negotiate, and its new report changes the next preflight.
	hello(proto.MinClientProtocol + 1)
	check = request(http.MethodPost, updatePath+"/check", `{"preview":true}`, http.StatusOK)
	if !check.CanUpdate || check.Upgrade != nil && (len(check.Upgrade.Checks) != 0 || len(check.Upgrade.AffectedClients) != 0 || check.Upgrade.Risk != "") {
		t.Fatalf("compatible client preflight: %+v", check)
	}
}

func TestBlockingCandidateAtFinalSwitchCannotBeBypassedByNow(t *testing.T) {
	p := newPublisherWith(t, "v2.0.0", 202611021700, func(m *update.Manifest) { m.MinAppBuild = 20 })
	h, _, target, execs := updatingHub(t, p, update.Release)
	u := h.upd
	r, err := update.CheckFeed(t.Context(), p.srv.Client(), p.srv.URL+"/dl", update.ThisEdition)
	if err != nil {
		t.Fatal(err)
	}
	u.release = r // a checked selection with no prior findings
	ctx := context.WithValue(t.Context(), requestClientKey{}, requestClient{Platform: "ios-app", Version: "1.2+12", ClientProtocol: proto.MinClientProtocol, MinHubProtocol: proto.Protocol})
	if err := u.begin(ctx, true); err != nil {
		t.Fatal(err)
	}
	waitForUpdate(t, u, "compatibility confirmation", func() bool { return u.view().State == "available" })
	v := u.view()
	if v.Upgrade == nil || !preflightBlocked(v.Upgrade.Checks) || len(execs()) != 0 || len(u.settings.History) != 0 || v.Error != "" {
		t.Fatalf("switch ignored a blocking finding: %+v", v)
	}
	if data, err := os.ReadFile(target); err != nil || !strings.Contains(string(data), "echo old") {
		t.Fatalf("switch changed the installed program: %q %v", data, err)
	}
}

func TestReleaseAdmissionUsesLiveGenerationAfterResolution(t *testing.T) {
	for _, test := range []struct {
		name     string
		track    db.MigrationTrack
		now      bool
		auto     bool
		affected proto.HubUpgradeAffected
	}{
		{name: "generation one"},
		{name: "scheduled Hub update", track: db.HubMigrationTrack(), auto: true, affected: proto.HubUpgradeAffectedHubDatabase},
		{name: "manual Hub update", track: db.HubMigrationTrack(), affected: proto.HubUpgradeAffectedHubDatabase},
		{name: "update now with a split Manager", track: db.ManagerMigrationTrack(), now: true, affected: proto.HubUpgradeAffectedManagerDatabase},
	} {
		t.Run(test.name, func(t *testing.T) {
			p := newPublisher(t, "v2.0.0", 202611021700)
			h, _, target, execs := updatingHub(t, p, update.Release)
			u := h.upd
			releaseAdmissionDatabases(t, h, test.track)
			r, err := update.CheckFeed(t.Context(), p.srv.Client(), p.srv.URL+"/dl", update.ThisEdition)
			if err != nil {
				t.Fatal(err)
			}
			u.release = r // Exercise the final gate without a cached preview finding.
			if test.auto {
				u.install(t.Context(), true)
			} else if err := u.begin(t.Context(), test.now); err != nil {
				t.Fatal(err)
			}
			if test.affected == "" {
				waitForUpdate(t, u, "ordinary restart", func() bool { return len(execs()) == 1 })
				return
			}
			waitForUpdate(t, u, "generation refusal", func() bool { return u.view().State == "failed" || len(execs()) > 0 })
			if view := u.view(); view.Upgrade == nil || len(view.Upgrade.Checks) != 1 ||
				view.Upgrade.Checks[0].Code != proto.HubUpgradeCodeDatabaseIncompatible ||
				len(view.Upgrade.Checks[0].Affected) != 1 || view.Upgrade.Checks[0].Affected[0] != test.affected || len(execs()) != 0 {
				t.Fatalf("release passed the live generation gate: %+v", view)
			}
			if old, err := os.ReadFile(target); err != nil || !strings.Contains(string(old), "echo old") {
				t.Fatalf("old release was installed: %v", err)
			}
			if _, err := os.Stat(update.PendingPath(u.dir)); !os.IsNotExist(err) {
				t.Fatalf("blocked release left a pending switch: %v", err)
			}
		})
	}
}

func releaseAdmissionDatabases(t *testing.T, h *Hub, advanced db.MigrationTrack) {
	t.Helper()
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip(dbtest.Env + " is required to verify live generation admission")
	}
	hubURL, _ := upgradetest.Database(t, base, db.HubSet)
	h.cfg.DatabaseURL = hubURL
	hub, err := db.Attach(t.Context(), hubURL, db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	h.store = hub
	t.Cleanup(hub.Close)
	if advanced == (db.MigrationTrack{}) {
		return
	}
	active := hub
	if advanced == db.ManagerMigrationTrack() {
		managerURL, _ := upgradetest.Database(t, base, db.ManagerSet)
		own := managerconf.OwnDatabase{URL: managerURL, Container: "fixture", Moved: time.Now()}
		if err := managerconf.WriteOwnDatabase(h.cfg.dir, own); err != nil {
			t.Fatal(err)
		}
		active, err = db.Attach(t.Context(), managerURL, db.ManagerSet)
		if err != nil {
			t.Fatal(err)
		}
		defer active.Close()
	}
	if err := active.Transaction(t.Context(), func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), "INSERT INTO schema_migrations (version, name, part) VALUES (-2, 'upgrade:fixture', $1)", "upgrade:"+advanced.String())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	store, p := prepareControlledAttempt(t, h.upd.dir)
	id, err := installupgrade.ParseAttemptID(p.ControlledAttempt)
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []func(installupgrade.AttemptID) error{store.MarkMayCommit, store.RecordCommitted, store.Resolve} {
		if err := step(id); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(update.PendingPath(h.upd.dir)); err != nil {
		t.Fatal(err)
	}
	if status, err := store.Inspect(); err != nil || status.Phase() != installupgrade.NoAttempt() {
		t.Fatalf("fixture still has an active attempt: %v, %v", status.Phase(), err)
	}
}

func TestOptInReleaseRejectsInvalidCandidateProcessOutput(t *testing.T) {
	p := newPublisherWith(t, "v2.0.0", 202611021700, func(m *update.Manifest) {
		m.HubPreflight = json.RawMessage(`{"format":1,"client":{"min_app_build":1}}`)
	})
	h, _, _, execs := updatingHub(t, p, update.Release)
	checkStarted := time.Now()
	publisherTransport := p.srv.Client().Transport
	h.upd.client.Transport = updateCheckTransport(func(r *http.Request) (*http.Response, error) {
		budget := updateRequestLimit
		if strings.HasSuffix(r.URL.Path, ".gz") {
			budget = updateDownloadLimit
		}
		deadline, ok := r.Context().Deadline()
		if !ok || deadline.Before(checkStarted.Add(budget)) || deadline.After(time.Now().Add(budget)) {
			t.Errorf("request for %s has deadline %v, want %v from request start", r.URL.Path, deadline, budget)
		}
		return publisherTransport.RoundTrip(r)
	})
	if _, err := h.upd.check(t.Context()); err != nil {
		t.Fatal(err)
	}
	view := h.upd.viewIn(i18n.En)
	found := view.Upgrade
	// This verified fixture answers version -v, but has no candidate preflight command.
	if found == nil || found.Risk != proto.HubUpgradeRiskHardBlock || len(found.Checks) != 1 || found.Checks[0].Code != proto.HubUpgradeCodeCheckRequired ||
		found.Checks[0].Severity != proto.HubUpgradeSeverityBlocking || h.upd.wantsAuto() || len(execs()) != 0 {
		t.Fatalf("invalid protocol reply allowed switching: %+v", found)
	}
	if view.CanUpdate || view.Latest == nil || !view.Latest.Newer || view.UpdateURL == "" ||
		view.Why != su(i18n.En, "upgrade_check_unavailable") || view.Error != view.Why {
		t.Fatalf("preflight failure lost its candidate or reason: %+v", view)
	}
	public := publicUpdateView(view, i18n.En)
	if public.CanUpdate || public.Why != su(i18n.En, "upgrade_checks_blocked") || public.Error != public.Why {
		t.Fatalf("redacted status lost the candidate block: %+v", public)
	}
}

func TestCandidateBlockIsDistinctFromMissingUpdateSource(t *testing.T) {
	p := newPublisher(t, "v2.0.0", 202611021700)
	h, _, _, _ := updatingHub(t, p, update.Release)
	h.cfg.Update.URL = p.srv.URL + "/dl"
	u := h.upd
	r, err := u.check(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if v := u.viewIn(i18n.En); !v.CanUpdate || v.Why != "" {
		t.Fatalf("normal candidate cannot be installed: %+v", v)
	}
	u.setPreflightLocked(r, newPreflightResult([]proto.HubUpgradeCheck{{
		Category: proto.HubUpgradeCategoryDb, Severity: proto.HubUpgradeSeverityBlocking,
		Code: proto.HubUpgradeCodeDatabaseIncompatible, NextStep: proto.HubUpgradeNextStepReviewUpdate,
	}}))
	for _, lang := range []i18n.Lang{i18n.En, "zh-Hans", "ja"} {
		v := u.viewIn(lang)
		if v.CanUpdate || v.Latest == nil || !v.Latest.Newer || v.Why != su(lang, "upgrade_checks_blocked") || v.Error != v.Why {
			t.Fatalf("%s: missing candidate block reason: %+v", lang, v)
		}
	}
	u.setPreflightLocked(nil, preflightResult{})
	u.release = nil
	h.cfg.Update.URL = ""
	h.build = update.Make(h.version, update.Release, "202611021500", "")
	h.cfg.Security.PrivateNetworkOnly = true
	if v := u.viewIn(i18n.En); v.CanUpdate || v.Latest != nil || !strings.Contains(v.Why, "update.url") || v.Error != "" {
		t.Fatalf("missing update source lost its configuration guidance: %+v", v)
	}
}

func TestMigrationContractFindingsBlocksDestructiveDDL(t *testing.T) {
	checks, err := migrationContractFindings(func(db.Sets) ([]db.MigrationContractViolation, error) {
		return []db.MigrationContractViolation{
			{Part: "hub", Migration: "20261204000001_drop.sql", Rule: "drop_table", Detail: "DROP TABLE legacy"},
			{Part: "manager", Migration: "20261204000002_alter.sql", Rule: "alter_column_type", Detail: "ALTER TYPE"},
		}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(checks) != 2 ||
		checks[0].Code != proto.HubUpgradeCodeDatabaseIncompatible || checks[0].Severity != proto.HubUpgradeSeverityBlocking ||
		checks[0].Affected[0] != proto.HubUpgradeAffectedHubDatabase ||
		checks[1].Affected[0] != proto.HubUpgradeAffectedManagerDatabase {
		t.Fatalf("unexpected contract findings: %+v", checks)
	}
	okChecks, err := migrationContractFindings(db.CheckEmbeddedMigrations)
	if err != nil || len(okChecks) != 0 {
		t.Fatalf("embedded migrations failed contract preflight: checks=%+v err=%v", okChecks, err)
	}
}
