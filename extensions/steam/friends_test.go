package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestFriendsRadarOptIn(t *testing.T) {
	var source struct {
		Configuration struct {
			Properties struct {
				Radar struct {
					Type    string `json:"type"`
					Default *bool  `json:"default"`
				} `json:"friends_radar_enabled"`
			} `json:"properties"`
		} `json:"configuration"`
	}
	if err := json.Unmarshal(authorManifest, &source); err != nil {
		t.Fatal(err)
	}
	setting := source.Configuration.Properties.Radar
	if setting.Type != "boolean" || setting.Default == nil || *setting.Default {
		t.Fatal("the manifest must declare the radar as an off-by-default boolean")
	}
	for _, tc := range []struct {
		name, config, locale, hint string
		enabled                    bool
	}{
		{name: "default", locale: "zh-Hans", hint: "好友开黑雷达默认关闭，请在 Steam 扩展设置中开启"},
		{name: "disabled", config: `,"friends_radar_enabled":false`, locale: "en", hint: "Friends Radar is off by default. Enable it in the Steam extension settings."},
		{name: "enabled", config: `,"friends_radar_enabled":true`, locale: "en", enabled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeSteam(t, time.Second)
			var requests atomic.Int32
			client := steamHTTP(roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if !isArtworkLookup(r) {
					requests.Add(1)
				}
				return f.http.Transport.RoundTrip(r)
			}), time.Second)
			h := startFriendsHost(t, client, f.key, tc.locale, fmt.Sprintf(`{"steam_id":%q%s}`, fixtureID, tc.config), t.TempDir(), time.Now)
			var listed wire.ConnectorTools
			if err := h.Call("connector.tools.list", wire.ConnectorCallParams{Contribution: extensionID}, &listed); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{achievementHunterName, gameNewsName} {
				if !slices.ContainsFunc(listed.Tools, func(tool wire.ConnectorTool) bool { return tool.Name == name }) {
					t.Fatalf("%s must be listed independently of the friends radar setting", name)
				}
			}
			for _, name := range []string{"steam_friends_radar", "steam_coop_overlap"} {
				if shown := slices.ContainsFunc(listed.Tools, func(tool wire.ConnectorTool) bool { return tool.Name == name }); shown != tc.enabled {
					t.Fatalf("%s listed = %v, want %v", name, shown, tc.enabled)
				}
				if !tc.enabled {
					err := h.Call("connector.tools.call", wire.ConnectorCallParams{
						Contribution: extensionID, Name: name, Args: json.RawMessage(`{"unexpected":true}`),
					}, nil)
					if err == nil || !strings.Contains(err.Error(), tc.hint) {
						t.Fatalf("disabled %s: %v", name, err)
					}
				}
			}
			if n := requests.Load(); n != 0 {
				t.Fatalf("listing or calling disabled friends tools made %d Steam requests", n)
			}
			if !tc.enabled {
				v := viewAnswer(t, h, wire.UIParams{Contribution: extensionID, Locale: tc.locale})
				if slices.ContainsFunc(v.Sections, func(section wire.Section) bool {
					return section.Title == textFor(tc.locale).coopUI.friendsRadarTitle || section.Title == textFor(tc.locale).friendsPlaying
				}) || f.hit(playerPath) != 1 {
					t.Fatal("disabled radar changed the Steam navigation page")
				}
				// Artwork prewarming is independent of the five account and wishlist reads.
				if n := requests.Load(); n != 5 {
					t.Fatalf("disabled navigation made %d Steam requests, want the five baseline reads", n)
				}
			}
		})
	}
}

func startFriendsHost(t *testing.T, client *http.Client, key, locale, configJSON, dir string, now func() time.Time) *exttest.Host {
	t.Helper()
	t.Setenv("PERSONA_EXTENSION_DATA_DIR", dir)
	return exttest.StartWith(t, manifest, serveSteam(t, &app{}, client, now), func(p *wire.InitializeParams) {
		p.Config = json.RawMessage(configJSON)
		p.Secrets = map[string]string{keyName: key}
		p.Hub.Locale = locale
	})
}

func newFriendsClient(t *testing.T, key string, handler http.HandlerFunc) *http.Client {
	t.Helper()
	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)
	u, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	return steamHTTP(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodGet || req.URL.Scheme != "https" || req.URL.Host != apiHost {
			t.Error("friends read used an unexpected method or host")
			return nil, fmt.Errorf("unexpected Steam route")
		}
		wantKey := key
		switch req.URL.Path {
		case storeBrowsePath, wishlistPath, globalAchievementsPath, gameAchievementsPath, newsForAppPath:
			wantKey = ""
		}
		if req.Header.Get("X-WebAPI-Key") != wantKey || req.URL.Query().Has("key") ||
			req.Header.Get("Authorization") != "" || req.Header.Get("Cookie") != "" ||
			(key != "" && strings.Contains(req.URL.String(), key)) {
			t.Error("friends read used an unexpected credential")
			return nil, fmt.Errorf("unexpected Steam credential placement")
		}
		clone := req.Clone(req.Context())
		clone.URL.Scheme, clone.URL.Host = u.Scheme, u.Host
		return server.Client().Transport.RoundTrip(clone)
	}), time.Second)
}

func syntheticFriendID(n int) string {
	return strconv.FormatUint(steamIDBase+(1<<32)-100-uint64(n), 10)
}

func sendFriendList(t *testing.T, w http.ResponseWriter, r *http.Request, ids []string) {
	t.Helper()
	if q := r.URL.Query(); q.Get("steamid") != fixtureID || q.Get("relationship") != "friend" {
		t.Error("friends list did not use the current account and friend relationship filter")
	}
	friends := make([]map[string]string, 0, len(ids))
	for _, id := range ids {
		friends = append(friends, map[string]string{"steamid": id, "relationship": "friend"})
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"friendslist": map[string]any{"friends": friends}})
}

func TestFriendsRadarPresence(t *testing.T) {
	key := rand.Text()
	var clock atomic.Int64
	clock.Store(time.Now().Unix())
	now := func() time.Time { return time.Unix(clock.Load(), 0) }
	ids := make([]string, 104)
	for i := range ids {
		ids[i] = syntheticFriendID(i)
	}
	var listHits, presenceHits atomic.Int32
	var failList atomic.Bool
	client := newFriendsClient(t, key, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case vanityPath:
			if r.URL.Query().Get("vanityurl") != fixtureVanity {
				t.Error("friends radar tried to resolve an unexpected vanity ID")
			}
			_, _ = fmt.Fprintf(w, `{"response":{"success":1,"steamid":%q}}`, fixtureID)
		case friendListPath:
			listHits.Add(1)
			if failList.Load() {
				http.Error(w, key+ids[0], http.StatusServiceUnavailable)
				return
			}
			sendFriendList(t, w, r, append(slices.Clone(ids), ids[0], "invalid", fixtureID))
		case playerPath:
			if r.URL.Query().Get("steamids") == fixtureID {
				_, _ = fmt.Fprintf(w, `{"response":{"players":[{"steamid":%q,"communityvisibilitystate":3}]}}`, fixtureID)
				return
			}
			presenceHits.Add(1)
			batch := strings.Split(r.URL.Query().Get("steamids"), ",")
			if (len(batch) != 100 && len(batch) != 4) || slices.Contains(batch, fixtureID) {
				t.Error("player summaries received an unexpected batch")
			}
			players := make([]map[string]any, 0)
			for _, p := range []struct {
				index, visibility, state int
				name, game               string
			}{
				{10, 3, 0, "Offline Fixture", ""}, {7, 3, 3, "Away Fixture", ""}, {5, 3, 2, "Busy Fixture", ""},
				{3, 3, 1, "Online Fixture", ""}, {2, 1, 1, "Private Fixture", "Withheld fixture game"},
				{1, 3, 7, "Invisible Fixture", "Invisible fixture game"},
				{50, 3, 2, "B Playing Fixture", ""}, {0, 3, 1, "A Playing Fixture " + key, "Synthetic co-op game"},
			} {
				if !slices.Contains(batch, ids[p.index]) {
					continue
				}
				entry := map[string]any{"steamid": ids[p.index], "communityvisibilitystate": p.visibility, "personastate": p.state, "personaname": p.name}
				if p.game != "" || p.index == 50 {
					entry["gameid"], entry["gameextrainfo"] = appIDText(firstApp), p.game
				}
				players = append(players, entry)
			}
			players = append(players, map[string]any{"steamid": syntheticFriendID(900), "personaname": "Unrequested Fixture", "communityvisibilitystate": 3, "personastate": 1})
			_ = json.NewEncoder(w).Encode(map[string]any{"response": map[string]any{"players": players}})
		case recentPath:
			_, _ = fmt.Fprint(w, `{"response":{"total_count":0}}`)
		case ownedPath:
			_, _ = fmt.Fprint(w, `{"response":{"game_count":0}}`)
		case wishlistPath:
			_, _ = fmt.Fprint(w, `{"response":{"items":[]}}`)
		default:
			t.Error("unexpected friends radar route")
			http.NotFound(w, r)
		}
	})
	dir := t.TempDir()
	h := startFriendsHost(t, client, key, "en", fmt.Sprintf(`{"steam_id":%q,"friends_radar_enabled":true}`, fixtureVanity), dir, now)

	first := toolAnswer(t, h, friendsRadarTool, `{"limit":2}`)
	var radar struct {
		Friends      []player            `json:"friends"`
		InGame       []currentFriendGame `json:"in_game_now"`
		InGameCount  int                 `json:"in_game_count"`
		MatchedCount int                 `json:"matched_count"`
		FriendCount  int                 `json:"friend_count"`
		UnknownCount int                 `json:"presence_unknown_count"`
		NextOffset   int                 `json:"next_offset"`
	}
	if json.Unmarshal([]byte(first), &radar) != nil || len(radar.Friends) != 2 || radar.Friends[0].SteamID != ids[0] || radar.Friends[1].SteamID != ids[50] ||
		radar.InGameCount != 2 || radar.MatchedCount != 5 || radar.NextOffset != 2 || radar.FriendCount != len(ids) || radar.UnknownCount != len(ids)-7 ||
		len(radar.InGame) != 1 || radar.InGame[0].Count != 2 || radar.InGame[0].Game != "Synthetic co-op game" || len(radar.InGame[0].Friends) != 2 {
		t.Fatal("unexpected default friends ordering, pagination or in-game aggregation")
	}
	assertHidden(t, first, key, "Offline Fixture", "Withheld fixture game", "Unrequested Fixture", "Invisible fixture game")
	second := toolAnswer(t, h, friendsRadarTool, `{"offset":2,"online_only":false}`)
	if json.Unmarshal([]byte(second), &radar) != nil || len(radar.InGame) != 0 {
		t.Fatal("the in-game groups should cover the current page only")
	}
	var names []string
	for _, p := range radar.Friends {
		names = append(names, p.Name)
	}
	if !slices.Equal(names, []string{"Online Fixture", "Away Fixture", "Busy Fixture", "Invisible Fixture", "Offline Fixture", "Private Fixture"}) {
		t.Fatal("presence ordering did not place online, away/busy, offline and unknown friends in that order")
	}
	assertHidden(t, second, "Withheld fixture game", "Unrequested Fixture", "Invisible fixture game")
	contains(t, toolAnswer(t, h, friendsRadarTool, `{"in_game_only":true}`), `"matched_count":2`, `"limit":20`)

	if listHits.Load() != 1 || presenceHits.Load() != 2 {
		t.Fatal("friends reads were not batched and shared across tool calls")
	}
	// The enabled radar persists only the scoped roster and presence.
	for _, name := range []string{"vanity.json", "friend_list.json", "friend_state.json"} {
		info, err := os.Stat(filepath.Join(dir, cacheDirName, name))
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("missing private cache file %s: %v", name, err)
		}
	}
	nav := wire.UIParams{Contribution: extensionID, Locale: "zh-Hans"}
	view := viewAnswer(t, h, nav)
	section := findSectionByKey(view, "today-friends")
	if section == nil || section.Title != chinese.coopUI.friendsRadarTitle || len(section.Items) != 3 ||
		section.Items[0].Subtitle != "Synthetic co-op game" || section.Items[0].Action == nil ||
		section.Items[0].Action.ID != friendCoopPrefix+ids[0] ||
		section.Items[2].Title != "Online Fixture" ||
		listHits.Load() != 1 || presenceHits.Load() != 2 {
		t.Fatalf("the navigation summary did not use the cached, sorted active friends: %+v", section)
	}
	if !hasAction(view, gameNewsAction) {
		t.Fatal("the enabled radar hid the official updates entry")
	}
	clock.Add(int64(friendListTTL/time.Second) + 1)
	news := act(t, h, nav, view, gameNewsAction, nil)
	if news.Title != "近期官方更新" || listHits.Load() != 1 || presenceHits.Load() != 2 {
		t.Fatal("the official updates page did not open independently of expired friend data")
	}
	_ = viewAnswer(t, h, wire.UIParams{Contribution: summaryID, Size: wire.SizeCompact, Locale: "zh-Hans"})
	if listHits.Load() != 1 || presenceHits.Load() != 2 {
		t.Fatal("the overview card requested friend data after the cache expired")
	}
	contains(t, toolAnswer(t, h, friendsRadarTool, `{}`), `"in_game_count":2`)
	if listHits.Load() != 2 || presenceHits.Load() != 4 {
		t.Fatal("the roster and presence did not refresh after their freshness window")
	}
	clock.Add(int64(friendListTTL/time.Second) + 1)
	failList.Store(true)
	failed := toolAnswer(t, h, friendsRadarTool, `{}`)
	contains(t, failed, `"available":false`, `"steam_unavailable"`)
	assertHidden(t, failed, key, ids[0], "Synthetic co-op game")
	if listHits.Load() != 3 || presenceHits.Load() != 4 {
		t.Fatal("an expired friends list was reused during a failure")
	}
}

func TestFriendsRadarPrivateList(t *testing.T) {
	key := rand.Text()
	client := newFriendsClient(t, key, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != friendListPath {
			t.Error("a private list triggered another upstream read")
		}
		http.Error(w, key+syntheticFriendID(0), http.StatusUnauthorized)
	})
	h := startFriendsHost(t, client, key, "en", fmt.Sprintf(`{"steam_id":%q,"friends_radar_enabled":true}`, fixtureID), t.TempDir(), time.Now)
	got := toolAnswer(t, h, friendsRadarTool, `{}`)
	contains(t, got, `"available":false`, `"friends_list_unavailable"`, "Friends List visibility")
	assertHidden(t, got, key, syntheticFriendID(0))
	got = toolAnswer(t, h, coopOverlapTool, fmt.Sprintf(`{"friend_steam_id":%q}`, syntheticFriendID(0)))
	contains(t, got, `"available":false`, `"friends_list_unavailable"`)
	assertHidden(t, got, key, syntheticFriendID(0))
}

func callFriendsFixture(t *testing.T, a *app, name, args string) string {
	t.Helper()
	result, err := a.callTool(t.Context(), wire.ConnectorCallParams{Name: name, Args: json.RawMessage(args)})
	if err != nil || !json.Valid([]byte(result.Text)) {
		t.Fatalf("%s did not yield a structured result: %v", name, err)
	}
	return result.Text
}

func sendFriendGames(w http.ResponseWriter, games []game) {
	_ = json.NewEncoder(w).Encode(map[string]any{"response": map[string]any{"game_count": len(games), "games": games}})
}

func readCategoryBatch(t *testing.T, r *http.Request, wantCountry, wantLanguage string) []uint32 {
	t.Helper()
	var query struct {
		IDs []struct {
			AppID uint32 `json:"appid"`
		} `json:"ids"`
		Context struct {
			Country  string `json:"country_code"`
			Language string `json:"language"`
		} `json:"context"`
	}
	q := r.URL.Query()
	if err := json.Unmarshal([]byte(q.Get("input_json")), &query); err != nil || query.Context.Country != wantCountry ||
		query.Context.Language != wantLanguage || len(query.IDs) < 1 || len(query.IDs) > 50 || len(q) != 1 {
		t.Error("invalid anonymous Store category batch")
	}
	ids := make([]uint32, 0, len(query.IDs))
	for _, item := range query.IDs {
		ids = append(ids, item.AppID)
	}
	return ids
}

func sendFriendCategories(w http.ResponseWriter, ids []uint32, categories map[uint32][]int) {
	items := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		if tags, ok := categories[id]; ok {
			items = append(items, map[string]any{"appid": id, "success": 1, "categories": map[string]any{"supported_player_categoryids": tags}})
		}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"response": map[string]any{"store_items": items}})
}

func TestCoopOverlapMultiFriend(t *testing.T) {
	key := rand.Text()
	anna, boris, private, stranger := syntheticFriendID(0), syntheticFriendID(1), syntheticFriendID(2), syntheticFriendID(3)
	const ownOnly, subsetOnly = thirdApp + 1, thirdApp + 2
	var listHits, libraryHits, storeHits atomic.Int32
	client := newFriendsClient(t, key, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case friendListPath:
			listHits.Add(1)
			sendFriendList(t, w, r, []string{anna, boris, private})
		case ownedPath:
			libraryHits.Add(1)
			q := r.URL.Query()
			if q.Get("include_appinfo") != "1" || q.Get("include_played_free_games") != "1" {
				t.Error("shared library read did not request app and free-game data")
			}
			switch q.Get("steamid") {
			case fixtureID:
				sendFriendGames(w, []game{{AppID: firstApp, Name: "Fixture Rally " + key, PlaytimeForever: 100},
					{AppID: secondApp, Name: "Solo Fixture", PlaytimeForever: 300}, {AppID: thirdApp, Name: "Unlisted Fixture", PlaytimeForever: 20},
					{AppID: ownOnly, Name: "Own Only Fixture"}, {AppID: subsetOnly, Name: "Subset Fixture"}})
			case anna:
				sendFriendGames(w, []game{{AppID: firstApp, PlaytimeForever: 90}, {AppID: secondApp, PlaytimeForever: 200}, {AppID: thirdApp}, {AppID: subsetOnly}})
			case boris:
				sendFriendGames(w, []game{{AppID: firstApp, PlaytimeForever: 80}, {AppID: secondApp, PlaytimeForever: 100}, {AppID: thirdApp, PlaytimeForever: 1}})
			case private:
				_, _ = fmt.Fprint(w, `{"response":{}}`)
			default:
				t.Error("shared library read used an unverified SteamID")
				http.NotFound(w, r)
			}
		case storeBrowsePath:
			storeHits.Add(1)
			ids := readCategoryBatch(t, r, "US", "english")
			if slices.Contains(ids, ownOnly) || slices.Contains(ids, subsetOnly) {
				t.Error("Store queried games outside the intersection with all visible friends")
			}
			sendFriendCategories(w, ids, map[uint32][]int{firstApp: {2, 9, 38, 24}, secondApp: {2}})
		default:
			t.Error("direct ID overlap queried unexpected account data")
			http.NotFound(w, r)
		}
	})
	dir := t.TempDir()
	// Keep the optional discovery skill's startup files out of the persistence check.
	h := startFriendsHost(t, client, key, "en", fmt.Sprintf(`{"steam_id":%q,"country_code":"US","friends_radar_enabled":true,"discovery_tools_enabled":false}`, fixtureID), dir, time.Now)
	selection := fmt.Sprintf(`"friend_steam_ids":[%q,%q,%q,%q]`, anna, boris, private, stranger)
	first := toolAnswer(t, h, "steam_coop_overlap", `{`+selection+`,"limit":1}`)
	contains(t, first, `"available":true`, `"partial":true`, `"included_friend_count":2`, `"private_or_unavailable"`, `"not_verified"`,
		`"friend_game_details_unavailable"`, `"shared_count":3`, `"next_offset":2`, `"total_playtime":270`, `"everyone_played":true`, `"coop_support":"supported"`, "Online Co-op", "Shared/Split Screen", "Fixture Rally [redacted]")
	assertHidden(t, first, key, "Solo Fixture", "Unlisted Fixture", "Subset Fixture", "Own Only Fixture")
	second := toolAnswer(t, h, "steam_coop_overlap", `{`+selection+`,"offset":2,"limit":1}`)
	contains(t, second, `"coop_support":"unknown"`, `"everyone_played":false`, `"total_playtime":21`, "Unlisted Fixture")
	assertHidden(t, second, "next_offset", "Fixture Rally")
	all := toolAnswer(t, h, "steam_coop_overlap", `{`+selection+`,"coop_only":false,"limit":1}`)
	contains(t, all, `"coop_support":"not_listed"`, `"total_playtime":600`, `"next_offset":1`, "Solo Fixture")
	if listHits.Load() != 1 || libraryHits.Load() != 12 || storeHits.Load() != 3 {
		t.Fatal("overlap should reuse the roster and read only one library per verified account per call")
	}
	if files, err := os.ReadDir(filepath.Join(dir, cacheDirName)); err != nil || len(files) != 2 || files[0].Name() != "friend_list.json" || files[1].Name() != "store_browse" {
		t.Fatal("only the verified roster and public Store categories should persist across overlap calls")
	}
}

func TestCoopOverlapFriendSelection(t *testing.T) {
	key := rand.Text()
	match, sameA, sameB := syntheticFriendID(0), syntheticFriendID(1), syntheticFriendID(2)
	var hits, libraryHits atomic.Int32
	client := newFriendsClient(t, key, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch r.URL.Path {
		case friendListPath:
			sendFriendList(t, w, r, []string{match, sameA, sameB})
		case playerPath:
			_, _ = fmt.Fprintf(w, `{"response":{"players":[{"steamid":%q,"personaname":"Fixture Camp"},{"steamid":%q,"personaname":"Fixture Camp Two"},{"steamid":%q,"personaname":"fixture camp two"}]}}`, match, sameA, sameB)
		case ownedPath:
			libraryHits.Add(1)
			if id := r.URL.Query().Get("steamid"); id != fixtureID && id != match {
				t.Error("nickname lookup selected the wrong SteamID")
			}
			sendFriendGames(w, nil)
		default:
			t.Error("an empty library triggered an unexpected read")
			http.NotFound(w, r)
		}
	})
	h := startFriendsHost(t, client, key, "en", fmt.Sprintf(`{"steam_id":%q,"friends_radar_enabled":true}`, fixtureID), t.TempDir(), time.Now)
	for _, invalidArgs := range []string{
		`{}`, `{"friend_steam_id":"123"}`, `{"friend_steam_ids":[]}`, `{"friend_query":" "}`,
		`{"friend_query":"Fixture Camp","limit":51}`, `{"friend_query":"Fixture Camp","offset":-1}`,
		fmt.Sprintf(`{"friend_query":"Fixture Camp","friend_steam_id":%q}`, match),
		fmt.Sprintf(`{"friend_steam_ids":[%q,%q]}`, match, match),
		fmt.Sprintf(`{"friend_steam_ids":[%q,%q,%q,%q,%q,%q]}`, match, sameA, sameB, syntheticFriendID(3), syntheticFriendID(4), syntheticFriendID(5)),
	} {
		if err := h.Call("connector.tools.call", wire.ConnectorCallParams{Contribution: extensionID, Name: "steam_coop_overlap", Args: json.RawMessage(invalidArgs)}, nil); err == nil {
			t.Fatal("an invalid friend selector or page was accepted")
		}
	}
	if hits.Load() != 0 {
		t.Fatal("invalid overlap arguments made a Steam request")
	}
	contains(t, toolAnswer(t, h, "steam_coop_overlap", `{"friend_query":"camp"}`), `"available":false`, `"friend_name_not_found"`)
	contains(t, toolAnswer(t, h, "steam_coop_overlap", `{"friend_query":"Fixture Camp Two"}`), `"available":false`, `"friend_name_ambiguous"`)
	if libraryHits.Load() != 0 {
		t.Fatal("an unmatched or ambiguous nickname caused a library read")
	}
	contains(t, toolAnswer(t, h, "steam_coop_overlap", `{"friend_query":"   fIXture cAmp   "}`), `"available":true`, `"games":[]`, `"shared_count":0`, "Fixture Camp", match)
	if libraryHits.Load() != 2 {
		t.Fatal("an exact nickname should read only the selected friend's and current account's libraries")
	}
}

func TestCoopOverlapStoreScanLimit(t *testing.T) {
	key, friend := rand.Text(), syntheticFriendID(0)
	var storeHits, profileHits atomic.Int32
	const lastApp = thirdApp + 200
	games := make([]game, 151)
	for i := range games {
		games[i] = game{AppID: lastApp - uint32(len(games)-1-i)}
	}
	client := newFriendsClient(t, key, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case friendListPath:
			sendFriendList(t, w, r, []string{friend})
		case ownedPath:
			sendFriendGames(w, games)
		case playerPath:
			profileHits.Add(1)
			if r.URL.Query().Get("steamids") != fixtureID {
				t.Error("co-op Store metadata used a friend's region")
			}
			_, _ = fmt.Fprintf(w, `{"response":{"players":[{"steamid":%q,"communityvisibilitystate":3,"loccountrycode":"GB"}]}}`, fixtureID)
		case storeBrowsePath:
			storeHits.Add(1)
			ids := readCategoryBatch(t, r, "GB", "english")
			categories := make(map[uint32][]int, len(ids))
			for _, id := range ids {
				categories[id] = []int{2}
				if id == lastApp {
					categories[id] = []int{1}
				}
			}
			sendFriendCategories(w, ids, categories)
		default:
			t.Error("store-scan fixture received an unexpected endpoint")
			http.NotFound(w, r)
		}
	})
	h := startFriendsHost(t, client, key, "en", fmt.Sprintf(`{"steam_id":%q,"friends_radar_enabled":true}`, fixtureID), t.TempDir(), time.Now)
	first := toolAnswer(t, h, coopOverlapTool, fmt.Sprintf(`{"friend_steam_id":%q,"limit":50}`, friend))
	contains(t, first, `"games":[]`, `"next_offset":150`, `"shared_count":151`, `"limit":50`)
	if storeHits.Load() != 3 {
		t.Fatal("a checked page exceeded the Store request budget")
	}
	second := toolAnswer(t, h, coopOverlapTool, fmt.Sprintf(`{"friend_steam_id":%q,"offset":150}`, friend))
	contains(t, second, `"coop_support":"supported"`, appIDText(lastApp), `"offset":150`, `"limit":20`)
	assertHidden(t, second, "next_offset")
	if storeHits.Load() != 4 || profileHits.Load() != 1 {
		t.Fatal("the final Store scan exceeded its cursor window or failed to reuse the account's region")
	}
}

func TestFriendsPresenceSlowBatchRetainsOtherSummaries(t *testing.T) {
	key := rand.Text()
	ids := make([]string, (steamConcurrency+1)*friendBatchSize)
	for i := range ids {
		ids[i] = syntheticFriendID(i)
	}
	started := make(chan struct{}, steamConcurrency+1)
	release := make(chan struct{})
	client := newFriendsClient(t, key, func(w http.ResponseWriter, r *http.Request) {
		apps := strings.Split(r.URL.Query().Get("steamids"), ",")
		if r.URL.Path != playerPath || len(apps) != friendBatchSize {
			t.Error("friends presence did not use bounded GetPlayerSummaries batches")
			return
		}
		started <- struct{}{}
		if apps[0] == ids[0] {
			<-r.Context().Done()
			return
		}
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		players := make([]map[string]any, 0, len(apps))
		for _, id := range apps {
			players = append(players, map[string]any{"steamid": id, "communityvisibilitystate": 3, "personastate": 1})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"response": map[string]any{"players": players}})
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	result := make(chan reading[[]player], 1)
	start := time.Now()
	go func() {
		players, issue := (steamClient{http: client, key: key}).friendsPresence(ctx, ids)
		result <- reading[[]player]{Data: players, Issue: issue}
	}()
	for range steamConcurrency {
		select {
		case <-started:
		case <-time.After(time.Second):
			t.Fatal("friend summary batches did not start concurrently")
		}
	}
	close(release)
	got := <-result
	if elapsed := time.Since(start); elapsed > 3*time.Second || got.Issue != problemTimeout || got.Data == nil || len(*got.Data) != len(ids)-friendBatchSize {
		t.Fatalf("a hung summary batch lost other results or used the request budget: elapsed=%s issue=%s", elapsed, got.Issue)
	}
}

func TestCoopOverlapSlowLibraryKeepsOtherFriendsAndStoreNames(t *testing.T) {
	key := rand.Text()
	friends := make([]string, maxOverlapFriends)
	for i := range friends {
		friends[i] = syntheticFriendID(i)
	}
	client := newFriendsClient(t, key, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case friendListPath:
			sendFriendList(t, w, r, friends)
		case ownedPath:
			id := r.URL.Query().Get("steamid")
			if id == friends[0] {
				<-r.Context().Done()
				return
			}
			if id != fixtureID && !slices.Contains(friends, id) {
				t.Error("looked up an unverified library")
			}
			sendFriendGames(w, []game{{AppID: firstApp, PlaytimeForever: 5}})
		case storeBrowsePath:
			if !slices.Equal(readCategoryBatch(t, r, "US", "english"), []uint32{firstApp}) {
				t.Error("StoreBrowse received other games than the surviving intersection")
			}
			_, _ = fmt.Fprintf(w, `{"response":{"store_items":[{"appid":%d,"success":1,"name":"Shared Store name","categories":{"supported_player_categoryids":[38]}}]}}`, firstApp)
		default:
			t.Error("unexpected overlap endpoint")
		}
	})
	h := startFriendsHost(t, client, key, "en", fmt.Sprintf(`{"steam_id":%q,"country_code":"US","friends_radar_enabled":true}`, fixtureID), t.TempDir(), time.Now)
	args, _ := json.Marshal(map[string]any{"friend_steam_ids": friends})
	start := time.Now()
	got := toolAnswer(t, h, coopOverlapTool, string(args))
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("a hung peer library took %s", elapsed)
	}
	contains(t, got, `"partial":true`, `"included_friend_count":4`, `"code":"timeout"`, `"total_playtime":25`, `"coop_support":"supported"`, "Shared Store name")
}

func TestFriendsPresenceReusesStaleDataForTheSameRoster(t *testing.T) {
	key := rand.Text()
	friend, replacement := syntheticFriendID(0), syntheticFriendID(1)
	var stage atomic.Int32
	now, advance := syntheticClock()
	client := newFriendsClient(t, key, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case friendListPath:
			id := friend
			if stage.Load() == 2 {
				id = replacement
			}
			sendFriendList(t, w, r, []string{id})
		case playerPath:
			if stage.Load() != 0 {
				<-r.Context().Done()
				return
			}
			_, _ = fmt.Fprintf(w, `{"response":{"players":[{"steamid":%q,"personaname":"Fixture Friend","communityvisibilitystate":3,"personastate":1}]}}`, friend)
		default:
			t.Error("unexpected friends endpoint")
		}
	})
	client.Timeout = 250 * time.Millisecond
	h := startFriendsHost(t, client, key, "en", fmt.Sprintf(`{"steam_id":%q,"friends_radar_enabled":true}`, fixtureID), t.TempDir(), now)
	fetchedAt := now()
	contains(t, toolAnswer(t, h, friendsRadarTool, `{}`), "Fixture Friend")
	advance(friendStateTTL + time.Second)
	stage.Store(1)
	contains(t, toolAnswer(t, h, friendsRadarTool, `{}`), `"available":true`, "Fixture Friend", `"stale":true`, `"code":"timeout"`,
		fmt.Sprintf(`"as_of":%q`, fetchedAt.Format(time.RFC3339)))
	advance(friendListTTL + time.Second)
	stage.Store(2)
	got := toolAnswer(t, h, friendsRadarTool, `{}`)
	contains(t, got, `"available":false`, `"code":"timeout"`)
	assertHidden(t, got, "Fixture Friend", friend, `"stale":true`)
}

func TestFriendsRadarRefreshConfirmsVanityOwner(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	now, _ := syntheticClock()
	a := &app{}
	startCacheHost(t, a, f.http, f.key, t.TempDir(), fmt.Sprintf(`{"steam_id":%q,"friends_radar_enabled":true}`, fixtureVanity), now)
	oldFriend, newFriend := syntheticFriendID(0), syntheticFriendID(1)
	f.handle(friendListPath, func(w http.ResponseWriter, r *http.Request) {
		friend := oldFriend
		if r.URL.Query().Get("steamid") == fixtureID2 {
			friend = newFriend
		}
		_, _ = fmt.Fprintf(w, `{"friendslist":{"friends":[{"steamid":%q,"relationship":"friend"}]}}`, friend)
	})
	checkRoster := func(refresh bool, wantOwner, wantFriend string) {
		t.Helper()
		id, roster := a.readFriendRoster(t.Context(), true, refresh)
		list := checkCached(t, "friend list", roster)
		if id != wantOwner || !slices.Equal(list.IDs, []string{wantFriend}) {
			t.Fatalf("refresh=%t: owner %q and roster %v, want %q and [%s]", refresh, id, list.IDs, wantOwner, wantFriend)
		}
	}
	checkRoster(false, fixtureID, oldFriend)
	f.reply(vanityPath, http.StatusOK, fmt.Sprintf(`{"response":{"success":1,"steamid":%q}}`, fixtureID2))
	checkRoster(false, fixtureID, oldFriend)
	checkRoster(true, fixtureID2, newFriend)
	if f.hit(vanityPath) != 2 || f.hit(friendListPath) != 2 {
		t.Fatal("manual refresh did not fetch the new vanity mapping and roster once")
	}
}
