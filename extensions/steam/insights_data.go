package main

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/market"
)

type steamEvent struct {
	ID    string
	Kind  string
	Start time.Time
	End   time.Time
}

type steamEventCountdown struct {
	steamEvent
	Status         string
	DaysUntilStart int
	DaysRemaining  int
}

// Keep this calendar in start order and add dates when Valve publishes them.
// Event boundaries are 10:00 Pacific, recorded here as UTC.
// https://partner.steamgames.com/doc/marketing/upcoming_events
// https://store.steampowered.com/news/group/4145017/view/493837645658461607
// https://store.steampowered.com/sale/nextfest_comingsoon_feb26/
// https://store.steampowered.com/sale/nextfest_june26_press
// Valve canceled February 2027 Next Fest on November 30, 2026.
// https://store.steampowered.com/news/group/4145017/view/696530069632320391
var steamEventSchedule = [...]steamEvent{
	{"next-fest-february-2026", "next_fest", steamEventTime(2026, time.February, 23, 18), steamEventTime(2026, time.March, 2, 18)},
	{"spring-sale-2026", "seasonal_sale", steamEventTime(2026, time.March, 19, 17), steamEventTime(2026, time.March, 26, 17)},
	{"next-fest-june-2026", "next_fest", steamEventTime(2026, time.June, 15, 17), steamEventTime(2026, time.June, 22, 17)},
	{"summer-sale-2026", "seasonal_sale", steamEventTime(2026, time.June, 25, 17), steamEventTime(2026, time.July, 9, 17)},
	{"autumn-sale-2026", "seasonal_sale", steamEventTime(2026, time.October, 1, 17), steamEventTime(2026, time.October, 8, 17)},
	{"next-fest-october-2026", "next_fest", steamEventTime(2026, time.October, 19, 17), steamEventTime(2026, time.October, 26, 17)},
	{"winter-sale-2026", "seasonal_sale", steamEventTime(2026, time.December, 17, 18), steamEventTime(2027, time.January, 4, 18)},
	{"spring-sale-2027", "seasonal_sale", steamEventTime(2027, time.March, 18, 17), steamEventTime(2027, time.March, 25, 17)},
	{"next-fest-june-2027", "next_fest", steamEventTime(2027, time.June, 14, 17), steamEventTime(2027, time.June, 21, 17)},
	{"summer-sale-2027", "seasonal_sale", steamEventTime(2027, time.June, 24, 17), steamEventTime(2027, time.July, 8, 17)},
}

func steamEventTime(year int, month time.Month, day, hourUTC int) time.Time {
	return time.Date(year, month, day, hourUTC, 0, 0, 0, time.UTC)
}

func upcomingSteamEvents(now time.Time, limit int) []steamEventCountdown {
	if limit <= 0 {
		return nil
	}
	out := make([]steamEventCountdown, 0, min(limit, len(steamEventSchedule)))
	for _, event := range steamEventSchedule {
		if !now.Before(event.End) {
			continue
		}
		countdown := steamEventCountdown{steamEvent: event}
		if now.Before(event.Start) {
			countdown.Status = "upcoming"
			countdown.DaysUntilStart = steamEventDays(event.Start.Sub(now))
		} else {
			countdown.Status = "active"
			countdown.DaysRemaining = steamEventDays(event.End.Sub(now))
		}
		out = append(out, countdown)
		if len(out) == limit {
			break
		}
	}
	return out
}

func steamEventDays(remaining time.Duration) int {
	const day = 24 * time.Hour
	days := int(remaining / day)
	if remaining%day > 0 {
		days++
	}
	return days
}

const achievementShowcaseLimit = 12

type achievementShowcase struct {
	Perfected         []achievementShowcaseGame
	NearCompletion    []achievementShowcaseGame
	CandidateCount    int
	ScannedCount      int
	OwnedCount        *int
	TotalUnlocked     int
	TotalAchievements int
	Warnings          []achievementShowcaseWarning
}

type achievementShowcaseGame struct {
	game
	Pinned          int
	Unlocked        int
	Total           int
	Remaining       int
	CompletionRatio float64
}

type achievementShowcaseWarning struct {
	Dataset string
	AppID   uint32
	Issue   problem
	Stale   bool
	At      time.Time
}

func (s *achievementShowcase) warn(dataset string, appID uint32, issue problem, stale bool, at time.Time) {
	if issue != "" || stale {
		s.Warnings = append(s.Warnings, achievementShowcaseWarning{dataset, appID, issue, stale, at})
	}
}

// ScannedCount counts games with progress available, including stale progress
// and games with zero achievements. CandidateCount includes failed reads.
func buildAchievementShowcase(ctx context.Context, d *steamData, p reading[player], refresh bool) achievementShowcase {
	var out achievementShowcase
	account, issue := d.readID(p)
	if issue != "" {
		out.warn("profile", 0, issue, p.Stale, p.At)
		return out
	}
	out.warn("profile", 0, p.Issue, p.Stale, p.At)
	ctx, cancel := context.WithTimeout(ctx, readBudget)
	defer cancel()
	var recent reading[gameList]
	var reads sync.WaitGroup
	reads.Go(func() { recent = d.recentGames(ctx, p, refresh) })
	owned := d.ownedGames(ctx, p, refresh)
	reads.Wait()
	out.warn("library", 0, gameListIssue(owned), owned.Stale, owned.At)
	out.warn("recent", 0, gameListIssue(recent), recent.Stale, recent.At)
	if owned.Data != nil {
		out.OwnedCount = new(max(owned.Data.Total, len(owned.Data.Games)))
	}

	entries, err := d.backlog.List(account)
	if err != nil {
		out.warn("backlog", 0, problemBacklogStore, false, time.Time{})
	}
	candidates := achievementCandidates(recent.Data, owned.Data, entries)
	out.CandidateCount = len(candidates)
	results := runBatches(ctx, candidates, 1, batchTimeout, func(ctx context.Context, games []game) (achievementPersonalRead, problem) {
		appID := games[0].AppID
		if len(entries[appID].PinnedAchievements) > 0 {
			return d.hunterPersonal(ctx, p, appID, refresh), ""
		}
		return achievementPersonalRead{progress: d.achievements(ctx, p, appID, refresh)}, ""
	})
	for i, result := range results {
		candidate := candidates[i]
		progress := result.Value.progress
		if result.Issue != "" {
			progress.Issue = result.Issue
		}
		out.warn("achievements", candidate.AppID, progress.Issue, progress.Stale, progress.At)
		if progress.Data == nil {
			continue
		}
		out.ScannedCount++
		unlocked, total := progress.Data.Unlocked, progress.Data.Total
		pins := d.backlog.activePins(account, candidate.AppID, entries[candidate.AppID].PinnedAchievements, result.Value.states())
		out.TotalUnlocked += unlocked
		out.TotalAchievements += total
		if total > 0 {
			entry := achievementShowcaseGame{
				game: candidate, Unlocked: unlocked, Total: total, Pinned: len(pins),
				Remaining: total - unlocked, CompletionRatio: float64(unlocked) / float64(total),
			}
			switch {
			case unlocked == total:
				out.Perfected = append(out.Perfected, entry)
			case unlocked < total && (entry.Pinned > 0 || entry.CompletionRatio >= 0.75):
				out.NearCompletion = append(out.NearCompletion, entry)
			}
		}
	}
	slices.SortFunc(out.Perfected, func(a, b achievementShowcaseGame) int {
		return cmp.Or(cmp.Compare(b.Total, a.Total), compareName(a.game, b.game))
	})
	slices.SortFunc(out.NearCompletion, func(a, b achievementShowcaseGame) int {
		if (a.Pinned > 0) != (b.Pinned > 0) {
			return cmp.Compare(b.Pinned, a.Pinned)
		}
		return cmp.Or(cmp.Compare(b.CompletionRatio, a.CompletionRatio), cmp.Compare(a.Remaining, b.Remaining), compareName(a.game, b.game))
	})
	return out
}

func gameListIssue(r reading[gameList]) problem {
	if r.Issue == "" && r.Data != nil && r.Data.Truncated {
		return problemPartialLibrary
	}
	return r.Issue
}

func achievementCandidates(recent, owned *gameList, entries map[uint32]BacklogEntry) []game {
	var recentGames, ownedGames []game
	if recent != nil {
		recentGames = slices.Clone(recent.Games)
		slices.SortFunc(recentGames, compareRecent)
	}
	if owned != nil {
		ownedGames = slices.Clone(owned.Games)
		slices.SortFunc(ownedGames, comparePlaytime)
		ids := make(map[uint32]bool, len(ownedGames))
		for _, item := range ownedGames {
			ids[item.AppID] = true
		}
		recentGames = slices.DeleteFunc(recentGames, func(item game) bool { return !ids[item.AppID] })
	}

	candidates := make([]game, 0, achievementShowcaseLimit)
	seen := make(map[uint32]bool, achievementShowcaseLimit)
	for _, source := range [][]game{ownedGames, recentGames} {
		for _, item := range source {
			if !seen[item.AppID] && len(entries[item.AppID].PinnedAchievements) > 0 {
				candidates = append(candidates, item)
				seen[item.AppID] = true
				if len(candidates) == achievementShowcaseLimit {
					return candidates
				}
			}
		}
	}
	add := func(games []game, limit int, recent bool) {
		for _, g := range games {
			if len(candidates) >= limit {
				break
			}
			if g.AppID != 0 && !seen[g.AppID] && (g.PlaytimeForever > 0 || recent && g.Playtime2Weeks > 0) {
				candidates = append(candidates, g)
				seen[g.AppID] = true
			}
		}
	}
	// Reserve half the slots for lifetime playtime, with either source
	// filling any unused slots after deduplication.
	add(recentGames, achievementShowcaseLimit/2, true)
	add(ownedGames, achievementShowcaseLimit, false)
	add(recentGames, achievementShowcaseLimit, true)
	return candidates
}

const (
	valueHydrationMax    = 8
	valueHydrationBudget = 2500 * time.Millisecond
)

type valueInsights struct {
	BestValue       []valueGame
	PricedCount     int
	KnownTotalUnits uint64
	Currency        string
	UnpricedCount   int
	FreeCount       int
	ForeignCount    int
}

type valueGame struct {
	game
	PriceUnits  uint32
	CostPerHour float64 // Steam price units (hundredths of a currency unit) per hour
}

type cachedValuePrice struct {
	units   uint32
	foreign bool
	at      time.Time
}

type cachedValuePrices struct {
	currency string
	games    map[uint32]cachedValuePrice
}

func buildValueInsights(d *steamData, owned *gameList, country string) valueInsights {
	country = valueStoreCountry(country)
	return collectValuePrices(d, owned, country).summarize(owned)
}

// hydrateValueInsights is the opt-in Store read for missing quotes among the
// top eight eligible games. Regular value calculations read local data only.
func hydrateValueInsights(ctx context.Context, d *steamData, owned *gameList, country, language string) valueInsights {
	country, language = valueStoreCountry(country), storePageLanguage(language)
	prices := collectValuePrices(d, owned, country)
	if owned == nil {
		return prices.summarize(owned)
	}
	top := slices.Clone(owned.Games)
	slices.SortFunc(top, comparePlaytime)
	var missing []uint32
	for _, g := range top[:min(len(top), valueHydrationMax)] {
		if price := prices.games[g.AppID]; g.PlaytimeForever >= 60 && (price.at.IsZero() || price.foreign) {
			missing = append(missing, g.AppID)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, valueHydrationBudget)
	defer cancel()
	for i, batch := range runBatches(ctx, missing, 1, valueHydrationBudget, func(ctx context.Context, ids []uint32) (reading[storeRegionalPrice], problem) {
		return d.publicStore.fetchRegionalPrice(ctx, ids[0], country, language, false), ""
	}) {
		if quote := batch.Value.Data; quote != nil {
			prices.observe(missing[i], quote.Price, quote.IsFree, batch.Value.At)
		}
	}
	return prices.summarize(owned)
}

func valueStoreCountry(country string) string {
	if country = strings.ToUpper(strings.TrimSpace(country)); validCountryCode(country) {
		return country
	}
	return defaultCountry
}

func collectValuePrices(d *steamData, owned *gameList, country string) cachedValuePrices {
	prices := cachedValuePrices{currency: storeCurrency(country)}
	if owned == nil || len(owned.Games) == 0 {
		return prices
	}
	prices.games = make(map[uint32]cachedValuePrice, len(owned.Games))
	for _, g := range owned.Games {
		prices.games[g.AppID] = cachedValuePrice{}
	}
	s := d.publicStore
	scope := country + "/"
	s.highlights.VisitSnapshots(scope, func(_ string, r cacheRecord[publicStoreHighlights]) {
		for _, bucket := range [][]publicStoreItem{r.Data.NewReleases, r.Data.Specials, r.Data.TopSellers, r.Data.FreeHighlights} {
			for _, item := range bucket {
				prices.observe(item.AppID, item.Price, item.IsFree, r.At)
			}
		}
	})
	s.searches.VisitSnapshots(scope, func(_ string, r cacheRecord[publicStoreSearchResult]) {
		for _, item := range r.Data.Items {
			prices.observe(item.AppID, item.Price, item.IsFree, r.At)
		}
	})
	if r := d.cachedValueWishlist(country); r.Data != nil {
		for _, item := range r.Data.Items {
			if item.PriceChecked {
				prices.observe(item.AppID, item.Price, item.IsFree, r.At)
			}
		}
	}
	s.details.VisitSnapshots(scope, func(_ string, r cacheRecord[publicStoreGameDetail]) {
		prices.observe(r.Data.AppID, r.Data.Price, r.Data.IsFree, r.At)
	})
	s.richDetails.VisitSnapshots(scope, func(_ string, r cacheRecord[richStoreDetail]) {
		prices.observe(r.Data.AppID, r.Data.Price, r.Data.IsFree, r.At)
	})
	s.regionalPrices.VisitSnapshots(scope, func(key string, r cacheRecord[storeRegionalPrice]) {
		_, rawID, _ := strings.Cut(key, "/")
		if id, ok := parseStrictAppID(rawID); ok {
			prices.observe(id, r.Data.Price, r.Data.IsFree, r.At)
		}
	})
	return prices
}

func (d *steamData) cachedValueWishlist(country string) cacheRecord[wishList] {
	if d.setup != "" {
		return cacheRecord[wishList]{}
	}
	id := d.config.SteamID
	if d.config.steamIDIsVanity {
		resolved := d.vanity.Peek(id, vanityTTL)
		if resolved == nil {
			return cacheRecord[wishList]{}
		}
		id = *resolved
	}
	r := d.wishes.Snapshot()
	age := d.cache.now().Sub(r.At)
	if strings.HasPrefix(r.Scope, id+"/"+country+"/") && age >= 0 && age <= maxStaleAge {
		return r
	}
	return cacheRecord[wishList]{}
}

func (p cachedValuePrices) observe(appID uint32, price *storePrice, isFree bool, at time.Time) {
	previous, owned := p.games[appID]
	if !owned || at.Before(previous.at) {
		return
	}
	switch {
	case isFree || price != nil && price.Final == 0:
		p.games[appID] = cachedValuePrice{at: at}
	case price != nil && market.ValidCurrency(price.Currency):
		p.games[appID] = cachedValuePrice{units: price.Final, at: at, foreign: price.Currency != p.currency}
	}
}

func (p cachedValuePrices) summarize(owned *gameList) valueInsights {
	out := valueInsights{Currency: p.currency}
	if owned == nil {
		return out
	}
	for _, g := range owned.Games {
		price := p.games[g.AppID]
		switch {
		case price.at.IsZero():
			continue
		case price.foreign:
			out.ForeignCount++
			continue
		case price.units == 0:
			out.FreeCount++
			continue
		}
		out.PricedCount++
		out.KnownTotalUnits += uint64(price.units)
		if g.PlaytimeForever >= 60 {
			out.BestValue = append(out.BestValue, valueGame{
				game: g, PriceUnits: price.units, CostPerHour: 60 * float64(price.units) / float64(g.PlaytimeForever),
			})
		}
	}
	out.UnpricedCount = max(owned.Total, len(owned.Games)) - out.PricedCount - out.FreeCount - out.ForeignCount
	slices.SortFunc(out.BestValue, func(a, b valueGame) int {
		return cmp.Or(cmp.Compare(a.CostPerHour, b.CostPerHour), compareName(a.game, b.game))
	})
	return out
}
