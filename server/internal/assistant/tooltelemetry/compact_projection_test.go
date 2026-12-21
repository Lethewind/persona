package tooltelemetry

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/toolfold"
	"github.com/nwverse/persona/server/internal/toolschema"
)

func TestCompactUsageProjectsPinsAliasesAndReferenceBudgets(t *testing.T) {
	now := time.Now()
	tools := prompts.LocalizeWireTools(prompts.WireTools([]string{"ask_user", "task_plan", "agent_send"}, true), "en")
	tools = append(tools, proto.Tool{Name: "wide_tool", Description: strings.Repeat("a", 24_000)}, proto.Tool{Name: "secret_run"})
	visibility := &assistantwire.ToolVisibilityPolicies{Roles: map[assistantwire.ToolVisibilityRole]assistantwire.ToolVisibilityRule{
		assistantwire.ToolRoleMain: {Denylist: []string{"agent_send_advanced"}},
	}}
	base := NewCatalog(tools, nil, visibility, true, false, "exclude")
	catalog := base.WithMainSurface(nil, true, "", "en", nil)
	preferences := pins{}
	preferences.apply([]assistantwire.CapabilityPin{
		{Kind: assistantwire.CapabilityTool, Name: "task_dispatch", Scene: "main", Mode: assistantwire.CapabilityFolded},
		{Kind: assistantwire.CapabilityTool, Name: "task_plan", Scene: "main", Mode: assistantwire.CapabilityPinned},
		{Kind: assistantwire.CapabilityTool, Name: "ask_user", Scene: "main", Mode: assistantwire.CapabilityFolded},
		{Kind: assistantwire.CapabilityTool, Name: "wide_tool", Scene: "main", Mode: assistantwire.CapabilityPinned},
		{Kind: assistantwire.CapabilityTool, Name: "secret_run", Scene: "main", Mode: assistantwire.CapabilityPinned},
	})
	reply, scope, err := usageWindow("7d", "main", now)
	if err != nil {
		t.Fatal(err)
	}
	report := summarizeUsage(reply, scope, nil, catalog, preferences, nil, now)
	if report.BudgetProjection == nil || report.BudgetProjection.Source != assistantwire.CapabilityBudgetReference || report.RecommendedBudgetBytes != 20_000 || report.EagerContextBytes > 20_000 {
		t.Fatalf("reference projection is incomplete: %+v", report.BudgetProjection)
	}
	if profiles := report.BudgetProjection.Profiles; len(profiles) != 2 || profiles[0].DiscoveryBudgetBytes != 26_000 || profiles[1].DiscoveryBudgetBytes != 40_000 {
		t.Fatalf("reference profiles are incomplete: %+v", profiles)
	}
	entries := make(map[string]assistantwire.CapabilityUsageEntry)
	var eagerBytes int
	for _, tool := range toolschema.SOTAMetaDefinitions("en") {
		eagerBytes += weighted(tool)
	}
	for _, item := range report.Items {
		entries[item.Name] = item
		if item.EffectiveState == assistantwire.CapabilityStateEager {
			eagerBytes += item.SchemaBytes
		}
	}
	if eagerBytes != report.EagerContextBytes {
		t.Fatalf("report total %d does not match declarations and meta %d", report.EagerContextBytes, eagerBytes)
	}
	for _, tc := range []struct {
		name   string
		state  assistantwire.CapabilityLoadingState
		reason assistantwire.CapabilityLoadingReason
	}{
		{"ask_user", assistantwire.CapabilityStateEager, assistantwire.CapabilityLoadingRequired},
		{"task_dispatch", assistantwire.CapabilityStateFolded, assistantwire.CapabilityLoadingFolded},
		{"task_plan", assistantwire.CapabilityStateEager, assistantwire.CapabilityLoadingPinned},
		{"agent_send_advanced", assistantwire.CapabilityStateExcluded, assistantwire.CapabilityLoadingVisibility},
		{"wide_tool", assistantwire.CapabilityStateFolded, assistantwire.CapabilityLoadingBudget},
		{"secret_run", assistantwire.CapabilityStateFolded, assistantwire.CapabilityLoadingLocked},
	} {
		if row := entries[tc.name]; row.EffectiveState != tc.state || row.LoadingReason != tc.reason || row.SchemaBytes == 0 {
			t.Errorf("%s = %+v, want its typed declaration, %s/%s", tc.name, row, tc.state, tc.reason)
		}
	}
	if entries["task_dispatch"].DefaultState != assistantwire.CapabilityStateEager || entries["task_plan"].DefaultState != assistantwire.CapabilityStateFolded {
		t.Errorf("default state was influenced by manual preferences: %v", entries)
	}
	legacy := summarizeUsage(reply, scope, nil, base, nil, nil, now)
	encoded, err := json.Marshal(legacy)
	if err != nil || legacy.RecommendedBudgetBytes != toolfold.MainCoreBudget || strings.Contains(string(encoded), `"budget_projection"`) || strings.Contains(string(encoded), `"loading_reason"`) {
		t.Fatalf("legacy projection changed: %s (%v)", encoded, err)
	}
}

func TestCompactUsageUsesFreshOwnedSessionBudget(t *testing.T) {
	now := time.Now()
	tools := []proto.Tool{{Name: "ask_user"}, {Name: "task_plan"}}
	component := New("owner", func() Database { return nil }, t.Logf)
	client := &assistantwire.SOTAClientBudget{Client: assistantwire.CapabilityBudgetCodex, BudgetBytes: 3500}
	response := map[string]any{"tools": tools, "revision": "r1"}
	component.ApplyMainSurface(t.Context(), response, assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityOpen}, "active", "en", client, nil)
	if response["sota_surface"] != true || response["folding"] != true {
		t.Fatalf("compact discovery was not enabled: %v", response)
	}
	base := NewCatalog(tools, nil, &assistantwire.ToolVisibilityPolicies{}, true, false, "exclude")
	for _, tc := range []struct {
		session string
		source  assistantwire.CapabilityBudgetSource
		budget  int
	}{
		{"active", assistantwire.CapabilityBudgetSession, 3500},
		{"other", assistantwire.CapabilityBudgetReference, 20_000},
		{"", assistantwire.CapabilityBudgetReference, 20_000},
	} {
		projection := base.WithMainSurface(component, true, tc.session, "en", nil).projectSOTASurface(toolfold.SceneMain, nil, nil, now)
		if projection.budget.Source != tc.source || projection.state.BudgetBytes() != tc.budget {
			t.Errorf("%q source=%s budget=%d", tc.session, projection.budget.Source, projection.state.BudgetBytes())
		}
	}
	heartbeat := map[string]any{"unchanged": true, "revision": "r1"}
	client.Advertised = &assistantwire.SOTAClientAdvertisement{Session: "another", Revision: "r1", UsedBytes: 3200, PromotedCount: 1}
	component.ApplyMainSurface(t.Context(), heartbeat, assistantwire.ToolVisibilityDecision{}, "active", "en", client, nil)
	if component.budget.get("active", now).advertisement != nil {
		t.Fatal("an advertisement from another conversation was recorded")
	}
	client.Advertised.Session = "active"
	component.ApplyMainSurface(t.Context(), heartbeat, assistantwire.ToolVisibilityDecision{}, "active", "en", client, nil)
	profile := base.WithMainSurface(component, true, "active", "en", nil).projectSOTASurface(toolfold.SceneMain, nil, nil, now).budget.Profiles[0]
	if ad := profile.LastAdvertised; ad == nil || ad.UsedBytes != 3200 || ad.RemainingBytes != 300 || ad.PromotedCount != 1 {
		t.Fatalf("valid confirmed advertised totals were not projected: %+v", profile)
	}
	rolled := base.WithMainSurface(component, true, "active", "en", func(string) bool { return false }).projectSOTASurface(toolfold.SceneMain, nil, nil, now)
	if rolled.budget.Source != assistantwire.CapabilityBudgetSession || rolled.budget.Profiles[0].LastAdvertised != nil || rolled.state.BudgetBytes() != 3500 {
		t.Fatal("the new revision lost the recent client limit or reused its old advertisement")
	}
	component.ApplyMainSurface(t.Context(), map[string]any{"tools": tools, "revision": "r2"}, assistantwire.ToolVisibilityDecision{}, "active", "en", client, nil)
	if component.budget.get("active", now).advertisement != nil {
		t.Fatal("a stale list was reported against a changed catalog revision")
	}
	if stale := component.budget.get("active", now.Add(2*mainBudgetFreshness)); stale.session != "" {
		t.Fatal("a stale active observation escaped into the report")
	}
}

func TestCompactMainProjectionKeepsNegotiatedDispatchSchemaAfterRevisionChange(t *testing.T) {
	tools := prompts.WireTools([]string{"task_plan"}, true)
	visibility := assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityOpen}
	base := NewCatalog(tools, nil, &assistantwire.ToolVisibilityPolicies{}, true, false, "exclude")
	for _, tc := range []struct {
		name       string
		sceneAware bool
	}{
		{"original peer", false},
		{"scene-aware peer", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			component := New("owner", func() Database { return nil }, t.Logf)
			client := &assistantwire.SOTAClientBudget{Client: assistantwire.CapabilityBudgetCodex, BudgetBytes: 12_000,
				Advertised: &assistantwire.SOTAClientAdvertisement{Session: "main", Revision: "old", UsedBytes: 7000}}
			sampled := append([]proto.Tool{{Name: "old_catalog_only"}}, tools...)
			reply := map[string]any{"tools": sampled, "revision": "old"}
			if tc.sceneAware {
				component.ApplySOTASurface(t.Context(), toolfold.SceneMain, reply, visibility, "main", "en", client, nil)
			} else {
				component.ApplyMainSurface(t.Context(), reply, visibility, "main", "en", client, nil)
			}
			if component.budget.get("main", time.Now()).advertisement == nil {
				t.Fatal("fixture did not record the previous advertisement")
			}
			catalog := base.WithSOTASurface(component, true, "main", "en", func(string) bool { return false })
			now := time.Now()
			projection := catalog.projectSOTASurface(toolfold.SceneMain, nil, nil, now)
			if projection.budget.Source != assistantwire.CapabilityBudgetSession || projection.state.BudgetBytes() != client.BudgetBytes || projection.budget.Profiles[0].LastAdvertised != nil {
				t.Fatalf("fallback did not keep the negotiated limit and clear the old advertisement: %+v", projection.budget)
			}
			if _, found := projection.definitions["old_catalog_only"]; found {
				t.Fatal("fallback reused the old catalog")
			}
			inspection, found, err := catalog.inspectCompactTool(toolfold.DispatchTool, toolfold.SceneMain, nil, nil, now)
			if err != nil || !found || strings.Contains(inspection.InputSchema, `"todo_id"`) != tc.sceneAware {
				t.Fatalf("fallback exposed the wrong dispatch schema: %s (%v)", inspection.InputSchema, err)
			}
			if inspection.Breakdown.TotalBytes != projection.sizes[toolfold.DispatchTool] {
				t.Fatal("inspection and usage measured different dispatch schemas")
			}
		})
	}
}

func TestCompactAssistantProjectionUsesScenePolicies(t *testing.T) {
	now := time.Now()
	tools := prompts.WireTools([]string{"task_plan", "leader_progress", "agent_send"}, true)
	visibility := &assistantwire.ToolVisibilityPolicies{Roles: map[assistantwire.ToolVisibilityRole]assistantwire.ToolVisibilityRule{
		assistantwire.ToolRoleLeader: {Denylist: []string{toolfold.AdvancedSendTool}},
	}}
	component := New("owner", func() Database { return nil }, t.Logf)
	mainClient := &assistantwire.SOTAClientBudget{Client: assistantwire.CapabilityBudgetCodex, BudgetBytes: 12_000}
	leaderClient := &assistantwire.SOTAClientBudget{Client: assistantwire.CapabilityBudgetAntigravity, BudgetBytes: 26_000}
	for _, tc := range []struct {
		scene   toolfold.Scene
		session string
		client  *assistantwire.SOTAClientBudget
	}{
		{toolfold.SceneMain, "main-session", mainClient},
		{toolfold.SceneLeader, "leader-session", leaderClient},
	} {
		reply := map[string]any{"tools": tools, "revision": "r1"}
		component.ApplySOTASurface(t.Context(), tc.scene, reply, assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityOpen}, tc.session, "en", tc.client, nil)
		if reply["sota_surface"] != true || reply["sota_scene"] != tc.scene.Name() {
			t.Fatalf("discovery did not advertise compact %s: %v", tc.scene, reply)
		}
	}
	base := NewCatalog(tools, nil, visibility, true, false, "exclude")
	catalog := base.WithSOTASurface(component, true, "main-session", "en", nil)
	p := pins{
		{capabilityKey{assistantwire.CapabilityTool, toolfold.DispatchTool}, "main"}: assistantwire.CapabilityFolded,
	}
	for _, tc := range []struct {
		sceneName, loadingScene string
		source                  assistantwire.CapabilityBudgetSource
		budget                  int
		progress, dispatch      assistantwire.CapabilityLoadingState
		advanced                assistantwire.CapabilityVisibility
	}{
		{"main", "main", assistantwire.CapabilityBudgetSession, 12_000, assistantwire.CapabilityStateFolded, assistantwire.CapabilityStateFolded, assistantwire.CapabilityVisibilityAllowed},
		{"leader", "leader", assistantwire.CapabilityBudgetReference, toolfold.MainSOTABudget, assistantwire.CapabilityStateEager, assistantwire.CapabilityStateEager, assistantwire.CapabilityVisibilityDisabled},
	} {
		t.Run(tc.sceneName, func(t *testing.T) {
			window, scope, err := usageWindow("7d", tc.sceneName, now)
			if err != nil {
				t.Fatal(err)
			}
			report := summarizeUsage(window, scope, nil, catalog, p, nil, now)
			if report.LoadingScene != tc.loadingScene || report.BudgetProjection == nil || report.BudgetProjection.Source != tc.source || report.RecommendedBudgetBytes != tc.budget {
				t.Fatalf("wrong scene or budget: loading_scene=%s budget=%d projection=%+v", report.LoadingScene, report.RecommendedBudgetBytes, report.BudgetProjection)
			}
			entries := make(map[string]assistantwire.CapabilityUsageEntry, len(report.Items))
			for _, item := range report.Items {
				entries[item.Name] = item
			}
			if entries["leader_progress"].EffectiveState != tc.progress || entries[toolfold.DispatchTool].EffectiveState != tc.dispatch || entries[toolfold.AdvancedSendTool].Visibility != tc.advanced {
				t.Fatalf("scene rules were not applied: progress=%+v dispatch=%+v advanced=%+v", entries["leader_progress"], entries[toolfold.DispatchTool], entries[toolfold.AdvancedSendTool])
			}
			inspection, ok, err := catalog.inspectCompactTool(toolfold.DispatchTool, scope.scene, p, nil, now)
			if err != nil || !ok || inspection.LoadingScene != tc.loadingScene || inspection.EffectiveState != tc.dispatch || inspection.PinOverride != entries[toolfold.DispatchTool].PinOverride || inspection.Breakdown.TotalBytes != entries[toolfold.DispatchTool].SchemaBytes {
				t.Fatalf("inspection does not match %s usage: %+v (%v)", tc.loadingScene, inspection, err)
			}
		})
	}
	t.Run("all", func(t *testing.T) {
		window, scope, err := usageWindow("7d", "all", now)
		if err != nil {
			t.Fatal(err)
		}
		report := summarizeUsage(window, scope, nil, catalog, p, nil, now)
		if report.LoadingScene != "all" || report.BudgetProjection != nil || report.EagerContextBytes != 0 || report.RecommendedBudgetBytes != 0 {
			t.Fatalf("all-scenes report published a single-scene budget: %+v", report)
		}
		for _, item := range report.Items {
			if item.Kind == assistantwire.CapabilityTool &&
				(item.EffectiveState != assistantwire.CapabilityStateAggregate || item.DefaultState != assistantwire.CapabilityStateAggregate ||
					item.Recommendation != assistantwire.CapabilityRecommendNone || item.PinOverride != assistantwire.CapabilityPinDefault) {
				t.Fatalf("all-scenes item fabricated a single-scene policy: %+v", item)
			}
		}
	})
	for _, test := range []struct {
		name    string
		catalog Catalog
		scene   toolfold.Scene
	}{
		{"legacy rollback", catalog.WithSOTASurface(component, false, "main-session", "en", nil), toolfold.SceneLeader},
		{"load all", NewCatalog(tools, nil, visibility, true, true, "exclude").WithSOTASurface(component, true, "main-session", "en", nil), toolfold.SceneLeader},
		{"single scene", catalog.WithMainSurface(component, true, "main-session", "en", nil), toolfold.SceneLeader},
		{"ordinary", catalog, toolfold.SceneOrdinary},
	} {
		window, scope, err := usageWindow("7d", test.scene.Name(), now)
		if err != nil {
			t.Fatal(err)
		}
		if report := summarizeUsage(window, scope, nil, test.catalog, nil, nil, now); report.BudgetProjection != nil || report.RecommendedBudgetBytes != toolfold.SceneBudget(scope.scene) {
			t.Errorf("%s: legacy projection changed: %+v", test.name, report.BudgetProjection)
		}
	}
}

func TestCompactLeaderReportAttributesLegacyTaskAliases(t *testing.T) {
	now := time.Now()
	tools := prompts.WireTools([]string{"ask_user", "task_list", "task_get", "task_create", "task_update",
		"todo_list", "todo_get", "todo_create", "todo_update"}, true)
	component := New("owner", func() Database { return nil }, t.Logf)
	visibility := &assistantwire.ToolVisibilityPolicies{Roles: map[assistantwire.ToolVisibilityRole]assistantwire.ToolVisibilityRule{}}
	catalog := NewCatalog(tools, nil, visibility, true, false, "exclude").WithSOTASurface(component, true, "", "en", nil)
	rows := map[capabilityKey]dailyRow{
		{assistantwire.CapabilityTool, "todo_list"}:   {CallsTotal: 3, CallsDirect: 3},
		{assistantwire.CapabilityTool, "task_list"}:   {CallsTotal: 2, CallsDirect: 2},
		{assistantwire.CapabilityTool, "todo_get"}:    {CallsTotal: 1, CallsFolded: 1},
		{assistantwire.CapabilityTool, "task_create"}: {CallsTotal: 1, CallsDirect: 1},
	}
	preferences := pins{{capabilityKey{assistantwire.CapabilityTool, "todo_list"}, "leader"}: assistantwire.CapabilityFolded}
	window, scope, err := usageWindow("7d", "leader", now)
	if err != nil {
		t.Fatal(err)
	}
	report := summarizeUsage(window, scope, rows, catalog, preferences, nil, now)
	var list assistantwire.CapabilityUsageEntry
	for _, item := range report.Items {
		if item.Kind == assistantwire.CapabilityTool && toolfold.LegacyTaskTool(item.Name) {
			t.Fatalf("legacy alias %s leaked into the compact report", item.Name)
		}
		if item.Name == "task_list" {
			list = item
		}
	}
	if list.CallsTotal != 5 || list.CallsDirect != 5 || list.PinOverride != assistantwire.CapabilityFolded || list.SchemaBytes == 0 {
		t.Fatalf("legacy calls or pins were not attributed to task_list: %+v", list)
	}
	for _, item := range report.Items {
		if item.Kind == assistantwire.CapabilityTool && item.Name == "task_get" && item.CallsTotal != 1 {
			t.Fatalf("todo_get calls were not attributed to task_get: %+v", item)
		}
	}
}

func TestCompactDiscoveryUsesScenePinOverrides(t *testing.T) {
	store := testDatabase(t)
	component := New("owner", func() Database { return store }, t.Logf)
	_, err := component.savePins(t.Context(), false, []assistantwire.CapabilityPin{
		{Kind: assistantwire.CapabilityTool, Name: "task_plan", Scene: "*", Mode: assistantwire.CapabilityPinned},
		{Kind: assistantwire.CapabilityTool, Name: "task_plan", Scene: "leader", Mode: assistantwire.CapabilityFolded},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		scene     toolfold.Scene
		requested assistantwire.CapabilityPinMode
	}{
		{toolfold.SceneMain, assistantwire.CapabilityPinned},
		{toolfold.SceneLeader, assistantwire.CapabilityFolded},
	} {
		reply := map[string]any{"tools": prompts.WireTools([]string{"task_plan"}, true)}
		component.ApplySOTASurface(t.Context(), tc.scene, reply, assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityOpen}, "session", "en", nil, nil)
		loading, ok := reply["sota_loading"].([]assistantwire.SOTALoadingHint)
		if !ok || len(loading) != 1 || loading[0].Name != "task_plan" || loading[0].Requested != tc.requested {
			t.Errorf("%s: got loading hints %+v, want task_plan %s", tc.scene, loading, tc.requested)
		}
	}
}

func TestCompactDiscoveryUsesLegacyTaskPins(t *testing.T) {
	store := testDatabase(t)
	component := New("owner", func() Database { return store }, t.Logf)
	_, err := component.savePins(t.Context(), false, []assistantwire.CapabilityPin{
		{Kind: assistantwire.CapabilityTool, Name: "todo_create", Scene: "*", Mode: assistantwire.CapabilityFolded},
		{Kind: assistantwire.CapabilityTool, Name: "todo_update", Scene: "main", Mode: assistantwire.CapabilityPinned},
	})
	if err != nil {
		t.Fatal(err)
	}
	tools := prompts.WireTools([]string{"task_create", "task_update", "task_list", "task_get"}, true)
	for _, tc := range []struct {
		scene    toolfold.Scene
		requests map[string]assistantwire.CapabilityPinMode
	}{
		{toolfold.SceneMain, map[string]assistantwire.CapabilityPinMode{
			"task_create": assistantwire.CapabilityFolded, "task_update": assistantwire.CapabilityPinned,
		}},
		{toolfold.SceneLeader, map[string]assistantwire.CapabilityPinMode{
			"task_create": assistantwire.CapabilityFolded,
		}},
	} {
		reply := map[string]any{"tools": tools}
		component.ApplySOTASurface(t.Context(), tc.scene, reply, assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityOpen}, "session", "en", nil, nil)
		loading, ok := reply["sota_loading"].([]assistantwire.SOTALoadingHint)
		if !ok {
			t.Fatalf("%s: no loading hints for legacy task pins: %v", tc.scene, reply)
		}
		got := make(map[string]assistantwire.CapabilityPinMode, len(loading))
		for _, hint := range loading {
			if toolfold.LegacyTaskTool(hint.Name) {
				t.Fatalf("%s: discovery still advertises legacy %s", tc.scene, hint.Name)
			}
			got[hint.Name] = hint.Requested
		}
		for name, want := range tc.requests {
			if got[name] != want {
				t.Errorf("%s: %s requested %q, want %q (all hints: %v)", tc.scene, name, got[name], want, got)
			}
		}
	}
}

func TestInspectCompactToolUsesLegacyTaskPins(t *testing.T) {
	now := time.Now()
	tools := prompts.WireTools([]string{"task_create", "task_update", "task_list", "task_get"}, true)
	component := New("owner", func() Database { return nil }, t.Logf)
	catalog := NewCatalog(tools, nil, &assistantwire.ToolVisibilityPolicies{}, true, false, "exclude").WithSOTASurface(component, true, "", "en", nil)
	p := pins{
		{capabilityKey{assistantwire.CapabilityTool, "todo_create"}, "*"}:    assistantwire.CapabilityFolded,
		{capabilityKey{assistantwire.CapabilityTool, "todo_update"}, "main"}: assistantwire.CapabilityPinned,
	}
	for _, tc := range []struct {
		name, tool string
		state      assistantwire.CapabilityLoadingState
		pin        assistantwire.CapabilityPinMode
	}{
		{"legacy wildcard fold", "task_create", assistantwire.CapabilityStateFolded, assistantwire.CapabilityFolded},
		{"legacy scene pin", "task_update", assistantwire.CapabilityStateEager, assistantwire.CapabilityPinned},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok, err := catalog.inspectCompactTool(tc.tool, toolfold.SceneMain, p, nil, now)
			if err != nil || !ok {
				t.Fatalf("inspect %s: %v, found=%t", tc.tool, err, ok)
			}
			if got.PinOverride != tc.pin || got.EffectiveState != tc.state {
				t.Fatalf("%s inherited %s/%s, want %s/%s", tc.tool, got.PinOverride, got.EffectiveState, tc.pin, tc.state)
			}
		})
	}
	if got, _, err := catalog.inspectCompactTool("task_update", toolfold.SceneLeader, p, nil, now); err != nil || got.PinOverride != assistantwire.CapabilityPinDefault {
		t.Fatalf("a Main-only legacy pin leaked into Leader: %+v (%v)", got, err)
	}
}

func TestCompactUsageUsesDiscoveredDemandAfterRequiredCapacity(t *testing.T) {
	now := time.Now()
	tools := prompts.LocalizeWireTools(prompts.WireTools([]string{"ask_user", "agent_send"}, true), "en")
	catalog := NewCatalog(tools, nil, &assistantwire.ToolVisibilityPolicies{}, true, false, "exclude").WithMainSurface(nil, true, "", "en", nil)
	rows := map[capabilityKey]dailyRow{
		{assistantwire.CapabilityTool, toolfold.AdvancedSendTool}: {CallsTotal: 6, CallsDirect: 1, CallsDiscovered: 5},
	}
	reply, scope, err := usageWindow("7d", "main", now)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range summarizeUsage(reply, scope, rows, catalog, nil, nil, now).Items {
		switch row.Name {
		case toolfold.AdvancedSendTool:
			if row.Recommendation != assistantwire.CapabilityRecommendPin || row.CallsFolded != 0 || row.CallsDiscovered != 5 {
				t.Fatal("the advanced alias recommendation did not count native discovery")
			}
		case "ask_user":
			if row.Recommendation != assistantwire.CapabilityRecommendNone {
				t.Fatal("the report recommended folding a required tool")
			}
		}
	}
	locked := func() func(string) toolfold.Sensitivity {
		return func(name string) toolfold.Sensitivity {
			if name == "agent_send" {
				return toolfold.SensitivityHigh
			}
			return toolfold.SensitivityNormal
		}
	}
	change := assistantwire.CapabilityPin{Kind: assistantwire.CapabilityTool, Name: toolfold.AdvancedSendTool, Mode: assistantwire.CapabilityPinned, Scene: "main"}
	if code, err := validateEagerTools([]assistantwire.CapabilityPin{change}, locked, func() Catalog { return catalog }); code != "sensitive_tool_locked" || err == nil {
		t.Fatal("the advanced alias passed the parent's sensitive lock")
	}
}

func TestCompactPinAliasesAreScopedToAssistantSurfaces(t *testing.T) {
	tools := prompts.WireTools([]string{"task_plan"}, true)
	base := NewCatalog(tools, nil, &assistantwire.ToolVisibilityPolicies{}, true, false, "exclude")
	for _, tc := range []struct {
		name, scene      string
		compact, allowed bool
	}{
		{"main", "main", true, true},
		{"leader", "leader", true, true},
		{"all", "*", true, true},
		{"ordinary", "ordinary", true, false},
		{"compact main off", "main", false, false},
		{"compact leader off", "leader", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			change := assistantwire.CapabilityPin{Kind: assistantwire.CapabilityTool, Name: toolfold.DispatchTool, Mode: assistantwire.CapabilityPinned, Scene: tc.scene}
			catalog := func() Catalog { return base.WithSOTASurface(nil, tc.compact, "", "en", nil) }
			code, err := validateEagerTools([]assistantwire.CapabilityPin{change}, func() func(string) toolfold.Sensitivity { return nil }, catalog)
			if tc.allowed && err != nil || !tc.allowed && (err == nil || code != "capability_tool_unknown") {
				t.Fatalf("allowed=%t, validation=(%s,%v)", tc.allowed, code, err)
			}
		})
	}
}
