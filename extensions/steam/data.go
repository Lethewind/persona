package main

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"time"
)

const (
	sortPlaytime       = "playtime"
	sortLastPlayed     = "last_played"
	sortName           = "name"
	playStatusAll      = "all"
	playStatusPlayed   = "played"
	playStatusUnplayed = "unplayed"

	backlogFilterAll       = "all"
	backlogFilterPlaying   = "playing"
	backlogFilterCompleted = "completed"
	backlogFilterPaused    = "paused"
	backlogFilterWant      = "want"
	backlogFilterUnmarked  = "unmarked"

	ratingFilterAll   = "all"
	ratingFilterRated = "rated"
	ratingFilter4Plus = "4plus"

	maxLibraryFilterTags = 20

	maxQueryRunes = 100
	readBudget    = 18 * time.Second
	httpTimeout   = 12 * time.Second
)

type steamData struct {
	client      steamClient
	config      config
	setup       problem
	vanity      *cacheSlot[string]
	profile     *cacheSlot[player]
	library     *cacheSlot[gameList]
	recent      *cacheSlot[gameList]
	wishes      *cacheSlot[wishList]
	wishIDs     *cacheSlot[map[uint32]struct{}]
	friendList  *cacheSlot[friendRoster]
	friendState *cacheSlot[[]player]
	progress    keyedCache[achievementProgress]
	hunter      keyedCache[legacyAchievements]
	storeBrowse keyedCache[map[uint32]storeBrowseItem]
	publicStore *publicStoreService
	cache       cacheEnv
	images      *imageProxy
	stores      steamStores
	backlog     *BacklogStore
	memory      memoryObservations
	lastAccount atomic.Pointer[reading[player]]
	inbox       atomic.Pointer[wishlistInbox]
}

func newSteamData(cfg config, key, dir string, httpClient *http.Client, cache cacheEnv) *steamData {
	key = strings.TrimSpace(key)
	cfg, setup := cfg.normalized(key)
	d := &steamData{
		client:      steamClient{http: httpClient, key: key},
		config:      cfg,
		setup:       setup,
		vanity:      newSlot[string](cache, "vanity.json"),
		profile:     newSlot[player](cache, "profile.json"),
		library:     newSlot[gameList](cache, "library.json"),
		recent:      newSlot[gameList](cache, "recent.json"),
		wishes:      newSlot[wishList](cache, "wishlist.json"),
		wishIDs:     newSlot[map[uint32]struct{}](cache, "wish_ids.json"),
		progress:    newKeyedCache[achievementProgress](cache, "achievements"),
		hunter:      newKeyedCache[legacyAchievements](cache, "achievement_history"),
		storeBrowse: newKeyedCache[map[uint32]storeBrowseItem](cache, "store_browse"),
		publicStore: newPublicStoreService(httpClient, cache),
		cache:       cache,
		stores:      newSteamStores(dir),
		backlog:     NewBacklogStore(dir),
	}
	d.wishes.MergeStale = mergeStaleWishlist
	if cfg.CountryCode == "" {
		// Older profile snapshots can still supply stale presence during the first region lookup.
		d.profile.IsFresh = func(p *player) bool { return p.ProfileCountry != nil }
	}
	if cfg.FriendsRadarEnabled {
		d.friendList = newSlot[friendRoster](cache, "friend_list.json")
		d.friendState = newSlot[[]player](cache, "friend_state.json")
	} else {
		cache.disk.Remove("friend_list.json", cache.disk.Generation())
		cache.disk.Remove("friend_state.json", cache.disk.Generation())
	}
	return d
}

func (d *steamData) hasKey() bool { return d.client.key != "" }

func (d *steamData) keyReadIssue() problem {
	if d.setup != "" {
		return d.setup
	}
	if !d.hasKey() {
		return problemKeyRequired
	}
	return ""
}

func (d *steamData) account(ctx context.Context, ttl time.Duration, refresh bool) (out reading[player]) {
	if issue := d.keyReadIssue(); issue != "" {
		return reading[player]{Issue: issue}
	}
	epoch := d.cache.disk.Generation()
	defer func() {
		if out.Issue != problemCanceled && d.cache.disk.Generation() == epoch {
			d.lastAccount.Store(&out)
		}
	}()
	id := d.config.SteamID
	if d.config.steamIDIsVanity {
		r := d.resolveVanity(ctx, refresh)
		if r.Data == nil {
			return reading[player]{Issue: r.Issue}
		}
		id = *r.Data
		// A failed vanity lookup may be using the former account. Keep the whole read visibly stale.
		p := d.readPlayer(ctx, id, ttl, refresh)
		if p.Data != nil && r.Stale && p.Issue == "" {
			p.Stale, p.Issue = true, r.Issue
		}
		return p
	}
	return d.readPlayer(ctx, id, ttl, refresh)
}

func (d *steamData) resolveVanity(ctx context.Context, refresh bool) reading[string] {
	name := d.config.SteamID
	return d.vanity.Read(ctx, name, vanityTTL, refresh, func(ctx context.Context) (*string, problem) {
		return d.client.resolve(ctx, name)
	})
}

// A vanity name can change owners. The caller can request a fresh lookup and
// this method only returns a mapping when Steam has confirmed it.
func (d *steamData) confirmedAccountID(ctx context.Context, refresh bool) (string, problem) {
	if d.setup != "" {
		return "", d.setup
	}
	if !d.config.steamIDIsVanity {
		return d.config.SteamID, ""
	}
	name := d.config.SteamID
	r := d.vanity.ReadThrough(ctx, name, vanityTTL, refresh, 0, func(ctx context.Context) (*string, problem) {
		return d.client.resolve(ctx, name)
	})
	if r.Data == nil {
		return "", r.Issue
	}
	return *r.Data, ""
}

func (d *steamData) readPlayer(ctx context.Context, id string, ttl time.Duration, refresh bool) reading[player] {
	return d.profile.Read(ctx, id, ttl, refresh, func(ctx context.Context) (*player, problem) {
		return d.client.profile(ctx, id)
	})
}

func publicProfile(p reading[player]) problem {
	if p.Data == nil {
		if p.Issue == "" {
			return problemResponse
		}
		return p.Issue
	}
	if !p.Data.Public {
		return problemPrivate
	}
	return ""
}

func (d *steamData) readID(p reading[player]) (string, problem) {
	if issue := d.keyReadIssue(); issue != "" {
		return "", issue
	}
	if issue := publicProfile(p); issue != "" {
		return "", issue
	}
	return p.Data.SteamID, ""
}

func (d *steamData) wishlistID(p reading[player]) (string, problem) {
	if d.setup == "" && !d.hasKey() {
		// In the public tier, Steam checks wishlist visibility on the wishlist request.
		return d.config.SteamID, ""
	}
	return d.readID(p)
}

func (d *steamData) ownedGames(ctx context.Context, p reading[player], refresh bool) reading[gameList] {
	return d.readGames(ctx, p, d.library, libraryTTL, refresh, false)
}

func (d *steamData) recentGames(ctx context.Context, p reading[player], refresh bool) reading[gameList] {
	epoch := d.cache.disk.Generation()
	result := d.readGames(ctx, p, d.recent, recentTTL, refresh, true)
	if ctx.Value(viewReadKey{}) == true {
		d.prewarmRecent(result.Data, epoch)
	}
	return result
}

func (d *steamData) readGames(ctx context.Context, p reading[player], slot *cacheSlot[gameList], ttl time.Duration, refresh, recent bool) reading[gameList] {
	id, issue := d.readID(p)
	if issue != "" {
		return reading[gameList]{Issue: issue}
	}
	epoch := d.cache.disk.Generation()
	prewarm := recent && ctx.Value(viewReadKey{}) == true
	return slot.Read(ctx, id, ttl, refresh, func(ctx context.Context) (*gameList, problem) {
		list, issue := d.client.games(ctx, id, recent)
		if prewarm && issue == "" {
			d.prewarmRecent(list, epoch)
		}
		if !recent && issue == "" && list != nil && !list.Truncated && d.canObserve(id, p) {
			snapshot := snapshotPlaytime(list, slot.Now())
			_ = d.stores.playtime.Record(id, snapshot)
		}
		return list, issue
	})
}

func (d *steamData) canObserve(id string, p reading[player]) bool {
	if !p.Stale {
		return true
	}
	if p.Issue != "" || !d.config.steamIDIsVanity {
		return p.Issue == ""
	}
	confirmed := d.vanity.Peek(d.config.SteamID, vanityTTL-time.Nanosecond)
	return confirmed != nil && *confirmed == id
}

func (d *steamData) wishlist(ctx context.Context, p reading[player], language string, refresh bool) reading[wishList] {
	r, _ := d.wishlistWithCountry(ctx, p, language, refresh)
	return r
}

func (d *steamData) wishlistWithCountry(ctx context.Context, p reading[player], language string, refresh bool) (reading[wishList], string) {
	id, issue := d.wishlistID(p)
	country := d.storeCountry(ctx, id)
	if issue != "" {
		return reading[wishList]{Issue: issue}, country
	}
	epoch := d.cache.disk.Generation()
	prewarm := ctx.Value(viewReadKey{}) == true
	r := d.wishes.Read(ctx, id+"/"+country+"/"+language, wishlistTTL, refresh, func(ctx context.Context) (*wishList, problem) {
		list, issue := d.client.wishlist(ctx, id, country, language)
		if prewarm {
			d.prewarmWishlist(list, epoch)
		}
		if list != nil && issue != problemCanceled && d.canObserve(id, p) {
			at, quotes := d.wishes.Now(), wishlistQuotes(list)
			_ = d.stores.prices.Observe(id, country, at, quotes)
		}
		return list, issue
	})
	if prewarm {
		d.prewarmWishlist(r.Data, epoch)
	}
	return r, country
}

func (d *steamData) prewarmRecent(list *gameList, epoch uint64) {
	if list == nil || d.images == nil {
		return
	}
	ids := make([]uint32, 0, pageSize)
	for _, game := range list.Games[:min(len(list.Games), pageSize)] {
		ids = append(ids, game.AppID)
	}
	d.images.prewarmArtwork(ids, epoch)
}

func (d *steamData) prewarmWishlist(list *wishList, epoch uint64) {
	if list == nil || d.images == nil {
		return
	}
	d.images.recordArtworkAt(list.Artwork, epoch)
	ids := make([]uint32, 0, pageSize)
	for _, item := range list.Items[:min(len(list.Items), pageSize)] {
		ids = append(ids, item.AppID)
	}
	d.images.prewarmArtwork(ids, epoch)
}

func (d *steamData) achievements(ctx context.Context, p reading[player], appID uint32, refresh bool) reading[achievementProgress] {
	id, issue := d.readID(p)
	if issue != "" {
		return reading[achievementProgress]{Issue: issue}
	}
	return d.readAchievementProgress(ctx, id, appID, refresh, func(ctx context.Context) (*achievementProgress, problem) {
		return d.client.achievements(ctx, id, appID)
	})
}

func compareName(a, b game) int {
	if byName := strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)); byName != 0 {
		return byName
	}
	return cmp.Compare(a.AppID, b.AppID)
}

func compareRecent(a, b game) int {
	if byTime := cmp.Compare(b.Playtime2Weeks, a.Playtime2Weeks); byTime != 0 {
		return byTime
	}
	return compareName(a, b)
}

func comparePlaytime(a, b game) int {
	if byTime := cmp.Compare(b.PlaytimeForever, a.PlaytimeForever); byTime != 0 {
		return byTime
	}
	return compareName(a, b)
}

func compareLastPlayed(a, b game) int {
	if byTime := cmp.Compare(b.RtimeLastPlayed, a.RtimeLastPlayed); byTime != 0 {
		return byTime
	}
	return comparePlaytime(a, b)
}

func matchesPlayStatus(g game, status string) bool {
	switch status {
	case playStatusAll:
		return true
	case playStatusPlayed:
		return g.PlaytimeForever > 0
	case playStatusUnplayed:
		return g.PlaytimeForever == 0
	default:
		return false
	}
}

func libraryGames(list []game, query, sort string) []game {
	return queryLibraryGames(list, query, sort, playStatusAll)
}

func queryLibraryGames(list []game, query, sort, playStatus string) []game {
	return filterLibraryGames(list, nil, query, sort, playStatus, backlogFilterAll, ratingFilterAll, "")
}

func matchesBacklogFilter(entry BacklogEntry, filter string) bool {
	switch filter {
	case "", backlogFilterAll:
		return true
	case backlogFilterPlaying:
		return entry.Status == BacklogPlaying
	case backlogFilterCompleted:
		return entry.Status == BacklogCompleted
	case backlogFilterPaused:
		return entry.Status == BacklogPaused || entry.Status == BacklogDropped
	case backlogFilterWant:
		return entry.Status == BacklogQueued
	case backlogFilterUnmarked:
		return entry.Status == ""
	default:
		return false
	}
}

func matchesRatingFilter(entry BacklogEntry, filter string) bool {
	switch filter {
	case "", ratingFilterAll:
		return true
	case ratingFilterRated:
		return entry.Rating >= 1
	case ratingFilter4Plus:
		return entry.Rating >= 4
	default:
		return false
	}
}

func matchesTagFilter(entry BacklogEntry, tag string) bool {
	tag = strings.TrimSpace(tag)
	if tag == "" {
		return true
	}
	return slices.ContainsFunc(entry.Tags, func(v string) bool {
		return strings.EqualFold(strings.TrimSpace(v), tag)
	})
}

func filterLibraryGames(list []game, entries map[uint32]BacklogEntry, query, sort, playStatus, backlogFilter, ratingFilter, tagFilter string) []game {
	query = strings.ToLower(strings.TrimSpace(query))
	matches := make([]game, 0, len(list))
	for _, g := range list {
		entry := entries[g.AppID]
		if matchesPlayStatus(g, playStatus) &&
			matchesBacklogFilter(entry, backlogFilter) &&
			matchesRatingFilter(entry, ratingFilter) &&
			matchesTagFilter(entry, tagFilter) &&
			(query == "" || strings.Contains(strings.ToLower(g.Name), query) || appIDText(g.AppID) == query) {
			matches = append(matches, g)
		}
	}
	compare := compareName
	switch sort {
	case sortPlaytime:
		compare = comparePlaytime
	case sortLastPlayed:
		compare = compareLastPlayed
	}
	slices.SortFunc(matches, compare)
	return matches
}

func collectLibraryTags(list []game, entries map[uint32]BacklogEntry) []string {
	if len(entries) == 0 {
		return nil
	}
	type tagStat struct {
		label string
		count int
	}
	seen := make(map[string]*tagStat)
	for _, g := range list {
		entry, ok := entries[g.AppID]
		if !ok || len(entry.Tags) == 0 {
			continue
		}
		for _, raw := range entry.Tags {
			tag := strings.TrimSpace(raw)
			if tag == "" {
				continue
			}
			key := strings.ToLower(tag)
			if stat, exists := seen[key]; exists {
				stat.count++
			} else {
				seen[key] = &tagStat{label: tag, count: 1}
			}
		}
	}
	if len(seen) == 0 {
		return nil
	}
	stats := make([]tagStat, 0, len(seen))
	for _, s := range seen {
		stats = append(stats, *s)
	}
	slices.SortFunc(stats, func(a, b tagStat) int {
		if byCount := cmp.Compare(b.count, a.count); byCount != 0 {
			return byCount
		}
		return strings.Compare(strings.ToLower(a.label), strings.ToLower(b.label))
	})
	if len(stats) > maxLibraryFilterTags {
		stats = stats[:maxLibraryFilterTags]
	}
	out := make([]string, len(stats))
	for i, s := range stats {
		out[i] = s.label
	}
	return out
}
