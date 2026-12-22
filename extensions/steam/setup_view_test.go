package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

func collectLinks(v wire.View) []wire.Component {
	var links []wire.Component
	for _, s := range v.Sections {
		for _, item := range s.Items {
			if item.Type == wire.ComponentLink {
				links = append(links, item)
			}
		}
	}
	return links
}

func hasLink(v wire.View, url string) bool {
	return slices.ContainsFunc(collectLinks(v), func(c wire.Component) bool { return c.URL == url })
}

func hasAction(v wire.View, actionID string) bool {
	for _, s := range v.Sections {
		if s.Link != nil && s.Link.Action.ID == actionID {
			return true
		}
		for _, item := range s.Items {
			if item.Action != nil && item.Action.ID == actionID {
				return true
			}
		}
	}
	return false
}

func hasActionButton(v wire.View, actionID string) bool {
	for _, s := range v.Sections {
		for _, item := range s.Items {
			if item.Type == wire.ComponentButton && item.Action != nil && item.Action.ID == actionID {
				return true
			}
		}
	}
	return false
}

func assertNoFields(t *testing.T, v wire.View) {
	t.Helper()
	for si, s := range v.Sections {
		for ii, item := range s.Items {
			if item.Type == wire.ComponentField {
				t.Fatalf("section %d item %d unexpectedly contains a config/input field (%s)", si, ii, item.Name)
			}
		}
	}
}

func assertCompactSummaryCard(t *testing.T, card wire.View) {
	t.Helper()
	if len(card.Sections) != 1 {
		t.Fatalf("compact summary card has %d sections, want 1", len(card.Sections))
	}
	if len(card.Sections[0].Items) == 0 || len(card.Sections[0].Items) > 2 {
		t.Fatalf("compact summary card has %d items, want 1–2", len(card.Sections[0].Items))
	}
	assertNoFields(t, card)
}

func TestSetupOnboardingGuideBilingual(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	h := startPublicSteamHost(t, f, &app{}, t.TempDir(), `{}`)

	cases := []struct {
		locale       string
		settingsPath string
		playtimeHint string
		linkProfile  string
		linkAPIKey   string
		linkPrivacy  string
		securityNote string
	}{
		{
			locale:       "en-US",
			settingsPath: "Settings › Extensions › Steam",
			playtimeHint: "Always keep my total playtime private even if users can see my game details",
			linkProfile:  "Open my Steam profile",
			linkAPIKey:   "Get Steam Web API Key",
			linkPrivacy:  "Open Steam Privacy Settings",
			securityNote: "zero-session read-only",
		},
		{
			locale:       "zh-Hans-CN",
			settingsPath: "设置 › 扩展 › Steam",
			playtimeHint: "即使在我公开游戏详情时，仍将我的总游戏时间设为私密",
			linkProfile:  "打开我的 Steam 个人主页",
			linkAPIKey:   "前往申请 Steam Web API 密钥",
			linkPrivacy:  "打开 Steam 隐私设置",
			securityNote: "零会话只读",
		},
	}

	for _, tc := range cases {
		t.Run(tc.locale, func(t *testing.T) {
			nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: tc.locale}
			home := viewAnswer(t, h, nav)
			assertNoFields(t, home)
			if len(home.Sections) != 3 {
				t.Fatalf("unconfigured Store home has %d sections, want 3 (connect card + store browse + sale calendar)", len(home.Sections))
			}
			if home.Search == nil || home.Search.Action.ID != "search" {
				t.Fatalf("unconfigured Store home is missing in-page Store search: %+v", home.Search)
			}
			if home.Sections[0].Items[0].Type != wire.ComponentHeader {
				t.Fatalf("first connect card item type = %q, want header", home.Sections[0].Items[0].Type)
			}
			if !hasActionButton(home, openSettingsAction) || !hasActionButton(home, setupGuideAction) || !hasActionButton(home, "refresh") {
				t.Fatal("unconfigured Store home is missing Open Settings, Setup steps, or Refresh button")
			}
			homeRaw, _ := json.Marshal(home)
			contains(t, string(homeRaw), tc.settingsPath, "Synthetic Adventure")
			topSellers := act(t, h, nav, home, storeCategoryAction, map[string]string{storeCategoryField: storeCatTopSellers})
			topRaw, _ := json.Marshal(topSellers)
			contains(t, string(topRaw), "Zeta Rally")

			// Open on-demand Setup Guide sub-view.
			guide := act(t, h, nav, home, setupGuideAction, nil)
			assertNoFields(t, guide)
			if len(guide.Sections) != 5 {
				t.Fatalf("onboarding guide sub-view has %d sections, want 5", len(guide.Sections))
			}
			if !hasActionButton(guide, "back") || !hasActionButton(guide, openSettingsAction) || !hasActionButton(guide, "refresh") {
				t.Fatal("onboarding guide sub-view is missing Back, Open Settings, or Refresh button")
			}
			for _, u := range []string{steamProfileSelfURL, steamAPIKeyURL, steamPrivacyURL} {
				if !hasLink(guide, u) {
					t.Errorf("onboarding guide sub-view is missing official link %s", u)
				}
			}
			raw, _ := json.Marshal(guide)
			contains(t, string(raw),
				tc.securityNote,
				tc.settingsPath,
				tc.playtimeHint,
				tc.linkProfile,
				tc.linkAPIKey,
				tc.linkPrivacy,
				"localhost",
				"https://steamcommunity.com/profiles/7656119.../",
				"https://steamcommunity.com/id/yourname/",
			)

			// Back action returns to the public Store home.
			returned := act(t, h, nav, guide, "back", nil)
			assertNoFields(t, returned)
			if len(returned.Sections) != 3 || returned.Search == nil {
				t.Fatalf("back from setup guide did not return to public Store home: sections=%d search=%v", len(returned.Sections), returned.Search)
			}

			// Refresh action must keep returning a valid view without calling account endpoints.
			refreshed := act(t, h, nav, returned, "refresh", nil)
			assertNoFields(t, refreshed)
			if !hasActionButton(refreshed, setupGuideAction) {
				t.Fatal("refreshed Store home lost Setup steps button")
			}

			// Compact overview card stays ultra-compact (1 row).
			card := viewAnswer(t, h, wire.UIParams{Contribution: summaryID, Size: wire.SizeCompact, Placement: wire.PlacementOverviewCard, UIVersion: 12, Locale: tc.locale})
			assertCompactSummaryCard(t, card)
			if len(card.Sections[0].Items) != 1 || card.Sections[0].Items[0].Type != wire.ComponentRow {
				t.Fatalf("unconfigured summary card should be a single compact row, got %+v", card.Sections[0].Items)
			}
		})
	}

	if f.hit(playerPath) != 0 || f.hit(wishlistPath) != 0 || f.hit(ownedPath) != 0 {
		t.Fatal("unconfigured onboarding guide triggered upstream Steam requests")
	}
}

func TestPublicModeOverviewCardAndWishlistBilingual(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	dir := t.TempDir()
	h := startPublicSteamHost(t, f, &app{}, dir, fmt.Sprintf(`{"steam_id":%q,"country_code":"US"}`, fixtureID))

	for _, tc := range []struct {
		locale       string
		modeTitle    string
		settingsPath string
		playtimeHint string
	}{
		{
			locale:       "en-US",
			modeTitle:    "Public read-only mode",
			settingsPath: "Settings › Extensions › Steam",
			playtimeHint: "Always keep my total playtime private even if users can see my game details",
		},
		{
			locale:       "zh-Hans-CN",
			modeTitle:    "公开只读模式",
			settingsPath: "设置 › 扩展 › Steam",
			playtimeHint: "即使在我公开游戏详情时，仍将我的总游戏时间设为私密",
		},
	} {
		t.Run(tc.locale, func(t *testing.T) {
			nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: tc.locale}
			view := viewAnswer(t, h, nav)
			assertNoFields(t, view)
			if len(view.Sections) != 2 {
				t.Fatalf("public mode overview has %d sections, want 2 (public card + deals spotlight)", len(view.Sections))
			}
			if view.Tabs == nil || len(view.Tabs.Items) != 4 {
				t.Fatalf("public mode should have 4 native tabs, got %+v", view.Tabs)
			}
			if view.Sections[0].Items[0].Type != wire.ComponentHeader {
				t.Fatalf("public mode overview section should start with header, got %q", view.Sections[0].Items[0].Type)
			}
			if !hasLink(view, steamAPIKeyURL) || !hasLink(view, steamPrivacyURL) {
				t.Fatal("public mode overview is missing API key or privacy official link")
			}
			if !hasActionButton(view, openSettingsAction) || !hasActionButton(view, "refresh") {
				t.Fatal("public mode overview is missing Open Settings or Refresh button")
			}
			raw, _ := json.Marshal(view)
			contains(t, string(raw), tc.modeTitle, tc.settingsPath, tc.playtimeHint, "localhost", "Synthetic Adventure", "-40%")

			// Wishlist remains interactive (both from spotlight and full Wishlist tab) and opens target-price detail view.
			wishTab := act(t, h, nav, view, tabAction, map[string]string{tabField: tabWishlist})
			wishRows := componentRows(wishTab.Sections[len(wishTab.Sections)-1])
			if len(wishRows) == 0 || wishRows[0].Thumbnail == nil || wishRows[0].Action == nil {
				t.Fatal("public mode wishlist row is missing thumbnail or tap action")
			}
			detail := act(t, h, nav, wishTab, wishRows[0].Action.ID, nil)
			assertNoFields(t, detail)
			detailRaw, _ := json.Marshal(detail)
			contains(t, string(detailRaw), "Synthetic Adventure", wishlistTargetEditToggleAction)
			editing := act(t, h, nav, detail, wishlistTargetEditToggleAction, nil)
			editRaw, _ := json.Marshal(editing)
			contains(t, string(editRaw), wishlistTargetSaveAction)

			// Compact summary card preserves discount stat and adds concise public footer.
			card := viewAnswer(t, h, wire.UIParams{Contribution: summaryID, Size: wire.SizeCompact, Placement: wire.PlacementOverviewCard, UIVersion: 12, Locale: tc.locale})
			assertCompactSummaryCard(t, card)
			if card.Sections[0].Items[0].Type != wire.ComponentStatGrid || len(card.Sections[0].Items[0].Stats) != 1 || card.Sections[0].Items[0].Stats[0].Value != "1" {
				t.Fatalf("public summary card missing wishlist discount stat: %+v", card.Sections[0])
			}
			contains(t, card.Sections[0].Footer, tc.modeTitle, tc.settingsPath)
		})
	}

	for _, path := range []string{vanityPath, playerPath, ownedPath, recentPath, achievementsPath, friendListPath} {
		if f.hit(path) != 0 {
			t.Errorf("public mode unexpectedly called keyed endpoint %s", path)
		}
	}
}

func TestRecoveryViewsBilingual(t *testing.T) {
	locales := []struct {
		code         string
		settingsPath string
		playtimeHint string
		myProfile    string
		gameDetails  string
	}{
		{
			code:         "en-US",
			settingsPath: "Settings › Extensions › Steam",
			playtimeHint: "Always keep my total playtime private even if users can see my game details",
			myProfile:    "My profile → Public",
			gameDetails:  "Game details → Public",
		},
		{
			code:         "zh-Hans-CN",
			settingsPath: "设置 › 扩展 › Steam",
			playtimeHint: "即使在我公开游戏详情时，仍将我的总游戏时间设为私密",
			myProfile:    "我的个人资料 → 公开",
			gameDetails:  "游戏详情 → 公开",
		},
	}

	t.Run("problemKeyRequiredForVanity", func(t *testing.T) {
		f := newFakeSteam(t, time.Second)
		h := startPublicSteamHost(t, f, &app{}, t.TempDir(), fmt.Sprintf(`{"steam_id":%q}`, "https://steamcommunity.com/id/"+fixtureVanity+"/"))
		for _, loc := range locales {
			nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: loc.code}
			view := viewAnswer(t, h, nav)
			assertNoFields(t, view)
			if !hasLink(view, steamProfileSelfURL) || !hasLink(view, steamAPIKeyURL) {
				t.Fatalf("%s vanity recovery missing official links", loc.code)
			}
			if !hasActionButton(view, openSettingsAction) || !hasActionButton(view, "refresh") {
				t.Fatalf("%s vanity recovery missing Open Settings or Refresh button", loc.code)
			}
			raw, _ := json.Marshal(view)
			contains(t, string(raw), loc.settingsPath, "SteamID64", "/profiles/", "localhost")

			card := viewAnswer(t, h, wire.UIParams{Contribution: summaryID, Size: wire.SizeCompact, Placement: wire.PlacementOverviewCard, UIVersion: 12, Locale: loc.code})
			assertCompactSummaryCard(t, card)
			if len(card.Sections[0].Items) != 1 || card.Sections[0].Items[0].Type != wire.ComponentRow {
				t.Fatalf("%s vanity summary card should be a single compact row", loc.code)
			}
		}
	})

	t.Run("problemPrivate", func(t *testing.T) {
		f := newFakeSteam(t, time.Second)
		f.reply(playerPath, http.StatusOK, fmt.Sprintf(`{"response":{"players":[{"steamid":%q,"personaname":"Fixture Pilot","communityvisibilitystate":1,"gameextrainfo":"Hidden Game"}]}}`, fixtureID))
		h := startTestHost(t, f, fixtureID, "", t.TempDir())
		for _, loc := range locales {
			nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: loc.code}
			view := viewAnswer(t, h, nav)
			assertNoFields(t, view)
			if !hasLink(view, steamPrivacyURL) {
				t.Fatalf("%s private recovery missing privacy link", loc.code)
			}
			if !hasActionButton(view, "refresh") {
				t.Fatalf("%s private recovery missing Refresh button", loc.code)
			}
			raw, _ := json.Marshal(view)
			if strings.Contains(string(raw), "Hidden Game") {
				t.Fatalf("%s private view exposed hidden gameplay", loc.code)
			}
			contains(t, string(raw), "Fixture Pilot", loc.myProfile, loc.gameDetails, loc.playtimeHint)

			card := viewAnswer(t, h, wire.UIParams{Contribution: summaryID, Size: wire.SizeCompact, Placement: wire.PlacementOverviewCard, UIVersion: 12, Locale: loc.code})
			assertCompactSummaryCard(t, card)
			if len(card.Sections[0].Items) != 1 || card.Sections[0].Items[0].Type != wire.ComponentRow {
				t.Fatalf("%s private summary card should be a single identity row without empty stats", loc.code)
			}
			if strings.Contains(card.Sections[0].Footer, "Hidden Game") {
				t.Fatalf("%s private summary card leaked hidden gameplay", loc.code)
			}
		}
		if f.hit(ownedPath) != 0 || f.hit(wishlistPath) != 0 {
			t.Fatal("private profile should not query owned library or wishlist")
		}
	})

	t.Run("problemGameDetails", func(t *testing.T) {
		for _, recentHidden := range []bool{false, true} {
			name := "library-only"
			if recentHidden {
				name = "recent-and-library"
			}
			t.Run(name, func(t *testing.T) {
				f := newFakeSteam(t, time.Second)
				f.reply(ownedPath, http.StatusOK, `{"response":{}}`)
				if recentHidden {
					f.reply(recentPath, http.StatusOK, `{"response":{}}`)
				}
				h := startTestHost(t, f, fixtureID, "", t.TempDir())
				for _, loc := range locales {
					nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: loc.code}
					view := viewAnswer(t, h, nav)
					assertNoFields(t, view)
					if !hasLink(view, steamPrivacyURL) {
						t.Fatalf("%s game-details recovery missing privacy link", loc.code)
					}
					raw, _ := json.Marshal(view)
					contains(t, string(raw), loc.myProfile, loc.gameDetails, loc.playtimeHint, "Synthetic Adventure")
				}
			})
		}

		// Direct standalone problemGameDetails view must also conform to wire.CheckView.
		for _, loc := range locales {
			view := unavailablePage(textFor(loc.code), problemGameDetails)
			if err := wire.CheckView(view); err != nil {
				t.Fatalf("%s standalone game-details recovery failed CheckView: %v", loc.code, err)
			}
			if !hasLink(*view, steamPrivacyURL) || !hasActionButton(*view, "refresh") {
				t.Fatalf("%s standalone game-details recovery missing privacy link or refresh", loc.code)
			}
		}
	})

	t.Run("problemKey", func(t *testing.T) {
		f := newFakeSteam(t, time.Second)
		f.reply(playerPath, http.StatusForbidden, "forbidden")
		h := startTestHost(t, f, fixtureID, "", t.TempDir())
		for _, loc := range locales {
			nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: loc.code}
			view := viewAnswer(t, h, nav)
			assertNoFields(t, view)
			if !hasLink(view, steamAPIKeyURL) || !hasActionButton(view, openSettingsAction) || !hasActionButton(view, "refresh") {
				t.Fatalf("%s key recovery missing API key link, Open Settings, or Refresh button", loc.code)
			}
			raw, _ := json.Marshal(view)
			contains(t, string(raw), loc.settingsPath, textFor(loc.code).message(problemKey, false))
			assertHidden(t, string(raw), f.key)

			card := viewAnswer(t, h, wire.UIParams{Contribution: summaryID, Size: wire.SizeCompact, Placement: wire.PlacementOverviewCard, UIVersion: 12, Locale: loc.code})
			assertCompactSummaryCard(t, card)
			if len(card.Sections[0].Items) != 1 || card.Sections[0].Items[0].Type != wire.ComponentRow {
				t.Fatalf("%s key-rejected summary card should be a single compact row", loc.code)
			}
		}
	})

	t.Run("problemInvalidID", func(t *testing.T) {
		f := newFakeSteam(t, time.Second)
		h := startPublicSteamHost(t, f, &app{}, t.TempDir(), `{"steam_id":"https://example.com/not-steam"}`)
		for _, loc := range locales {
			nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: loc.code}
			view := viewAnswer(t, h, nav)
			assertNoFields(t, view)
			if !hasLink(view, steamProfileSelfURL) || !hasActionButton(view, openSettingsAction) || !hasActionButton(view, "refresh") {
				t.Fatalf("%s invalid-ID recovery missing profile link, Open Settings, or Refresh button", loc.code)
			}
			raw, _ := json.Marshal(view)
			contains(t, string(raw),
				loc.settingsPath,
				"https://steamcommunity.com/profiles/7656119.../",
				"https://steamcommunity.com/id/yourname/",
				"SteamID64",
			)

			card := viewAnswer(t, h, wire.UIParams{Contribution: summaryID, Size: wire.SizeCompact, Placement: wire.PlacementOverviewCard, UIVersion: 12, Locale: loc.code})
			assertCompactSummaryCard(t, card)
			if len(card.Sections[0].Items) != 1 || card.Sections[0].Items[0].Type != wire.ComponentRow {
				t.Fatalf("%s invalid-ID summary card should be a single compact row", loc.code)
			}
		}
	})
}
