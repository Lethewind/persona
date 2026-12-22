package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/collection"
	"github.com/nwverse/persona-extensions/extensions/steam/internal/workspace"
)

func TestCollectionEvaluation(t *testing.T) {
	owned := &gameList{Games: []game{{AppID: 42, PlaytimeForever: 600}}}
	prefs := collection.Preferences{Likes: []string{"puzzle"}, Avoid: []string{"grind"}, HardExcludes: []string{"horror"}}
	for _, test := range []struct {
		library *gameList
		want    collectionEvidence
	}{
		{nil, unknownEvidence}, {&gameList{Truncated: true}, unknownEvidence}, {&gameList{}, rejectedEvidence}, {owned, confirmedEvidence},
	} {
		summary := summarizeGame(42, "Game", test.library, nil, nil, nil)
		backlog := BacklogEntry{Rating: 1, Tags: []string{"Puzzle", "grind"}, Note: "private"}
		got := evaluateCandidate(summary, collection.CandidateItem{}, backlog, nil, prefs)
		if got.Ownership != test.want || got.Excluded || len(got.Matches) != 1 || len(got.Warnings) == 0 || !reflect.DeepEqual(got, evaluateCandidate(summary, collection.CandidateItem{}, backlog, nil, prefs)) {
			t.Fatal(got)
		}
		if !evaluateCandidate(summary, collection.CandidateItem{}, backlog, []string{"HORROR"}, prefs).Excluded {
			t.Fatal("missed hard rule")
		}
		if !evaluateCandidate(summary, collection.CandidateItem{State: collection.Rejected, RejectionReason: "no"}, backlog, nil, prefs).Excluded {
			t.Fatal("missed rejection")
		}
	}
}

func TestCollectionCoopEvidence(t *testing.T) {
	for _, test := range []struct {
		ids  []uint32
		want collectionEvidence
	}{
		{nil, unknownEvidence}, {[]uint32{9}, unknownEvidence}, {[]uint32{39, 48}, unknownEvidence}, {[]uint32{1, 36}, unknownEvidence}, {[]uint32{2}, rejectedEvidence}, {[]uint32{38}, confirmedEvidence},
	} {
		info := classifyPlayerCategories(test.ids)
		game := sharedGame{AppID: 1, Categories: info.categories, CoopSupport: info.status}
		if got := onlineCoopEvidence(game); got != test.want {
			t.Fatalf("%v: %s", test.ids, got)
		}
	}
	if (verifiedCapacity{}).supports(3) != unknownEvidence || (verifiedCapacity{Min: 2, Max: 4}).supports(3) != confirmedEvidence || (verifiedCapacity{Min: 1, Max: 2}).supports(3) != rejectedEvidence {
		t.Fatal("player capacity inferred incorrectly")
	}
	partial := &gameList{Truncated: true, Games: []game{{AppID: 1}}}
	if result, count := groupOwnership(2, 3, []*gameList{partial, nil, partial}); result != unknownEvidence || count != 0 {
		t.Fatal(result, count)
	}
	if result, count := groupOwnership(1, 3, []*gameList{partial, nil, &gameList{}}); result != rejectedEvidence || count != 1 {
		t.Fatal(result, count)
	}
}

func TestCollectionGroupCoverage(t *testing.T) {
	peers := []string{syntheticFriendID(0), syntheticFriendID(1), syntheticFriendID(2), syntheticFriendID(3)}
	var calls atomic.Int32
	var truncated atomic.Bool
	client := newFriendsClient(t, "secret", func(w http.ResponseWriter, req *http.Request) {
		calls.Add(1)
		switch req.URL.Path {
		case friendListPath:
			sendFriendList(t, w, req, peers[:3])
		case ownedPath:
			if truncated.Load() && req.URL.Query().Get("steamid") == peers[0] {
				fmt.Fprint(w, `{"response":{"game_count":3,"games":[{"appid":1}]}}`)
				return
			}
			switch req.URL.Query().Get("steamid") {
			case fixtureID, peers[0], peers[1]:
				sendFriendGames(w, []game{{AppID: 1, Name: peers[0]}, {AppID: 2}, {AppID: 3}})
			case peers[2]:
				fmt.Fprint(w, `{"response":{}}`)
			default:
				t.Error("queried an unverified friend")
			}
		case storeBrowsePath:
			ids := readCategoryBatch(t, req, "US", "english")
			sendFriendCategories(w, ids, map[uint32][]int{1: {38}, 2: {39}, 3: {2}})
		default:
			t.Errorf("unexpected path: %s", req.URL.Path)
		}
	})
	var data *steamData
	for _, radar := range []bool{false, true} {
		data = newSteamData(config{SteamID: fixtureID, CountryCode: "US", FriendsRadarEnabled: radar}, "secret", "", client, cacheEnv{disk: newCacheDisk("", config{}.cacheLimit()), now: time.Now})
		for size := 1; size <= 4; size++ {
			list := collection.Collection{Scenario: collection.Coop, Players: size + 1, Members: peers[:size]}
			page, err := data.collectionGroup(t.Context(), fixtureID, list, nil, listArgs{Limit: new(2)}, "english", map[uint32]verifiedCapacity{1: {Min: 1, Max: 5}})
			if !radar {
				if err == nil || calls.Load() != 0 || page != nil {
					t.Fatal("radar-off read")
				}
				continue
			}
			if err != nil {
				t.Fatal(err)
			}
			if page.SharedCount != 3 || page.Checked != 2 || page.NextOffset != 2 || page.IncludedFriends != min(size, 2) || page.SkippedFriends != max(0, size-2) || page.PrivateFriends != min(1, max(0, size-2)) {
				t.Fatal(page)
			}
			if page.Games[1].OnlineCoop != unknownEvidence || page.Games[1].PlayerCapacity != unknownEvidence {
				t.Fatal(page.Games)
			}
			if size <= 2 {
				if page.Games[0].Ownership != confirmedEvidence || page.Matched != 1 || page.Pending != 2 {
					t.Fatal(page)
				}
			} else if page.Games[0].Ownership != unknownEvidence || page.Games[0].Owners != 3 || page.Matched != 0 || page.Pending != 3 || !page.Partial {
				t.Fatal(page)
			}
			raw, err := json.Marshal(page)
			if err != nil || strings.Contains(string(raw), "7656") {
				t.Fatalf("leaked player data: %s", raw)
			}
		}
	}
	page, err := data.collectionGroup(t.Context(), fixtureID, collection.Collection{Scenario: collection.Coop, Players: 3, Members: peers[:2]}, []uint32{3}, listArgs{}, "english", nil)
	if err != nil || page.Total != 1 || page.Rejected != 1 || page.Pending != 0 {
		t.Fatal(page, err)
	}
	truncated.Store(true)
	tools := boundCollection(t)
	tools.data = data
	tools.sources.Friends = true
	edit := workspace.Edit[[]collection.Operation]{ExpectedRevision: 2, RequestID: "team", Operation: []collection.Operation{
		{Kind: collection.SetTeam, Players: 3, Members: peers[:2]}, {Kind: collection.Add, AppID: 2},
	}}
	if _, _, err := tools.store.apply(tools.target.Scope(), tools.target, edit, collectionOwner); err != nil {
		t.Fatal(err)
	}
	result, err := tools.Query(t.Context(), json.RawMessage(`{"kind":"coop","appids":[2]}`))
	if err != nil {
		t.Fatal(err)
	}
	coverage := result.Coverage
	if !coverage.Partial || !coverage.Truncated || coverage.SharedCount != 1 || coverage.Games[0].Ownership != unknownEvidence || coverage.Games[0].Owners != 2 || coverage.Matched != 0 {
		t.Fatal(coverage)
	}
	assertCollectionPrivacy(t, result)
}

func TestCollectionWatchBridge(t *testing.T) {
	fake := newFakeSteam(t, time.Second)
	store := newCollectionStore("")
	for _, id := range []string{fixtureID, ""} {
		data := fake.data("", id, "US", time.Now)
		_, ref := collectionRef(t, id, "sale")
		createCollection(t, store, ref, collection.Operation{Kind: collection.Add, AppID: 42})
		scope := id
		if id == "" {
			scope = publicTargetScope
		}
		watch := func(currency string, enabled bool) error {
			return store.setWatch(t.Context(), data, ref, 42, currency, enabled)
		}
		if err := store.setWatch(t.Context(), data, ref, 88, "USD", true); err == nil {
			t.Fatal("watched non-member")
		}
		if err := store.setWatch(t.Context(), fake.data("", fixtureID2, "US", time.Now), ref, 42, "USD", true); !errors.Is(err, workspace.ErrScope) {
			t.Fatal(err)
		}
		for range 2 {
			if err := watch("USD", true); err != nil {
				t.Fatal(err)
			}
		}
		saved, err := data.stores.targets.List(scope)
		if err != nil || len(saved) != 1 || !saved[42].Watched {
			t.Fatal(saved, err)
		}
		target := saved[42]
		summary := GameSummary{AppID: 42}
		if price := candidateOffer(summary, nil, target, PriceHistory{}, time.Now(), "US", true); !price.Watched || price.TargetMet || price.Price != nil {
			t.Fatal(price)
		}
		target.MaxUnits = 500
		if err := data.stores.targets.Set(scope, target); err != nil {
			t.Fatal(err)
		}
		if err := watch("EUR", true); err == nil {
			t.Fatal("currency silently changed")
		}
		if err := watch("", false); err != nil {
			t.Fatal(err)
		}
		current, ok, err := data.stores.targets.Get(scope, 42)
		if err != nil || !ok || current.Watched || current.MaxUnits != 500 {
			t.Fatal(current, err)
		}
		history := PriceHistory{ObservedLowestAt: time.Now(), ObservedLowestFinal: 100, Latest: PriceSample{PriceQuote: PriceQuote{Currency: "USD"}}}
		for _, currency := range []string{"USD", "EUR"} {
			price := candidateOffer(summary, &storePrice{Currency: currency, Final: 450}, target, history, time.Now(), "US", true)
			if price.CurrencyMismatch != (currency == "EUR") || price.TargetMet != (currency == "USD") || (price.RecordedLow != nil) != (currency == "USD") {
				t.Fatal(price)
			}
		}
	}
}

func TestCollectionWatchCacheKeyMatchesFilteredLocalWatches(t *testing.T) {
	t.Run("stale_wishlist_duplicate_keeps_watch_flag_and_hits_cache", func(t *testing.T) {
		now := time.Date(2026, 6, 19, 12, 0, 0, 0, time.UTC)
		fake := newFakeSteam(t, time.Second)
		fake.reply(storeBrowsePath, http.StatusOK, `{"response":{"store_items":[{"appid":43,"success":1,"name":"Watched Gem","best_purchase_option":{"final_price_in_cents":"525","formatted_final_price":"$5.25","discount_pct":50}}]}}`)
		data := fake.data(t.TempDir(), fixtureID, "US", func() time.Time { return now })

		// Seed a wishlist entry for AppID 42, then advance past wishlistTTL so it is stale.
		data.wishes.Read(t.Context(), fixtureID+"/US/english", wishlistTTL, false, func(context.Context) (*wishList, problem) {
			return &wishList{Items: []wishItem{{AppID: 42, Name: "Wishlisted", PriceChecked: true, Price: &storePrice{Currency: "USD", Final: 999}}}}, ""
		})
		now = now.Add(wishlistTTL + time.Minute)

		// Watch both the stale-wishlisted AppID 42 and the watch-only AppID 43.
		requireStoreOK(t, data.stores.targets.Set(fixtureID, WishlistTarget{AppID: 42, Currency: "USD", Watched: true, UpdatedAt: now}))
		requireStoreOK(t, data.stores.targets.Set(fixtureID, WishlistTarget{AppID: 43, Currency: "USD", MaxUnits: 600, Watched: true, UpdatedAt: now}))

		staleWishes := reading[wishList]{
			Data:  &wishList{Items: []wishItem{{AppID: 42, Name: "Wishlisted"}}},
			Stale: true,
		}
		watches := data.localWatches(t.Context(), fixtureID, "US", "english", reading[player]{}, staleWishes, false)
		if watches.Data == nil || len(watches.Data.Items) != 1 || watches.Data.Items[0].AppID != 43 {
			t.Fatalf("expected localWatches to filter wishlisted app 42 and cache [43], got %+v", watches)
		}
		// Because wishes was stale, AppID 42 still has Watched=true in storage.
		target42, ok, err := data.stores.targets.Get(fixtureID, 42)
		if err != nil || !ok || !target42.Watched {
			t.Fatalf("expected stale wishlist duplicate to remain watched in storage: %+v %v", target42, err)
		}

		list := collection.Collection{
			ID:       "sale",
			Scenario: collection.Sale,
			Items:    []collection.CandidateItem{{AppID: 43, State: collection.Candidate}},
		}
		snap, err := data.collectionSnapshot(fixtureID, "english", list, collection.GlobalPreferences{}, true)
		if err != nil {
			t.Fatal(err)
		}
		offer := snap.byID[43].Offer
		if offer == nil || offer.Price == nil || offer.Price.Final != 525 || !offer.TargetMet || !offer.Watched {
			t.Fatalf("expected collectionSnapshot to hit filtered watch cache for AppID 43, got %+v", offer)
		}
	})

	t.Run("owned_and_wishlisted_duplicates_hit_filtered_watch_cache", func(t *testing.T) {
		now := time.Date(2026, 6, 19, 12, 0, 0, 0, time.UTC)
		fake := newFakeSteam(t, time.Second)
		data := fake.data(t.TempDir(), fixtureID, "US", func() time.Time { return now })

		data.library.Read(t.Context(), fixtureID, libraryTTL, false, func(context.Context) (*gameList, problem) {
			return &gameList{Games: []game{{AppID: 88, Name: "Owned Title"}}}, ""
		})
		data.wishes.Read(t.Context(), fixtureID+"/US/english", wishlistTTL, false, func(context.Context) (*wishList, problem) {
			return &wishList{Items: []wishItem{{AppID: 42, Name: "Wishlisted", PriceChecked: true, Price: &storePrice{Currency: "USD", Final: 799}}}}, ""
		})
		// Populate watch cache using the exact filtered key [43] (excluding owned 88 and wishlisted 42).
		data.storeBrowse.Read(t.Context(), watchCacheKey(fixtureID, "US", "english", []uint32{43}), wishlistTTL, false, func(context.Context) (*map[uint32]storeBrowseItem, problem) {
			return &map[uint32]storeBrowseItem{
				43: {AppID: 43, Name: "Watched Only", BestPurchase: &storePurchaseOption{Final: "450", Formatted: "$4.50", Discount: 55}},
			}, ""
		})
		// Targets still have Watched=true for owned 88, wishlisted 42, and watched-only 43.
		for _, target := range []WishlistTarget{
			{AppID: 42, Currency: "USD", Watched: true, UpdatedAt: now},
			{AppID: 43, Currency: "USD", MaxUnits: 500, Watched: true, UpdatedAt: now},
			{AppID: 88, Currency: "USD", Watched: true, UpdatedAt: now},
		} {
			requireStoreOK(t, data.stores.targets.Set(fixtureID, target))
		}

		list := collection.Collection{
			ID:       "sale",
			Scenario: collection.Sale,
			Items:    []collection.CandidateItem{{AppID: 42, State: collection.Candidate}, {AppID: 43, State: collection.Candidate}},
		}
		for _, withLibrary := range []bool{true, false} {
			results, _, err := data.collectionCandidates(fixtureID, "english", list, []uint32{42, 43}, collection.Preferences{}, collectionSources{Library: withLibrary, Prices: true})
			if err != nil {
				t.Fatalf("Library=%t: %v", withLibrary, err)
			}
			if len(results) != 2 {
				t.Fatalf("Library=%t: got %d results", withLibrary, len(results))
			}
			if results[0].Offer == nil || results[0].Offer.Price == nil || results[0].Offer.Price.Final != 799 {
				t.Fatalf("Library=%t: wishlisted AppID 42 lost quote: %+v", withLibrary, results[0].Offer)
			}
			if results[1].Offer == nil || results[1].Offer.Price == nil || results[1].Offer.Price.Final != 450 || !results[1].Offer.TargetMet {
				t.Fatalf("Library=%t: watched AppID 43 missed filtered watch cache: %+v", withLibrary, results[1].Offer)
			}
		}
	})
}
