package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode"

	"github.com/nwverse/persona-extensions/pluginkit"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func serveSteam(t testing.TB, a *app, client *http.Client, now func() time.Time) exttest.Run {
	t.Helper()
	run := exttest.Serve(t, a.program(client, now))
	t.Cleanup(a.work.Close)
	return run
}

func TestManifestAndTranslations(t *testing.T) {
	if err := wire.ValidateJSON("Manifest", manifest); err != nil {
		t.Fatal(err)
	}
	if _, err := pluginkit.CheckManifest(manifest); err != nil {
		t.Fatal(err)
	}
	if err := pluginkit.CheckStandardSettings(manifest); err != nil {
		t.Fatal(err)
	}
	var m wire.Manifest
	if err := json.Unmarshal(manifest, &m); err != nil {
		t.Fatal(err)
	}
	const release = "0.3.43"
	if m.Version != release || version != release {
		t.Fatalf("manifest version = %q, runtime version = %q, want %q", m.Version, version, release)
	}
	if m.ID != extensionID || m.Engines == nil || m.Engines.PluginProtocol != 1 ||
		m.Icon != "" || len(m.Tags) != 0 || m.Permissions == nil ||
		!slices.Equal(m.Permissions.Network, []string{apiHost, storeHost, assetCDNHost, avatarCDNHost}) {
		t.Fatal("runtime manifest differs from the extension contract")
	}
	if m.Contributes == nil || len(m.Contributes.Connectors) != 1 || len(m.Contributes.UI) != 3 {
		t.Fatal("missing contribution declarations")
	}
	if sources := m.Contributes.MemorySources; len(sources) != 1 || sources[0].ID != memorySourceID || sources[0].Name == "" {
		t.Fatalf("invalid memory source contribution: %+v", sources)
	}
	c := m.Contributes.Connectors[0]
	if c.ID != extensionID || !slices.Equal(c.Capabilities, []string{"status", "tools", "actions", "events", "inbox", "fallback"}) ||
		!slices.Equal(c.ConfirmAlways, []string{workspaceApplyName}) ||
		!slices.Equal(c.Hosts, []string{storeHost, "steamcommunity.com"}) || !slices.Equal(c.AgentTools, []string{"steam_*"}) ||
		!slices.Equal(c.Kinds, []string{wishlistPriceKind, wishlistGiveawayKind, wishlistReleaseKind, wishlistDemoKind, wishlistRoundupKind}) ||
		!slices.Equal(m.ActivationEvents, []string{wire.ActivationEventOnStartup}) {
		t.Fatalf("connector %+v", c)
	}
	page, card, mahjong := m.Contributes.UI[0], m.Contributes.UI[1], m.Contributes.UI[2]
	if page.ID != extensionID || page.Placement != wire.PlacementNavPage || page.Icon != "play" ||
		page.Group == nil || page.Group.ID != "personal" || page.Group.Title != "个人" ||
		card.ID != summaryID || card.Placement != wire.PlacementOverviewCard || card.Opens != page.ID {
		t.Fatal("navigation and card declarations do not match")
	}
	if mahjong.ID != "mahjong-table" || mahjong.Title != "雀魂牌桌" || mahjong.Placement != wire.PlacementExtensionPage ||
		mahjong.Icon != "" || mahjong.Group != nil {
		t.Fatalf("invalid Mahjong subpage: %+v", mahjong)
	}
	if bundle := mahjong.WebBundle; !slices.Equal(mahjong.Clients, []string{"web"}) || mahjong.FallbackUI != page.ID ||
		bundle == nil || bundle.Tier != wire.WebBundleTierStatic || bundle.Entry != "index.html" || len(bundle.Files) == 0 {
		t.Fatalf("invalid Mahjong Web bundle: %+v", mahjong)
	}
	if m.Auth != nil || len(m.Secrets) != 1 || m.Secrets[0].Name != keyName || m.Secrets[0].Required {
		t.Fatal("Steam must declare only the optional Web API key")
	}
	var cfg struct {
		Required   []string                   `json:"required"`
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if json.Unmarshal(m.Configuration, &cfg) != nil || len(cfg.Required) != 0 {
		t.Fatal("configuration must allow startup without account settings")
	}
	if _, exists := cfg.Properties["auth_mode"]; exists {
		t.Fatal("configuration still declares a login mode")
	}
	var playerID struct {
		Type      string `json:"type"`
		MaxLength int    `json:"maxLength"`
	}
	if json.Unmarshal(cfg.Properties["steam_id"], &playerID) != nil || playerID.Type != "string" || playerID.MaxLength != 128 {
		t.Fatal("the Steam ID setting must accept profile URLs up to 128 characters")
	}
	var country struct {
		Type    string          `json:"type"`
		Enum    []string        `json:"enum"`
		Default json.RawMessage `json:"default"`
	}
	if json.Unmarshal(cfg.Properties["country_code"], &country) != nil || country.Type != "string" || country.Default != nil {
		t.Fatal("Store country must be an optional string without a default")
	}
	if len(country.Enum) == 0 || country.Enum[0] != "" || !slices.Equal(slices.Sorted(slices.Values(country.Enum[1:])), strings.Fields(isoCountries)) {
		t.Fatal("Store country must offer automatic selection and continue accepting saved ISO codes")
	}
	var triggers struct {
		Items struct {
			Enum []string `json:"enum"`
		} `json:"items"`
	}
	if json.Unmarshal(cfg.Properties["wishlist_event_triggers"], &triggers) != nil || len(triggers.Items.Enum) == 0 {
		t.Fatal("wishlist alert triggers must be an enum of string items")
	}
	if _, legacyPresent := cfg.Properties["wishlist_target_prices"]; legacyPresent {
		t.Fatal("wishlist_target_prices should be removed from global extension configuration")
	}

	for _, lang := range []string{"en", "zh-Hans"} {
		raw, err := os.ReadFile(filepath.Join("l10n", lang+".json"))
		if err != nil {
			t.Fatal(err)
		}
		var translation struct {
			Name          string
			Description   string
			Configuration map[string]struct {
				Title, Description string
				Choices            map[string]string
			}
			Secrets map[string]struct{ Title, Description string }
			UI      map[string]string
			Groups  map[string]string
		}
		if err := json.Unmarshal(raw, &translation); err != nil {
			t.Fatal(err)
		}
		if translation.Name == "" || translation.Description == "" || translation.UI[page.ID] == "" ||
			translation.UI[card.ID] == "" || translation.UI[mahjong.ID] == "" || translation.Groups[page.Group.ID] == "" {
			t.Errorf("incomplete %s manifest translations", lang)
		}
		if _, exists := translation.Configuration["auth_mode"]; exists {
			t.Errorf("%s translations still include a login mode", lang)
		}
		for _, key := range []string{"steam_id", "country_code", "friends_radar_enabled", "discovery_tools_enabled", "discovery_max_results", "cache_max_mb", pluginkit.TriageRulesSetting,
			"inbox_events_enabled", "inbox_max_events_per_day", "sale_roundup_enabled", "wishlist_event_triggers", "wishlist_discount_threshold"} {
			if f := translation.Configuration[key]; f.Title == "" || f.Description == "" {
				t.Errorf("missing %s translation for %s", lang, key)
			}
		}
		countries := translation.Configuration["country_code"].Choices
		if len(countries) != len(country.Enum) || countries[""] == "" {
			t.Errorf("%s must localize every Store country, including automatic selection", lang)
		}
		for _, code := range country.Enum[1:] {
			first, second, ok := strings.Cut(countries[code], " ("+code+" · ")
			if !ok || !strings.HasSuffix(second, ")") || !bilingualCountryLabel(first, second, lang == "zh-Hans") {
				t.Errorf("%s Store country %s must show both names and the ISO code", lang, code)
			}
		}
		alerts := translation.Configuration["wishlist_event_triggers"].Choices
		for _, trigger := range triggers.Items.Enum {
			if label := alerts[trigger]; label == "" || label == trigger {
				t.Errorf("missing %s label for the %s alert trigger", lang, trigger)
			}
		}
		if _, legacyPresent := translation.Configuration["wishlist_target_prices"]; legacyPresent {
			t.Errorf("%s translations still include removed wishlist_target_prices setting", lang)
		}
		if f := translation.Secrets[keyName]; f.Title == "" || f.Description == "" {
			t.Errorf("missing %s secret translation", lang)
		}
	}
}

func TestManifestSettingsLayout(t *testing.T) {
	var m struct {
		Engines       wire.Engines `json:"engines"`
		Configuration struct {
			Properties map[string]struct {
				Section json.RawMessage `json:"section"`
			} `json:"properties"`
		} `json:"configuration"`
		Secrets []struct {
			Name     string          `json:"name"`
			Required json.RawMessage `json:"required"`
		} `json:"secrets"`
	}
	if err := json.Unmarshal(manifest, &m); err != nil {
		t.Fatal(err)
	}
	if want := ">=202612130046"; m.Engines.Persona != want {
		t.Errorf("engines.persona = %q, want %q", m.Engines.Persona, want)
	}
	wantSections := map[string]string{
		"steam_id":                    "connection",
		"inbox_events_enabled":        "inbox",
		"sale_roundup_enabled":        "inbox",
		"wishlist_event_triggers":     "inbox",
		"wishlist_discount_threshold": "inbox",
		"inbox_max_events_per_day":    "inbox",
		"triage_rules":                "inbox",
		"friends_radar_enabled":       "",
		"patch_notes_summary_enabled": "",
		"memory_export_enabled":       "",
		"discovery_tools_enabled":     "",
		"country_code":                "advanced",
		"memory_export_dimensions":    "advanced",
		"memory_max_items":            "advanced",
		"discovery_max_results":       "advanced",
		"cache_max_mb":                "advanced",
	}
	properties := m.Configuration.Properties
	if len(properties) != len(wantSections) {
		t.Errorf("configuration has %d properties, want %d", len(properties), len(wantSections))
	}
	var raw struct {
		Configuration struct {
			Properties map[string]json.RawMessage
		}
	}
	var cacheLimit struct {
		Type                      string
		Default, Minimum, Maximum int
	}
	if json.Unmarshal(manifest, &raw) != nil ||
		json.Unmarshal(raw.Configuration.Properties["cache_max_mb"], &cacheLimit) != nil ||
		cacheLimit.Type != "integer" || cacheLimit.Default != 256 || cacheLimit.Minimum != 32 || cacheLimit.Maximum != 2048 {
		t.Fatalf("invalid cache size setting: %+v", cacheLimit)
	}
	generalCount := 0
	for name, want := range wantSections {
		property, ok := properties[name]
		if !ok {
			t.Errorf("missing configuration property %q", name)
			continue
		}
		if property.Section == nil {
			generalCount++
		}
		if want == "" {
			if property.Section != nil {
				t.Errorf("%s section = %s, want omitted for general settings", name, property.Section)
			}
			continue
		}
		var section string
		if err := json.Unmarshal(property.Section, &section); err != nil || section != want {
			t.Errorf("%s section = %q, want %q", name, section, want)
		}
	}
	if generalCount > 6 {
		t.Errorf("%d general settings exceed the six-field limit", generalCount)
	}
	if len(m.Secrets) != 1 || m.Secrets[0].Name != keyName {
		t.Fatalf("secrets = %+v, want only %s", m.Secrets, keyName)
	}
	if required := m.Secrets[0].Required; required != nil {
		t.Errorf("%s required = %s, want omitted to keep the key visible in Account & connection", keyName, required)
	}
}

func bilingualCountryLabel(first, second string, chineseFirst bool) bool {
	if !chineseFirst {
		first, second = second, first
	}
	return strings.ContainsFunc(first, func(r rune) bool { return unicode.Is(unicode.Han, r) }) &&
		strings.ContainsFunc(second, func(r rune) bool { return unicode.Is(unicode.Latin, r) })
}

func TestSetupAndProtocolConformance(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	t.Setenv("PERSONA_EXTENSION_DATA_DIR", t.TempDir())
	var runtime wire.Manifest
	if err := json.Unmarshal(manifest, &runtime); err != nil {
		t.Fatal(err)
	}
	// Core serves sealed Web pages itself. exttest.Check calls ui.render for every supplied UI item.
	runtime.Contributes.UI = slices.DeleteFunc(runtime.Contributes.UI, func(item wire.UIItem) bool {
		return item.WebBundle != nil
	})
	declarative, err := json.Marshal(runtime)
	if err != nil {
		t.Fatal(err)
	}
	exttest.Check(t, declarative, serveSteam(t, &app{}, f.http, time.Now), json.RawMessage(`{}`))
	if f.hit(playerPath) != 0 || f.hit(wishlistPath) != 0 {
		t.Fatal("an unconfigured account still triggered a request")
	}
}

func TestLegacyAuthModeIsIgnored(t *testing.T) {
	for _, mode := range []string{"qr", "web_api_key"} {
		t.Run(mode, func(t *testing.T) {
			f := newFakeSteam(t, time.Second)
			t.Setenv("PERSONA_EXTENSION_DATA_DIR", t.TempDir())
			h := exttest.StartWith(t, manifest, serveSteam(t, &app{}, f.http, time.Now), func(p *wire.InitializeParams) {
				p.Config = json.RawMessage(fmt.Sprintf(`{"auth_mode":%q,"steam_id":%q}`, mode, fixtureID))
				p.Secrets = map[string]string{keyName: f.key}
			})
			contains(t, toolAnswer(t, h, "steam_profile", "{}"), `"available":true`, `"owned_game_count":3`)
			var issue *ext.Error
			if err := h.Call("auth.status", ext.Empty{}, nil); !errors.As(err, &issue) || issue.Code != wire.ErrorCodeUnknownMethod {
				t.Fatalf("retired sign-in handler returned %v", err)
			}
		})
	}
}

func TestSteamToolFeatureGateMatrix(t *testing.T) {
	for _, tc := range []struct{ discovery, friends bool }{
		{false, false}, {false, true}, {true, false}, {true, true},
	} {
		t.Run(fmt.Sprintf("discovery=%t/friends=%t", tc.discovery, tc.friends), func(t *testing.T) {
			f := newFakeSteam(t, time.Second)
			dir := t.TempDir()
			requireStoreOK(t, NewBacklogStore(dir).Set(fixtureID, firstApp, BacklogEntry{Status: BacklogPlaying, Rating: 5}))
			settings := fmt.Sprintf(`"discovery_tools_enabled":%t,"friends_radar_enabled":%t,"inbox_events_enabled":false,"memory_export_enabled":false`, tc.discovery, tc.friends)
			h := startInboxTestHost(t, f, &app{}, time.Now, dir, "en", settings)
			h.Answer("model.complete", func(json.RawMessage) (any, error) {
				t.Error("listing tools or invoking gated features called a model")
				return nil, ext.Unsupported("The test hub has no model.")
			})

			assertEmptyMemory(t, memoryAnswer(t, h, 100, ""))
			p := wire.ConnectorParams{Contribution: extensionID}
			var list wire.ConnectorTools
			if err := h.Call("connector.tools.list", p, &list); err != nil {
				t.Fatal(err)
			}
			listed := make(map[string]bool, len(list.Tools))
			for _, tool := range list.Tools {
				if listed[tool.Name] {
					t.Fatalf("duplicate tool %s", tool.Name)
				}
				listed[tool.Name] = true
			}
			if !listed[wishlistDealsName] || !listed[playtimeRecapName] {
				t.Fatal("the on-demand wishlist deals and recap tools should always be listed")
			}
			for _, group := range []struct {
				names    []string
				enabled  bool
				disabled problem
			}{
				{[]string{storeTagsTool, storeSearchTool, gameDetailsTool}, tc.discovery, problemDiscoveryDisabled},
				{[]string{friendsRadarTool, coopOverlapTool}, tc.friends, problemFriendsDisabled},
			} {
				for _, name := range group.names {
					if listed[name] != group.enabled {
						t.Fatalf("%s listed = %t, want %t", name, listed[name], group.enabled)
					}
					if group.enabled {
						continue
					}
					var out wire.ConnectorCallResult
					err := h.Call("connector.tools.call", wire.ConnectorCallParams{
						Contribution: extensionID, Name: name, Args: json.RawMessage(`{}`),
					}, &out)
					var refusal *ext.Error
					if !errors.As(err, &refusal) || refusal.Code != string(group.disabled) || out.Text != "" {
						t.Fatalf("disabled %s returned %q and %v", name, out.Text, err)
					}
				}
			}
			skillPath := filepath.Join(dir, discoverySkillDir, discoverySkillID, "SKILL.md")
			_, skillErr := os.Stat(skillPath)
			if tc.discovery && skillErr != nil || !tc.discovery && !os.IsNotExist(skillErr) {
				t.Fatalf("discovery skill visibility should follow the setting, got %v", skillErr)
			}
			if got := collectWishlistInbox(t, h); len(got) != 0 || hasEvent(h, "connector.changed") {
				t.Fatal("disabled Inbox produced an event")
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if len(f.hits) != 0 {
				t.Fatalf("listing tools or calling disabled features contacted Steam: %v", f.hits)
			}
		})
	}
}

func startTestHost(t *testing.T, f *fakeSteam, id, country, dataDir string) *exttest.Host {
	t.Helper()
	t.Setenv("PERSONA_EXTENSION_DATA_DIR", dataDir)
	return exttest.StartWith(t, manifest, serveSteam(t, &app{}, f.http, time.Now), func(p *wire.InitializeParams) {
		p.Config = json.RawMessage(fmt.Sprintf(`{"steam_id":%q,"country_code":%q}`, id, country))
		p.Secrets = map[string]string{keyName: f.key}
		p.Hub.Locale = "en"
	})
}

func toolAnswer(t *testing.T, h *exttest.Host, name, args string) string {
	t.Helper()
	var result wire.ConnectorCallResult
	if err := h.Call("connector.tools.call", wire.ConnectorCallParams{
		Contribution: extensionID, Name: name, Args: json.RawMessage(args),
	}, &result); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if !json.Valid([]byte(result.Text)) {
		t.Fatalf("%s did not yield a JSON tool result", name)
	}
	return result.Text
}

func viewAnswer(t *testing.T, h *exttest.Host, p wire.UIParams) wire.View {
	t.Helper()
	var raw json.RawMessage
	if err := h.Call("ui.render", p, &raw); err != nil {
		t.Fatal(err)
	}
	if err := exttest.CheckView(raw, p.Placement == wire.PlacementOverviewCard); err != nil {
		t.Fatal(err)
	}
	var view wire.View
	if err := json.Unmarshal(raw, &view); err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(&view); err != nil {
		t.Fatal(err)
	}
	return view
}

func act(t *testing.T, h *exttest.Host, p wire.UIParams, v wire.View, action string, values map[string]string) wire.View {
	t.Helper()
	out := actionResult(t, h, p, v, action, values)
	if out.Push != nil {
		return pushedView(t, h, p, out)
	}
	if err := wire.CheckView(out.View); err != nil {
		t.Fatalf("after %s: %v", action, err)
	}
	return *out.View
}

func pushedView(t *testing.T, host *exttest.Host, nav wire.UIParams, result wire.ActionResult) wire.View {
	t.Helper()
	if result.Push == nil || result.Push.UI != "" || result.Push.State == "" || result.View != nil || result.Pop {
		t.Fatalf("expected a push without replacing the parent, got %+v", result)
	}
	nav.State = result.Push.State
	return viewAnswer(t, host, nav)
}

func popTo(t *testing.T, host *exttest.Host, nav wire.UIParams, child, parent wire.View) wire.View {
	t.Helper()
	result := actionResult(t, host, nav, child, "back", nil)
	if !result.Pop || result.Push != nil || result.View != nil {
		t.Fatalf("expected Back to pop one host page, got %+v", result)
	}
	nav.State = parent.State
	return viewAnswer(t, host, nav)
}

func contains(t *testing.T, haystack string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(haystack, want) {
			t.Errorf("missing %q in the response", want)
		}
	}
}

func assertHidden(t *testing.T, output string, privateValues ...string) {
	t.Helper()
	for _, value := range privateValues {
		if value != "" && strings.Contains(output, value) {
			t.Fatal("the response included a value that should have been withheld")
		}
	}
}

func TestProtocolTools(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	h := startTestHost(t, f, "https://www.steamcommunity.com/id/"+fixtureVanity+"/games?tab=all", "GB", "")
	var status wire.ConnectorStatus
	if err := h.Call("connector.status", wire.ConnectorParams{Contribution: extensionID}, &status); err != nil ||
		status.State != wire.ConnectorStateOk || status.Via != english.statusViaWebAPIKey ||
		f.hit(vanityPath) != 0 || f.hit(playerPath) != 0 {
		t.Fatalf("status must be readable without an upstream request: %+v, %v", status, err)
	}
	var list wire.ConnectorTools
	if err := h.Call("connector.tools.list", wire.ConnectorParams{Contribution: extensionID}, &list); err != nil {
		t.Fatal(err)
	}
	want := []string{"steam_profile", "steam_recent_games", "steam_library", "steam_achievements", "steam_wishlist",
		"steam_achievement_hunter", "steam_game_news", wishlistDealsName, playtimeRecapName, storageStatsName, workspaceReadName,
		"steam_backlog_summary", "steam_backlog_mark", "steam_tonight_pick", "steam_pick_game",
		"steam_topic_list", "steam_topic_get", "steam_topic_context", "steam_topic_upsert", "steam_topic_delete", "steam_mahjong_analyze",
		"steam_store_tags", "steam_store_search", "steam_game_details"}
	var names []string
	for _, tool := range list.Tools {
		names = append(names, tool.Name)
		if !json.Valid(tool.InputSchema) {
			t.Errorf("invalid schema for %s", tool.Name)
		}
	}
	if !slices.Equal(names, want) {
		t.Fatalf("Steam tools %v, want %v", names, want)
	}

	contains(t, toolAnswer(t, h, "steam_profile", "{}"), `"owned_game_count":3`, `"state":"online"`, `"playing":"Synthetic Adventure"`)
	if err := h.Call("connector.status", wire.ConnectorParams{Contribution: extensionID}, &status); err != nil ||
		status.Account != "Fixture Pilot" || status.LastSync.IsZero() {
		t.Fatalf("status did not report the last known account: %+v, %v", status, err)
	}
	contains(t, toolAnswer(t, h, "steam_recent_games", `{"offset":1,"limit":1}`), `"playtime_2weeks":130`, `"playtime_forever":600`, `"Zeta Rally"`)
	contains(t, toolAnswer(t, h, "steam_library", `{"limit":1,"sort":"playtime"}`), `"next_offset":1`, `"Alpha Café"`, `"owned_game_count":3`)
	contains(t, toolAnswer(t, h, "steam_library", `{"limit":1,"offset":1,"sort":"name"}`), `"next_offset":2`, `"Synthetic Adventure"`)
	contains(t, toolAnswer(t, h, "steam_library", `{"query":"cAfÉ"}`), `"matched_count":1`, `"Alpha Café"`)
	contains(t, toolAnswer(t, h, "steam_library", `{"query":"no matching title"}`), `"matched_count":0`, `"games":[]`)
	contains(t, toolAnswer(t, h, "steam_achievements", fmt.Sprintf(`{"appid":%d}`, firstApp)), `"total":3`, `"unlocked":2`)
	contains(t, toolAnswer(t, h, "steam_wishlist", `{"limit":1}`), `"country_code":"GB"`, `"discounted_count":1`, `"discount_percent":40`, `"currency":"GBP"`, `"final_formatted":"£3.99"`)
	for _, tc := range []struct{ name, args string }{
		{"steam_profile", `{"steam_id":"another_account"}`},
		{"steam_library", `{"sort":"currency"}`},
		{"steam_library", `{"play_status":"queued"}`},
		{"steam_library", `{"limit":51}`},
		{"steam_recent_games", `{"offset":-1}`},
		{"steam_wishlist", `{"country_code":"JP"}`},
		{"steam_achievements", `{"appid":0}`},
		{"steam_achievements", `{"appid":4294967296}`},
		{achievementHunterName, fmt.Sprintf(`{"appid":%d,"limit":51}`, firstApp)},
		{gameNewsName, `{"appid":0}`},
		{gameNewsName, `{"limit":21}`},
		{gameNewsName, `{"games_limit":6}`},
		{gameNewsName, `{"summary_enabled":true}`},
		{wishlistDealsName, `{"limit":51}`},
		{wishlistDealsName, `{"steam_id":"another_account"}`},
	} {
		var e *ext.Error
		err := h.Call("connector.tools.call", wire.ConnectorCallParams{Contribution: extensionID, Name: tc.name, Args: json.RawMessage(tc.args)}, nil)
		if !errors.As(err, &e) || e.Code != "invalid" {
			t.Errorf("%s accepted invalid arguments: %v", tc.name, err)
		}
	}
	var actions wire.ConnectorTools
	if err := h.Call("connector.actions.list", wire.ConnectorParams{Contribution: extensionID}, &actions); err != nil || len(actions.Tools) != 1 ||
		actions.Tools[0].Name != workspaceApplyName || !json.Valid(actions.Tools[0].InputSchema) || slices.Contains(names, workspaceApplyName) {
		t.Fatalf("unexpected Steam write surface: %+v, %v", actions, err)
	}
}

func TestConnectorStatusViaModes(t *testing.T) {
	cases := []struct {
		name    string
		steamID string
		apiKey  string
		locale  string
		wantVia string
	}{
		{
			name:    "unconfigured zh-Hans",
			locale:  "zh-Hans",
			wantVia: "公开商店调研（未配置账号）",
		},
		{
			name:    "unconfigured en",
			locale:  "en",
			wantVia: "Public Store research (account not configured)",
		},
		{
			name:    "vanity without key zh-Hans",
			steamID: "https://steamcommunity.com/id/" + fixtureVanity,
			locale:  "zh-Hans",
			wantVia: "公开商店调研（未配置账号）",
		},
		{
			name:    "invalid steam id en",
			steamID: "https://example.com/id/invalid",
			locale:  "en-US",
			wantVia: "Public Store research (account not configured)",
		},
		{
			name:    "public no key zh-Hans",
			steamID: fixtureID,
			locale:  "zh-Hans",
			wantVia: "公开只读（无登录会话 · 愿望单与调研）",
		},
		{
			name:    "public no key en",
			steamID: "https://steamcommunity.com/profiles/" + fixtureID + "/",
			locale:  "en",
			wantVia: "Public read-only (no sign-in session · wishlist & research)",
		},
		{
			name:    "web api key zh-Hans",
			steamID: fixtureID,
			apiKey:  "synthetic-key",
			locale:  "zh-Hans",
			wantVia: "Web API 密钥（只读 · 无登录会话）",
		},
		{
			name:    "web api key en",
			steamID: fixtureVanity,
			apiKey:  "synthetic-key",
			locale:  "en",
			wantVia: "Web API key (read-only · no sign-in session)",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeSteam(t, time.Second)
			t.Setenv("PERSONA_EXTENSION_DATA_DIR", t.TempDir())
			h := exttest.StartWith(t, manifest, serveSteam(t, &app{}, f.http, time.Now), func(p *wire.InitializeParams) {
				p.Config = json.RawMessage(fmt.Sprintf(`{"steam_id":%q}`, tc.steamID))
				if tc.apiKey != "" {
					p.Secrets = map[string]string{keyName: tc.apiKey}
				}
				p.Hub.Locale = tc.locale
			})
			var status wire.ConnectorStatus
			if err := h.Call("connector.status", wire.ConnectorParams{Contribution: extensionID}, &status); err != nil {
				t.Fatalf("connector.status failed: %v", err)
			}
			if status.State != wire.ConnectorStateOk {
				t.Fatalf("status.State = %q, want %q", status.State, wire.ConnectorStateOk)
			}
			if status.Via != tc.wantVia {
				t.Fatalf("status.Via = %q, want %q", status.Via, tc.wantVia)
			}
			if steamRequests(f) != 0 {
				t.Fatalf("connector.status made %d upstream requests", steamRequests(f))
			}
		})
	}
}

func TestLibraryPlayHistory(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	f.reply(ownedPath, http.StatusOK, `{"response":{"game_count":7,"games":[
		{"appid":5,"name":"Older","playtime_forever":200,"rtime_last_played":1735689600},
		{"appid":4,"name":"Later Time","playtime_forever":10,"rtime_last_played":1735776000},
		{"appid":3,"name":"Same Name","playtime_forever":20,"rtime_last_played":1735776000},
		{"appid":2,"name":"same name","playtime_forever":20,"rtime_last_played":1735776000},
		{"appid":1,"name":"First Name","playtime_forever":20,"rtime_last_played":1735776000},
		{"appid":6,"name":"Unplayed","playtime_forever":0,"rtime_last_played":1735862400},
		{"appid":7,"name":"Unknown Last Play","playtime_forever":100,"rtime_last_played":0}]}}`)
	h := startTestHost(t, f, fixtureID, "", t.TempDir())
	read := func(args string, wantIDs ...uint32) []json.RawMessage {
		t.Helper()
		var out struct {
			Games []json.RawMessage `json:"games"`
		}
		if err := json.Unmarshal([]byte(toolAnswer(t, h, "steam_library", args)), &out); err != nil {
			t.Fatal(err)
		}
		var ids []uint32
		for _, row := range out.Games {
			var g struct {
				AppID uint32 `json:"appid"`
			}
			if err := json.Unmarshal(row, &g); err != nil {
				t.Fatal(err)
			}
			ids = append(ids, g.AppID)
		}
		if !slices.Equal(ids, wantIDs) {
			t.Fatalf("%s returned AppIDs %v, want %v", args, ids, wantIDs)
		}
		return out.Games
	}
	read(`{}`, 5, 7, 1, 2, 3, 4, 6)
	played := read(`{"sort":"last_played","play_status":"played"}`, 1, 2, 3, 4, 5, 7)
	contains(t, string(played[0]), `"last_played_at":"2025-01-02T00:00:00Z"`)
	assertHidden(t, string(played[len(played)-1]), "last_played_at")
	read(`{"play_status":"unplayed"}`, 6)
	read(`{"sort":"last_played","play_status":"all","offset":1,"limit":2}`, 1, 2)
	read(`{"play_status":"played","query":"UNPLAYED"}`)
	if steamRequests(f) != 2 || f.hit(ownedPath) != 1 || f.hit(playerPath) != 1 {
		t.Fatal("library queries must reuse the owned games read without extra Steam requests")
	}
}

func TestDeclarativeViews(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	dir := t.TempDir()
	h := startTestHost(t, f, fixtureID, "", dir)
	nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: "en-US"}
	card := wire.UIParams{Contribution: summaryID, Size: wire.SizeCompact, Placement: wire.PlacementOverviewCard, UIVersion: 12, Locale: "zh-Hans-CN"}
	v := viewAnswer(t, h, nav)
	raw, _ := json.Marshal(v)
	contains(t, string(raw), "Playing Synthetic Adventure", "2 h 10 min", "Fixture Pilot", "-40%", "$3.99")
	recentSec := findSectionByKey(v, "today-recent")
	if v.Layout != wire.LayoutColumns ||
		v.Tabs == nil || len(v.Tabs.Items) != 4 || v.Tabs.Value != tabOverview ||
		v.Sections[0].Items[0].Type != wire.ComponentHeader || v.Sections[0].Items[0].Avatar == nil ||
		v.Sections[0].Items[1].Stats[1].Value != "3" ||
		findSectionByKey(v, "today-deals") == nil ||
		recentSec == nil || recentSec.Items[0].Type != wire.ComponentGrid || len(recentSec.Items[0].Tiles) != 2 {
		t.Fatal("overview tab is missing columns layout, workspace tabs, profile stats, deals spotlight, or recent gallery")
	}
	if _, err := os.Stat(filepath.Join(dir, "steam-cache-v1", "profile.json")); err != nil {
		t.Fatalf("configured environment did not receive the persistent cache: %v", err)
	}
	// Switch to Library tab for search, sort, and backlog summary.
	libView := act(t, h, nav, v, tabAction, map[string]string{tabField: tabLibrary})
	if len(libView.Sections) != 3 || libView.Sections[1].Title != english.backlog.title || libView.Search == nil || libView.Filter == nil {
		t.Fatal("library tab is missing backlog summary, search, or sort control")
	}
	libView = act(t, h, nav, libView, libView.Search.Action.ID, map[string]string{"q": "rally"})
	libraryRows := componentRows(libView.Sections[0])
	if len(libraryRows) != 1 || libraryRows[0].Title != "Zeta Rally" || libraryRows[0].Thumbnail == nil || libraryRows[0].Thumbnail.Aspect != wire.ThumbnailAspectWide {
		t.Fatalf("library search did not filter the displayed games with wide thumbnails: %+v", libraryRows)
	}
	libView = act(t, h, nav, libView, libView.Filter.Action.ID, map[string]string{"q": "", "order": sortName})
	libraryRows = componentRows(libView.Sections[0])
	if libView.Filter.Value != sortName || len(libraryRows) < 2 || libraryRows[0].Title != "Alpha Café" {
		t.Fatal("library name sort was not applied")
	}
	fromLibrary := act(t, h, nav, libView, libraryRows[1].Action.ID, nil)
	fromRecent := act(t, h, nav, v, recentSec.Items[0].Tiles[0].Action.ID, nil)
	for idx, detail := range []wire.View{fromLibrary, fromRecent} {
		side := findSectionByKey(detail, "game-side-info")
		if detail.Layout != wire.LayoutSplit || len(detail.Sections) != 5 ||
			detail.Sections[0].Items[0].Type != wire.ComponentHeader ||
			side == nil || side.Pane != wire.PaneSide || len(side.Items) == 0 ||
			side.Items[0].Type != wire.ComponentImage || side.Items[0].Src == nil {
			t.Fatalf("game detail[%d] missing split layout, header, or compact side cover (got %d sections)", idx, len(detail.Sections))
		}
		raw, _ := json.Marshal(detail)
		contains(t, string(raw), "Synthetic Adventure", "2 of 3 unlocked", storeLink(firstApp))
		back := popTo(t, h, nav, detail, []wire.View{libView, v}[idx])
		if idx == 0 && (back.Filter == nil || back.Filter.Value != sortName) {
			t.Fatal("back lost the library state")
		}
	}
	summary := viewAnswer(t, h, card)
	if summary.Sections[0].Items[0].Type != wire.ComponentRow || summary.Sections[0].Items[0].Avatar == nil {
		t.Fatal("overview card is missing the player identity row with avatar")
	}
	raw, _ = json.Marshal(summary)
	contains(t, string(raw), "游戏中", "近两周", "2 小时 10 分钟", "愿望单打折", `"value":"1"`)

	// Warm the page's locale before testing a failed refresh of that snapshot.
	viewAnswer(t, h, nav)
	beforeRefresh := map[string]int{}
	for _, path := range []string{playerPath, ownedPath, recentPath, wishlistPath, storeBrowsePath} {
		beforeRefresh[path] = f.dataHit(path)
	}
	f.reply(storeBrowsePath, 429, f.key)
	v = act(t, h, nav, v, "refresh", nil)
	raw, _ = json.Marshal(v)
	contains(t, string(raw), "Showing cached data.", "rate limiting")
	if strings.Contains(string(raw), f.key) {
		t.Fatal("refresh reflected a secret from an upstream error")
	}
	for path, before := range beforeRefresh {
		if after := f.dataHit(path); after != before+1 {
			t.Errorf("%s was not explicitly refreshed: got %d data requests, want exactly %d", path, after-before, 1)
		}
	}
	v = act(t, h, nav, libView, "search", map[string]string{"q": f.key})
	raw, _ = json.Marshal(v)
	if strings.Contains(string(raw), f.key) {
		t.Fatal("search reflected the credential")
	}
}

func componentRows(sec wire.Section) []wire.Component {
	var rows []wire.Component
	for _, item := range sec.Items {
		if item.Type == wire.ComponentRow {
			rows = append(rows, item)
		}
	}
	return rows
}

func TestWishlistRowShowsOnlyPositiveDiscount(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	h := startTestHost(t, f, fixtureID, "", "")
	for _, tc := range []struct{ locale, discount string }{
		{"en-US", "-40%"},
		{"zh-Hans", "-40%"},
	} {
		t.Run(tc.locale, func(t *testing.T) {
			nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: tc.locale}
			v := viewAnswer(t, h, nav)
			v = act(t, h, nav, v, tabAction, map[string]string{tabField: tabWishlist})
			rows := componentRows(v.Sections[len(v.Sections)-1])
			if sale := rows[0]; sale.Value != "$3.99" || sale.Badge == nil || sale.Badge.Text != tc.discount || sale.Badge.Tone != wire.TonePositive ||
				sale.Thumbnail == nil || sale.Thumbnail.Aspect != wire.ThumbnailAspectWide {
				t.Errorf("sale row should show the price, green discount badge and wide thumbnail, got %q, %+v, %+v", sale.Value, sale.Badge, sale.Thumbnail)
			}
			if full := rows[1]; full.Value != "$6.99" || full.Subtitle != "" || full.Badge != nil {
				t.Errorf("full-price row should show only the price, got %q, subtitle %q, and badge %+v", full.Value, full.Subtitle, full.Badge)
			}
		})
	}
}

func TestWishlistNamesFollowLocaleAndCacheScope(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	seedWishlistIDs(t, f, []wishItem{{AppID: firstApp}})
	var lookups atomic.Int32
	f.handle(storeBrowsePath, func(w http.ResponseWriter, r *http.Request) {
		if isArtworkLookup(r) {
			_, _ = fmt.Fprint(w, `{"response":{"store_items":[]}}`)
			return
		}
		lookups.Add(1)
		var query struct {
			Context struct {
				Language    string `json:"language"`
				CountryCode string `json:"country_code"`
			} `json:"context"`
		}
		if err := json.Unmarshal([]byte(r.URL.Query().Get("input_json")), &query); err != nil || query.Context.CountryCode != "GB" {
			t.Error("expected a StoreBrowse request for GB")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var name string
		switch query.Context.Language {
		case "english":
			name = "Fixture Adventure"
		case "schinese":
			name = "示例冒险"
		default:
			t.Errorf("unexpected StoreBrowse language %q", query.Context.Language)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = fmt.Fprintf(w, `{"response":{"store_items":[{"appid":%d,"name":%q,"success":1}]}}`, firstApp, name)
	})
	dir := t.TempDir()
	h := startTestHost(t, f, fixtureID, "GB", dir)
	contains(t, toolAnswer(t, h, "steam_wishlist", `{"limit":1}`), "Fixture Adventure")
	firstTitle := func(h *exttest.Host, locale string) string {
		t.Helper()
		v := viewAnswer(t, h, wire.UIParams{
			Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: locale,
			State: ext.EncodeState(pageState{Tab: tabWishlist}),
		})
		wishSec := v.Sections[len(v.Sections)-1]
		if rows := componentRows(wishSec); len(rows) > 0 {
			return rows[0].Title
		}
		return wishSec.Items[0].Title
	}
	if title := firstTitle(h, "ja-JP"); title != "Fixture Adventure" || lookups.Load() != 1 {
		t.Fatalf("non-Chinese locale should reuse the English snapshot, got %q after %d requests", title, lookups.Load())
	}
	if title := firstTitle(h, "zh-Hans"); title != "示例冒险" || lookups.Load() != 2 {
		t.Fatalf("Chinese locale should fetch a localized snapshot, got %q after %d requests", title, lookups.Load())
	}
	h = startTestHost(t, f, fixtureID, "GB", dir)
	if title := firstTitle(h, "zh_CN"); title != "示例冒险" || lookups.Load() != 2 {
		t.Fatalf("Chinese locale variants should reuse the persisted snapshot, got %q after %d requests", title, lookups.Load())
	}
	contains(t, toolAnswer(t, h, "steam_wishlist", `{"limit":1}`), "Fixture Adventure")
	if hits := lookups.Load(); hits != 3 {
		t.Fatalf("switching back to English should read the English name, got %d requests", hits)
	}
	f.reply(wishlistPath, http.StatusForbidden, "hidden")
	if title := firstTitle(h, "zh-Hans"); title != chinese.message(problemWishlist, false) {
		t.Fatalf("Chinese wishlist should report the privacy change, got %q", title)
	}
	contains(t, toolAnswer(t, h, "steam_wishlist", `{"limit":1}`), `"available":false`, `"wishlist_unavailable"`)
}

func TestHiddenAndPartialReads(t *testing.T) {
	t.Run("invalid API key", func(t *testing.T) {
		f := newFakeSteam(t, time.Second)
		f.reply(playerPath, http.StatusForbidden, "forbidden")
		h := startTestHost(t, f, fixtureID, "", t.TempDir())
		contains(t, toolAnswer(t, h, "steam_profile", "{}"), `"available":false`, `"code":"api_key_rejected"`)
		nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12}
		raw, _ := json.Marshal(viewAnswer(t, h, nav))
		contains(t, string(raw), english.message(problemKey, false))
		assertHidden(t, string(raw), f.key)
		if f.hit(ownedPath) != 0 || f.hit(recentPath) != 0 {
			t.Fatal("a rejected key triggered downstream library or recent game reads")
		}
	})

	t.Run("private profile", func(t *testing.T) {
		f := newFakeSteam(t, time.Second)
		f.reply(playerPath, 200, fmt.Sprintf(`{"response":{"players":[{"steamid":%q,"personaname":"Fixture Pilot","communityvisibilitystate":1,"gameextrainfo":"Hidden Game"}]}}`, fixtureID))
		h := startTestHost(t, f, fixtureID, "", "")
		contains(t, toolAnswer(t, h, "steam_profile", "{}"), `"public":false`, `"private_profile"`)
		for _, tool := range []string{"steam_library", "steam_recent_games", "steam_wishlist"} {
			contains(t, toolAnswer(t, h, tool, "{}"), `"available":false`, `"private_profile"`)
		}
		v := viewAnswer(t, h, wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12})
		raw, _ := json.Marshal(v)
		if strings.Contains(string(raw), "Hidden Game") || f.hit(ownedPath) != 0 || f.hit(wishlistPath) != 0 {
			t.Fatal("private profile exposed gameplay or fetched additional data")
		}
	})

	t.Run("game details and wishlist hidden separately", func(t *testing.T) {
		f := newFakeSteam(t, time.Second)
		f.reply(ownedPath, 200, `{"response":{}}`)
		f.reply(wishlistPath, 200, `{"response":{}}`)
		f.reply(achievementsPath, http.StatusForbidden, "hidden")
		h := startTestHost(t, f, fixtureID, "", "")
		contains(t, toolAnswer(t, h, "steam_library", "{}"), `"available":false`, `"game_details_unavailable"`)
		contains(t, toolAnswer(t, h, "steam_wishlist", "{}"), `"available":false`, `"wishlist_unavailable"`)
		contains(t, toolAnswer(t, h, "steam_recent_games", "{}"), `"available":true`, `"playtime_2weeks":130`)
		contains(t, toolAnswer(t, h, "steam_achievements", fmt.Sprintf(`{"appid":%d}`, firstApp)), `"achievements_unavailable"`)
		if f.hit(storeBrowsePath) != 0 {
			t.Fatal("private wishlist initiated a Store lookup")
		}
	})

	t.Run("cold Store failure", func(t *testing.T) {
		f := newFakeSteam(t, time.Second)
		f.reply(storeBrowsePath, 429, "rate limit")
		h := startTestHost(t, f, fixtureID, "", "")
		contains(t, toolAnswer(t, h, "steam_wishlist", "{}"), `"available":true`, `"prices_checked":0`, `"rate_limited"`)
		card := viewAnswer(t, h, wire.UIParams{Contribution: summaryID, Size: wire.SizeCompact, Placement: wire.PlacementOverviewCard, UIVersion: 12})
		if got := card.Sections[0].Items[1].Stats[1].Value; got != "—" {
			t.Errorf("unknown discounts shown as %q", got)
		}
	})
}

func TestInvalidSteamConfiguration(t *testing.T) {
	for _, test := range []struct {
		id, country, want string
		issue             problem
	}{
		{"", "", "", problemSetup},
		{"00000000000000000", "", "", problemInvalidID},
		{"https://example.com/id/unsafe", "", "", problemInvalidID},
		{fixtureID, "ZZ", "", problemCountry},
		{fixtureID, "USA", "", problemCountry},
		{fixtureID, "", "", ""},
		{fixtureID, " \t", "", ""},
		{fixtureID, " jp ", "JP", ""},
		{fixtureID, "gb", "GB", ""},
		{fixtureID, "US", "US", ""},
		{fixtureID, "CN", "CN", ""},
	} {
		c, issue := (config{SteamID: test.id, CountryCode: test.country}).normalized("synthetic-key")
		if issue != test.issue || (issue == "" && c.CountryCode != test.want) {
			t.Errorf("country %q: got %q, %q; want %q, %q", test.country, c.CountryCode, issue, test.want, test.issue)
		}
	}
	f := newFakeSteam(t, time.Second)
	f.reply(vanityPath, 200, fmt.Sprintf(`{"response":{"success":42,"message":%q}}`, f.key))
	h := startTestHost(t, f, fixtureVanity, "", "")
	out := toolAnswer(t, h, "steam_profile", "{}")
	contains(t, out, `"invalid_steam_id"`, `"available":false`)
	if strings.Contains(out, f.key) || f.hit(playerPath) != 0 {
		t.Fatal("invalid vanity resolution leaked upstream content or fetched the profile")
	}
}

func TestNavigationPagerAndEmptySnapshots(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	games := make([]game, pageSize+2)
	for i := range games {
		games[i] = game{AppID: firstApp + uint32(i), Name: fmt.Sprintf("Fixture %02d", i), PlaytimeForever: uint32(i)}
	}
	payload, err := json.Marshal(map[string]any{"response": map[string]any{"game_count": len(games), "games": games}})
	if err != nil {
		t.Fatal(err)
	}
	f.reply(ownedPath, http.StatusOK, string(payload))
	f.reply(recentPath, http.StatusOK, `{"response":{"total_count":0}}`)
	f.reply(wishlistPath, http.StatusOK, `{"response":{"items":[]}}`)
	f.handle(storeBrowsePath, func(w http.ResponseWriter, r *http.Request) {
		if !isArtworkLookup(r) {
			t.Error("an empty wishlist requested Store pricing")
		}
		_, _ = fmt.Fprint(w, `{"response":{"store_items":[]}}`)
	})
	h := startTestHost(t, f, fixtureID, "", "")
	p := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, Locale: "en", UIVersion: 12}
	v := viewAnswer(t, h, p)
	recentEmptySec := findSectionByKey(v, "today-recent")
	if recentEmptySec == nil || recentEmptySec.Items[0].Title != english.noRecent {
		t.Fatalf("explicit empty recent list was treated as hidden: %+v", recentEmptySec)
	}
	w := act(t, h, p, v, tabAction, map[string]string{tabField: tabWishlist})
	if w.Sections[0].Items[0].Title != english.noWishes {
		t.Fatalf("explicit empty wishlist was treated as hidden: %+v", w.Sections[0])
	}
	lib := act(t, h, p, v, tabAction, map[string]string{tabField: tabLibrary})
	libRows := componentRows(lib.Sections[0])
	if findComponentByKey(lib, "library-play-status") == nil || len(libRows) != pageSize || libRows[0].Title != "Fixture 13" ||
		lib.Sections[0].Items[len(lib.Sections[0].Items)-1].Action.ID != "library-next" {
		t.Fatal("expected the first library page sorted by playtime")
	}
	lib = act(t, h, p, lib, "library-next", nil)
	libRows = componentRows(lib.Sections[0])
	if len(libRows) != 2 || libRows[0].Title != "Fixture 01" ||
		lib.Sections[0].Items[len(lib.Sections[0].Items)-1].Action.ID != "library-previous" {
		t.Fatal("expected only the remaining games on the last page")
	}
	lib = act(t, h, p, lib, "library-previous", nil)
	libRows = componentRows(lib.Sections[0])
	if libRows[0].Title != "Fixture 13" || f.hit(ownedPath) != 1 {
		t.Fatal("paging should reuse the local library")
	}
	contains(t, toolAnswer(t, h, "steam_wishlist", "{}"), `"wishlist_count":0`, `"items":[]`, `"discounted_count":0`)
}

func TestLibrarySortPlayStatusFilterAndRowDisplay(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	games := []game{
		{AppID: 101, Name: "Alpha Veteran", PlaytimeForever: 900, RtimeLastPlayed: 1735689600}, // 2025-01-01
		{AppID: 102, Name: "Beta Recent", PlaytimeForever: 120, RtimeLastPlayed: 1764288000},   // 2025-11-28
		{AppID: 103, Name: "Gamma NoTimestamp", PlaytimeForever: 45, RtimeLastPlayed: 0},       // played, no rtime
		{AppID: 104, Name: "Delta Unplayed", PlaytimeForever: 0, RtimeLastPlayed: 1764374400},  // unplayed (0 min)
		{AppID: 105, Name: "Epsilon RatingOnly", PlaytimeForever: 30, RtimeLastPlayed: 0},      // rating-only 3★
		{AppID: 106, Name: "Zeta LowRating", PlaytimeForever: 15, RtimeLastPlayed: 0},          // rating-only 2★
	}
	for i := range 10 {
		games = append(games, game{
			AppID:           uint32(200 + i),
			Name:            fmt.Sprintf("Filler %02d", i),
			PlaytimeForever: uint32(10 + i),
		})
	}
	payload, err := json.Marshal(map[string]any{"response": map[string]any{"game_count": len(games), "games": games}})
	if err != nil {
		t.Fatal(err)
	}
	f.reply(ownedPath, http.StatusOK, string(payload))
	f.reply(recentPath, http.StatusOK, `{"response":{"total_count":0}}`)
	f.reply(wishlistPath, http.StatusOK, `{"response":{"items":[]}}`)

	dir := t.TempDir()
	store := NewBacklogStore(dir)
	requireStoreOK(t, store.Set(fixtureID, 101, BacklogEntry{Status: BacklogCompleted, Rating: 5}))
	requireStoreOK(t, store.Set(fixtureID, 102, BacklogEntry{Rating: 5}))
	requireStoreOK(t, store.Set(fixtureID, 105, BacklogEntry{Rating: 3}))
	requireStoreOK(t, store.Set(fixtureID, 106, BacklogEntry{Rating: 2}))

	h := startTestHost(t, f, fixtureID, "", dir)
	for _, tc := range []struct {
		locale, wantLastPlayedLabel, wantUnplayedChoice, wantLastPlayedPrefix string
	}{
		{"en-US", english.byLastPlayed, english.playStatusUnplayed, "Last played 2025-11-28"},
		{"zh-Hans", chinese.byLastPlayed, chinese.playStatusUnplayed, "上次游玩 2025-11-28"},
	} {
		t.Run(tc.locale, func(t *testing.T) {
			nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: tc.locale}
			v := viewAnswer(t, h, nav)
			v = act(t, h, nav, v, tabAction, map[string]string{tabField: tabLibrary})
			if v.Filter == nil || len(v.Filter.Choices) != 3 || v.Filter.Choices[1].Value != sortLastPlayed || v.Filter.Choices[1].Title != tc.wantLastPlayedLabel {
				t.Fatalf("missing last_played sort choice: %+v", v.Filter)
			}
			seg := findComponentByKey(v, "library-play-status")
			if seg == nil || seg.Type != wire.ComponentSegmented || seg.Name != playStatusField || seg.Value != playStatusAll ||
				len(seg.Choices) != 3 || seg.Choices[2].Title != tc.wantUnplayedChoice {
				t.Fatalf("unexpected play status segmented control: %+v", seg)
			}

			// Move to page 2, then switch to last_played sort -> resets page to 0.
			v = act(t, h, nav, v, "library-next", nil)
			v = act(t, h, nav, v, v.Filter.Action.ID, map[string]string{"order": sortLastPlayed})
			if v.Filter.Value != sortLastPlayed {
				t.Fatalf("sort did not switch to last_played: %+v", v.Filter)
			}
			// Under all + last_played: Delta Unplayed (highest rtime) then Beta Recent then Alpha Veteran.
			rows := componentRows(v.Sections[0])
			if rows[0].Title != "Delta Unplayed" || rows[1].Title != "Beta Recent" || rows[2].Title != "Alpha Veteran" {
				t.Fatalf("unexpected last_played order under all: %q, %q, %q", rows[0].Title, rows[1].Title, rows[2].Title)
			}
			// Check Beta Recent row: official last-played date + positive 5★ rating-only badge.
			contains(t, rows[1].Subtitle, tc.wantLastPlayedPrefix)
			if rows[1].Badge == nil || rows[1].Badge.Text != "★ 5" || rows[1].Badge.Tone != wire.TonePositive || rows[1].Value != "" {
				t.Fatalf("unexpected rating-only 5★ row: badge=%+v value=%q", rows[1].Badge, rows[1].Value)
			}
			// Check Alpha Veteran row: status badge + compact trailing ★ 5 value.
			if rows[2].Badge == nil || rows[2].Badge.Tone != wire.TonePositive || rows[2].Value != "★ 5" {
				t.Fatalf("unexpected status+rating row: badge=%+v value=%q", rows[2].Badge, rows[2].Value)
			}

			// Filter to Played: excludes 0-min Delta Unplayed and resets page from page 2 to page 0.
			v = act(t, h, nav, v, "library-next", nil)
			v = act(t, h, nav, v, playStatusAction, map[string]string{playStatusField: playStatusPlayed})
			rows = componentRows(v.Sections[0])
			if findComponentByKey(v, "library-play-status").Value != playStatusPlayed || rows[0].Title != "Beta Recent" {
				t.Fatalf("played filter did not exclude 0-min game or reset page: %+v", rows[:2])
			}
			raw, _ := json.Marshal(v.Sections[0])
			assertHidden(t, string(raw), "Delta Unplayed")

			// Verify 3★ (neutral tone) and 2★ (caution tone) badges and no last-played suffix when RtimeLastPlayed == 0.
			var foundGamma, foundEpsilon, foundZeta bool
			for _, item := range rows {
				switch item.Title {
				case "Gamma NoTimestamp":
					foundGamma = true
					assertHidden(t, item.Subtitle, "Last played", "上次游玩")
				case "Epsilon RatingOnly":
					foundEpsilon = true
					if item.Badge == nil || item.Badge.Text != "★ 3" || item.Badge.Tone != "" {
						t.Fatalf("3★ badge should have neutral tone, got %+v", item.Badge)
					}
				case "Zeta LowRating":
					foundZeta = true
					if item.Badge == nil || item.Badge.Text != "★ 2" || item.Badge.Tone != wire.ToneCaution {
						t.Fatalf("2★ badge should have caution tone, got %+v", item.Badge)
					}
				}
			}
			if !foundGamma || !foundEpsilon || !foundZeta {
				t.Fatalf("expected played rows on first page: gamma=%t epsilon=%t zeta=%t", foundGamma, foundEpsilon, foundZeta)
			}

			// Filter to Unplayed: shows only 0-minute Delta Unplayed.
			v = act(t, h, nav, v, playStatusAction, map[string]string{playStatusField: playStatusUnplayed})
			rows = componentRows(v.Sections[0])
			if len(rows) != 1 || rows[0].Title != "Delta Unplayed" {
				t.Fatalf("unplayed filter should show only 0-min games, got %+v", rows)
			}

			// Search + filter empty state keeps segmented control visible.
			v = act(t, h, nav, v, "search", map[string]string{"q": "Beta"})
			if status := findComponentByKey(v, "library-play-status"); status == nil || status.Type != wire.ComponentSegmented {
				t.Fatalf("expected segmented control to stay visible on empty search+filter, got %+v", v.Sections[0].Items)
			}
			lastItem := v.Sections[0].Items[len(v.Sections[0].Items)-1]
			if lastItem.Type != wire.ComponentEmpty {
				t.Fatalf("expected empty state at bottom of library section, got %+v", lastItem)
			}
			wantEmpty := english.noFilteredMatches
			if tc.locale == "zh-Hans" {
				wantEmpty = chinese.noFilteredMatches
			}
			if lastItem.Title != wantEmpty {
				t.Fatalf("empty state = %q, want %q", lastItem.Title, wantEmpty)
			}

			// Reject invalid play-status action value.
			bad := nav
			bad.Action, bad.State, bad.Values = playStatusAction, v.State, map[string]string{playStatusField: "queued"}
			var extErr *ext.Error
			if err := h.Call("ui.action", bad, nil); !errors.As(err, &extErr) || extErr.Code != "invalid" {
				t.Fatalf("invalid play-status action was accepted: %v", err)
			}
		})
	}

	// Verify dedicated empty-state messages when all games are played (no unplayed) or all games are unplayed (no played).
	t.Run("dedicated empty states", func(t *testing.T) {
		f2 := newFakeSteam(t, time.Second)
		f2.reply(ownedPath, http.StatusOK, `{"response":{"game_count":1,"games":[{"appid":301,"name":"Only Played","playtime_forever":60}]}}`)
		f2.reply(recentPath, http.StatusOK, `{"response":{"total_count":0}}`)
		f2.reply(wishlistPath, http.StatusOK, `{"response":{"items":[]}}`)
		h2 := startTestHost(t, f2, fixtureID, "", t.TempDir())
		nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: "zh-Hans"}
		v := viewAnswer(t, h2, nav)
		v = act(t, h2, nav, v, tabAction, map[string]string{tabField: tabLibrary})
		v = act(t, h2, nav, v, playStatusAction, map[string]string{playStatusField: playStatusUnplayed})
		lastItem := v.Sections[0].Items[len(v.Sections[0].Items)-1]
		if lastItem.Type != wire.ComponentEmpty || lastItem.Title != chinese.noUnplayedGames {
			t.Fatalf("expected noUnplayedGames empty state, got %+v", lastItem)
		}

		f3 := newFakeSteam(t, time.Second)
		f3.reply(ownedPath, http.StatusOK, `{"response":{"game_count":1,"games":[{"appid":302,"name":"Only Unplayed","playtime_forever":0}]}}`)
		f3.reply(recentPath, http.StatusOK, `{"response":{"total_count":0}}`)
		f3.reply(wishlistPath, http.StatusOK, `{"response":{"items":[]}}`)
		h3 := startTestHost(t, f3, fixtureID, "", t.TempDir())
		navEn := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: "en"}
		v3 := viewAnswer(t, h3, navEn)
		v3 = act(t, h3, navEn, v3, tabAction, map[string]string{tabField: tabLibrary})
		v3 = act(t, h3, navEn, v3, playStatusAction, map[string]string{playStatusField: playStatusPlayed})
		lastItem3 := v3.Sections[0].Items[len(v3.Sections[0].Items)-1]
		if lastItem3.Type != wire.ComponentEmpty || lastItem3.Title != english.noPlayedGames {
			t.Fatalf("expected noPlayedGames empty state, got %+v", lastItem3)
		}
	})
}

func TestNavIconAsset(t *testing.T) {
	const (
		navIconPath = "assets/nav-icon.png"
		maxBytes    = 256 << 10
		minDim      = 32
		maxDim      = 1024
		wantDim     = 256
	)
	info, err := os.Lstat(navIconPath)
	if err != nil {
		t.Fatalf("stat %s: %v", navIconPath, err)
	}
	if !info.Mode().IsRegular() {
		t.Fatalf("%s must be a regular file, got mode %v", navIconPath, info.Mode())
	}
	data, err := os.ReadFile(navIconPath)
	if err != nil {
		t.Fatalf("read %s: %v", navIconPath, err)
	}
	if len(data) == 0 || len(data) > maxBytes {
		t.Fatalf("%s size = %d bytes, want 1..%d", navIconPath, len(data), maxBytes)
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("decode %s config: %v", navIconPath, err)
	}
	if cfg.Width != cfg.Height || cfg.Width < minDim || cfg.Width > maxDim || cfg.Width != wantDim {
		t.Fatalf("%s dimensions = %dx%d, want %dx%d (within %d..%d)", navIconPath, cfg.Width, cfg.Height, wantDim, wantDim, minDim, maxDim)
	}
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("decode %s: %v", navIconPath, err)
	}
	b := img.Bounds()
	var (
		hasTransparent bool
		hasOpaque      bool
		alphaSum       uint64
		minX, minY     = b.Max.X, b.Max.Y
		maxX, maxY     = b.Min.X - 1, b.Min.Y - 1
	)
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			r, g, bl, a := img.At(x, y).RGBA()
			if r != 0 || g != 0 || bl != 0 {
				t.Fatalf("%s pixel (%d,%d) RGB = (%d,%d,%d), want monochrome black (0,0,0)", navIconPath, x, y, r, g, bl)
			}
			if a == 0 {
				hasTransparent = true
			}
			if a > 0 {
				hasOpaque = true
				alphaSum += uint64(a)
			}
			if a > 0x0cff {
				if x < minX {
					minX = x
				}
				if y < minY {
					minY = y
				}
				if x > maxX {
					maxX = x
				}
				if y > maxY {
					maxY = y
				}
			}
		}
	}
	if !hasTransparent || !hasOpaque {
		t.Fatalf("%s alpha mask invalid: hasTransparent=%v hasOpaque=%v", navIconPath, hasTransparent, hasOpaque)
	}
	for _, corner := range [][2]int{
		{b.Min.X, b.Min.Y},
		{b.Max.X - 1, b.Min.Y},
		{b.Min.X, b.Max.Y - 1},
		{b.Max.X - 1, b.Max.Y - 1},
	} {
		if _, _, _, a := img.At(corner[0], corner[1]).RGBA(); a != 0 {
			t.Fatalf("%s corner (%d,%d) alpha = %d, want 0 (transparent padding)", navIconPath, corner[0], corner[1], a)
		}
	}
	pixels := float64(b.Dx() * b.Dy())
	coverage := float64(alphaSum) / (float64(0xffff) * pixels)
	if coverage < 0.10 || coverage > 0.35 {
		t.Fatalf("%s effective ink coverage = %.3f, want lightweight outline in [0.10, 0.35]", navIconPath, coverage)
	}
	if maxX < minX || maxY < minY {
		t.Fatalf("%s has no visible glyph bounding box", navIconPath)
	}
	bboxArea := float64((maxX - minX + 1) * (maxY - minY + 1))
	bboxCoverage := float64(alphaSum) / (float64(0xffff) * bboxArea)
	if bboxCoverage >= 0.45 {
		t.Fatalf("%s bounding-box ink coverage = %.3f, want < 0.45 (outline mark, not solid filled disc)", navIconPath, bboxCoverage)
	}
	margin := min(minX-b.Min.X, minY-b.Min.Y, (b.Max.X-1)-maxX, (b.Max.Y-1)-maxY)
	if margin < wantDim*6/100 {
		t.Fatalf("%s optical margin = %dpx (bbox %d,%d..%d,%d), want >= %dpx", navIconPath, margin, minX, minY, maxX, maxY, wantDim*6/100)
	}
}

func assertNoPlayIconInView(t *testing.T, label string, v *wire.View) {
	t.Helper()
	if v == nil {
		t.Fatalf("%s: nil view", label)
	}
	for i, sec := range v.Sections {
		if sec.Icon == wire.NavIconPlay {
			t.Errorf("%s: section[%d] %q unexpectedly uses wire.NavIconPlay", label, i, sec.Title)
		}
		for j, item := range sec.Items {
			if item.Icon == wire.NavIconPlay {
				t.Errorf("%s: section[%d].items[%d] %q unexpectedly uses wire.NavIconPlay", label, i, j, item.Title)
			}
			for k, fact := range item.Facts {
				if fact.Icon == wire.NavIconPlay {
					t.Errorf("%s: section[%d].items[%d].facts[%d] %q unexpectedly uses wire.NavIconPlay", label, i, j, k, fact.Label)
				}
			}
		}
	}
}

func TestViewsOmitPlayIcon(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	h := startTestHost(t, f, fixtureID, "", t.TempDir())
	for _, locale := range []string{"en", "zh-Hans"} {
		nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: locale}
		v := viewAnswer(t, h, nav)
		if len(v.Sections) == 0 || v.Sections[0].Icon != "" {
			t.Fatalf("locale %s overview section[0] icon = %q, want empty", locale, v.Sections[0].Icon)
		}
		assertNoPlayIconInView(t, "configured-overview-"+locale, &v)
		storage := act(t, h, nav, v, storageAction, nil)
		assertNoPlayIconInView(t, "storage-view-"+locale, &storage)
	}

	// Public no-key overview (SteamID64 without Web API key).
	hPub := startPublicSteamHost(t, f, &app{}, t.TempDir(), fmt.Sprintf(`{"steam_id":%q}`, fixtureID))
	navPub := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: "en"}
	vPub := viewAnswer(t, hPub, navPub)
	if len(vPub.Sections) == 0 || vPub.Sections[0].Icon != "" {
		t.Fatalf("public overview section[0] icon = %q, want empty", vPub.Sections[0].Icon)
	}
	assertNoPlayIconInView(t, "public-overview", &vPub)

	// Unconfigured Store home and on-demand setup guide.
	hUnconf := startPublicSteamHost(t, f, &app{}, t.TempDir(), `{}`)
	vUnconf := viewAnswer(t, hUnconf, navPub)
	assertNoPlayIconInView(t, "unconfigured-home", &vUnconf)
	assertNoPlayIconInView(t, "setup-guide-en", setupGuidePage(&english))
	assertNoPlayIconInView(t, "setup-guide-zh", setupGuidePage(&chinese))

	// Generic unavailable fallback page.
	assertNoPlayIconInView(t, "unavailable-fallback-en", unavailablePage(&english, problemResponse))
	assertNoPlayIconInView(t, "unavailable-fallback-zh", unavailablePage(&chinese, problemResponse))
}
