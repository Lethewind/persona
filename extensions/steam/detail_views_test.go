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

func TestV04OwnedGameDetailSplitMobileGaugeAndCollapsedFormBilingual(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	f.handle(newsForAppPath, func(w http.ResponseWriter, r *http.Request) {
		app := r.URL.Query().Get("appid")
		_, _ = fmt.Fprintf(w, `{"appnews":{"appid":%s,"newsitems":[
			{"gid":"9001","date":1732000000,"title":"Patch 1.4 Balance","feedname":"steam_community_announcements","feedlabel":"Steam Announcements","url":"https://store.steampowered.com/news/app/%s/view/9001"}
		]}}`, app, app)
	})

	dir := t.TempDir()
	now, _ := syntheticClock()
	a := &app{}
	h := startCacheHost(t, a, f.http, f.key, dir, fmt.Sprintf(`{"steam_id":%q,"country_code":"US"}`, fixtureID), now)

	// Seed a saved topic so V04 displays topic counts in the sidebar action row.
	topicName := "Synthetic Adventure"
	_, err := a.stores.topics.Upsert(GameTopicUpdate{
		AppID:    firstApp,
		GameName: &topicName,
		Sections: []TopicSection{{ID: "s1", Title: "Guide", Kind: "overview", Markdown: "Hello"}},
		Tables:   []TopicTable{{ID: "t1", Title: "Items", Columns: []string{"Name"}, Rows: [][]string{{"Blade"}}}},
	}, now())
	requireStoreOK(t, err)

	id := appIDText(firstApp)
	for _, locale := range []string{"zh-Hans-CN", "en-US"} {
		t.Run(locale, func(t *testing.T) {
			navWeb15 := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 15, Platform: wire.PlatformWeb, Locale: locale}
			overview := viewAnswer(t, h, navWeb15)
			detail := act(t, h, navWeb15, overview, "library-game-"+id, nil)
			checkPublicStoreView(t, detail)
			assertNoDevJargonInView(t, "v04-web-"+locale, detail)
			assertNoFields(t, detail)
			requireStoreOK(t, checkDSLVersion(detail, 15))

			if detail.Layout != wire.LayoutSplit {
				t.Fatalf("V04 desktop web expected split layout, got %q", detail.Layout)
			}
			if len(detail.Sections) == 0 || len(detail.Sections[0].Items) == 0 || detail.Sections[0].Items[0].Type != wire.ComponentHeader {
				t.Fatalf("V04 expected main Header first, got %+v", detail.Sections)
			}
			side := findSectionByKey(detail, "game-side-info")
			if side == nil || side.Pane != wire.PaneSide {
				t.Fatalf("V04 missing game-side-info pane=side: %+v", side)
			}
			hero := findComponentByKey(detail, "hero-"+id)
			if hero == nil || hero.Type != wire.ComponentImage || !hero.NoZoom || hero.Fit != wire.ImageFitFit {
				t.Fatalf("V04 side cover should use fit + no_zoom: %+v", hero)
			}
			// Verify achievement ring gauge is rendered for unlocked/total achievements.
			achGrid := findComponentByKey(detail, "game-ach-summary-"+id)
			if achGrid == nil || achGrid.Type != wire.ComponentGrid || len(achGrid.Tiles) < 1 || achGrid.Tiles[0].Gauge == nil {
				t.Fatalf("V04 expected achievement gauge tile, got %+v", achGrid)
			}
			// Verify topic & store jumps exist in side links.
			if findComponentByKey(detail, openTopicPrefix+id) == nil || findComponentByKey(detail, "open-store-page-"+id) == nil {
				t.Fatal("V04 missing topic or store jump in side pane")
			}
			// Verify personal note/status form is collapsed by default and expands on click.
			if findComponentByKey(detail, "backlog-edit-open") == nil {
				t.Fatal("V04 missing collapsed edit trigger button")
			}
			editing := act(t, h, navWeb15, detail, backlogEditToggleAction, nil)
			if findComponentByKey(editing, "backlog-field-note") == nil || findComponentByKey(editing, "backlog-save-btn") == nil {
				t.Fatal("V04 expanded backlog editor missing note field or save button")
			}
			collapsed := act(t, h, navWeb15, editing, backlogEditToggleAction, nil)
			assertNoFields(t, collapsed)

			// Mobile native (iOS) & compact slot -> stack layout, no standalone hero cover image.
			for _, navMobile := range []wire.UIParams{
				{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 15, Platform: wire.PlatformIos, Locale: locale},
				{Contribution: extensionID, Size: wire.SizeCompact, Placement: wire.PlacementNavPage, UIVersion: 12, Platform: wire.PlatformWeb, Locale: locale},
			} {
				mobile := act(t, h, navMobile, overview, "library-game-"+id, nil)
				requireStoreOK(t, wire.CheckView(&mobile))
				if mobile.Layout != "" {
					t.Fatalf("V04 mobile/compact should degrade to stack, got %q", mobile.Layout)
				}
				if findComponentByKey(mobile, "hero-"+id) != nil {
					t.Fatal("V04 mobile/compact must omit standalone 460x215 cover image")
				}
			}
		})
	}
}

func TestV05WishlistDetailOfferEvaluationAndMobileBilingual(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	dir := t.TempDir()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	// firstApp: strict NEW recorded low (dropped from ¥165 -> ¥99 -> ¥79 today) + target ¥85 MET!
	// secondApp: TIED recorded low (was ¥60 five days ago, ¥90 two days ago, back to ¥60 today).
	prices := NewPriceHistoryStore(dir)
	requireStoreOK(t, prices.Observe(fixtureID, "CN", now.AddDate(0, 0, -10), map[uint32]PriceQuote{
		firstApp:  {Currency: "CNY", Final: 16500, DiscountPercent: 0},
		secondApp: {Currency: "CNY", Final: 6000, DiscountPercent: 50},
	}))
	requireStoreOK(t, prices.Observe(fixtureID, "CN", now.AddDate(0, 0, -5), map[uint32]PriceQuote{
		firstApp:  {Currency: "CNY", Final: 9900, DiscountPercent: 40},
		secondApp: {Currency: "CNY", Final: 9000, DiscountPercent: 25},
	}))

	seedInboxWishlist(t, f,
		inboxFixtureGame{firstApp, 7900, 52, `{"name":"Spire Tactics","best_purchase_option":{"original_price_in_cents":"16500","formatted_final_price":"¥ 79.00"}}`},
		inboxFixtureGame{secondApp, 6000, 50, `{"name":"Tied Low Quest","best_purchase_option":{"original_price_in_cents":"12000","formatted_final_price":"¥ 60.00"}}`},
	)
	requireStoreOK(t, NewWishlistTargetStore(dir).Set(fixtureID, WishlistTarget{
		AppID: firstApp, Currency: "CNY", MaxUnits: 8500, UpdatedAt: now,
	}))
	// Save a USD target for secondApp while viewing CN/CNY to verify cross-currency reconfirm state.
	requireStoreOK(t, NewWishlistTargetStore(dir).Set(fixtureID, WishlistTarget{
		AppID: secondApp, Currency: "USD", MaxUnits: 1200, UpdatedAt: now,
	}))

	h := startInboxTestHost(t, f, &app{}, func() time.Time { return now }, dir, "zh-Hans", `"country_code":"CN","inbox_events_enabled":true`)

	for _, tc := range []struct {
		locale string
		txt    *text
	}{
		{"zh-Hans-CN", &chinese},
		{"en-US", &english},
	} {
		t.Run(tc.locale, func(t *testing.T) {
			navWeb := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 15, Platform: wire.PlatformWeb, Locale: tc.locale}
			overview := viewAnswer(t, h, navWeb)

			// 1. firstApp: strict new low + target met + monitoring + chart with target line + no circular discount gauge.
			v1 := act(t, h, navWeb, overview, "wish-game-"+appIDText(firstApp), nil)
			checkPublicStoreView(t, v1)
			assertNoDevJargonInView(t, "v05-newlow-"+tc.locale, v1)
			assertNoFields(t, v1)
			requireStoreOK(t, checkDSLVersion(v1, 15))

			if v1.Layout != wire.LayoutSplit {
				t.Fatalf("V05 desktop web expected split layout, got %q", v1.Layout)
			}
			// Verify no circular gauge is misused for discount percentage.
			for _, sec := range v1.Sections {
				for _, it := range sec.Items {
					for _, tile := range it.Tiles {
						if tile.Gauge != nil {
							t.Fatalf("V05 should not render circular gauge for discount: %+v", tile)
						}
					}
				}
			}
			raw1, _ := json.Marshal(v1)
			contains(t, string(raw1),
				"-52%", tc.txt.wishTarget.metBadge, tc.txt.wishRadar.localLowBadge,
				tc.txt.wishTarget.monitoringBadge, tc.txt.wishHistory.scope,
				"2026-11-30", "2026-12-10",
			)
			assertHidden(t, string(raw1), tc.txt.wishRadar.tiedLowBadge)

			// 2. secondApp: tied recorded low (NOT new low) + cross-currency reconfirm warning.
			v2 := act(t, h, navWeb, overview, "wish-game-"+appIDText(secondApp), nil)
			checkPublicStoreView(t, v2)
			assertNoDevJargonInView(t, "v05-tiedlow-"+tc.locale, v2)
			assertNoFields(t, v2)
			raw2, _ := json.Marshal(v2)
			contains(t, string(raw2),
				"-50%", tc.txt.wishRadar.tiedLowBadge, tc.txt.wishTarget.reconfirmBadge,
				"USD", "CNY",
			)
			assertHidden(t, string(raw2), tc.txt.wishRadar.localLowBadge)
			if findComponentByKey(v2, "wish-currency-mismatch-"+appIDText(secondApp)) == nil {
				t.Fatal("V05 missing cross-currency mismatch banner row")
			}

			// 3. Mobile native (iOS) omits standalone hero cover image.
			navIOS := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 15, Platform: wire.PlatformIos, Locale: tc.locale}
			mobile := act(t, h, navIOS, overview, "wish-game-"+appIDText(firstApp), nil)
			requireStoreOK(t, wire.CheckView(&mobile))
			if mobile.Layout != "" {
				t.Fatalf("V05 mobile expected stack layout, got %q", mobile.Layout)
			}
			if findComponentByKey(mobile, "hero-"+appIDText(firstApp)) != nil {
				t.Fatal("V05 mobile must omit standalone cover image")
			}
		})
	}
}

func TestV06StoreDetailSplitV15LocalTabsV12DowngradeAndRegionalSortingBilingual(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	id := appIDText(firstApp)
	ss1 := artworkPrefix(firstApp) + "hash1/ss_01.600x338.jpg"
	ss2 := artworkPrefix(firstApp) + "hash2/ss_02.600x338.jpg"

	f.handle(appDetailsPath, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			id: map[string]any{
				"success": true,
				"data": map[string]any{
					"steam_appid":         firstApp,
					"name":                "Clockwork Spire",
					"short_description":   "Deckbuilding roguelike in a clockwork tower.",
					"about_the_game":      "<p>Full detailed description of Clockwork Spire mechanics.</p>",
					"header_image":        assetCDNBase + "/" + artworkPrefix(firstApp) + "header.jpg",
					"developers":          []string{"Gearworks"},
					"publishers":          []string{"Tower Pub"},
					"genres":              []map[string]any{{"id": "1", "description": "Strategy"}},
					"categories":          []map[string]any{{"id": 2, "description": "Single-player"}, {"id": 22, "description": "Steam Achievements"}},
					"platforms":           map[string]any{"windows": true, "mac": true, "linux": false},
					"release_date":        map[string]any{"coming_soon": false, "date": "2026-09-01"},
					"supported_languages": "English, Simplified Chinese",
					"pc_requirements":     map[string]any{"minimum": "OS: Windows 10"},
					"price_overview":      map[string]any{"currency": "USD", "initial": 2499, "final": 1499, "discount_percent": 40, "final_formatted": "$14.99"},
					"screenshots": []map[string]any{
						{"path_thumbnail": assetCDNBase + "/" + ss1},
						{"path_thumbnail": assetCDNBase + "/" + ss2},
					},
				},
			},
		})
	})
	f.reply(appReviewsPath+id, http.StatusOK, `{"success":1,"query_summary":{"review_score_desc":"Very Positive","total_positive":420,"total_negative":30,"total_reviews":450}}`)

	a := &app{}
	h := startPublicSteamHost(t, f, a, t.TempDir(), `{}`)

	for _, locale := range []string{"zh-Hans-CN", "en-US"} {
		t.Run("v15_and_v12/"+locale, func(t *testing.T) {
			nav15 := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 15, Platform: wire.PlatformWeb, Locale: locale}
			home := viewAnswer(t, h, nav15)
			v15 := detailActionView(t, a, nav15, home, storeSection+"-game-"+id, nil)
			checkPublicStoreView(t, v15)
			assertNoDevJargonInView(t, "v06-v15-"+locale, v15)
			assertNoFields(t, v15)
			requireStoreOK(t, checkDSLVersion(v15, 15))

			if v15.Layout != wire.LayoutSplit {
				t.Fatalf("V06 desktop web expected split layout, got %q", v15.Layout)
			}
			if v15.Model == nil || string(v15.Model.AdditionalProperties[storeTabModelKey]) != `"overview"` {
				t.Fatalf("V06 v15 expected initial store_tab=\"overview\", got %+v", v15.Model)
			}
			ctrl := findComponentByKey(v15, "store-detail-tab")
			if ctrl == nil || ctrl.Type != wire.ComponentControlBar || ctrl.Bind != storeTabModelKey || len(ctrl.Options) != 3 {
				t.Fatalf("V06 v15 expected 3-option control_bar, got %+v", ctrl)
			}

			// Verify Visible expressions isolate each local tab cleanly (zero overlap on client switch).
			keys := []string{"store-stats-" + id, "store-about-md-" + id, "store-screenshots-" + id}
			if shown := visibleDSLKeys(t, v15, map[string]any{storeTabModelKey: storeTabOverview}, keys...); !slices.Equal(shown, []string{"store-stats-" + id}) {
				t.Fatalf("v15 overview visible mismatch: %v", shown)
			}
			if shown := visibleDSLKeys(t, v15, map[string]any{storeTabModelKey: storeTabAbout}, keys...); !slices.Equal(shown, []string{"store-about-md-" + id}) {
				t.Fatalf("v15 about visible mismatch: %v", shown)
			}
			if shown := visibleDSLKeys(t, v15, map[string]any{storeTabModelKey: storeTabMedia}, keys...); !slices.Equal(shown, []string{"store-screenshots-" + id}) {
				t.Fatalf("v15 media visible mismatch: %v", shown)
			}

			// Mobile native iOS omits standalone hero cover image.
			navIOS := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 15, Platform: wire.PlatformIos, Locale: locale}
			mobile := detailActionView(t, a, navIOS, home, storeSection+"-game-"+id, nil)
			if mobile.Layout != "" {
				t.Fatalf("V06 mobile expected stack layout, got %q", mobile.Layout)
			}
			if findComponentByKey(mobile, "store-hero-"+id) != nil {
				t.Fatal("V06 mobile must omit standalone cover image")
			}

			// v12 downgrade: zero Model, zero Visible, server-side Segmented emitting ONLY active tab.
			nav12 := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Platform: wire.PlatformWeb, Locale: locale}
			v12 := act(t, h, nav12, home, storeSection+"-game-"+id, nil)
			requireStoreOK(t, checkDSLVersion(v12, 12))
			for _, view := range []wire.View{v12, v15} {
				if summary := findSectionByKey(view, "store-summary"); summary == nil || summary.Title != textFor(locale).storeUI.tabOverview {
					t.Fatalf("expected a store overview heading, got %+v", summary)
				}
			}
			seg := findComponentByKey(v12, "store-detail-tab")
			if seg == nil || seg.Type != wire.ComponentSegmented || seg.Action == nil || seg.Action.ID != storeTabAction {
				t.Fatalf("V06 v12 downgrade missing server-side segmented control: %+v", seg)
			}
			if findComponentByKey(v12, "store-about-md-"+id) != nil || findComponentByKey(v12, "store-screenshots-"+id) != nil {
				t.Fatal("V06 v12 downgrade leaked inactive About/Media tabs onto Overview")
			}
			about := act(t, h, nav12, v12, storeTabAction, map[string]string{storeTabField: storeTabAbout})
			detailsBefore, reviewsBefore := f.hit(appDetailsPath), f.hit(appReviewsPath+id)
			legacy := refreshDetail(t, a, nav12, about, nil)
			local := refreshDetail(t, a, nav15, v15, map[string]any{storeTabModelKey: storeTabAbout})
			if findComponentByKey(legacy, "store-about-md-"+id) == nil || string(local.Model.AdditionalProperties[storeTabModelKey]) != `"about"` {
				t.Fatal("store refresh lost the active About tab")
			}
			if f.hit(appDetailsPath) != detailsBefore+2 || f.hit(appReviewsPath+id) != reviewsBefore+2 {
				t.Fatal("store refresh reused cached detail or reviews")
			}
		})
	}

	// Verify regional price sorting rule: same-currency quotes sorted in Go by minor units (with v15 sortable);
	// mixed-currency quotes NEVER cross-currency sorted and never enable client-side sortable.
	t.Run("regional_sorting_same_vs_mixed_currency", func(t *testing.T) {
		sameQuotes := []regionalPriceReading{
			{Country: "DE", reading: reading[storeRegionalPrice]{Data: &storeRegionalPrice{Price: &storePrice{Currency: "EUR", Final: 2999, FinalFormatted: "29,99€"}}}},
			{Country: "FR", reading: reading[storeRegionalPrice]{Data: &storeRegionalPrice{Price: &storePrice{Currency: "EUR", Final: 999, FinalFormatted: "9,99€"}}}},
			{Country: "ES", reading: reading[storeRegionalPrice]{Data: &storeRegionalPrice{Price: &storePrice{Currency: "EUR", Final: 1999, FinalFormatted: "19,99€"}}}},
		}
		sec15 := storeRegionalPricesSection(&english, id, sameQuotes, true)
		tbl15 := sec15.Items[0]
		if !tbl15.Sortable {
			t.Fatal("same-currency v15 regional table should allow sortable")
		}
		if len(tbl15.Rows) != 3 || tbl15.Rows[0][0] != "FR" || tbl15.Rows[1][0] != "ES" || tbl15.Rows[2][0] != "DE" {
			t.Fatalf("same-currency quotes were not sorted by minor units in Go: %+v", tbl15.Rows)
		}
		if !strings.Contains(sec15.Footer, "EUR") {
			t.Fatalf("expected EUR sorted note in footer, got %q", sec15.Footer)
		}
		sec12 := storeRegionalPricesSection(&english, id, sameQuotes, false)
		if sec12.Items[0].Sortable {
			t.Fatal("v12 regional table must not set sortable=true")
		}

		mixedQuotes := []regionalPriceReading{
			{Country: "CN", reading: reading[storeRegionalPrice]{Data: &storeRegionalPrice{Price: &storePrice{Currency: "CNY", Final: 5800, FinalFormatted: "¥58.00"}}}},
			{Country: "JP", reading: reading[storeRegionalPrice]{Data: &storeRegionalPrice{Price: &storePrice{Currency: "JPY", Final: 120000, FinalFormatted: "¥1,200"}}}},
			{Country: "US", reading: reading[storeRegionalPrice]{Data: &storeRegionalPrice{Price: &storePrice{Currency: "USD", Final: 1199, FinalFormatted: "$11.99"}}}},
		}
		mixedSec := storeRegionalPricesSection(&english, id, mixedQuotes, true)
		mixedTbl := mixedSec.Items[0]
		if mixedTbl.Sortable {
			t.Fatal("mixed-currency regional table must NOT enable client sortable")
		}
		if len(mixedTbl.Rows) != 3 || !strings.Contains(mixedTbl.Rows[0][0], "CN") || !strings.Contains(mixedTbl.Rows[1][0], "JP") || !strings.Contains(mixedTbl.Rows[2][0], "US") {
			t.Fatalf("mixed-currency regional quotes must preserve canonical order without cross-currency sorting: %+v", mixedTbl.Rows)
		}
		if !strings.Contains(mixedSec.Footer, english.storeUI.regionalLocalCurrencyNote) {
			t.Fatalf("mixed-currency table missing local-currency footer note: %q", mixedSec.Footer)
		}
	})
}
