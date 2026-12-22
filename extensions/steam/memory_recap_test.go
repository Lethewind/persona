package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestPlaytimeRecapPeriodsFromLocalHistory(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	dir := t.TempDir()
	now := time.Date(2025, time.December, 10, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	a := &app{}
	h := startInboxTestHost(t, f, a, clock, dir, "en", `"discovery_tools_enabled":false`)
	const newApp = thirdApp + 1
	setLibrary := func(games ...game) {
		raw, err := json.Marshal(games)
		if err != nil {
			t.Fatal(err)
		}
		f.reply(ownedPath, 200, fmt.Sprintf(`{"response":{"game_count":%d,"games":%s}}`, len(games), raw))
	}
	setLibrary(game{AppID: firstApp, Name: "Fixture Quest", PlaytimeForever: 100}, game{AppID: secondApp, Name: "Fixture Rally"}, game{AppID: thirdApp, Name: "Fixture Maze"})
	mark := func(appID uint32, status BacklogStatus) {
		t.Helper()
		answer := toolAnswer(t, h, backlogMarkTool, fmt.Sprintf(`{"appid":%d,"status":%q}`, appID, status))
		contains(t, answer, `"available":true`)
	}
	mark(firstApp, BacklogPlaying)
	mark(secondApp, BacklogQueued)
	mark(thirdApp, BacklogUnplayed)
	fallback := toolAnswer(t, h, "steam_playtime_recap", `{}`)
	contains(t, fallback, `"period":"month"`, `"owned_games":3`, `"total_minutes":100`, `"playtime_2weeks":130`,
		`"playing":1`, `"queued":1`, "start snapshot", "automatically")
	assertHidden(t, fallback, `"delta":`)

	now = time.Date(2026, time.January, 1, 12, 0, 0, 0, time.UTC)
	setLibrary(game{AppID: firstApp, Name: "Fixture Quest", PlaytimeForever: 150}, game{AppID: secondApp, Name: "Fixture Rally"}, game{AppID: thirdApp, Name: "Fixture Maze"})
	toolAnswer(t, h, "steam_playtime_recap", `{}`)
	now = time.Date(2026, time.October, 2, 12, 0, 0, 0, time.UTC)
	setLibrary(game{AppID: firstApp, Name: "Fixture Quest", PlaytimeForever: 250}, game{AppID: secondApp, Name: "Fixture Rally"}, game{AppID: thirdApp, Name: "Fixture Maze"})
	toolAnswer(t, h, "steam_playtime_recap", `{}`)
	now = time.Date(2026, time.November, 1, 12, 0, 0, 0, time.UTC)
	setLibrary(game{AppID: firstApp, Name: "Fixture Quest", PlaytimeForever: 300}, game{AppID: secondApp, Name: "Fixture Rally"}, game{AppID: thirdApp, Name: "Fixture Maze"})
	toolAnswer(t, h, "steam_playtime_recap", `{}`)

	now = time.Date(2026, time.November, 27, 12, 0, 0, 0, time.UTC)
	setLibrary(game{AppID: firstApp, Name: "Fixture Quest", PlaytimeForever: 340}, game{AppID: secondApp, Name: "Fixture Rally", PlaytimeForever: 120}, game{AppID: newApp, Name: "Fixture Castle", PlaytimeForever: 10})
	mark(firstApp, BacklogCompleted)
	mark(secondApp, BacklogPlaying)
	mark(newApp, BacklogDropped)
	// Start a fresh process to prove the comparison survives a restart.
	h = startInboxTestHost(t, f, &app{}, clock, dir, "en", `"discovery_tools_enabled":false`)
	for _, tc := range []struct {
		period string
		start  string
		mins   int
	}{
		{"month", "2026-11-01", 160}, {"quarter", "2026-10-02", 210}, {"year", "2026-01-01", 310}, {"all", "2025-12-10", 360},
	} {
		answer := toolAnswer(t, h, "steam_playtime_recap", fmt.Sprintf(`{"period":%q,"top_n":1}`, tc.period))
		contains(t, answer, `"from":"`+tc.start, fmt.Sprintf(`"playtime_minutes":%d`, tc.mins), `"new_games":1`,
			`"compared_games":2`, `"baseline_games":3`, `"backlog_at_start":1`, `"backlog_consumed":1`, `"backlog_consumption_rate":1`,
			`"count_changes":{"backlog":-1,"completed":1,"dropped":0,"playing":0}`,
			`"moved_into":{"backlog":0,"completed":1,"dropped":0,"playing":1}`)
		var result playtimeRecap
		if err := json.Unmarshal([]byte(answer), &result); err != nil {
			t.Fatal(err)
		}
		want := firstApp
		if tc.period == "month" || tc.period == "quarter" {
			want = secondApp
		}
		if result.Delta == nil || len(result.Delta.TopGames) != 1 || result.Delta.TopGames[0].AppID != want {
			t.Errorf("%s top game is incorrect: %s", tc.period, answer)
		}
	}
	path := filepath.Join(dir, storeDirectory, "playtime-recap.json")
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Hour)
	toolAnswer(t, h, "steam_playtime_recap", `{}`)
	after, err := os.Stat(path)
	if err != nil || !os.SameFile(before, after) || !before.ModTime().Equal(after.ModTime()) || f.hit(ownedPath) != 5 {
		t.Fatalf("same-day recaps should reuse the library and skip disk replacement: %v, %d library reads", err, f.hit(ownedPath))
	}
	nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: "en"}
	view := act(t, h, nav, viewAnswer(t, h, nav), recapAction, nil)
	view = act(t, h, nav, view, recapPeriodAction, map[string]string{"period": "year"})
	page, _ := json.Marshal(view)
	contains(t, string(page), "Observed 2026-01-01 through 2026-11-27", "5 h 10 min", "100%", "Fixture Quest")
}

func TestPlaytimeRecapPageLoadsOnDemand(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	dir := t.TempDir()
	h := startTestHost(t, f, fixtureID, "GB", dir)
	nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: "zh-Hans"}
	first := viewAnswer(t, h, nav)
	if _, err := os.Stat(filepath.Join(dir, storeDirectory, "playtime-recap.json")); !os.IsNotExist(err) {
		t.Fatalf("overview should skip recap history: %v", err)
	}
	lib := act(t, h, nav, first, tabAction, map[string]string{tabField: tabLibrary})
	filtered := act(t, h, nav, lib, "search", map[string]string{"q": "rally"})
	insights := act(t, h, nav, filtered, recapAction, nil)
	if len(insights.Sections) < 2 || len(insights.Sections[1].Items) == 0 ||
		insights.Sections[1].Items[0].Type != wire.ComponentSegmented ||
		insights.Sections[1].Items[0].Value != "month" || len(insights.Sections[1].Items[0].Choices) != 4 {
		t.Fatalf("invalid insights recap navigation: %+v", insights)
	}
	periodSeg := insights.Sections[1].Items[0]
	raw, _ := json.Marshal(insights)
	contains(t, string(raw), "周期起点快照", "自动累计", chinese.recentTime)
	for _, period := range []string{"quarter", "year", "all", "month"} {
		insights = act(t, h, nav, insights, periodSeg.Action.ID, map[string]string{periodSeg.Name: period})
		if insights.Sections[1].Items[0].Value != period {
			t.Fatalf("period did not change to %s", period)
		}
	}
	if f.hit(ownedPath) != 1 || f.hit(recentPath) != 1 || f.hit(wishlistPath) != 1 {
		t.Fatal("recap period changes should reuse the library and recent cache")
	}
	if back := popTo(t, h, nav, insights, filtered); back.Search == nil || back.Search.Value != "rally" {
		t.Fatal("switching back from insights lost the library search state")
	}
}

func TestPlaytimeRecapRejectsInvalidArgsWithoutReading(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	h := startTestHost(t, f, fixtureID, "GB", t.TempDir())
	for _, args := range []string{`{"period":"week"}`, `{"period":""}`, `{"top_n":0}`, `{"top_n":21}`, `{"other":true}`} {
		var out wire.ConnectorCallResult
		err := h.Call("connector.tools.call", wire.ConnectorCallParams{
			Contribution: extensionID, Name: playtimeRecapName, Args: json.RawMessage(args),
		}, &out)
		var issue *ext.Error
		if !errors.As(err, &issue) || issue.Code != "invalid" || out.Text != "" {
			t.Errorf("invalid recap args %s yielded %q and %v", args, out.Text, err)
		}
	}
	if f.hit(playerPath) != 0 || f.hit(ownedPath) != 0 || f.hit(recentPath) != 0 {
		t.Fatal("invalid recap args contacted Steam")
	}
}

func memoryAnswer(t *testing.T, h *exttest.Host, limit int, after string) wire.MemoryEntriesResult {
	t.Helper()
	var raw json.RawMessage
	if err := h.Call("memory.entries", wire.MemoryEntriesParams{Contribution: memorySourceID, Limit: limit, After: after}, &raw); err != nil {
		t.Fatal(err)
	}
	if err := wire.ValidateJSON("MemoryEntriesResult", raw); err != nil {
		t.Fatalf("invalid memory response: %v", err)
	}
	var out wire.MemoryEntriesResult
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func assertEmptyMemory(t *testing.T, got wire.MemoryEntriesResult) {
	t.Helper()
	want := wire.MemoryEntriesResult{Entries: []wire.MemoryEntry{}, Tagged: true}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("expected an empty tagged response, got %+v", got)
	}
}

func steamRequests(f *fakeSteam) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	var total int
	for _, count := range f.hits {
		total += count
	}
	return total
}

func TestMemoryEntriesOptOutDoesNoWork(t *testing.T) {
	for _, tc := range []struct{ name, fields string }{
		{"default off", `"memory_max_items":100`},
		{"empty dimensions", `"memory_export_enabled":true,"memory_export_dimensions":[]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeSteam(t, time.Second)
			dir := t.TempDir()
			requireStoreOK(t, NewBacklogStore(dir).Set(fixtureID, firstApp, BacklogEntry{Status: BacklogPlaying, Rating: 5}))
			t.Setenv("PERSONA_EXTENSION_DATA_DIR", dir)
			h := exttest.StartWith(t, manifest, serveSteam(t, &app{}, f.http, time.Now), func(p *wire.InitializeParams) {
				p.Config = json.RawMessage(fmt.Sprintf(`{"steam_id":%q,%s}`, fixtureID, tc.fields))
				p.Secrets = map[string]string{keyName: f.key}
			})
			h.Answer("model.complete", func(json.RawMessage) (any, error) {
				t.Error("an empty memory read called a model")
				return nil, ext.Unsupported("The test hub has no model.")
			})
			assertEmptyMemory(t, memoryAnswer(t, h, 500, "ignored-when-empty"))
			if steamRequests(f) != 0 {
				t.Fatal("an empty memory read contacted Steam")
			}
		})
	}
}

func TestMemoryEntriesValidatesProtocolParams(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	a := &app{}
	startInboxTestHost(t, f, a, time.Now, t.TempDir(), "en", `"memory_export_enabled":true`)
	for _, tc := range []struct {
		params wire.MemoryEntriesParams
		code   string
	}{
		{wire.MemoryEntriesParams{Contribution: memorySourceID, Limit: 0}, "invalid"},
		{wire.MemoryEntriesParams{Contribution: memorySourceID, Limit: 501}, "invalid"},
		{wire.MemoryEntriesParams{Contribution: memorySourceID, Limit: 1, After: strings.Repeat("a", 513)}, "invalid"},
		{wire.MemoryEntriesParams{Contribution: fixtureID, Limit: 1}, wire.ErrorCodeNoContribution},
	} {
		// The test Hub validates RPC parameters before delivery. Send invalid
		// parameters directly to exercise the extension's defensive checks.
		raw, _ := json.Marshal(tc.params)
		_, err := a.memoryEntries(t.Context(), "entries", raw)
		var issue *ext.Error
		if !errors.As(err, &issue) || issue.Code != tc.code {
			t.Fatalf("memory.entries expected %s, got %v", tc.code, err)
		}
		assertHidden(t, issue.Message, fixtureID)
	}
	if steamRequests(f) != 0 {
		t.Fatal("invalid memory arguments contacted Steam")
	}
}

func TestMemoryEntriesCachedProfileAndPagination(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	dir := t.TempDir()
	const note = "Fixture private notes and tags"
	const email = "steam-player@example.test"
	now := func() time.Time { return fixtureObservationAt }
	lastPlayed := now().AddDate(0, 0, -2).Unix()
	games := []game{
		{AppID: firstApp, Name: "Fixture Quest", PlaytimeForever: 1500, RtimeLastPlayed: lastPlayed},
		{AppID: secondApp, Name: "Fixture Rally", PlaytimeForever: 800},
		{AppID: thirdApp, Name: "Fixture Maze"},
		{AppID: thirdApp + 1, Name: email, PlaytimeForever: 10_000},
		{AppID: thirdApp + 2, Name: fixtureID2, PlaytimeForever: 10_000},
		{AppID: thirdApp + 3, Name: f.key, PlaytimeForever: 10_000},
		{AppID: thirdApp + 4, Name: "Fixture Dropped"},
		{AppID: thirdApp + 5, Name: "Fixture Recent Timestamp", PlaytimeForever: 1, RtimeLastPlayed: lastPlayed},
		{AppID: thirdApp + 6, Name: "Fixture Zero Minutes", RtimeLastPlayed: lastPlayed},
	}
	raw, _ := json.Marshal(games)
	f.reply(ownedPath, 200, fmt.Sprintf(`{"response":{"games":%s}}`, raw))
	f.reply(recentPath, 200, fmt.Sprintf(`{"response":{"games":[{"appid":%d,"name":"Fixture Rally","playtime_2weeks":60}]}}`, secondApp))
	f.reply(achievementsPath, 200, `{"playerstats":{"success":true,"gameName":"Fixture Quest","achievements":[`+strings.Repeat(`{"achieved":1},`, 9)+`{"achieved":0}]}}`)
	f.reply(appDetailsPath, 200, fmt.Sprintf(`{"%d":{"success":true,"data":{"steam_appid":%d,"name":"Fixture Quest","genres":[{"description":"Adventure"}]}}}`, firstApp, firstApp))
	f.reply(reviewsAPIPath, 200, `{"response":{"total_matching":2,"query_summary":{"total_positive":2,"total_negative":0,"total_reviews":2}}}`)
	a := &app{}
	h := startInboxTestHost(t, f, a, now, dir, "en", `"memory_export_enabled":true`)
	requireStoreOK(t, a.backlog.Set(fixtureID, firstApp, BacklogEntry{Status: BacklogPlaying, Rating: 5, Note: note, Tags: []string{email}}))
	requireStoreOK(t, a.backlog.Set(fixtureID, thirdApp, BacklogEntry{Status: BacklogCompleted, Rating: 2}))
	requireStoreOK(t, a.backlog.Set(fixtureID, thirdApp+1, BacklogEntry{Rating: 5}))
	requireStoreOK(t, a.backlog.Set(fixtureID, thirdApp+4, BacklogEntry{Status: BacklogDropped}))
	for _, name := range []string{"steam_library", "steam_recent_games", "steam_achievements", gameDetailsTool} {
		args := `{}`
		if name == "steam_achievements" || name == gameDetailsTool {
			args = fmt.Sprintf(`{"appid":%d}`, firstApp)
		}
		contains(t, toolAnswer(t, h, name, args), `"available":true`)
	}
	requests := steamRequests(f)
	full := memoryAnswer(t, h, 500, "")
	if len(full.Entries) < 7 || !full.Tagged || full.HasMore || full.StandingBytes != 2048 || !full.Entries[0].Standing {
		t.Fatalf("invalid gaming profile: %+v", full)
	}
	profile, _ := json.Marshal(full)
	contains(t, string(profile), "Fixture Quest (5/5)", "Fixture Rally", "Fixture Maze (2/5)", "Fixture Dropped", "Adventure", "9/10", "25 h",
		"Recently played Fixture Recent Timestamp on Steam. Last played on 2026-01-13 (UTC).")
	assertHidden(t, string(profile), fixtureID, fixtureID2, "Fixture Pilot", "Fixture Zero Minutes", email, note, f.key)
	var paged []wire.MemoryEntry
	after := ""
	for range len(full.Entries) {
		page := memoryAnswer(t, h, 1, after)
		if len(page.Entries) != 1 || !page.Tagged || page.HasMore != (page.After != "") || page.After != "" && page.After == after {
			t.Fatalf("invalid memory page: %+v", page)
		}
		paged = append(paged, page.Entries...)
		after = page.After
	}
	if after != "" || !reflect.DeepEqual(paged, full.Entries) || steamRequests(f) != requests {
		t.Fatal("pagination changed ordering or contacted Steam")
	}
	firstPage := memoryAnswer(t, h, 1, "")
	requireStoreOK(t, a.backlog.Set(fixtureID, firstApp, BacklogEntry{Status: BacklogDropped}))
	var invalidPage wire.MemoryEntriesResult
	err := h.Call("memory.entries", wire.MemoryEntriesParams{Contribution: memorySourceID, Limit: 1, After: firstPage.After}, &invalidPage)
	var issue *ext.Error
	if !errors.As(err, &issue) || issue.Code != "invalid" {
		t.Fatalf("a cursor for a changed profile should be rejected: %v", err)
	}
	requireStoreOK(t, a.backlog.Set(fixtureID, firstApp, BacklogEntry{Status: BacklogPlaying, Rating: 5}))
	byDimension := startInboxTestHost(t, f, &app{}, now, dir, "en", `"memory_export_enabled":true,"memory_max_items":1,"memory_export_dimensions":["active_games"]`)
	filtered := memoryAnswer(t, byDimension, 500, "")
	if len(filtered.Entries) != 1 || filtered.HasMore || filtered.Entries[0].Facet != "active_games" || !strings.Contains(filtered.Entries[0].Text, "Fixture Quest") {
		t.Fatalf("wrong dimension, order, item limit, or persistent cache: %+v", filtered)
	}
	assertHidden(t, filtered.Entries[0].Text, "5/5")
	preferences := startInboxTestHost(t, f, &app{}, now, dir, "en", `"memory_export_enabled":true,"memory_export_dimensions":["playstyle"]`)
	var ratings []string
	for _, entry := range memoryAnswer(t, preferences, 500, "").Entries {
		if entry.Facet != "playstyle" {
			t.Fatalf("playstyle-only export returned %q", entry.Facet)
		}
		ratings = append(ratings, entry.Text)
	}
	contains(t, strings.Join(ratings, "\n"), "Fixture Quest (5/5)", "Fixture Maze (2/5)", "Fixture Dropped")
	if steamRequests(f) != requests {
		t.Fatal("reading the on-disk game cache contacted Steam")
	}
	// Assembly can read while the same slots are occupied by foreground requests.
	started, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		a.library.Read(t.Context(), fixtureID, libraryTTL, true, func(context.Context) (*gameList, problem) {
			close(started)
			<-release
			return nil, problemCanceled
		})
	}()
	defer func() { close(release); receiveCache(t, done) }()
	receiveCache(t, started)
	_ = memoryAnswer(t, h, 500, "")
}

func TestMemoryEntriesTextBudgetBoundsNonASCII(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	var games []game
	for i := uint32(0); i < 100; i++ {
		games = append(games, game{AppID: firstApp + i, Name: strings.Repeat("合成游戏", 32), PlaytimeForever: 2000, Playtime2Weeks: 10})
	}
	raw, _ := json.Marshal(games)
	f.reply(ownedPath, 200, fmt.Sprintf(`{"response":{"games":%s}}`, raw))
	a := &app{}
	h := startInboxTestHost(t, f, a, time.Now, t.TempDir(), "zh-Hans", `"memory_export_enabled":true,"memory_max_items":100`)
	for i, rating := range []int{5, 4, 5, 2, 1, 2} {
		requireStoreOK(t, a.backlog.Set(fixtureID, firstApp+uint32(i), BacklogEntry{Rating: rating}))
	}
	toolAnswer(t, h, "steam_library", `{}`)
	got := memoryAnswer(t, h, 500, "")
	bytes := 0
	ids := make(map[string]bool)
	for _, e := range got.Entries {
		bytes += len(e.Text)
		if ids[e.ID] || len(e.Subjects) == 0 || !slices.Contains(e.Subjects, "Steam") || e.Status != "active" || e.Rank <= 0 {
			t.Errorf("invalid entry: %+v", e)
		}
		ids[e.ID] = true
	}
	if bytes == 0 || bytes > got.StandingBytes || got.StandingBytes != 2048 || len(got.Entries) >= 100 || got.HasMore {
		t.Fatalf("export budget was bypassed or empty: %d bytes in %d entries", bytes, len(got.Entries))
	}
	if !ids["playstyle.top_rated"] || !ids["playstyle.low_rated_or_dropped"] {
		t.Fatal("rating signals are missing from the bounded export")
	}
}
