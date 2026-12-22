package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/collection"
	"github.com/nwverse/persona-extensions/extensions/steam/internal/workspace"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func collectionRenderView(t *testing.T, a *app, p wire.UIParams) wire.View {
	t.Helper()
	view, err := a.render(context.Background(), &ext.UIRequest{UIParams: p})
	if err != nil {
		t.Fatalf("ui.render: %v", err)
	}
	raw, err := json.Marshal(view)
	if err != nil {
		t.Fatalf("marshal view: %v", err)
	}
	var roundTripped wire.View
	if err := json.Unmarshal(raw, &roundTripped); err != nil {
		t.Fatalf("unmarshal view: %v", err)
	}
	if err := wire.CheckView(&roundTripped); err != nil {
		t.Fatalf("wire.CheckView: %v", err)
	}
	return roundTripped
}

func TestCollectionsEntryPointsAndFourTabsUnchanged(t *testing.T) {
	for _, mode := range []string{"full", "public", "unconfigured"} {
		t.Run(mode, func(t *testing.T) {
			fake := newFakeSteam(t, time.Second)
			var host *exttest.Host
			switch mode {
			case "unconfigured":
				host = startPublicSteamHost(t, fake, &app{}, t.TempDir(), `{}`)
			case "public":
				host = startPublicSteamHost(t, fake, &app{}, t.TempDir(), fmt.Sprintf(`{"steam_id":%q,"country_code":"US"}`, fixtureID))
			default:
				host = startTestHost(t, fake, fixtureID, "US", t.TempDir())
			}

			for _, locale := range []string{"zh-Hans-CN", "en-US"} {
				for _, version := range []int{12, 15} {
					nav := wire.UIParams{
						Contribution: extensionID,
						Size:         wire.SizeFull,
						Placement:    wire.PlacementNavPage,
						UIVersion:    version,
						Platform:     wire.PlatformWeb,
						Locale:       locale,
					}
					overview := viewAnswer(t, host, nav)
					if overview.Tabs == nil || overview.Tabs.Value != tabOverview {
						overview = act(t, host, nav, overview, tabAction, map[string]string{tabField: tabOverview})
					}
					requireStoreOK(t, checkDSLVersion(overview, version))
					assertNoPlayIconInView(t, "col-overview-"+mode+"-"+locale, &overview)
					if overview.Tabs == nil || len(overview.Tabs.Items) != 4 {
						t.Fatalf("expected 4 primary tabs unchanged, got %+v", overview.Tabs)
					}
					if !hasAction(overview, collectionsAction) {
						t.Fatalf("overview missing lightweight shortcut to collections")
					}

					lib := act(t, host, nav, overview, tabAction, map[string]string{tabField: tabLibrary})
					requireStoreOK(t, checkDSLVersion(lib, version))
					assertNoPlayIconInView(t, "col-lib-"+mode+"-"+locale, &lib)
					assertNoDevJargonInView(t, "col-lib-"+mode+"-"+locale, lib)
					if lib.Tabs == nil || len(lib.Tabs.Items) != 4 || lib.Tabs.Value != tabLibrary {
						t.Fatalf("library lost 4-tab nav: %+v", lib.Tabs)
					}
					mgmtSec := findSectionByKey(lib, "library-management")
					if mgmtSec == nil {
						t.Fatalf("library missing library-management section")
					}
					if findComponentByKey(lib, "library-entry-collections") == nil || findComponentByKey(lib, "library-entry-preferences") == nil {
						t.Fatalf("library-management missing My Collections or Preference Profile entry: %+v", mgmtSec.Items)
					}
				}
			}
			if mode != "full" {
				for _, path := range []string{vanityPath, playerPath, ownedPath, recentPath, friendListPath} {
					if fake.hit(path) != 0 {
						t.Errorf("%s mode unexpectedly hit keyed endpoint %s", mode, path)
					}
				}
			}
		})
	}
}

func TestCollectionsListPresetsCreateAndArchiveBilingual(t *testing.T) {
	for _, tc := range []struct {
		locale     string
		wantEmpty  string
		wantPreset string
	}{
		{"zh-Hans-CN", "还没有场景游戏清单", "三人联机"},
		{"en-US", "No game collections yet", "3-Player Co-op"},
	} {
		t.Run(tc.locale, func(t *testing.T) {
			fake := newFakeSteam(t, time.Second)
			a := &app{}
			now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
			host := startCacheHost(t, a, fake.http, fake.key, t.TempDir(), fmt.Sprintf(`{"steam_id":%q,"country_code":"US"}`, fixtureID), func() time.Time { return now })

			for _, nav := range []wire.UIParams{
				{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 15, Platform: wire.PlatformWeb, Locale: tc.locale},
				{Contribution: extensionID, Size: wire.SizeCompact, Placement: wire.PlacementNavPage, UIVersion: 12, Platform: wire.PlatformIos, Locale: tc.locale},
			} {
				overview := viewAnswer(t, host, nav)
				lib := act(t, host, nav, overview, tabAction, map[string]string{tabField: tabLibrary})

				// Open My Collections via Push
				listRes := actionResult(t, host, nav, lib, collectionsAction, nil)
				listView := pushedView(t, host, nav, listRes)
				requireStoreOK(t, checkDSLVersion(listView, nav.UIVersion))
				assertNoPlayIconInView(t, "col-list-"+tc.locale, &listView)
				assertNoDevJargonInView(t, "col-list-"+tc.locale, listView)

				if nav.Platform == wire.PlatformWeb {
					raw, _ := json.Marshal(listView)
					contains(t, string(raw), tc.wantEmpty, tc.wantPreset)

					// Quick create from "coop3" preset
					createView := act(t, host, nav, listView, collectionCreatePresetPrefix+"coop3", nil)
					requireStoreOK(t, checkDSLVersion(createView, nav.UIVersion))
					nameField := findComponentByKey(createView, "col-create-name")
					if nameField == nil || nameField.Value == "" {
						t.Fatalf("preset did not prefill collection name: %+v", nameField)
					}

					// Reject empty name cleanly
					badNav := nav
					badNav.Action, badNav.State, badNav.Values = collectionCreateSubmitAction, createView.State, map[string]string{colFieldName: "   "}
					if err := host.Call("ui.action", badNav, nil); err == nil {
						t.Fatal("expected empty name to fail")
					}

					// Submit valid creation
					created := detailActionView(t, a, nav, createView, collectionCreateSubmitAction, map[string]string{
						colFieldName:     "Friday 3P Co-op",
						colFieldScenario: string(collection.Coop),
						colFieldPlayers:  "3",
						colFieldLikes:    "online co-op, relaxed",
						colFieldAvoid:    "heavy grind",
					})
					requireStoreOK(t, checkDSLVersion(created, nav.UIVersion))
					if created.Title != "Friday 3P Co-op" {
						t.Fatalf("expected new collection detail, got %q", created.Title)
					}

					// Back to list -> active card appears
					backList := detailActionView(t, a, nav, created, collectionBackToListAction, nil)
					requireStoreOK(t, checkDSLVersion(backList, nav.UIVersion))
					activeSec := findSectionByKey(backList, "collections-active")
					if activeSec == nil || len(activeSec.Items) != 1 {
						t.Fatalf("expected 1 active collection card, got %+v", activeSec)
					}
					card := activeSec.Items[0]
					if card.Title != "Friday 3P Co-op" || card.Badge == nil {
						t.Fatalf("unexpected active card: %+v", card)
					}

					// Archive collection -> moves into collapsible archived section
					colID := strings.TrimPrefix(card.Key, "collection-card-")
					archivedList := act(t, host, nav, backList, collectionArchivePrefix+colID, nil)
					if findSectionByKey(archivedList, "collections-active") != nil {
						t.Fatal("archived list should no longer appear in active section")
					}
					if findComponentByKey(archivedList, "collections-show-archived") == nil {
						t.Fatal("missing collapsed archived toggle button")
					}
					// Expand archived section
					expanded := act(t, host, nav, archivedList, collectionToggleArchivedAction, nil)
					if findComponentByKey(expanded, "collection-card-"+colID) == nil {
						t.Fatal("expanded archived section missing archived collection card")
					}
					// Reopen collection
					reopened := act(t, host, nav, expanded, collectionUnarchivePrefix+colID, nil)
					if findSectionByKey(reopened, "collections-active") == nil {
						t.Fatal("reopened collection did not return to active list")
					}
				}
			}
		})
	}
}

func TestCollectionDetailFourStatesAndV15ZeroRoundtripFilter(t *testing.T) {
	fake := newFakeSteam(t, time.Second)
	a := &app{}
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	host := startCacheHost(t, a, fake.http, fake.key, t.TempDir(), fmt.Sprintf(`{"steam_id":%q,"country_code":"US"}`, fixtureID), func() time.Time { return now })

	// Seed a collection with 4 games (one in each state) + global hard exclude
	owner, ref := collectionRef(t, fixtureID, "friday-bench")
	_, _, err := a.collectionStore().apply(owner, ref, workspace.Edit[[]collection.Operation]{
		RequestID: "seed-col",
		Operation: []collection.Operation{
			{Kind: collection.Create, Name: "Friday Bench", Scenario: collection.Coop, Players: 3},
			{Kind: collection.Add, AppID: firstApp, Reason: "AI: Great 3-player online co-op"},
			{Kind: collection.Add, AppID: secondApp, Reason: "Short 45m sessions"},
			{Kind: collection.Add, AppID: 300, Reason: "Already beat main campaign"},
			{Kind: collection.Add, AppID: 400, Reason: "Candidate to reject"},
			{Kind: collection.Move, AppID: firstApp, State: collection.Shortlisted},
			{Kind: collection.Move, AppID: 300, State: collection.Played},
			{Kind: collection.Reject, AppID: 400, Reason: "Too grindy for Friday"},
		},
	}, collectionOwner)
	requireStoreOK(t, err)

	profRef, err := collectionProfileTarget(owner)
	requireStoreOK(t, err)
	_, _, err = a.collectionStore().applyGlobal(owner, profRef, workspace.Edit[collection.RuleChange]{
		RequestID: "seed-hard",
		Operation: collection.RuleChange{Rule: collection.Exclude, Tag: "horror"},
	}, collectionOwner)
	requireStoreOK(t, err)

	// Add personal note & lock on firstApp
	note := "Play healer role next time"
	locked := true
	_, _, err = a.collectionStore().annotate(owner, ref, workspace.Edit[collection.PersonalEdit]{
		ExpectedRevision: 1,
		RequestID:        "seed-note",
		Operation:        collection.PersonalEdit{AppID: firstApp, Note: &note, Locked: &locked},
	})
	requireStoreOK(t, err)

	// Test v15 zero-roundtrip local filtering
	nav15 := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 15, Platform: wire.PlatformWeb, Locale: "zh-Hans-CN"}
	detail15 := collectionRenderView(t, a, wire.UIParams{
		Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 15, Platform: wire.PlatformWeb, Locale: "zh-Hans-CN",
		State: ext.EncodeState(pageState{Collections: true, CollectionView: colViewDetail, CollectionID: "friday-bench", CollectionState: colStateAll}),
	})
	requireStoreOK(t, checkDSLVersion(detail15, 15))
	assertNoPlayIconInView(t, "col-detail-v15", &detail15)
	assertNoDevJargonInView(t, "col-detail-v15", detail15)

	if detail15.Layout != wire.LayoutSplit {
		t.Fatalf("desktop v15 collection detail expected split layout, got %q", detail15.Layout)
	}
	if detail15.Model == nil || detail15.Model.AdditionalProperties[colStateModelKey] == nil {
		t.Fatalf("v15 collection detail missing local DataModel %q", colStateModelKey)
	}
	bar := findComponentByKey(detail15, "collection-state-bar")
	if bar == nil || bar.Type != wire.ComponentControlBar {
		t.Fatalf("v15 expected pills control_bar, got %+v", bar)
	}
	// Verify inherited global hard exclude strip
	if findComponentByKey(detail15, "col-inherited-hard-excludes") == nil {
		t.Fatal("missing inherited global hard excludes banner")
	}

	// Simulate zero-roundtrip pill switching across all 5 filters
	allKeys := []string{
		"col-item-row-" + appIDText(firstApp),
		"col-item-row-" + appIDText(secondApp),
		"col-item-row-300",
		"col-item-row-400",
	}
	for _, tc := range []struct {
		filter string
		want   []string
	}{
		{colStateAll, allKeys},
		{colStateShortlisted, []string{"col-item-row-" + appIDText(firstApp)}},
		{colStateCandidate, []string{"col-item-row-" + appIDText(secondApp)}},
		{colStatePlayed, []string{"col-item-row-300"}},
		{colStateRejected, []string{"col-item-row-400"}},
	} {
		shown := visibleDSLKeys(t, detail15, map[string]any{colStateModelKey: tc.filter}, allKeys...)
		if !slices.Equal(shown, tc.want) {
			t.Fatalf("v15 local filter %q: got %v, want %v", tc.filter, shown, tc.want)
		}
	}

	// Verify personal note, rejection reason, and reason source are rendered
	raw15, _ := json.Marshal(detail15)
	contains(t, string(raw15), "Play healer role next time", "Too grindy for Friday", "玩家确认")

	// Verify refresh preserves active v15 local state via ValueBindings
	refreshed := detailActionView(t, a, nav15, detail15, "refresh", map[string]string{colStateModelKey: colStateRejected})
	requireStoreOK(t, checkDSLVersion(refreshed, 15))
	var refreshedState pageState
	requireStoreOK(t, json.Unmarshal([]byte(refreshed.State), &refreshedState))
	if refreshedState.CollectionState != colStateRejected {
		t.Fatalf("refresh did not preserve local filter state: %+v", refreshedState)
	}

	// Test v12 server fallback (no $expr, no Model, ComponentSegmented works!)
	nav12 := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Platform: wire.PlatformWeb, Locale: "en-US"}
	detail12 := viewAnswer(t, host, wire.UIParams{
		Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Platform: wire.PlatformWeb, Locale: "en-US",
		State: ext.EncodeState(pageState{Collections: true, CollectionView: colViewDetail, CollectionID: "friday-bench", CollectionState: colStateAll}),
	})
	requireStoreOK(t, checkDSLVersion(detail12, 12))
	seg := findComponentByKey(detail12, "collection-state-bar")
	if seg == nil || seg.Type != wire.ComponentSegmented || seg.Action == nil || seg.Action.ID != collectionStateFilterAction {
		t.Fatalf("v12 expected server-backed segmented filter, got %+v", seg)
	}
	rejectedOnly := act(t, host, nav12, detail12, collectionStateFilterAction, map[string]string{colStateModelKey: colStateRejected})
	requireStoreOK(t, checkDSLVersion(rejectedOnly, 12))
	if findComponentByKey(rejectedOnly, "col-item-row-400") == nil || findComponentByKey(rejectedOnly, "col-item-row-"+appIDText(firstApp)) != nil {
		t.Fatal("v12 server-side filter did not isolate rejected items")
	}

	// Test item state mutations: restore 400 -> move secondApp to shortlisted -> edit note -> reject secondApp
	restored := act(t, host, nav12, rejectedOnly, collectionRestorePrefix+"400", nil)
	restoredAll := act(t, host, nav12, restored, collectionStateFilterAction, map[string]string{colStateModelKey: colStateCandidate})
	if findComponentByKey(restoredAll, "col-item-row-400") == nil {
		t.Fatal("restoring excluded game did not move it back to candidates")
	}

	// Open item detail and save personal note
	itemPage := detailActionView(t, a, nav15, detail15, collectionItemOpenPrefix+appIDText(secondApp), nil)
	requireStoreOK(t, checkDSLVersion(itemPage, 15))
	itemSaved := detailActionView(t, a, nav15, itemPage, collectionItemNoteSaveAction, map[string]string{colFieldNote: "Great controller support on Deck"})
	rawItem, _ := json.Marshal(itemSaved)
	contains(t, string(rawItem), "Great controller support on Deck")

	// Reject via quick reason
	rejectPage := detailActionView(t, a, nav15, itemSaved, collectionRejectOpenPrefix+appIDText(secondApp), nil)
	afterReject := detailActionView(t, a, nav15, rejectPage, collectionRejectQuickPrefix+appIDText(secondApp)+"-0", nil)
	requireStoreOK(t, checkDSLVersion(afterReject, 15))
	colReloaded, err := a.collectionStore().read(owner, ref)
	requireStoreOK(t, err)
	gotItem, ok := colReloaded.Item(secondApp)
	if !ok || gotItem.State != collection.Rejected || gotItem.RejectionReason == "" {
		t.Fatalf("quick reject did not persist rejection reason: %+v", gotItem)
	}
}

func TestCollectionS19CoopCoverageHonestyAndPrivacy(t *testing.T) {
	peers := []string{syntheticFriendID(0), syntheticFriendID(1)}
	client := newFriendsClient(t, "secret", func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case friendListPath:
			sendFriendList(t, w, req, peers)
		case ownedPath:
			switch req.URL.Query().Get("steamid") {
			case fixtureID, peers[0]:
				sendFriendGames(w, []game{
					{AppID: firstApp, Name: "Coop Quest"},
					{AppID: secondApp, Name: "Solo Story"},
				})
			case peers[1]:
				// Private / unavailable library!
				fmt.Fprint(w, `{"response":{}}`)
			}
		case storeBrowsePath:
			var input struct {
				Context struct {
					Language string `json:"language"`
				} `json:"context"`
			}
			_ = json.Unmarshal([]byte(req.URL.Query().Get("input_json")), &input)
			lang := input.Context.Language
			if lang == "" {
				lang = "english"
			}
			ids := readCategoryBatch(t, req, "US", lang)
			sendFriendCategories(w, ids, map[uint32][]int{
				firstApp:  {38}, // Online Co-op confirmed
				secondApp: {2},  // Single-player (not online co-op)
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	a := &app{}
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	_ = startCacheHost(t, a, client, "secret", t.TempDir(), fmt.Sprintf(`{"steam_id":%q,"country_code":"US","friends_radar_enabled":true}`, fixtureID), func() time.Time { return now })

	owner, ref := collectionRef(t, fixtureID, "trio-private")
	_, _, err := a.collectionStore().apply(owner, ref, workspace.Edit[[]collection.Operation]{
		RequestID: "create-trio",
		Operation: []collection.Operation{
			{Kind: collection.Create, Name: "三人周五联机", Scenario: collection.Coop, Players: 3, Members: peers},
			{Kind: collection.Add, AppID: firstApp, Reason: "三人一起合作开黑"},
			{Kind: collection.Add, AppID: secondApp, Reason: "备选"},
		},
	}, collectionOwner)
	requireStoreOK(t, err)

	for _, locale := range []string{"zh-Hans-CN", "en-US"} {
		view := collectionRenderView(t, a, wire.UIParams{
			Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 15, Platform: wire.PlatformWeb, Locale: locale,
			State: ext.EncodeState(pageState{Collections: true, CollectionView: colViewDetail, CollectionID: "trio-private", CollectionState: colStateAll}),
		})
		requireStoreOK(t, checkDSLVersion(view, 15))
		rawBytes, _ := json.Marshal(view)
		raw := string(rawBytes)

		// Privacy: NEVER leak friend SteamID64 into the rendered detail view!
		for _, peerID := range peers {
			if strings.Contains(raw, peerID) {
				t.Fatalf("%s: leaked friend SteamID %s in collection detail view", locale, peerID)
			}
		}

		// Honesty: Because peers[1] has a private library, MUST NOT claim all-owned / full confirmation!
		assertHidden(t, raw, "全员已确认拥有", "All confirmed owned", "全员确认")

		if locale == "zh-Hans-CN" {
			contains(t, raw, "已核对你和 1 位好友的游戏库", "含私密库跳过", "在线合作已确认", "人数上限待确认", "非在线合作")
		} else {
			contains(t, raw, "Checked your library and 1 friends", "private library skipped", "Online co-op confirmed", "Player limit unverified", "No online co-op")
		}
	}
}

func TestCollectionS17PriceWatchAndPriceChangedReminder(t *testing.T) {
	fake := newFakeSteam(t, time.Second)
	dir := t.TempDir()
	addedAt := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)

	// Record older price sample BEFORE item was added ($19.99 -> now $7.99 -60%)
	prices := NewPriceHistoryStore(dir)
	requireStoreOK(t, prices.Observe(fixtureID, "US", addedAt.Add(-24*time.Hour), map[uint32]PriceQuote{
		firstApp: {Currency: "USD", Final: 1999, DiscountPercent: 0},
	}))
	// Pre-seed S17 target ($10.00 -> MET by $7.99) + local watch on firstApp, and mismatched EUR target on secondApp
	targets := NewWishlistTargetStore(dir)
	requireStoreOK(t, targets.Set(fixtureID, WishlistTarget{
		AppID: firstApp, Currency: "USD", MaxUnits: 1000, Watched: true, UpdatedAt: addedAt,
	}))
	requireStoreOK(t, targets.Set(fixtureID, WishlistTarget{
		AppID: secondApp, Currency: "EUR", MaxUnits: 1500, Watched: true, UpdatedAt: addedAt,
	}))

	a := &app{}
	_ = startCacheHost(t, a, fake.http, fake.key, dir, fmt.Sprintf(`{"steam_id":%q,"country_code":"US"}`, fixtureID), func() time.Time { return now })

	// Seed fresh Store rich detail cache with current prices ($7.99 on firstApp, $14.99 on secondApp)
	for _, item := range []struct {
		id    uint32
		name  string
		final uint32
		disc  int
		fmtP  string
	}{
		{firstApp, "Spire Tactics", 799, 60, "$7.99"},
		{secondApp, "Orbit Builders", 1499, 25, "$14.99"},
	} {
		for _, lang := range []string{"schinese", "english"} {
			key := "US/" + lang + "/" + appIDText(item.id)
			detailCopy := richStoreDetail{
				publicStoreGameDetail: publicStoreGameDetail{
					AppID: item.id,
					Name:  item.name,
					Price: &storePrice{Currency: "USD", Final: item.final, DiscountPercent: item.disc, FinalFormatted: item.fmtP},
				},
			}
			a.publicStore.richDetails.Read(t.Context(), key, publicStoreDetailTTL, false, func(_ context.Context) (*richStoreDetail, problem) {
				return &detailCopy, ""
			})
		}
	}

	owner, ref := collectionRef(t, fixtureID, "sale-picks")
	_, _, err := a.collectionStore().apply(owner, ref, workspace.Edit[[]collection.Operation]{
		RequestID: "create-sale",
		Operation: []collection.Operation{
			{Kind: collection.Create, Name: "大促必买清单", Scenario: collection.Sale, Players: 1},
			{Kind: collection.Add, AppID: firstApp, Reason: "等史低入手"},
			{Kind: collection.Add, AppID: secondApp, Reason: "联机备选"},
		},
	}, collectionOwner)
	requireStoreOK(t, err)

	// Render collection detail and verify S17 price changed + target met + currency mismatch
	nav := wire.UIParams{
		Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 15, Platform: wire.PlatformWeb, Locale: "zh-Hans-CN",
		State: ext.EncodeState(pageState{Collections: true, CollectionView: colViewDetail, CollectionID: "sale-picks", CollectionState: colStateAll}),
	}
	detail := collectionRenderView(t, a, nav)
	requireStoreOK(t, checkDSLVersion(detail, 15))
	rawBytes, _ := json.Marshal(detail)
	raw := string(rawBytes)
	contains(t, raw, "价格已变化", "$7.99", "已达目标价", "已本地关注", "币种变化待确认")

	// Toggle local price watch off via S17 bridge and verify saved target ($10.00) is preserved
	itemView := detailActionView(t, a, nav, detail, collectionItemOpenPrefix+appIDText(firstApp), nil)
	unwatched := detailActionView(t, a, nav, itemView, collectionWatchRemovePrefix+appIDText(firstApp), nil)
	requireStoreOK(t, checkDSLVersion(unwatched, 15))
	savedTarget, ok, err := a.stores.targets.Get(fixtureID, firstApp)
	if err != nil || !ok || savedTarget.Watched || savedTarget.MaxUnits != 1000 {
		t.Fatalf("unwatch must preserve saved S17 target: %+v ok=%v err=%v", savedTarget, ok, err)
	}
	// Re-enable local price watch via S17 bridge
	rewatched := detailActionView(t, a, nav, unwatched, collectionWatchAddPrefix+appIDText(firstApp)+"-USD", nil)
	requireStoreOK(t, checkDSLVersion(rewatched, 15))
	savedTarget, ok, err = a.stores.targets.Get(fixtureID, firstApp)
	if err != nil || !ok || !savedTarget.Watched || savedTarget.MaxUnits != 1000 {
		t.Fatalf("re-watch did not re-enable S17 local watch cleanly: %+v ok=%v err=%v", savedTarget, ok, err)
	}
}

func TestCollectionThreeLayerPreferencesAndHardExcludeGuard(t *testing.T) {
	fake := newFakeSteam(t, time.Second)
	a := &app{}
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	host := startCacheHost(t, a, fake.http, fake.key, t.TempDir(), fmt.Sprintf(`{"steam_id":%q,"country_code":"US"}`, fixtureID), func() time.Time { return now })

	owner, ref := collectionRef(t, fixtureID, "friday-prefs")
	_, _, err := a.collectionStore().apply(owner, ref, workspace.Edit[[]collection.Operation]{
		RequestID: "create-prefs-col",
		Operation: []collection.Operation{
			{Kind: collection.Create, Name: "三人周五联机", Scenario: collection.Coop, Players: 3},
		},
	}, collectionOwner)
	requireStoreOK(t, err)

	nav := wire.UIParams{
		Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 15, Platform: wire.PlatformWeb, Locale: "zh-Hans-CN",
		State: ext.EncodeState(pageState{Collections: true, CollectionView: colViewPrefs, CollectionID: "friday-prefs"}),
	}
	prefsView := viewAnswer(t, host, nav)
	requireStoreOK(t, checkDSLVersion(prefsView, 15))
	assertNoPlayIconInView(t, "col-prefs-desktop", &prefsView)
	assertNoDevJargonInView(t, "col-prefs-desktop", prefsView)

	if prefsView.Layout != wire.LayoutSplit {
		t.Fatalf("desktop preferences expected split layout separating global vs scene, got %q", prefsView.Layout)
	}
	raw, _ := json.Marshal(prefsView)
	contains(t, string(raw), "影响全部清单", "仅影响本清单", "全局硬排除默认继承到所有清单，AI 不可静默放宽或删除")

	// Toggle Steam Deck device + Chinese language + Global Hard Exclude "horror"
	prefsView = act(t, host, nav, prefsView, collectionGlobalTogglePrefix+encodeRuleActionPayload(collection.Like, "steam deck"), nil)
	prefsView = act(t, host, nav, prefsView, collectionGlobalTogglePrefix+encodeRuleActionPayload(collection.Like, "chinese"), nil)
	prefsView = act(t, host, nav, prefsView, collectionGlobalTogglePrefix+encodeRuleActionPayload(collection.Exclude, "horror"), nil)

	// Verify removing active global hard exclude requires explicit Confirm dialog!
	hardRow := findComponentByKey(prefsView, "prefs-global-hard-"+encodeRuleActionPayload(collection.Exclude, "horror"))
	if hardRow == nil || hardRow.Action == nil || hardRow.Action.Confirm == "" {
		t.Fatalf("removing global hard exclude must require confirmation: %+v", hardRow)
	}

	// Add scene-only rule ("online co-op") and verify global profile is untouched by scene rule
	prefsView = act(t, host, nav, prefsView, collectionSceneTogglePrefix+encodeRuleActionPayload(collection.Like, "online co-op"), nil)

	profRef, _ := collectionProfileTarget(owner)
	globalSaved, _, err := a.collectionStore().preferences(owner, profRef)
	requireStoreOK(t, err)
	if !slices.Contains(globalSaved.Likes, "steam deck") || !slices.Contains(globalSaved.Likes, "chinese") || !slices.Contains(globalSaved.HardExcludes, "horror") {
		t.Fatalf("global preferences did not persist device/language/hard exclude: %+v", globalSaved)
	}
	if slices.Contains(globalSaved.Likes, "online co-op") {
		t.Fatalf("scene rule leaked into global preferences: %+v", globalSaved)
	}

	colSaved, err := a.collectionStore().read(owner, ref)
	requireStoreOK(t, err)
	if !slices.Contains(colSaved.Preferences.Likes, "online co-op") {
		t.Fatalf("scene rule did not persist on collection: %+v", colSaved.Preferences)
	}

	// Verify effective summary displays global hard exclude as inherited (cannot relax)
	rawAfter, _ := json.Marshal(prefsView)
	contains(t, string(rawAfter), "来自全局（不可放宽）")

	// Mobile / compact degrades cleanly to stack
	mobileNav := wire.UIParams{
		Contribution: extensionID, Size: wire.SizeCompact, Placement: wire.PlacementNavPage, UIVersion: 12, Platform: wire.PlatformIos, Locale: "en-US",
		State: ext.EncodeState(pageState{Collections: true, CollectionView: colViewPrefs, CollectionID: "friday-prefs"}),
	}
	mobilePrefs := viewAnswer(t, host, mobileNav)
	requireStoreOK(t, checkDSLVersion(mobilePrefs, 12))
	if mobilePrefs.Layout != "" {
		t.Fatalf("mobile preferences should degrade to stack, got %q", mobilePrefs.Layout)
	}

	decodeViewState := func(v wire.View) pageState {
		t.Helper()
		var st pageState
		req := &ext.UIRequest{UIParams: wire.UIParams{State: v.State}}
		if err := req.DecodeState(&st); err != nil {
			t.Fatalf("DecodeState(%q): %v", v.State, err)
		}
		return st
	}

	// Regression test: col-open-prefs-<id> must not be shadowed by col-open-<id>.
	// Entry 1: From the My Collections list card row action.
	listNav := wire.UIParams{
		Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 15, Platform: wire.PlatformWeb, Locale: "zh-Hans-CN",
		State: ext.EncodeState(pageState{Collections: true, CollectionView: colViewList}),
	}
	listView := viewAnswer(t, host, listNav)
	cardRow := findComponentByKey(listView, "collection-card-friday-prefs")
	if cardRow == nil {
		t.Fatalf("expected collection-card-friday-prefs on collections list view")
	}
	prefsActionID := collectionOpenPrefsPrefix + "friday-prefs"
	foundCardAction := false
	for _, ra := range cardRow.Actions {
		if ra.Action.ID == prefsActionID {
			foundCardAction = true
			break
		}
	}
	if !foundCardAction {
		t.Fatalf("expected card row action %q on collection-card-friday-prefs, got %+v", prefsActionID, cardRow.Actions)
	}
	fromCard := act(t, host, listNav, listView, prefsActionID, nil)
	fromCardState := decodeViewState(fromCard)
	if !fromCardState.Collections || fromCardState.CollectionView != colViewPrefs || fromCardState.CollectionID != "friday-prefs" {
		t.Fatalf("col-open-prefs from list card landed on wrong state: %+v", fromCardState)
	}
	if findSectionByKey(fromCard, "prefs-scene-rules") == nil {
		t.Fatalf("col-open-prefs from list card missing prefs-scene-rules section")
	}

	// Entry 2: From the standalone Preferences Profile page collection picker.
	standalonePrefsNav := wire.UIParams{
		Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 15, Platform: wire.PlatformWeb, Locale: "zh-Hans-CN",
		State: ext.EncodeState(pageState{Collections: true, CollectionView: colViewPrefs}),
	}
	standalonePrefs := viewAnswer(t, host, standalonePrefsNav)
	pickerRow := findComponentByKey(standalonePrefs, "prefs-pick-col-friday-prefs")
	if pickerRow == nil || pickerRow.Action == nil || pickerRow.Action.ID != prefsActionID {
		t.Fatalf("expected prefs-pick-col-friday-prefs row with action %q, got %+v", prefsActionID, pickerRow)
	}
	fromPicker := act(t, host, standalonePrefsNav, standalonePrefs, prefsActionID, nil)
	fromPickerState := decodeViewState(fromPicker)
	if !fromPickerState.Collections || fromPickerState.CollectionView != colViewPrefs || fromPickerState.CollectionID != "friday-prefs" {
		t.Fatalf("col-open-prefs from prefs picker landed on wrong state: %+v", fromPickerState)
	}
	if findSectionByKey(fromPicker, "prefs-scene-rules") == nil {
		t.Fatalf("col-open-prefs from prefs picker missing prefs-scene-rules section")
	}

	// Ensure regular col-open-<id> still opens collection detail view.
	detailView := detailActionView(t, a, listNav, listView, collectionOpenPrefix+"friday-prefs", nil)
	detailState := decodeViewState(detailView)
	if !detailState.Collections || detailState.CollectionView != colViewDetail || detailState.CollectionID != "friday-prefs" {
		t.Fatalf("col-open-<id> did not open detail view: %+v", detailState)
	}
}

func TestCollectionRenderPreviewFixtures(t *testing.T) {
	outDir := os.Getenv("STEAM_PR4_PREVIEW_DIR")
	peers := []string{syntheticFriendID(0), syntheticFriendID(1)}
	client := newFriendsClient(t, "secret", func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case friendListPath:
			sendFriendList(t, w, req, peers)
		case ownedPath:
			switch req.URL.Query().Get("steamid") {
			case fixtureID, peers[0]:
				sendFriendGames(w, []game{
					{AppID: 548430, Name: "Deep Rock Galactic", PlaytimeForever: 2480},
					{AppID: 1426210, Name: "It Takes Two", PlaytimeForever: 920},
					{AppID: 1966720, Name: "Lethal Company", PlaytimeForever: 180},
					{AppID: 728880, Name: "Overcooked! 2", PlaytimeForever: 640},
				})
			case peers[1]:
				fmt.Fprint(w, `{"response":{}}`)
			}
		case storeBrowsePath:
			var input struct {
				Context struct {
					Language string `json:"language"`
				} `json:"context"`
			}
			_ = json.Unmarshal([]byte(req.URL.Query().Get("input_json")), &input)
			lang := input.Context.Language
			if lang == "" {
				lang = "schinese"
			}
			ids := readCategoryBatch(t, req, "CN", lang)
			sendFriendCategories(w, ids, map[uint32][]int{
				548430:  {38}, // Online Co-op
				1426210: {38}, // Online Co-op
				728880:  {38}, // Online Co-op
				1966720: {38}, // Online Co-op (horror -> rejected)
				1145360: {2},  // Single-player
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	dir := t.TempDir()
	addedAt := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	now := time.Date(2026, 12, 12, 18, 0, 0, 0, time.UTC)
	requireStoreOK(t, NewPriceHistoryStore(dir).Observe(fixtureID, "CN", addedAt.Add(-24*time.Hour), map[uint32]PriceQuote{
		548430:  {Currency: "CNY", Final: 9000, DiscountPercent: 0},
		1426210: {Currency: "CNY", Final: 19800, DiscountPercent: 0},
	}))
	requireStoreOK(t, NewWishlistTargetStore(dir).Set(fixtureID, WishlistTarget{
		AppID: 548430, Currency: "CNY", MaxUnits: 3500, Watched: true, UpdatedAt: addedAt,
	}))
	requireStoreOK(t, NewWishlistTargetStore(dir).Set(fixtureID, WishlistTarget{
		AppID: 1426210, Currency: "CNY", MaxUnits: 5000, Watched: true, UpdatedAt: addedAt,
	}))

	a := &app{}
	_ = startCacheHost(t, a, client, "secret", dir, fmt.Sprintf(`{"steam_id":%q,"country_code":"CN","friends_radar_enabled":true}`, fixtureID), func() time.Time { return now })

	for _, g := range []struct {
		id     uint32
		name   string
		final  uint32
		disc   int
		fmtP   string
		genres []string
	}{
		{548430, "Deep Rock Galactic", 2970, 67, "¥ 29.70", []string{"Co-op", "Action"}},
		{1426210, "It Takes Two", 5940, 70, "¥ 59.40", []string{"Co-op", "Adventure"}},
		{728880, "Overcooked! 2", 2450, 75, "¥ 24.50", []string{"Co-op", "Casual"}},
		{1145360, "Hades", 4600, 50, "¥ 46.00", []string{"Action", "Roguelike"}},
		{1966720, "Lethal Company", 4200, 0, "¥ 42.00", []string{"Horror", "Co-op"}},
	} {
		key := "CN/schinese/" + appIDText(g.id)
		detailCopy := richStoreDetail{
			publicStoreGameDetail: publicStoreGameDetail{
				AppID: g.id, Name: g.name,
				Price: &storePrice{Currency: "CNY", Final: g.final, DiscountPercent: g.disc, FinalFormatted: g.fmtP},
			},
			Genres: g.genres,
		}
		a.publicStore.richDetails.Read(t.Context(), key, publicStoreDetailTTL, false, func(_ context.Context) (*richStoreDetail, problem) {
			return &detailCopy, ""
		})
	}

	owner, refCoop := collectionRef(t, fixtureID, "friday-trio")
	profRef, _ := collectionProfileTarget(owner)
	for i, change := range []collection.RuleChange{
		{Rule: collection.Like, Tag: "pc"},
		{Rule: collection.Like, Tag: "steam deck"},
		{Rule: collection.Like, Tag: "chinese"},
		{Rule: collection.Like, Tag: "co-op"},
		{Rule: collection.Like, Tag: "puzzle"},
		{Rule: collection.Avoid, Tag: "heavy grind"},
		{Rule: collection.Exclude, Tag: "horror"},
		{Rule: collection.Exclude, Tag: "forced pvp"},
	} {
		_, _, err := a.collectionStore().applyGlobal(owner, profRef, workspace.Edit[collection.RuleChange]{
			ExpectedRevision: workspace.Revision(i),
			RequestID:        fmt.Sprintf("gp-%d", i),
			Operation:        change,
		}, collectionOwner)
		requireStoreOK(t, err)
	}

	_, _, err := a.collectionStore().apply(owner, refCoop, workspace.Edit[[]collection.Operation]{
		RequestID: "seed-trio",
		Operation: []collection.Operation{
			{Kind: collection.Create, Name: "三人周五联机", Scenario: collection.Coop, Players: 3, Members: peers},
			{Kind: collection.UpdatePreferences, Change: collection.RuleChange{Rule: collection.Like, Tag: "online co-op"}},
			{Kind: collection.UpdatePreferences, Change: collection.RuleChange{Rule: collection.Like, Tag: "relaxed"}},
			{Kind: collection.UpdatePreferences, Change: collection.RuleChange{Rule: collection.Like, Tag: "short session"}},
			{Kind: collection.Add, AppID: 548430, Reason: "三人矮人挖矿节奏明快，一局 30 分钟"},
			{Kind: collection.Add, AppID: 1426210, Reason: "AI: 创意双人合作天花板，适合轻松周末"},
			{Kind: collection.Add, AppID: 728880, Reason: "轻松搞笑，随时开一局"},
			{Kind: collection.Add, AppID: 1966720, Reason: "联机热度高"},
			{Kind: collection.Move, AppID: 548430, State: collection.Shortlisted},
			{Kind: collection.Move, AppID: 728880, State: collection.Played},
			{Kind: collection.Reject, AppID: 1966720, Reason: "包含惊悚恐怖元素，不符合周五轻松氛围"},
		},
	}, collectionOwner)
	requireStoreOK(t, err)
	note := "老王只玩侦察兵，下次直接选工程师配搭"
	locked := true
	_, _, err = a.collectionStore().annotate(owner, refCoop, workspace.Edit[collection.PersonalEdit]{
		ExpectedRevision: 1, RequestID: "trio-note",
		Operation: collection.PersonalEdit{AppID: 548430, Note: &note, Locked: &locked},
	})
	requireStoreOK(t, err)

	_, refDeck := collectionRef(t, fixtureID, "deck-commute")
	_, _, err = a.collectionStore().apply(owner, refDeck, workspace.Edit[[]collection.Operation]{
		RequestID: "seed-deck",
		Operation: []collection.Operation{
			{Kind: collection.Create, Name: "Steam Deck 通勤短局", Scenario: collection.Deck, Players: 1},
			{Kind: collection.UpdatePreferences, Change: collection.RuleChange{Rule: collection.Like, Tag: "steam deck"}},
			{Kind: collection.Add, AppID: 1145360, Reason: "一局 20 分钟，随时休眠"},
			{Kind: collection.Move, AppID: 1145360, State: collection.Shortlisted},
		},
	}, collectionOwner)
	requireStoreOK(t, err)

	_, refSale := collectionRef(t, fixtureID, "winter-sale")
	_, _, err = a.collectionStore().apply(owner, refSale, workspace.Edit[[]collection.Operation]{
		RequestID: "seed-sale",
		Operation: []collection.Operation{
			{Kind: collection.Create, Name: "冬促购买决策", Scenario: collection.Sale, Players: 1},
			{Kind: collection.UpdatePreferences, Change: collection.RuleChange{Rule: collection.Like, Tag: "budget friendly"}},
			{Kind: collection.Add, AppID: 548430, Reason: "低于 35 元直接入"},
		},
	}, collectionOwner)
	requireStoreOK(t, err)

	_, refArch := collectionRef(t, fixtureID, "old-backlog")
	_, _, err = a.collectionStore().apply(owner, refArch, workspace.Edit[[]collection.Operation]{
		RequestID: "seed-arch",
		Operation: []collection.Operation{
			{Kind: collection.Create, Name: "秋季吃灰清理（已完成）", Scenario: collection.Custom, Players: 1},
			{Kind: collection.Archive},
		},
	}, collectionOwner)
	requireStoreOK(t, err)

	views := map[string]wire.View{
		"list_desktop.json": collectionRenderView(t, a, wire.UIParams{
			Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 15, Platform: wire.PlatformWeb, Locale: "zh-Hans-CN",
			State: ext.EncodeState(pageState{Collections: true, CollectionView: colViewList}),
		}),
		"detail_coop_desktop.json": collectionRenderView(t, a, wire.UIParams{
			Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 15, Platform: wire.PlatformWeb, Locale: "zh-Hans-CN",
			State: ext.EncodeState(pageState{Collections: true, CollectionView: colViewDetail, CollectionID: "friday-trio", CollectionState: colStateAll}),
		}),
		"detail_coop_mobile.json": collectionRenderView(t, a, wire.UIParams{
			Contribution: extensionID, Size: wire.SizeCompact, Placement: wire.PlacementNavPage, UIVersion: 15, Platform: wire.PlatformIos, Locale: "zh-Hans-CN",
			State: ext.EncodeState(pageState{Collections: true, CollectionView: colViewDetail, CollectionID: "friday-trio", CollectionState: colStateAll}),
		}),
		"prefs_desktop.json": collectionRenderView(t, a, wire.UIParams{
			Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 15, Platform: wire.PlatformWeb, Locale: "zh-Hans-CN",
			State: ext.EncodeState(pageState{Collections: true, CollectionView: colViewPrefs, CollectionID: "friday-trio"}),
		}),
		"prefs_mobile.json": collectionRenderView(t, a, wire.UIParams{
			Contribution: extensionID, Size: wire.SizeCompact, Placement: wire.PlacementNavPage, UIVersion: 15, Platform: wire.PlatformIos, Locale: "zh-Hans-CN",
			State: ext.EncodeState(pageState{Collections: true, CollectionView: colViewPrefs, CollectionID: "friday-trio"}),
		}),
	}
	for name, v := range views {
		requireStoreOK(t, checkDSLVersion(v, 15))
		assertNoPlayIconInView(t, name, &v)
		assertNoDevJargonInView(t, name, v)
		if outDir != "" {
			requireStoreOK(t, os.MkdirAll(outDir, 0o755))
			raw, err := json.MarshalIndent(v, "", "  ")
			requireStoreOK(t, err)
			requireStoreOK(t, os.WriteFile(filepath.Join(outDir, name), raw, 0o644))
		}
	}
}
