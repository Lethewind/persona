//go:build !hub_shard || hub_update

package hub

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
)

const (
	fixtureEpoch     = proto.HubUpgradeEpoch("11111111111111111111111111111111")
	fixtureCandidate = proto.HubUpgradeCandidateID("22222222222222222222222222222222")
	fixtureAttempt   = proto.HubUpgradeAttemptID("33333333333333333333333333333333")
)

func TestHubUpgradeStatusInHTTPAndBroadcast(t *testing.T) {
	h := newTestHub(t)
	h.upd = newUpdater(h)
	h.build = update.Make("v1.0.0", update.Release, "202611260200", "https://github.com/nwverse/persona/releases/latest/download")
	h.version = h.build.Version
	h.upd.state = "available"
	app := wsApp(t, h)
	before, _ := getUpdate(t, h.upd)
	if before.Upgrade != nil || !before.CanUpdate {
		t.Fatalf("ordinary update view: %+v", before)
	}
	h.upd.mu.Lock()
	percent := 0
	checks := wireFixtureChecks()
	attempt := &proto.HubUpgradeAttempt{ID: fixtureAttempt, Phase: proto.HubUpgradePhaseBackingUp, Percent: &percent}
	h.upd.setUpgradeStatusLocked(fixtureCandidate, checks, attempt)
	h.upd.mu.Unlock()
	// Producers can reuse their inputs after a snapshot was admitted.
	percent = 42
	checks[0].Affected[0] = proto.HubUpgradeAffectedConfiguration
	attempt.Phase = proto.HubUpgradePhaseSwitching
	h.upd.broadcastStatus()
	live := testUpdateEvent(t, nextTyped(t, app, "hub_update"))
	view, _ := getUpdate(t, h.upd)
	if !view.CanUpdate || view.State != "downloading" || live.State != view.State || view.Upgrade == nil ||
		view.Upgrade.CandidateID != fixtureCandidate || view.Upgrade.Attempt.ID != fixtureAttempt ||
		*view.Upgrade.Attempt.Percent != 0 || view.Upgrade.Checks[0].Affected[0] != proto.HubUpgradeAffectedHubDatabase {
		t.Fatalf("HTTP controlled update: %+v, details %+v", view, view.Upgrade)
	}
	httpDetails, _ := json.Marshal(view.Upgrade)
	liveDetails, _ := json.Marshal(live.Upgrade)
	if !bytes.Equal(httpDetails, liveDetails) {
		t.Fatalf("HTTP status %s differs from event %s", httpDetails, liveDetails)
	}
	api := http.NewServeMux()
	h.upd.routes(api)
	w := httptest.NewRecorder()
	api.ServeHTTP(w, httptest.NewRequest(http.MethodPut, "/api/v1/hub/update/settings", strings.NewReader(`{"source":"beta"}`)))
	if w.Code != http.StatusOK {
		t.Fatalf("change source: %d %s", w.Code, w.Body)
	}
	next := testUpdateEvent(t, nextTyped(t, app, "hub_update"))
	if next.Upgrade == nil || next.Upgrade.CandidateID != "" || len(next.Upgrade.Checks) != 0 ||
		next.Upgrade.Epoch != view.Upgrade.Epoch || next.Upgrade.Revision <= view.Upgrade.Revision ||
		next.Upgrade.Attempt == nil || next.Upgrade.Attempt.ID != fixtureAttempt {
		t.Fatalf("source change must clear the candidate without discarding the attempt: %+v", next.Upgrade)
	}
}

func TestHubUpdateLiveAndSavedReplayAreRedacted(t *testing.T) {
	h := newTestHub(t)
	h.userLocale.Store(i18n.En)
	app := wsApp(t, h)
	privatePath := "/var/lib/path-sentinel"
	dsn := "postgres://example.com/dsn-sentinel"
	key := "key-id-sentinel"
	output := "output-sentinel: subprocess stdout"
	private := updateView{
		ConfirmClientCompat: "proof-sentinel",
		Version:             "v1.0.0", Channel: "release", State: "failed", Source: "web-dev", CanUpdate: true,
		Progress: output, Error: output, Why: dsn, UpdateURL: dsn, UpdateProxy: dsn, UpdateFrom: key,
		Busy:        []busyItem{{MachineID: key, Machine: dsn, SessionID: privatePath, Title: output, Code: privatePath}, {Code: busyConversationTurn}},
		Latest:      &latestView{Build: 2, Version: "v2.0.0", Newer: true, Held: output, Notes: privatePath, Commit: key, BackupID: privatePath, Branch: key},
		Backup:      &update.DevelopmentBackup{ID: privatePath},
		Image:       &imageView{Name: dsn, Tag: key, Pinned: true},
		Development: &developmentView{Configured: true, BackupDirectory: privatePath, BackupDefaultDirectory: privatePath, Why: dsn},
		Upgrade: &proto.HubUpgradeStatus{Epoch: fixtureEpoch, Revision: 1, CandidateID: fixtureCandidate,
			Risk: proto.HubUpgradeRiskHardBlock, NewlyIncompatibleCount: 1,
			AffectedClients: []proto.HubUpgradeClient{{Name: "device-name-sentinel", Version: "private-version-sentinel", Online: true}},
			Checks: []proto.HubUpgradeCheck{{
				Category: proto.HubUpgradeCategoryDb, Severity: proto.HubUpgradeSeverityBlocking,
				Code: proto.HubUpgradeCode(key), NextStep: proto.HubUpgradeNextStep(output),
				Affected: []proto.HubUpgradeAffected{proto.HubUpgradeAffectedHubDatabase, proto.HubUpgradeAffected(dsn)},
			}},
			Attempt: &proto.HubUpgradeAttempt{Phase: proto.HubUpgradePhaseRecoveryBlocked, ID: proto.HubUpgradeAttemptID(privatePath)}},
	}
	step := update.DevelopmentStep("build", "go_build")
	step.Steps = []string{privatePath, dsn}
	step.ItemLabel = output
	private.DevelopmentProgress = &step
	checkSafe := func(event []byte) updateView {
		t.Helper()
		for _, sentinel := range []string{"path-sentinel", "dsn-sentinel", "key-id-sentinel", "output-sentinel", "affected_clients",
			"device-name-sentinel", "private-version-sentinel", "credential_id", "credential-sentinel", "confirm_client_compat", "proof-sentinel"} {
			if bytes.Contains(event, []byte(sentinel)) {
				t.Fatalf("broadcast leaked %q: %s", sentinel, event)
			}
		}
		parsed := testUpdateEvent(t, event)
		if parsed.State != "failed" || !parsed.CanUpdate || parsed.Latest == nil || !parsed.Latest.Newer || parsed.Latest.Held == "" {
			t.Fatalf("old update semantics changed: %+v", parsed)
		}
		if len(parsed.Busy) != 2 || parsed.Busy[0].Code != "" || parsed.Busy[1].Code != busyConversationTurn {
			t.Fatalf("wrong public busy reasons: %+v", parsed.Busy)
		}
		if p := parsed.DevelopmentProgress; p == nil || p.Step != "go_build" || p.ItemLabel != "" {
			t.Fatalf("safe progress was lost: %+v", p)
		}
		return parsed
	}
	h.broadcast(newHubUpdateEvent(private))
	live := checkSafe(nextTyped(t, app, "hub_update"))
	if live.Upgrade == nil || live.Upgrade.CandidateID != fixtureCandidate || live.Upgrade.Risk != proto.HubUpgradeRiskHardBlock || live.Upgrade.NewlyIncompatibleCount != 1 ||
		live.Upgrade.Attempt.ID != "" || live.Upgrade.Attempt.NextStep != proto.HubUpgradeNextStepInspectLocalRecovery ||
		len(live.Upgrade.Checks) != 1 || live.Upgrade.Checks[0].Code != proto.HubUpgradeCodeCheckRequired ||
		len(live.Upgrade.Checks[0].Affected) != 1 || live.Upgrade.Checks[0].NextStep != proto.HubUpgradeNextStepReviewUpdate {
		t.Fatalf("bad public upgrade projection: %+v", live.Upgrade)
	}
	if dsn := os.Getenv("PERSONA_TEST_DATABASE_URL"); dsn != "" {
		store, err := db.Open(t.Context(), dsn, db.HubSet)
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		h.store = store
	}
	t.Run("handover from an old Hub", func(t *testing.T) {
		if h.store == nil {
			t.Skip("PERSONA_TEST_DATABASE_URL not set")
		}
		now := time.Now()
		old := newEventLog()
		old.add([]byte(`{"type":"todos"}`), false, now)
		withDevices, err := json.Marshal(newHubUpdateEvent(private))
		if err != nil {
			t.Fatal(err)
		}
		withDevices = bytes.Replace(withDevices, []byte(`"upgrade":{`), []byte(`"upgrade":{"credential_id":"credential-sentinel","confirm_client_compat":"proof-sentinel",`), 1)
		private.Upgrade = nil // The stored event predates the optional upgrade member.
		raw, err := json.Marshal(map[string]any{"type": "hub_update", "update": private, "key_id": key, "stdout": output})
		if err != nil {
			t.Fatal(err)
		}
		old.add(raw, false, now)
		old.add(withDevices, false, now)
		docker, err := json.Marshal(newHubUpdateEvent(pinnedDockerUpdateFixture()))
		if err != nil {
			t.Fatal(err)
		}
		old.add(docker, false, now)
		saved := savedEventLog{Stream: old.stream, Seq: old.seq, Events: old.events, SavedAt: now}
		if err := h.store.PutSetting(t.Context(), eventLogKey, saved); err != nil {
			t.Fatal(err)
		}
		next := newTestHub(t)
		next.store = h.store
		next.loadEventLog(t.Context())
		c := &client{out: make(chan []byte, 8)}
		next.mu.Lock()
		next.helloLocked(c, wsHello{Type: "hello"}, old.stream, 1, true)
		next.mu.Unlock()
		if hello := nextTyped(t, c, "hello"); !bytes.Contains(hello, []byte(`"resumed":true`)) {
			t.Fatalf("old stream was not resumed: %s", hello)
		}
		replayed := nextTyped(t, c, "hub_update")
		if got := checkSafe(replayed); got.Upgrade != nil {
			t.Fatalf("replay invented an upgrade: %+v", got.Upgrade)
		}
		if seq := topLevel(t, replayed, "event_seq"); len(seq) != 1 || seq[0] != "2" {
			t.Fatalf("redaction changed the replay cursor: %v", seq)
		}
		if got := checkSafe(nextTyped(t, c, "hub_update")); got.Upgrade == nil || got.Upgrade.Risk != live.Upgrade.Risk || got.Upgrade.NewlyIncompatibleCount != 1 {
			t.Fatalf("replay lost public risk information: %+v", got.Upgrade)
		}
		assertPinnedDockerUpdate(t, testUpdateEvent(t, nextTyped(t, c, "hub_update")))
	})
}

func pinnedDockerUpdateFixture() updateView {
	return updateView{Channel: "docker", Source: "release", Version: "1.0.0", State: "available", Confirmed: true,
		Image:  &imageView{Name: "ghcr.io/nwverse/persona", Tag: "1.0.0", Pinned: true},
		Latest: &latestView{Version: "2.0.0", Newer: true}}
}

func assertPinnedDockerUpdate(t *testing.T, v updateView) {
	t.Helper()
	want := pinnedDockerUpdateFixture()
	if v.Image == nil || *v.Image != *want.Image || v.CanUpdate || v.Latest == nil || !v.Latest.Newer {
		t.Fatalf("Docker update lost its pinned image on the wire: %+v, image %+v", v, v.Image)
	}
}

func TestDockerUpdateProjectionValidatesImageReference(t *testing.T) {
	for _, name := range []string{"example/persona", "registry.example:5000/team/persona", "[2001:db8::1]:5000/team/persona"} {
		view := pinnedDockerUpdateFixture()
		view.Image.Name = name
		if got := publicUpdateView(view, i18n.En).Image; got == nil || *got != *view.Image {
			t.Errorf("custom image %q was lost or changed: %+v", name, got)
		}
	}
	for _, image := range []imageView{
		{Name: "/var/lib/path-sentinel", Tag: "1.0.0"},
		{Name: "postgres://example.com/dsn-sentinel", Tag: "1.0.0"},
		{Name: "key-id-sentinel@registry.example.com/team/persona", Tag: "1.0.0"},
		{Name: "ghcr.io/nwverse/persona", Tag: "output-sentinel: child failed"},
	} {
		view := pinnedDockerUpdateFixture()
		view.Image = &image
		if got := publicUpdateView(view, i18n.En).Image; got != nil {
			t.Errorf("accepted a non-image reference: %+v", got)
		}
	}
}

func testUpdateEvent(t *testing.T, event []byte) updateView {
	t.Helper()
	var wire hubUpdateEvent
	if err := json.Unmarshal(event, &wire); err != nil || wire.Type != proto.HubUpdateEventType || !wire.Redacted {
		t.Fatalf("expected a redacted update event, got %s: %v", event, err)
	}
	return wire.Update
}

func wireFixtureChecks() []proto.HubUpgradeCheck {
	return []proto.HubUpgradeCheck{
		{Category: proto.HubUpgradeCategoryDb, Severity: proto.HubUpgradeSeverityBlocking, Code: proto.HubUpgradeCodeDatabaseIncompatible,
			Affected: []proto.HubUpgradeAffected{proto.HubUpgradeAffectedHubDatabase}, NextStep: proto.HubUpgradeNextStepCheckBackup},
		{Category: proto.HubUpgradeCategoryExtension, Severity: proto.HubUpgradeSeverityWarning, Code: proto.HubUpgradeCodeExtensionIncompatible,
			Affected: []proto.HubUpgradeAffected{proto.HubUpgradeAffectedExtensions}, NextStep: proto.HubUpgradeNextStepUpdateExtension},
		{Category: proto.HubUpgradeCategoryAPIMcp, Severity: proto.HubUpgradeSeverityInfo, Code: proto.HubUpgradeCodeAPIMcpChange,
			Affected: []proto.HubUpgradeAffected{proto.HubUpgradeAffectedMcpTools}, NextStep: proto.HubUpgradeNextStepReviewAPIMcp},
	}
}

// Keep one fixture from the Hub's actual broadcast boundary for the existing decoders on all three clients.
func TestHubUpgradeWireFixture(t *testing.T) {
	type sample struct {
		Name    string          `json:"name"`
		State   string          `json:"state"`
		Working bool            `json:"working"`
		Event   json.RawMessage `json:"event"`
	}
	fixture := struct {
		Cases []sample `json:"cases"`
	}{}
	h := newTestHub(t)
	h.userLocale.Store(i18n.En)
	app := wsApp(t, h)
	for i, c := range []struct {
		name, state string
		working     bool
		phase       proto.HubUpgradePhase
	}{
		{"legacy", "available", false, ""},
		{"candidate checks", "available", false, ""},
		{"backup", "downloading", true, proto.HubUpgradePhaseBackingUp},
		{"switch", "restarting", true, proto.HubUpgradePhaseSwitching},
		{"commit boundary", "confirming", true, proto.HubUpgradePhaseMayCommit},
		{"confirmation", "confirming", true, proto.HubUpgradePhaseConfirming},
		{"recovery", "failed", false, proto.HubUpgradePhaseRecoveryBlocked},
		{"pinned Docker", "available", false, ""},
	} {
		view := updateView{State: "available", Channel: "release", Version: "v1.0.0", Build: 100, Source: "release",
			CanUpdate: true, SupportsPreview: true, Auto: true, Confirmed: true, Latest: &latestView{Version: "v2.0.0", Build: 200, Newer: true, Held: "held"},
			Process: processView{StartedAt: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), ErrorsHours: 24}}
		docker := c.name == "pinned Docker"
		if docker {
			view = pinnedDockerUpdateFixture()
		} else if i > 0 {
			view.Upgrade = &proto.HubUpgradeStatus{Epoch: fixtureEpoch, Revision: i, CandidateID: fixtureCandidate, Checks: wireFixtureChecks()}
		}
		if c.phase != "" {
			view.Upgrade.Attempt = &proto.HubUpgradeAttempt{ID: fixtureAttempt, Phase: c.phase}
			if c.phase == proto.HubUpgradePhaseBackingUp {
				view.Upgrade.Attempt.Percent = new(0)
			}
		}
		h.broadcast(newHubUpdateEvent(view))
		event := nextTyped(t, app, "hub_update")
		got := testUpdateEvent(t, event)
		if got.State != c.state {
			t.Fatalf("%s: legacy state %q, want %q", c.name, got.State, c.state)
		}
		if docker {
			assertPinnedDockerUpdate(t, got)
		}
		fixture.Cases = append(fixture.Cases, sample{c.name, c.state, c.working, event})
	}
	data, err := json.MarshalIndent(fixture, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join("..", "..", "..", "spec", "fixtures", "hub-upgrade", "events.json")
	if os.Getenv("PERSONA_UPDATE_GOLDEN") == "1" {
		if err := os.WriteFile(path, append(data, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(bytes.TrimSpace(want), data) {
		t.Fatalf("Hub update fixture differs from the live event projection. Regenerate with PERSONA_UPDATE_GOLDEN=1.")
	}
}
