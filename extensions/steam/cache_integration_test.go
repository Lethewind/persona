package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/cache"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func startCacheHost(t *testing.T, a *app, client *http.Client, key, dir, cfg string, now func() time.Time) *exttest.Host {
	t.Helper()
	t.Setenv("PERSONA_EXTENSION_DATA_DIR", dir)
	return exttest.StartWith(t, manifest, serveSteam(t, a, client, now), func(p *wire.InitializeParams) {
		p.Config = json.RawMessage(cfg)
		p.Secrets = map[string]string{keyName: key}
		p.Hub.Locale = "en"
	})
}

func checkCached[T any](t *testing.T, name string, r reading[T]) *T {
	t.Helper()
	if r.Data == nil || r.Issue != "" || r.Stale {
		t.Fatalf("%s snapshot not available as fresh data: %+v", name, r)
	}
	return r.Data
}

func TestSteamNetworkResourcesSurviveRestart(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	dir := t.TempDir()
	now, _ := syntheticClock()
	cfg := fmt.Sprintf(`{"steam_id":%q,"country_code":"US","friends_radar_enabled":true}`, fixtureVanity)
	f.reply(friendListPath, http.StatusOK, fmt.Sprintf(`{"friendslist":{"friends":[{"steamid":%q,"relationship":"friend"}]}}`, fixtureID2))
	f.handle(newsForAppPath, func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, `{"appnews":{"appid":%s,"newsitems":[{"gid":"11","title":"Patch Notes: Cached Update","date":17,"feedname":%q}]}}`, r.URL.Query().Get("appid"), officialNewsFeed)
	})
	f.reply(appDetailsPath, http.StatusOK, fmt.Sprintf(`{%q:{"success":true,"data":{"steam_appid":%d,"name":"Persisted Store Detail"}}}`, appIDText(firstApp), firstApp))

	readAll := func(a *app, h *exttest.Host) {
		t.Helper()
		ctx := t.Context()
		user := a.account(ctx, presenceTTL, false)
		if profile := checkCached(t, "vanity/profile", user); profile.SteamID != fixtureID || profile.Name != "Fixture Pilot" {
			t.Fatalf("wrong persisted profile: %+v", profile)
		}
		checkCached(t, "library", a.ownedGames(ctx, user, false))
		checkCached(t, "recent", a.recentGames(ctx, user, false))
		checkCached(t, "wishlist", a.wishlist(ctx, user, "english", false))
		if ids := checkCached(t, "wishlist IDs", a.discoveryWishIDs(ctx, fixtureID)); len(*ids) != 3 {
			t.Fatalf("wrong wishlist membership: %v", *ids)
		}
		id, roster := a.readFriendRoster(ctx, true, false)
		list := checkCached(t, "friend list", roster)
		if !slices.Equal(list.IDs, []string{fixtureID2}) {
			t.Fatalf("wrong friend roster: %v", list.IDs)
		}
		if players := checkCached(t, "friend presence", a.readFriendPresence(ctx, id, list, true, false)); len(*players) != 1 || (*players)[0].SteamID != fixtureID2 {
			t.Fatalf("wrong friend presence: %+v", players)
		}
		if progress := checkCached(t, "achievements", a.achievements(ctx, user, firstApp, false)); progress.Unlocked != 2 {
			t.Fatalf("wrong achievement progress: %+v", progress)
		}
		contains(t, toolAnswer(t, h, gameNewsName, fmt.Sprintf(`{"appid":%d}`, firstApp)), "Cached Update", "Synthetic Adventure")
		checkCached(t, "public highlights", a.publicStore.fetchHighlights(ctx, "US", "english", false))
		checkCached(t, "public search", a.publicStore.fetchSearch(ctx, "adventure", "US", "english", false))
		if detail := checkCached(t, "public appdetails", a.publicStore.fetchGameDetail(ctx, firstApp, "US", "english", false)); detail.Name != "Persisted Store Detail" {
			t.Fatalf("wrong appdetails: %+v", detail)
		}
	}
	first := &app{}
	h := startCacheHost(t, first, f.http, f.key, dir, cfg, now)
	readAll(first, h)
	first.work.Close()
	paths := []string{vanityPath, playerPath, ownedPath, recentPath, wishlistPath, storeBrowsePath, friendListPath,
		achievementsPath, newsForAppPath, featuredCategoriesPath, storeSearchAPIPath, appDetailsPath}
	hits := make(map[string]int)
	for _, path := range paths {
		hits[path] = f.hit(path)
		f.reply(path, http.StatusServiceUnavailable, "offline")
	}

	second := &app{}
	h = startCacheHost(t, second, f.http, f.key, dir, cfg, now)
	readAll(second, h)
	for _, path := range paths {
		if f.hit(path) != hits[path] {
			t.Errorf("fresh restart read %s from Steam", path)
		}
	}
	if friends := second.storageBreakdown().Cache[friendsCacheGroup]; friends.Files != 2 {
		t.Fatalf("friends cache was not accounted for: %+v", friends)
	}
	second.work.Close()

	disabled := &app{}
	startCacheHost(t, disabled, f.http, f.key, dir, fmt.Sprintf(`{"steam_id":%q}`, fixtureVanity), now)
	if disabled.friendList != nil || disabled.friendState != nil {
		t.Fatal("disabled radar installed friend slots")
	}
	for _, name := range []string{"friend_list.json", "friend_state.json"} {
		if _, err := os.Stat(filepath.Join(dir, cacheDirName, name)); !os.IsNotExist(err) {
			t.Fatalf("radar opt-out left %s on disk: %v", name, err)
		}
	}
}

func invalidatedIDs(h *exttest.Host) []string {
	var ids []string
	for _, event := range h.Events() {
		if event.Name == "ui.invalidate" {
			var params struct{ Contribution string }
			_ = json.Unmarshal(event.Params, &params)
			ids = append(ids, params.Contribution)
		}
	}
	return ids
}

func TestSteamProtocolRendersPersistedStateBeforeAsyncInvalidation(t *testing.T) {
	f := newFakeSteam(t, 10*time.Second)
	dir := t.TempDir()
	now, advance := syntheticClock()
	cfg := fmt.Sprintf(`{"steam_id":%q,"country_code":"US"}`, fixtureID)
	first := &app{}
	startCacheHost(t, first, f.http, f.key, dir, cfg, now)
	first.snapshot(t.Context(), "english", false, true)
	first.work.Close()
	advance(presenceTTL)

	started, release := make(chan struct{}), make(chan struct{})
	defer syncClose(release)()
	f.handle(playerPath, func(w http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-release:
			_, _ = fmt.Fprintf(w, `{"response":{"players":[{"steamid":%q,"personaname":"Refreshed Pilot","communityvisibilitystate":3}]}}`, fixtureID)
		case <-r.Context().Done():
		}
	})
	second := &app{}
	h := startCacheHost(t, second, f.http, f.key, dir, cfg, now)
	nav := wire.UIParams{Contribution: extensionID, Locale: "en", Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12}
	type renderResult struct {
		view wire.View
		err  error
	}
	result := make(chan renderResult, 1)
	go func() {
		var view wire.View
		err := h.Call("ui.render", nav, &view)
		result <- renderResult{view, err}
	}()
	receiveCache(t, started)
	draw := receiveCache(t, result)
	if draw.err != nil {
		t.Fatal(draw.err)
	}
	raw, _ := json.Marshal(draw.view)
	contains(t, string(raw), "Fixture Pilot", "Synthetic Adventure", english.stale)
	drawAgain := viewAnswer(t, h, nav)
	raw, _ = json.Marshal(drawAgain)
	contains(t, string(raw), "Fixture Pilot")
	if f.hit(playerPath) != 2 {
		t.Fatal("overlapping renders started another profile request")
	}
	close(release)
	waitForCache(t, func() bool {
		return slices.Contains(invalidatedIDs(h), extensionID) && slices.Contains(invalidatedIDs(h), summaryID)
	})
	updated := viewAnswer(t, h, nav)
	raw, _ = json.Marshal(updated)
	contains(t, string(raw), "Refreshed Pilot")
	assertHidden(t, string(raw), english.stale)
}

func TestSteamLibraryMarksStaleSnapshotUntilRefreshCompletes(t *testing.T) {
	f := newFakeSteam(t, 10*time.Second)
	now, advance := syntheticClock()
	fetchedAt := now()
	a := &app{}
	h := startCacheHost(t, a, f.http, f.key, t.TempDir(), fmt.Sprintf(`{"steam_id":%q,"country_code":"US"}`, fixtureID), now)
	const title = "Cached Library Game"
	body := fmt.Sprintf(`{"response":{"game_count":1,"games":[{"appid":%d,"name":%q}]}}`, firstApp, title)
	f.reply(ownedPath, http.StatusOK, body)
	readLibrary := func() string { return toolAnswer(t, h, "steam_library", "{}") }
	fresh := readLibrary()
	contains(t, fresh, title)
	assertHidden(t, fresh, `"warnings"`)

	advance(libraryTTL)
	checkCached(t, "profile", a.readPlayer(t.Context(), fixtureID, profileTTL, true))
	started, release := make(chan struct{}), make(chan struct{})
	defer syncClose(release)()
	f.handle(ownedPath, func(w http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-release:
			_, _ = fmt.Fprint(w, body)
		case <-r.Context().Done():
		}
	})
	stale := readLibrary()
	receiveCache(t, started)
	contains(t, stale, title, `"dataset":"library"`, `"code":"stale_cache"`, `"stale":true`,
		fmt.Sprintf(`"as_of":%q`, fetchedAt.Format(time.RFC3339)), english.stale)

	nav := wire.UIParams{
		Contribution: extensionID, Locale: "en", Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12,
		State: ext.EncodeState(pageState{Tab: tabLibrary}),
	}
	libraryFooter := func() string {
		for _, section := range viewAnswer(t, h, nav).Sections {
			if section.Title == english.library {
				return section.Footer
			}
		}
		t.Fatal("the Steam page has no library section")
		return ""
	}
	if got := libraryFooter(); got != english.stale {
		t.Fatalf("stale library footer = %q, want %q", got, english.stale)
	}
	if f.hit(ownedPath) != 2 {
		t.Fatal("rendering a stale library started another refresh")
	}

	close(release)
	waitForCache(t, func() bool {
		return slices.Contains(invalidatedIDs(h), extensionID) && slices.Contains(invalidatedIDs(h), summaryID)
	})
	if got := libraryFooter(); got != "" {
		t.Fatalf("the cache label survived an unchanged successful refresh: %q", got)
	}
	if got := readLibrary(); got != fresh {
		t.Fatalf("a fresh library changed after an equal refresh: %s", got)
	}
}

func TestStorageBreakdownAndClearPreserveEssentialData(t *testing.T) {
	f := newFakeSteam(t, 10*time.Second)
	dir := t.TempDir()
	now, _ := syntheticClock()
	a := &app{}
	h := startCacheHost(t, a, f.http, f.key, dir, fmt.Sprintf(`{"steam_id":%q,"cache_max_mb":32}`, fixtureID), now)
	for _, err := range []error{
		a.backlog.Set(fixtureID, firstApp, BacklogEntry{Rating: 5, Note: "A local note"}),
		a.stores.targets.Set(fixtureID, WishlistTarget{AppID: firstApp, Currency: "USD", MaxUnits: 450, UpdatedAt: now()}),
		a.stores.cursors.MarkSent(fixtureID, wishlistPriceKind, "local-event", EventCursor{Window: "local-window", SentAt: now()}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	essential := map[string][]byte{}
	for _, name := range []string{"backlog.json", "wishlist-targets.json", "events.json"} {
		raw, err := os.ReadFile(filepath.Join(dir, storeDirectory, name))
		if err != nil {
			t.Fatal(err)
		}
		essential[name] = raw
	}

	baseline := checkCached(t, "profile", a.readPlayer(t.Context(), fixtureID, profileTTL, false))
	var reported storageStats
	if err := json.Unmarshal([]byte(toolAnswer(t, h, storageStatsName, "{}")), &reported); err != nil {
		t.Fatal(err)
	}
	if reported.CacheLimitBytes != 32<<20 || reported.CacheBytes <= 0 ||
		reported.TotalBytes != reported.CacheBytes+reported.EssentialBytes ||
		reported.Cache[accountCacheGroup].Files != 1 || reported.Essential["backlog"].Items != 1 ||
		reported.Essential["wishlist_targets"].Items != 1 || reported.Essential["inbox"].Items != 1 || f.hit(playerPath) != 1 {
		t.Fatalf("incorrect or network-backed storage breakdown: %+v", reported)
	}
	if part, ok := reported.Cache["friends_radar"]; !ok || part != (storagePart{}) {
		t.Fatalf("disabled radar should report an empty cache group: %+v", reported.Cache)
	}

	started, release := make(chan struct{}), make(chan struct{})
	defer syncClose(release)()
	f.handle(playerPath, func(w http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-release:
			_, _ = fmt.Fprintf(w, `{"response":{"players":[{"steamid":%q,"personaname":"Pre-clear Response","communityvisibilitystate":3}]}}`, fixtureID)
		case <-r.Context().Done():
		}
	})
	inFlight := make(chan reading[player], 1)
	go func() { inFlight <- a.readPlayer(t.Context(), fixtureID, profileTTL, true) }()
	receiveCache(t, started)
	if err := a.clearCache(); err != nil {
		t.Fatal(err)
	}
	close(release)
	receiveCache(t, inFlight)
	var got storageStats
	if err := json.Unmarshal([]byte(toolAnswer(t, h, storageStatsName, "{}")), &got); err != nil {
		t.Fatal(err)
	}
	if got.CacheBytes != 0 || got.EssentialBytes != reported.EssentialBytes {
		t.Fatalf("clear removed essential data or an old fetch repopulated the cache: %+v", got)
	}
	wantGroups := map[string]storagePart{
		"images": {}, "artwork_index": {}, "account_library": {}, "wishlist_prices": {},
		"achievements_news": {}, "public_store": {}, "friends_radar": {},
	}
	if !maps.Equal(got.Cache, wantGroups) {
		t.Fatalf("cleared cache should report all seven groups with zero usage: %+v", got.Cache)
	}
	for name, want := range essential {
		got, err := os.ReadFile(filepath.Join(dir, storeDirectory, name))
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("clear modified %s: %v", name, err)
		}
	}
	waitForCache(t, func() bool { return slices.Equal(invalidatedIDs(h), []string{""}) })

	f.handle(playerPath, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"response":{"players":[{"steamid":%q,"personaname":"Post-clear Response","communityvisibilitystate":3}]}}`, fixtureID)
	})
	if newData := checkCached(t, "post-clear profile", a.readPlayer(t.Context(), fixtureID, profileTTL, false)); newData.Name == baseline.Name || !strings.HasPrefix(newData.Name, "Post-clear") {
		t.Fatalf("clear reused an in-memory profile: %+v", newData)
	}
}

// Release the test server even when an assertion fails before the intended release.
func syncClose(ch chan struct{}) func() {
	return func() {
		select {
		case <-ch:
		default:
			close(ch)
		}
	}
}

func TestCacheDiskGlobalAndPerKindLRUEviction(t *testing.T) {
	dir := t.TempDir()
	d := newCacheDisk(dir, 24)
	a, b, c := "profile.json", "wishlist.json", cache.KeyedName("news", "a")
	for _, key := range []string{a, b} {
		d.Write(key, 0, []byte("0123456789"))
	}
	d.Touch(a, 0)
	d = newCacheDisk(dir, 24)
	d.Write(c, 0, []byte("0123456789"))
	if d.Read(b, 0) != nil || d.Read(a, 0) == nil || d.Read(c, 0) == nil || d.Size() != 20 {
		t.Fatal("the shared disk budget did not evict the least-recent file across resource types")
	}
	d = newCacheDisk(dir, 1<<20)
	var first, second string
	for i := range gameCacheSize {
		path := cache.KeyedName("news", fmt.Sprint(i))
		if i == 0 {
			first = path
		} else if i == 1 {
			second = path
		}
		d.Write(path, 0, []byte("fixture"))
	}
	d.Touch(first, 0)
	d.Write(cache.KeyedName("news", "new"), 0, []byte("fixture"))
	if d.Read(second, 0) != nil || d.Read(first, 0) == nil || cacheBreakdown(d)[gameCacheGroup].Files != gameCacheSize {
		t.Fatal("the per-kind bound did not retain the recently used game record")
	}
	if (config{}).cacheLimit() != 256<<20 || (config{CacheMaxMB: 2}).cacheLimit() != 32<<20 ||
		(config{CacheMaxMB: 2049}).cacheLimit() != 2048<<20 {
		t.Fatal("cache configuration bounds differ from the settings contract")
	}
}
