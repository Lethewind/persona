package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"
)

func TestUpcomingSteamEventsAtStartEndAndAcrossYears(t *testing.T) {
	start := time.Date(2026, time.December, 17, 18, 0, 0, 0, time.UTC)
	end := time.Date(2027, time.January, 4, 18, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		now     time.Time
		event   string
		status  string
		until   int
		remains int
	}{
		{start.Add(-25 * time.Hour), "winter-sale-2026", "upcoming", 2, 0},
		{start.Add(-time.Nanosecond), "winter-sale-2026", "upcoming", 1, 0},
		{start, "winter-sale-2026", "active", 0, 18},
		{end.Add(-time.Nanosecond), "winter-sale-2026", "active", 0, 1},
		{end, "spring-sale-2027", "upcoming", 73, 0},
	} {
		got := upcomingSteamEvents(tc.now.In(time.FixedZone("CST", 8*60*60)), 1)
		if len(got) != 1 || got[0].ID != tc.event || got[0].Status != tc.status ||
			got[0].DaysUntilStart != tc.until || got[0].DaysRemaining != tc.remains {
			t.Fatalf("events at %v: %+v", tc.now, got)
		}
	}
	got := upcomingSteamEvents(end, 10)
	if len(got) != 3 || got[1].ID != "next-fest-june-2027" || got[2].ID != "summer-sale-2027" {
		t.Fatalf("expected the published 2027 events after Valve canceled February Next Fest: %+v", got)
	}
	if old := upcomingSteamEvents(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), 20); len(old) != 10 || old[0].ID != "next-fest-february-2026" {
		t.Fatalf("published 2026 events missing: %+v", old)
	}
	if len(upcomingSteamEvents(start, 0)) != 0 || len(upcomingSteamEvents(start, -1)) != 0 ||
		len(upcomingSteamEvents(time.Date(2028, 1, 1, 0, 0, 0, 0, time.UTC), 10)) != 0 {
		t.Fatal("calendar should be empty outside its limit or available dates")
	}
}

func TestAchievementShowcaseBoundsCandidatesAndReusesProgress(t *testing.T) {
	f := newFakeSteam(t, 2*time.Second)
	now, _ := syntheticClock()
	d := newSteamData(config{SteamID: fixtureID}, f.key, "", f.http, cacheEnv{now: now})
	p := reading[player]{Data: &player{SteamID: fixtureID, Public: true}}
	owned := gameList{Games: []game{{AppID: 101, Name: "Recent 1", PlaytimeForever: 1_000}}}
	recent := gameList{Games: []game{{AppID: 199, Name: "Unplayed"}}}
	for i := range 20 {
		owned.Games = append(owned.Games, game{AppID: uint32(i + 1), Name: "Owned", PlaytimeForever: uint32(500 - i)})
	}
	for i := range 10 {
		recent.Games = append(recent.Games, game{AppID: uint32(101 + i), Name: "Recent", Playtime2Weeks: uint32(10 - i)})
		if i != 0 {
			owned.Games = append(owned.Games, recent.Games[len(recent.Games)-1])
		}
	}
	d.library.Read(t.Context(), fixtureID, libraryTTL, false, func(context.Context) (*gameList, problem) { return &owned, "" })
	d.recent.Read(t.Context(), fixtureID, recentTTL, false, func(context.Context) (*gameList, problem) { return &recent, "" })

	seen := make(chan uint32, 20)
	release := make(chan struct{})
	t.Cleanup(syncClose(release))
	scores := map[uint32][2]int{101: {10, 10}, 102: {3, 4}, 103: {9, 10}, 104: {2, 3}, 105: {0, 0}, 1: {2, 2}, 2: {16, 20}}
	f.handle(achievementsPath, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := strconv.ParseUint(r.URL.Query().Get("appid"), 10, 32)
		id := uint32(raw)
		seen <- id
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		if id == 106 {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		score, ok := scores[id]
		if !ok {
			score = [2]int{0, 1}
		}
		unlocked, total := score[0], score[1]
		progress := make([]legacyAchievement, total)
		for i := range progress {
			progress[i] = legacyAchievement{ID: fmt.Sprintf("achievement_%d", i), Achieved: new(0)}
			if i < unlocked {
				*progress[i].Achieved = 1
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]legacyAchievements{
			"playerstats": {Game: "Fixture game", Success: true, Achievements: progress},
		})
	})
	done := make(chan achievementShowcase, 1)
	go func() { done <- buildAchievementShowcase(t.Context(), d, p, false) }()
	var ids []uint32
	for range steamConcurrency {
		ids = append(ids, receiveCache(t, seen))
	}
	if len(seen) > 0 {
		t.Fatal("achievement lookups exceeded the shared concurrency limit")
	}
	close(release)
	got := receiveCache(t, done)
	for len(seen) > 0 {
		ids = append(ids, <-seen)
	}
	slices.Sort(ids)
	if !slices.Equal(ids, []uint32{1, 2, 3, 4, 5, 6, 101, 102, 103, 104, 105, 106}) {
		t.Fatalf("wrong candidates from recent plus top lifetime playtime: %v", ids)
	}
	if got.CandidateCount != 12 || got.ScannedCount != 11 || got.TotalUnlocked != 42 || got.TotalAchievements != 53 ||
		len(got.Perfected) != 2 || got.Perfected[0].AppID != 101 || got.Perfected[1].AppID != 1 ||
		len(got.NearCompletion) != 3 || got.NearCompletion[0].AppID != 103 || got.NearCompletion[0].Remaining != 1 ||
		got.NearCompletion[1].AppID != 2 || got.NearCompletion[1].Remaining != 4 ||
		got.NearCompletion[2].AppID != 102 || got.NearCompletion[2].CompletionRatio != 0.75 ||
		len(got.Warnings) != 1 || got.Warnings[0].AppID != 106 || got.Warnings[0].Issue != problemNetwork {
		t.Fatalf("bad achievement aggregation: %+v", got)
	}
	cached := buildAchievementShowcase(t.Context(), d, p, false)
	if f.hit(achievementsPath) != 12 || cached.TotalUnlocked != got.TotalUnlocked {
		t.Fatalf("second showcase failed to reuse achievement cache: %+v", cached)
	}
}

func TestAchievementShowcaseReportsPartialSourcesAndStaleProgress(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	now, advance := syntheticClock()
	d := newSteamData(config{SteamID: fixtureID}, f.key, "", f.http, cacheEnv{now: now})
	p := reading[player]{Data: &player{SteamID: fixtureID, Public: true}}
	before := now()
	d.progress.Read(t.Context(), fixtureID+"/"+appIDText(firstApp), achievementsTTL, false, func(context.Context) (*achievementProgress, problem) {
		return &achievementProgress{AppID: firstApp, Unlocked: 3, Total: 3}, ""
	})
	advance(achievementsTTL)
	d.recent.Read(t.Context(), fixtureID, recentTTL, false, func(context.Context) (*gameList, problem) {
		return &gameList{Games: []game{{AppID: firstApp, PlaytimeForever: 200}}}, ""
	})
	f.reply(ownedPath, http.StatusServiceUnavailable, "down")
	f.reply(achievementsPath, http.StatusServiceUnavailable, "down")
	got := buildAchievementShowcase(t.Context(), d, p, false)
	if got.ScannedCount != 1 || len(got.Perfected) != 1 || len(got.Warnings) != 2 {
		t.Fatalf("expected recent games and stale progress during partial outage: %+v", got)
	}
	if got.Warnings[0].Dataset != "library" || got.Warnings[0].Issue != problemNetwork ||
		!got.Warnings[1].Stale || got.Warnings[1].At != before || got.Warnings[1].AppID != firstApp {
		t.Fatalf("missing cache and partial warnings: %+v", got.Warnings)
	}
}

func TestValueInsightsUsesCachedPricesAcrossRestartAndIgnoresOtherCurrencies(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	now, advance := syntheticClock()
	dir := t.TempDir()
	makeData := func(id string) *steamData {
		env := cacheEnv{disk: newCacheDisk(dir, config{}.cacheLimit()), now: now}
		return newSteamData(config{SteamID: id}, f.key, dir, f.http, env)
	}
	d := makeData(fixtureID)
	s := d.publicStore
	ctx := t.Context()
	s.details.Read(ctx, "CN/schinese/6", publicStoreDetailTTL, false, func(context.Context) (*publicStoreGameDetail, problem) {
		return &publicStoreGameDetail{AppID: 6, Price: &storePrice{Currency: "CNY", Final: 100}}, ""
	})

	advance(maxStaleAge + time.Second)
	d.wishes.Read(ctx, fixtureID+"/CN/schinese", wishlistTTL, false, func(context.Context) (*wishList, problem) {
		return &wishList{Items: []wishItem{
			{AppID: 1, PriceChecked: true, Price: &storePrice{Currency: "CNY", Final: 900}},
			{AppID: 2, PriceChecked: true, Price: &storePrice{Currency: "CNY", Final: 900}},
			{AppID: 7, Price: &storePrice{Currency: "CNY", Final: 300}},
		}}, ""
	})
	s.details.Read(ctx, "CN/schinese/3", publicStoreDetailTTL, false, func(context.Context) (*publicStoreGameDetail, problem) {
		return &publicStoreGameDetail{AppID: 3, IsFree: true}, ""
	})
	s.searches.Read(ctx, "CN/english/fixture", storeSearchCacheTTL, false, func(context.Context) (*publicStoreSearchResult, problem) {
		return &publicStoreSearchResult{Items: []publicStoreItem{{AppID: 4, Price: &storePrice{Currency: "CNY", Final: 600}},
			{AppID: 5, Price: &storePrice{Currency: "USD", Final: 500}}}}, ""
	})
	s.highlights.Read(ctx, "US/english", featuredHighlightsTTL, false, func(context.Context) (*publicStoreHighlights, problem) {
		return &publicStoreHighlights{NewReleases: []publicStoreItem{{AppID: 5, Price: &storePrice{Currency: "USD", Final: 800}}}}, ""
	})
	advance(time.Minute)
	s.richDetails.Read(ctx, "CN/english/1", publicStoreDetailTTL, false, func(context.Context) (*richStoreDetail, problem) {
		return &richStoreDetail{publicStoreGameDetail: publicStoreGameDetail{AppID: 1, Price: &storePrice{Currency: "CNY", Final: 600}}}, ""
	})
	advance(time.Minute)
	s.regionalPrices.Read(ctx, "CN/schinese/1", regionalPricesTTL, false, func(context.Context) (*storeRegionalPrice, problem) {
		return &storeRegionalPrice{Price: &storePrice{Currency: "CNY", Final: 450}}, ""
	})
	owned := &gameList{Total: 8, Truncated: true, Games: []game{
		{AppID: 1, PlaytimeForever: 60}, {AppID: 2, PlaytimeForever: 180}, {AppID: 3, PlaytimeForever: 800},
		{AppID: 4, PlaytimeForever: 59}, {AppID: 5, PlaytimeForever: 75}, {AppID: 6, PlaytimeForever: 90}, {AppID: 7, PlaytimeForever: 300},
	}}
	for _, candidate := range []*steamData{d, makeData(fixtureID)} {
		got := buildValueInsights(candidate, owned, "CN")
		if got.Currency != "CNY" || got.PricedCount != 3 || got.UnpricedCount != 3 || got.FreeCount != 1 || got.ForeignCount != 1 || got.KnownTotalUnits != 1950 ||
			len(got.BestValue) != 2 || got.BestValue[0].AppID != 2 || got.BestValue[0].CostPerHour != 300 ||
			got.BestValue[1].AppID != 1 || got.BestValue[1].CostPerHour != 450 {
			t.Fatalf("incorrect cache-only value calculation: %+v", got)
		}
	}
	us := buildValueInsights(makeData(fixtureID), owned, "US")
	if us.Currency != "USD" || us.PricedCount != 1 || us.KnownTotalUnits != 800 || us.BestValue[0].AppID != 5 {
		t.Fatalf("unexpected US result from regional caches: %+v", us)
	}
	other := buildValueInsights(makeData(fixtureID2), owned, "CN")
	if other.PricedCount != 2 || other.KnownTotalUnits != 1050 {
		t.Fatalf("prices from another account's wishlist were included: %+v", other)
	}
}

func TestValueInsightsHydratesOnlyMissingTopEightPlayedGames(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	env := cacheEnv{now: time.Now}
	d := newSteamData(config{}, "", "", f.http, env)
	ctx := t.Context()
	d.publicStore.details.Read(ctx, "US/english/1", publicStoreDetailTTL, false, func(context.Context) (*publicStoreGameDetail, problem) {
		return &publicStoreGameDetail{AppID: 1, Price: &storePrice{Currency: "USD", Final: 300}}, ""
	})
	var mu sync.Mutex
	var fetched []string
	f.handle(appDetailsPath, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		id := q.Get("appids")
		if q.Get("filters") != "price_overview" || q.Get("cc") != "US" || q.Get("l") != "english" {
			t.Error("value hydration should reuse the narrow regional price read")
		}
		mu.Lock()
		fetched = append(fetched, id)
		mu.Unlock()
		fmt.Fprintf(w, `{%q:{"success":true,"data":{"price_overview":{"currency":"USD","final":600}}}}`, id)
	})
	var owned gameList
	for i := 12; i >= 1; i-- {
		owned.Games = append(owned.Games, game{AppID: uint32(i), Name: "Game", PlaytimeForever: uint32(240 - 10*i)})
	}
	if value := buildValueInsights(d, &owned, "US"); value.PricedCount != 1 || f.hit(appDetailsPath) != 0 {
		t.Fatalf("cache-only view unexpectedly missed data or hydrated: %+v", value)
	}
	got := hydrateValueInsights(ctx, d, &owned, "US", "en")
	mu.Lock()
	slices.Sort(fetched)
	ids := slices.Clone(fetched)
	mu.Unlock()
	if !slices.Equal(ids, []string{"2", "3", "4", "5", "6", "7", "8"}) {
		t.Fatalf("hydrated unexpected games: %v", ids)
	}
	cached := buildValueInsights(d, &owned, "US")
	if got.PricedCount != 8 || got.UnpricedCount != 4 || len(got.BestValue) != 8 ||
		cached.KnownTotalUnits != got.KnownTotalUnits || !slices.Equal(cached.BestValue, got.BestValue) ||
		f.hit(appDetailsPath) != 7 {
		t.Fatalf("hydration should return and retain its bounded results: %+v / %+v", got, cached)
	}
}
