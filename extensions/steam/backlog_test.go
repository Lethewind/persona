package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func markAnswer(t *testing.T, h *exttest.Host, appID uint32, fields string) string {
	t.Helper()
	return toolAnswer(t, h, "steam_backlog_mark", fmt.Sprintf(`{"appid":%d,%s}`, appID, fields))
}

func TestBacklogKeyPersistence(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	dir := t.TempDir()
	h := startTestHost(t, f, fixtureVanity, "", dir)
	contains(t, markAnswer(t, h, firstApp, `"status":"queued","note":"Play next","tags":["solo"]`),
		`"available":true`, `"status":"queued"`, `"note":"Play next"`, `"tags":["solo"]`)
	if f.hit(vanityPath) != 1 || f.hit(playerPath) != 0 || f.hit(ownedPath) != 0 || f.hit(recentPath) != 0 {
		t.Fatal("marking a vanity name should only resolve its current SteamID")
	}
	path := filepath.Join(dir, storeDirectory, "backlog.json")
	raw, err := os.ReadFile(path)
	requireStoreOK(t, err)
	contains(t, string(raw), fixtureID+"/"+appIDText(firstApp), `"note":"Play next"`)
	assertHidden(t, string(raw), f.key, fixtureVanity, "Synthetic Adventure")

	other := startTestHost(t, f, fixtureID2, "", dir)
	contains(t, markAnswer(t, other, firstApp, `"status":"dropped"`), `"status":"dropped"`)
	reopened := startTestHost(t, f, fixtureID, "", dir)
	contains(t, markAnswer(t, reopened, firstApp, `"status":"playing"`),
		`"status":"playing"`, `"note":"Play next"`, `"tags":["solo"]`)
	contains(t, markAnswer(t, reopened, firstApp, `"status":"paused","note":"","tags":[]`), `"status":"paused"`)
	if got, ok, err := NewBacklogStore(dir).Get(fixtureID, firstApp); err != nil || !ok || got.Note != "" || len(got.Tags) != 0 {
		t.Fatalf("explicit empty fields did not clear note and tags: %+v, %t, %v", got, ok, err)
	}
	contains(t, markAnswer(t, reopened, firstApp, `"clear":true`), `"available":true`, `"annotation":null`)
	if got, ok, err := NewBacklogStore(dir).Get(fixtureID2, firstApp); err != nil || !ok || got.Status != BacklogDropped {
		t.Fatalf("the other SteamID's annotation changed: %+v, %t, %v", got, ok, err)
	}
	if _, ok, err := NewBacklogStore(dir).Get(fixtureID, firstApp); err != nil || ok {
		t.Fatalf("cleared annotation still exists: %t, %v", ok, err)
	}
	if f.hit(playerPath) != 0 || f.hit(ownedPath) != 0 || f.hit(recentPath) != 0 {
		t.Fatal("numeric SteamID marking contacted Steam")
	}

	// A cached vanity resolution can still point to the former account.
	contains(t, toolAnswer(t, h, "steam_backlog_summary", "{}"), `"available":true`)
	f.reply(vanityPath, http.StatusServiceUnavailable, "synthetic outage")
	contains(t, markAnswer(t, h, firstApp, `"status":"completed"`), `"available":false`, string(problemNetwork))
	f.reply(vanityPath, http.StatusOK, fmt.Sprintf(`{"response":{"success":1,"steamid":%q}}`, fixtureID2))
	contains(t, markAnswer(t, h, firstApp, `"status":"queued"`), `"status":"queued"`)
	if got, ok, err := NewBacklogStore(dir).Get(fixtureID2, firstApp); err != nil || !ok || got.Status != BacklogQueued {
		t.Fatalf("vanity editing did not follow the current SteamID: %+v, %t, %v", got, ok, err)
	}
	if _, ok, err := NewBacklogStore(dir).Get(fixtureID, firstApp); err != nil || ok {
		t.Fatalf("vanity editing wrote to a stale SteamID: %t, %v", ok, err)
	}
}

func TestBacklogRatingToolsAndLibrarySync(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	dir := t.TempDir()
	a := &app{}
	h := startInboxTestHost(t, f, a, time.Now, dir, "en", `"inbox_events_enabled":false`)
	contains(t, markAnswer(t, h, firstApp, `"status":"queued","rating":4,"note":"Play next","tags":["solo"]`),
		`"status":"queued"`, `"rating":4`, `"note":"Play next"`, `"tags":["solo"]`, `"updated_at":"`)
	contains(t, markAnswer(t, h, firstApp, `"rating":5`), `"rating":5`, `"status":"queued"`, `"note":"Play next"`, `"tags":["solo"]`)
	ratingOnly := markAnswer(t, h, secondApp, `"rating":1`)
	contains(t, ratingOnly, `"rating":1`, `"updated_at":"`)
	assertHidden(t, ratingOnly, `"status"`, `"note"`, `"tags"`)
	noteOnly := markAnswer(t, h, thirdApp, `"note":"Try with a controller"`)
	contains(t, noteOnly, `"note":"Try with a controller"`, `"updated_at":"`)
	assertHidden(t, noteOnly, `"status"`, `"rating"`, `"tags"`)
	beforeRefresh, ok, err := NewBacklogStore(dir).Get(fixtureID, firstApp)
	if err != nil || !ok || beforeRefresh.UpdatedAt.IsZero() {
		t.Fatalf("expected saved annotation with updated_at: %+v, %t, %v", beforeRefresh, ok, err)
	}
	if steamRequests(f) != 0 {
		t.Fatal("marking with a numeric SteamID contacted Steam")
	}
	query := fmt.Sprintf(`{"query":%q}`, appIDText(firstApp))
	library := toolAnswer(t, h, "steam_library", query)
	contains(t, library, `"rating":5`)
	assertHidden(t, library, "last_played_at", "Play next", "solo")
	seedBacklogGames(t, f, []game{
		{AppID: firstApp, Name: "Synthetic Adventure", PlaytimeForever: 210, RtimeLastPlayed: 1735776000},
		{AppID: secondApp, Name: "Zeta Rally", PlaytimeForever: 600},
	}, []game{}, 2)
	ctx := t.Context()
	p := a.account(ctx, profileTTL, false)
	if r := a.ownedGames(ctx, p, true); r.Issue != "" || r.Data == nil || f.hit(ownedPath) != 2 {
		t.Fatalf("could not refresh the owned games fixture: %+v", r)
	}
	if got, ok, err := NewBacklogStore(dir).Get(fixtureID, firstApp); err != nil || !ok || !reflect.DeepEqual(got,
		BacklogEntry{Status: BacklogQueued, Rating: 5, Note: "Play next", Tags: []string{"solo"}, UpdatedAt: beforeRefresh.UpdatedAt}) {
		t.Fatalf("library refresh changed a manual annotation: %+v, %t, %v", got, ok, err)
	}
	for _, tc := range []struct{ tool, args string }{
		{"steam_library", query},
		{"steam_backlog_summary", `{"status":"queued"}`},
		{"steam_pick_game", `{"tag":"solo"}`},
		{"steam_tonight_pick", `{"tag":"solo"}`},
	} {
		contains(t, toolAnswer(t, h, tc.tool, tc.args), `"rating":5`, `"last_played_at":"2025-01-02T00:00:00Z"`)
	}
	contains(t, toolAnswer(t, h, "steam_backlog_summary", `{"limit":20}`), `"rating":1`)
	contains(t, markAnswer(t, h, firstApp, `"status":"playing"`), `"rating":5`, `"status":"playing"`)
	cleared := markAnswer(t, h, firstApp, `"rating":0`)
	contains(t, cleared, `"status":"playing"`, `"note":"Play next"`, `"tags":["solo"]`)
	assertHidden(t, cleared, `"rating"`)
	assertHidden(t, toolAnswer(t, h, "steam_library", query), `"rating"`)
	contains(t, markAnswer(t, h, firstApp, `"rating":5`), `"rating":5`)
	contains(t, markAnswer(t, h, firstApp, `"clear":true`), `"annotation":null`)
	contains(t, markAnswer(t, h, secondApp, `"rating":0`), `"annotation":null`)
	contains(t, markAnswer(t, h, thirdApp, `"note":""`), `"annotation":null`)
	if marks, err := NewBacklogStore(dir).List(fixtureID); err != nil || len(marks) != 0 {
		t.Fatalf("empty annotations were retained: %+v, %v", marks, err)
	}
}

func seedBacklogGames(t *testing.T, f *fakeSteam, owned, recent []game, ownedCount int) {
	t.Helper()
	for _, fixture := range []struct {
		path, countKey string
		count          int
		games          []game
	}{
		{ownedPath, "game_count", ownedCount, owned},
		{recentPath, "total_count", len(recent), recent},
	} {
		raw, err := json.Marshal(map[string]any{"response": map[string]any{
			fixture.countKey: fixture.count,
			"games":          fixture.games,
		}})
		if err != nil {
			t.Fatal(err)
		}
		f.reply(fixture.path, http.StatusOK, string(raw))
	}
}

func TestBacklogSummaryBucketsAndPagination(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	seedBacklogGames(t, f, []game{
		{AppID: firstApp, Name: "A Unopened"},
		{AppID: firstApp + 1, Name: "B One Minute", PlaytimeForever: 1},
		{AppID: firstApp + 2, Name: "C Almost Two Hours", PlaytimeForever: 119},
		{AppID: firstApp + 3, Name: "D Two Hours", PlaytimeForever: 120},
		{AppID: firstApp + 4, Name: "E Just Under Twenty Hours", PlaytimeForever: 1199},
		{AppID: firstApp + 5, Name: "F Twenty Hours", PlaytimeForever: 1200},
		{AppID: firstApp + 6, Name: "G Finished"},
		{AppID: firstApp + 7, Name: "H Dropped"},
		{AppID: firstApp + 8, Name: "I Unopened"},
	}, []game{
		{AppID: firstApp + 2, Playtime2Weeks: 10},
		{AppID: firstApp + 5, Playtime2Weeks: 55},
		{AppID: firstApp + 9, Playtime2Weeks: 90}, // Activity outside the owned library.
	}, 11)
	dir := t.TempDir()
	store := NewBacklogStore(dir)
	for i, status := range map[uint32]BacklogStatus{
		0: BacklogQueued, 2: BacklogPaused, 3: BacklogUnplayed, 4: BacklogPlaying,
		6: BacklogCompleted, 7: BacklogDropped, 9: BacklogPlaying,
	} {
		requireStoreOK(t, store.Set(fixtureID, firstApp+i, BacklogEntry{Status: status}))
	}
	h := startTestHost(t, f, fixtureID, "", dir)
	raw := toolAnswer(t, h, "steam_backlog_summary", "{}")
	var summary struct {
		Available  bool
		Counts     map[string]int
		Games      json.RawMessage
		OwnedCount int `json:"owned_game_count"`
		Analyzed   int `json:"analyzed_game_count"`
		Truncated  bool
	}
	if err := json.Unmarshal([]byte(raw), &summary); err != nil {
		t.Fatal(err)
	}
	want := map[string]int{
		"never_played": 2, "tried_under_2h": 2, "playing": 3, "long_term": 1,
		"queued": 1, "paused": 1, "completed": 1, "dropped": 1,
	}
	if !summary.Available || !reflect.DeepEqual(summary.Counts, want) || summary.Games != nil ||
		summary.OwnedCount != 11 || summary.Analyzed != 9 || !summary.Truncated {
		t.Fatalf("unexpected counts-only summary: %s", raw)
	}

	contains(t, toolAnswer(t, h, "steam_backlog_summary", `{"bucket":"playing","limit":1,"offset":1}`),
		`"matched_count":3`, `"next_offset":2`, "E Just Under Twenty Hours")
	contains(t, toolAnswer(t, h, "steam_backlog_summary", `{"status":"playing"}`),
		`"matched_count":1`, "E Just Under Twenty Hours")
	contains(t, toolAnswer(t, h, "steam_backlog_summary", `{"status":"unplayed"}`),
		`"matched_count":1`, "D Two Hours")
	contains(t, toolAnswer(t, h, "steam_backlog_summary", `{"bucket":"tried_under_2h","status":"paused"}`),
		`"matched_count":1`, "C Almost Two Hours", `"playtime_2weeks":10`, `"status":"paused"`)
	contains(t, toolAnswer(t, h, "steam_backlog_summary", `{"bucket":"long_term","offset":20000}`),
		`"matched_count":1`, `"games":[]`)
}

func TestTonightPicksUseMoodTimeAndFilters(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	seedBacklogGames(t, f, []game{
		{AppID: firstApp, Name: "Campaign", PlaytimeForever: 3000},
		{AppID: firstApp + 1, Name: "Arcade", PlaytimeForever: 75},
		{AppID: firstApp + 2, Name: "Queued"},
		{AppID: firstApp + 3, Name: "Hidden Café", PlaytimeForever: 45},
		{AppID: firstApp + 4, Name: "Completed", PlaytimeForever: 150},
		{AppID: firstApp + 5, Name: "Dropped"},
		{AppID: firstApp + 6, Name: "Unopened"},
		{AppID: firstApp + 7, Name: "Long Session", PlaytimeForever: 230},
	}, []game{
		{AppID: firstApp, Playtime2Weeks: 110},
		{AppID: firstApp + 1, Playtime2Weeks: 20},
		{AppID: firstApp + 4, Playtime2Weeks: 5},
		{AppID: firstApp + 7, Playtime2Weeks: 65},
	}, 8)
	dir := t.TempDir()
	store := NewBacklogStore(dir)
	for i, entry := range map[uint32]BacklogEntry{
		0: {Status: BacklogPlaying, Note: "Private campaign note", Tags: []string{"Solo"}},
		2: {Status: BacklogQueued},
		3: {Status: BacklogPaused, Tags: []string{" Solo "}},
		4: {Status: BacklogCompleted, Tags: []string{"Solo"}},
		5: {Status: BacklogDropped, Tags: []string{"Solo"}},
	} {
		requireStoreOK(t, store.Set(fixtureID, firstApp+i, entry))
	}
	h := startTestHost(t, f, fixtureID, "", dir)
	for _, tc := range []struct{ args, first, reason string }{
		{`{"available_minutes":30,"mood":"quick_session","limit":1}`, "Arcade", english.backlog.pickTime},
		{`{"available_minutes":120,"mood":"quick_session","limit":1}`, "Campaign", joinText(english.backlog.pickTime, english.backlog.pickTags)},
		{`{"mood":"continue_playing","limit":1}`, "Campaign", joinText(english.backlog.pickPlaying, english.backlog.pickTags)},
		{`{"mood":"clear_backlog","limit":1}`, "Queued", english.backlog.pickQueued},
		{`{"mood":"hidden_gem","limit":1}`, "Hidden Café", joinText(english.backlog.pickTried, english.backlog.pickTags)},
		{`{"mood":"any","tag":" solo ","query":"cAFÉ","limit":1}`, "Hidden Café", joinText(english.backlog.pickTried, english.backlog.pickTags)},
		{`{"include_completed":true,"query":"Completed","limit":1}`, "Completed", joinText(english.backlog.pickCompleted, english.backlog.pickTags)},
	} {
		raw := toolAnswer(t, h, "steam_tonight_pick", tc.args)
		var reply struct {
			Available bool
			Picks     []tonightPick
		}
		if err := json.Unmarshal([]byte(raw), &reply); err != nil || !reply.Available || len(reply.Picks) != 1 ||
			reply.Picks[0].Name != tc.first || reply.Picks[0].Reason != tc.reason {
			t.Errorf("args %s gave %s, want %s with reason %q", tc.args, raw, tc.first, tc.reason)
		}
		assertHidden(t, raw, "Private campaign note", `"tags"`, `"note"`, `"score"`)
	}
	raw := toolAnswer(t, h, "steam_tonight_pick", "{}")
	var defaults struct {
		AvailableMinutes int `json:"available_minutes"`
		Mood             string
		Picks            []tonightPick
	}
	if err := json.Unmarshal([]byte(raw), &defaults); err != nil || len(defaults.Picks) != 5 ||
		defaults.Mood != "any" || defaults.AvailableMinutes != 60 {
		t.Fatalf("unexpected recommendation defaults: %s", raw)
	}
	assertHidden(t, raw, "Completed", "Dropped")
	contains(t, toolAnswer(t, h, "steam_tonight_pick", `{"include_completed":true,"query":"Dropped"}`), `"picks":[]`)
}

func TestTonightPersonalSignals(t *testing.T) {
	fake := newFakeSteam(t, time.Second)
	games := []game{{AppID: 501, Name: "A low"}, {AppID: 502, Name: "B neutral"}, {AppID: 503, Name: "C one match"},
		{AppID: 504, Name: "D two matches"}, {AppID: 505, Name: "E favorite"}, {AppID: 506, Name: "Recent", PlaytimeForever: 60}}
	seedBacklogGames(t, fake, games, []game{{AppID: 506, Playtime2Weeks: 60}}, len(games))
	dir := t.TempDir()
	store := NewBacklogStore(dir)
	for appID, entry := range map[uint32]BacklogEntry{
		501: {Rating: 1, Tags: []string{"avoid"}}, 502: {Rating: 3, Tags: []string{"avoid"}},
		503: {Tags: []string{"solo", "SOLO"}}, 504: {Tags: []string{" Solo ", "deck"}},
		505: {Rating: 5, Tags: []string{"Solo", "solo"}}, 506: {Status: BacklogCompleted, Tags: []string{"Deck"}},
	} {
		requireStoreOK(t, store.Set(fixtureID, appID, entry))
	}
	application := &app{}
	host := startCacheHost(t, application, fake.http, fake.key, dir, fmt.Sprintf(`{"steam_id":%q}`, fixtureID), time.Now)
	result := readDiscoveryResult[struct{ Picks []tonightPick }](t, host, tonightPickTool, `{}`)
	for index, id := range []uint32{505, 504, 503, 502, 501} {
		pick := result.Picks[index]
		if pick.AppID != id || strings.Contains(pick.Reason, english.backlog.pickTags) != (id == 503 || id == 504) ||
			strings.Contains(pick.Reason, "5★") != (id == 505) {
			t.Fatalf("unexpected preference rank or explanation: %+v", result.Picks)
		}
	}
	for _, version := range []int{12, 15} {
		nav := dslNav(version, "zh-Hans")
		today := viewAnswer(t, host, nav)
		view := detailActionView(t, application, nav, today, tonightAction, nil)
		requireStoreOK(t, checkDSLVersion(view, version))
		rows := componentRows(view.Sections[1])
		contains(t, rows[0].Subtitle, "5★")
		contains(t, rows[1].Subtitle, chinese.backlog.pickTags)
		contains(t, findComponentByKey(today, "today-tonight-505").Subtitle, "5★")
		if version == 15 {
			model, err := json.Marshal(view.Model)
			requireStoreOK(t, err)
			if view.Model == nil || len(model) > 1024 || countWireSectionItems(view.Sections) > v15LocalMultiTabItemBudget {
				t.Fatalf("local recommendation budget exceeded: %s", model)
			}
			assertHidden(t, string(model), "solo", "deck", "rating")
		}
	}
}

func TestBacklogRejectsInvalidArgumentsBeforeRequestsOrWrites(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	dir := t.TempDir()
	h := startTestHost(t, f, fixtureVanity, "", dir)
	for _, tc := range []struct{ name, args string }{
		{"steam_backlog_summary", `{"bucket":"discarded"}`},
		{"steam_backlog_summary", `{"status":"never_played"}`},
		{"steam_backlog_summary", `{"offset":20001}`},
		{"steam_backlog_summary", `{"limit":51}`},
		{"steam_backlog_mark", `{"appid":0,"status":"playing"}`},
		{"steam_backlog_mark", `{"appid":4294967296,"status":"playing"}`},
		{"steam_backlog_mark", `{"appid":42}`},
		{"steam_backlog_mark", `{"appid":42,"status":"unknown"}`},
		{"steam_backlog_mark", `{"appid":42,"status":""}`},
		{"steam_backlog_mark", `{"appid":42,"rating":-1}`},
		{"steam_backlog_mark", `{"appid":42,"rating":6}`},
		{"steam_backlog_mark", `{"appid":42,"rating":2.5}`},
		{"steam_backlog_mark", `{"appid":42,"rating":"3"}`},
		{"steam_backlog_mark", `{"appid":42,"rating":0,"clear":true}`},
		{"steam_backlog_mark", `{"appid":42,"status":"playing","clear":true}`},
		{"steam_backlog_mark", `{"appid":42,"note":"x","clear":true}`},
		{"steam_backlog_mark", `{"appid":42,"status":"playing","tags":[" "]}`},
		{"steam_backlog_mark", `{"appid":42,"status":"playing","tags":["a","b","c","d","e","f","g","h","i"]}`},
		{"steam_backlog_mark", fmt.Sprintf(`{"appid":42,"status":"queued","note":%q}`, strings.Repeat("测", 241))},
		{"steam_backlog_mark", fmt.Sprintf(`{"appid":42,"status":"queued","tags":[%q]}`, strings.Repeat("测", 33))},
		{"steam_backlog_mark", fmt.Sprintf(`{"appid":42,"status":"playing","steam_id":%q}`, fixtureID2)},
		{"steam_tonight_pick", `{"mood":"coop"}`},
		{"steam_tonight_pick", `{"available_minutes":0}`},
		{"steam_tonight_pick", `{"available_minutes":1441}`},
		{"steam_tonight_pick", `{"limit":21}`},
		{"steam_tonight_pick", `{"tag":" "}`},
		{"steam_tonight_pick", fmt.Sprintf(`{"query":%q}`, strings.Repeat("测", 101))},
		{"steam_tonight_pick", `{"include_completed":"yes"}`},
	} {
		var e *ext.Error
		err := h.Call("connector.tools.call", wire.ConnectorCallParams{Contribution: extensionID, Name: tc.name, Args: json.RawMessage(tc.args)}, nil)
		if !errors.As(err, &e) || e.Code != "invalid" {
			t.Errorf("%s accepted %s: %v", tc.name, tc.args, err)
		}
	}
	if f.hit(vanityPath) != 0 || f.hit(playerPath) != 0 || f.hit(ownedPath) != 0 || f.hit(recentPath) != 0 {
		t.Fatal("invalid backlog input triggered an upstream request")
	}
	if _, err := os.Stat(filepath.Join(dir, storeDirectory)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("invalid input created local storage: %v", err)
	}
}

func TestBacklogViewStatusActions(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	f.handle(newsForAppPath, func(w http.ResponseWriter, r *http.Request) {
		app := r.URL.Query().Get("appid")
		_, _ = fmt.Fprintf(w, `{"appnews":{"appid":%s,"newsitems":[
			{"gid":%q,"date":1720000000,"title":"Fixture Patch","feedname":"steam_community_announcements"}]}}`, app, app)
	})
	dir := t.TempDir()
	h := startTestHost(t, f, fixtureID, "", dir)
	nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: "zh-Hans"}
	overview := viewAnswer(t, h, nav)
	markAnswer(t, h, firstApp, `"status":"queued","note":"合成备注","tags":["单人"]`)
	overview = act(t, h, nav, overview, "refresh", nil)
	news := act(t, h, nav, overview, gameNewsAction, nil)
	if news.Title != "近期官方更新" || len(news.Sections) < 2 || len(news.Sections[1].Items) < 2 || news.Sections[1].Items[1].Type != wire.ComponentLink {
		t.Fatalf("the news page did not expose official update links: %+v", news)
	}
	overview = act(t, h, nav, news, "back", nil)
	libView := act(t, h, nav, overview, tabAction, map[string]string{tabField: tabLibrary})
	raw, err := json.Marshal(libView)
	requireStoreOK(t, err)
	contains(t, string(raw), "吃灰盘点与标注", "从未打开", "试水不足 2 小时", "游玩至少 20 小时",
		`{"label":"待玩","value":"1"}`, `"badge":{"text":"待玩"}`)

	detail := act(t, h, nav, libView, "library-game-"+appIDText(firstApp), nil)
	assertNoFields(t, detail)
	raw, err = json.Marshal(detail)
	requireStoreOK(t, err)
	contains(t, string(raw), "本机游戏标注", "合成备注", "单人", backlogEditToggleAction)
	editing := act(t, h, nav, detail, backlogEditToggleAction, nil)
	editRaw, err := json.Marshal(editing)
	requireStoreOK(t, err)
	contains(t, string(editRaw), `"id":"backlog-save","submit":true`, `"id":"backlog-clear","confirm":`)
	detail = act(t, h, nav, editing, "backlog-save", map[string]string{"backlog_status": "completed"})
	assertNoFields(t, detail)
	raw, err = json.Marshal(detail)
	requireStoreOK(t, err)
	contains(t, string(raw), "已通关")
	if got, ok, err := NewBacklogStore(dir).Get(fixtureID, firstApp); err != nil || !ok ||
		got.Status != BacklogCompleted || got.Note != "合成备注" || !reflect.DeepEqual(got.Tags, []string{"单人"}) {
		t.Fatalf("UI status changed or lost the wrong fields: %+v, %t, %v", got, ok, err)
	}

	other := startTestHost(t, f, fixtureID2, "", dir)
	staleAction := nav
	staleAction.Action, staleAction.State = "backlog-clear", detail.State
	var e *ext.Error
	if err := other.Call("ui.action", staleAction, nil); !errors.As(err, &e) || e.Code != "invalid" {
		t.Fatalf("a detail action from the previous SteamID was accepted: %v", err)
	}

	detail = act(t, h, nav, detail, "backlog-clear", nil)
	raw, err = json.Marshal(detail)
	requireStoreOK(t, err)
	contains(t, string(raw), "暂无本机标注")
	assertHidden(t, string(raw), "合成备注", "单人", "backlog-clear")
	contains(t, toolAnswer(t, h, "steam_backlog_summary", `{"status":"completed"}`), `"games":[]`)
}

func TestBacklogViewInPageNoteAndTagsEditing(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	dir := t.TempDir()
	h := startTestHost(t, f, fixtureID, "", dir)
	nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: "zh-Hans"}

	overview := viewAnswer(t, h, nav)
	detail := act(t, h, nav, overview, "library-game-"+appIDText(firstApp), nil)
	assertNoFields(t, detail)
	editing := act(t, h, nav, detail, backlogEditToggleAction, nil)
	raw, err := json.Marshal(editing)
	requireStoreOK(t, err)
	contains(t, string(raw),
		`"name":"backlog_status"`, `"kind":"choice"`,
		`"name":"backlog_note"`, `"kind":"multiline"`,
		`"name":"backlog_tags"`, `"kind":"text"`,
		`"id":"backlog-save","submit":true`,
	)

	// Save status + multiline note + mixed separator tags with duplicates.
	saveReq := nav
	saveReq.Action, saveReq.State = "backlog-save", editing.State
	saveReq.Values = map[string]string{
		backlogStatusField: string(BacklogPlaying),
		backlogNoteField:   "  第一行进度\r\n第二行攻略  ",
		backlogTagsField:   "RPG， 联机, rpg  短局、单人 ",
	}
	var saveRes wire.ActionResult
	requireStoreOK(t, h.Call("ui.action", saveReq, &saveRes))
	requireStoreOK(t, wire.CheckView(saveRes.View))
	contains(t, saveRes.Toast, "已保存")

	got, ok, err := NewBacklogStore(dir).Get(fixtureID, firstApp)
	wantTags := []string{"RPG", "联机", "短局", "单人"}
	if err != nil || !ok || got.Status != BacklogPlaying || got.Note != "第一行进度\n第二行攻略" || !reflect.DeepEqual(got.Tags, wantTags) {
		t.Fatalf("saved backlog entry mismatch: %+v, ok=%t, err=%v", got, ok, err)
	}
	detail = *saveRes.View
	assertNoFields(t, detail)
	raw, _ = json.Marshal(detail)
	contains(t, string(raw), "RPG, 联机, 短局, 单人", "第一行进度\\n第二行攻略")
	editing = act(t, h, nav, detail, backlogEditToggleAction, nil)
	editRaw, _ := json.Marshal(editing)
	contains(t, string(editRaw), `"value":"RPG, 联机, 短局, 单人"`, "第一行进度\\n第二行攻略", `"id":"backlog-clear"`)

	// Reject note > 240 chars, > 8 tags, and tag > 32 chars.
	for _, values := range []map[string]string{
		{backlogStatusField: "playing", backlogNoteField: strings.Repeat("字", 241), backlogTagsField: ""},
		{backlogStatusField: "playing", backlogNoteField: "", backlogTagsField: "a,b,c,d,e,f,g,h,i"},
		{backlogStatusField: "playing", backlogNoteField: "", backlogTagsField: strings.Repeat("标", 33)},
	} {
		badReq := nav
		badReq.Action, badReq.State, badReq.Values = "backlog-save", detail.State, values
		var e *ext.Error
		if err := h.Call("ui.action", badReq, nil); !errors.As(err, &e) || e.Code != "invalid" {
			t.Errorf("backlog-save accepted invalid fields %+v: %v", values, err)
		}
	}

	// Clearing note and tags via empty form inputs retains status and clears note/tags.
	detail = act(t, h, nav, detail, "backlog-save", map[string]string{
		backlogStatusField: string(BacklogPaused),
		backlogNoteField:   "   ",
		backlogTagsField:   " , ， ",
	})
	got, ok, err = NewBacklogStore(dir).Get(fixtureID, firstApp)
	if err != nil || !ok || got.Status != BacklogPaused || got.Note != "" || len(got.Tags) != 0 {
		t.Fatalf("clearing note/tags via UI form failed: %+v, ok=%t, err=%v", got, ok, err)
	}

	// Verify overview library row badge updated to 暂停.
	overview = popTo(t, h, nav, detail, overview)
	raw, _ = json.Marshal(overview)
	contains(t, string(raw), `"badge":{"text":"暂停","tone":"caution"}`)
}

func TestBacklogViewInPageRatingAndTimestamps(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	seedBacklogGames(t, f, []game{
		{AppID: firstApp, Name: "Played Dated", PlaytimeForever: 210, Playtime2Weeks: 40, RtimeLastPlayed: 1735776000}, // 2025-01-02
		{AppID: secondApp, Name: "Played Unknown Date", PlaytimeForever: 60, RtimeLastPlayed: 0},
		{AppID: thirdApp, Name: "Never Opened", PlaytimeForever: 0, RtimeLastPlayed: 0},
	}, []game{
		{AppID: firstApp, Name: "Played Dated", PlaytimeForever: 210, Playtime2Weeks: 40},
	}, 3)

	fixedNow := time.Date(2026, 11, 29, 14, 30, 0, 0, time.UTC)
	dir := t.TempDir()
	// Pre-seed a legacy annotation without UpdatedAt on secondApp.
	requireStoreOK(t, NewBacklogStore(dir).Set(fixtureID, secondApp, BacklogEntry{Status: BacklogQueued}))

	a := &app{}
	h := startInboxTestHost(t, f, a, func() time.Time { return fixedNow }, dir, "zh-Hans", `"inbox_events_enabled":false`)

	for _, tc := range []struct {
		locale            string
		wantLastPlayed    string
		wantSteamDetail   string
		wantNever         string
		wantUnknown       string
		wantUpdated       string
		wantUpdatedLegacy string
		wantRatingLabel   string
		wantUnrated       string
	}{
		{
			locale:            "zh-Hans",
			wantLastPlayed:    "上次游玩",
			wantSteamDetail:   "Steam 官方（UTC）",
			wantNever:         "未玩过",
			wantUnknown:       "暂无记录",
			wantUpdated:       "标注更新时间 · 2026-11-29（本机）",
			wantUpdatedLegacy: "标注更新时间 · 暂无记录（本机）",
			wantRatingLabel:   "个人评分",
			wantUnrated:       "未评分",
		},
		{
			locale:            "en-US",
			wantLastPlayed:    "Last played",
			wantSteamDetail:   "Steam (UTC)",
			wantNever:         "Never played",
			wantUnknown:       "Not recorded",
			wantUpdated:       "Annotation updated · 2026-11-29 (local)",
			wantUpdatedLegacy: "Annotation updated · Not recorded (local)",
			wantRatingLabel:   "Personal rating",
			wantUnrated:       "Unrated",
		},
	} {
		t.Run(tc.locale, func(t *testing.T) {
			nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: tc.locale}
			overview := viewAnswer(t, h, nav)

			// 1. Played game with official Steam RtimeLastPlayed: verify collapsed default, rating-only save & distinct timestamps.
			detail := act(t, h, nav, overview, "library-game-"+appIDText(firstApp), nil)
			assertNoFields(t, detail)
			raw, _ := json.Marshal(detail)
			if err := exttest.CheckView(raw, false); err != nil {
				t.Fatalf("detail view failed exttest.CheckView: %v", err)
			}
			contains(t, string(raw),
				`"label":"`+tc.wantLastPlayed+`"`, `"value":"2025-01-02"`, tc.wantSteamDetail,
			)
			editing := act(t, h, nav, detail, backlogEditToggleAction, nil)
			editRaw, _ := json.Marshal(editing)
			contains(t, string(editRaw),
				`"name":"backlog_rating"`, `"label":"`+tc.wantRatingLabel+`"`, `"title":"`+tc.wantUnrated+`"`, `"title":"5 ★"`, `"title":"1 ★"`,
			)

			// Rating-only save (status left unset "").
			detail = act(t, h, nav, editing, "backlog-save", map[string]string{
				backlogStatusField: "",
				backlogRatingField: "5",
				backlogNoteField:   "",
				backlogTagsField:   "",
			})
			got, ok, err := NewBacklogStore(dir).Get(fixtureID, firstApp)
			if err != nil || !ok || got.Status != "" || got.Rating != 5 || !got.UpdatedAt.Equal(fixedNow) {
				t.Fatalf("rating-only save mismatch: %+v, ok=%t, err=%v", got, ok, err)
			}
			assertNoFields(t, detail)
			raw, _ = json.Marshal(detail)
			if err := exttest.CheckView(raw, false); err != nil {
				t.Fatalf("detail view after rating-only save failed exttest.CheckView: %v", err)
			}
			// Official Steam date (2025-01-02) stays in section 0, local annotation date (2026-11-29) stays in game-backlog.
			sec0, _ := json.Marshal(detail.Sections[0])
			backlogSecObj := findSectionByKey(detail, "game-backlog")
			if backlogSecObj == nil {
				t.Fatal("missing game-backlog section")
			}
			backlogSec, _ := json.Marshal(backlogSecObj)
			contains(t, string(sec0), "2025-01-02")
			assertHidden(t, string(sec0), "2026-11-29")
			contains(t, string(backlogSec), tc.wantUpdated, "★ 5")
			assertHidden(t, string(backlogSec), "2025-01-02")

			// Verify library row shows positive ★ 5 badge for rating-only entry.
			back := popTo(t, h, nav, detail, overview)
			libTab := act(t, h, nav, back, tabAction, map[string]string{tabField: tabLibrary})
			libRaw, _ := json.Marshal(libTab.Sections[0])
			contains(t, string(libRaw), `"badge":{"text":"★ 5","tone":"positive"}`)

			// Opening from recentSection also displays the official Steam Last played date from owned cache.
			fromRecent := act(t, h, nav, back, "recent-game-"+appIDText(firstApp), nil)
			recentSec0, _ := json.Marshal(fromRecent.Sections[0])
			contains(t, string(recentSec0), "2025-01-02")

			// Update status + rating + note + tags together, then update rating alone, then reset rating to 0.
			detail = act(t, h, nav, detail, "backlog-save", map[string]string{
				backlogStatusField: string(BacklogPlaying),
				backlogRatingField: "4",
				backlogNoteField:   "Great combat",
				backlogTagsField:   "action, solo",
			})
			detail = act(t, h, nav, detail, "backlog-save", map[string]string{
				backlogRatingField: "2",
			})
			got, ok, err = NewBacklogStore(dir).Get(fixtureID, firstApp)
			if err != nil || !ok || got.Status != BacklogPlaying || got.Rating != 2 || got.Note != "Great combat" {
				t.Fatalf("rating update lost sibling fields: %+v, ok=%t, err=%v", got, ok, err)
			}
			detail = act(t, h, nav, detail, "backlog-save", map[string]string{
				backlogRatingField: "0",
			})
			got, ok, err = NewBacklogStore(dir).Get(fixtureID, firstApp)
			if err != nil || !ok || got.Status != BacklogPlaying || got.Rating != 0 {
				t.Fatalf("resetting rating to 0 should preserve status: %+v, ok=%t, err=%v", got, ok, err)
			}

			// Invalid rating values are rejected.
			for _, badVal := range []string{"-1", "6", "five"} {
				badReq := nav
				badReq.Action, badReq.State = "backlog-save", detail.State
				badReq.Values = map[string]string{backlogRatingField: badVal}
				var extErr *ext.Error
				if err := h.Call("ui.action", badReq, nil); !errors.As(err, &extErr) || extErr.Code != "invalid" {
					t.Fatalf("backlog-save accepted invalid rating %q: %v", badVal, err)
				}
			}

			// Re-set rating then clear everything with backlog-clear.
			detail = act(t, h, nav, detail, "backlog-save", map[string]string{backlogRatingField: "5"})
			detail = act(t, h, nav, detail, "backlog-clear", nil)
			if _, ok, err := NewBacklogStore(dir).Get(fixtureID, firstApp); err != nil || ok {
				t.Fatalf("backlog-clear did not remove rated entry: ok=%t, err=%v", ok, err)
			}

			// Clearing a rating-only entry by setting rating back to "0" deletes the entry cleanly.
			detail = act(t, h, nav, detail, "backlog-save", map[string]string{backlogStatusField: "", backlogRatingField: "3"})
			clearReq := nav
			clearReq.Action, clearReq.State = "backlog-save", detail.State
			clearReq.Values = map[string]string{backlogStatusField: "", backlogRatingField: "0", backlogNoteField: "", backlogTagsField: ""}
			var clearRes wire.ActionResult
			requireStoreOK(t, h.Call("ui.action", clearReq, &clearRes))
			requireStoreOK(t, wire.CheckView(clearRes.View))
			if _, ok, err := NewBacklogStore(dir).Get(fixtureID, firstApp); err != nil || ok {
				t.Fatalf("clearing last field via form save did not delete entry: ok=%t, err=%v", ok, err)
			}

			// 2. Played game with RtimeLastPlayed == 0 + legacy annotation (no UpdatedAt).
			detail2 := act(t, h, nav, overview, "library-game-"+appIDText(secondApp), nil)
			sec0Unknown, _ := json.Marshal(detail2.Sections[0])
			backlogLegacyObj := findSectionByKey(detail2, "game-backlog")
			if backlogLegacyObj == nil {
				t.Fatal("missing game-backlog section on legacy entry")
			}
			backlogLegacy, _ := json.Marshal(backlogLegacyObj)
			contains(t, string(sec0Unknown), `"label":"`+tc.wantLastPlayed+`"`, `"value":"`+tc.wantUnknown+`"`)
			contains(t, string(backlogLegacy), tc.wantUpdatedLegacy)

			// 3. Unplayed (0 min) game with RtimeLastPlayed == 0 displays explicit "Never played" / "未玩过".
			detail3 := act(t, h, nav, overview, "library-game-"+appIDText(thirdApp), nil)
			sec0Never, _ := json.Marshal(detail3.Sections[0])
			contains(t, string(sec0Never), `"label":"`+tc.wantLastPlayed+`"`, `"value":"`+tc.wantNever+`"`)
		})
	}
}
