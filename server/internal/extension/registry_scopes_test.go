package extension

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestMachineUsageRequiresSeparateConsent(t *testing.T) {
	const scope = "machines.usage.read"
	legacy := &Manifest{ID: "example", Version: "1.0.0", Permissions: Permissions{HubAPI: true}}
	installed := &Extension{Manifest: legacy, Full: legacy, Record: Record{Granted: legacy.Permissions, GrantedDigest: Digest(legacy)}}
	next := &Manifest{ID: legacy.ID, Version: "1.1.0", Permissions: Permissions{Hub: []string{scope}}}
	if legacy.Permissions.Covers(next.Permissions) || slices.Contains(EveryScope(), scope) || !MorePermissions(installed, next) {
		t.Fatal("legacy hub access must not cover machine usage")
	}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		title, ok := ScopeTitleIn(lang, scope)
		if !ok || title == "" || !slices.ContainsFunc(AddedIn(lang, legacy, next), func(line PermissionLine) bool {
			return line.Key == "hub" && strings.Contains(line.Detail, title)
		}) {
			t.Errorf("%s: missing machine usage consent", lang)
		}
	}
}

func TestActivityScopesRequireSeparateConsent(t *testing.T) {
	legacy := &Manifest{ID: "example", Version: "1.0.0", Permissions: Permissions{HubAPI: true}}
	installed := &Extension{Manifest: legacy, Full: legacy, Record: Record{Granted: legacy.Permissions, GrantedDigest: Digest(legacy)}}
	for _, selector := range wire.ActivityReadParamsSelectors {
		scope := ScopeActivityReadPrefix + string(selector)
		next := &Manifest{ID: "example", Version: "1.1.0", Permissions: Permissions{Hub: []string{scope}}}
		if !MorePermissions(installed, next) {
			t.Errorf("legacy grant carried %s on upgrade", scope)
		}
		for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
			title, ok := ScopeTitleIn(lang, scope)
			if !ok || title == "" || strings.Contains(title, "extension-permissions.") {
				t.Fatalf("%s: missing title for %s", lang, scope)
			}
			for _, lines := range [][]PermissionLine{ExplainIn(lang, next), AddedIn(lang, legacy, next)} {
				if !slices.ContainsFunc(lines, func(line PermissionLine) bool { return line.Key == "hub" && strings.Contains(line.Detail, title) }) {
					t.Errorf("%s: %s missing from consent", lang, scope)
				}
			}
		}
	}
}

func TestRegistryScopeAndSubscriberSnapshots(t *testing.T) {
	r := NewRegistry(t.TempDir(), nil, nil, 1)
	for _, tc := range []struct {
		id      string
		grant   Permissions
		enabled bool
		problem string
	}{
		{"read", Permissions{Hub: []string{ScopeKBRead}}, true, ""},
		{"write", Permissions{Hub: []string{ScopeKBWrite}}, true, ""},
		{"none", Permissions{}, true, ""},
		{"legacy", Permissions{HubAPI: true}, true, ""},
		{"disabled", Permissions{Hub: []string{ScopeKBRead}}, false, ""},
		{"broken", Permissions{Hub: []string{ScopeKBRead}}, true, "incompatible"},
	} {
		m := &Manifest{ID: tc.id, Version: "1.0.0", Permissions: Permissions{Hub: []string{ScopeKBRead, ScopeKBWrite}},
			Contributes: map[string]json.RawMessage{"events": json.RawMessage(`[{"id":"example","subscribe":["kb.changed","agent.finished"]}]`)}}
		if err := r.AddBuiltin(m, t.TempDir(), tc.enabled); err != nil {
			t.Fatal(err)
		}
		r.mu.Lock()
		r.extensions[tc.id].Record.Granted = tc.grant
		r.extensions[tc.id].Problem = tc.problem
		r.mu.Unlock()
	}
	for _, id := range []string{"missing", "none", "write", "disabled", "broken"} {
		if r.HubScopeAllowed(id, ScopeKBRead) {
			t.Fatalf("read scope granted to %s", id)
		}
	}
	if !r.HubScopeAllowed("read", ScopeKBRead) || r.HubScopeAllowed("read", ScopeKBWrite) || !r.HubScopeAllowed("legacy", ScopeKBWrite) {
		t.Fatal("scope isolation or legacy full grant")
	}
	if ids := r.EventSubscribers("kb.changed", []string{ScopeKBRead}); !reflect.DeepEqual(ids, []string{"legacy", "read"}) {
		t.Fatalf("KB subscribers: %v", ids)
	}
	if ids := r.EventSubscribers("agent.finished", nil); !reflect.DeepEqual(ids, []string{"legacy", "none", "read", "write"}) {
		t.Fatalf("ordinary subscribers: %v", ids)
	}
	if ids := r.EventSubscribers("unknown", nil); len(ids) != 0 {
		t.Fatalf("unknown topic subscribers: %v", ids)
	}
	ids := r.EventSubscribers("kb.changed", []string{ScopeKBRead})
	ids[0] = "changed snapshot"
	if ids := r.EventSubscribers("kb.changed", []string{ScopeKBRead}); ids[0] != "legacy" {
		t.Fatal("caller changed the registry's subscriber snapshot")
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := range 500 {
			if err := r.SetEnabled(context.Background(), "read", i%2 == 0, "test"); err != nil {
				t.Error(err)
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		for range 500 {
			r.HubScopeAllowed("read", ScopeKBRead)
			for _, id := range r.EventSubscribers("kb.changed", []string{ScopeKBRead}) {
				if id != "legacy" && id != "read" {
					t.Errorf("unexpected subscriber: %s", id)
				}
			}
		}
	}()
	wg.Wait()
}

func TestRegistrySnapshotKeepsProcessState(t *testing.T) {
	r := NewRegistry(t.TempDir(), nil, nil, 1)
	m := &Manifest{ID: "example", Version: "1.0.0", Permissions: Permissions{Hub: []string{ScopeKBRead}},
		Contributes: map[string]json.RawMessage{"events": json.RawMessage(`[{"id":"example","subscribe":["kb.changed"]}]`)}}
	if err := r.AddBuiltin(m, t.TempDir(), true); err != nil {
		t.Fatal(err)
	}
	snapshot := r.Snapshot("example")
	if snapshot == nil || r.Snapshot("missing") != nil {
		t.Fatal("snapshot lookup")
	}
	if err := r.SetContribution(context.Background(), "example", "events", "example", false, "test"); err != nil {
		t.Fatal(err)
	}
	if err := r.SetEnabled(context.Background(), "example", false, "test"); err != nil {
		t.Fatal(err)
	}
	if !snapshot.Record.Enabled || len(snapshot.Manifest.Topics()) != 1 || len(snapshot.Record.DisabledContributions) != 0 {
		t.Fatalf("the old process's snapshot changed: %+v", snapshot)
	}
	current := r.Snapshot("example")
	if current.Record.Enabled || len(current.Manifest.Topics()) != 0 || len(current.Record.DisabledContributions) != 1 {
		t.Fatalf("the current state was not updated: %+v", current)
	}
	snapshot.Record.Granted.Hub[0] = ScopeKBWrite
	if r.Snapshot("example").Record.Granted.Hub[0] != ScopeKBRead {
		t.Fatal("the snapshot shares the mutable permission slice")
	}
}

// A token of every scope leaves out scopes whose authority the owner must approve by name (agents.permission_mode,
// push.grading, assistant.start_defaults, decisions.raise, dispatch.guard and market.refresh_own); the install screen still lists each.
func TestEveryScopeLeavesOutThePermissionMode(t *testing.T) {
	every := EveryScope()
	excluded := []string{ScopeKBImportStatus, ScopeKBPutSpeakerTurns, ScopeKBReadRecordingAudio, ScopeKBAckRecordingAudio, ScopeKBRegenerateRecap, ScopeAgentsArchiveIdle, ScopeAgentsPermissionMode, ScopePushGrading, ScopeAssistantStartDefaults, ScopeDecisionsRaise, ScopeDispatchGuard, ScopeMachinesPair, ScopeMachinesExec, ScopeLaunchersRead, ScopeModelsCatalogRead, ScopeBrowserRun, ScopeMarketRefreshOwn, ScopeSpaces, ScopeTasksPlan, ScopeTasksSchedule, ScopeLarkMessagesRead, ScopeBotsFeishuHandoff, ScopeHealthArchiveRead, ScopeAssistantEntriesWrite, ScopeConversationsQuietWrite, ScopeStyleWrite, ScopeAppointmentsRead, ScopeAppointmentsManage, ScopeAppointmentsCall,
		ScopeMachineUsageRead, ScopeReviewRun, ScopeSpeechProvide, ScopeActivityOwnerActivity, ScopeActivityOwnerWords, ScopeActivityAgentConclusions, ScopeActivityOwnerAgentWords, ScopeActivityChatDays, ScopeActivityProjectActivity, ScopeActivityMeetingMinutes}
	for _, named := range excluded {
		if slices.Contains(every, named) || !slices.Contains(HubScopes, named) || InEveryScope(named) {
			t.Fatalf("every scope has %s: %v", named, every)
		}
	}
	if len(every) != len(HubScopes)-len(excluded) || !InEveryScope(ScopeAgentsControl) || !InEveryScope(ScopeAssistantDispatchPolicy) || !InEveryScope(ScopeBotsFeishuIdentity) {
		t.Fatalf("every scope: %v", every)
	}
	every[0] = "x"
	if HubScopes[0] == "x" {
		t.Fatal("EveryScope hands out HubScopes itself")
	}
}

// The legacy full-hub grant covers agents.control but not agents.permission_mode, which only a named grant gives.
func TestFullHubGrantLeavesOutThePermissionMode(t *testing.T) {
	r := NewRegistry(t.TempDir(), nil, nil, 1)
	for id, grant := range map[string]Permissions{
		"legacy":    {HubAPI: true},
		"named":     {Hub: []string{ScopeAgentsPermissionMode}},
		"grading":   {Hub: []string{ScopePushGrading}},
		"refresh":   {Hub: []string{ScopeMarketRefreshOwn}},
		"task-plan": {Hub: []string{ScopeTasksPlan}},
	} {
		m := &Manifest{ID: id, Version: "1.0.0", Permissions: grant,
			Contributes: map[string]json.RawMessage{"events": json.RawMessage(`[{"id":"example","subscribe":["agent.finished"]}]`)}}
		if err := r.AddBuiltin(m, t.TempDir(), true); err != nil {
			t.Fatal(err)
		}
		r.mu.Lock()
		r.extensions[id].Record.Granted = grant
		r.mu.Unlock()
	}
	if r.HubScopeAllowed("legacy", ScopeAgentsPermissionMode) || !r.HubScopeAllowed("legacy", ScopeAgentsControl) ||
		!r.HubScopeAllowed("named", ScopeAgentsPermissionMode) {
		t.Fatal("the full-hub grant and the permission mode")
	}
	if r.HubScopeAllowed("legacy", ScopeMarketRefreshOwn) || !r.HubScopeAllowed("refresh", ScopeMarketRefreshOwn) {
		t.Fatal("the full-hub grant and own-market refresh")
	}
	if r.HubScopeAllowed("legacy", ScopePushGrading) || !r.HubScopeAllowed("grading", ScopePushGrading) {
		t.Fatal("the full-hub grant and push grading")
	}
	if r.HubScopeAllowed("legacy", ScopeTasksPlan) || !r.HubScopeAllowed("task-plan", ScopeTasksPlan) || !r.HubScopeGranted("task-plan", ScopeTasksPlan) || r.HubScopeGranted("legacy", ScopeTasksPlan) {
		t.Fatal("the full-hub grant and tasks.plan")
	}
	if ids := r.EventSubscribers("agent.finished", []string{ScopeAgentsPermissionMode}); !reflect.DeepEqual(ids, []string{"named"}) {
		t.Fatalf("permission mode subscribers: %v", ids)
	}
	if ids := r.EventSubscribers("agent.finished", []string{ScopeAgentsControl}); !reflect.DeepEqual(ids, []string{"legacy"}) {
		t.Fatalf("agents.control subscribers: %v", ids)
	}
}

// An installed hub_api extension whose upgrade names agents.permission_mode asks the user again, and the upgrade lists it
// as added.
func TestUpgradeAddingThePermissionModeNeedsConsent(t *testing.T) {
	modeTitle, _ := ScopeTitleIn(i18n.Default, ScopeAgentsPermissionMode)
	installed := func(x *Manifest) *Extension {
		return &Extension{Record: Record{Granted: x.Permissions, GrantedDigest: Digest(x)}, Manifest: x, Full: x}
	}
	legacy := &Manifest{ID: "example", Version: "1.0.0", Permissions: Permissions{HubAPI: true}}
	for _, c := range []struct {
		what string
		from *Manifest
		to   Permissions
		more bool
	}{
		{"hub_api to hub_api", legacy, Permissions{HubAPI: true}, false},
		{"hub_api to a scope it already had", legacy, Permissions{HubAPI: true, Hub: []string{ScopeAgentsControl}}, false},
		{"hub_api to the permission mode", legacy, Permissions{HubAPI: true, Hub: []string{ScopeAgentsPermissionMode}}, true},
		{"hub_api to the permission mode alone", legacy, Permissions{Hub: []string{ScopeAgentsPermissionMode}}, true},
		{"the permission mode kept", &Manifest{ID: "example", Version: "1.0.0",
			Permissions: Permissions{Hub: []string{ScopeAgentsPermissionMode}}}, Permissions{Hub: []string{ScopeAgentsPermissionMode}}, false},
	} {
		to := &Manifest{ID: "example", Version: "1.1.0", Permissions: c.to}
		if got := MorePermissions(installed(c.from), to); got != c.more {
			t.Errorf("%s: MorePermissions = %v", c.what, got)
		}
		listed := slices.ContainsFunc(Added(c.from, to), func(l PermissionLine) bool {
			return l.Key == "hub" && strings.Contains(l.Detail, modeTitle)
		})
		if listed != c.more {
			t.Errorf("%s: the permission mode listed as added = %v: %+v", c.what, listed, Added(c.from, to))
		}
	}
}

// A legacy full-hub install does not silently gain the new market quota authority: its upgrade asks by name and the
// owner sees the new permission. Once named, keeping it needs no further consent.
func TestUpgradeAddingMarketRefreshOwnNeedsConsent(t *testing.T) {
	legacy := &Manifest{ID: "example", Version: "1.0.0", Permissions: Permissions{HubAPI: true}}
	installed := &Extension{Record: Record{Granted: legacy.Permissions, GrantedDigest: Digest(legacy)}, Manifest: legacy, Full: legacy}
	upgrade := &Manifest{ID: "example", Version: "1.1.0", Permissions: Permissions{Hub: []string{ScopeMarketRefreshOwn}}}
	if !MorePermissions(installed, upgrade) {
		t.Fatal("adding own-market refresh to a legacy full-hub grant needs consent")
	}
	title, _ := ScopeTitleIn(i18n.Default, ScopeMarketRefreshOwn)
	if !slices.ContainsFunc(Added(legacy, upgrade), func(l PermissionLine) bool {
		return l.Key == "hub" && strings.Contains(l.Detail, title)
	}) {
		t.Fatalf("own-market refresh is not listed as added: %+v", Added(legacy, upgrade))
	}
	current := &Manifest{ID: "example", Version: "1.0.0", Permissions: upgrade.Permissions}
	installed = &Extension{Record: Record{Granted: current.Permissions, GrantedDigest: Digest(current)}, Manifest: current, Full: current}
	if MorePermissions(installed, upgrade) {
		t.Fatal("keeping an explicitly granted own-market refresh needs no new consent")
	}
}

// A legacy full-hub install does not silently gain push.grading authority: upgrading to a manifest that names
// push.grading requires owner consent and lists the scope as added. Keeping an explicit grant needs no new consent.
func TestUpgradeAddingPushGradingNeedsConsent(t *testing.T) {
	legacy := &Manifest{ID: "example", Version: "1.0.0", Permissions: Permissions{HubAPI: true}}
	installed := &Extension{Record: Record{Granted: legacy.Permissions, GrantedDigest: Digest(legacy)}, Manifest: legacy, Full: legacy}
	upgrade := &Manifest{ID: "example", Version: "1.1.0", Permissions: Permissions{Hub: []string{ScopePushGrading}}}
	if !MorePermissions(installed, upgrade) {
		t.Fatal("adding push.grading to a legacy full-hub grant needs consent")
	}
	title, _ := ScopeTitleIn(i18n.Default, ScopePushGrading)
	if !slices.ContainsFunc(Added(legacy, upgrade), func(l PermissionLine) bool {
		return l.Key == "hub" && strings.Contains(l.Detail, title)
	}) {
		t.Fatalf("push.grading is not listed as added: %+v", Added(legacy, upgrade))
	}
	current := &Manifest{ID: "example", Version: "1.0.0", Permissions: upgrade.Permissions}
	installed = &Extension{Record: Record{Granted: current.Permissions, GrantedDigest: Digest(current)}, Manifest: current, Full: current}
	if MorePermissions(installed, upgrade) {
		t.Fatal("keeping an explicitly granted push.grading scope needs no new consent")
	}
}

// Parameterized device.relay:<channel> scopes are excluded from InEveryScope, never satisfied by legacy hub_api: true,
// isolated per channel, and require owner consent when added or changed on upgrade.
func TestDeviceRelayNamedChannelScopeIsolationAndConsent(t *testing.T) {
	chA := ScopeDeviceRelayPrefix + "alpha_1"
	chB := ScopeDeviceRelayPrefix + "beta-2"
	if InEveryScope(chA) || InEveryScope(ScopeDeviceRelayPrefix) {
		t.Fatal("device.relay:<channel> must never be in InEveryScope")
	}
	if _, ok := ScopeTitleIn(i18n.En, chA); !ok {
		t.Fatalf("ScopeTitleIn(%q) failed", chA)
	}
	if _, ok := ScopeTitleIn(i18n.En, ScopeDeviceRelayPrefix+"Bad"); ok {
		t.Fatal("invalid uppercase channel accepted by ScopeTitleIn")
	}

	r := NewRegistry(t.TempDir(), nil, nil, 1)
	for id, grant := range map[string]Permissions{
		"legacy": {HubAPI: true},
		"alpha":  {Hub: []string{chA}},
	} {
		m := &Manifest{ID: id, Version: "1.0.0", Permissions: grant}
		if err := r.AddBuiltin(m, t.TempDir(), true); err != nil {
			t.Fatal(err)
		}
		r.mu.Lock()
		r.extensions[id].Record.Granted = grant
		r.mu.Unlock()
	}
	if r.HubScopeAllowed("legacy", chA) || r.HubScopeGranted("legacy", chA) {
		t.Fatal("legacy hub_api must not satisfy device.relay:<channel>")
	}
	if !r.HubScopeGranted("alpha", chA) || r.HubScopeGranted("alpha", chB) {
		t.Fatal("channel grant must match exact channel only")
	}

	legacy := &Manifest{ID: "example", Version: "1.0.0", Permissions: Permissions{HubAPI: true}}
	installed := &Extension{Record: Record{Granted: legacy.Permissions, GrantedDigest: Digest(legacy)}, Manifest: legacy, Full: legacy}
	upgradeA := &Manifest{ID: "example", Version: "1.1.0", Permissions: Permissions{Hub: []string{chA}}}
	if !MorePermissions(installed, upgradeA) {
		t.Fatal("upgrading from legacy hub_api to device.relay:<channel> must require consent")
	}
	titleA, _ := ScopeTitleIn(i18n.Default, chA)
	if !slices.ContainsFunc(Added(legacy, upgradeA), func(l PermissionLine) bool {
		return l.Key == "hub" && strings.Contains(l.Detail, titleA)
	}) {
		t.Fatalf("device.relay:<channel> not listed as added: %+v", Added(legacy, upgradeA))
	}

	// Keeping channel A needs no consent; adding channel B needs consent.
	installedA := &Extension{Record: Record{Granted: upgradeA.Permissions, GrantedDigest: Digest(upgradeA)}, Manifest: upgradeA, Full: upgradeA}
	if MorePermissions(installedA, upgradeA) {
		t.Fatal("keeping explicitly granted device.relay channel should not ask again")
	}
	upgradeAB := &Manifest{ID: "example", Version: "1.2.0", Permissions: Permissions{Hub: []string{chA, chB}}}
	if !MorePermissions(installedA, upgradeAB) {
		t.Fatal("adding a second device.relay channel must require consent")
	}
}

// A setting the extensions the user granted a scope by name keep (the tone cards' internal_sources): an extension that
// holds the scope only through the legacy full-hub grant, a disabled or broken one, and a value that is no list of
// strings count for nothing; each string comes once, sorted.
func TestRegistryGrantedSettingStrings(t *testing.T) {
	r := NewRegistry(t.TempDir(), nil, nil, 1)
	write := Permissions{Hub: []string{ScopeStyleWrite}}
	for _, tc := range []struct {
		id              string
		grant           Permissions
		enabled         bool
		problem, config string
	}{
		{"cards", write, true, "", `{"internal_sources":["lark","larksync"],"months":3}`},
		{"other", write, true, "", `{"internal_sources":["mail","lark"]}`},
		{"reader", Permissions{Hub: []string{ScopeStyleRead}}, true, "", `{"internal_sources":["wechat"]}`},
		{"legacy", Permissions{HubAPI: true}, true, "", `{"internal_sources":["wechat"]}`},
		{"disabled", write, false, "", `{"internal_sources":["wechat"]}`},
		{"broken", write, true, "incompatible", `{"internal_sources":["wechat"]}`},
		{"wrong", write, true, "", `{"internal_sources":"wechat"}`},
		{"unset", write, true, "", ``},
	} {
		m := &Manifest{ID: tc.id, Version: "1.0.0", Permissions: Permissions{Hub: []string{ScopeStyleRead, ScopeStyleWrite}}}
		if err := r.AddBuiltin(m, t.TempDir(), tc.enabled); err != nil {
			t.Fatal(err)
		}
		r.mu.Lock()
		r.extensions[tc.id].Record.Granted, r.extensions[tc.id].Problem = tc.grant, tc.problem
		r.extensions[tc.id].Record.Config = json.RawMessage(tc.config)
		r.mu.Unlock()
	}
	if got := r.GrantedSettingStrings(ScopeStyleWrite, "internal_sources"); !slices.Equal(got, []string{"lark", "larksync", "mail"}) {
		t.Fatalf("internal sources: %q", got)
	}
	if got := r.GrantedSettingStrings(ScopeStyleWrite, "missing"); len(got) != 0 {
		t.Fatalf("a setting no extension has: %q", got)
	}
}
