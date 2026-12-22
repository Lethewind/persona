package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestWorkspaceFourTabsAndPublicTierBilingual(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	dir := t.TempDir()
	// Pre-seed a met target on firstApp ($3.99 <= $5.00) and a playing backlog status so Overview stats & spotlight shine.
	requireStoreOK(t, NewWishlistTargetStore(dir).Set(fixtureID, WishlistTarget{
		AppID: firstApp, Currency: "USD", MaxUnits: 500, UpdatedAt: time.Now().UTC(),
	}))
	requireStoreOK(t, NewBacklogStore(dir).Set(fixtureID, firstApp, BacklogEntry{Status: BacklogPlaying}))

	h := startTestHost(t, f, fixtureID, "US", dir)

	for _, tc := range []struct {
		locale   string
		txt      *text
		wantTabs []string
	}{
		{"en-US", &english, []string{"Today", "Library", "Wishlist", "Discover"}},
		{"zh-Hans-CN", &chinese, []string{"今天", "游戏库", "愿望单", "发现"}},
	} {
		t.Run("configured/"+tc.locale, func(t *testing.T) {
			nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: tc.locale}
			overview := viewAnswer(t, h, nav)
			assertNoPlayIconInView(t, "overview-"+tc.locale, &overview)
			if len(overview.State) >= 2048 {
				t.Fatalf("pageState too large: %d bytes", len(overview.State))
			}

			if overview.Tabs == nil || overview.Tabs.Name != tabField || overview.Tabs.Value != tabOverview || len(overview.Tabs.Items) != len(tc.wantTabs) {
				t.Fatalf("expected four tabs on Today, got %+v", overview.Tabs)
			}
			for i, want := range tc.wantTabs {
				if overview.Tabs.Items[i].Title != want {
					t.Errorf("tab[%d] title = %q, want %q", i, overview.Tabs.Items[i].Title, want)
				}
			}

			// Verify 4 key stats on Today focus card (Recent 2w, Owned, Wishlist discounted, Playing) and actions.
			if overview.Layout != wire.LayoutColumns || overview.Sections[0].Span != wire.SectionSpanFull {
				t.Fatalf("expected columns layout with full-span top focus card, got layout=%q span=%q", overview.Layout, overview.Sections[0].Span)
			}
			profileStats := overview.Sections[0].Items[1].Stats
			if len(profileStats) != 4 || profileStats[1].Value != "3" || profileStats[3].Value != "2" {
				t.Fatalf("unexpected overview 4-stat grid: %+v", profileStats)
			}
			for _, actionID := range []string{tonightAction, gameNewsAction, "refresh", recapAction} {
				if !hasAction(overview, actionID) {
					t.Errorf("overview missing quick action %q", actionID)
				}
			}

			// Verify Wishlist Deals Spotlight card + "All wishlist" Section.Link switching to Wishlist tab.
			spotlight := findSectionByKey(overview, "today-deals")
			if spotlight == nil || spotlight.Title != tc.txt.overviewUI.dealsSpotlight || spotlight.Link == nil || spotlight.Link.Action.ID != openWishlistAction {
				t.Fatalf("overview missing deals spotlight or view-all-wishlist link: %+v", spotlight)
			}
			fromSpotlight := act(t, h, nav, overview, openWishlistAction, nil)
			if fromSpotlight.Tabs == nil || fromSpotlight.Tabs.Value != tabWishlist {
				t.Fatalf("view-all-wishlist did not switch to wishlist tab: %+v", fromSpotlight.Tabs)
			}

			for _, tab := range []string{tabOverview, tabLibrary, tabWishlist, tabStore} {
				v := act(t, h, nav, overview, tabAction, map[string]string{tabField: tab})
				raw, _ := json.Marshal(v)
				if err := exttest.CheckView(raw, false); err != nil {
					t.Fatalf("tab %s failed exttest.CheckView: %v", tab, err)
				}
				assertNoPlayIconInView(t, "tab-"+tab+"-"+tc.locale, &v)
				if v.Tabs == nil || v.Tabs.Value != tab {
					t.Fatalf("tab switch to %s rendered active tabs %+v", tab, v.Tabs)
				}
				if len(v.State) >= 2048 {
					t.Fatalf("tab %s state exceeds 2048 bytes: %d", tab, len(v.State))
				}
			}

			// Invalid tab action is rejected cleanly.
			bad := nav
			bad.Action, bad.State, bad.Values = tabAction, overview.State, map[string]string{tabField: "bogus"}
			var extErr *ext.Error
			if err := h.Call("ui.action", bad, nil); !errors.As(err, &extErr) || extErr.Code != "invalid" {
				t.Fatalf("invalid tab action was accepted: %v", err)
			}
		})
	}

	t.Run("public_steamid_only", func(t *testing.T) {
		fPub := newFakeSteam(t, time.Second)
		hPub := startPublicSteamHost(t, fPub, &app{}, t.TempDir(), fmt.Sprintf(`{"steam_id":%q,"country_code":"US"}`, fixtureID))
		for _, tc := range []struct {
			locale string
			txt    *text
		}{
			{"en-US", &english},
			{"zh-Hans-CN", &chinese},
		} {
			nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: tc.locale}
			pubOverview := viewAnswer(t, hPub, nav)
			if row := findComponentByKey(pubOverview, gameRecommendAction); row == nil || row.Title != tc.txt.overviewUI.recommend {
				t.Fatalf("public overview missing AI recommendations: %+v", row)
			}
			if pubOverview.Tabs == nil || len(pubOverview.Tabs.Items) != 4 ||
				pubOverview.Tabs.Items[0].Value != tabOverview || pubOverview.Tabs.Items[1].Value != tabLibrary ||
				pubOverview.Tabs.Items[2].Value != tabWishlist || pubOverview.Tabs.Items[3].Value != tabStore {
				t.Fatalf("unexpected public mode tabs: %+v", pubOverview.Tabs)
			}
			pubStore := act(t, hPub, nav, pubOverview, tabAction, map[string]string{tabField: tabStore})
			raw, _ := json.Marshal(pubStore)
			if err := exttest.CheckView(raw, false); err != nil {
				t.Fatalf("public store tab failed exttest.CheckView: %v", err)
			}
			contains(t, string(raw), tc.txt.storeUI.onWishlistBadge, "Synthetic Adventure")
			assertHidden(t, string(raw), tc.txt.storeUI.inLibraryBadge)
		}
		for _, path := range []string{vanityPath, playerPath, ownedPath, recentPath, achievementsPath, friendListPath} {
			if fPub.hit(path) != 0 {
				t.Errorf("public mode unexpectedly hit keyed endpoint %s", path)
			}
		}
	})
}

func TestWorkspaceAccessAndLegacyRoutes(t *testing.T) {
	for _, mode := range []string{"unconfigured", "public", "private", "full"} {
		t.Run(mode, func(t *testing.T) {
			fake := newFakeSteam(t, time.Second)
			var host *exttest.Host
			switch mode {
			case "unconfigured":
				host = startPublicSteamHost(t, fake, &app{}, t.TempDir(), `{}`)
			case "public":
				host = startPublicSteamHost(t, fake, &app{}, t.TempDir(), fmt.Sprintf(`{"steam_id":%q}`, fixtureID))
			default:
				if mode == "private" {
					fake.reply(playerPath, http.StatusOK, fmt.Sprintf(`{"response":{"players":[{"steamid":%q,"communityvisibilitystate":1}]}}`, fixtureID))
				}
				host = startTestHost(t, fake, fixtureID, "US", t.TempDir())
			}
			for _, version := range []int{12, 15} {
				nav := dslNav(version, "en")
				view := viewAnswer(t, host, nav)
				tabs := []string{tabOverview, tabLibrary, tabWishlist, tabStore}
				for tabIndex, tab := range tabs {
					view = act(t, host, nav, view, tabAction, map[string]string{tabField: tab})
					requireStoreOK(t, checkDSLVersion(view, version))
					if view.Tabs == nil || view.Tabs.Value != tab || len(view.Tabs.Items) != len(tabs) {
						t.Fatalf("v%d %s: lost navigation: %+v", version, tab, view.Tabs)
					}
					for index, item := range view.Tabs.Items {
						if item.Value != tabs[index] {
							t.Fatalf("v%d %s: wrong tab order: %+v", version, tab, view.Tabs.Items)
						}
					}
					if mode == "unconfigured" && tab != tabStore {
						header := findComponentByKey(view, "store-connect-header")
						if header == nil || header.Title != view.Tabs.Items[tabIndex].Title || !hasActionButton(view, openSettingsAction) {
							t.Fatalf("v%d %s: missing page-specific setup guidance", version, tab)
						}
					}
					if hasActionButton(view, storageAction) != (tab == tabLibrary) {
						t.Fatalf("v%d %s: storage belongs only in Library management", version, tab)
					}
					if tab == tabOverview || tab == tabLibrary {
						if !hasActionButton(view, topicsAction) || !hasActionButton(view, openTopicPrefix+appIDText(mahjongSoulAppID)) || hasActionButton(view, recapAction) != (mode == "full") {
							t.Fatalf("v%d %s: wrong guide or recap shortcuts", version, tab)
						}
					}
				}
				nav.State = `{"tab":"topics"}`
				guides := viewAnswer(t, host, nav)
				if guides.Tabs != nil || findTileByKey(guides, "topics-featured-grid", "topic-tile-1329410") == nil {
					t.Fatal("legacy topics route lost its gallery")
				}
				nav.State = `{"tab":"insights","insights_view":"achievements"}`
				insights := viewAnswer(t, host, nav)
				if mode == "public" || mode == "unconfigured" {
					if insights.Tabs == nil || insights.Tabs.Value != tabLibrary || !hasActionButton(insights, openSettingsAction) {
						t.Fatal("legacy insights needs a Library setup path without an API key")
					}
				} else if segment := findComponentByKey(insights, "insights-subview"); segment == nil || segment.Value != insightsViewAchievements {
					t.Fatal("legacy insights lost the active subview")
				}
			}
			if mode != "full" && (fake.hit(ownedPath) != 0 || fake.hit(recentPath) != 0) {
				t.Fatal("limited access should not query personal games")
			}
		})
	}
}

func TestGameRecommendComposeBilingual(t *testing.T) {
	var manifestDoc wire.Manifest
	requireStoreOK(t, json.Unmarshal(manifest, &manifestDoc))
	var storeURL, libraryURL string
	for _, prompt := range manifestDoc.Contributes.Prompts {
		if prompt.Kind != "quick" {
			continue
		}
		switch prompt.ID {
		case "steam-game-recommend":
			contains(t, prompt.Text, "搜索 Steam 商店", "排除已拥有")
			storeURL = topicComposeURL(prompt.ID, prompt.Text)
		case "steam-library-recommend":
			contains(t, prompt.Text, "已拥有", "steam_tonight_pick", "steam_library")
			assertHidden(t, prompt.Text, "steam-game-discovery", "排除已拥有", "steam_store_search")
			libraryURL = topicComposeURL(prompt.ID, prompt.Text)
		}
	}
	if storeURL == "" || libraryURL == "" {
		t.Fatal("missing Store or library quick prompt")
	}
	for _, enabled := range []bool{true, false} {
		f := newFakeSteam(t, time.Second)
		cfg := fmt.Sprintf(`{"steam_id":%q,"country_code":"US","discovery_tools_enabled":%t}`, fixtureID, enabled)
		steam := &app{}
		host := startCacheHost(t, steam, f.http, f.key, t.TempDir(), cfg, time.Now)
		active := ActiveTopicContext{Kind: "topic_build", AppID: firstApp}
		requireStoreOK(t, steam.stores.topics.SetContext(active, time.Now()))
		for _, tc := range []struct {
			locale, overviewTitle, tonightTitle, storeTitle, ready, disabled string
		}{
			{"en-US", "Discover new games with AI", "Ask AI to pick from your library", "Find new games on Steam with AI", "a new Persona conversation", "Research tools are off"},
			{"zh-Hans", "让 AI 发现新游戏", "让 AI 从我的游戏库里挑", "让 AI 在商店找新游戏", "打开全新 Persona 对话", "调研工具已关闭"},
		} {
			t.Run(fmt.Sprintf("%s/discovery=%t", tc.locale, enabled), func(t *testing.T) {
				nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: tc.locale}
				check := func(view wire.View, key, title, wantURL string) {
					t.Helper()
					row := findComponentByKey(view, key)
					if row == nil || row.Type != wire.ComponentRow || row.Title != title || row.Badge == nil || row.Badge.Text != "AI" || row.Action == nil {
						t.Fatalf("expected AI entry %q, got %+v", title, row)
					}
					if !enabled && key == gameRecommendAction {
						contains(t, row.Subtitle, tc.disabled)
						wantURL = steamSettingsURL
					} else {
						contains(t, row.Subtitle, tc.ready)
					}
					result := actionResult(t, host, nav, view, row.Action.ID, nil)
					if result.OpenURL != wantURL || result.View != nil {
						t.Fatalf("%q should open %q, got %+v", title, wantURL, result)
					}
				}
				overview := viewAnswer(t, host, nav)
				check(overview, gameRecommendAction, tc.overviewTitle, storeURL)
				tonight := act(t, host, nav, overview, tonightAction, nil)
				check(tonight, "library-recommend", tc.tonightTitle, libraryURL)
				if findComponentByKey(tonight, gameRecommendAction) != nil {
					t.Fatal("Tonight still offers the exclude-owned prompt")
				}
				store := act(t, host, nav, overview, tabAction, map[string]string{tabField: tabStore})
				check(store, gameRecommendAction, tc.storeTitle, storeURL)
				check(act(t, host, nav, store, "search", map[string]string{"q": "adventure"}), gameRecommendAction, tc.storeTitle, storeURL)
				context, err := steam.stores.topics.Context()
				requireStoreOK(t, err)
				if context == nil || context.Kind != active.Kind || context.AppID != active.AppID {
					t.Fatalf("recommendations changed the active topic: %+v", context)
				}
			})
		}
	}
}

func TestLibraryMultiDimensionFiltersBilingual(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	games := []game{
		{AppID: 501, Name: "Playing Hero", PlaytimeForever: 300},
		{AppID: 502, Name: "Completed Classic", PlaytimeForever: 1200},
		{AppID: 503, Name: "Paused Tactics", PlaytimeForever: 180},
		{AppID: 504, Name: "Dropped Grind", PlaytimeForever: 90},
		{AppID: 505, Name: "Want Queued", PlaytimeForever: 0},
		{AppID: 506, Name: "Unmarked Gem", PlaytimeForever: 45},
	}
	payload, _ := json.Marshal(map[string]any{"response": map[string]any{"game_count": len(games), "games": games}})
	f.reply(ownedPath, http.StatusOK, string(payload))
	f.reply(recentPath, http.StatusOK, `{"response":{"total_count":0}}`)
	f.reply(wishlistPath, http.StatusOK, `{"response":{"items":[]}}`)

	dir := t.TempDir()
	store := NewBacklogStore(dir)
	requireStoreOK(t, store.Set(fixtureID, 501, BacklogEntry{Status: BacklogPlaying, Rating: 5, Tags: []string{"co-op", "rpg"}}))
	requireStoreOK(t, store.Set(fixtureID, 502, BacklogEntry{Status: BacklogCompleted, Rating: 4, Tags: []string{"rpg"}}))
	requireStoreOK(t, store.Set(fixtureID, 503, BacklogEntry{Status: BacklogPaused, Rating: 3, Tags: []string{"solo"}}))
	requireStoreOK(t, store.Set(fixtureID, 504, BacklogEntry{Status: BacklogDropped, Rating: 2}))
	requireStoreOK(t, store.Set(fixtureID, 505, BacklogEntry{Status: BacklogQueued}))
	// 506 is unmarked, unrated, no tags.

	h := startTestHost(t, f, fixtureID, "US", dir)

	for _, tc := range []struct {
		locale string
		txt    *text
	}{
		{"en-US", &english},
		{"zh-Hans", &chinese},
	} {
		t.Run(tc.locale, func(t *testing.T) {
			nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: tc.locale}
			overview := viewAnswer(t, h, nav)
			lib := act(t, h, nav, overview, tabAction, map[string]string{tabField: tabLibrary})

			rowTitles := func(v wire.View) []string {
				rows := componentRows(v.Sections[0])
				titles := make([]string, len(rows))
				for i, r := range rows {
					titles[i] = r.Title
				}
				return titles
			}

			if len(rowTitles(lib)) != 6 {
				t.Fatalf("expected all 6 games initially, got %v", rowTitles(lib))
			}

			// Verify Rating filter segmented control: Rated (4 games) and 4★+ (2 games).
			rated := act(t, h, nav, lib, ratingFilterAction, map[string]string{ratingFilterField: ratingFilterRated})
			if len(rowTitles(rated)) != 4 {
				t.Fatalf("rated filter = %v, want 4 games", rowTitles(rated))
			}
			fourPlus := act(t, h, nav, rated, ratingFilterAction, map[string]string{ratingFilterField: ratingFilter4Plus})
			if got := rowTitles(fourPlus); !slices.Equal(got, []string{"Completed Classic", "Playing Hero"}) {
				t.Fatalf("4★+ filter = %v, want [Completed Classic, Playing Hero]", got)
			}

			// Backlog status filters via form submit (libraryFilterAction).
			for _, bf := range []struct {
				filter string
				want   []string
			}{
				{backlogFilterPlaying, []string{"Playing Hero"}},
				{backlogFilterCompleted, []string{"Completed Classic"}},
				{backlogFilterPaused, []string{"Paused Tactics", "Dropped Grind"}},
				{backlogFilterWant, []string{"Want Queued"}},
				{backlogFilterUnmarked, []string{"Unmarked Gem"}},
			} {
				filtered := act(t, h, nav, lib, libraryFilterAction, map[string]string{backlogFilterField: bf.filter})
				if got := rowTitles(filtered); !slices.Equal(got, bf.want) {
					t.Errorf("backlog_filter=%s got %v, want %v", bf.filter, got, bf.want)
				}
			}

			// Tag filter (combined with rating filter).
			byTag := act(t, h, nav, lib, libraryFilterAction, map[string]string{backlogFilterField: backlogFilterAll, tagFilterField: "rpg"})
			if got := rowTitles(byTag); !slices.Equal(got, []string{"Completed Classic", "Playing Hero"}) {
				t.Fatalf("tag=rpg got %v, want [Completed Classic, Playing Hero]", got)
			}
			byTagAndStatus := act(t, h, nav, byTag, libraryFilterAction, map[string]string{backlogFilterField: backlogFilterPlaying, tagFilterField: "rpg"})
			if got := rowTitles(byTagAndStatus); !slices.Equal(got, []string{"Playing Hero"}) {
				t.Fatalf("tag=rpg + playing got %v, want [Playing Hero]", got)
			}

			// Reset filters button restores all 6 games.
			reset := act(t, h, nav, byTagAndStatus, libraryFilterClear, nil)
			if len(rowTitles(reset)) != 6 {
				t.Fatalf("reset filters did not restore all 6 games: %v", rowTitles(reset))
			}

			// Reject invalid rating and backlog filter values.
			for _, badCall := range []struct {
				action string
				values map[string]string
			}{
				{ratingFilterAction, map[string]string{ratingFilterField: "5only"}},
				{backlogFilterAction, map[string]string{backlogFilterField: "unknown"}},
			} {
				req := nav
				req.Action, req.State, req.Values = badCall.action, lib.State, badCall.values
				var extErr *ext.Error
				if err := h.Call("ui.action", req, nil); !errors.As(err, &extErr) || extErr.Code != "invalid" {
					t.Errorf("expected invalid error for %s %v, got %v", badCall.action, badCall.values, err)
				}
			}
		})
	}

	// Verify tag choice field is omitted when user has no tags on any library game.
	t.Run("tag_filter_hidden_without_tags", func(t *testing.T) {
		hNoTags := startTestHost(t, f, fixtureID, "US", t.TempDir())
		nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: "en"}
		lib := act(t, hNoTags, nav, viewAnswer(t, hNoTags, nav), tabAction, map[string]string{tabField: tabLibrary})
		raw, _ := json.Marshal(lib.Sections[0])
		assertHidden(t, string(raw), `"name":"tag_filter"`)
	})
}

func TestTonightPickInteractiveSubViewBilingual(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	games := []game{
		{AppID: 601, Name: "Active Campaign", PlaytimeForever: 400, Playtime2Weeks: 90},
		{AppID: 602, Name: "Queued Backlog", PlaytimeForever: 0},
		{AppID: 603, Name: "Quick Arcade", PlaytimeForever: 25},
		{AppID: 604, Name: "Hidden Gem", PlaytimeForever: 55},
	}
	payload, _ := json.Marshal(map[string]any{"response": map[string]any{"game_count": len(games), "games": games}})
	f.reply(ownedPath, http.StatusOK, string(payload))
	f.reply(recentPath, http.StatusOK, `{"response":{"total_count":1,"games":[{"appid":601,"name":"Active Campaign","playtime_2weeks":90,"playtime_forever":400}]}}`)
	f.reply(wishlistPath, http.StatusOK, `{"response":{"items":[]}}`)

	dir := t.TempDir()
	store := NewBacklogStore(dir)
	requireStoreOK(t, store.Set(fixtureID, 601, BacklogEntry{Status: BacklogPlaying}))
	requireStoreOK(t, store.Set(fixtureID, 602, BacklogEntry{Status: BacklogQueued}))

	steam := &app{}
	h := startCacheHost(t, steam, f.http, f.key, dir, fmt.Sprintf(`{"steam_id":%q,"country_code":"US"}`, fixtureID), time.Now)

	for _, tc := range []struct {
		locale string
		txt    *text
	}{
		{"en-US", &english},
		{"zh-Hans", &chinese},
	} {
		t.Run(tc.locale, func(t *testing.T) {
			nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: tc.locale}
			overview := viewAnswer(t, h, nav)

			// Also verify Library tab exposes Tonight's Pick entry.
			lib := act(t, h, nav, overview, tabAction, map[string]string{tabField: tabLibrary})
			if lib.Sections[0].Link == nil || lib.Sections[0].Link.Action.ID != tonightAction {
				t.Fatalf("library tab missing Tonight's Pick link: %+v", lib.Sections[0].Link)
			}

			// Open Tonight's Pick from Overview.
			tp := act(t, h, nav, overview, tonightAction, nil)
			raw, _ := json.Marshal(tp)
			if err := exttest.CheckView(raw, false); err != nil {
				t.Fatalf("tonight view failed exttest.CheckView: %v", err)
			}
			assertNoPlayIconInView(t, "tonight-"+tc.locale, &tp)
			if tp.Title != tc.txt.tonight.title {
				t.Fatalf("tonight title = %q, want %q", tp.Title, tc.txt.tonight.title)
			}

			// Default mood (continue) should rank Active Campaign #1.
			picks := componentRows(tp.Sections[1])
			if len(picks) != 3 || !strings.Contains(picks[0].Title, "Active Campaign") || picks[0].Thumbnail == nil {
				t.Fatalf("continue mood did not rank Active Campaign #1 with thumbnail: %+v", picks)
			}

			// Switch mood to Backlog -> Queued Backlog ranks #1.
			tp = act(t, h, nav, tp, tonightMoodAction, map[string]string{tonightMoodField: tonightMoodBacklog})
			picks = componentRows(tp.Sections[1])
			if len(picks) == 0 || !strings.Contains(picks[0].Title, "Queued Backlog") {
				t.Fatalf("backlog mood did not rank Queued Backlog #1: %+v", picks)
			}

			// Switch time budget to 30m and mood to Short -> Quick Arcade (25m <= 30m) ranks #1.
			tp = act(t, h, nav, tp, tonightBudgetAction, map[string]string{tonightBudgetField: tonightBudget30m})
			tp = act(t, h, nav, tp, tonightMoodAction, map[string]string{tonightMoodField: tonightMoodShort})
			picks = componentRows(tp.Sections[1])
			if len(picks) == 0 || !strings.Contains(picks[0].Title, "Quick Arcade") {
				t.Fatalf("30m + short mood did not rank Quick Arcade #1: %+v", picks)
			}

			// Switch time budget to 3h+ and mood to Fresh -> Hidden Gem (alphabetically before Quick Arcade, both tried < 2h and fitting budget) ranks #1.
			tp = act(t, h, nav, tp, tonightBudgetAction, map[string]string{tonightBudgetField: tonightBudget3h})
			tp = act(t, h, nav, tp, tonightMoodAction, map[string]string{tonightMoodField: tonightMoodFresh})
			picks = componentRows(tp.Sections[1])
			if len(picks) == 0 || !strings.Contains(picks[0].Title, "Hidden Gem") {
				t.Fatalf("fresh mood did not rank Hidden Gem #1: %+v", picks)
			}

			// Click top pick -> opens Game Detail -> Back returns to Tonight's Pick preserving 3h+ + Fresh!
			detail := act(t, h, nav, tp, picks[0].Action.ID, nil)
			if detail.Title != "Hidden Gem" {
				t.Fatalf("pick click opened %q, want Hidden Gem", detail.Title)
			}
			backToTonight := popTo(t, h, nav, detail, tp)
			if backToTonight.Title != tc.txt.tonight.title ||
				backToTonight.Sections[0].Items[2].Value != tonightBudget3h ||
				backToTonight.Sections[0].Items[3].Value != tonightMoodFresh {
				t.Fatalf("back from game detail did not restore Tonight's Pick controls: %+v", backToTonight.Sections[0])
			}

			// Back again returns to Overview.
			backToOverview := act(t, h, nav, backToTonight, "back", nil)
			if backToOverview.Tabs == nil || backToOverview.Tabs.Value != tabOverview {
				t.Fatalf("back from Tonight's Pick did not return to overview: %+v", backToOverview.Tabs)
			}

			// Verify UI v15 zero-roundtrip local filtering, strict budget bounds, and shuffle preserving client selection.
			nav15 := dslNav(15, tc.locale)
			tp15 := detailActionView(t, steam, nav15, viewAnswer(t, h, nav15), tonightAction, nil)
			requireStoreOK(t, checkDSLVersion(tp15, 15))
			modelBytes, err := json.Marshal(tp15.Model)
			requireStoreOK(t, err)
			if len(modelBytes) > 1024 {
				t.Fatalf("v15 tonight model unexpectedly large: %d bytes", len(modelBytes))
			}
			if total := countWireSectionItems(tp15.Sections); total > v15LocalMultiTabItemBudget {
				t.Fatalf("v15 tonight item count %d exceeds budget %d", total, v15LocalMultiTabItemBudget)
			}
			visiblePickTitle := func(v wire.View, b, m string) string {
				t.Helper()
				var matched []wire.Section
				for _, sec := range v.Sections {
					if sec.Visible == nil {
						continue
					}
					val, evalErr := wire.EvalExpr(*sec.Visible, map[string]any{tonightBudgetField: b, tonightMoodField: m})
					requireStoreOK(t, evalErr)
					if show, _ := val.(bool); show {
						matched = append(matched, sec)
					}
				}
				if len(matched) != 1 {
					t.Fatalf("expected 1 visible section for (%s,%s), got %d", b, m, len(matched))
				}
				rows := componentRows(matched[0])
				if len(rows) == 0 {
					return ""
				}
				return rows[0].Title
			}
			if got := visiblePickTitle(tp15, tonightBudget2h, tonightMoodContinue); !strings.Contains(got, "Active Campaign") {
				t.Fatalf("v15 continue top pick = %q, want Active Campaign", got)
			}
			if got := visiblePickTitle(tp15, tonightBudget2h, tonightMoodBacklog); !strings.Contains(got, "Queued Backlog") {
				t.Fatalf("v15 backlog top pick = %q, want Queued Backlog", got)
			}
			if got := visiblePickTitle(tp15, tonightBudget30m, tonightMoodShort); !strings.Contains(got, "Quick Arcade") {
				t.Fatalf("v15 30m+short top pick = %q, want Quick Arcade", got)
			}
			if got := visiblePickTitle(tp15, tonightBudget3h, tonightMoodFresh); !strings.Contains(got, "Hidden Gem") {
				t.Fatalf("v15 3h+fresh top pick = %q, want Hidden Gem", got)
			}
			shuffleBtn := findComponentByKey(tp15, "tonight-shuffle")
			if shuffleBtn == nil || shuffleBtn.Action == nil || shuffleBtn.Action.ID != tonightShuffleAction || len(shuffleBtn.Action.ValueBindings) != 2 {
				t.Fatalf("v15 tonight missing shuffle button with budget/mood bindings: %+v", shuffleBtn)
			}
			shuffled := detailActionView(t, steam, nav15, tp15, tonightShuffleAction, map[string]string{
				tonightBudgetField: tonightBudget30m,
				tonightMoodField:   tonightMoodShort,
			})
			requireStoreOK(t, checkDSLVersion(shuffled, 15))
			if got := visiblePickTitle(shuffled, tonightBudget30m, tonightMoodShort); strings.Contains(got, "Quick Arcade") {
				t.Fatalf("v15 shuffle did not advance batch for 30m+short: still got %q", got)
			}
		})
	}
}

func TestConfiguredStoreTabOwnershipBadgesAndTargetsBilingual(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	// Owned games: firstApp (Synthetic Adventure). Wishlist: secondApp (Zeta Rally).
	// Store highlights: Specials has firstApp (owned), Top Sellers has secondApp (wishlisted) + unowned App 999.
	f.reply(ownedPath, http.StatusOK, fmt.Sprintf(`{"response":{"game_count":1,"games":[{"appid":%d,"name":"Synthetic Adventure","playtime_forever":120}]}}`, firstApp))
	f.reply(wishlistPath, http.StatusOK, fmt.Sprintf(`{"response":{"items":[{"appid":%d,"priority":1}]}}`, secondApp))
	f.handle(featuredCategoriesPath, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"specials": map[string]any{
				"items": []map[string]any{
					{"id": firstApp, "type": 0, "name": "Synthetic Adventure", "discounted": true, "discount_percent": 40, "original_price": 699, "final_price": 399, "currency": "USD"},
				},
			},
			"top_sellers": map[string]any{
				"items": []map[string]any{
					{"id": secondApp, "type": 0, "name": "Zeta Rally", "discounted": false, "discount_percent": 0, "original_price": 699, "final_price": 699, "currency": "USD"},
					{"id": 999, "type": 0, "name": "Brand New Release", "discounted": true, "discount_percent": 25, "original_price": 2000, "final_price": 1500, "currency": "USD"},
				},
			},
		})
	})
	f.handle(appDetailsPath, func(w http.ResponseWriter, r *http.Request) {
		id := r.URL.Query().Get("appids")
		_, _ = fmt.Fprintf(w, `{%q:{"success":true,"data":{"steam_appid":%s,"name":"Zeta Rally","short_description":"Fast rally racing.","is_free":false,"price_overview":{"currency":"USD","initial":699,"final":699,"discount_percent":0,"final_formatted":"$6.99"}}}}`, id, id)
	})

	dir := t.TempDir()
	steam := &app{}
	h := startCacheHost(t, steam, f.http, f.key, dir, fmt.Sprintf(`{"steam_id":%q,"country_code":"US"}`, fixtureID), time.Now)

	for _, tc := range []struct {
		locale string
		txt    *text
	}{
		{"en-US", &english},
		{"zh-Hans", &chinese},
	} {
		t.Run(tc.locale, func(t *testing.T) {
			nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: tc.locale}
			overview := viewAnswer(t, h, nav)

			// Seed a library search query first to verify Store search is isolated from Library search.
			lib := act(t, h, nav, overview, tabAction, map[string]string{tabField: tabLibrary})
			lib = act(t, h, nav, lib, "search", map[string]string{"q": "Synthetic"})

			// Switch to Store tab.
			storeTab := act(t, h, nav, lib, tabAction, map[string]string{tabField: tabStore})
			raw, _ := json.Marshal(storeTab)
			if err := exttest.CheckView(raw, false); err != nil {
				t.Fatalf("configured store tab failed exttest.CheckView: %v", err)
			}
			// firstApp should have "In Library" in Specials; switching to Top Sellers shows secondApp "On Wishlist" and 999 "-25%".
			specialRows := storeGameRows(storeTab.Sections[0])
			if len(specialRows) != 1 || specialRows[0].Badge == nil || specialRows[0].Badge.Text != tc.txt.storeUI.inLibraryBadge {
				t.Fatalf("owned store item missing In Library badge: %+v", specialRows)
			}
			topSellersTab := act(t, h, nav, storeTab, storeCategoryAction, map[string]string{storeCategoryField: storeCatTopSellers})
			topRows := storeGameRows(topSellersTab.Sections[0])
			if len(topRows) != 2 {
				t.Fatalf("top sellers rows = %d, want 2: %+v", len(topRows), topRows)
			}
			wishStoreRow := topRows[0]
			if wishStoreRow.Badge == nil || wishStoreRow.Badge.Text != tc.txt.storeUI.onWishlistBadge {
				t.Fatalf("wishlisted store item missing On Wishlist badge: %+v", wishStoreRow)
			}
			unownedRow := topRows[1]
			if unownedRow.Badge == nil || unownedRow.Badge.Text != "-25%" {
				t.Fatalf("unowned store item should keep discount badge -25%%: %+v", unownedRow)
			}

			// Search in Store tab and verify Library search stays intact.
			searched := act(t, h, nav, storeTab, "search", map[string]string{"q": "adventure"})
			sRaw, _ := json.Marshal(searched)
			contains(t, string(sRaw), "Synthetic Adventure", tc.txt.storeUI.inLibraryBadge)
			backToLib := act(t, h, nav, searched, tabAction, map[string]string{tabField: tabLibrary})
			if backToLib.Search == nil || backToLib.Search.Value != "Synthetic" {
				t.Fatalf("store search clobbered library search: %+v", backToLib.Search)
			}

			// Open Store detail for wishlisted secondApp and save account-scoped target price.
			detail := act(t, h, nav, storeTab, wishStoreRow.Action.ID, nil)
			dRaw, _ := json.Marshal(detail)
			if err := exttest.CheckView(dRaw, false); err != nil {
				t.Fatalf("configured store detail failed exttest.CheckView: %v", err)
			}
			contains(t, string(dRaw), tc.txt.storeUI.onWishlistBadge, tc.txt.storeUI.ownershipWishlistNote)
			saved := act(t, h, nav, detail, wishlistTargetSaveAction, map[string]string{wishlistTargetPriceField: "5.50"})
			if got, ok, err := NewWishlistTargetStore(dir).Get(fixtureID, secondApp); err != nil || !ok || got.MaxUnits != 550 {
				t.Fatalf("store detail did not save account-scoped target: %+v, ok=%t, err=%v", got, ok, err)
			}
			_ = act(t, h, nav, saved, wishlistTargetClearAction, nil)
		})
	}
}

func TestFriendsRadarClickableCoopOverlapViewBilingual(t *testing.T) {
	friendPublic := syntheticFriendID(1)
	friendPrivate := syntheticFriendID(2)
	key := "synthetic-friends-ui-key"

	client := newFriendsClient(t, key, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case friendListPath:
			sendFriendList(t, w, r, []string{friendPublic, friendPrivate})
		case playerPath:
			ids := r.URL.Query().Get("steamids")
			if ids == fixtureID {
				_, _ = fmt.Fprintf(w, `{"response":{"players":[{"steamid":%q,"personaname":"Self Player","communityvisibilitystate":3,"personastate":1}]}}`, fixtureID)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"response": map[string]any{"players": []map[string]any{
				{"steamid": friendPublic, "personaname": "Coop Buddy", "communityvisibilitystate": 3, "personastate": 1, "gameid": appIDText(firstApp), "gameextrainfo": "Coop Quest"},
				{"steamid": friendPrivate, "personaname": "Private Pal", "communityvisibilitystate": 3, "personastate": 1},
			}}})
		case ownedPath:
			switch r.URL.Query().Get("steamid") {
			case fixtureID:
				sendFriendGames(w, []game{
					{AppID: firstApp, Name: "Coop Quest", PlaytimeForever: 240},
					{AppID: secondApp, Name: "Solo Story", PlaytimeForever: 100},
				})
			case friendPublic:
				sendFriendGames(w, []game{
					{AppID: firstApp, Name: "Coop Quest", PlaytimeForever: 180},
					{AppID: secondApp, Name: "Solo Story", PlaytimeForever: 50},
				})
			default:
				_, _ = fmt.Fprint(w, `{"response":{}}`)
			}
		case recentPath:
			_, _ = fmt.Fprint(w, `{"response":{"total_count":0}}`)
		case wishlistPath:
			_, _ = fmt.Fprint(w, `{"response":{"items":[]}}`)
		case storeBrowsePath:
			sendFriendCategories(w, []uint32{firstApp, secondApp}, map[uint32][]int{
				firstApp:  {1, 38}, // Multi-player, Online Co-op
				secondApp: {2},     // Single-player only -> excluded by coop_only
			})
		default:
			http.NotFound(w, r)
		}
	})

	steam := &app{}
	h := startCacheHost(t, steam, client, key, t.TempDir(), fmt.Sprintf(`{"steam_id":%q,"friends_radar_enabled":true}`, fixtureID), time.Now)

	for _, tc := range []struct {
		locale string
		txt    *text
	}{
		{"en-US", &english},
		{"zh-Hans", &chinese},
	} {
		t.Run(tc.locale, func(t *testing.T) {
			nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: tc.locale}
			overview := viewAnswer(t, h, nav)
			radar := findSectionByKey(overview, "today-friends")
			if radar == nil || radar.Title != tc.txt.coopUI.friendsRadarTitle || len(radar.Items) != 2 {
				t.Fatalf("unexpected friends radar section: %+v", radar)
			}

			coopView := act(t, h, nav, overview, friendCoopPrefix+friendPublic, nil)
			raw, _ := json.Marshal(coopView)
			if err := exttest.CheckView(raw, false); err != nil {
				t.Fatalf("coop view failed exttest.CheckView: %v", err)
			}
			assertNoPlayIconInView(t, "coop-"+tc.locale, &coopView)
			contains(t, string(raw), "Coop Buddy", "Coop Quest", tc.txt.coopUI.modeOnlineCoop, tc.txt.coopUI.everyonePlayed)
			contains(t, string(raw), "Solo Story", tc.txt.coopUI.solo)
			multi := act(t, h, nav, coopView, coopModeAction, map[string]string{coopModeModelKey: coopModeMultiplayer})
			if findComponentByKey(multi, "coop-game-"+appIDText(secondApp)) != nil {
				t.Fatal("single-player game in multiplayer filter")
			}
			for _, version := range []int{12, 15} {
				clientNav := dslNav(version, tc.locale)
				row := findComponentByKey(coopView, "coop-game-"+appIDText(firstApp))
				detail := pushedView(t, h, clientNav, actionResult(t, h, clientNav, coopView, row.Action.ID, nil))
				if result := actionResult(t, h, clientNav, detail, "back", nil); !result.Pop {
					t.Fatal("expected detail pop")
				}
				clientNav.State = coopView.State
				back, err := steam.render(t.Context(), &ext.UIRequest{UIParams: clientNav})
				requireStoreOK(t, err)
				requireStoreOK(t, checkDSLVersion(*back, version))
				var restored pageState
				requireStoreOK(t, json.Unmarshal([]byte(back.State), &restored))
				if detail.Title != "Coop Quest" || restored.FriendCoopID != friendPublic || !strings.Contains(back.Title, "Coop Buddy") || findComponentByKey(*back, row.Key) == nil {
					t.Fatalf("v%d: Back lost the selected friend or shared game: %s", version, back.State)
				}
			}

			// Click private friend -> graceful private library notice.
			privView := act(t, h, nav, overview, friendCoopPrefix+friendPrivate, nil)
			privRaw, _ := json.Marshal(privView)
			if err := exttest.CheckView(privRaw, false); err != nil {
				t.Fatalf("private friend coop view failed exttest.CheckView: %v", err)
			}
			contains(t, string(privRaw), "Private Pal", tc.txt.coopUI.privateLibrary)
		})
	}
}

func TestEnrichedGameDetailAchievementsAndSingleGameNewsBilingual(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	f.reply(achievementsPath, http.StatusOK, `{"playerstats":{"success":true,"gameName":"Synthetic Adventure","achievements":[
		{"apiname":"ACH_EASY_1","achieved":0,"unlocktime":0},
		{"apiname":"ACH_EASY_2","achieved":0,"unlocktime":0},
		{"apiname":"ACH_HIDDEN","achieved":0,"unlocktime":0},
		{"apiname":"ACH_DONE_OLD","achieved":1,"unlocktime":1700000000},
		{"apiname":"ACH_DONE_NEW","achieved":1,"unlocktime":1730000000}
	]}}`)
	f.reply(globalAchievementsPath, http.StatusOK, `{"achievementpercentages":{"achievements":[
		{"name":"ACH_EASY_1","percent":85.5},
		{"name":"ACH_EASY_2","percent":42.0},
		{"name":"ACH_HIDDEN","percent":65.0},
		{"name":"ACH_DONE_OLD","percent":90.0},
		{"name":"ACH_DONE_NEW","percent":12.3}
	]}}`)
	f.reply(keyAchievementSchema, http.StatusOK, `{"game":{"gameName":"Synthetic Adventure","availableGameStats":{"achievements":[
		{"name":"ACH_EASY_1","displayName":"First Steps","description":"Complete the tutorial","hidden":0},
		{"name":"ACH_EASY_2","displayName":"Explorer","description":"Visit 5 zones","hidden":0},
		{"name":"ACH_HIDDEN","displayName":"SECRET_SPOILER_NAME","description":"SECRET_SPOILER_DESC","hidden":1},
		{"name":"ACH_DONE_OLD","displayName":"Warmup","description":"Start a run","hidden":0},
		{"name":"ACH_DONE_NEW","displayName":"Boss Slayer","description":"Defeat the final boss","hidden":0}
	]}}}`)
	f.handle(newsForAppPath, func(w http.ResponseWriter, r *http.Request) {
		app := r.URL.Query().Get("appid")
		_, _ = fmt.Fprintf(w, `{"appnews":{"appid":%s,"newsitems":[
			{"gid":"9001","date":1731000000,"title":"Patch 2.1 Balance Update","feedname":"steam_community_announcements","contents":"<b>New raid</b> and fixes"},
			{"gid":"9002","date":1730500000,"title":"Hotfix 2.0.1","feedname":"steam_community_announcements","contents":"Crash fix"}
		]}}`, app)
	})

	h := startTestHost(t, f, fixtureID, "US", t.TempDir())
	for _, tc := range []struct {
		locale string
		txt    *text
	}{
		{"en-US", &english},
		{"zh-Hans", &chinese},
	} {
		t.Run(tc.locale, func(t *testing.T) {
			nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: tc.locale}
			overview := viewAnswer(t, h, nav)
			detail := act(t, h, nav, overview, "library-game-"+appIDText(firstApp), nil)
			raw, _ := json.Marshal(detail)
			if err := exttest.CheckView(raw, false); err != nil {
				t.Fatalf("enriched game detail failed exttest.CheckView: %v", err)
			}
			assertNoPlayIconInView(t, "detail-"+tc.locale, &detail)

			// Verify easiest locked + hidden protection + recent unlocked + single-game updates.
			contains(t, string(raw),
				tc.txt.achDetail.easiestLocked, "First Steps", "85.5%",
				tc.txt.achDetail.hiddenTitle, tc.txt.achDetail.hiddenDetail,
				tc.txt.achDetail.recentUnlocked, "Boss Slayer", "Warmup",
				"Patch 2.1 Balance Update", "Hotfix 2.0.1",
			)
			// Hidden locked achievement must NEVER leak spoiler name/desc; excerpt must stay hidden when summary toggle is off.
			assertHidden(t, string(raw), "ACH_HIDDEN", "SECRET_SPOILER_NAME", "SECRET_SPOILER_DESC", "New raid")
		})
	}

	// Verify graceful degradation when global rates, schema, and news fail.
	t.Run("graceful_degradation", func(t *testing.T) {
		fDeg := newFakeSteam(t, time.Second)
		fDeg.reply(globalAchievementsPath, http.StatusServiceUnavailable, "down")
		fDeg.reply(keyAchievementSchema, http.StatusServiceUnavailable, "down")
		fDeg.reply(gameAchievementsPath, http.StatusServiceUnavailable, "down")
		fDeg.reply(newsForAppPath, http.StatusServiceUnavailable, "down")
		hDeg := startTestHost(t, fDeg, fixtureID, "US", t.TempDir())
		nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: "en"}
		detail := act(t, hDeg, nav, viewAnswer(t, hDeg, nav), "library-game-"+appIDText(firstApp), nil)
		raw, _ := json.Marshal(detail)
		if err := exttest.CheckView(raw, false); err != nil {
			t.Fatalf("degraded game detail failed exttest.CheckView: %v", err)
		}
		contains(t, string(raw), "2 of 3 unlocked", english.noRecentNews, english.backlog.annotation)
	})
}

func TestEnrichedGameNewsPageSummaryToggleBilingual(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	f.handle(newsForAppPath, func(w http.ResponseWriter, r *http.Request) {
		app := r.URL.Query().Get("appid")
		_, _ = fmt.Fprintf(w, `{"appnews":{"appid":%s,"newsitems":[
			{"gid":"5001","date":1731000000,"title":"Major Expansion Patch","feedname":"steam_community_announcements","feedlabel":"Steam Announcements","contents":"<p>Added <b>co-op dungeon</b> and new weapons.</p>"}
		]}}`, app)
	})

	// When patch_notes_summary_enabled is true: rich news card includes cleaned plain-text excerpt.
	a := &app{}
	h := startInboxTestHost(t, f, a, time.Now, t.TempDir(), "zh-Hans", `"patch_notes_summary_enabled":true`)
	for _, locale := range []string{"en-US", "zh-Hans"} {
		nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: locale}
		overview := viewAnswer(t, h, nav)
		news := act(t, h, nav, overview, gameNewsAction, nil)
		raw, _ := json.Marshal(news)
		if err := exttest.CheckView(raw, false); err != nil {
			t.Fatalf("enriched news page failed exttest.CheckView: %v", err)
		}
		assertNoPlayIconInView(t, "news-"+locale, &news)
		if len(news.Sections) < 2 || len(news.Sections[1].Items) != 3 {
			t.Fatalf("expected news card with row + excerpt + link, got %+v", news.Sections)
		}
		row := news.Sections[1].Items[0]
		if row.Type != wire.ComponentRow || row.Thumbnail == nil || row.Thumbnail.Aspect != wire.ThumbnailAspectWide {
			t.Fatalf("news card missing wide capsule thumbnail: %+v", row)
		}
		contains(t, string(raw), "Major Expansion Patch", "Added co-op dungeon and new weapons.")
		assertHidden(t, string(raw), "<b>", "<p>")
	}
}

func TestWishlistDealRadarPrioritizationAndFilterBarBilingual(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	const (
		appFullPrice uint32 = 4000001001
		appDeep50    uint32 = 4000001002
		appDeep80    uint32 = 4000001003
		appLocalLow  uint32 = 4000001004
		appGiveaway  uint32 = 4000001005
		appTargetMet uint32 = 4000001006
		appFreePlay  uint32 = 4000001007
	)

	seedRadarFixtures := func(t *testing.T, f *fakeSteam, dir string) {
		t.Helper()
		// Seed a higher prior observation for appLocalLow ($29.99 -> now $14.99 = new local low).
		requireStoreOK(t, NewPriceHistoryStore(dir).Observe(fixtureID, "US", now.AddDate(0, 0, -7), map[uint32]PriceQuote{
			appLocalLow: {Currency: "USD", Final: 2999, DiscountPercent: 0},
		}))
		// Save targets: appTargetMet ($9.99 <= $12.00, MET) and appFullPrice ($49.99 > $20.00, NOT met).
		targets := NewWishlistTargetStore(dir)
		requireStoreOK(t, targets.Set(fixtureID, WishlistTarget{AppID: appTargetMet, Currency: "USD", MaxUnits: 1200, UpdatedAt: now}))
		requireStoreOK(t, targets.Set(fixtureID, WishlistTarget{AppID: appFullPrice, Currency: "USD", MaxUnits: 2000, UpdatedAt: now}))

		seedInboxWishlist(t, f,
			inboxFixtureGame{appFullPrice, 4999, 0, `{"name":"Full Price Target"}`},
			inboxFixtureGame{appDeep50, 1499, 50, `{"name":"Half Off Title"}`},
			inboxFixtureGame{appDeep80, 599, 80, `{"name":"Deepest 80 Sale"}`},
			inboxFixtureGame{appLocalLow, 1499, 50, `{"name":"New Local Low Gem"}`},
			inboxFixtureGame{appGiveaway, 0, 100, `{"name":"Weekend Giveaway","best_purchase_option":{"original_price_in_cents":"1999","is_free_to_keep":true,"free_to_keep_ends":2100000000}}`},
			inboxFixtureGame{appTargetMet, 999, 25, `{"name":"Target Met Hit"}`},
			inboxFixtureGame{appFreePlay, -1, 0, `{"name":"Always Free Arena","is_free":true}`},
		)
	}

	verifyRadarAndFilters := func(t *testing.T, h *exttest.Host, locale string, txt *text) {
		t.Helper()
		nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: locale}
		overview := viewAnswer(t, h, nav)
		wishTab := act(t, h, nav, overview, tabAction, map[string]string{tabField: tabWishlist})
		raw, _ := json.Marshal(wishTab)
		if err := exttest.CheckView(raw, false); err != nil {
			t.Fatalf("wishlist tab failed exttest.CheckView: %v", err)
		}
		assertNoPlayIconInView(t, "wishlist-radar-"+locale, &wishTab)

		// Expect 2 sections at default (all, page 0): Deal Radar Spotlight, Wishlist List (tabs are native on View.Tabs).
		if len(wishTab.Sections) != 2 {
			t.Fatalf("expected 2 sections on default wishlist tab, got %d", len(wishTab.Sections))
		}
		radar := wishTab.Sections[0]
		if radar.Title != txt.wishRadar.sectionTitle {
			t.Fatalf("radar section title = %q, want %q", radar.Title, txt.wishRadar.sectionTitle)
		}
		// StatGrid: Total=7, Discounted=5, TargetMet=1, LocalLow=1, Free/Giveaway=2.
		stats := radar.Items[0].Stats
		if len(stats) != 5 || stats[0].Value != "7" || stats[1].Value != "5" || stats[2].Value != "1" || stats[3].Value != "1" || stats[4].Value != "2" {
			t.Fatalf("unexpected deal radar stats: %+v", stats)
		}
		// Top 4 spotlight deals priority: Target Met -> Giveaway -> New Local Low -> Free (or Deepest Discount).
		// With our 4-slot cap: Target Met, Weekend Giveaway, New Local Low Gem, Always Free Arena.
		radarRows := componentRows(radar)
		if len(radarRows) != 4 {
			t.Fatalf("expected 4 spotlight deals, got %d: %+v", len(radarRows), radarRows)
		}
		wantRadar := []struct {
			title string
			badge string
		}{
			{"Target Met Hit", txt.wishTarget.metBadge},
			{"Weekend Giveaway", txt.wishRadar.giveawayBadge},
			{"New Local Low Gem", txt.wishRadar.localLowBadge},
			{"Always Free Arena", txt.freeBadge},
		}
		for i, want := range wantRadar {
			if radarRows[i].Title != want.title || radarRows[i].Badge == nil || radarRows[i].Badge.Text != want.badge ||
				radarRows[i].Action == nil || !strings.HasPrefix(radarRows[i].Action.ID, "wish-game-") {
				t.Errorf("radar row[%d] = %+v, want title=%q badge=%q", i, radarRows[i], want.title, want.badge)
			}
		}

		// Direct click-through from Deal Radar row opens Wishlist detail.
		radarDetail := act(t, h, nav, wishTab, radarRows[0].Action.ID, nil)
		if radarDetail.Title != "Target Met Hit" {
			t.Fatalf("deal radar click opened %q, want Target Met Hit", radarDetail.Title)
		}

		// Verify Wishlist filter bar segmented control in Wishlist list section.
		wishListSec := wishTab.Sections[1]
		if wishListSec.Items[0].Type != wire.ComponentSegmented || wishListSec.Items[0].Name != wishFilterField || len(wishListSec.Items[0].Choices) != 4 {
			t.Fatalf("wishlist list missing 4-option segmented filter bar: %+v", wishListSec.Items[0])
		}
		if len(componentRows(wishListSec)) != 7 {
			t.Fatalf("all filter should list all 7 wishlist items, got %d", len(componentRows(wishListSec)))
		}

		// Filter: discounted -> hides Deal Radar Spotlight, shows only 5 discounted items.
		discView := act(t, h, nav, wishTab, wishFilterAction, map[string]string{wishFilterField: wishFilterDiscount})
		discRaw, _ := json.Marshal(discView)
		if err := exttest.CheckView(discRaw, false); err != nil {
			t.Fatalf("discounted filter view failed exttest.CheckView: %v", err)
		}
		if len(discView.Sections) != 1 {
			t.Fatalf("filtered wishlist view should hide Deal Radar spotlight, got %d sections", len(discView.Sections))
		}
		if got := len(componentRows(discView.Sections[0])); got != 5 {
			t.Fatalf("discounted filter returned %d items, want 5", got)
		}

		// Filter: target_met -> shows only Target Met Hit.
		metView := act(t, h, nav, discView, wishFilterAction, map[string]string{wishFilterField: wishFilterTargetMet})
		metRows := componentRows(metView.Sections[0])
		if len(metRows) != 1 || metRows[0].Title != "Target Met Hit" {
			t.Fatalf("target_met filter = %+v, want [Target Met Hit]", metRows)
		}

		// Filter: has_target -> shows both Target Met Hit and Full Price Target.
		hasTargetView := act(t, h, nav, metView, wishFilterAction, map[string]string{wishFilterField: wishFilterHasTarget})
		hasTargetRows := componentRows(hasTargetView.Sections[0])
		if len(hasTargetRows) != 2 {
			t.Fatalf("has_target filter returned %d items, want 2: %+v", len(hasTargetRows), hasTargetRows)
		}

		// Opening detail from a filtered list and clicking Back preserves active filter.
		d := act(t, h, nav, hasTargetView, hasTargetRows[0].Action.ID, nil)
		back := popTo(t, h, nav, d, hasTargetView)
		if back.Sections[0].Items[0].Value != wishFilterHasTarget {
			t.Fatalf("back from wishlist detail lost active wishlist filter: %+v", back.Sections[0].Items[0])
		}

		// Switching back to "all" restores Deal Radar Spotlight.
		allAgain := act(t, h, nav, back, wishFilterAction, map[string]string{wishFilterField: wishFilterAll})
		if len(allAgain.Sections) != 2 || allAgain.Sections[0].Title != txt.wishRadar.sectionTitle {
			t.Fatalf("switching back to all did not restore Deal Radar Spotlight: %+v", allAgain.Sections)
		}

		// Reject invalid wishlist filter values cleanly.
		badReq := nav
		badReq.Action, badReq.State, badReq.Values = wishFilterAction, wishTab.State, map[string]string{wishFilterField: "bogus"}
		var extErr *ext.Error
		if err := h.Call("ui.action", badReq, nil); !errors.As(err, &extErr) || extErr.Code != "invalid" {
			t.Fatalf("invalid wishlist filter value was accepted: %v", err)
		}
	}

	t.Run("configured_api_key_mode", func(t *testing.T) {
		f := newFakeSteam(t, time.Second)
		dir := t.TempDir()
		seedRadarFixtures(t, f, dir)
		h := startInboxTestHost(t, f, &app{}, func() time.Time { return now }, dir, "en", `"country_code":"US"`)
		verifyRadarAndFilters(t, h, "en-US", &english)
		verifyRadarAndFilters(t, h, "zh-Hans", &chinese)
	})

	t.Run("public_steamid_only_mode", func(t *testing.T) {
		f := newFakeSteam(t, time.Second)
		dir := t.TempDir()
		seedRadarFixtures(t, f, dir)
		t.Setenv("PERSONA_EXTENSION_DATA_DIR", dir)
		h := exttest.StartWith(t, manifest, serveSteam(t, &app{}, f.http, func() time.Time { return now }), func(p *wire.InitializeParams) {
			p.Config = json.RawMessage(fmt.Sprintf(`{"steam_id":%q,"country_code":"US"}`, fixtureID))
			p.Hub.Locale = "en"
		})
		verifyRadarAndFilters(t, h, "en-US", &english)
		verifyRadarAndFilters(t, h, "zh-Hans", &chinese)
		for _, path := range []string{vanityPath, playerPath, ownedPath, recentPath, achievementsPath, friendListPath} {
			if f.hit(path) != 0 {
				t.Errorf("public mode unexpectedly hit keyed endpoint %s", path)
			}
		}
	})
}

func TestWishlistDealRadarPublicModeAndPageReset(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	f := newFakeSteam(t, time.Second)
	dir := t.TempDir()

	// Seed 14 wishlist items (> pageSize=12) so pagination works, with 1 target-met and 2 deeper discounts.
	games := make([]inboxFixtureGame, 14)
	for i := range games {
		appID := uint32(4000002001 + i)
		switch i {
		case 0:
			games[i] = inboxFixtureGame{appID, 1500, 70, `{"name":"Deep 70 Deal"}`}
		case 1:
			games[i] = inboxFixtureGame{appID, 1800, 40, `{"name":"Deep 40 Deal"}`}
		case 13:
			games[i] = inboxFixtureGame{appID, 500, 10, `{"name":"Page Two Target Met"}`}
		default:
			games[i] = inboxFixtureGame{appID, 2999, 0, fmt.Sprintf(`{"name":"Regular Title %02d"}`, i)}
		}
	}
	seedInboxWishlist(t, f, games...)
	requireStoreOK(t, NewWishlistTargetStore(dir).Set(fixtureID, WishlistTarget{
		AppID: 4000002014, Currency: "USD", MaxUnits: 600, UpdatedAt: now,
	}))

	t.Setenv("PERSONA_EXTENSION_DATA_DIR", dir)
	h := exttest.StartWith(t, manifest, serveSteam(t, &app{}, f.http, func() time.Time { return now }), func(p *wire.InitializeParams) {
		p.Config = json.RawMessage(fmt.Sprintf(`{"steam_id":%q,"country_code":"US"}`, fixtureID))
		p.Hub.Locale = "zh-Hans"
	})

	nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: "zh-Hans"}
	overview := viewAnswer(t, h, nav)
	wishPage0 := act(t, h, nav, overview, tabAction, map[string]string{tabField: tabWishlist})
	raw0, _ := json.Marshal(wishPage0)
	if err := exttest.CheckView(raw0, false); err != nil {
		t.Fatalf("public mode wishlist page 0 failed exttest.CheckView: %v", err)
	}
	// Deal Radar on page 0 prioritizes Target Met -> Deep 70 -> Deep 40.
	if len(wishPage0.Sections) != 2 {
		t.Fatalf("public mode page 0 should show Deal Radar Spotlight, got %d sections", len(wishPage0.Sections))
	}
	radarRows := componentRows(wishPage0.Sections[0])
	if len(radarRows) != 3 || radarRows[0].Title != "Page Two Target Met" || radarRows[1].Title != "Deep 70 Deal" || radarRows[2].Title != "Deep 40 Deal" {
		t.Fatalf("public mode Deal Radar ordering mismatch: %+v", radarRows)
	}

	// Go to page 1 (wishlist-next) -> Deal Radar Spotlight hides cleanly.
	wishPage1 := act(t, h, nav, wishPage0, "wishlist-next", nil)
	if len(wishPage1.Sections) != 1 {
		t.Fatalf("wishlist page 1 should hide Deal Radar Spotlight, got %d sections", len(wishPage1.Sections))
	}
	page1Rows := componentRows(wishPage1.Sections[0])
	if len(page1Rows) != 2 {
		t.Fatalf("wishlist page 1 should have 2 remaining items, got %d", len(page1Rows))
	}

	// Switch filter to "target_met" while on page 1 -> resets WishPage to 0 and shows Page Two Target Met.
	metView := act(t, h, nav, wishPage1, wishFilterAction, map[string]string{wishFilterField: wishFilterTargetMet})
	metRows := componentRows(metView.Sections[0])
	if len(metRows) != 1 || metRows[0].Title != "Page Two Target Met" {
		t.Fatalf("filter change from page 1 did not reset WishPage to 0: %+v", metRows)
	}
	var st pageState
	if err := json.Unmarshal([]byte(metView.State), &st); err != nil || st.WishPage != 0 || st.WishFilter != wishFilterTargetMet {
		t.Fatalf("expected WishPage=0 and WishFilter=target_met, got %+v (err=%v)", st, err)
	}

	// Public mode never touches keyed Web API endpoints.
	for _, path := range []string{vanityPath, playerPath, ownedPath, recentPath, achievementsPath, friendListPath} {
		if f.hit(path) != 0 {
			t.Errorf("public mode wishlist unexpectedly hit keyed endpoint %s", path)
		}
	}

	// Verify empty filter states and no-deals Deal Radar hint validate cleanly in both locales.
	t.Run("no_deals_and_empty_filter_states", func(t *testing.T) {
		fNone := newFakeSteam(t, time.Second)
		seedInboxWishlist(t, fNone, inboxFixtureGame{firstApp, 2999, 0, `{"name":"Full Price Only"}`})
		hNone := startTestHost(t, fNone, fixtureID, "US", t.TempDir())
		for _, tc := range []struct {
			locale string
			txt    *text
		}{
			{"en-US", &english},
			{"zh-Hans", &chinese},
		} {
			n := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: tc.locale}
			wt := act(t, hNone, n, viewAnswer(t, hNone, n), tabAction, map[string]string{tabField: tabWishlist})
			if len(wt.Sections) != 2 || wt.Sections[0].Items[1].Text != tc.txt.wishRadar.noDealsHint {
				t.Fatalf("no-deals radar missing hint text: %+v", wt.Sections)
			}
			for _, fCase := range []struct {
				filter string
				want   string
			}{
				{wishFilterDiscount, tc.txt.wishRadar.emptyDiscounted},
				{wishFilterTargetMet, tc.txt.wishRadar.emptyTargetMet},
				{wishFilterHasTarget, tc.txt.wishRadar.emptyHasTarget},
			} {
				fv := act(t, hNone, n, wt, wishFilterAction, map[string]string{wishFilterField: fCase.filter})
				fRaw, _ := json.Marshal(fv)
				if err := exttest.CheckView(fRaw, false); err != nil {
					t.Fatalf("empty filter %s failed exttest.CheckView: %v", fCase.filter, err)
				}
				if len(fv.Sections[0].Items) < 2 || fv.Sections[0].Items[1].Type != wire.ComponentEmpty || fv.Sections[0].Items[1].Title != fCase.want {
					t.Errorf("empty filter %s got %+v, want %q", fCase.filter, fv.Sections[0].Items, fCase.want)
				}
			}
		}
	})
}

func TestCrossNavigationGameDetailToInPluginStorePageAndBackBilingual(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	id := appIDText(firstApp)
	ss := artworkPrefix(firstApp) + "hash/ss_nav.600x338.jpg"
	f.handle(appDetailsPath, func(w http.ResponseWriter, r *http.Request) {
		app := r.URL.Query().Get("appids")
		_ = json.NewEncoder(w).Encode(map[string]any{
			app: map[string]any{
				"success": true,
				"data": map[string]any{
					"steam_appid":       firstApp,
					"name":              "Synthetic Adventure",
					"short_description": "Full in-plugin Store page opened from game detail.",
					"about_the_game":    "<p>Detailed overview paragraph.</p>",
					"developers":        []string{"Nav Studio"},
					"release_date":      map[string]any{"coming_soon": false, "date": "2026-01-10"},
					"platforms":         map[string]any{"windows": true, "mac": false, "linux": true},
					"price_overview":    map[string]any{"currency": "USD", "initial": 699, "final": 399, "discount_percent": 40, "final_formatted": "$3.99"},
					"screenshots":       []map[string]any{{"path_thumbnail": assetCDNBase + "/" + ss}},
				},
			},
		})
	})

	h := startTestHost(t, f, fixtureID, "US", t.TempDir())

	for _, tc := range []struct {
		locale string
		txt    *text
	}{
		{"en-US", &english},
		{"zh-Hans", &chinese},
	} {
		t.Run(tc.locale, func(t *testing.T) {
			nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: tc.locale}
			overview := viewAnswer(t, h, nav)

			// 1. Library -> gameDetail -> open-store-page-<appid> -> Back to gameDetail -> Back to Library.
			lib := act(t, h, nav, overview, tabAction, map[string]string{tabField: tabLibrary})
			libDetail := act(t, h, nav, lib, librarySection+"-game-"+id, nil)
			if !hasAction(libDetail, openStorePagePrefix+id) {
				t.Fatalf("library gameDetail missing %q action", openStorePagePrefix+id)
			}
			libDetailRaw, _ := json.Marshal(libDetail)
			contains(t, string(libDetailRaw), tc.txt.storeUI.openStorePageBtn)

			storePage := act(t, h, nav, libDetail, openStorePagePrefix+id, nil)
			storeRaw, _ := json.Marshal(storePage)
			if err := exttest.CheckView(storeRaw, false); err != nil {
				t.Fatalf("in-plugin store page from library failed exttest.CheckView: %v", err)
			}
			assertNoPlayIconInView(t, "store-from-lib-"+tc.locale, &storePage)
			contains(t, string(storeRaw), "Full in-plugin Store page opened from game detail.", "Nav Studio", tc.txt.storeUI.inLibraryBadge, "90%")

			backToDetail := popTo(t, h, nav, storePage, libDetail)
			backDetailRaw, _ := json.Marshal(backToDetail)
			contains(t, string(backDetailRaw), tc.txt.achievements, tc.txt.backlog.annotation, tc.txt.storeUI.openStorePageBtn)

			backToLib := popTo(t, h, nav, backToDetail, lib)
			if backToLib.Tabs == nil || backToLib.Tabs.Value != tabLibrary {
				t.Fatalf("second back did not return to Library tab: %+v", backToLib.Tabs)
			}

			// 2. Recent game detail -> open-store-page-<appid> -> Back returns to Recent gameDetail.
			recentDetail := act(t, h, nav, overview, recentSection+"-game-"+id, nil)
			storeFromRecent := act(t, h, nav, recentDetail, openStorePagePrefix+id, nil)
			backToRecentDetail := popTo(t, h, nav, storeFromRecent, recentDetail)
			recentBackRaw, _ := json.Marshal(backToRecentDetail)
			contains(t, string(recentBackRaw), tc.txt.recentTime, tc.txt.storeUI.openStorePageBtn)

			// 3. Wishlist detail -> one-tap open-store-page-<appid> button -> Back returns to wishlistDetail.
			wlTab := act(t, h, nav, overview, tabAction, map[string]string{tabField: tabWishlist})
			wlDetail := act(t, h, nav, wlTab, "wish-game-"+id, nil)
			if !hasAction(wlDetail, openStorePagePrefix+id) {
				t.Fatalf("wishlistDetail missing %q action", openStorePagePrefix+id)
			}
			wlDetailRaw, _ := json.Marshal(wlDetail)
			if err := exttest.CheckView(wlDetailRaw, false); err != nil {
				t.Fatalf("wishlistDetail with store page button failed exttest.CheckView: %v", err)
			}
			contains(t, string(wlDetailRaw), tc.txt.storeUI.openStorePageBtn)
			storeFromWish := act(t, h, nav, wlDetail, openStorePagePrefix+id, nil)
			backToWishDetail := popTo(t, h, nav, storeFromWish, wlDetail)
			wishBackRaw, _ := json.Marshal(backToWishDetail)
			contains(t, string(wishBackRaw), tc.txt.wishTarget.observedLow, tc.txt.wishTarget.sectionTitle, tc.txt.storeUI.openStorePageBtn)

			// 4. Reject invalid open-store-page actions.
			for _, badID := range []string{"0", "abc", "-1"} {
				req := nav
				req.Action, req.State = openStorePagePrefix+badID, libDetail.State
				var extErr *ext.Error
				if err := h.Call("ui.action", req, nil); !errors.As(err, &extErr) || extErr.Code != "invalid" {
					t.Errorf("expected invalid error for %s, got %v", req.Action, err)
				}
			}
		})
	}
}

func TestTodayColumnsWorkbenchAdaptiveBilingual(t *testing.T) {
	now := time.Date(2026, time.December, 12, 12, 0, 0, 0, time.UTC)
	t.Run("rich_workbench_spark_gauge_guides", func(t *testing.T) {
		f := newFakeSteam(t, time.Second)
		dir := t.TempDir()
		// Seed 2+ price observations for firstApp so Today deals row emits a Sparkline.
		priceStore := NewPriceHistoryStore(dir)
		requireStoreOK(t, priceStore.Observe(fixtureID, "US", now.AddDate(0, 0, -10), map[uint32]PriceQuote{
			firstApp: {Currency: "USD", Final: 699, DiscountPercent: 0},
		}))
		requireStoreOK(t, priceStore.Observe(fixtureID, "US", now.AddDate(0, 0, -2), map[uint32]PriceQuote{
			firstApp: {Currency: "USD", Final: 399, DiscountPercent: 40},
		}))
		requireStoreOK(t, NewWishlistTargetStore(dir).Set(fixtureID, WishlistTarget{
			AppID: firstApp, Currency: "USD", MaxUnits: 500, UpdatedAt: now,
		}))
		// Seed a saved local guide so Today renders the full-span Recent Guides section.
		topicName := "Synthetic Adventure"
		_, err := NewGameTopicStore(dir).Upsert(GameTopicUpdate{
			AppID:    firstApp,
			GameName: &topicName,
			Sections: []TopicSection{{ID: "s1", Title: "Start", Kind: "overview", Markdown: "Opening guide."}},
		}, now)
		requireStoreOK(t, err)
		// Seed multi-day playtime & recap history so Today renders real Recent Progress with Tile.gauge.
		ptStore := NewPlaytimeSnapshotStore(dir)
		requireStoreOK(t, ptStore.Record(fixtureID, PlaytimeSnapshot{
			At: now.AddDate(0, 0, -5), OwnedGames: 3, TotalMinutes: 800, UnplayedGames: 1,
		}))
		requireStoreOK(t, ptStore.Record(fixtureID, PlaytimeSnapshot{
			At: now.AddDate(0, 0, -1), OwnedGames: 3, TotalMinutes: 900, UnplayedGames: 1,
		}))
		_, err = ptStore.observeRecap(fixtureID, recapSnapshot{
			At:       now.AddDate(0, 0, -5),
			Minutes:  map[uint32]uint32{firstApp: 100, secondApp: 0, thirdApp: 700},
			Statuses: map[uint32]BacklogStatus{firstApp: BacklogQueued, secondApp: BacklogUnplayed},
		})
		requireStoreOK(t, err)
		requireStoreOK(t, NewBacklogStore(dir).Set(fixtureID, firstApp, BacklogEntry{Status: BacklogPlaying}))

		h := startInboxTestHost(t, f, &app{}, func() time.Time { return now }, dir, "zh-Hans", `"country_code":"US"`)
		for _, version := range []int{12, 15} {
			for _, locale := range []string{"en-US", "zh-Hans"} {
				nav := dslNav(version, locale)
				v := viewAnswer(t, h, nav)
				requireStoreOK(t, checkDSLVersion(v, version))
				if v.Layout != wire.LayoutColumns {
					t.Fatalf("v%d %s: expected layout=columns, got %q", version, locale, v.Layout)
				}
				focus := findSectionByKey(v, "today-focus")
				if focus == nil || focus.Span != wire.SectionSpanFull || focus.Link == nil || focus.Link.Action.ID != "refresh" {
					t.Fatalf("missing full-span focus card with refresh link: %+v", focus)
				}
				focusRow := findComponentByKey(v, "today-focus-game")
				if focusRow == nil || len(focusRow.Actions) == 0 || focusRow.Actions[0].Action.ID != openTopicPrefix+appIDText(firstApp) {
					t.Fatalf("missing focus game row with 1-click guide action: %+v", focusRow)
				}
				deals := findSectionByKey(v, "today-deals")
				if deals == nil || len(deals.Items) == 0 || deals.Items[0].Spark == nil || len(deals.Items[0].Spark.Values) < 2 {
					t.Fatalf("expected deals row with price Sparkline: %+v", deals)
				}
				guides := findSectionByKey(v, "today-guides")
				if guides == nil || guides.Span != wire.SectionSpanFull || guides.Columns != 2 || len(guides.Items) != 1 {
					t.Fatalf("expected full-span 2-col guides section: %+v", guides)
				}
				progress := findSectionByKey(v, "today-progress")
				if progress == nil || len(progress.Items) == 0 || progress.Items[0].Type != wire.ComponentGrid {
					t.Fatalf("expected real progress section: %+v", progress)
				}
				gauge := findTileByKey(v, "today-progress-grid", "today-progress-gauge")
				if gauge == nil || gauge.Gauge == nil || gauge.Image != nil || gauge.Spark != nil {
					t.Fatalf("expected Tile.gauge mutually exclusive with image/spark: %+v", gauge)
				}
				if findSectionByKey(v, "today-friends") != nil {
					t.Fatal("friends radar disabled should not render today-friends card")
				}
				if hasActionButton(v, storageAction) {
					t.Fatal("low-frequency storage button must not appear on Today")
				}
			}
		}
	})

	t.Run("adaptive_hide_empty_deals_friends_progress", func(t *testing.T) {
		f := newFakeSteam(t, time.Second)
		f.reply(playerPath, http.StatusOK, fmt.Sprintf(`{"response":{"players":[{"steamid":%q,"personaname":"Quiet Player","communityvisibilitystate":3,"personastate":1}]}}`, fixtureID))
		f.reply(recentPath, http.StatusOK, `{"response":{"total_count":0}}`)
		f.reply(wishlistPath, http.StatusOK, `{"response":{"items":[]}}`)
		h := startTestHost(t, f, fixtureID, "US", t.TempDir())
		nav := dslNav(15, "zh-Hans")
		v := viewAnswer(t, h, nav)
		requireStoreOK(t, checkDSLVersion(v, 15))
		if findSectionByKey(v, "today-deals") != nil {
			t.Fatal("empty wishlist should not occupy an empty deals card on Today")
		}
		if findSectionByKey(v, "today-friends") != nil {
			t.Fatal("disabled friends radar should not render on Today")
		}
		if findSectionByKey(v, "today-progress") != nil {
			t.Fatal("Today must not fabricate weekly progress without real multi-day history")
		}
		if findSectionByKey(v, "today-guides") != nil {
			t.Fatal("Today should omit recent guides band when no guides are saved")
		}
		if findComponentByKey(v, "today-focus-tonight") == nil {
			t.Fatal("with no recent games and non-empty library, Today focus should highlight Tonight's Pick")
		}
	})
}
