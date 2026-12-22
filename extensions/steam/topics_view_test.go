package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestTopicComposeURLMatchesManifestPrompts(t *testing.T) {
	raw, err := os.ReadFile("persona-extension.json")
	if err != nil {
		t.Fatalf("read persona-extension.json: %v", err)
	}
	var doc struct {
		Contributes struct {
			Prompts []struct {
				ID   string `json:"id"`
				Kind string `json:"kind"`
				Text string `json:"text"`
			} `json:"prompts"`
		} `json:"contributes"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse persona-extension.json: %v", err)
	}

	byID := make(map[string]struct {
		kind string
		text string
	}, len(doc.Contributes.Prompts))
	for _, p := range doc.Contributes.Prompts {
		byID[p.ID] = struct {
			kind string
			text string
		}{kind: p.Kind, text: p.Text}
	}

	for _, tc := range []struct {
		id   string
		text string
	}{
		{gameRecommendPromptID, gameRecommendPromptText},
		{collectionDiscussPrompt, collectionDiscussText},
		{guideDiscussPrompt, guideDiscussText},
		{libraryRecommendPromptID, libraryRecommendPromptText},
		{topicBuildPromptID, topicBuildPromptText},
		{topicRefreshPromptID, topicRefreshPromptText},
		{mahjongReviewPromptID, mahjongReviewPromptText},
	} {
		manifestPrompt, ok := byID[tc.id]
		if !ok {
			t.Fatalf("manifest missing quick prompt %q", tc.id)
		}
		if manifestPrompt.kind != "quick" {
			t.Errorf("manifest prompt %q kind = %q, want quick", tc.id, manifestPrompt.kind)
		}
		if tc.text != manifestPrompt.text {
			t.Fatalf("prompt %q text drifted from persona-extension.json:\n got: %q\nwant: %q", tc.id, tc.text, manifestPrompt.text)
		}

		built := topicComposeURL(tc.id, tc.text)
		want := "persona://compose?prompt=" + url.QueryEscape(tc.id) + "&text=" + url.QueryEscape(manifestPrompt.text)
		if built != want {
			t.Fatalf("topicComposeURL(%q) = %q, want %q", tc.id, built, want)
		}
		parsed, err := url.Parse(built)
		if err != nil {
			t.Fatalf("url.Parse(%q): %v", built, err)
		}
		if parsed.Scheme != "persona" || parsed.Host != "compose" ||
			parsed.Query().Get("prompt") != tc.id || parsed.Query().Get("text") != manifestPrompt.text {
			t.Fatalf("parsed compose URL mismatch: %+v", parsed)
		}
	}
}

func TestTopicsI18nFormatVerbsAndSegmentedLimits(t *testing.T) {
	verbRe := regexp.MustCompile(`%[#0\-+ ]*(?:\d+|\*)?(?:\.(?:\d+|\*))?[a-zA-Z%]`)
	verbs := func(s string) []string { return verbRe.FindAllString(s, -1) }

	// Segmented choice titles must be <= 12 runes for wire.CheckView.
	for name, tt := range map[string]topicsText{"en": english.topics, "zh": chinese.topics} {
		for _, label := range []string{tt.modeSections, tt.modeTables, tt.modeDrills, tt.modeSources} {
			if n := utf8.RuneCountInString(label); n == 0 || n > 12 {
				t.Errorf("%s segmented title %q has %d runes (must be 1..12)", name, label, n)
			}
		}
	}

	// Format verb sequences must match between en and zh-CN.
	pairs := []struct {
		name   string
		en, zh string
	}{
		{"countsFmt", english.topics.countsFmt, chinese.topics.countsFmt},
		{"updatedOn", english.topics.updatedOn, chinese.topics.updatedOn},
		{"libraryTilePlaytimeFmt", english.topics.libraryTilePlaytimeFmt, chinese.topics.libraryTilePlaytimeFmt},
		{"playtimeBadgeFmt", english.topics.playtimeBadgeFmt, chinese.topics.playtimeBadgeFmt},
		{"landingPlaytimeDetailFmt", english.topics.landingPlaytimeDetailFmt, chinese.topics.landingPlaytimeDetailFmt},
		{"resumeFmt", english.topics.resumeFmt, chinese.topics.resumeFmt},
		{"wikiQueryBannerFmt", english.topics.wikiQueryBannerFmt, chinese.topics.wikiQueryBannerFmt},
		{"noTableMatches", english.topics.noTableMatches, chinese.topics.noTableMatches},
		{"tableTruncatedFmt", english.topics.tableTruncatedFmt, chinese.topics.tableTruncatedFmt},
		{"tableTagsFmt", english.topics.tableTagsFmt, chinese.topics.tableTagsFmt},
		{"drillPerItemFmt", english.topics.drillPerItemFmt, chinese.topics.drillPerItemFmt},
		{"drillDifficultyFmt", english.topics.drillDifficultyFmt, chinese.topics.drillDifficultyFmt},
		{"drillWrongTitle", english.topics.drillWrongTitle, chinese.topics.drillWrongTitle},
		{"mahjongBestStreakFmt", english.topics.mahjongBestStreakFmt, chinese.topics.mahjongBestStreakFmt},
	}
	for _, p := range pairs {
		if gotEN, gotZH := verbs(p.en), verbs(p.zh); !slices.Equal(gotEN, gotZH) {
			t.Errorf("%s format verbs differ: en=%v zh=%v", p.name, gotEN, gotZH)
		}
	}
}

func findTileByKey(v wire.View, gridKey, tileKey string) *wire.Tile {
	grid := findComponentByKey(v, gridKey)
	if grid == nil || grid.Type != wire.ComponentGrid {
		return nil
	}
	for i := range grid.Tiles {
		if grid.Tiles[i].Key == tileKey {
			return &grid.Tiles[i]
		}
	}
	return nil
}

func TestTopicsHubGalleryDeduplicationAndLandingBilingual(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	dir := t.TempDir()
	now, _ := syntheticClock()
	a := &app{}
	cfg := fmt.Sprintf(`{"steam_id":%q,"country_code":"US"}`, fixtureID)
	h := startCacheHost(t, a, f.http, f.key, dir, cfg, now)

	// Warm library & recent caches via Overview first, then snapshot network hits so Topics stays 100% local.
	navEN := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: "en-US"}
	overview := viewAnswer(t, h, navEN)
	if overview.Tabs == nil || len(overview.Tabs.Items) != 4 {
		t.Fatalf("expected 4 tabs in configured mode, got %+v", overview.Tabs)
	}

	playerHits := f.hit(playerPath)
	ownedHits := f.hit(ownedPath)
	recentHits := f.hit(recentPath)
	newsHits := f.hit(newsForAppPath)

	for _, tc := range []struct {
		locale string
		txt    *text
		spire  string
		mSoul  string
	}{
		{"en-US", &english, "Slay the Spire", "Mahjong Soul"},
		{"zh-Hans-CN", &chinese, "杀戮尖塔", "雀魂麻将"},
	} {
		t.Run("gallery_hub/"+tc.locale, func(t *testing.T) {
			nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: tc.locale}
			hub := act(t, h, nav, overview, topicsAction, nil)
			checkPublicStoreView(t, hub)
			assertNoPlayIconInView(t, "topics-gallery-"+tc.locale, &hub)
			if hub.Tabs != nil || findSectionByKey(hub, "topics-hub-intro") == nil {
				t.Fatalf("topics tab header mismatch: %+v", hub.Tabs)
			}
			// Legacy standalone tool row and plain-text showcase buttons must be removed.
			if findComponentByKey(hub, "topics-tool-mahjong") != nil ||
				findComponentByKey(hub, "topic-starter-646570") != nil ||
				findComponentByKey(hub, "topic-starter-1329410") != nil {
				t.Fatal("legacy top-level Mahjong tool row or plain-text showcase buttons should be removed")
			}
			for _, sec := range hub.Sections {
				if sec.Key == "topics-local-tools" {
					t.Fatal("legacy topics-local-tools section should be removed")
				}
			}

			// Gallery Section 1: Featured & built game hubs rendered as 16:9 cover tiles.
			featuredGrid := findComponentByKey(hub, "topics-featured-grid")
			if featuredGrid == nil || featuredGrid.Type != wire.ComponentGrid || featuredGrid.MaxColumns != 3 || len(featuredGrid.Tiles) != 2 {
				t.Fatalf("expected 3-col featured ComponentGrid with 2 tiles, got %+v", featuredGrid)
			}
			msTile := findTileByKey(hub, "topics-featured-grid", "topic-tile-1329410")
			if msTile == nil || msTile.Title != tc.mSoul || msTile.Image == nil || !strings.HasPrefix(msTile.Image.Ref, appHeaderRef(mahjongSoulAppID)) ||
				msTile.Action == nil || msTile.Action.ID != openTopicPrefix+"1329410" ||
				msTile.Badge == nil || msTile.Badge.Text != tc.txt.topics.mahjongTableBadge {
				t.Fatalf("unexpected Mahjong Soul gallery tile: %+v", msTile)
			}
			spireTile := findTileByKey(hub, "topics-featured-grid", "topic-tile-646570")
			if spireTile == nil || spireTile.Title != tc.spire || spireTile.Image == nil || !strings.HasPrefix(spireTile.Image.Ref, appHeaderRef(646570)) ||
				spireTile.Action == nil || spireTile.Action.ID != openTopicPrefix+"646570" {
				t.Fatalf("unexpected Slay the Spire gallery tile: %+v", spireTile)
			}

			// Gallery Section 2: Cached Steam library games as 16:9 cover tiles entering game landing page.
			libGrid := findComponentByKey(hub, "topics-library-grid")
			if libGrid == nil || libGrid.Type != wire.ComponentGrid || libGrid.MaxColumns != 3 {
				t.Fatalf("expected 3-col library ComponentGrid, got %+v", libGrid)
			}
			libTile := findTileByKey(hub, "topics-library-grid", "topic-lib-tile-"+appIDText(firstApp))
			if libTile == nil || libTile.Image == nil || !strings.HasPrefix(libTile.Image.Ref, appHeaderRef(firstApp)) ||
				libTile.Action == nil || libTile.Action.ID != openTopicPrefix+appIDText(firstApp) {
				t.Fatalf("expected cached library cover tile for firstApp, got %+v", libTile)
			}

			// Lightweight bottom custom AppID/URL form remains present.
			if findComponentByKey(hub, "topic-build-appid") == nil || findComponentByKey(hub, "topic-build-name") == nil ||
				findComponentByKey(hub, "topic-build-submit") == nil {
				t.Fatalf("missing custom AppID/game-name build form")
			}

			// Clicking an unbuilt featured game cover opens its immersive landing page (not an AI compose redirect).
			spireLanding := act(t, h, nav, hub, openTopicPrefix+"646570", nil)
			checkPublicStoreView(t, spireLanding)
			assertNoPlayIconInView(t, "spire-landing-"+tc.locale, &spireLanding)
			if len(spireLanding.Sections) == 0 || spireLanding.Sections[0].Link == nil || spireLanding.Sections[0].Link.Action.ID != "back" {
				t.Fatalf("unbuilt landing page missing compact Back SectionLink: %+v", spireLanding.Sections[0].Link)
			}
			if findComponentByKey(spireLanding, "topic-back") != nil {
				t.Fatal("legacy full-width topic-back button should be removed")
			}
			hero := findComponentByKey(spireLanding, "topic-hero-646570")
			if hero == nil || hero.Type != wire.ComponentImage || !hero.NoZoom || hero.Aspect != wire.ImageAspectAuto ||
				hero.Src == nil || !strings.HasPrefix(hero.Src.Ref, appHeaderRef(646570)) {
				t.Fatalf("unbuilt landing missing compact NoZoom cover image: %+v", hero)
			}
			build := findComponentByKey(spireLanding, "build-topic-646570")
			if build == nil || build.Subtitle != tc.txt.composeHint ||
				findComponentByKey(spireLanding, "topic-open-store-646570") == nil {
				t.Fatal("unbuilt landing missing AI build hint or store page action")
			}
			if findComponentByKey(spireLanding, "topic-open-game-646570") != nil {
				t.Fatal("unowned featured game landing should not show owned playtime detail row")
			}
			backHub := popTo(t, h, nav, spireLanding, hub)
			checkPublicStoreView(t, backHub)
			if backHub.Tabs != nil || findSectionByKey(backHub, "topics-hub-intro") == nil {
				t.Fatalf("Back from unbuilt landing did not return to Topics Hub: %+v", backHub.Tabs)
			}

			// Clicking an owned cached library game cover opens its landing page WITH playtime badge & detail link.
			ownedLanding := act(t, h, nav, hub, openTopicPrefix+appIDText(firstApp), nil)
			checkPublicStoreView(t, ownedLanding)
			if findComponentByKey(ownedLanding, "topic-open-game-"+appIDText(firstApp)) == nil {
				t.Fatal("owned library game landing missing Open Playtime & Achievements action")
			}
		})
	}

	if f.hit(playerPath) != playerHits || f.hit(ownedPath) != ownedHits || f.hit(recentPath) != recentHits || f.hit(newsForAppPath) != newsHits {
		t.Fatal("Topics Hub unexpectedly triggered network calls")
	}

	// Clicking AI Build on an unbuilt game landing page persists ActiveTopicContext and opens exact compose URL.
	hubEN := act(t, h, navEN, overview, topicsAction, nil)
	spireLanding := act(t, h, navEN, hubEN, openTopicPrefix+"646570", nil)
	buildRes := actionResult(t, h, navEN, spireLanding, buildTopicPrefix+"646570", nil)
	wantBuildURL := topicComposeURL(topicBuildPromptID, topicBuildPromptText)
	if buildRes.OpenURL != wantBuildURL {
		t.Fatalf("landing build OpenURL = %q, want %q", buildRes.OpenURL, wantBuildURL)
	}
	ctxSaved, err := a.stores.topics.Context()
	if err != nil || ctxSaved == nil || ctxSaved.Kind != "topic_build" || ctxSaved.AppID != 646570 || ctxSaved.GameName != "Slay the Spire" {
		t.Fatalf("unexpected ActiveTopicContext after landing build: %+v, err=%v", ctxSaved, err)
	}

	// Custom form build supports both raw AppID and Steam Store URL + custom game name.
	customRes := actionResult(t, h, navEN, hubEN, topicBuildSubmitAction, map[string]string{
		topicBuildAppIDField: "https://store.steampowered.com/app/1329410/Mahjong_Soul/",
		topicBuildNameField:  "Mahjong Soul",
	})
	if customRes.OpenURL != wantBuildURL {
		t.Fatalf("custom build OpenURL = %q, want %q", customRes.OpenURL, wantBuildURL)
	}
	ctxSaved, err = a.stores.topics.Context()
	if err != nil || ctxSaved == nil || ctxSaved.Kind != "topic_build" || ctxSaved.AppID != 1329410 || ctxSaved.GameName != "Mahjong Soul" {
		t.Fatalf("unexpected ActiveTopicContext after custom build: %+v, err=%v", ctxSaved, err)
	}

	// Invalid AppID in custom form is cleanly rejected.
	badReq := navEN
	badReq.Action, badReq.State, badReq.Values = topicBuildSubmitAction, hubEN.State, map[string]string{topicBuildAppIDField: "not-an-appid"}
	var extErr *ext.Error
	if err := h.Call("ui.action", badReq, nil); !errors.As(err, &extErr) || extErr.Code != "invalid" {
		t.Fatalf("expected invalid error for bad AppID input, got %v", err)
	}

	// Seed a persisted topic for Slay the Spire (646570) and firstApp: verify deduplication across featured & library grids.
	spireName := "Slay the Spire"
	spireSub := "Deckbuilding roguelike reference"
	_, err = a.stores.topics.Upsert(GameTopicUpdate{
		AppID:    646570,
		GameName: &spireName,
		Subtitle: &spireSub,
		Sections: []TopicSection{{ID: "s1", Title: "Ironclad Basics", Kind: "builds", Markdown: "Focus on exhaust synergies."}},
		Tables:   []TopicTable{{ID: "t1", Title: "Boss Relics", Columns: []string{"Relic", "Effect"}, Rows: [][]string{{"Snecko Eye", "Draw 2"}}}},
		Drills:   []TopicDrill{{ID: "d1", Title: "Act 1 Pick", Prompt: "Pick a card", Choices: []string{"Pommel Strike", "Skip"}, AnswerIndex: 0}},
	}, now())
	if err != nil {
		t.Fatalf("seed spire topic: %v", err)
	}
	firstName := "Synthetic Adventure"
	_, err = a.stores.topics.Upsert(GameTopicUpdate{
		AppID:    firstApp,
		GameName: &firstName,
		Sections: []TopicSection{{ID: "s1", Title: "Start", Kind: "overview", Markdown: "Guide body."}},
	}, now().Add(time.Minute))
	if err != nil {
		t.Fatalf("seed firstApp topic: %v", err)
	}

	hubPop := act(t, h, navEN, overview, topicsAction, nil)
	checkPublicStoreView(t, hubPop)
	popFeatured := findComponentByKey(hubPop, "topics-featured-grid")
	if popFeatured == nil || len(popFeatured.Tiles) != 3 {
		t.Fatalf("expected 3 deduplicated tiles (firstApp, 646570, 1329410), got %+v", popFeatured)
	}
	savedSpireTile := findTileByKey(hubPop, "topics-featured-grid", "topic-tile-646570")
	if savedSpireTile == nil || savedSpireTile.Title != "Slay the Spire" ||
		savedSpireTile.Badge == nil || savedSpireTile.Badge.Text != english.topics.readyBadge ||
		savedSpireTile.Action == nil || savedSpireTile.Action.ID != openTopicPrefix+"646570" ||
		savedSpireTile.Value == "" {
		t.Fatalf("unexpected saved Slay the Spire tile: %+v", savedSpireTile)
	}
	contains(t, savedSpireTile.Subtitle, "1 chapters · 1 tables · 1 drills")
	// firstApp is now in Featured & Built grid, so it must NOT duplicate in Library grid.
	if findTileByKey(hubPop, "topics-library-grid", "topic-lib-tile-"+appIDText(firstApp)) != nil {
		t.Fatal("saved topic firstApp should be deduplicated out of topics-library-grid")
	}

	// Public SteamID-only mode (no Web API key) exposes 4 tabs including Topics gallery with zero keyed requests.
	t.Run("public_mode_4_tabs", func(t *testing.T) {
		fPub := newFakeSteam(t, time.Second)
		pubDir := t.TempDir()
		aPub := &app{}
		hPub := startPublicSteamHost(t, fPub, aPub, pubDir, fmt.Sprintf(`{"steam_id":%q,"country_code":"US"}`, fixtureID))
		for _, loc := range []string{"en-US", "zh-Hans-CN"} {
			nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: loc}
			pubOverview := viewAnswer(t, hPub, nav)
			if pubOverview.Tabs == nil || len(pubOverview.Tabs.Items) != 4 || !hasActionButton(pubOverview, topicsAction) {
				t.Fatalf("public mode should have 4 tabs and a guides shortcut, got %+v", pubOverview.Tabs)
			}
			pubTopics := act(t, hPub, nav, pubOverview, topicsAction, nil)
			checkPublicStoreView(t, pubTopics)
			assertNoPlayIconInView(t, "public-topics-"+loc, &pubTopics)
			if findTileByKey(pubTopics, "topics-featured-grid", "topic-tile-1329410") == nil ||
				findTileByKey(pubTopics, "topics-featured-grid", "topic-tile-646570") == nil {
				t.Fatalf("public mode topics hub missing featured game cover tiles")
			}
			if findComponentByKey(pubTopics, "topics-library-grid") != nil {
				t.Fatal("public mode should not show Steam library gallery grid")
			}
		}
		for _, path := range []string{vanityPath, playerPath, ownedPath, recentPath, achievementsPath, friendListPath} {
			if fPub.hit(path) != 0 {
				t.Errorf("public mode topics unexpectedly hit keyed endpoint %s", path)
			}
		}
	})
}

func TestGuideReadingLoop(t *testing.T) {
	for _, version := range []int{12, 14, 15} {
		t.Run(fmt.Sprintf("v%d", version), func(t *testing.T) {
			dir := t.TempDir()
			fake := newFakeSteam(t, time.Second)
			now, advance := syntheticClock()
			application := &app{}
			host := startCacheHost(t, application, fake.http, fake.key, dir, fmt.Sprintf(`{"steam_id":%q}`, fixtureID), now)
			created := now()
			store := application.stores.topics
			for _, appID := range []uint32{firstApp, secondApp, thirdApp} {
				_, err := store.Upsert(exampleTopicUpdate(appID), now())
				requireStoreOK(t, err)
				advance(time.Minute)
			}
			requireStoreOK(t, application.backlog.Set(fixtureID, firstApp, BacklogEntry{Note: "Find the tower\n" + strings.Repeat("tower ", 30)}))
			nav := dslNav(version, "en")
			today := viewAnswer(t, host, nav)
			focus := findComponentByKey(today, "today-focus-game")
			note := findComponentByKey(today, "today-focus-note").Text
			contains(t, note, "Find the tower")
			if strings.Contains(note, "\n") || strings.Contains(note, strings.Repeat("tower ", 15)) {
				t.Fatalf("note not compact: %s", note)
			}
			id := appIDText(firstApp)
			open := func(parent wire.View, action string) wire.View {
				view := detailActionView(t, application, nav, parent, action, nil)
				requireStoreOK(t, checkDSLVersion(view, version))
				return view
			}
			guide := open(today, focus.Actions[0].Action.ID)
			contains(t, findComponentByKey(guide, "topic-section-md-"+id).Text, "ryanmen")
			panels := []string{"topic-section-md-" + id, "topic-table-0", "topic-drills-stats", "topic-delete-" + id}
			for index, tab := range []string{topicViewSections, topicViewTables, topicViewDrills, topicViewSources} {
				panel := guide
				if version < 15 {
					panel = detailActionView(t, application, nav, guide, topicViewAction, map[string]string{topicViewField: tab})
					requireStoreOK(t, checkDSLVersion(panel, version))
				}
				shown := visibleDSLKeys(t, panel, map[string]any{topicViewModelKey: tab}, panels...)
				if len(shown) != 1 || shown[0] != panels[index] {
					t.Fatalf("%s: visible guide content %v", tab, shown)
				}
			}
			guide = open(guide, topicActionID(t, guide, "topic-sec-pick-1"))
			readAt := now()
			advance(time.Minute)
			if version == 15 {
				var tabBinding json.RawMessage
				for _, action := range wire.Actions(&guide) {
					if action.ID == topicPinAction {
						tabBinding = action.ValueBindings[topicViewModelKey]
					}
				}
				tab, err := wire.EvalExpr(tabBinding, map[string]any{topicViewModelKey: topicViewTables})
				requireStoreOK(t, err)
				guide = detailActionView(t, application, nav, guide, topicPinAction, map[string]string{topicViewModelKey: tab.(string)})
				if guide.Model == nil || string(guide.Model.AdditionalProperties[topicViewModelKey]) != `"tables"` {
					t.Fatal("pinning lost the locally selected guide tab")
				}
			} else {
				guide = open(guide, topicPinAction)
			}
			saved, err := NewGameTopicStore(dir).Get(firstApp, "")
			requireStoreOK(t, err)
			if !saved.Pinned || saved.LastSectionID != "rules" || !saved.LastReadAt.Equal(readAt) || !saved.UpdatedAt.Equal(created) {
				t.Fatalf("unexpected saved guide: %+v", saved)
			}
			open(today, openTopicPrefix+appIDText(secondApp))
			hub := open(today, topicsAction)
			tiles := findComponentByKey(hub, "topics-featured-grid").Tiles
			if tiles[0].Key != "topic-tile-"+id || tiles[1].Key != "topic-tile-"+appIDText(secondApp) || tiles[0].Badge.Text != english.topics.pinned {
				t.Fatalf("expected pinned then recently read: %+v", tiles)
			}
			today = viewAnswer(t, host, nav)
			detail := open(today, focus.Action.ID)
			if hasAction(detail, "backlog-save") || findComponentByKey(detail, "backlog-summary-note") == nil {
				t.Fatal("expected a note preview without the editor")
			}
			guide = open(hub, tiles[0].Action.ID)
			for _, resumed := range []wire.View{
				guide, open(today, findComponentByKey(today, "today-guide-"+id).Action.ID),
				open(detail, findComponentByKey(detail, openTopicPrefix+id).Action.ID),
			} {
				contains(t, findComponentByKey(resumed, "topic-section-md-"+id).Text, "yaku")
			}
			update := exampleTopicUpdate(firstApp)
			update.Replace = true
			update.Sections = update.Sections[:1]
			replaced, err := store.Upsert(update, now())
			requireStoreOK(t, err)
			if !replaced.Pinned || replaced.LastSectionID != "" {
				t.Fatalf("replace lost pin or retained a missing chapter: %+v", replaced)
			}
			guide = open(guide, "topic-unpin")
			contains(t, findComponentByKey(guide, "topic-section-md-"+id).Text, "ryanmen")
			if !hasAction(guide, "topic-pin") {
				t.Fatal("unpin failed")
			}
		})
	}
}

func TestTopicDetailGuideWikiDrillsPatchAndDeleteBilingual(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	dir := t.TempDir()
	now, advance := syntheticClock()
	a := &app{}
	cfg := fmt.Sprintf(`{"steam_id":%q,"country_code":"US"}`, fixtureID)
	h := startCacheHost(t, a, f.http, f.key, dir, cfg, now)

	// Populate cached library/recent via initial overview so "Open Game Detail" is detected from cache.
	navEN := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: "en-US"}
	overview := viewAnswer(t, h, navEN)

	// Build a wide+tall table exceeding SDK limits (10 cols > 8, 105 rows > 100) to test graceful clamping & hint.
	wideCols := []string{"C1", "C2", "C3", "C4", "C5", "C6", "C7", "C8", "C9", "C10"}
	tallRows := make([][]string, 105)
	for i := range tallRows {
		tallRows[i] = []string{fmt.Sprintf("Item-%03d", i+1), "V2", "V3", "V4", "V5", "V6", "V7", "V8", "V9", "V10"}
	}
	tallRows[5][0] = "Snecko Eye Special"

	gameName := "Synthetic Adventure"
	subtitle := "Complete guide, searchable Wiki & drills"
	syncedAt := int64(1700000000)
	_, err := a.stores.topics.Upsert(GameTopicUpdate{
		AppID:            firstApp,
		GameName:         &gameName,
		Subtitle:         &subtitle,
		Tags:             []string{"roguelike", "deckbuilder"},
		LastSyncedNewsAt: &syncedAt,
		Modules:          []string{mahjongTrainerModule},
		Sections: []TopicSection{
			{ID: "intro", Title: "Core Mechanics", Kind: "overview", Markdown: "## Basics\n\nManage energy and draw order carefully."},
			{ID: "bosses", Title: "Boss Matchups", Kind: "tips", Markdown: "### Act 1\n\n- **Slime Boss**: split safely.\n- **Hexaghost**: scale fast."},
		},
		Tables: []TopicTable{
			{
				ID:      "relics",
				Title:   "Key Relics",
				Columns: []string{"Relic", "Rarity", "Note"},
				Rows: [][]string{
					{"Runic Pyramid", "Boss", "Retain hand each turn"},
					{"Bag of Prep", "Common", "Draw 2 turn 1"},
				},
				Tags: []string{"relics", "boss"},
			},
			{
				ID:      "wide-tall",
				Title:   "Full Card Index",
				Columns: wideCols,
				Rows:    tallRows,
			},
		},
		Drills: []TopicDrill{
			{
				ID:          "drill-1",
				Title:       "Act 1 Boss Relic",
				Prompt:      "Your deck has 0-cost attacks and a 3-cost finisher. What do you take?",
				Choices:     []string{"Runic Pyramid", "Snecko Eye", "Skip"},
				AnswerIndex: 0,
				Explanation: "Runic Pyramid holds combo pieces without randomizing 0-cost cards.",
				Difficulty:  "medium",
			},
			{
				ID:          "drill-2",
				Title:       "Pathing Decision",
				Prompt:      "You are at 18 HP before an Act 1 elite with a campfire next door.",
				Choices:     []string{"Upgrade Strike", "Rest at campfire"},
				AnswerIndex: 1,
				Explanation: "Surviving the elite fight preserves your run and secures a relic.",
				Difficulty:  "easy",
			},
		},
		Sources: []TopicSource{
			{Title: "Official Patch Notes", URL: "https://store.steampowered.com/news/app/100", Note: "Verified v2.3 balance changes"},
		},
	}, now())
	if err != nil {
		t.Fatalf("seed rich topic: %v", err)
	}

	// Seed local cached official news newer than topic.LastSyncedNewsAt (zero network fetch).
	newerNews := []gameNewsItem{{
		AppID: firstApp,
		GID:   "9001",
		Title: "Patch 2.4 Balance Update",
		Date:  now().Add(time.Minute).Unix(),
		URL:   "https://store.steampowered.com/news/app/100/view/9001",
	}}
	a.publicData.news.Read(context.Background(), fmt.Sprintf("%d/true/false", firstApp), newsTTL, false, func(context.Context) (*[]gameNewsItem, problem) {
		return &newerNews, ""
	})

	newsHitsBefore := f.hit(newsForAppPath)

	for _, tc := range []struct {
		locale string
		txt    *text
	}{
		{"en-US", &english},
		{"zh-Hans-CN", &chinese},
	} {
		t.Run(tc.locale, func(t *testing.T) {
			nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: tc.locale}
			hub := act(t, h, nav, overview, topicsAction, nil)
			detail := act(t, h, nav, hub, openTopicPrefix+appIDText(firstApp), nil)
			checkPublicStoreView(t, detail)
			assertNoPlayIconInView(t, "topic-detail-"+tc.locale, &detail)
			if len(detail.State) >= 2048 {
				t.Fatalf("topic detail state too large: %d", len(detail.State))
			}

			// Verify wide NoZoom hero, compact Back SectionLink, Patch Staleness Hint banner, and embedded Mahjong Showcase section.
			if len(detail.Sections) == 0 || detail.Sections[0].Link == nil || detail.Sections[0].Link.Action.ID != "back" {
				t.Fatalf("topic detail missing compact Back SectionLink: %+v", detail.Sections[0].Link)
			}
			if findComponentByKey(detail, "topic-back") != nil {
				t.Fatal("legacy full-width topic-back button should be removed")
			}
			hero := findComponentByKey(detail, "topic-hero-"+appIDText(firstApp))
			if hero == nil || hero.Type != wire.ComponentImage || !hero.NoZoom || hero.Aspect != wire.ImageAspectAuto {
				t.Fatalf("topic detail missing compact NoZoom cover image: %+v", hero)
			}
			staleRow := findComponentByKey(detail, "topic-patch-stale-"+appIDText(firstApp))
			if staleRow == nil || staleRow.Title != tc.txt.topics.patchStaleTitle || staleRow.Action == nil || staleRow.Action.ID != topicRefreshAction {
				t.Fatalf("missing patch staleness hint banner: %+v", staleRow)
			}
			contains(t, staleRow.Subtitle, "Patch 2.4 Balance Update")
			if refresh := findComponentByKey(detail, topicRefreshAction); refresh == nil || refresh.Subtitle != tc.txt.composeHint {
				t.Fatalf("missing AI refresh hint: %+v", refresh)
			}
			if findComponentByKey(detail, "topic-module-mahjong-"+appIDText(firstApp)) != nil {
				t.Fatal("legacy plain-text topic-module-mahjong row should be replaced by Mahjong launch section")
			}
			if findComponentByKey(detail, "topic-mahjong-preview") != nil {
				t.Fatal("legacy static Mahjong preview image should be removed from topic detail")
			}
			if findComponentByKey(detail, "topic-mahjong-open-trainer") == nil ||
				findComponentByKey(detail, "topic-mahjong-open-analyzer") == nil {
				t.Fatal("missing Mahjong trainer / WWYD analyzer launch entries")
			}

			// 1. Guide/Sections mode: switch from section 0 to section 1.
			detail = act(t, h, nav, detail, topicActionID(t, detail, "topic-sec-pick-0"), nil)
			md0 := findComponentByKey(detail, "topic-section-md-"+appIDText(firstApp))
			if md0 == nil || md0.Type != wire.ComponentMarkdown || !strings.Contains(md0.Text, "Manage energy") {
				t.Fatalf("expected first section markdown, got %+v", md0)
			}
			sec1View := act(t, h, nav, detail, topicActionID(t, detail, "topic-sec-pick-1"), nil)
			checkPublicStoreView(t, sec1View)
			md1 := findComponentByKey(sec1View, "topic-section-md-"+appIDText(firstApp))
			if md1 == nil || !strings.Contains(md1.Text, "Slime Boss") {
				t.Fatalf("expected second section markdown after picker click, got %+v", md1)
			}

			// 2. Wiki Tables mode: verify SDK clamping (<=8 cols, <=100 rows) + truncation hint + keyword search via GameTopicStore.Get.
			tablesView := act(t, h, nav, sec1View, topicViewAction, map[string]string{topicViewField: topicViewTables})
			checkPublicStoreView(t, tablesView)
			if tablesView.Search == nil || tablesView.Search.Action.ID != topicSearchAction {
				t.Fatalf("wiki tables mode missing search bar: %+v", tablesView.Search)
			}
			wideTable := findComponentByKey(tablesView, "topic-table-1")
			if wideTable == nil || len(wideTable.Columns) != maxWireTableCols || len(wideTable.Rows) != maxWireTableRows {
				t.Fatalf("expected wide+tall table clamped to %dx%d, got %+v", maxWireTableCols, maxWireTableRows, wideTable)
			}
			tablesRaw, _ := json.Marshal(tablesView)
			contains(t, string(tablesRaw), fmt.Sprintf(tc.txt.topics.tableTruncatedFmt, 8, 10, 100, 105))

			// Search for "Snecko Eye" -> matches only the matching row in table 2!
			searched := act(t, h, nav, tablesView, topicSearchAction, map[string]string{"q": "Snecko Eye"})
			checkPublicStoreView(t, searched)
			matchedTable := findComponentByKey(searched, "topic-table-0")
			if matchedTable == nil || len(matchedTable.Rows) != 1 || matchedTable.Rows[0][0] != "Snecko Eye Special" {
				t.Fatalf("keyword search did not filter Wiki rows via GameTopicStore.Get: %+v", matchedTable)
			}
			if findComponentByKey(searched, "topic-wiki-clear") == nil {
				t.Fatal("missing clear search button on filtered Wiki tables")
			}

			// Search with no matches -> empty state.
			noMatch := act(t, h, nav, searched, topicSearchAction, map[string]string{"q": "zzz-nonexistent"})
			checkPublicStoreView(t, noMatch)
			if emptyComp := findComponentByKey(noMatch, "topic-tables-empty"); emptyComp == nil || !strings.Contains(emptyComp.Title, "zzz-nonexistent") {
				t.Fatalf("expected no-match empty state, got %+v", emptyComp)
			}

			// Clear search restores both tables.
			cleared := act(t, h, nav, noMatch, topicClearSearchAction, nil)
			checkPublicStoreView(t, cleared)
			if findComponentByKey(cleared, "topic-table-1") == nil {
				t.Fatal("clear search did not restore all Wiki tables")
			}

			// 3. Sources & Management mode: verify links, metadata, Open Store Page, Open Game Detail, and Delete button.
			sourcesView := act(t, h, nav, cleared, topicViewAction, map[string]string{topicViewField: topicViewSources})
			checkPublicStoreView(t, sourcesView)
			if !hasLink(sourcesView, "https://store.steampowered.com/news/app/100") {
				t.Fatal("sources mode missing reference HTTPS link")
			}
			if !hasActionButton(sourcesView, openStorePagePrefix+appIDText(firstApp)) ||
				!hasActionButton(sourcesView, librarySection+"-game-"+appIDText(firstApp)) ||
				!hasActionButton(sourcesView, topicDeleteAction) {
				t.Fatal("sources mode missing Open Store Page, Open Game Detail, or Delete Topic button")
			}
			srcRaw, _ := json.Marshal(sourcesView)
			contains(t, string(srcRaw), "roguelike · deckbuilder", mahjongTrainerModule, "Verified v2.3 balance changes")
		})
	}

	if f.hit(newsForAppPath) != newsHitsBefore {
		t.Fatal("patch staleness detection triggered unexpected network news fetch")
	}

	// Verify Interactive Drills answering, immediate feedback, Explanation, and persistence via RecordDrillAttempt.
	hub := act(t, h, navEN, overview, topicsAction, nil)
	detail := act(t, h, navEN, hub, openTopicPrefix+appIDText(firstApp), nil)
	drillsView := act(t, h, navEN, detail, topicViewAction, map[string]string{topicViewField: topicViewDrills})
	checkPublicStoreView(t, drillsView)

	// Answer Q1 wrongly (choice 1 instead of 0).
	advance(time.Minute)
	wrongRes := actionResult(t, h, navEN, drillsView, topicActionID(t, drillsView, "topic-drill-choice-1"), nil)
	if wrongRes.View == nil || wrongRes.Toast != english.topics.drillWrongToast {
		t.Fatalf("unexpected wrong drill result: %+v", wrongRes)
	}
	checkPublicStoreView(t, *wrongRes.View)
	fbWrong := findComponentByKey(*wrongRes.View, "topic-drill-feedback")
	if fbWrong == nil || fbWrong.Title != fmt.Sprintf(english.topics.drillWrongTitle, "A") {
		t.Fatalf("wrong answer feedback mismatch: %+v", fbWrong)
	}
	expl1 := findComponentByKey(*wrongRes.View, "topic-drill-explanation-"+appIDText(firstApp))
	if expl1 == nil || !strings.Contains(expl1.Text, "randomizing 0-cost") {
		t.Fatalf("missing explanation after wrong answer: %+v", expl1)
	}
	stats1 := findComponentByKey(*wrongRes.View, "topic-drills-stats")
	if stats1 == nil || stats1.Stats[1].Value != "1" || stats1.Stats[2].Value != "0%" {
		t.Fatalf("unexpected drill stats after 1 wrong attempt: %+v", stats1)
	}

	// Advance to Q2 via Next button and answer correctly (choice 1).
	q2View := act(t, h, navEN, *wrongRes.View, topicActionID(t, *wrongRes.View, "topic-drill-next"), nil)
	checkPublicStoreView(t, q2View)
	if findComponentByKey(q2View, "topic-drill-feedback") != nil {
		t.Fatal("advancing to Q2 should clear previous feedback")
	}
	advance(time.Minute)
	rightRes := actionResult(t, h, navEN, q2View, topicActionID(t, q2View, "topic-drill-choice-1"), nil)
	if rightRes.View == nil || rightRes.Toast != english.topics.drillCorrectToast {
		t.Fatalf("unexpected correct drill result: %+v", rightRes)
	}
	checkPublicStoreView(t, *rightRes.View)
	fbRight := findComponentByKey(*rightRes.View, "topic-drill-feedback")
	if fbRight == nil || fbRight.Title != english.topics.drillCorrectTitle {
		t.Fatalf("correct answer feedback mismatch: %+v", fbRight)
	}
	stats2 := findComponentByKey(*rightRes.View, "topic-drills-stats")
	if stats2 == nil || stats2.Stats[0].Value != "2 / 2" || stats2.Stats[1].Value != "2" || stats2.Stats[2].Value != "50%" {
		t.Fatalf("unexpected aggregate drill stats: %+v", stats2)
	}

	// Verify persistence in GameTopicStore.
	persisted, err := a.stores.topics.Get(firstApp, "")
	if err != nil || persisted == nil ||
		persisted.DrillStats["drill-1"].Attempts != 1 || persisted.DrillStats["drill-1"].Correct != 0 ||
		persisted.DrillStats["drill-2"].Attempts != 1 || persisted.DrillStats["drill-2"].Correct != 1 {
		t.Fatalf("drill stats not persisted as expected: %+v (err=%v)", persisted.DrillStats, err)
	}

	// Test Prev button and Refresh with AI loop (writes ActiveTopicContext with patch note and opens exact refresh URL).
	backQ1 := act(t, h, navEN, *rightRes.View, topicActionID(t, *rightRes.View, "topic-drill-prev"), nil)
	if s := findComponentByKey(backQ1, "topic-drills-stats"); s == nil || s.Stats[0].Value != "1 / 2" {
		t.Fatalf("prev drill did not return to Q1: %+v", s)
	}
	refreshRes := actionResult(t, h, navEN, backQ1, topicRefreshAction, nil)
	wantRefreshURL := topicComposeURL(topicRefreshPromptID, topicRefreshPromptText)
	if refreshRes.OpenURL != wantRefreshURL {
		t.Fatalf("refresh OpenURL = %q, want %q", refreshRes.OpenURL, wantRefreshURL)
	}
	refreshCtx, err := a.stores.topics.Context()
	if err != nil || refreshCtx == nil || refreshCtx.Kind != "topic_refresh" || refreshCtx.AppID != firstApp ||
		!strings.Contains(refreshCtx.Notes, "Patch 2.4 Balance Update") {
		t.Fatalf("unexpected topic_refresh ActiveTopicContext: %+v (err=%v)", refreshCtx, err)
	}

	// When LastSyncedNewsAt is already up to date with cached official news, the staleness banner must stay hidden.
	upToDateAt := newerNews[0].Date
	if _, err := a.stores.topics.Upsert(GameTopicUpdate{
		AppID:            firstApp,
		LastSyncedNewsAt: &upToDateAt,
	}, now()); err != nil {
		t.Fatalf("update LastSyncedNewsAt: %v", err)
	}
	freshDetail := act(t, h, navEN, hub, openTopicPrefix+appIDText(firstApp), nil)
	if findComponentByKey(freshDetail, "topic-patch-stale-"+appIDText(firstApp)) != nil {
		t.Fatal("patch staleness banner should not appear when LastSyncedNewsAt matches latest cached news")
	}

	// Test Delete Topic flow: removes topic from disk and returns to Topics Hub.
	sourcesView := act(t, h, navEN, backQ1, topicViewAction, map[string]string{topicViewField: topicViewSources})
	delRes := actionResult(t, h, navEN, sourcesView, topicDeleteAction, nil)
	if !delRes.Pop || delRes.View != nil || delRes.Toast != english.topics.deletedToast {
		t.Fatalf("unexpected delete topic result: %+v", delRes)
	}
	navEN.State = hub.State
	afterDelete := viewAnswer(t, h, navEN)
	checkPublicStoreView(t, afterDelete)
	if afterDelete.Tabs != nil || findSectionByKey(afterDelete, "topics-hub-intro") == nil {
		t.Fatalf("delete topic did not return to Topics Hub: %+v", afterDelete.Tabs)
	}
	if findTileByKey(afterDelete, "topics-featured-grid", "topic-tile-"+appIDText(firstApp)) != nil {
		t.Fatal("deleted topic firstApp should no longer appear in Featured & Built gallery")
	}
	if findTileByKey(afterDelete, "topics-featured-grid", "topic-tile-1329410") == nil {
		t.Fatal("Topics Hub should still display built-in featured game cover tiles after delete")
	}
	afterDel, err := a.stores.topics.Get(firstApp, "")
	if err != nil || afterDel != nil {
		t.Fatalf("topic still exists after delete: %+v (err=%v)", afterDel, err)
	}
}

func TestTopicEntryPointsInGameDetailAndStoreDetailBilingual(t *testing.T) {
	mockStoreDetail := func(f *fakeSteam) {
		f.handle(appDetailsPath, func(w http.ResponseWriter, r *http.Request) {
			app := r.URL.Query().Get("appids")
			_ = json.NewEncoder(w).Encode(map[string]any{
				app: map[string]any{
					"success": true,
					"data": map[string]any{
						"steam_appid":       firstApp,
						"name":              "Synthetic Adventure",
						"short_description": "Fixture game detail for topic entry test.",
						"release_date":      map[string]any{"coming_soon": false, "date": "2026-01-10"},
						"platforms":         map[string]any{"windows": true},
						"price_overview":    map[string]any{"currency": "USD", "initial": 699, "final": 399, "discount_percent": 40, "final_formatted": "$3.99"},
					},
				},
			})
		})
	}
	f := newFakeSteam(t, time.Second)
	mockStoreDetail(f)
	dir := t.TempDir()
	now, _ := syntheticClock()
	a := &app{}
	cfg := fmt.Sprintf(`{"steam_id":%q,"country_code":"US"}`, fixtureID)
	h := startCacheHost(t, a, f.http, f.key, dir, cfg, now)

	id := appIDText(firstApp)
	wantBuildURL := topicComposeURL(topicBuildPromptID, topicBuildPromptText)

	for _, tc := range []struct {
		locale string
		txt    *text
	}{
		{"en-US", &english},
		{"zh-Hans-CN", &chinese},
	} {
		t.Run("before_topic_exists/"+tc.locale, func(t *testing.T) {
			nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: tc.locale}
			overview := viewAnswer(t, h, nav)

			// 1. gameDetail has NoZoom hero and enters the immersive game hub landing page (open-topic-<id>), with Back returning to gameDetail.
			gd := act(t, h, nav, overview, recentSection+"-game-"+id, nil)
			checkPublicStoreView(t, gd)
			gdHero := findComponentByKey(gd, "hero-"+id)
			if gdHero == nil || !gdHero.NoZoom {
				t.Fatalf("gameDetail hero banner should have NoZoom=true: %+v", gdHero)
			}
			hubBtn := findComponentByKey(gd, "open-topic-"+id)
			if hubBtn == nil || hubBtn.Title != tc.txt.topics.openGameHubBtn || hubBtn.Action.ID != openTopicPrefix+id {
				t.Fatalf("gameDetail missing Open Game Topic Hub button: %+v", hubBtn)
			}
			landing := act(t, h, nav, gd, hubBtn.Action.ID, nil)
			checkPublicStoreView(t, landing)
			if findComponentByKey(landing, "topic-hero-"+id) == nil || findComponentByKey(landing, "build-topic-"+id) == nil {
				t.Fatal("gameDetail -> open-topic did not render immersive unbuilt landing page")
			}
			res := actionResult(t, h, nav, landing, buildTopicPrefix+id, nil)
			if res.OpenURL != wantBuildURL {
				t.Fatalf("landing build OpenURL = %q, want %q", res.OpenURL, wantBuildURL)
			}
			backGD := popTo(t, h, nav, landing, gd)
			checkPublicStoreView(t, backGD)
			if findComponentByKey(backGD, "open-topic-"+id) == nil || findComponentByKey(backGD, "open-store-page-"+id) == nil {
				t.Fatal("Back from unbuilt landing did not return to gameDetail")
			}

			// 2. publicStoreGameDetailView has NoZoom hero and enters the immersive game hub landing page, with Back returning to store detail.
			sd := act(t, h, nav, gd, openStorePagePrefix+id, nil)
			checkPublicStoreView(t, sd)
			sdHero := findComponentByKey(sd, "store-hero-"+id)
			if sdHero == nil || !sdHero.NoZoom {
				t.Fatalf("store detail hero banner should have NoZoom=true: %+v", sdHero)
			}
			storeHubBtn := findComponentByKey(sd, "open-topic-"+id)
			if storeHubBtn == nil || storeHubBtn.Title != tc.txt.topics.openGameHubBtn || storeHubBtn.Action.ID != openTopicPrefix+id {
				t.Fatalf("store detail missing Open Game Topic Hub button: %+v", storeHubBtn)
			}
			landing2 := act(t, h, nav, sd, storeHubBtn.Action.ID, nil)
			checkPublicStoreView(t, landing2)
			res2 := actionResult(t, h, nav, landing2, buildTopicPrefix+id, nil)
			if res2.OpenURL != wantBuildURL {
				t.Fatalf("store detail landing build OpenURL = %q, want %q", res2.OpenURL, wantBuildURL)
			}
			backSD := popTo(t, h, nav, landing2, sd)
			checkPublicStoreView(t, backSD)
			if findComponentByKey(backSD, "store-hero-"+id) == nil || findComponentByKey(backSD, "open-topic-"+id) == nil {
				t.Fatal("Back from unbuilt landing did not return to publicStoreGameDetailView")
			}
			if restored := popTo(t, h, nav, backSD, gd); restored.State != gd.State || findComponentByKey(restored, "hero-"+id) == nil {
				t.Fatal("Store lost its parent game after returning from a guide")
			}
		})
	}

	// Save a topic for firstApp and verify both detail pages switch to "Open Topic" with clean Back navigation!
	name := "Synthetic Adventure"
	_, err := a.stores.topics.Upsert(GameTopicUpdate{
		AppID:    firstApp,
		GameName: &name,
		Sections: []TopicSection{{ID: "s1", Title: "Overview", Kind: "overview", Markdown: "Saved guide body."}},
	}, now())
	if err != nil {
		t.Fatalf("seed topic: %v", err)
	}

	for _, tc := range []struct {
		locale string
		txt    *text
	}{
		{"en-US", &english},
		{"zh-Hans-CN", &chinese},
	} {
		t.Run("after_topic_exists/"+tc.locale, func(t *testing.T) {
			nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: tc.locale}
			overview := viewAnswer(t, h, nav)

			// 1. gameDetail -> Open Topic -> Back returns to gameDetail.
			gd := act(t, h, nav, overview, recentSection+"-game-"+id, nil)
			openBtn := findComponentByKey(gd, "open-topic-"+id)
			if openBtn == nil || openBtn.Title != tc.txt.topics.openTopicBtn || openBtn.Action.ID != openTopicPrefix+id {
				t.Fatalf("gameDetail missing Open Topic button: %+v", openBtn)
			}
			td := act(t, h, nav, gd, openBtn.Action.ID, nil)
			checkPublicStoreView(t, td)
			if findComponentByKey(td, "topic-section-md-"+id) == nil {
				t.Fatal("Open Topic from gameDetail did not render topic content")
			}
			backGD := popTo(t, h, nav, td, gd)
			checkPublicStoreView(t, backGD)
			if findComponentByKey(backGD, "open-topic-"+id) == nil || findComponentByKey(backGD, "open-store-page-"+id) == nil {
				t.Fatal("Back from Topic Detail did not return to gameDetail")
			}

			// 2. publicStoreGameDetailView -> Open Topic -> Back returns to publicStoreGameDetailView.
			sd := act(t, h, nav, gd, openStorePagePrefix+id, nil)
			storeOpenBtn := findComponentByKey(sd, "open-topic-"+id)
			if storeOpenBtn == nil || storeOpenBtn.Title != tc.txt.topics.openTopicBtn || storeOpenBtn.Action.ID != openTopicPrefix+id {
				t.Fatalf("store detail missing Open Topic button: %+v", storeOpenBtn)
			}
			td2 := act(t, h, nav, sd, storeOpenBtn.Action.ID, nil)
			checkPublicStoreView(t, td2)
			backSD := popTo(t, h, nav, td2, sd)
			checkPublicStoreView(t, backSD)
			if findComponentByKey(backSD, "store-hero-"+id) == nil || findComponentByKey(backSD, "open-topic-"+id) == nil {
				t.Fatal("Back from Topic Detail did not return to publicStoreGameDetailView")
			}
		})
	}

	// Zero-account unconfigured public Store mode can also open saved topics from Store detail.
	t.Run("unconfigured_store_detail_open_topic", func(t *testing.T) {
		fZero := newFakeSteam(t, time.Second)
		mockStoreDetail(fZero)
		zDir := t.TempDir()
		aZero := &app{}
		hZero := startPublicSteamHost(t, fZero, aZero, zDir, `{}`)
		nm := "Synthetic Adventure"
		if _, err := aZero.stores.topics.Upsert(GameTopicUpdate{
			AppID:    firstApp,
			GameName: &nm,
			Sections: []TopicSection{{ID: "s1", Title: "Start", Kind: "overview", Markdown: "Zero-account guide."}},
		}, time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
		nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: "en-US"}
		home := viewAnswer(t, hZero, nav)
		sd := act(t, hZero, nav, home, storeSection+"-game-"+id, nil)
		td := act(t, hZero, nav, sd, openTopicPrefix+id, nil)
		checkPublicStoreView(t, td)
		if md := findComponentByKey(td, "topic-section-md-"+id); md == nil || !strings.Contains(md.Text, "Zero-account guide.") {
			t.Fatalf("zero-account store detail did not open topic detail: %+v", md)
		}
		backSD := popTo(t, hZero, nav, td, sd)
		if findComponentByKey(backSD, "store-hero-"+id) == nil {
			t.Fatal("back from zero-account topic detail did not return to store detail")
		}
	})
}

func assertNoDevJargonInView(t *testing.T, label string, v wire.View) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("%s: marshal view: %v", label, err)
	}
	lower := strings.ToLower(string(raw))
	forbidden := []string{
		"零 token",
		"0 token",
		"zero token",
		"without using tokens",
		"写入本地上下文",
		"本地保存游戏上下文",
		"saves the game context locally",
		"正整数 steam appid",
		"positive steam appid",
		"无需先建攻略",
	}
	for _, phrase := range forbidden {
		if strings.Contains(lower, phrase) {
			t.Errorf("%s: rendered view still contains developer jargon %q", label, phrase)
		}
	}
}

func findSectionByKey(v wire.View, key string) *wire.Section {
	for i := range v.Sections {
		if v.Sections[i].Key == key {
			return &v.Sections[i]
		}
	}
	return nil
}

func detailActionView(t *testing.T, a *app, p wire.UIParams, prev wire.View, action string, values map[string]string) wire.View {
	t.Helper()
	p.Action, p.State, p.Values = action, prev.State, values
	res, err := a.action(context.Background(), &ext.UIRequest{UIParams: p})
	if err != nil {
		t.Fatalf("ui.action(%s): %v", action, err)
	}
	if res != nil && res.Push != nil {
		if action == "refresh" || res.Push.UI != "" || res.View != nil || res.Pop {
			t.Fatalf("unexpected detail push: %+v", res)
		}
		p.Action, p.State, p.Values = "", res.Push.State, nil
		res.View, err = a.render(context.Background(), &ext.UIRequest{UIParams: p})
		requireStoreOK(t, err)
	}
	if res == nil || res.View == nil {
		t.Fatalf("ui.action(%s) returned nil view: %+v", action, res)
	}
	raw, err := json.Marshal(res.View)
	if err != nil {
		t.Fatalf("marshal detail view: %v", err)
	}
	var roundTripped wire.View
	if err := json.Unmarshal(raw, &roundTripped); err != nil {
		t.Fatalf("unmarshal detail view: %v", err)
	}
	if err := wire.CheckView(&roundTripped); err != nil {
		t.Fatalf("wire.CheckView(%s): %v", action, err)
	}
	return roundTripped
}

func TestGuideFreshnessUsesContentTimeAndCachedOfficialUpdates(t *testing.T) {
	for _, version := range []int{12, 15} {
		t.Run(fmt.Sprintf("v%d", version), func(t *testing.T) {
			fake := newFakeSteam(t, time.Second)
			now, _ := syntheticClock()
			application := &app{}
			host := startCacheHost(t, application, fake.http, fake.key, t.TempDir(), fmt.Sprintf(`{"steam_id":%q}`, fixtureID), now)
			patchTime := now().Add(-time.Hour)
			_, err := application.stores.topics.Upsert(exampleTopicUpdate(firstApp), patchTime.Add(-24*time.Hour))
			requireStoreOK(t, err)
			id := appIDText(firstApp)
			nav := dslNav(version, "en")
			open := func() wire.View {
				view := detailActionView(t, application, nav, wire.View{}, openTopicPrefix+id, nil)
				requireStoreOK(t, checkDSLVersion(view, version))
				contains(t, findComponentByKey(view, "topic-section-md-"+id).Text, "ryanmen")
				return view
			}
			cache := func(scope, title string, date int64) {
				application.publicData.news.Read(t.Context(), id+scope, newsTTL, true, func(context.Context) (*[]gameNewsItem, problem) {
					return &[]gameNewsItem{{AppID: firstApp, Title: title, Date: date}}, ""
				})
			}
			cache("/false/false", "Unofficial", now().Unix())
			if findComponentByKey(open(), "topic-patch-stale-"+id) != nil {
				t.Fatal("mixed-feed news was treated as official")
			}
			cache("/true/false", "Old patch", patchTime.Add(-48*time.Hour).Unix())
			cache("/true/true", "Patch 3.1", patchTime.Unix())
			view := open()
			hint := findComponentByKey(view, "topic-patch-stale-"+id)
			if hint == nil || hint.Action == nil || hint.Action.ID != topicRefreshAction {
				t.Fatalf("missing revision shortcut without synced-news metadata: %+v", hint)
			}
			contains(t, hint.Subtitle, "Patch 3.1", patchTime.Format(time.DateOnly))
			if active, err := application.stores.topics.Context(); err != nil || active != nil {
				t.Fatalf("reading triggered AI handoff: %+v, %v", active, err)
			}
			actionResult(t, host, nav, view, hint.Action.ID, nil)
			active, err := application.stores.topics.Context()
			requireStoreOK(t, err)
			contains(t, active.Notes, "Patch 3.1")
			for _, revised := range []time.Time{patchTime, now()} {
				_, err = application.stores.topics.Upsert(GameTopicUpdate{AppID: firstApp, LastSyncedNewsAt: new(int64(1))}, revised)
				requireStoreOK(t, err)
				if findComponentByKey(open(), "topic-patch-stale-"+id) != nil {
					t.Fatal("a current guide was marked outdated")
				}
			}
			if fake.hit(newsForAppPath) != 0 {
				t.Fatal("local guide should not request news")
			}
		})
	}
}

func TestTopicDetailSplitLayoutV15LocalTabsAndV12DowngradeBilingual(t *testing.T) {
	const sts2AppID uint32 = 2868840

	f := newFakeSteam(t, time.Second)
	dir := t.TempDir()
	now, _ := syntheticClock()
	a := &app{}
	cfg := fmt.Sprintf(`{"steam_id":%q,"country_code":"US"}`, fixtureID)
	h := startCacheHost(t, a, f.http, f.key, dir, cfg, now)

	// Warm library cache via Overview.
	navWarm := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 15, Platform: wire.PlatformWeb, Locale: "zh-Hans-CN"}
	overview := viewAnswer(t, h, navWarm)

	for _, locale := range []string{"zh-Hans-CN", "en-US"} {
		t.Run("unbuilt_sts2_split_and_mobile/"+locale, func(t *testing.T) {
			// Desktop Web (v15) -> split layout with cover inside side pane and zero AppID badge at hero.
			navWeb := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 15, Platform: wire.PlatformWeb, Locale: locale}
			unbuilt := act(t, h, navWeb, overview, openTopicPrefix+appIDText(sts2AppID), nil)
			checkPublicStoreView(t, unbuilt)
			assertNoDevJargonInView(t, "unbuilt-sts2-"+locale, unbuilt)

			if unbuilt.Layout != wire.LayoutSplit {
				t.Fatalf("expected split layout on desktop/web, got %q", unbuilt.Layout)
			}
			if unbuilt.Model != nil {
				t.Fatalf("unbuilt landing should not emit View.Model, got %+v", unbuilt.Model)
			}
			if len(unbuilt.Sections) == 0 || len(unbuilt.Sections[0].Items) == 0 || unbuilt.Sections[0].Items[0].Type != wire.ComponentHeader {
				t.Fatalf("expected main Header first to prevent duplicate title, got %+v", unbuilt.Sections)
			}
			if unbuilt.Sections[0].Items[0].Title != unbuilt.Title {
				t.Fatalf("first Header title %q != View.Title %q", unbuilt.Sections[0].Items[0].Title, unbuilt.Title)
			}
			for _, b := range unbuilt.Sections[0].Items[0].Badges {
				if strings.Contains(strings.ToLower(b.Text), "appid") {
					t.Fatalf("hero badges should not prominently display AppID: %+v", unbuilt.Sections[0].Items[0].Badges)
				}
			}
			side := findSectionByKey(unbuilt, "topic-side-info")
			if side == nil || side.Pane != wire.PaneSide {
				t.Fatalf("expected topic-side-info section in pane=side, got %+v", side)
			}
			var sideHasCover bool
			for _, it := range side.Items {
				if it.Key == "topic-hero-"+appIDText(sts2AppID) && it.Type == wire.ComponentImage {
					sideHasCover = true
				}
			}
			if !sideHasCover {
				t.Fatalf("expected compact cover image inside side pane, got %+v", side.Items)
			}
			if findComponentByKey(unbuilt, buildTopicPrefix+appIDText(sts2AppID)) == nil ||
				findComponentByKey(unbuilt, "topic-open-store-"+appIDText(sts2AppID)) == nil {
				t.Fatal("unbuilt landing missing primary AI guide or Store action")
			}

			// Mobile native (iOS) -> compact stack layout without standalone hero image.
			navIOS := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 15, Platform: wire.PlatformIos, Locale: locale}
			mobile := act(t, h, navIOS, overview, openTopicPrefix+appIDText(sts2AppID), nil)
			checkPublicStoreView(t, mobile)
			if mobile.Layout != "" {
				t.Fatalf("expected stack layout on mobile native iOS, got %q", mobile.Layout)
			}
			if findComponentByKey(mobile, "topic-hero-"+appIDText(sts2AppID)) != nil {
				t.Fatal("mobile native stack should omit giant standalone cover image")
			}
		})
	}

	// Seed a rich Slay the Spire 2 topic (2868840) with chapters, sortable reference tables, drills, and sources.
	sts2Name := "Slay the Spire 2"
	sts2Sub := "Act 1–3 builds, relic reference & decision drills"
	_, err := a.stores.topics.Upsert(GameTopicUpdate{
		AppID:    sts2AppID,
		GameName: &sts2Name,
		Subtitle: &sts2Sub,
		Tags:     []string{"roguelike", "deckbuilder"},
		Sections: []TopicSection{
			{ID: "ironclad", Title: "Ironclad Scaling", Kind: "builds", Markdown: "## Ironclad\n\nBuild exhaust engines early and prioritize draw density."},
			{ID: "necrobinder", Title: "Necrobinder Opening", Kind: "tips", Markdown: "## Necrobinder\n\nBalance soul generation with block stability before Act 1 elites."},
		},
		Tables: []TopicTable{
			{
				ID:      "relics",
				Title:   "Boss Relics Priority",
				Columns: []string{"Relic", "Tier", "Energy", "Notes"},
				Rows: [][]string{
					{"Runic Pyramid", "S", "0", "Retains hand each turn for combo turns"},
					{"Coffee Dripper", "A", "1", "Extra energy with zero combat downside"},
					{"Snecko Eye", "A", "0", "Draw 2 per turn; excels with 2+ cost cards"},
				},
				Tags: []string{"relics", "boss"},
			},
		},
		Drills: []TopicDrill{
			{
				ID:          "d1",
				Title:       "Act 1 Elite Pathing",
				Prompt:      "You have 26 HP, a campfire ahead, and a forced elite in two floors. What is the safer line?",
				Choices:     []string{"Upgrade Bash for burst", "Rest to protect HP buffer", "Buy a random potion"},
				AnswerIndex: 1,
				Explanation: "Preserving HP before an Act 1 elite prevents fatal low-rolls.",
				Difficulty:  "medium",
			},
		},
		Sources: []TopicSource{
			{Title: "Official Patch Notes", URL: "https://store.steampowered.com/news/app/2868840", Note: "Early Access balance pass"},
		},
	}, now())
	if err != nil {
		t.Fatalf("seed sts2 topic: %v", err)
	}

	for _, locale := range []string{"zh-Hans-CN", "en-US"} {
		t.Run("built_sts2_v15_local_tabs/"+locale, func(t *testing.T) {
			nav15 := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 15, Platform: wire.PlatformWeb, Locale: locale}
			v15 := detailActionView(t, a, nav15, overview, openTopicPrefix+appIDText(sts2AppID), nil)
			checkPublicStoreView(t, v15)
			assertNoDevJargonInView(t, "built-sts2-v15-"+locale, v15)

			if v15.Layout != wire.LayoutSplit {
				t.Fatalf("expected split layout on v15 web, got %q", v15.Layout)
			}
			if v15.Model == nil || string(v15.Model.AdditionalProperties[topicViewModelKey]) != `"sections"` {
				t.Fatalf("expected v15 View.Model[%q]=\"sections\", got %+v", topicViewModelKey, v15.Model)
			}
			ctrl := findComponentByKey(v15, "topic-subview")
			if ctrl == nil || ctrl.Type != wire.ComponentControlBar || ctrl.Kind != wire.ControlBarKindPills ||
				ctrl.Bind != topicViewModelKey || len(ctrl.Options) != 4 {
				t.Fatalf("expected v15 pills control_bar bound to %q with 4 options, got %+v", topicViewModelKey, ctrl)
			}

			// All 4 tab groups must be present and gated by distinct Visible $expr bindings.
			tabChecks := []struct {
				sectionKey string
				wantTab    string
			}{
				{"topic-section-body", topicViewSections},
				{"topic-table-sec-0", topicViewTables},
				{"topic-drills-summary", topicViewDrills},
				{"topic-manage", topicViewSources},
			}
			for _, tc := range tabChecks {
				sec := findSectionByKey(v15, tc.sectionKey)
				if sec == nil {
					t.Fatalf("v15 view missing local-switched section %q", tc.sectionKey)
				}
				if sec.Visible == nil {
					t.Fatalf("v15 section %q missing Visible expression", tc.sectionKey)
				}
				if !strings.Contains(string(*sec.Visible), `"`+tc.wantTab+`"`) {
					t.Fatalf("v15 section %q Visible = %s, want tab %q", tc.sectionKey, string(*sec.Visible), tc.wantTab)
				}
			}

			// Verify chapter picker uses 2 columns and table enables sortable + numeric right-alignment.
			picker := findSectionByKey(v15, "topic-sections-picker")
			if picker == nil || picker.Columns != 2 {
				t.Fatalf("expected 2-column chapter picker section, got %+v", picker)
			}
			tbl := findComponentByKey(v15, "topic-table-0")
			if tbl == nil || !tbl.Sortable {
				t.Fatalf("expected sortable table on v15, got %+v", tbl)
			}
			if len(tbl.Columns) < 3 || tbl.Columns[2].Align != wire.TableAlignEnd {
				t.Fatalf("expected numeric Energy column aligned end, got %+v", tbl.Columns)
			}

			// Verify PR 4 P2 fix: v15 tables tab embeds a keyword search box gated by Visible="tables"
			// (keeping zero-roundtrip switching intact without leaking a top-level search bar onto other tabs).
			if v15.Search != nil {
				t.Fatalf("v15 local-tab topic should use inline tables search rather than top-level Search, got %+v", v15.Search)
			}
			searchSec := findSectionByKey(v15, "topic-wiki-search")
			if searchSec == nil || searchSec.Visible == nil || !strings.Contains(string(*searchSec.Visible), `"`+topicViewTables+`"`) {
				t.Fatalf("v15 view missing tables-gated topic-wiki-search section: %+v", searchSec)
			}
			searchInput := findComponentByKey(v15, "topic-wiki-search-input")
			searchBtn := findComponentByKey(v15, "topic-wiki-search-submit")
			if searchInput == nil || searchInput.Type != wire.ComponentField || searchInput.Name != "q" ||
				searchBtn == nil || searchBtn.Action == nil || searchBtn.Action.ID != topicSearchAction || !searchBtn.Action.Submit {
				t.Fatalf("v15 tables search box missing input/submit controls: input=%+v btn=%+v", searchInput, searchBtn)
			}

			// Submitting a keyword search on v15 filters rows and keeps model on "tables".
			searched := detailActionView(t, a, nav15, v15, topicSearchAction, map[string]string{"q": "Snecko Eye"})
			checkPublicStoreView(t, searched)
			if searched.Model == nil || string(searched.Model.AdditionalProperties[topicViewModelKey]) != `"tables"` {
				t.Fatalf("v15 search should keep View.Model[%q]=\"tables\", got %+v", topicViewModelKey, searched.Model)
			}
			filteredTbl := findComponentByKey(searched, "topic-table-0")
			if filteredTbl == nil || len(filteredTbl.Rows) != 1 || filteredTbl.Rows[0][0] != "Snecko Eye" {
				t.Fatalf("v15 search did not filter STS2 table rows: %+v", filteredTbl)
			}
			if findComponentByKey(searched, "topic-wiki-clear") == nil {
				t.Fatal("v15 filtered tables missing clear search button")
			}

			// Clearing the v15 search restores all 3 relic rows while staying on "tables".
			cleared := detailActionView(t, a, nav15, searched, topicClearSearchAction, nil)
			checkPublicStoreView(t, cleared)
			if cleared.Model == nil || string(cleared.Model.AdditionalProperties[topicViewModelKey]) != `"tables"` {
				t.Fatalf("v15 clear search should stay on tables tab, got %+v", cleared.Model)
			}
			restoredTbl := findComponentByKey(cleared, "topic-table-0")
			if restoredTbl == nil || len(restoredTbl.Rows) != 3 {
				t.Fatalf("v15 clear search did not restore STS2 rows: %+v", restoredTbl)
			}
		})

		t.Run("built_sts2_v12_downgrade/"+locale, func(t *testing.T) {
			nav12 := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Platform: wire.PlatformWeb, Locale: locale}
			v12 := act(t, h, nav12, overview, openTopicPrefix+appIDText(sts2AppID), nil)
			checkPublicStoreView(t, v12)
			assertNoDevJargonInView(t, "built-sts2-v12-"+locale, v12)

			if v12.Model != nil {
				t.Fatalf("v12 downgrade must not emit View.Model, got %+v", v12.Model)
			}
			seg := findComponentByKey(v12, "topic-subview")
			if seg == nil || seg.Type != wire.ComponentSegmented || seg.Action == nil || seg.Action.ID != topicViewAction {
				t.Fatalf("v12 downgrade must fall back to server-side segmented control, got %+v", seg)
			}
			for _, sec := range v12.Sections {
				if sec.Visible != nil {
					t.Fatalf("v12 downgrade must not emit Section.Visible on %q: %s", sec.Key, string(*sec.Visible))
				}
			}
			// On sections tab, mutually-exclusive tables/drills/sources must NOT be dumped into one long list!
			if findComponentByKey(v12, "topic-section-md-"+appIDText(sts2AppID)) == nil {
				t.Fatal("v12 sections tab missing active guide markdown")
			}
			if findComponentByKey(v12, "topic-table-0") != nil ||
				findComponentByKey(v12, "topic-drills-stats") != nil ||
				findComponentByKey(v12, "topic-delete-"+appIDText(sts2AppID)) != nil {
				t.Fatal("v12 downgrade leaked inactive tabs into the sections view")
			}

			// Server-side switch to tables works cleanly on v12 and omits sections/drills/sources.
			v12Tables := act(t, h, nav12, v12, topicViewAction, map[string]string{topicViewField: topicViewTables})
			checkPublicStoreView(t, v12Tables)
			tbl12 := findComponentByKey(v12Tables, "topic-table-0")
			if tbl12 == nil || tbl12.Sortable {
				t.Fatalf("v12 tables view should render non-sortable table, got %+v", tbl12)
			}
			if findComponentByKey(v12Tables, "topic-section-md-"+appIDText(sts2AppID)) != nil {
				t.Fatal("v12 tables view should not include guide markdown")
			}
			if v12Tables.Search == nil || v12Tables.Search.Action.ID != topicSearchAction {
				t.Fatalf("v12 tables downgrade missing top-level Search bar: %+v", v12Tables.Search)
			}
			if findComponentByKey(v12Tables, "topic-wiki-search-input") != nil {
				t.Fatal("v12 tables downgrade should not duplicate inline search input")
			}
		})
	}
}

func TestMahjongTopicWebSinglePushAndCleanEmptyStats(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	dir := t.TempDir()
	now, _ := syntheticClock()
	a := &app{}
	cfg := fmt.Sprintf(`{"steam_id":%q,"country_code":"US"}`, fixtureID)
	h := startCacheHost(t, a, f.http, f.key, dir, cfg, now)

	for _, locale := range []string{"zh-Hans-CN", "en-US"} {
		t.Run("web_mahjong_clean_and_split_entries/"+locale, func(t *testing.T) {
			navWeb := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 15, Platform: wire.PlatformWeb, Locale: locale}
			overview := viewAnswer(t, h, navWeb)
			ms := act(t, h, navWeb, overview, openTopicPrefix+appIDText(mahjongSoulAppID), nil)
			checkPublicStoreView(t, ms)
			assertNoDevJargonInView(t, "mahjong-web-"+locale, ms)

			if ms.Layout != wire.LayoutSplit {
				t.Fatalf("Mahjong Soul web topic should use split layout, got %q", ms.Layout)
			}
			if findComponentByKey(ms, "topic-mahjong-preview") != nil {
				t.Fatal("Mahjong Soul topic must not render legacy static board preview")
			}
			if findComponentByKey(ms, "topic-mahjong-stats") != nil {
				t.Fatal("Mahjong Soul topic with 0 attempts must not render empty practice stats card")
			}
			primary := findComponentByKey(ms, "topic-mahjong-open-trainer")
			secondary := findComponentByKey(ms, "topic-mahjong-open-analyzer")
			if primary == nil || secondary == nil {
				t.Fatalf("missing Mahjong launch entries: primary=%+v secondary=%+v", primary, secondary)
			}
			if primary.Title == secondary.Title {
				t.Fatalf("Web primary and secondary entries must be distinct: %q", primary.Title)
			}

			// Primary enters 2.5D Web table via Push; secondary opens standard declarative analyzer View!
			pRes := actionResult(t, h, navWeb, ms, openMahjongAction, nil)
			if pRes.Push == nil || pRes.Push.UI != "mahjong-table" || pRes.View != nil {
				t.Fatalf("Web primary Mahjong button should push mahjong-table, got %+v", pRes)
			}
			sRes := actionResult(t, h, navWeb, ms, openMahjongAnalyzerAction, nil)
			analyzer := pushedView(t, h, navWeb, sRes)
			if findComponentByKey(analyzer, "mahjong-analyzer-empty") == nil {
				t.Fatal("Web secondary Mahjong entry did not open standard WWYD analyzer view")
			}
		})
	}
}
