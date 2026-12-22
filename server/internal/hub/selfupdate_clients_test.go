//go:build !hub_shard || hub_update

package hub

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
)

func TestUpgradeRiskGatesActionAndUnconfirmedInstallation(t *testing.T) {
	server := newTestHub(t)
	server.build = update.Make("v1.0.0", update.Release, "202611021500", "https://example.com/releases")
	server.build.Commit = strings.Repeat("a", 40)
	updater := server.upd
	candidate := &update.Published{Manifest: &update.Manifest{Build: 202611021700, Commit: server.build.Commit}}
	updater.release = candidate
	if !updater.view().CanUpdate || !updater.wantsAuto() {
		t.Fatal("the compatible candidate should be installable")
	}
	client := proto.HubUpgradeCheck{Category: proto.HubUpgradeCategoryClient, Code: proto.HubUpgradeCodeClientIncompatible,
		Severity: proto.HubUpgradeSeverityWarning, Affected: []proto.HubUpgradeAffected{proto.HubUpgradeAffectedOfflineClients}, NextStep: proto.HubUpgradeNextStepUpdateClient}
	updater.setPreflightLocked(candidate, newPreflightResult([]proto.HubUpgradeCheck{client}))
	if view := updater.view(); !view.CanUpdate || updater.wantsAuto() || !preflightBlocked(view.Upgrade.Checks) || view.Error != "" {
		t.Fatalf("offline warning must allow the action but not the install: %+v", view)
	}
	updater.setPreflightLocked(candidate, newPreflightResult([]proto.HubUpgradeCheck{client, topologyFinding("upgrade_database")}))
	if view := updater.view(); view.CanUpdate || updater.wantsAuto() || view.Upgrade.Risk != proto.HubUpgradeRiskHardBlock || view.Error == "" {
		t.Fatalf("mixed risk allowed an update: %+v", view)
	}
	server.build.Channel = update.Dev
	updater.setPreflightLocked(candidate, newPreflightResult([]proto.HubUpgradeCheck{client}))
	if updater.view().CanUpdate {
		t.Fatal("a warning enabled self-update on an unsupported channel")
	}
}

func TestUpgradeClientInventory(t *testing.T) {
	server := newTestHub(t)
	store := newMeshStore()
	server.store = store
	now := time.Now().UTC().Truncate(time.Second)
	past := now.Add(-time.Hour)
	old := now.Add(-60 * 24 * time.Hour)
	apps := map[string]assistantwire.ClientApp{
		"online":    {Platform: "ios", Version: "0.8", ClientProtocol: 2, SeenAt: past},
		"refreshed": {Platform: "android", Version: "0.8", ClientProtocol: 1, MinHubProtocol: 1, SeenAt: old},
		"offline":   {Platform: "macos", Version: "1.1", Build: "7", ClientProtocol: proto.MinClientProtocol, MinHubProtocol: 1, SeenAt: past},
		"old":       {Platform: "android", Version: "0.9", ClientProtocol: proto.MinClientProtocol, MinHubProtocol: 1, SeenAt: old},
		"history":   {Platform: "ios", Version: "1.0", MinHubProtocol: proto.Protocol + 1, SeenAt: old.Add(-time.Hour)},
		"stale":     {Platform: "android", SeenAt: now.Add(-clientAppsMaxAge - time.Hour)},
		"revoked":   {Platform: "ios", SeenAt: now},
		"expired":   {Platform: "ios", SeenAt: now},
		"web":       {Platform: "web", SeenAt: now},
	}
	for id := range apps {
		device := db.DeviceToken{ID: id, Role: roleFull, Name: "Device " + id}
		switch id {
		case "revoked":
			device.RevokedAt = &past
		case "expired":
			device.ExpiresAt = &past
		}
		if err := store.CreateDeviceToken(t.Context(), device, id); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.PutSetting(t.Context(), clientAppsSetting, apps); err != nil {
		t.Fatal(err)
	}
	for id, meta := range map[string]clientMeta{
		"online":    {Platform: "ios-app", Version: "1.2+12", ClientProtocol: proto.MinClientProtocol, MinHubProtocol: 1},
		"refreshed": {Platform: "android", Version: "2.0", ClientProtocol: proto.MinClientProtocol + 1, MinHubProtocol: 1},
		"revoked":   {Platform: "ios", Version: "1.0"},
		"web":       {Platform: "web", Version: "1.0"},
	} {
		addTestClient(server, &client{device: id, role: roleFull, meta: meta})
	}
	addTestClient(server, &client{device: "online", role: roleFull, meta: clientMeta{Platform: "ios-app", Version: "1.2+12", ClientProtocol: proto.MinClientProtocol, MinHubProtocol: 1}})
	manifest := &update.Manifest{Protocol: proto.Protocol, MinClientProtocol: proto.MinClientProtocol + 1}
	candidate := &update.Published{Manifest: manifest}
	result := server.upd.candidatePreflight(t.Context(), candidate, "")
	server.upd.setPreflightLocked(candidate, result)
	status := server.upd.upgradeStatus
	if status == nil || status.Risk != proto.HubUpgradeRiskClientCompatWarning || status.NewlyIncompatibleCount != 3 ||
		status.PreviouslyIncompatibleCount != 1 || len(status.AffectedClients) != 4 {
		t.Fatalf("wrong impact: %+v", status)
	}
	rows := status.AffectedClients
	if !rows[0].Online || rows[0].Name != "Device online" || rows[0].Platform != "ios" || rows[0].Version != "1.2" || rows[0].Build != "12" || rows[0].Collapsed ||
		rows[1].Online || rows[1].Name != "Device offline" || rows[1].LastSeen != past.Format(time.RFC3339) || rows[1].Version != "1.1" || rows[1].Collapsed ||
		rows[2].Name != "Device old" || !rows[2].Collapsed || rows[2].PreviouslyIncompatible ||
		rows[3].Name != "Device history" || !rows[3].PreviouslyIncompatible {
		t.Fatalf("wrong devices: %+v", rows)
	}
	patch := &update.Published{Manifest: &update.Manifest{Protocol: proto.Protocol, MinClientProtocol: 1}}
	server.upd.setPreflightLocked(patch, server.upd.candidatePreflight(t.Context(), patch, ""))
	status = server.upd.upgradeStatus
	if status.Risk != "" || status.NewlyIncompatibleCount != 0 || status.PreviouslyIncompatibleCount != 1 || preflightBlocked(status.Checks) {
		t.Fatalf("historical incompatibility interrupted a patch: %+v", status)
	}
	server.upd.carryPreflightLocked(candidate)
	if cleared := server.upd.upgradeStatus; cleared.CandidateID != "" || len(cleared.AffectedClients) > 0 || cleared.PreviouslyIncompatibleCount != 0 {
		t.Fatalf("another selection inherited devices: %+v", cleared)
	}
}

func TestUpgradeClientCandidateInputIsAnonymous(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell candidate fixture")
	}
	server := newTestHub(t)
	store := newMeshStore()
	server.store = store
	device := db.DeviceToken{ID: "credential-sentinel", Role: roleFull, Name: "name-sentinel"}
	if err := store.CreateDeviceToken(t.Context(), device, "fixture"); err != nil {
		t.Fatal(err)
	}
	addTestClient(server, &client{device: device.ID, role: roleFull, meta: clientMeta{Platform: "ios-app", Version: "version-sentinel+4", ClientProtocol: proto.MinClientProtocol, MinHubProtocol: proto.Protocol}})
	program := filepath.Join(t.TempDir(), "candidate")
	const script = `#!/bin/sh
read -r request || :
case "$request" in *sentinel*) exit 1 ;; esac
case "$request" in *'"clients":[{"build":4,"protocol":2,"min_hub_protocol":1,"active":true}]'*) ;; *) exit 1 ;; esac
printf '%s\n' '{"format":1,"checks":[{"category":"client","code":"client_incompatible","severity":"blocking","next_step":"update_client"}]}'
`
	if err := os.WriteFile(program, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	candidate := &update.Published{Manifest: &update.Manifest{Protocol: proto.Protocol, HubPreflight: json.RawMessage(`{"format":1,"client":{"min_client_protocol":3}}`)}}
	result := server.upd.candidatePreflight(t.Context(), candidate, program)
	if result.Problem() != "" || len(result.Clients()) != 1 || result.Clients()[0].Name != device.Name || len(result.Checks()) != 1 || result.Checks()[0].Severity != proto.HubUpgradeSeverityBlocking {
		t.Fatalf("anonymous candidate check: %+v", result)
	}
}

func TestHubUpgradeHTTPWireFixture(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "spec", "fixtures", "hub-upgrade", "http.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Cases []struct {
			Name string     `json:"name"`
			HTTP updateView `json:"http"`
		} `json:"cases"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&fixture); err != nil || len(fixture.Cases) != 1 {
		t.Fatalf("HTTP upgrade fixture: %v", err)
	}
	view := fixture.Cases[0].HTTP
	status := view.Upgrade
	if !view.CanUpdate || status == nil || !status.Risk.Valid() || len(status.AffectedClients) != 2 {
		t.Fatalf("lost HTTP upgrade information: %+v", view)
	}
	public := publicUpgradeStatus(status)
	if public.Risk != proto.HubUpgradeRiskClientCompatWarning || public.NewlyIncompatibleCount != 1 || public.PreviouslyIncompatibleCount != 1 ||
		len(public.AffectedClients) != 0 || len(public.Checks) != 1 || public.Checks[0].NextStep != proto.HubUpgradeNextStepUpdateClient {
		t.Fatalf("wrong public projection: %+v", public)
	}
}
