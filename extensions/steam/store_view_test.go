package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func storeGameRows(section wire.Section) []wire.Component {
	return slices.DeleteFunc(componentRows(section), func(row wire.Component) bool {
		return row.Action == nil || !strings.HasPrefix(row.Action.ID, storeSection+"-game-")
	})
}

func checkPublicStoreView(t *testing.T, v wire.View) {
	t.Helper()
	if err := wire.CheckView(&v); err != nil {
		t.Fatalf("wire.CheckView failed: %v", err)
	}
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal view: %v", err)
	}
	if err := exttest.CheckView(raw, false); err != nil {
		t.Fatalf("exttest.CheckView failed: %v", err)
	}
}

func startTimedPublicSteamHost(t *testing.T, f *fakeSteam, now func() time.Time, dir, cfg string) *exttest.Host {
	t.Helper()
	if dir != "" {
		t.Setenv("PERSONA_EXTENSION_DATA_DIR", dir)
	}
	return exttest.StartWith(t, manifest, serveSteam(t, &app{}, f.http, now), func(p *wire.InitializeParams) {
		p.Config = json.RawMessage(cfg)
		p.Hub.Locale = "en-US"
	})
}

func TestPublicStoreHomeAndSetupSubViewBilingual(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	h := startPublicSteamHost(t, f, &app{}, t.TempDir(), `{}`)

	cases := []struct {
		locale       string
		connectTitle string
		settingsPath string
		openSettings string
		setupBtn     string
		specialsSec  string
		topSellers   string
		eventsSec    string
		playtimeHint string
	}{
		{
			locale:       "en-US",
			connectTitle: "Browse Steam Store · No account needed",
			settingsPath: "Settings › Extensions › Steam",
			openSettings: "Open Settings",
			setupBtn:     "Setup steps",
			specialsSec:  "Featured specials",
			topSellers:   "Top sellers",
			eventsSec:    "Steam Sales & Next Fest",
			playtimeHint: "Always keep my total playtime private even if users can see my game details",
		},
		{
			locale:       "zh-Hans-CN",
			connectTitle: "免账号浏览 Steam 商店",
			settingsPath: "设置 › 扩展 › Steam",
			openSettings: "前往设置",
			setupBtn:     "查看获取步骤",
			specialsSec:  "精选特惠",
			topSellers:   "热销商品",
			eventsSec:    "Steam 官方大促与新品节",
			playtimeHint: "即使在我公开游戏详情时，仍将我的总游戏时间设为私密",
		},
	}

	for _, tc := range cases {
		t.Run(tc.locale, func(t *testing.T) {
			nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: tc.locale}
			home := viewAnswer(t, h, nav)
			checkPublicStoreView(t, home)
			assertNoFields(t, home)

			// Landing page must be compact (Connect Card + Store Discovery Browse + Sale Calendar).
			if len(home.Sections) != 3 {
				t.Fatalf("landing sections = %d, want 3", len(home.Sections))
			}
			if len(home.Sections[0].Items) != 4 {
				t.Fatalf("connect card items = %d, want 4 (header + open settings + setup + refresh)", len(home.Sections[0].Items))
			}
			if home.Search == nil || home.Search.Action.ID != "search" {
				t.Fatalf("missing Store search bar: %+v", home.Search)
			}
			if !hasActionButton(home, openSettingsAction) || !hasActionButton(home, setupGuideAction) || hasActionButton(home, storageAction) || !hasActionButton(home, "refresh") {
				t.Fatal("unexpected connect card actions")
			}
			if home.Sections[2].Title != tc.eventsSec {
				t.Fatalf("calendar section title = %q, want %q", home.Sections[2].Title, tc.eventsSec)
			}
			homeRaw, _ := json.Marshal(home)
			contains(t, string(homeRaw), tc.connectTitle, tc.settingsPath, tc.openSettings, tc.setupBtn, tc.specialsSec, "Synthetic Adventure", "-40%", "$3.99")

			// Verify highlight rows include cover thumbnails and detail actions.
			specialRows := storeGameRows(home.Sections[1])
			if len(specialRows) != 1 {
				t.Fatalf("special rows = %d, want 1", len(specialRows))
			}
			specialRow := specialRows[0]
			if specialRow.Thumbnail == nil || specialRow.Thumbnail.Ref != appCapsuleRef(firstApp) {
				t.Fatalf("special row thumbnail = %+v, want %s", specialRow.Thumbnail, appCapsuleRef(firstApp))
			}
			if specialRow.Action == nil || specialRow.Action.ID != storeSection+"-game-"+appIDText(firstApp) {
				t.Fatalf("special row action = %+v", specialRow.Action)
			}

			// Switch Store category to Top Sellers and verify Zeta Rally appears without re-fetching.
			topView := act(t, h, nav, home, storeCategoryAction, map[string]string{storeCategoryField: storeCatTopSellers})
			checkPublicStoreView(t, topView)
			topRaw, _ := json.Marshal(topView)
			contains(t, string(topRaw), tc.topSellers, "Zeta Rally", "$6.99")

			// Navigate to on-demand Setup Guide sub-view and verify full guidance + links + Open Settings + Back button.
			guide := act(t, h, nav, home, setupGuideAction, nil)
			checkPublicStoreView(t, guide)
			assertNoFields(t, guide)
			if len(guide.Sections) != 5 {
				t.Fatalf("setup guide sub-view sections = %d, want 5", len(guide.Sections))
			}
			if !hasActionButton(guide, "back") || !hasActionButton(guide, openSettingsAction) || !hasActionButton(guide, "refresh") {
				t.Fatal("setup guide sub-view missing Back, Open Settings, or Refresh button")
			}
			for _, u := range []string{steamProfileSelfURL, steamAPIKeyURL, steamPrivacyURL} {
				if !hasLink(guide, u) {
					t.Errorf("setup guide sub-view missing official link %s", u)
				}
			}
			guideRaw, _ := json.Marshal(guide)
			contains(t, string(guideRaw), tc.settingsPath, tc.playtimeHint, "localhost")

			// Navigate back to Public Store Home.
			backView := act(t, h, nav, guide, "back", nil)
			checkPublicStoreView(t, backView)
			assertNoFields(t, backView)
			if len(backView.Sections) != 3 || backView.Search == nil {
				t.Fatalf("back from setup guide returned unexpected layout: sections=%d search=%v", len(backView.Sections), backView.Search)
			}
		})
	}

	for _, path := range []string{vanityPath, playerPath, ownedPath, recentPath, wishlistPath} {
		if f.hit(path) != 0 {
			t.Errorf("unconfigured Store home unexpectedly called account endpoint %s", path)
		}
	}
}

func TestPublicStoreSearchFlowBilingual(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	f.handle(storeSearchAPIPath, func(w http.ResponseWriter, r *http.Request) {
		term := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("term")))
		switch term {
		case "synthetic":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"total": 3,
				"items": []map[string]any{
					{
						"type":       "app",
						"id":         firstApp,
						"name":       "Synthetic Adventure",
						"tiny_image": fmt.Sprintf("https://%s/store_item_assets/steam/apps/%d/capsule_231x87.jpg?t=123", assetCDNHost, firstApp),
						"price":      map[string]any{"currency": "USD", "initial": 1999, "final": 999},
					},
					{
						"type":       "app",
						"id":         thirdApp,
						"name":       "Synthetic Free Edition",
						"tiny_image": fmt.Sprintf("https://%s/store_item_assets/steam/apps/%d/capsule_231x87.jpg", assetCDNHost, thirdApp),
						"price":      map[string]any{"currency": "USD", "initial": 0, "final": 0},
					},
					{
						"type":  "bundle",
						"id":    999999,
						"name":  "Ignored Bundle",
						"price": false,
					},
				},
			})
		case "empty":
			_ = json.NewEncoder(w).Encode(map[string]any{"total": 0, "items": []any{}})
		default:
			http.Error(w, "upstream error", http.StatusServiceUnavailable)
		}
	})
	h := startPublicSteamHost(t, f, &app{}, t.TempDir(), `{}`)

	for _, tc := range []struct {
		locale   string
		freeText string
		noMatch  string
		clearBtn string
		errTitle string
	}{
		{"en-US", "Free to play", "No Steam Store games matched this search.", "Clear search", "Steam Store search is temporarily unavailable."},
		{"zh-Hans-CN", "免费游玩", "未找到匹配的 Steam 商店游戏。", "清除搜索", "Steam 商店搜索暂不可用。"},
	} {
		t.Run(tc.locale, func(t *testing.T) {
			nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: tc.locale}
			home := viewAnswer(t, h, nav)
			checkPublicStoreView(t, home)

			// 1. Matching search returns rows with cover art, formatted prices, discount/free badges, and ignores bundles.
			matched := act(t, h, nav, home, "search", map[string]string{"q": "synthetic"})
			checkPublicStoreView(t, matched)
			assertNoFields(t, matched)
			if len(matched.Sections) != 2 {
				t.Fatalf("search results view has %d sections, want 2 (connect card + results)", len(matched.Sections))
			}
			resRows := storeGameRows(matched.Sections[1])
			if len(resRows) != 2 {
				t.Fatalf("search results rows = %d, want 2: %+v", len(resRows), resRows)
			}
			if !hasActionButton(matched, storeClearSearchAction) {
				t.Fatal("search results missing Clear search button")
			}
			if resRows[0].Thumbnail == nil || resRows[0].Thumbnail.Ref != appCapsuleRef(firstApp) {
				t.Fatalf("first search row thumbnail = %+v", resRows[0].Thumbnail)
			}
			if resRows[0].Badge == nil || resRows[0].Badge.Text != "-50%" {
				t.Fatalf("first search row discount badge = %+v, want -50%%", resRows[0].Badge)
			}
			if resRows[0].Value != "$9.99" {
				t.Fatalf("first search row price = %q, want $9.99", resRows[0].Value)
			}
			if resRows[1].Value != tc.freeText {
				t.Fatalf("second search row price = %q, want %q", resRows[1].Value, tc.freeText)
			}
			rawMatched, _ := json.Marshal(matched)
			if strings.Contains(string(rawMatched), "Ignored Bundle") {
				t.Fatal("non-app bundle entry leaked into Store search results")
			}

			// 2. Zero-result search shows clean empty state + Clear search button.
			zero := act(t, h, nav, matched, "search", map[string]string{"q": "empty"})
			checkPublicStoreView(t, zero)
			assertNoFields(t, zero)
			rawZero, _ := json.Marshal(zero)
			contains(t, string(rawZero), tc.noMatch, tc.clearBtn)
			if !hasActionButton(zero, storeClearSearchAction) {
				t.Fatal("zero-result search missing Clear search button")
			}

			// 3. Clear search returns to Featured Highlights.
			cleared := act(t, h, nav, zero, storeClearSearchAction, nil)
			checkPublicStoreView(t, cleared)
			if cleared.Search == nil || cleared.Search.Value != "" {
				t.Fatalf("clear search did not reset search value: %+v", cleared.Search)
			}
			if len(cleared.Sections) != 3 {
				t.Fatalf("clear search did not restore highlights sections: got %d", len(cleared.Sections))
			}

			// 4. Upstream search failure degrades gracefully without breaking Connect Card or Search.
			failed := act(t, h, nav, cleared, "search", map[string]string{"q": "boom"})
			checkPublicStoreView(t, failed)
			assertNoFields(t, failed)
			rawFailed, _ := json.Marshal(failed)
			contains(t, string(rawFailed), tc.errTitle)
			if !hasActionButton(failed, setupGuideAction) || failed.Search == nil {
				t.Fatal("search failure broke Connect Card or Search bar")
			}
		})
	}
}

func TestPublicStoreHighlightsCacheCappingAndGracefulDegradation(t *testing.T) {
	t.Run("cache TTL, capping, deduplication and stale fallback", func(t *testing.T) {
		f := newFakeSteam(t, time.Second)
		now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
		var clockMu sync.Mutex
		clock := func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		}
		advance := func(d time.Duration) {
			clockMu.Lock()
			now = now.Add(d)
			clockMu.Unlock()
		}

		// Return 10 specials + 1 bundle + overlapping top sellers to test capping & unique keys.
		specials := make([]map[string]any, 0, 11)
		specials = append(specials, map[string]any{"id": 999, "type": 2, "name": "Skipped Bundle", "final_price": 100, "currency": "USD"})
		for i := range 10 {
			id := firstApp + uint32(i)
			specials = append(specials, map[string]any{
				"id": id, "type": 0, "name": fmt.Sprintf("Special Game %02d", i),
				"discounted": true, "discount_percent": 25, "original_price": 2000, "final_price": 1500, "currency": "USD",
			})
		}
		f.handle(featuredCategoriesPath, func(w http.ResponseWriter, _ *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"specials":    map[string]any{"items": specials},
				"top_sellers": map[string]any{"items": specials[:8]},
			})
		})

		h := startTimedPublicSteamHost(t, f, clock, t.TempDir(), `{}`)
		nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: "en-US"}

		// First load hits featuredcategories once.
		v1 := viewAnswer(t, h, nav)
		checkPublicStoreView(t, v1)
		if f.hit(featuredCategoriesPath) != 1 {
			t.Fatalf("hits after first render = %d, want 1", f.hit(featuredCategoriesPath))
		}
		if got := len(storeGameRows(v1.Sections[1])); got != featuredCategoryLimit {
			t.Fatalf("specials capped count = %d, want %d", got, featuredCategoryLimit)
		}
		v1Top := act(t, h, nav, v1, storeCategoryAction, map[string]string{storeCategoryField: storeCatTopSellers})
		checkPublicStoreView(t, v1Top)
		if got := len(storeGameRows(v1Top.Sections[1])); got != featuredCategoryLimit {
			t.Fatalf("top sellers capped count = %d, want %d", got, featuredCategoryLimit)
		}
		raw1, _ := json.Marshal(v1)
		if strings.Contains(string(raw1), "Skipped Bundle") {
			t.Fatal("bundle entry should not appear in highlights")
		}

		// A second load inside the one-hour TTL serves from cache.
		advance(10 * time.Minute)
		v2 := viewAnswer(t, h, nav)
		checkPublicStoreView(t, v2)
		if f.hit(featuredCategoriesPath) != 1 {
			t.Fatalf("hits within TTL = %d, want 1", f.hit(featuredCategoriesPath))
		}

		// After TTL expires, Steam outage serves labeled stale cache cleanly.
		advance(time.Hour)
		f.reply(featuredCategoriesPath, http.StatusServiceUnavailable, "down")
		v3 := viewAnswer(t, h, nav)
		checkPublicStoreView(t, v3)
		raw3, _ := json.Marshal(v3)
		contains(t, string(raw3), "Special Game 00", english.stale)
		waitForCache(t, func() bool {
			v := viewAnswer(t, h, nav)
			raw, _ := json.Marshal(v)
			return strings.Contains(string(raw), english.message(problemNetwork, true))
		})
		if f.hit(featuredCategoriesPath) != 2 {
			t.Fatalf("hits after TTL expiry = %d, want 2", f.hit(featuredCategoriesPath))
		}
	})

	t.Run("cold failure degrades gracefully without breaking Connect Card or Search", func(t *testing.T) {
		f := newFakeSteam(t, time.Second)
		f.reply(featuredCategoriesPath, http.StatusGatewayTimeout, "timeout")
		h := startPublicSteamHost(t, f, &app{}, t.TempDir(), `{}`)

		for _, tc := range []struct {
			locale    string
			emptyHint string
			retryBtn  string
		}{
			{"en-US", "Steam Store highlights are temporarily unavailable.", "Retry"},
			{"zh-Hans-CN", "Steam 商店精选暂不可用", "重试"},
		} {
			nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: tc.locale}
			v := viewAnswer(t, h, nav)
			checkPublicStoreView(t, v)
			assertNoFields(t, v)
			if len(v.Sections) < 2 || len(v.Sections) > 3 {
				t.Fatalf("%s cold-failure sections = %d, want 2 or 3 (connect card + fallback + optional calendar)", tc.locale, len(v.Sections))
			}
			if v.Search == nil || !hasActionButton(v, setupGuideAction) || !hasActionButton(v, "refresh") {
				t.Fatalf("%s cold failure broke Connect Card or Search", tc.locale)
			}
			raw, _ := json.Marshal(v)
			contains(t, string(raw), tc.emptyHint, tc.retryBtn)

			// Search must still succeed even while highlights are failing!
			searched := act(t, h, nav, v, "search", map[string]string{"q": "synthetic"})
			checkPublicStoreView(t, searched)
			rawSearch, _ := json.Marshal(searched)
			contains(t, string(rawSearch), "Synthetic Adventure", "$3.99")
		}
	})
}

func TestStoreTargetMonitoringRequiresWishlistMembership(t *testing.T) {
	server := newFakeSteam(t, time.Second)
	seedInboxWishlist(t, server, inboxFixtureGame{firstApp, 399, 0, ""})
	server.reply(appDetailsPath, http.StatusOK, `{}`)
	host := startInboxTestHost(t, server, &app{}, time.Now, t.TempDir(), "en", `"inbox_events_enabled":true`)
	nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: "en-US"}
	home := viewAnswer(t, host, nav)
	for _, test := range []struct {
		appID uint32
		want  string
	}{
		{firstApp, "Monitoring"},
		{secondApp, "Saved only"},
	} {
		detail := act(t, host, nav, home, "store-game-"+appIDText(test.appID), nil)
		saved := act(t, host, nav, detail, wishlistTargetSaveAction, map[string]string{wishlistTargetPriceField: "5"})
		raw, err := json.Marshal(saved)
		requireStoreOK(t, err)
		contains(t, string(raw), test.want)
	}
}

func TestPublicStoreGameDetailAndLocalPriceTargetsBilingual(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	f.handle(appDetailsPath, func(w http.ResponseWriter, r *http.Request) {
		cc := strings.ToUpper(r.URL.Query().Get("cc"))
		currency := storeCurrency(cc)
		formatted := "$3.99"
		if currency == "CNY" {
			formatted = "¥29.00"
		}
		finalPrice := 399
		origPrice := 699
		if currency == "CNY" {
			finalPrice = 2900
			origPrice = 5800
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			appIDText(firstApp): map[string]any{
				"success": true,
				"data": map[string]any{
					"steam_appid":       firstApp,
					"name":              "Synthetic Adventure",
					"short_description": "<b>Explore</b> an open-ended <i>synthetic</i> galaxy with friends.",
					"header_image":      fmt.Sprintf("https://%s/store_item_assets/steam/apps/%d/header.jpg?t=42", assetCDNHost, firstApp),
					"is_free":           false,
					"release_date":      map[string]any{"coming_soon": false, "date": "2026-05-01"},
					"platforms":         map[string]any{"windows": true, "mac": true, "linux": false},
					"price_overview": map[string]any{
						"currency":         currency,
						"initial":          origPrice,
						"final":            finalPrice,
						"discount_percent": 40,
						"final_formatted":  formatted,
					},
				},
			},
		})
	})

	dir := t.TempDir()
	h := startPublicSteamHost(t, f, &app{}, dir, `{"country_code":"CN"}`)

	for _, tc := range []struct {
		locale    string
		metBadge  string
		saveLabel string
		clearBtn  string
	}{
		{"en-US", "Target met", "Save target price", "Clear target price"},
		{"zh-Hans-CN", "已达目标价", "保存目标价", "清除目标价"},
	} {
		t.Run(tc.locale, func(t *testing.T) {
			nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: tc.locale}
			home := viewAnswer(t, h, nav)
			checkPublicStoreView(t, home)

			// Search first so we can verify Back preserves the search query.
			searched := act(t, h, nav, home, "search", map[string]string{"q": "synthetic"})
			checkPublicStoreView(t, searched)

			// Open Store game detail sub-view (split layout, collapsed target alert by default).
			detail := act(t, h, nav, searched, storeSection+"-game-"+appIDText(firstApp), nil)
			checkPublicStoreView(t, detail)
			assertNoFields(t, detail)
			if detail.Title != "Synthetic Adventure" {
				t.Fatalf("detail title = %q, want Synthetic Adventure", detail.Title)
			}
			if !hasAction(detail, "back") {
				t.Fatal("Store detail view missing Back action")
			}
			if !hasLink(detail, storeLink(firstApp)) {
				t.Fatalf("Store detail view missing official Store link %s", storeLink(firstApp))
			}
			side := findSectionByKey(detail, "store-side-info")
			if detail.Layout != wire.LayoutSplit || side == nil || side.Pane != wire.PaneSide ||
				len(side.Items) == 0 || side.Items[0].Type != wire.ComponentImage ||
				side.Items[0].Src == nil || side.Items[0].Src.Ref != appHeaderRef(firstApp) {
				t.Fatalf("Store detail view missing compact side-pane cover: layout=%q side=%+v", detail.Layout, side)
			}
			rawDetail, _ := json.Marshal(detail)
			contains(t, string(rawDetail), "Explore an open-ended synthetic galaxy with friends.", "¥29.00", "CN · CNY", "2026-05-01")
			if strings.Contains(string(rawDetail), "<b>") {
				t.Fatal("short description did not strip HTML tags")
			}
			editing := act(t, h, nav, detail, wishlistTargetEditToggleAction, nil)
			editRaw, _ := json.Marshal(editing)
			contains(t, string(editRaw), tc.saveLabel)

			// Invalid price input is cleanly rejected.
			badParams := nav
			badParams.Action, badParams.State, badParams.Values = wishlistTargetSaveAction, editing.State, map[string]string{wishlistTargetPriceField: "0"}
			var badRes wire.ActionResult
			if err := h.Call("ui.action", badParams, &badRes); err == nil {
				t.Fatal("zero target price should be rejected")
			}

			// Save local target price (35.00 CNY >= 29.00 CNY -> immediately met! Collapses cleanly).
			saved := act(t, h, nav, editing, wishlistTargetSaveAction, map[string]string{wishlistTargetPriceField: "35"})
			checkPublicStoreView(t, saved)
			assertNoFields(t, saved)
			rawSaved, _ := json.Marshal(saved)
			contains(t, string(rawSaved), tc.metBadge, "35.00")
			if tc.locale == "en-US" {
				contains(t, string(rawSaved), "Saved only")
			} else {
				contains(t, string(rawSaved), "已保存，未监控")
			}
			savedEdit := act(t, h, nav, saved, wishlistTargetEditToggleAction, nil)
			savedEditRaw, _ := json.Marshal(savedEdit)
			contains(t, string(savedEditRaw), tc.clearBtn)
			if !hasActionButton(savedEdit, wishlistTargetClearAction) {
				t.Fatal("expanded saved detail view missing Clear target price button")
			}

			// Back returns to the search results and preserves the query & shows target hint.
			backToSearch := popTo(t, h, nav, saved, searched)
			checkPublicStoreView(t, backToSearch)
			if backToSearch.Search == nil || backToSearch.Search.Value != "synthetic" {
				t.Fatalf("back from detail lost search query: %+v", backToSearch.Search)
			}
			rawBack, _ := json.Marshal(backToSearch)
			contains(t, string(rawBack), "¥35.00")

			// Reopen detail and clear the local target price.
			reopened := act(t, h, nav, backToSearch, storeSection+"-game-"+appIDText(firstApp), nil)
			cleared := act(t, h, nav, reopened, wishlistTargetClearAction, nil)
			checkPublicStoreView(t, cleared)
			if hasActionButton(cleared, wishlistTargetClearAction) {
				t.Fatal("cleared detail view still has Clear target price button")
			}
		})
	}

	// Verify graceful detail fallback when /api/appdetails fails.
	f.reply(appDetailsPath, http.StatusServiceUnavailable, "unavailable")
	h2 := startPublicSteamHost(t, f, &app{}, t.TempDir(), `{}`)
	nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: "en-US"}
	home := viewAnswer(t, h2, nav)
	fallbackDetail := act(t, h2, nav, home, storeSection+"-game-"+appIDText(firstApp), nil)
	checkPublicStoreView(t, fallbackDetail)
	if fallbackDetail.Title != "Synthetic Adventure" || !hasLink(fallbackDetail, storeLink(firstApp)) || !hasAction(fallbackDetail, "back") {
		t.Fatalf("fallback detail view lost cached title, Store link, or Back action: title=%q", fallbackDetail.Title)
	}
	rawFallback, _ := json.Marshal(fallbackDetail)
	contains(t, string(rawFallback), english.storeUI.detailFallbackNote, "$3.99")
}

func TestPublicStoreServiceConcurrentRaceClean(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	f.reply(appDetailsPath, http.StatusOK, fmt.Sprintf(`{%q:{"success":true,"data":{"steam_appid":%d,"name":"Synthetic Adventure","short_description":"Race test"}}}`, appIDText(firstApp), firstApp))
	svc := newPublicStoreService(f.http, cacheEnv{now: time.Now})

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			r := svc.fetchHighlights(t.Context(), "US", "english", false)
			if r.Data == nil || len(r.Data.Specials) == 0 {
				t.Errorf("concurrent fetchHighlights returned %+v", r)
			}
		})
		wg.Go(func() {
			r := svc.fetchSearch(t.Context(), "synthetic", "US", "english", false)
			if r.Data == nil || len(r.Data.Items) == 0 {
				t.Errorf("concurrent fetchSearch returned %+v", r)
			}
		})
		wg.Go(func() {
			r := svc.fetchGameDetail(t.Context(), firstApp, "US", "english", false)
			if r.Data == nil || r.Data.Name != "Synthetic Adventure" {
				t.Errorf("concurrent fetchGameDetail returned %+v", r)
			}
		})
	}
	wg.Wait()

	// Public target scope isolates cleanly from real SteamID64 accounts.
	store := NewWishlistTargetStore(t.TempDir())
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	if err := store.Set(publicTargetScope, WishlistTarget{AppID: firstApp, Currency: "USD", MaxUnits: 1999, UpdatedAt: now}); err != nil {
		t.Fatalf("public target Set failed: %v", err)
	}
	if err := store.Set(fixtureID, WishlistTarget{AppID: firstApp, Currency: "USD", MaxUnits: 999, UpdatedAt: now}); err != nil {
		t.Fatalf("account target Set failed: %v", err)
	}
	pubTargets, err := store.List(publicTargetScope)
	if err != nil || len(pubTargets) != 1 || pubTargets[firstApp].MaxUnits != 1999 {
		t.Fatalf("public targets = %+v, err=%v", pubTargets, err)
	}
	acctTargets, err := store.List(fixtureID)
	if err != nil || len(acctTargets) != 1 || acctTargets[firstApp].MaxUnits != 999 {
		t.Fatalf("account targets = %+v, err=%v", acctTargets, err)
	}
	// Validate helper edge cases.
	if got := extractStoreAssetPath("https://shared.fastly.steamstatic.com/store_item_assets/steam/apps/570/header.jpg?t=1"); got != "store_item_assets/steam/apps/570/header.jpg" {
		t.Errorf("extractStoreAssetPath valid = %q", got)
	}
	for _, bad := range []string{"", "http://example.com/store_item_assets/steam/apps/570/header.jpg", "https://example.com/other/path.jpg", "https://example.com/store_item_assets/steam/apps/../etc/passwd.jpg"} {
		if got := extractStoreAssetPath(bad); got != "" {
			t.Errorf("extractStoreAssetPath(%q) = %q, want empty", bad, got)
		}
	}
	if !slices.Equal(strings.Split(formatStorePlatforms([]string{"windows", "macos", "linux"}), " · "), []string{"Windows", "macOS", "Linux"}) {
		t.Error("formatStorePlatforms mismatch")
	}
}

func TestOpenSettingsActionReturnsNativeURL(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	h := startPublicSteamHost(t, f, &app{}, t.TempDir(), `{}`)

	for _, locale := range []string{"en-US", "zh-Hans-CN"} {
		t.Run(locale, func(t *testing.T) {
			nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: locale}
			home := viewAnswer(t, h, nav)
			params := nav
			params.Action = openSettingsAction
			params.State = home.State

			var res wire.ActionResult
			if err := h.Call("ui.action", params, &res); err != nil {
				t.Fatalf("open_settings action failed: %v", err)
			}
			if res.OpenURL != "persona://settings/extensions/steam" || res.View != nil {
				t.Fatalf("open_settings returned %+v, want OpenURL=%q and View=nil", res, "persona://settings/extensions/steam")
			}
		})
	}
}

func TestStoreCategoryBrowseQuickFiltersAndSaleCalendarBilingual(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	fixedNow := func() time.Time { return time.Date(2026, time.December, 20, 12, 0, 0, 0, time.UTC) }

	f.handle(featuredCategoriesPath, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"specials": map[string]any{
				"items": []map[string]any{
					{"id": 1001, "type": 0, "name": "Special Deal Quest", "discounted": true, "discount_percent": 50, "original_price": 2000, "final_price": 1000, "currency": "USD"},
					{"id": 1005, "type": 0, "name": "Giveaway Limited", "discounted": true, "discount_percent": 100, "original_price": 1500, "final_price": 0, "currency": "USD"},
				},
			},
			"top_sellers": map[string]any{
				"items": []map[string]any{
					{"id": 1002, "type": 0, "name": "Top Seller Hit", "discounted": false, "discount_percent": 0, "original_price": 3000, "final_price": 3000, "currency": "USD"},
					{"id": 1006, "type": 0, "name": "Free Arena", "discounted": false, "discount_percent": 0, "original_price": 0, "final_price": 0, "currency": "USD"},
				},
			},
			"coming_soon": map[string]any{
				"items": []map[string]any{
					{"id": 1003, "type": 0, "name": "Upcoming Odyssey", "discounted": false, "discount_percent": 0, "original_price": nil, "final_price": 0, "currency": "USD"},
				},
			},
			"new_releases": map[string]any{
				"items": []map[string]any{
					{"id": 1004, "type": 0, "name": "Fresh Launch RPG", "discounted": false, "discount_percent": 0, "original_price": 2499, "final_price": 2499, "currency": "USD"},
				},
			},
		})
	})

	f.handle(storeSearchPath, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("deck_compatibility") != "2,3" {
			t.Errorf("unexpected filtered search query: %s", q.Encode())
		}
		if q.Get("tags") == "" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success":      1,
				"total_count":  1,
				"results_html": `<a class="search_result_row" data-ds-appid="2002" data-ds-itemkey="App_2002"><span class="title">Deck Solo Hit</span></a>`,
			})
			return
		}
		if q.Get("tags") != storeTagCoop {
			t.Errorf("unexpected tag filter in query: %s", q.Encode())
		}
		htmlBody := `<a class="search_result_row" data-ds-appid="2001" data-ds-itemkey="App_2001">
			<span class="title">Deck Co-op Champions</span>
			<span class="platform_img win"></span>
			<div class="search_price_discount_combined" data-price-final="1499">
				<div class="search_discount_block" data-discount="25"></div>
				<div class="discount_final_price">$14.99</div>
			</div>
		</a>`
		_ = json.NewEncoder(w).Encode(map[string]any{
			"success":      1,
			"total_count":  1,
			"results_html": htmlBody,
		})
	})

	h := startTimedPublicSteamHost(t, f, fixedNow, t.TempDir(), `{}`)

	for _, tc := range []struct {
		locale        string
		txt           *text
		activeEvent   string
		activeBadge   string
		upcomingEvent string
	}{
		{"en-US", &english, "Steam Winter Sale 2026", "Active · 16 days left", "Steam Spring Sale 2027"},
		{"zh-Hans-CN", &chinese, "Steam 2026 冬季特卖", "进行中 · 剩 16 天", "Steam 2027 春季特卖"},
	} {
		t.Run(tc.locale, func(t *testing.T) {
			nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: tc.locale}
			home := viewAnswer(t, h, nav)
			checkPublicStoreView(t, home)
			assertNoPlayIconInView(t, "store-hub-"+tc.locale, &home)

			// Verify Sale & Next Fest calendar section (active Winter Sale + upcoming Spring Sale & Next Fest).
			cal := home.Sections[len(home.Sections)-1]
			if cal.Title != tc.txt.storeUI.eventsSection || len(cal.Items) != 3 {
				t.Fatalf("unexpected sale calendar section: %+v", cal)
			}
			calRaw, _ := json.Marshal(cal)
			contains(t, string(calRaw), tc.activeEvent, tc.activeBadge, tc.upcomingEvent, "2026-12-17 – 2027-01-04 (UTC)")

			// Switch through all 5 categories backed by one cached featuredCategories snapshot.
			categories := []struct {
				cat      string
				wantText string
				wantSec  string
			}{
				{storeCatSpecials, "Special Deal Quest", tc.txt.storeUI.specialsSection},
				{storeCatTopSellers, "Top Seller Hit", tc.txt.storeUI.topSellersSection},
				{storeCatComingSoon, "Upcoming Odyssey", tc.txt.storeUI.comingSoonSection},
				{storeCatNewReleases, "Fresh Launch RPG", tc.txt.storeUI.newReleasesSection},
				{storeCatFree, "Giveaway Limited", tc.txt.storeUI.freeSection},
			}
			cur := home
			for _, c := range categories {
				cur = act(t, h, nav, cur, storeCategoryAction, map[string]string{storeCategoryField: c.cat})
				checkPublicStoreView(t, cur)
				assertNoPlayIconInView(t, "cat-"+c.cat+"-"+tc.locale, &cur)
				if cur.Sections[1].Title != c.wantSec {
					t.Fatalf("category %s section title = %q, want %q", c.cat, cur.Sections[1].Title, c.wantSec)
				}
				raw, _ := json.Marshal(cur.Sections[1])
				contains(t, string(raw), c.wantText)
				if c.cat == storeCatComingSoon {
					contains(t, string(raw), tc.txt.wishTarget.comingSoon)
				}
				if c.cat == storeCatFree {
					contains(t, string(raw), "Free Arena", "-100%")
				}
			}

			// Apply Steam Deck + Co-op quick filters.
			deckView := act(t, h, nav, cur, storePlatformAction, map[string]string{storePlatformField: storePlatformDeck})
			// Because we only mock combined deck+coop, immediately switch tag to coop as well:
			filtered := act(t, h, nav, deckView, storeTagAction, map[string]string{storeTagField: storeTagCoop})
			checkPublicStoreView(t, filtered)
			fRaw, _ := json.Marshal(filtered)
			contains(t, string(fRaw), "Deck Co-op Champions", "$14.99", "-25%", tc.txt.storeUI.resetFilters)

			// Reset filters returns to browse highlights cleanly.
			reset := act(t, h, nav, filtered, storeClearSearchAction, nil)
			checkPublicStoreView(t, reset)
			if len(reset.Sections) != 3 {
				t.Fatalf("reset filters sections = %d, want 3", len(reset.Sections))
			}

			// Invalid category, platform, and tag values are rejected cleanly.
			for _, bad := range []struct {
				action string
				values map[string]string
			}{
				{storeCategoryAction, map[string]string{storeCategoryField: "invalid"}},
				{storePlatformAction, map[string]string{storePlatformField: "console"}},
				{storeTagAction, map[string]string{storeTagField: "999999"}},
			} {
				req := nav
				req.Action, req.State, req.Values = bad.action, home.State, bad.values
				var extErr *ext.Error
				if err := h.Call("ui.action", req, nil); !errors.As(err, &extErr) || extErr.Code != "invalid" {
					t.Errorf("expected invalid error for %s %v, got %v", bad.action, bad.values, err)
				}
			}
		})
	}
}

func TestRichInPluginStorePageScreenshotsReviewsMarkdownRequirementsAndRegionalPricesBilingual(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	id := appIDText(firstApp)
	ss1 := artworkPrefix(firstApp) + "hash1/ss_01.600x338.jpg"
	ss2 := artworkPrefix(firstApp) + "hash2/ss_02.600x338.jpg"
	ss3 := artworkPrefix(firstApp) + "hash3/ss_03.600x338.jpg"
	longAbout := "<p>Explore a vast <b>clockwork</b> archipelago with friends.</p><p>" + strings.Repeat("Discover hidden ruins and ancient puzzles across floating islands. ", 25) + "</p>"

	var regionalHits atomic.Int32
	f.handle(appDetailsPath, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("filters") == "price_overview" {
			regionalHits.Add(1)
			cc := strings.ToUpper(q.Get("cc"))
			type quote struct {
				cur, finalFmt, initFmt string
				final, init, disc      int
			}
			quotes := map[string]quote{
				"CN": {"CNY", "¥58.00", "¥98.00", 5800, 9800, 41},
				"HK": {"HKD", "HK$ 75.00", "HK$ 125.00", 7500, 12500, 40},
				"JP": {"JPY", "¥ 1,200", "¥ 2,000", 120000, 200000, 40},
				"US": {"USD", "$11.99", "$19.99", 1199, 1999, 40},
			}
			qt := quotes[cc]
			_ = json.NewEncoder(w).Encode(map[string]any{
				id: map[string]any{
					"success": true,
					"data": map[string]any{
						"price_overview": map[string]any{
							"currency":          qt.cur,
							"initial":           qt.init,
							"final":             qt.final,
							"discount_percent":  qt.disc,
							"initial_formatted": qt.initFmt,
							"final_formatted":   qt.finalFmt,
						},
					},
				},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			id: map[string]any{
				"success": true,
				"data": map[string]any{
					"steam_appid":         firstApp,
					"name":                "Synthetic Adventure",
					"short_description":   "An <b>open-ended</b> sci-fi adventure.",
					"about_the_game":      longAbout,
					"header_image":        assetCDNBase + "/" + artworkPrefix(firstApp) + "header.jpg",
					"developers":          []string{"Clockwork Studio"},
					"publishers":          []string{"Horizon Games"},
					"genres":              []map[string]any{{"id": "1", "description": "Action"}, {"id": "3", "description": "RPG"}},
					"categories":          []map[string]any{{"id": 2, "description": "Single-player"}, {"id": 38, "description": "Online Co-op"}, {"id": 28, "description": "Full controller support"}, {"id": 22, "description": "Steam Achievements"}, {"id": 23, "description": "Steam Cloud"}, {"id": 30, "description": "Steam Workshop"}},
					"platforms":           map[string]any{"windows": true, "mac": true, "linux": true},
					"release_date":        map[string]any{"coming_soon": false, "date": "2026-08-15"},
					"supported_languages": "English<strong>*</strong>, Simplified Chinese, Japanese",
					"pc_requirements": map[string]any{
						"minimum":     "<strong>OS:</strong> Windows 10<br><strong>Memory:</strong> 8 GB RAM",
						"recommended": "<strong>OS:</strong> Windows 11<br><strong>Memory:</strong> 16 GB RAM",
					},
					"dlc": []uint32{5001, 5002},
					"price_overview": map[string]any{
						"currency":         "USD",
						"initial":          1999,
						"final":            1199,
						"discount_percent": 40,
						"final_formatted":  "$11.99",
					},
					"screenshots": []map[string]any{
						{"path_thumbnail": assetCDNBase + "/" + ss1},
						{"path_thumbnail": assetCDNBase + "/" + ss2},
						{"path_thumbnail": assetCDNBase + "/" + ss3},
					},
				},
			},
		})
	})
	f.reply(appReviewsPath+id, http.StatusOK, `{"success":1,"query_summary":{"review_score_desc":"Overwhelmingly Positive","total_positive":950,"total_negative":50,"total_reviews":1000}}`)
	f.handle(storeBrowsePath, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"response": map[string]any{
				"store_items": []map[string]any{
					{"appid": firstApp, "success": 1, "platforms": map[string]any{"steam_deck_compat_category": 3}},
				},
			},
		})
	})

	a := &app{}
	h := startPublicSteamHost(t, f, a, t.TempDir(), `{}`)

	for _, tc := range []struct {
		locale   string
		txt      *text
		wantDeck string
		wantDLC  string
		wantRev  string
	}{
		{"en-US", &english, "Verified", "2 DLCs", "1,000 reviews"},
		{"zh-Hans-CN", &chinese, "已验证", "共 2 个 DLC", "1,000 篇评测"},
	} {
		t.Run(tc.locale, func(t *testing.T) {
			nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: tc.locale}
			home := viewAnswer(t, h, nav)
			detail := act(t, h, nav, home, storeSection+"-game-"+id, nil)
			checkPublicStoreView(t, detail)
			assertNoPlayIconInView(t, "rich-store-"+tc.locale, &detail)

			// Before user clicks regional prices, zero price_overview calls are fired for this locale if first run.
			if tc.locale == "en-US" && regionalHits.Load() != 0 {
				t.Fatalf("regional prices were fetched eagerly before click: hits=%d", regionalHits.Load())
			}

			// On v12 default Overview tab: first screen stays lean (no dumped carousel, long about, or edit form).
			assertNoFields(t, detail)
			if findComponentByKey(detail, "store-screenshots-"+id) != nil || findComponentByKey(detail, "store-about-md-"+id) != nil {
				t.Fatal("v12 Overview tab should not dump About markdown or Screenshots carousel on first screen")
			}
			rawDetail, _ := json.Marshal(detail)
			contains(t, string(rawDetail),
				"$11.99", "95%", "Overwhelmingly Positive", tc.wantRev,
				tc.wantDeck, "2026-08-15",
				"Clockwork Studio", "Horizon Games", "Action · RPG",
				"Windows · macOS · Linux",
				"English*, Simplified Chinese, Japanese", tc.wantDLC,
				tc.txt.storeUI.compareRegionsBtn,
			)

			// Switch to Screenshots tab -> verify screenshot carousel with 3 verified screenshot refs registered in imageProxy.
			mediaTab := act(t, h, nav, detail, storeTabAction, map[string]string{storeTabField: storeTabMedia})
			checkPublicStoreView(t, mediaTab)
			var foundCarousel bool
			for _, sec := range mediaTab.Sections {
				for _, item := range sec.Items {
					if item.Type == wire.ComponentCarousel {
						foundCarousel = true
						if item.Width != wire.TileWidthWide || len(item.Tiles) != 3 {
							t.Fatalf("unexpected screenshot carousel: width=%q tiles=%d", item.Width, len(item.Tiles))
						}
						wantRefs := []string{appScreenshotRef(firstApp, ss1), appScreenshotRef(firstApp, ss2), appScreenshotRef(firstApp, ss3)}
						for i, tile := range item.Tiles {
							if tile.Image == nil || tile.Image.Ref != wantRefs[i] {
								t.Fatalf("tile[%d] ref = %+v, want %q", i, tile.Image, wantRefs[i])
							}
							if _, ok := a.images.resolveCandidates(tile.Image.Ref); !ok {
								t.Fatalf("screenshot ref %q not registered in imageProxy", tile.Image.Ref)
							}
						}
					}
				}
			}
			if !foundCarousel {
				t.Fatal("rich Store media tab missing screenshot ComponentCarousel")
			}

			// Switch to About tab -> verify About markdown, features, and PC system requirements.
			aboutTab := act(t, h, nav, mediaTab, storeTabAction, map[string]string{storeTabField: storeTabAbout})
			checkPublicStoreView(t, aboutTab)
			var foundMarkdown bool
			for _, sec := range aboutTab.Sections {
				for _, item := range sec.Items {
					if item.Type == wire.ComponentMarkdown {
						foundMarkdown = true
					}
				}
			}
			if !foundMarkdown {
				t.Fatal("rich Store about tab missing About ComponentMarkdown")
			}
			aboutRaw, _ := json.Marshal(aboutTab)
			contains(t, string(aboutRaw),
				tc.txt.storeUI.featSinglePlayer, tc.txt.storeUI.featOnlineCoop, tc.txt.storeUI.featControllerFull,
				tc.txt.storeUI.featAchievements, tc.txt.storeUI.featCloud, tc.txt.storeUI.featWorkshop,
				tc.txt.storeUI.pcReqMinimum, "Windows 10", "8 GB RAM",
				tc.txt.storeUI.pcReqRecommended, "Windows 11", "16 GB RAM",
				tc.txt.storeUI.showFullAbout,
			)

			// Expand full About markdown and toggle back.
			expanded := act(t, h, nav, aboutTab, storeAboutToggleAction, nil)
			checkPublicStoreView(t, expanded)
			expRaw, _ := json.Marshal(expanded)
			contains(t, string(expRaw), tc.txt.storeUI.collapseAbout)

			// Trigger on-demand regional price comparison table (CN / HK / JP / US) -> switches cleanly to Overview.
			withRegions := act(t, h, nav, expanded, storeRegionalPricesAction, nil)
			checkPublicStoreView(t, withRegions)
			assertNoPlayIconInView(t, "rich-store-regions-"+tc.locale, &withRegions)
			if regionalHits.Load() < 4 {
				t.Fatalf("expected 4 regional quote requests (CN/HK/JP/US), got %d", regionalHits.Load())
			}
			var foundTable bool
			for _, sec := range withRegions.Sections {
				for _, item := range sec.Items {
					if item.Type == wire.ComponentTable {
						foundTable = true
						if len(item.Columns) != 4 || len(item.Rows) != 4 {
							t.Fatalf("unexpected regional price table: cols=%d rows=%d", len(item.Columns), len(item.Rows))
						}
						if item.Sortable {
							t.Fatal("multi-currency regional table must not enable naive cross-currency client sorting")
						}
					}
				}
			}
			if !foundTable {
				t.Fatal("regional price comparison missing ComponentTable")
			}
			regRaw, _ := json.Marshal(withRegions)
			contains(t, string(regRaw), "¥58.00", "HK$ 75.00", "¥ 1,200", "$11.99", "-41%", tc.txt.storeUI.hideRegionsBtn, tc.txt.storeUI.regionalLocalCurrencyNote)

			// Toggle regional prices off again cleanly.
			hidden := act(t, h, nav, withRegions, storeRegionalPricesAction, nil)
			checkPublicStoreView(t, hidden)
			hiddenRaw, _ := json.Marshal(hidden)
			contains(t, string(hiddenRaw), tc.txt.storeUI.compareRegionsBtn)
			assertHidden(t, string(hiddenRaw), "HK$ 75.00")
		})
	}

	// Verify safeStoreMarkdown gracefully falls back to plain text on bare http:// or www. URLs.
	t.Run("safeStoreMarkdown_non_https_fallback", func(t *testing.T) {
		comp := safeStoreMarkdown("md-test", "Visit http://example.invalid or www.example.invalid for info.")
		if comp.Type != wire.ComponentText {
			t.Fatalf("expected ComponentText fallback for non-https bare URL, got %q", comp.Type)
		}
		checkPublicStoreView(t, wire.View{Title: "Steam", Sections: []wire.Section{{Items: []wire.Component{comp}}}})
	})
}
