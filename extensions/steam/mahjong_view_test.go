package main

import (
	"encoding/json"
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

	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func mahjongHandFromBoard(t *testing.T, v wire.View, key string) string {
	t.Helper()
	comp := findComponentByKey(v, key)
	if comp == nil || comp.Type != wire.ComponentImage || comp.Src == nil {
		t.Fatalf("missing Mahjong board ComponentImage %q: %+v", key, comp)
	}
	if comp.Aspect != wire.ImageAspectAuto || comp.Fit != wire.ImageFitFit || !comp.NoZoom {
		t.Fatalf("board %q must use aspect=auto, fit=fit, no_zoom=true; got %+v", key, comp)
	}
	parts := strings.Split(strings.TrimPrefix(comp.Src.Ref, refMahjongBoard+":"), ":")
	if len(parts) != 4 || parts[1] == "" {
		t.Fatalf("unexpected board ref %q", comp.Src.Ref)
	}
	return parts[1]
}

func assertNoLegacyMahjongTextRows(t *testing.T, v wire.View) {
	t.Helper()
	for _, sec := range v.Sections {
		for _, item := range sec.Items {
			if item.Key == "mahjong-back" || item.Key == "mahjong-hand-summary" || item.Key == "mahjong-analyzer-hand" {
				t.Fatalf("legacy component %q should be removed from redesigned view", item.Key)
			}
			if strings.HasPrefix(item.Key, "mahjong-trainer-suit-") || strings.HasPrefix(item.Key, "mahjong-analyzer-suit-") {
				t.Fatalf("legacy plain-text suit row %q should be removed", item.Key)
			}
			if item.Type == wire.ComponentRow && strings.HasPrefix(item.Key, "mahjong-pick-") {
				t.Fatalf("legacy vertical discard row %q should be replaced by ComponentGrid", item.Key)
			}
		}
	}
}

func assertAllMahjongImagesServePNG(t *testing.T, h *exttest.Host, v wire.View) {
	t.Helper()
	refs := wire.ImageRefs(&v)
	if len(refs) == 0 {
		t.Fatal("expected Mahjong view to emit ui.image refs")
	}
	for _, ref := range refs {
		var img wire.UIImage
		if err := h.Call("ui.image", wire.UIImageParams{Contribution: extensionID, Ref: ref, Width: 1280}, &img); err != nil {
			t.Fatalf("ui.image(%q) failed: %v", ref, err)
		}
		checked, err := wire.CheckImage(&img)
		if err != nil {
			t.Fatalf("ui.image(%q) failed wire.CheckImage: %v", ref, err)
		}
		if checked.Mime != "image/png" {
			t.Fatalf("ui.image(%q) mime = %q, want image/png", ref, checked.Mime)
		}
	}
}

func TestMahjongReviewPromptMatchesManifest(t *testing.T) {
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
	var found bool
	for _, p := range doc.Contributes.Prompts {
		if p.ID != mahjongReviewPromptID {
			continue
		}
		found = true
		if p.Kind != "quick" {
			t.Fatalf("manifest prompt %q kind = %q, want quick", p.ID, p.Kind)
		}
		if p.Text != mahjongReviewPromptText {
			t.Fatalf("mahjongReviewPromptText drifted from persona-extension.json:\n got: %q\nwant: %q", mahjongReviewPromptText, p.Text)
		}
		gotURL := topicComposeURL(mahjongReviewPromptID, mahjongReviewPromptText)
		wantURL := "persona://compose?prompt=" + url.QueryEscape(p.ID) + "&text=" + url.QueryEscape(p.Text)
		if gotURL != wantURL {
			t.Fatalf("compose URL = %q, want %q", gotURL, wantURL)
		}
	}
	if !found {
		t.Fatalf("persona-extension.json missing prompt %q", mahjongReviewPromptID)
	}
}

func TestMahjongI18nFormatVerbsAndSegmentedLimits(t *testing.T) {
	verbRe := regexp.MustCompile(`%[#0\-+ ]*(?:\d+|\*)?(?:\.(?:\d+|\*))?[a-zA-Z%]`)
	verbs := func(s string) []string { return verbRe.FindAllString(s, -1) }

	// Segmented choice titles must be 1..12 runes for wire.CheckView.
	for name, m := range map[string]mahjongText{"en": english.mahjong, "zh": chinese.mahjong} {
		for _, label := range []string{m.modeTrainer, m.modeAnalyzer} {
			if n := utf8.RuneCountInString(label); n == 0 || n > 12 {
				t.Errorf("%s segmented title %q has %d runes (must be 1..12)", name, label, n)
			}
		}
	}

	pairs := []struct {
		name   string
		en, zh string
	}{
		{"hubStatsFmt", english.mahjong.hubStatsFmt, chinese.mahjong.hubStatsFmt},
		{"nShantenFmt", english.mahjong.nShantenFmt, chinese.mahjong.nShantenFmt},
		{"discardChoiceFmt", english.mahjong.discardChoiceFmt, chinese.mahjong.discardChoiceFmt},
		{"discardChoiceMultiFmt", english.mahjong.discardChoiceMultiFmt, chinese.mahjong.discardChoiceMultiFmt},
		{"feedbackOptimalTitle", english.mahjong.feedbackOptimalTitle, chinese.mahjong.feedbackOptimalTitle},
		{"feedbackOptimalDetail", english.mahjong.feedbackOptimalDetail, chinese.mahjong.feedbackOptimalDetail},
		{"feedbackSuboptimalTitle", english.mahjong.feedbackSuboptimalTitle, chinese.mahjong.feedbackSuboptimalTitle},
		{"feedbackSuboptimalDetail", english.mahjong.feedbackSuboptimalDetail, chinese.mahjong.feedbackSuboptimalDetail},
		{"ukeireCountFmt", english.mahjong.ukeireCountFmt, chinese.mahjong.ukeireCountFmt},
		{"analyzerVisibleCaption", english.mahjong.analyzerVisibleCaption, chinese.mahjong.analyzerVisibleCaption},
		{"missedRowSubtitleFmt", english.mahjong.missedRowSubtitleFmt, chinese.mahjong.missedRowSubtitleFmt},
		{"visibleDeductedNote", english.mahjong.visibleDeductedNote, chinese.mahjong.visibleDeductedNote},
		{"invalidInputDetailFmt", english.mahjong.invalidInputDetailFmt, chinese.mahjong.invalidInputDetailFmt},
		{"presetBtnFmt", english.mahjong.presetBtnFmt, chinese.mahjong.presetBtnFmt},
	}
	for _, p := range pairs {
		if gotEN, gotZH := verbs(p.en), verbs(p.zh); !slices.Equal(gotEN, gotZH) {
			t.Errorf("%s format verbs differ: en=%v zh=%v", p.name, gotEN, gotZH)
		}
	}
}

func TestMahjongEntryActionsByPlatform(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	cfg := fmt.Sprintf(`{"steam_id":%q,"country_code":"US"}`, fixtureID)
	h := startPublicSteamHost(t, f, &app{}, t.TempDir(), cfg)
	for _, client := range []struct {
		name     string
		platform string
		wantPush bool
	}{
		{name: "web", platform: "web", wantPush: true},
		{name: "mixed-case web", platform: "Web", wantPush: true},
		{name: "ios", platform: "ios"},
		{name: "mac", platform: "mac"},
		{name: "android", platform: "android"},
		{name: "unspecified"},
	} {
		t.Run(client.name, func(t *testing.T) {
			nav := wire.UIParams{
				Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage,
				UIVersion: 12, Platform: client.platform,
			}
			home := viewAnswer(t, h, nav)
			hub := act(t, h, nav, home, topicsAction, nil)
			tile := findTileByKey(hub, "topics-featured-grid", "topic-tile-1329410")
			if tile == nil || tile.Action == nil {
				t.Fatal("missing Mahjong Soul game entry")
			}
			landing := act(t, h, nav, hub, tile.Action.ID, nil)
			for _, entry := range []struct {
				buttonKey     string
				viewKey       string
				webShouldPush bool
			}{
				{buttonKey: "topic-mahjong-open-trainer", viewKey: "mahjong-board", webShouldPush: true},
				{buttonKey: "topic-mahjong-open-analyzer", viewKey: "mahjong-analyzer-empty", webShouldPush: false},
			} {
				t.Run(entry.buttonKey, func(t *testing.T) {
					button := findComponentByKey(landing, entry.buttonKey)
					if button == nil || button.Action == nil {
						t.Fatalf("missing action on %s", entry.buttonKey)
					}
					params := nav
					params.Action, params.State = button.Action.ID, landing.State
					var result wire.ActionResult
					if err := h.Call("ui.action", params, &result); err != nil {
						t.Fatal(err)
					}
					if client.wantPush && entry.webShouldPush {
						if result.Push == nil || result.Push.UI != "mahjong-table" || result.View != nil {
							t.Fatalf("want Mahjong Web subpage push, got push %+v, view present %t", result.Push, result.View != nil)
						}
						return
					}
					standard := pushedView(t, h, nav, result)
					if findComponentByKey(standard, entry.viewKey) == nil {
						t.Fatalf("missing declarative component %q", entry.viewKey)
					}
				})
			}
		})
	}
}

func TestMahjongEntryPointsConfiguredAndPublicModesBilingual(t *testing.T) {
	// 1. Configured mode: Topics Hub -> Mahjong Soul cover tile -> Mahjong Soul immersive landing page (with live 3D table preview)
	// -> Mahjong Table Trainer / WWYD Analyzer -> Back to Mahjong Soul page -> Back to Topics Hub.
	t.Run("configured_hub_and_topic_detail", func(t *testing.T) {
		f := newFakeSteam(t, time.Second)
		dir := t.TempDir()
		now, _ := syntheticClock()
		a := &app{}
		cfg := fmt.Sprintf(`{"steam_id":%q,"country_code":"US"}`, fixtureID)
		h := startCacheHost(t, a, f.http, f.key, dir, cfg, now)

		navEN := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: "en-US"}
		overview := viewAnswer(t, h, navEN)
		playerHits := f.hit(playerPath)
		ownedHits := f.hit(ownedPath)
		recentHits := f.hit(recentPath)

		for _, tc := range []struct {
			locale string
			txt    *text
		}{
			{"en-US", &english},
			{"zh-Hans-CN", &chinese},
		} {
			nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: tc.locale}
			hub := act(t, h, nav, overview, topicsAction, nil)
			checkPublicStoreView(t, hub)
			assertNoPlayIconInView(t, "topics-hub-mj-"+tc.locale, &hub)

			// Standalone top-level tool row must be gone; entry is via Mahjong Soul 16:9 game cover tile.
			if findComponentByKey(hub, "topics-tool-mahjong") != nil {
				t.Fatal("legacy topics-tool-mahjong row should be removed")
			}
			msTile := findTileByKey(hub, "topics-featured-grid", "topic-tile-1329410")
			if msTile == nil || msTile.Badge == nil || msTile.Badge.Text != tc.txt.topics.mahjongTableBadge ||
				msTile.Action == nil || msTile.Action.ID != openTopicPrefix+"1329410" {
				t.Fatalf("Topics Hub missing Mahjong Soul cover tile (%s): %+v", tc.locale, msTile)
			}

			// Tap Mahjong Soul cover -> unbuilt workspace without legacy static board preview.
			landing := act(t, h, nav, hub, openTopicPrefix+"1329410", nil)
			checkPublicStoreView(t, landing)
			assertNoPlayIconInView(t, "mahjong-landing-"+tc.locale, &landing)
			if findComponentByKey(landing, "topic-mahjong-preview") != nil {
				t.Fatalf("legacy static Mahjong preview image should be removed (%s)", tc.locale)
			}
			if findComponentByKey(landing, "topic-mahjong-open-trainer") == nil ||
				findComponentByKey(landing, "topic-mahjong-open-analyzer") == nil {
				t.Fatalf("Mahjong Soul landing missing trainer/WWYD launch entries (%s)", tc.locale)
			}

			// Enter Mahjong Table Trainer from Mahjong Soul landing page.
			trainer := act(t, h, nav, landing, openMahjongAction, nil)
			checkPublicStoreView(t, trainer)
			assertNoPlayIconInView(t, "mahjong-trainer-"+tc.locale, &trainer)
			assertNoLegacyMahjongTextRows(t, trainer)
			if len(trainer.Sections) == 0 || trainer.Sections[0].Link == nil || trainer.Sections[0].Link.Action.ID != "back" {
				t.Fatalf("header section missing sleek Back SectionLink (%s): %+v", tc.locale, trainer.Sections[0].Link)
			}
			if findComponentByKey(trainer, "mahjong-stats") == nil || findComponentByKey(trainer, "mahjong-board") == nil ||
				findComponentByKey(trainer, "mahjong-picker-grid") == nil {
				t.Fatalf("trainer view missing stats, board image, or picker grid (%s)", tc.locale)
			}
			assertAllMahjongImagesServePNG(t, h, trainer)

			// First Back returns to Mahjong Soul landing page; second Back returns to Topics Hub.
			backLanding := popTo(t, h, nav, trainer, landing)
			checkPublicStoreView(t, backLanding)
			if findComponentByKey(backLanding, "topic-mahjong-open-trainer") == nil {
				t.Fatalf("Back from trainer did not return to Mahjong Soul landing page (%s)", tc.locale)
			}
			// Direct jump into WWYD Analyzer also returns cleanly to Mahjong Soul landing page.
			wwyd := act(t, h, nav, backLanding, openMahjongAnalyzerAction, nil)
			checkPublicStoreView(t, wwyd)
			if findComponentByKey(wwyd, "mahjong-analyzer-empty") == nil {
				t.Fatalf("direct open-mahjong-analyzer did not open Analyzer mode (%s)", tc.locale)
			}
			backLanding2 := popTo(t, h, nav, wwyd, backLanding)
			if findComponentByKey(backLanding2, "topic-mahjong-open-trainer") == nil {
				t.Fatalf("Back from direct WWYD did not return to Mahjong Soul landing page (%s)", tc.locale)
			}
			backHub := popTo(t, h, nav, backLanding2, hub)
			checkPublicStoreView(t, backHub)
			if backHub.Tabs != nil || findSectionByKey(backHub, "topics-hub-intro") == nil || findTileByKey(backHub, "topics-featured-grid", "topic-tile-1329410") == nil {
				t.Fatalf("Second Back did not return to Topics Hub (%s): %+v", tc.locale, backHub.Tabs)
			}
		}

		if f.hit(playerPath) != playerHits || f.hit(ownedPath) != ownedHits || f.hit(recentPath) != recentHits {
			t.Fatal("Mahjong Trainer entry unexpectedly triggered Steam network calls")
		}

		// Save a Mahjong Soul topic (AppID 1329410) WITHOUT explicitly declaring mahjong_trainer module:
		// Topic Detail must still showcase the live Mahjong table preview and Back must return to Topic Detail.
		msName := "Mahjong Soul"
		if _, err := a.stores.topics.Upsert(GameTopicUpdate{
			AppID:    mahjongSoulAppID,
			GameName: &msName,
			Sections: []TopicSection{{ID: "basics", Title: "Riichi Basics", Kind: "overview", Markdown: "Five-block theory."}},
		}, now()); err != nil {
			t.Fatalf("seed Mahjong Soul topic: %v", err)
		}
		for _, tc := range []struct {
			locale string
			txt    *text
		}{
			{"en-US", &english},
			{"zh-Hans-CN", &chinese},
		} {
			nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: tc.locale}
			hub := act(t, h, nav, overview, topicsAction, nil)
			detail := act(t, h, nav, hub, openTopicPrefix+appIDText(mahjongSoulAppID), nil)
			checkPublicStoreView(t, detail)

			if findComponentByKey(detail, "topic-mahjong-preview") != nil {
				t.Fatalf("saved Mahjong Soul Topic Detail should not render legacy static preview (%s)", tc.locale)
			}
			if findComponentByKey(detail, "topic-mahjong-open-trainer") == nil ||
				findComponentByKey(detail, "topic-section-md-"+appIDText(mahjongSoulAppID)) == nil {
				t.Fatalf("saved Mahjong Soul Topic Detail missing table launch or guide markdown (%s)", tc.locale)
			}

			trainer := act(t, h, nav, detail, openMahjongAction, nil)
			checkPublicStoreView(t, trainer)
			if findComponentByKey(trainer, "mahjong-board") == nil {
				t.Fatalf("opening trainer from Mahjong Soul Topic Detail failed (%s)", tc.locale)
			}

			// First Back returns to Mahjong Soul Topic Detail, second Back returns to Topics Hub.
			backDetail := popTo(t, h, nav, trainer, detail)
			checkPublicStoreView(t, backDetail)
			if findComponentByKey(backDetail, "topic-mahjong-open-trainer") == nil ||
				findComponentByKey(backDetail, "topic-section-md-"+appIDText(mahjongSoulAppID)) == nil {
				t.Fatalf("Back from trainer did not return to Mahjong Soul Topic Detail (%s)", tc.locale)
			}
			backHub := popTo(t, h, nav, backDetail, hub)
			checkPublicStoreView(t, backHub)
			if backHub.Tabs != nil || findSectionByKey(backHub, "topics-hub-intro") == nil {
				t.Fatalf("Second Back did not return to Topics Hub (%s)", tc.locale)
			}
		}
	})

	// 2. Public SteamID-only mode (no Web API key): Topics Hub -> Mahjong Soul cover -> table -> Back -> Back with zero keyed calls.
	t.Run("public_steamid_only_mode", func(t *testing.T) {
		fPub := newFakeSteam(t, time.Second)
		pubDir := t.TempDir()
		aPub := &app{}
		hPub := startPublicSteamHost(t, fPub, aPub, pubDir, fmt.Sprintf(`{"steam_id":%q,"country_code":"US"}`, fixtureID))

		for _, loc := range []string{"en-US", "zh-Hans-CN"} {
			nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: loc}
			pubOverview := viewAnswer(t, hPub, nav)
			pubTopics := act(t, hPub, nav, pubOverview, topicsAction, nil)
			checkPublicStoreView(t, pubTopics)
			if findTileByKey(pubTopics, "topics-featured-grid", "topic-tile-1329410") == nil {
				t.Fatalf("public mode Topics Hub missing Mahjong Soul cover tile (%s)", loc)
			}
			msPage := act(t, hPub, nav, pubTopics, openTopicPrefix+"1329410", nil)
			checkPublicStoreView(t, msPage)
			if findComponentByKey(msPage, "topic-mahjong-preview") != nil {
				t.Fatalf("public mode Mahjong Soul page should not render legacy static preview (%s)", loc)
			}
			if findComponentByKey(msPage, "topic-mahjong-open-trainer") == nil {
				t.Fatalf("public mode Mahjong Soul page missing table launch entry (%s)", loc)
			}
			trainer := act(t, hPub, nav, msPage, openMahjongAction, nil)
			checkPublicStoreView(t, trainer)
			assertNoPlayIconInView(t, "public-mahjong-"+loc, &trainer)
			backMS := popTo(t, hPub, nav, trainer, msPage)
			checkPublicStoreView(t, backMS)
			if findComponentByKey(backMS, "topic-mahjong-open-trainer") == nil {
				t.Fatalf("public mode Back did not return to Mahjong Soul page (%s)", loc)
			}
			backTopics := popTo(t, hPub, nav, backMS, pubTopics)
			checkPublicStoreView(t, backTopics)
			if backTopics.Tabs != nil || findSectionByKey(backTopics, "topics-hub-intro") == nil {
				t.Fatalf("public mode second Back did not return to Topics Hub (%s)", loc)
			}
		}
		for _, path := range []string{vanityPath, playerPath, ownedPath, recentPath, achievementsPath, friendListPath} {
			if fPub.hit(path) != 0 {
				t.Errorf("public mode Mahjong Trainer hit keyed endpoint %s", path)
			}
		}
	})

	// 3. Zero-account unconfigured mode ({}): Store Detail -> Mahjong Soul (unbuilt AND saved) -> Trainer -> Back -> Back.
	t.Run("unconfigured_store_topic_to_trainer_and_back", func(t *testing.T) {
		fZero := newFakeSteam(t, time.Second)
		fZero.reply(appReviewsPath+appIDText(mahjongSoulAppID), http.StatusOK,
			`{"success":1,"query_summary":{"review_score_desc":"Mostly Positive","total_positive":800,"total_negative":200,"total_reviews":1000}}`)
		fZero.handle(appDetailsPath, func(w http.ResponseWriter, r *http.Request) {
			appID := r.URL.Query().Get("appids")
			_ = json.NewEncoder(w).Encode(map[string]any{
				appID: map[string]any{
					"success": true,
					"data": map[string]any{
						"steam_appid":       mahjongSoulAppID,
						"name":              "Mahjong Soul",
						"short_description": "Fixture Mahjong Soul store page.",
						"release_date":      map[string]any{"coming_soon": false, "date": "2026-01-10"},
						"platforms":         map[string]any{"windows": true},
					},
				},
			})
		})
		zDir := t.TempDir()
		aZero := &app{}
		hZero := startPublicSteamHost(t, fZero, aZero, zDir, `{}`)

		// Even with ZERO saved topics, opening Mahjong Soul from Store Detail shows the Mahjong Hub button and embedded table preview!
		nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: "zh-Hans-CN"}
		home := viewAnswer(t, hZero, nav)
		sd := act(t, hZero, nav, home, openStorePagePrefix+appIDText(mahjongSoulAppID), nil)
		checkPublicStoreView(t, sd)
		msEntry := findComponentByKey(sd, "open-topic-"+appIDText(mahjongSoulAppID))
		if msEntry == nil || msEntry.Title != chinese.topics.openMahjongHubBtn {
			t.Fatalf("unconfigured store detail missing Mahjong Hub entry button: %+v", msEntry)
		}
		td := act(t, hZero, nav, sd, openTopicPrefix+appIDText(mahjongSoulAppID), nil)
		checkPublicStoreView(t, td)
		if findComponentByKey(td, "topic-mahjong-preview") != nil {
			t.Fatal("unconfigured Mahjong Soul landing should not render legacy static preview")
		}
		if findComponentByKey(td, "topic-mahjong-open-trainer") == nil {
			t.Fatal("unconfigured Mahjong Soul landing missing table launch entry")
		}
		trainer := act(t, hZero, nav, td, openMahjongAction, nil)
		checkPublicStoreView(t, trainer)
		if findComponentByKey(trainer, "mahjong-board") == nil {
			t.Fatal("unconfigured mode failed to open Mahjong Trainer from Mahjong Soul landing")
		}
		backTD := popTo(t, hZero, nav, trainer, td)
		checkPublicStoreView(t, backTD)
		if findComponentByKey(backTD, "topic-mahjong-open-trainer") == nil {
			t.Fatal("unconfigured mode Back did not return to Mahjong Soul landing")
		}
		backSD := popTo(t, hZero, nav, backTD, sd)
		checkPublicStoreView(t, backSD)
		if findComponentByKey(backSD, "store-hero-"+appIDText(mahjongSoulAppID)) == nil {
			t.Fatal("unconfigured mode second Back did not return to Store detail")
		}
	})
}

func TestMahjongTrainerLifecycleAndPersistenceBilingual(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	dir := t.TempDir()
	now, _ := syntheticClock()
	a := &app{}
	cfg := fmt.Sprintf(`{"steam_id":%q,"country_code":"US"}`, fixtureID)
	h := startCacheHost(t, a, f.http, f.key, dir, cfg, now)

	navEN := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: "en-US"}
	navZH := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: "zh-Hans-CN"}

	overview := viewAnswer(t, h, navEN)
	hub := act(t, h, navEN, overview, topicsAction, nil)
	msPage := act(t, h, navEN, hub, openTopicPrefix+"1329410", nil)
	trainer := act(t, h, navEN, msPage, openMahjongAction, nil)
	checkPublicStoreView(t, trainer)
	if len(trainer.State) >= 2048 {
		t.Fatalf("trainer state too large: %d", len(trainer.State))
	}

	// Verify initial stats are 0 / — / 0 / 0.
	statsComp := findComponentByKey(trainer, "mahjong-stats")
	if statsComp == nil || len(statsComp.Stats) != 4 ||
		statsComp.Stats[0].Value != "0" || statsComp.Stats[1].Value != "—" ||
		statsComp.Stats[2].Value != "0" || statsComp.Stats[3].Value != "0" {
		t.Fatalf("unexpected initial stats: %+v", statsComp)
	}

	// Read active drill hand from board image ref and verify 6-column clickable tile ComponentGrid.
	assertNoLegacyMahjongTextRows(t, trainer)
	hand1 := mahjongHandFromBoard(t, trainer, "mahjong-board")
	analysis1, err := AnalyzeMahjongHand(hand1, "")
	if err != nil {
		t.Fatalf("generated drill hand %q failed AnalyzeMahjongHand: %v", hand1, err)
	}
	bestDiscard1 := analysis1.Discards[0].Discard.String()
	grid := findComponentByKey(trainer, "mahjong-picker-grid")
	if grid == nil || grid.Type != wire.ComponentGrid || grid.MaxColumns != 6 || len(grid.Tiles) != len(analysis1.Discards) {
		t.Fatalf("expected 6-column ComponentGrid with %d tiles, got %+v", len(analysis1.Discards), grid)
	}
	var foundBestTile bool
	for _, tileCard := range grid.Tiles {
		if tileCard.Image == nil || !strings.HasPrefix(tileCard.Image.Ref, refMahjongTile+":") ||
			tileCard.Image.Width != mahjongTileCardWidth || tileCard.Image.Height != mahjongTileCardHeight {
			t.Fatalf("picker tile missing 16:9 mahjong-tile image: %+v", tileCard)
		}
		if tileCard.Action != nil && tileCard.Action.ID == mahjongDiscardPrefix+bestDiscard1 {
			foundBestTile = true
		}
	}
	if !foundBestTile {
		t.Fatalf("picker grid missing clickable tile for best discard %s", bestDiscard1)
	}
	assertAllMahjongImagesServePNG(t, h, trainer)

	// Pick the optimal discard -> verify revealed board image, positive feedback, table, and persisted stats.
	optRes := actionResult(t, h, navEN, trainer, mahjongDiscardPrefix+bestDiscard1, nil)
	if optRes.View == nil || optRes.Toast != english.mahjong.optimalToast {
		t.Fatalf("unexpected optimal discard result: %+v", optRes)
	}
	checkPublicStoreView(t, *optRes.View)
	assertNoLegacyMahjongTextRows(t, *optRes.View)
	optBoard := findComponentByKey(*optRes.View, "mahjong-board")
	if optBoard == nil || optBoard.Src == nil || !strings.HasPrefix(optBoard.Src.Ref, refMahjongBoard+":r:"+hand1+":"+bestDiscard1+":") {
		t.Fatalf("post-discard board did not switch to revealed mode: %+v", optBoard)
	}
	if findComponentByKey(*optRes.View, "mahjong-picker-grid") != nil {
		t.Fatal("answered state should hide picker grid")
	}
	assertAllMahjongImagesServePNG(t, h, *optRes.View)
	fbOpt := findComponentByKey(*optRes.View, "mahjong-feedback")
	if fbOpt == nil || fbOpt.Badge == nil || fbOpt.Badge.Tone != wire.TonePositive {
		t.Fatalf("expected green positive feedback callout, got %+v", fbOpt)
	}
	tbl := findComponentByKey(*optRes.View, "mahjong-discard-table")
	if tbl == nil || len(tbl.Columns) != 4 || len(tbl.Rows) != len(analysis1.Discards) {
		t.Fatalf("unexpected discard comparison table: %+v", tbl)
	}
	if !strings.Contains(tbl.Rows[0][0], "★") || !strings.Contains(tbl.Rows[0][0], english.mahjong.yourPickTag) {
		t.Fatalf("top row should mark ★ and user pick, got %q", tbl.Rows[0][0])
	}
	if findComponentByKey(*optRes.View, "mahjong-next-hand") == nil ||
		findComponentByKey(*optRes.View, "mahjong-open-analyzer") == nil ||
		findComponentByKey(*optRes.View, "mahjong-ask-ai") == nil {
		t.Fatal("answered state missing Next Hand, Analyze in WWYD, or Ask AI button")
	}

	// Guard against double-recording: re-sending discard on already-answered state must NOT increment attempts.
	replayed := actionResult(t, h, navEN, *optRes.View, mahjongDiscardPrefix+bestDiscard1, nil)
	if replayed.View == nil {
		t.Fatal("replayed discard returned nil view")
	}
	statsAfterOpt, err := a.stores.topics.MahjongStats()
	if err != nil || statsAfterOpt.TotalAttempts != 1 || statsAfterOpt.OptimalHits != 1 ||
		statsAfterOpt.CurrentStreak != 1 || statsAfterOpt.BestStreak != 1 {
		t.Fatalf("unexpected persisted stats after optimal + replay: %+v (err=%v)", statsAfterOpt, err)
	}

	// Verify zh-CN rendering of the answered state passes exttest.CheckView with idiomatic Chinese terms.
	zhAnswered := viewAnswer(t, h, wire.UIParams{
		Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage,
		UIVersion: 12, Locale: "zh-Hans-CN", State: optRes.View.State,
	})
	checkPublicStoreView(t, zhAnswered)
	rawZH, _ := json.Marshal(zhAnswered)
	contains(t, string(rawZH), chinese.mahjong.bestBadge, chinese.mahjong.colUkeire, chinese.mahjong.nextHandBtn, chinese.mahjong.askAIBtn)

	// Next Hand -> verify new drill hand, unanswered picker restored.
	nextView := act(t, h, navZH, *optRes.View, mahjongNextHandAction, nil)
	checkPublicStoreView(t, nextView)
	if findComponentByKey(nextView, "mahjong-feedback") != nil {
		t.Fatal("Next Hand did not clear previous feedback")
	}
	hand2 := mahjongHandFromBoard(t, nextView, "mahjong-board")
	if hand2 == "" || hand2 == hand1 {
		t.Fatalf("Next Hand did not advance drill hand: got %q (prev %q)", hand2, hand1)
	}
	analysis2, err := AnalyzeMahjongHand(hand2, "")
	if err != nil {
		t.Fatalf("hand2 %q failed analysis: %v", hand2, err)
	}
	worstDiscard2 := analysis2.Discards[len(analysis2.Discards)-1].Discard.String()
	if analysis2.Discards[len(analysis2.Discards)-1].Best {
		t.Fatalf("expected non-best discard in drill %q", hand2)
	}

	// Pick suboptimal discard -> verify delta callout, streak reset, missed hand recorded & clickable retry.
	subRes := actionResult(t, h, navZH, nextView, mahjongDiscardPrefix+worstDiscard2, nil)
	if subRes.View == nil || subRes.Toast != chinese.mahjong.suboptimalToast {
		t.Fatalf("unexpected suboptimal discard result: %+v", subRes)
	}
	checkPublicStoreView(t, *subRes.View)
	assertNoLegacyMahjongTextRows(t, *subRes.View)
	assertAllMahjongImagesServePNG(t, h, *subRes.View)
	fbSub := findComponentByKey(*subRes.View, "mahjong-feedback")
	if fbSub == nil || fbSub.Badge == nil || fbSub.Badge.Tone != wire.ToneDanger {
		t.Fatalf("expected suboptimal warning callout, got %+v", fbSub)
	}
	statsComp2 := findComponentByKey(*subRes.View, "mahjong-stats")
	if statsComp2 == nil || statsComp2.Stats[0].Value != "2" || statsComp2.Stats[1].Value != "50%" ||
		statsComp2.Stats[2].Value != "0" || statsComp2.Stats[3].Value != "1" {
		t.Fatalf("unexpected stats grid after 1 hit + 1 miss: %+v", statsComp2)
	}
	missedRow := findComponentByKey(*subRes.View, "mahjong-missed-"+hand2)
	if missedRow == nil || missedRow.Action == nil || missedRow.Action.ID != mahjongRetryMissedPrefix+hand2 {
		t.Fatalf("missing clickable missed hand row for %s: %+v", hand2, missedRow)
	}

	// Tap missed hand row -> reloads that exact hand unanswered for retry!
	retryView := act(t, h, navEN, *subRes.View, mahjongRetryMissedPrefix+hand2, nil)
	checkPublicStoreView(t, retryView)
	if got := mahjongHandFromBoard(t, retryView, "mahjong-board"); got != hand2 {
		t.Fatalf("retry missed hand loaded %q, want %q", got, hand2)
	}
	if findComponentByKey(retryView, "mahjong-feedback") != nil {
		t.Fatal("retry missed hand should start unanswered")
	}

	// Analyze in WWYD from answered view -> loads exact hand in Analyzer mode with live board image.
	wwydView := act(t, h, navEN, *subRes.View, mahjongOpenInAnalyzerAction, nil)
	checkPublicStoreView(t, wwydView)
	assertNoLegacyMahjongTextRows(t, wwydView)
	if findComponentByKey(wwydView, "mahjong-analyzer-table") == nil {
		t.Fatal("Analyze in WWYD did not open Analyzer with ranked discard table")
	}
	if got := mahjongHandFromBoard(t, wwydView, "mahjong-analyzer-board"); got != hand2 {
		t.Fatalf("Analyze in WWYD loaded %q, want %q", got, hand2)
	}
	assertAllMahjongImagesServePNG(t, h, wwydView)

	// Return to Mahjong Soul page (verifying compact practice Gauge grid) and then Topics Hub (verifying live stats subtitle on cover tile).
	backMS := popTo(t, h, navEN, wwydView, msPage)
	checkPublicStoreView(t, backMS)
	showcaseStats := findComponentByKey(backMS, "topic-mahjong-stats")
	if showcaseStats == nil || showcaseStats.Type != wire.ComponentGrid || len(showcaseStats.Tiles) != 3 {
		t.Fatalf("Mahjong Soul showcase missing live practice Gauge grid: %+v", showcaseStats)
	}
	hitTile := findTileByKey(backMS, "topic-mahjong-stats", "topic-mahjong-hit-gauge")
	if hitTile == nil || hitTile.Gauge == nil || hitTile.Gauge.Ratio == nil || *hitTile.Gauge.Ratio != 0.5 || hitTile.Subtitle != "1 / 2" {
		t.Fatalf("unexpected Mahjong hit rate gauge tile: %+v", hitTile)
	}
	attemptsTile := findTileByKey(backMS, "topic-mahjong-stats", "topic-mahjong-attempts-tile")
	if attemptsTile == nil || attemptsTile.Value != "2" {
		t.Fatalf("unexpected Mahjong attempts tile: %+v", attemptsTile)
	}
	backHub := popTo(t, h, navEN, backMS, hub)
	checkPublicStoreView(t, backHub)
	msTile := findTileByKey(backHub, "topics-featured-grid", "topic-tile-1329410")
	if msTile == nil || !strings.Contains(msTile.Subtitle, "2") || !strings.Contains(msTile.Subtitle, "50%") {
		t.Fatalf("Topics Hub Mahjong Soul cover tile missing live stats subtitle: %+v", msTile)
	}
}

func TestMahjongWWYDAnalyzerPresetsVisible13TileAndErrorsBilingual(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	dir := t.TempDir()
	now, _ := syntheticClock()
	a := &app{}
	cfg := fmt.Sprintf(`{"steam_id":%q,"country_code":"US"}`, fixtureID)
	h := startCacheHost(t, a, f.http, f.key, dir, cfg, now)

	navEN := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: "en-US"}
	overview := viewAnswer(t, h, navEN)
	hub := act(t, h, navEN, overview, topicsAction, nil)
	msPage := act(t, h, navEN, hub, openTopicPrefix+"1329410", nil)
	trainer := act(t, h, navEN, msPage, openMahjongAction, nil)

	for _, tc := range []struct {
		locale string
		txt    *text
	}{
		{"en-US", &english},
		{"zh-Hans-CN", &chinese},
	} {
		t.Run(tc.locale, func(t *testing.T) {
			nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: tc.locale}

			// Switch to Analyzer mode via ComponentSegmented -> empty state + 3 presets.
			analyzer := act(t, h, nav, trainer, mahjongModeAction, map[string]string{mahjongModeField: mahjongModeAnalyzer})
			checkPublicStoreView(t, analyzer)
			assertNoPlayIconInView(t, "mahjong-analyzer-empty-"+tc.locale, &analyzer)
			if findComponentByKey(analyzer, "mahjong-analyzer-empty") == nil {
				t.Fatal("fresh Analyzer mode missing empty inviting state")
			}
			for _, preset := range mahjongClassicPresets {
				if findComponentByKey(analyzer, "mahjong-preset-"+preset.id) == nil {
					t.Fatalf("missing preset button %q", preset.id)
				}
			}

			// 1. Tap Kokushi Musou preset -> 0-shanten 13-sided wait (39 ukeire after cutting 2m) + live board image.
			kokushi := act(t, h, nav, analyzer, mahjongPresetPrefix+"kokushi", nil)
			checkPublicStoreView(t, kokushi)
			assertNoLegacyMahjongTextRows(t, kokushi)
			assertAllMahjongImagesServePNG(t, h, kokushi)
			kTable := findComponentByKey(kokushi, "mahjong-analyzer-table")
			if kTable == nil || len(kTable.Rows) == 0 || !strings.Contains(kTable.Rows[0][0], "2m") || !strings.Contains(kTable.Rows[0][2], "39") {
				t.Fatalf("Kokushi preset table mismatch: %+v", kTable)
			}

			// 2. Tap Chiitoi vs Standard preset (includes red five 0m) -> normalized cleanly & preserves 0m on table.
			chiitoi := act(t, h, nav, analyzer, mahjongPresetPrefix+"chiitoi", nil)
			checkPublicStoreView(t, chiitoi)
			assertNoLegacyMahjongTextRows(t, chiitoi)
			if gotHand := mahjongHandFromBoard(t, chiitoi, "mahjong-analyzer-board"); !strings.Contains(gotHand, "0") {
				t.Fatalf("expected red five preserved in board ref, got %q", gotHand)
			}
			assertAllMahjongImagesServePNG(t, h, chiitoi)
			if findComponentByKey(chiitoi, "mahjong-analyzer-table") == nil {
				t.Fatal("Chiitoi red-5 preset failed to analyze")
			}

			// 3. Custom 14-tile hand WITH visible tiles deduction (12345m456p789s112z, visible 33m666m -> 2z drops from 7 to 2 ukeire).
			withVis := act(t, h, nav, analyzer, mahjongAnalyzeSubmitAction, map[string]string{
				mahjongHandField:    "12340m456p789s112z",
				mahjongVisibleField: "33m666m",
			})
			checkPublicStoreView(t, withVis)
			assertNoLegacyMahjongTextRows(t, withVis)
			assertAllMahjongImagesServePNG(t, h, withVis)
			visNote := findComponentByKey(withVis, "mahjong-visible-note")
			if visNote == nil || !strings.Contains(visNote.Text, "5") || !strings.Contains(visNote.Text, "33666m") {
				t.Fatalf("expected visible tiles deduction note, got %+v", visNote)
			}
			vTable := findComponentByKey(withVis, "mahjong-analyzer-table")
			if vTable == nil || len(vTable.Rows) == 0 || !strings.Contains(vTable.Rows[0][0], "2z") ||
				!strings.Contains(vTable.Rows[0][2], "2") || !strings.Contains(vTable.Rows[0][3], "3m(1)") ||
				!strings.Contains(vTable.Rows[0][3], "6m(1)") {
				t.Fatalf("visible tiles did not deduct ukeire accurately: %+v", vTable)
			}
			if review := findComponentByKey(withVis, mahjongAskAIAction); review == nil || review.Subtitle != tc.txt.composeHint {
				t.Fatalf("14-tile analysis missing Ask AI hint: %+v", review)
			}

			// 4. Custom 13-tile hand (tenpai ryanmen wait on 3m/6m, with visible tiles deduction).
			hand13 := act(t, h, nav, analyzer, mahjongAnalyzeSubmitAction, map[string]string{
				mahjongHandField:    "12345m456p789s11z",
				mahjongVisibleField: "33m",
			})
			checkPublicStoreView(t, hand13)
			assertNoLegacyMahjongTextRows(t, hand13)
			if got := mahjongHandFromBoard(t, hand13, "mahjong-analyzer-board"); got != "12345m456p789s11z" {
				t.Fatalf("13-tile analyzer board hand = %q", got)
			}
			assertAllMahjongImagesServePNG(t, h, hand13)
			t13 := findComponentByKey(hand13, "mahjong-analyzer-13-table")
			if t13 == nil || len(t13.Rows) != 2 {
				t.Fatalf("expected 13-tile improving tiles table with 2 waits (3m, 6m), got %+v", t13)
			}
			if t13.Rows[0][1] != "1" || t13.Rows[1][1] != "4" {
				t.Fatalf("13-tile visible deduction wrong: %+v", t13.Rows)
			}
			if findComponentByKey(hand13, "mahjong-ask-ai") != nil {
				t.Fatal("13-tile hand should not expose 14-tile-only AI review button")
			}

			// 5. Invalid MPSZ inputs -> friendly inline validation error, never crashes.
			for _, bad := range []struct {
				name, hand, vis string
			}{
				{"empty", "", ""},
				{"wrong_count", "123m456p", ""},
				{"bad_suit", "123x456p789s1122z", ""},
				{"bad_honor", "123m456p789s1128z", ""},
				{"five_copies_with_visible", "12345m456p789s112z", "3333m"},
			} {
				errView := act(t, h, nav, analyzer, mahjongAnalyzeSubmitAction, map[string]string{
					mahjongHandField:    bad.hand,
					mahjongVisibleField: bad.vis,
				})
				checkPublicStoreView(t, errView)
				errComp := findComponentByKey(errView, "mahjong-analyzer-error")
				if errComp == nil || errComp.Title != tc.txt.mahjong.invalidInputTitle {
					t.Fatalf("bad input %s did not show friendly validation error: %+v", bad.name, errComp)
				}
			}

			// 6. Clear button resets Analyzer back to empty state.
			cleared := act(t, h, nav, withVis, mahjongAnalyzeClearAction, nil)
			checkPublicStoreView(t, cleared)
			if findComponentByKey(cleared, "mahjong-analyzer-empty") == nil {
				t.Fatal("Clear button did not reset Analyzer to empty state")
			}
		})
	}
}

func TestMahjongAskAITacticalReviewLoop(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	dir := t.TempDir()
	now, _ := syntheticClock()
	a := &app{}
	cfg := fmt.Sprintf(`{"steam_id":%q,"country_code":"US"}`, fixtureID)
	h := startCacheHost(t, a, f.http, f.key, dir, cfg, now)

	nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: "zh-Hans-CN"}
	wantURL := topicComposeURL(mahjongReviewPromptID, mahjongReviewPromptText)

	overview := viewAnswer(t, h, nav)
	hub := act(t, h, nav, overview, topicsAction, nil)
	trainer := act(t, h, nav, hub, openMahjongAction, nil)

	// 1. From Trainer (after answering): persists ActiveTopicContext with user's chosen discard + exact OpenURL.
	hand1 := mahjongHandFromBoard(t, trainer, "mahjong-board")
	analysis1, err := AnalyzeMahjongHand(hand1, "")
	if err != nil {
		t.Fatal(err)
	}
	chosen := analysis1.Discards[0].Discard.String()
	answered := act(t, h, nav, trainer, mahjongDiscardPrefix+chosen, nil)

	res1 := actionResult(t, h, nav, answered, mahjongAskAIAction, nil)
	if res1.OpenURL != wantURL {
		t.Fatalf("trainer AI review OpenURL = %q, want %q", res1.OpenURL, wantURL)
	}
	ctx1, err := a.stores.topics.Context()
	if err != nil || ctx1 == nil || ctx1.Kind != "mahjong_review" || ctx1.AppID != mahjongSoulAppID ||
		ctx1.GameName != "Mahjong Soul" || ctx1.HandCode != hand1 ||
		!strings.Contains(ctx1.AnalysisSummary, "Top discards:") ||
		!strings.Contains(ctx1.Notes, "User discard: "+chosen) {
		t.Fatalf("unexpected ActiveTopicContext from Trainer AI review: %+v (err=%v)", ctx1, err)
	}

	// 2. From Analyzer (with red five + visible tiles): persists canonical HandCode, summary, visible notes + exact OpenURL.
	analyzer := act(t, h, nav, answered, mahjongModeAction, map[string]string{mahjongModeField: mahjongModeAnalyzer})
	analyzed := act(t, h, nav, analyzer, mahjongAnalyzeSubmitAction, map[string]string{
		mahjongHandField:    "12340m456p789s112z",
		mahjongVisibleField: "33m666m",
	})
	res2 := actionResult(t, h, nav, analyzed, mahjongAskAIAction, nil)
	if res2.OpenURL != wantURL {
		t.Fatalf("analyzer AI review OpenURL = %q, want %q", res2.OpenURL, wantURL)
	}
	ctx2, err := a.stores.topics.Context()
	if err != nil || ctx2 == nil || ctx2.Kind != "mahjong_review" || ctx2.AppID != mahjongSoulAppID ||
		ctx2.GameName != "Mahjong Soul" || ctx2.HandCode != "12345m456p789s112z" ||
		!strings.Contains(ctx2.AnalysisSummary, "2z") ||
		!strings.Contains(ctx2.Notes, "Visible tiles: 33666m") ||
		!strings.Contains(ctx2.Notes, "12340m456p789s112z") {
		t.Fatalf("unexpected ActiveTopicContext from Analyzer AI review: %+v (err=%v)", ctx2, err)
	}
}
