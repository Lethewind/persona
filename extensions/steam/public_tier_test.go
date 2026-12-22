package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func startPublicSteamHost(t *testing.T, f *fakeSteam, a *app, dir, cfg string) *exttest.Host {
	t.Helper()
	t.Setenv("PERSONA_EXTENSION_DATA_DIR", dir)
	return exttest.StartWith(t, manifest, serveSteam(t, a, f.http, time.Now), func(p *wire.InitializeParams) {
		p.Config = json.RawMessage(cfg)
		p.Hub.Locale = "en"
	})
}

func TestPublicWishlistAndTargetPrices(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	f.handle(wishlistPath, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("steamid") != fixtureID {
			t.Error("the wishlist request did not use the SteamID64 from the profile URL")
		}
		_, _ = fmt.Fprintf(w, `{"response":{"items":[{"appid":%d,"priority":1}]}}`, firstApp)
	})
	dir := t.TempDir()
	a := &app{}
	h := startPublicSteamHost(t, f, a, dir, fmt.Sprintf(`{"auth_mode":"qr","steam_id":%q,"country_code":"GB","friends_radar_enabled":true,"memory_export_enabled":true}`,
		"https://steamcommunity.com/profiles/"+fixtureID+"/home/?tab=all"))
	contains(t, toolAnswer(t, h, "steam_wishlist", "{}"), `"available":true`, `"country_code":"GB"`, `"prices_checked":1`, "£3.99")

	nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12}
	overview := viewAnswer(t, h, nav)
	raw, _ := json.Marshal(overview)
	contains(t, string(raw), english.message(problemKeyRequired, false), english.wishlist, "Synthetic Adventure")
	detail := act(t, h, nav, overview, "wish-game-"+appIDText(firstApp), nil)
	assertNoFields(t, detail)
	raw, _ = json.Marshal(detail)
	contains(t, string(raw), "Synthetic Adventure", "GB · GBP", wishlistTargetEditToggleAction)
	histSec := findSectionByKey(detail, "wish-price-history")
	if histSec == nil || !slices.ContainsFunc(histSec.Items, func(item wire.Component) bool {
		return slices.ContainsFunc(item.Stats, func(stat wire.Stat) bool {
			return stat.Label == english.wishTarget.observedLow && stat.Value == "£3.99" && stat.Detail != ""
		})
	}) {
		t.Fatal("public wishlist detail did not show the locally observed low")
	}
	card := viewAnswer(t, h, wire.UIParams{Contribution: summaryID, Size: wire.SizeCompact, Placement: wire.PlacementOverviewCard, UIVersion: 12})
	if stats := card.Sections[0].Items[0].Stats; len(stats) != 1 || stats[0].Label != english.discounted || stats[0].Value != "1" {
		t.Fatal("public overview card did not show the wishlist discount count")
	}
	editing := act(t, h, nav, detail, wishlistTargetEditToggleAction, nil)
	editRaw, _ := json.Marshal(editing)
	contains(t, string(editRaw), wishlistTargetSaveAction)
	saved := act(t, h, nav, editing, wishlistTargetSaveAction, map[string]string{wishlistTargetPriceField: "4.50"})
	assertNoFields(t, saved)
	raw, _ = json.Marshal(saved)
	contains(t, string(raw), english.wishTarget.metBadge)
	savedEdit := act(t, h, nav, saved, wishlistTargetEditToggleAction, nil)
	savedEditRaw, _ := json.Marshal(savedEdit)
	contains(t, string(savedEditRaw), wishlistTargetClearAction)
	store := NewWishlistTargetStore(dir)
	if target, ok, err := store.Get(fixtureID, firstApp); err != nil || !ok || target.MaxUnits != 450 || target.Currency != "GBP" {
		t.Fatalf("the public wishlist target was not saved for the configured account: %+v, %t, %v", target, ok, err)
	}
	contains(t, toolAnswer(t, h, wishlistDealsName, "{}"), `"available":true`, `"target_price_met":true`)
	act(t, h, nav, savedEdit, wishlistTargetClearAction, nil)
	if _, ok, err := store.Get(fixtureID, firstApp); ok || err != nil {
		t.Fatalf("the public wishlist target was not cleared: %t, %v", ok, err)
	}

	for _, tool := range []struct{ name, args string }{
		{"steam_profile", "{}"}, {"steam_library", "{}"}, {"steam_recent_games", "{}"},
		{"steam_achievements", fmt.Sprintf(`{"appid":%d}`, firstApp)},
		{friendsRadarTool, "{}"}, {coopOverlapTool, fmt.Sprintf(`{"friend_steam_id":%q}`, fixtureID2)},
		{backlogMarkTool, fmt.Sprintf(`{"appid":%d,"status":"queued"}`, firstApp)},
		{gameNewsName, "{}"}, {playtimeRecapName, "{}"},
	} {
		result := toolAnswer(t, h, tool.name, tool.args)
		contains(t, result, `"available":false`, `"code":"`+string(problemKeyRequired)+`"`)
	}
	var issue *ext.Error
	params := wire.MemoryEntriesParams{Contribution: memorySourceID, Limit: 10}
	if err := h.Call("memory.entries", params, nil); !errors.As(err, &issue) || issue.Code != string(problemKeyRequired) {
		t.Fatalf("enabled memory export returned %v, want a key-required problem", err)
	}
	for _, path := range []string{vanityPath, playerPath, ownedPath, recentPath, achievementsPath, friendListPath} {
		if f.hit(path) != 0 {
			t.Errorf("public mode attempted keyed read %s", path)
		}
	}
}

func TestPublicDiscoveryAndNewsAcrossAccountStates(t *testing.T) {
	for _, tc := range []struct {
		name, id   string
		setupIssue problem
	}{
		{"unconfigured", "", problemSetup},
		{"public", fixtureID, ""},
		{"vanity", "steamcommunity.com/id/" + fixtureVanity + "/games", problemKeyRequiredForVanity},
		{"explicit numeric vanity", "steamcommunity.com/id/" + fixtureID, problemKeyRequiredForVanity},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeSteam(t, time.Second)
			f.reply(tagCatalogPath+"english", http.StatusOK, `[{"tagid":1664,"name":"Puzzle"}]`)
			f.handle(storeSearchPath, func(w http.ResponseWriter, _ *http.Request) {
				writeSyntheticSearch(w, syntheticSearchRow(firstApp, "Fixture result", "", "399", "$3.99", 40), 1)
			})
			f.reply(reviewsAPIPath, http.StatusOK, `{"response":{"total_matching":0}}`)
			f.reply(appDetailsPath, http.StatusOK, fmt.Sprintf(`{%q:{"success":true,"data":{"genres":[]}}}`, appIDText(firstApp)))
			f.reply(newsForAppPath, http.StatusOK, fmt.Sprintf(`{"appnews":{"appid":%d,"newsitems":[{"gid":"151","date":1710000000,"title":"Fixture Patch Notes","feedname":"steam_community_announcements","url":"https://store.steampowered.com/news/"}]}}`, firstApp))
			h := startPublicSteamHost(t, f, &app{}, t.TempDir(), fmt.Sprintf(`{"steam_id":%q}`, tc.id))

			params := wire.ConnectorParams{Contribution: extensionID}
			var status wire.ConnectorStatus
			if err := h.Call("connector.status", params, &status); err != nil || status.State != wire.ConnectorStateOk {
				t.Fatalf("the Hub would omit available public tools: %+v, %v", status, err)
			}
			var listed wire.ConnectorTools
			if err := h.Call("connector.tools.list", params, &listed); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{storeTagsTool, storeSearchTool, gameDetailsTool, gameNewsName} {
				if !slices.ContainsFunc(listed.Tools, func(tool wire.ConnectorTool) bool { return tool.Name == name }) {
					t.Errorf("missing public tool %s", name)
				}
			}
			contains(t, toolAnswer(t, h, storeTagsTool, "{}"), `"available":true`, "Puzzle")
			search := toolAnswer(t, h, storeSearchTool, `{"query":"fixture","exclude_owned":true}`)
			contains(t, search, `"available":true`, "Fixture result", `"country_code":"US"`)
			contains(t, search, `"owned":null`)
			args := fmt.Sprintf(`{"appid":%d}`, firstApp)
			contains(t, toolAnswer(t, h, gameDetailsTool, args), `"available":true`, "Synthetic Adventure", `"country_code":"US"`)
			contains(t, toolAnswer(t, h, gameNewsName, args), `"available":true`, "Fixture Patch Notes")
			if tc.setupIssue != "" {
				contains(t, toolAnswer(t, h, "steam_wishlist", "{}"), `"available":false`, `"code":"`+string(tc.setupIssue)+`"`)
				nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12}
				raw, _ := json.Marshal(viewAnswer(t, h, nav))
				contains(t, string(raw), english.message(tc.setupIssue, false))
				if f.hit(wishlistPath) != 0 {
					t.Error("an unresolved account started a wishlist read")
				}
			} else {
				contains(t, search, `"in_wishlist":true`)
			}
			if f.hit(vanityPath) != 0 || f.hit(playerPath) != 0 {
				t.Error("public discovery and news attempted an authenticated account lookup")
			}
		})
	}
}

func TestPublicWishlistInbox(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	h := startPublicSteamHost(t, f, &app{}, t.TempDir(), fmt.Sprintf(`{"steam_id":%q,"inbox_events_enabled":true,"wishlist_discount_threshold":40}`, fixtureID))
	await(t, 3*time.Second, func() bool { return hasEvent(h, "connector.changed") })
	things := collectWishlistInbox(t, h)
	if len(things) != 1 || things[0].Kind != wishlistPriceKind || things[0].URL != storeLink(firstApp) {
		t.Fatalf("unexpected public wishlist alerts: %+v", things)
	}
	if f.hit(wishlistPath) != 1 || f.hit(storeBrowsePath) != 1 || f.hit(playerPath) != 0 {
		t.Fatal("public Inbox should poll the wishlist and prices without fetching the profile")
	}
}
