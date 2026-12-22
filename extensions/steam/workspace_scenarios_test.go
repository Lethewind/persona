package main

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/collection"
	"github.com/nwverse/persona-extensions/extensions/steam/internal/workspace"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func scenarioCollection(t *testing.T, application *app, scenario collection.Scenario) (workspace.ObjectRef, wire.ConversationIntent) {
	t.Helper()
	owner, target := collectionRef(t, fixtureID, "plan")
	_, _, err := application.collections.apply(owner, target, workspace.Edit[[]collection.Operation]{RequestID: "create", Operation: []collection.Operation{
		{Kind: collection.Create, Name: "Plan", Scenario: scenario, Players: 1},
		{Kind: collection.Add, AppID: 42}, {Kind: collection.Add, AppID: 43}, {Kind: collection.Add, AppID: 44},
		{Kind: collection.Reject, AppID: 44, Reason: "not for me"},
	}}, collectionOwner)
	requireStoreOK(t, err)
	intent, err := application.refs.issue(target, "summary", application.clock())
	requireStoreOK(t, err)
	return target, intent
}

func TestWorkspaceExpiredVanity(t *testing.T) {
	for _, operation := range []string{"read", "describe", "budget", "offline-budget"} {
		t.Run(operation, func(t *testing.T) {
			fake := newFakeSteam(t, time.Second)
			now, advance := syntheticClock()
			application := &app{}
			startCacheHost(t, application, fake.http, fake.key, t.TempDir(), fmt.Sprintf(`{"steam_id":%q,"country_code":"US"}`, fixtureVanity), now)
			application.initWorkspace()
			target, intent := scenarioCollection(t, application, collection.Sale)
			intent.ContextRef = ""
			_, _, err := application.collectionCaller(t.Context(), false)
			requireStoreOK(t, err)
			advance(vanityTTL + time.Minute)
			switch operation {
			case "read":
				workspaceProjectionFor(t, application, intent)
			case "describe":
				request := wire.WorkspaceApplyRequest{Scope: intent.Scope, ObjectRef: intent.ObjectRef, BaseRevision: 1,
					RequestID: "vanity", Operations: []wire.WorkspaceChange{{Op: "add_entry", EntryID: "game_45", Text: "Puzzle"}}, ApprovalSummary: "Add game"}
				_, err := workspaceRPC(t, application, "actions.describe", request)
				requireStoreOK(t, err)
			case "budget", "offline-budget":
				if operation == "offline-budget" {
					fake.reply(vanityPath, http.StatusServiceUnavailable, "offline")
				}
				nav := dslNav(15, "en")
				nav.State = ext.EncodeState(pageState{Collections: true, CollectionView: colViewDetail, CollectionID: "plan", SaleCurrency: "USD"})
				nav.Action, nav.Values = collectionBudgetAction, map[string]string{saleBudgetField: "9.00"}
				_, err := application.action(t.Context(), &ext.UIRequest{UIParams: nav})
				if operation == "offline-budget" {
					if failure, ok := err.(*ext.Error); !ok || failure.Code != "unavailable" {
						t.Fatalf("expected unavailable, got %v", err)
					}
				} else {
					requireStoreOK(t, err)
					list, err := application.collections.read(target.Scope(), target)
					requireStoreOK(t, err)
					if list.Budget.Units != 900 || list.Budget.Currency != "USD" {
						t.Fatalf("budget not persisted: %+v", list.Budget)
					}
				}
			}
			if calls := fake.hit(vanityPath); calls != 2 {
				t.Fatalf("expected initial lookup and one refresh, got %d", calls)
			}
		})
	}
}

func TestWorkspacePurchaseUsesMarketPlan(t *testing.T) {
	application := workspaceFixture(t, t.TempDir(), fixtureID)
	target, intent := scenarioCollection(t, application, collection.Sale)
	price := func(id, units uint32, discount int) wishItem {
		return wishItem{AppID: id, PriceChecked: true, Price: &storePrice{Currency: "USD", Final: units, DiscountPercent: discount}}
	}
	wishes := &wishList{Items: []wishItem{price(42, 800, 80), price(43, 600, 10), price(44, 10, 95), price(99, 20, 99)}}
	application.wishes.Read(t.Context(), fixtureID+"/US/english", wishlistTTL, false, func(context.Context) (*wishList, problem) { return wishes, "" })
	goal := WishlistTarget{AppID: 43, Currency: "USD", MaxUnits: 650, UpdatedAt: time.Now()}
	requireStoreOK(t, application.stores.targets.Set(fixtureID, goal))
	nav := dslNav(14, "en")
	nav.State = ext.EncodeState(pageState{Collections: true, CollectionID: "plan", CollectionView: colViewDetail, CollectionState: colStateAll})
	view := collectionRenderView(t, application, nav)
	if !hasAction(view, collectionBudgetAction) {
		t.Fatal("missing local budget action")
	}
	guideActResult(t, application, nav, view, collectionBudgetAction, map[string]string{saleBudgetField: "9.00"})
	list, err := application.collections.read(target.Scope(), target)
	requireStoreOK(t, err)
	if list.Budget.Units != 900 || list.Budget.Currency != "USD" || list.Revision != 2 {
		t.Fatalf("invalid persisted budget: %+v", list)
	}
	want := planSale(900, "USD", map[uint32]WishlistTarget{43: goal}, nil, time.Now(), reading[wishList]{Data: &wishList{Items: wishes.Items[:2]}})
	projection := workspaceProjectionFor(t, application, intent)
	contains(t, fmt.Sprint(projection.Entries), "sale_plan", fmt.Sprintf("total_minor=%d", want.Total), "game_43=600", "target_met=true")
	if want.Total != 600 || strings.Contains(fmt.Sprint(projection.Entries), "game_99") {
		t.Fatal("budget escaped active collection items")
	}
	goal.Watched = true
	requireStoreOK(t, application.stores.targets.Set(fixtureID, goal))
	application.wishes.Read(t.Context(), fixtureID+"/US/english", wishlistTTL, true, func(context.Context) (*wishList, problem) {
		return &wishList{Items: []wishItem{{AppID: 42, IsFree: true, PriceChecked: true}}}, ""
	})
	application.storeBrowse.Read(t.Context(), watchCacheKey(fixtureID, "US", "english", []uint32{43}), wishlistTTL, false, func(context.Context) (*map[uint32]storeBrowseItem, problem) {
		return &map[uint32]storeBrowseItem{43: {AppID: 43, BestPurchase: &storePurchaseOption{Final: "525"}}}, ""
	})
	contains(t, fmt.Sprint(workspaceProjectionFor(t, application, intent).Entries), "total_minor=525", "free=1", "game_43=525 target_met=true")
	application.config.CountryCode = "GB"
	if strings.Contains(fmt.Sprint(workspaceProjectionFor(t, application, intent).Entries), "total_minor=") {
		t.Fatal("carried a USD budget into GBP")
	}
	nav.Action, nav.State, nav.Values = collectionBudgetAction, view.State, map[string]string{saleBudgetField: "10.00"}
	if _, err := application.action(t.Context(), &ext.UIRequest{UIParams: nav}); err == nil || !strings.Contains(err.Error(), english.sale.changed) {
		t.Fatalf("expected currency mismatch after switching to GBP, got %v", err)
	}
}

func TestWorkspacePinnedRouteRequiresSteamEvidence(t *testing.T) {
	application := workspaceFixture(t, t.TempDir(), fixtureID)
	owner, _ := workspace.AccountScope(fixtureID)
	target := createGuideFixture(t, application.guides, owner)
	intent, err := application.refs.issue(target, "summary", application.clock())
	requireStoreOK(t, err)
	pins := []string{"locked", "done", "secret", "missing"}
	requireStoreOK(t, application.backlog.Set(fixtureID, 42, BacklogEntry{PinnedAchievements: pins, Note: "private route"}))
	checkCached(t, "profile", application.account(t.Context(), profileTTL, false))
	before := fmt.Sprint(workspaceProjectionFor(t, application, intent).Entries)
	contains(t, before, "achievement_route", "unknown")
	application.hunter.Read(t.Context(), fixtureID+"/42", achievementsTTL, false, func(context.Context) (*legacyAchievements, problem) {
		return &legacyAchievements{Success: true, Achievements: []legacyAchievement{{ID: "locked", Achieved: new(0)}, {ID: "done", Achieved: new(1)}, {ID: "secret", Achieved: new(0)}}}, ""
	})
	application.publicData.schemas.Read(t.Context(), "42/english", profileTTL, false, func(context.Context) (*achievementSchema, problem) {
		return &achievementSchema{Definitions: map[string]achievementDefinition{"locked": {Name: "Explore"}, "secret": {Name: "Unseen spoiler", Hidden: true}}}, ""
	})
	got := fmt.Sprint(workspaceProjectionFor(t, application, intent).Entries)
	contains(t, got, "unlocked=1/3", "active=2", "unknown=1", "Explore")
	if strings.Contains(got, "Unseen spoiler") || strings.Contains(got, "private route") || strings.Contains(got, "secret") {
		t.Fatal("leaked locked or private data", got)
	}
	entry, _, err := application.backlog.Get(fixtureID, 42)
	if err != nil || !reflect.DeepEqual(entry.PinnedAchievements, pins) {
		t.Fatal("projection modified pins", entry, err)
	}
}

func TestWorkspaceBacklogUsesTonightAndScopedRecap(t *testing.T) {
	application := workspaceFixture(t, t.TempDir(), fixtureID)
	current := time.Date(2026, 6, 19, 10, 0, 0, 0, time.UTC)
	application.now = func() time.Time { return current }
	_, intent := scenarioCollection(t, application, collection.Backlog)
	checkCached(t, "profile", application.account(t.Context(), profileTTL, false))
	owned := &gameList{Games: []game{{AppID: 42, Name: "Alpha", PlaytimeForever: 95}, {AppID: 43, Name: "Beta", PlaytimeForever: 60}, {AppID: 44, Name: "Rejected game"}, {AppID: 99, Name: "Unrelated"}}}
	application.library.Read(t.Context(), fixtureID, libraryTTL, false, func(context.Context) (*gameList, problem) { return owned, "" })
	marks := map[uint32]BacklogEntry{42: {Rating: 5, Tags: []string{"puzzle"}, Note: "Hidden memo"}, 43: {Rating: 2}, 99: {Rating: 5}}
	for id, mark := range marks {
		requireStoreOK(t, application.backlog.Set(fixtureID, id, mark))
	}
	prior := recapSnapshot{At: current.Add(-48 * time.Hour), Minutes: map[uint32]uint32{42: 60, 43: 50, 99: 10}}
	_, err := application.stores.playtime.observeRecap(fixtureID, prior)
	requireStoreOK(t, err)
	if strings.Contains(fmt.Sprint(workspaceProjectionFor(t, application, intent).Entries), "playtime_minutes=") {
		t.Fatal("fabricated a comparison from one observation")
	}
	_, err = application.stores.playtime.observeRecap(fixtureID, recapSnapshot{At: current, Minutes: map[uint32]uint32{42: 95, 43: 60, 99: 600}})
	requireStoreOK(t, err)
	pool := newTonightPool(backlogGames(owned, reading[gameList]{}, marks), marks)
	pool.games = pool.games[:2]
	want, _, _, _ := pool.batchPicks(tonightBudget2h, tonightMoodBacklog, 0, &english.backlog)
	got := fmt.Sprint(workspaceProjectionFor(t, application, intent).Entries)
	contains(t, got, "tonight", fmt.Sprintf("first=game_%d", want[0].AppID), "playtime_minutes=45", "compared_games=2")
	if strings.Contains(got, "Hidden memo") || strings.Contains(got, "Unrelated") || strings.Contains(got, "game_99") {
		t.Fatal("out-of-scope play data", got)
	}
}

func TestE41E43ScenarioEntriesAndFourTabUnification(t *testing.T) {
	now := time.Date(2026, 6, 19, 10, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	fake := newFakeSteam(t, time.Second)
	application := &app{}
	host := startCacheHost(t, application, fake.http, fake.key, dir, fmt.Sprintf(`{"steam_id":%q,"country_code":"US"}`, fixtureID), func() time.Time { return now })

	// Seed a Sale collection (with budget), a Backlog collection, a Living Guide, and pinned achievements.
	owner, saleRef := collectionRef(t, fixtureID, "summer_sale")
	_, _, err := application.collections.apply(owner, saleRef, workspace.Edit[[]collection.Operation]{RequestID: "sale-seed", Operation: []collection.Operation{
		{Kind: collection.Create, Name: "Summer Sale Plan", Scenario: collection.Sale, Players: 1},
		{Kind: collection.Add, AppID: firstApp},
		{Kind: collection.SetBudget, Budget: collection.Budget{Currency: "USD", Units: 1000}},
	}}, collectionOwner)
	requireStoreOK(t, err)

	_, backlogRef := collectionRef(t, fixtureID, "backlog_plan")
	_, _, err = application.collections.apply(owner, backlogRef, workspace.Edit[[]collection.Operation]{RequestID: "backlog-seed", Operation: []collection.Operation{
		{Kind: collection.Create, Name: "June Backlog Clear", Scenario: collection.Backlog, Players: 1},
		{Kind: collection.Add, AppID: firstApp},
		{Kind: collection.Add, AppID: secondApp},
	}}, collectionOwner)
	requireStoreOK(t, err)

	requireStoreOK(t, application.backlog.Set(fixtureID, firstApp, BacklogEntry{
		Status:             BacklogPlaying,
		Rating:             5,
		PinnedAchievements: []string{"ach_open", "ach_secret"},
	}))
	seedRichGuide(t, application, firstApp)

	// Seed cached Steam achievement progress + schema (with a hidden achievement that must not leak).
	application.hunter.Read(t.Context(), fixtureID+"/"+appIDText(firstApp), achievementsTTL, false, func(context.Context) (*legacyAchievements, problem) {
		return &legacyAchievements{Success: true, Achievements: []legacyAchievement{
			{ID: "ach_open", Achieved: new(0)},
			{ID: "ach_done", Achieved: new(1)},
			{ID: "ach_secret", Achieved: new(0)},
		}}, ""
	})
	application.publicData.schemas.Read(t.Context(), appIDText(firstApp)+"/english", profileTTL, false, func(context.Context) (*achievementSchema, problem) {
		return &achievementSchema{Definitions: map[string]achievementDefinition{
			"ach_open":   {Name: "Boss Rush", Description: "Defeat all bosses"},
			"ach_secret": {Name: "Secret Ending", Hidden: true},
		}}, ""
	})

	countActionID := func(v wire.View, actionID string) int {
		n := 0
		for _, s := range v.Sections {
			if s.Link != nil && s.Link.Action.ID == actionID {
				n++
			}
			for _, item := range s.Items {
				if item.Action != nil && item.Action.ID == actionID {
					n++
				}
			}
		}
		return n
	}

	for _, locale := range []string{"en-US", "zh-Hans"} {
		for _, version := range []int{12, 15} {
			nav := dslNav(version, locale)

			// 1. Today tab: 4 tabs preserved, unified workspace entries, no duplicate tonight/collections actions.
			today := viewAnswer(t, host, nav)
			requireStoreOK(t, checkDSLVersion(today, version))
			if today.Tabs == nil || len(today.Tabs.Items) != 4 {
				t.Fatalf("%s v%d today broke 4-tab nav: %+v", locale, version, today.Tabs)
			}
			if findComponentByKey(today, "today-entry-collections") == nil || findComponentByKey(today, "today-entry-guides") == nil {
				t.Fatalf("%s v%d today missing unified collection/guide entries", locale, version)
			}
			if got := countActionID(today, collectionsAction); got != 1 {
				t.Fatalf("%s v%d today duplicated collectionsAction: %d", locale, version, got)
			}
			if got := countActionID(today, tonightAction); got != 1 {
				t.Fatalf("%s v%d today duplicated tonightAction: %d", locale, version, got)
			}

			// 2. Library tab: zero duplicate shortcuts, Backlog Clearing + Achievement Route entries mounted cleanly.
			lib := act(t, host, nav, today, tabAction, map[string]string{tabField: tabLibrary})
			requireStoreOK(t, checkDSLVersion(lib, version))
			if lib.Tabs == nil || len(lib.Tabs.Items) != 4 {
				t.Fatalf("%s v%d library broke 4-tab nav", locale, version)
			}
			for _, unique := range []string{collectionsAction, collectionPrefsAction, guideHubAction, topicsAction, recapAction, tonightAction, storageAction, collectionOpenPrefix + "backlog_plan"} {
				if got := countActionID(lib, unique); got != 1 {
					t.Fatalf("%s v%d library action %q count = %d, want 1", locale, version, unique, got)
				}
			}
			if findComponentByKey(lib, "library-entry-backlog-plan") == nil || findComponentByKey(lib, "library-entry-achievement-route") == nil {
				t.Fatalf("%s v%d library missing E41 backlog/achievement route entries", locale, version)
			}

			// 3. Wishlist tab: E41 Sale Purchase List mounted without breaking 4 tabs or adding duplicate keys.
			wish := act(t, host, nav, today, tabAction, map[string]string{tabField: tabWishlist})
			requireStoreOK(t, checkDSLVersion(wish, version))
			saleEntry := findComponentByKey(wish, "wishlist-sale-collection-entry")
			if saleEntry == nil || saleEntry.Action == nil || saleEntry.Action.ID != collectionOpenPrefix+"summer_sale" {
				t.Fatalf("%s v%d wishlist missing active Sale Purchase List entry: %+v", locale, version, saleEntry)
			}

			// 4. Discover tab: Collections & Living Guides workspace entries mounted cleanly.
			disc := act(t, host, nav, today, tabAction, map[string]string{tabField: tabStore})
			requireStoreOK(t, checkDSLVersion(disc, version))
			if findComponentByKey(disc, "store-entry-collections") == nil || findComponentByKey(disc, "store-entry-guides") == nil {
				t.Fatalf("%s v%d discover missing Collections/Guides workspace entries", locale, version)
			}
		}
	}

	// 5. E41 Collection detail views: Sale budget picks + Backlog Tonight/Recap card.
	nav := dslNav(15, "en-US")
	home := viewAnswer(t, host, nav)
	saleView := detailActionView(t, application, nav, home, collectionOpenPrefix+"summer_sale", nil)
	requireStoreOK(t, checkDSLVersion(saleView, 15))
	saleSec := findSectionByKey(saleView, "col-sale-budget")
	if saleSec == nil || saleSec.Pane != "" || findComponentByKey(saleView, "col-sale-stats") == nil {
		t.Fatalf("sale collection detail missing main-pane budget stat grid: %+v", saleSec)
	}

	backlogView := detailActionView(t, application, nav, home, collectionOpenPrefix+"backlog_plan", nil)
	requireStoreOK(t, checkDSLVersion(backlogView, 15))
	backlogSec := findSectionByKey(backlogView, "col-backlog-plan")
	if backlogSec == nil || backlogSec.Pane != "" || findComponentByKey(backlogView, "col-backlog-open-tonight") == nil || findComponentByKey(backlogView, "col-backlog-open-recap") == nil {
		t.Fatalf("backlog collection detail missing main-pane Tonight/Recap card: %+v", backlogSec)
	}

	// 6. E41 Guide detail view: Achievement route renders real Steam progress and hides locked secret name.
	guideView := detailActionView(t, application, nav, home, guideOpenPrefix+appIDText(firstApp), nil)
	requireStoreOK(t, checkDSLVersion(guideView, 15))
	achSec := findSectionByKey(guideView, "guide-achievement-route")
	if achSec == nil || findComponentByKey(guideView, "guide-ach-route-progress") == nil {
		t.Fatalf("living guide detail missing E41 achievement route progress: %+v", achSec)
	}
	rawGuide := fmt.Sprint(achSec)
	contains(t, rawGuide, "Boss Rush", "1 / 3")
	assertHidden(t, rawGuide, "Secret Ending")
}
