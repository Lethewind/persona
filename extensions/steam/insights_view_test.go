package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func findComponentByKey(v wire.View, key string) *wire.Component {
	for i := range v.Sections {
		for j := range v.Sections[i].Items {
			if v.Sections[i].Items[j].Key == key {
				return &v.Sections[i].Items[j]
			}
		}
	}
	return nil
}

func TestInsightsRecapChartsAndProgressBilingual(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	dir := t.TempDir()
	// The extension reads the clock from its background artwork jobs too, so
	// the fixture time is shared state: every read and write holds mu.
	var mu sync.Mutex
	now := time.Date(2025, time.December, 10, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	setNow := func(at time.Time) {
		mu.Lock()
		now = at
		mu.Unlock()
	}

	setLibrary := func(games ...game) {
		raw, err := json.Marshal(games)
		if err != nil {
			t.Fatal(err)
		}
		f.reply(ownedPath, http.StatusOK, fmt.Sprintf(`{"response":{"game_count":%d,"games":%s}}`, len(games), raw))
	}
	setLibrary(
		game{AppID: firstApp, Name: "Fixture Quest", PlaytimeForever: 100},
		game{AppID: secondApp, Name: "Fixture Rally", PlaytimeForever: 0},
		game{AppID: thirdApp, Name: "Fixture Maze", PlaytimeForever: 0},
	)

	first := &app{}
	h := startInboxTestHost(t, f, first, clock, dir, "en", `"discovery_tools_enabled":false`)

	// Case A: Only 1 day observed (< 2 snapshots) — graceful fallback without trend chart, recent bar chart works.
	for _, tc := range []struct {
		locale string
		txt    *text
	}{
		{"en-US", &english},
		{"zh-Hans-CN", &chinese},
	} {
		t.Run("fallback_single_snapshot/"+tc.locale, func(t *testing.T) {
			nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: tc.locale}
			overview := viewAnswer(t, h, nav)
			insights := act(t, h, nav, overview, recapAction, nil)
			raw, _ := json.Marshal(insights)
			if err := exttest.CheckView(raw, false); err != nil {
				t.Fatalf("insights fallback failed exttest.CheckView: %v", err)
			}
			assertNoPlayIconInView(t, "insights-fallback-"+tc.locale, &insights)
			if insights.Tabs != nil || findSectionByKey(insights, "steam-insights-nav") == nil ||
				len(insights.Sections[0].Items) != 1 || insights.Sections[0].Items[0].Key != "insights-subview" ||
				insights.Sections[0].Items[0].Value != insightsViewRecap {
				t.Fatalf("missing insights subview segmented switcher: tabs=%+v items=%+v", insights.Tabs, insights.Sections[0].Items)
			}
			if trend := findComponentByKey(insights, "recap-playtime-trend"); trend != nil {
				t.Fatalf("trend chart should be omitted with < 2 snapshots: %+v", trend)
			}
			recentChart := findComponentByKey(insights, "recap-recent-games-chart")
			if recentChart == nil || recentChart.Type != wire.ComponentChart || recentChart.Kind != wire.ChartKindBar {
				t.Fatalf("expected recent games bar chart fallback, got %+v", recentChart)
			}
			contains(t, string(raw), tc.txt.recap.noBaseline)
		})
	}

	// Mark backlog statuses and observe multiple days across 2025 -> 2026 so trend chart, bar chart, and progress bar populate.
	mark := func(appID uint32, status BacklogStatus) {
		t.Helper()
		contains(t, toolAnswer(t, h, backlogMarkTool, fmt.Sprintf(`{"appid":%d,"status":%q}`, appID, status)), `"available":true`)
	}
	mark(firstApp, BacklogPlaying)
	mark(secondApp, BacklogQueued)
	mark(thirdApp, BacklogUnplayed)

	// Record historical snapshots across dates.
	advanceAndObserve := func(at time.Time, games ...game) {
		setNow(at)
		setLibrary(games...)
		toolAnswer(t, h, playtimeRecapName, `{}`)
	}
	advanceAndObserve(time.Date(2026, time.January, 1, 12, 0, 0, 0, time.UTC),
		game{AppID: firstApp, Name: "Fixture Quest", PlaytimeForever: 150},
		game{AppID: secondApp, Name: "Fixture Rally"},
		game{AppID: thirdApp, Name: "Fixture Maze"},
	)
	advanceAndObserve(time.Date(2026, time.November, 1, 12, 0, 0, 0, time.UTC),
		game{AppID: firstApp, Name: "Fixture Quest", PlaytimeForever: 300},
		game{AppID: secondApp, Name: "Fixture Rally"},
		game{AppID: thirdApp, Name: "Fixture Maze"},
	)
	advanceAndObserve(time.Date(2026, time.November, 14, 12, 0, 0, 0, time.UTC),
		game{AppID: firstApp, Name: "Fixture Quest", PlaytimeForever: 330},
		game{AppID: secondApp, Name: "Fixture Rally", PlaytimeForever: 60},
		game{AppID: thirdApp, Name: "Fixture Maze"},
	)
	setNow(time.Date(2026, time.November, 27, 12, 0, 0, 0, time.UTC))
	setLibrary(
		game{AppID: firstApp, Name: "Fixture Quest", PlaytimeForever: 390},
		game{AppID: secondApp, Name: "Fixture Rally", PlaytimeForever: 120},
		game{AppID: thirdApp, Name: "Fixture Maze"},
	)
	mark(firstApp, BacklogCompleted)
	mark(secondApp, BacklogPlaying)

	// Restart process so everything reads from persisted stores cleanly. The
	// first run's background jobs (artwork prewarm, cache writes) are stopped
	// and waited for first, as on a real process exit, so they never run next
	// to the second run on the same data directory.
	first.work.Close()
	h = startInboxTestHost(t, f, &app{}, clock, dir, "en", `"discovery_tools_enabled":false`)

	for _, tc := range []struct {
		locale string
		txt    *text
	}{
		{"en-US", &english},
		{"zh-Hans-CN", &chinese},
	} {
		t.Run("charts_and_progress/"+tc.locale, func(t *testing.T) {
			nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: tc.locale}
			overview := viewAnswer(t, h, nav)
			insights := act(t, h, nav, overview, recapAction, nil)

			// Month period: 3 daily snapshots in Nov 2026 -> area trend chart with MM-DD labels + bar chart + 50% progress bar.
			raw, _ := json.Marshal(insights)
			if err := exttest.CheckView(raw, false); err != nil {
				t.Fatalf("insights month recap failed exttest.CheckView: %v", err)
			}
			assertNoPlayIconInView(t, "insights-month-"+tc.locale, &insights)

			trend := findComponentByKey(insights, "recap-playtime-trend")
			if trend == nil || trend.Type != wire.ComponentChart || trend.Kind != wire.ChartKindArea ||
				len(trend.Series) != 1 || len(trend.Series[0].Points) != 3 {
				t.Fatalf("expected 3-point area trend chart for month, got %+v", trend)
			}
			pts := trend.Series[0].Points
			if pts[0].Label != "11-01" || pts[0].Value != 5 || pts[1].Label != "11-14" || pts[2].Label != "11-27" || pts[2].Value != 8.5 {
				t.Fatalf("unexpected month trend points: %+v", pts)
			}

			topBar := findComponentByKey(insights, "recap-top-games-chart")
			if topBar == nil || topBar.Type != wire.ComponentChart || topBar.Kind != wire.ChartKindBar ||
				len(topBar.Series) != 1 || len(topBar.Series[0].Points) != 2 {
				t.Fatalf("expected 2-game bar chart for month, got %+v", topBar)
			}
			if topBar.Series[0].Points[0].Label != "Fixture Rally" || topBar.Series[0].Points[0].Value != 2 {
				t.Fatalf("unexpected top bar point[0]: %+v", topBar.Series[0].Points[0])
			}

			prog := findComponentByKey(insights, "recap-backlog-progress")
			if prog == nil || prog.Type != wire.ComponentProgress || prog.Ratio == nil || *prog.Ratio != 0.5 || prog.Value != "50%" {
				t.Fatalf("expected 50%% backlog progress bar, got %+v", prog)
			}

			// Switch to All Time -> crosses 2025 -> 2026 so trend uses YYYY-MM-DD labels.
			allView := act(t, h, nav, insights, recapPeriodAction, map[string]string{"period": string(recapAll)})
			allRaw, _ := json.Marshal(allView)
			if err := exttest.CheckView(allRaw, false); err != nil {
				t.Fatalf("insights all-time recap failed exttest.CheckView: %v", err)
			}
			allTrend := findComponentByKey(allView, "recap-playtime-trend")
			if allTrend == nil || len(allTrend.Series[0].Points) != 5 || allTrend.Series[0].Points[0].Label != "2025-12-10" {
				t.Fatalf("expected 5-point cross-year trend chart, got %+v", allTrend)
			}

			// Click a top game row -> opens Game Detail -> Back returns to Insights Recap preserving period!
			gameRow := findComponentByKey(allView, appIDText(firstApp))
			if gameRow == nil || gameRow.Action == nil || gameRow.Action.ID != "library-game-"+appIDText(firstApp) {
				t.Fatalf("expected clickable recap row for firstApp, got %+v", gameRow)
			}
			detail := act(t, h, nav, allView, gameRow.Action.ID, nil)
			if detail.Title != "Fixture Quest" {
				t.Fatalf("recap game click opened %q, want Fixture Quest", detail.Title)
			}
			back := popTo(t, h, nav, detail, allView)
			if back.Tabs != nil || findSectionByKey(back, "steam-insights-nav") == nil || back.Sections[0].Items[0].Value != insightsViewRecap ||
				back.Sections[1].Items[0].Value != string(recapAll) {
				t.Fatalf("back from game detail did not restore Insights Recap (all): tabs=%+v sections=%+v", back.Tabs, back.Sections[:2])
			}
		})
	}
}

func TestAchievementSprintPins(t *testing.T) {
	for _, version := range []int{12, 15} {
		t.Run(fmt.Sprintf("v%d", version), func(t *testing.T) {
			fake := newFakeSteam(t, time.Second)
			dir := t.TempDir()
			games := []game{{AppID: firstApp, Name: "Long shot", PlaytimeForever: 1}}
			for index := range achievementShowcaseLimit {
				games = append(games, game{AppID: secondApp + uint32(index), Name: fmt.Sprintf("Regular %02d", index), PlaytimeForever: 90})
			}
			seedBacklogGames(t, fake, games, nil, len(games))
			id := appIDText(firstApp)
			setProgress := func(done int) {
				fake.handle(achievementsPath, func(writer http.ResponseWriter, request *http.Request) {
					unlocked := 8
					if request.URL.Query().Get("appid") == id {
						unlocked = done
					}
					items := make([]legacyAchievement, 10)
					for index := range items {
						items[index] = legacyAchievement{ID: fmt.Sprintf("STEP_%d", index), Achieved: new(0)}
						if index < unlocked {
							items[index].Achieved = new(1)
						}
					}
					_ = json.NewEncoder(writer).Encode(map[string]legacyAchievements{"playerstats": {Success: true, Achievements: items}})
				})
			}
			setProgress(1)
			fake.reply(keyAchievementSchema, http.StatusOK, `{"game":{"availableGameStats":{"achievements":[{"name":"STEP_5","hidden":1,"displayName":"Secret ending"}]}}}`)
			application := &app{}
			host := startCacheHost(t, application, fake.http, fake.key, dir, fmt.Sprintf(`{"steam_id":%q}`, fixtureID), time.Now)
			nav := dslNav(version, "en")
			home := viewAnswer(t, host, nav)
			detail := detailActionView(t, application, nav, home, "library-game-"+id, nil)
			target := func(index int) wire.Action {
				t.Helper()
				row := findComponentByKey(detail, fmt.Sprintf("ach-locked-%d", index))
				if row == nil || len(row.Actions) != 1 {
					t.Fatalf("missing sprint action: %+v", row)
				}
				return row.Actions[0].Action
			}
			apply := func(action wire.Action) {
				detail = detailActionView(t, application, nav, detail, action.ID, action.Values)
				requireStoreOK(t, checkDSLVersion(detail, version))
			}
			pin := target(4)
			apply(pin)
			row := findComponentByKey(detail, "ach-locked-0")
			if row.Badge == nil || row.Title != english.achDetail.hiddenTitle || target(0).ID == pin.ID {
				t.Fatalf("hidden pin not promoted: %+v", row)
			}
			raw, _ := json.Marshal(detail)
			assertHidden(t, string(raw), "STEP_5", "Secret ending")
			apply(target(0))
			if _, exists, err := NewBacklogStore(dir).Get(fixtureID, firstApp); err != nil || exists {
				t.Fatalf("unpin left an empty annotation: %v, %v", exists, err)
			}
			apply(pin)
			for index := 1; index < 5; index++ {
				apply(target(index))
			}
			tryInvalid := func(action wire.Action) {
				request := nav
				request.State, request.Action, request.Values = detail.State, action.ID, action.Values
				var failure *ext.Error
				if err := host.Call("ui.action", request, nil); !errors.As(err, &failure) || failure.Code != "invalid" {
					t.Fatalf("unexpected pin result: %v", err)
				}
			}
			tryInvalid(target(5))
			assertHidden(t, markAnswer(t, host, firstApp, `"note":"Continue"`), "STEP_5", "pinned_achievements")
			markAnswer(t, host, firstApp, `"clear":true`)
			entry, _, err := NewBacklogStore(dir).Get(fixtureID, firstApp)
			requireStoreOK(t, err)
			if len(entry.PinnedAchievements) != 5 || entry.PinnedAchievements[0] != "STEP_5" || entry.Note != "" {
				t.Fatalf("annotation editing changed pins: %+v", entry)
			}
			insights := detailActionView(t, application, nav, home, recapAction, nil)
			board := detailActionView(t, application, nav, insights, insightsViewAction, map[string]string{insightsViewField: insightsViewAchievements})
			requireStoreOK(t, checkDSLVersion(board, version))
			rows := componentRows(*findSectionByKey(board, "insights-ach-sprint"))
			if len(rows) != achievementShowcaseLimit || rows[0].Key != "ach-sprint-"+id || rows[0].Value != "10%" || rows[0].Badge.Text != "5 pinned" {
				t.Fatalf("pinned game missing from bounded sprint: %+v", rows)
			}
			setProgress(6)
			board = refreshDetail(t, application, nav, board, nil)
			if findComponentByKey(board, "ach-sprint-"+id) != nil {
				t.Fatal("completed targets still on sprint board")
			}
			tryInvalid(pin)
			if _, exists, err := NewBacklogStore(dir).Get(fixtureID, firstApp); exists || err != nil {
				t.Fatalf("completed pins not cleaned up: %v, %v", exists, err)
			}
			apply(target(5))
			setProgress(7)
			detail = refreshDetail(t, application, nav, detail, nil)
			if findComponentByKey(detail, "ach-locked-0").Badge != nil {
				t.Fatal("completed target still pinned on game detail")
			}
		})
	}
}

func TestInsightsAchievementShowcaseAndSprintBoardBilingual(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	games := []game{
		{AppID: 701, Name: "Perfected Odyssey", PlaytimeForever: 1200},
		{AppID: 702, Name: "Almost There RPG", PlaytimeForever: 600, Playtime2Weeks: 180},
		{AppID: 703, Name: "Three Quarters Tactics", PlaytimeForever: 420},
		{AppID: 704, Name: "Early Story", PlaytimeForever: 180},
		{AppID: 705, Name: "Flaky Achievements", PlaytimeForever: 90},
	}
	ownedRaw, _ := json.Marshal(map[string]any{"response": map[string]any{"game_count": len(games), "games": games}})
	f.reply(ownedPath, http.StatusOK, string(ownedRaw))
	f.reply(recentPath, http.StatusOK, `{"response":{"total_count":1,"games":[{"appid":702,"name":"Almost There RPG","playtime_2weeks":180,"playtime_forever":600}]}}`)
	f.reply(wishlistPath, http.StatusOK, `{"response":{"items":[]}}`)

	scores := map[uint32][2]int{
		701: {10, 10}, // 100% perfected
		702: {9, 10},  // 90%, 1 left -> sprint #1
		703: {3, 4},   // 75%, 1 left -> sprint #2
		704: {1, 10},  // 10% -> neither
	}
	f.handle(achievementsPath, func(w http.ResponseWriter, r *http.Request) {
		rawID, _ := strconv.ParseUint(r.URL.Query().Get("appid"), 10, 32)
		id := uint32(rawID)
		if id == 705 {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		sc := scores[id]
		items := make([]legacyAchievement, sc[1])
		for i := range items {
			items[i] = legacyAchievement{ID: fmt.Sprintf("ACH_%d", i), Achieved: new(0)}
			if i < sc[0] {
				*items[i].Achieved = 1
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]legacyAchievements{
			"playerstats": {Game: "Fixture", Success: true, Achievements: items},
		})
	})
	// Provide schema & global rates for 702 so click-through detail shows easiest locked achievement!
	f.handle(globalAchievementsPath, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"achievementpercentages": map[string]any{
				"achievements": []map[string]any{
					{"name": "ACH_9", "percent": 68.5},
				},
			},
		})
	})
	f.handle(keyAchievementSchema, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"game": map[string]any{
				"availableGameStats": map[string]any{
					"achievements": []map[string]any{
						{"name": "ACH_9", "displayName": "Final Boss Sprint", "description": "Defeat the final boss.", "hidden": 0},
					},
				},
			},
		})
	})

	h := startTestHost(t, f, fixtureID, "US", t.TempDir())

	for _, tc := range []struct {
		locale string
		txt    *text
	}{
		{"en-US", &english},
		{"zh-Hans-CN", &chinese},
	} {
		t.Run(tc.locale, func(t *testing.T) {
			nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: tc.locale}
			overview := viewAnswer(t, h, nav)
			insights := act(t, h, nav, overview, recapAction, nil)
			achView := act(t, h, nav, insights, insightsViewAction, map[string]string{insightsViewField: insightsViewAchievements})

			raw, _ := json.Marshal(achView)
			if err := exttest.CheckView(raw, false); err != nil {
				t.Fatalf("achievements view failed exttest.CheckView: %v", err)
			}
			assertNoPlayIconInView(t, "insights-ach-"+tc.locale, &achView)
			if len(achView.State) >= 2048 {
				t.Fatalf("achievements state too large: %d", len(achView.State))
			}

			// Verify summary stat grid (4 scanned, 23/34 unlocked, 1 perfected, 2 sprint) & partial warning footer.
			statsComp := findComponentByKey(achView, "insights-ach-stats")
			if statsComp == nil || len(statsComp.Stats) != 4 ||
				statsComp.Stats[0].Value != "4" || statsComp.Stats[1].Value != "23 / 34" ||
				statsComp.Stats[2].Value != "1" || statsComp.Stats[3].Value != "2" {
				t.Fatalf("unexpected achievement showcase stats: %+v", statsComp)
			}
			contains(t, achView.Sections[1].Footer, fmt.Sprintf(tc.txt.insights.achPartialNotice, 4, 5))
			contains(t, string(raw), fmt.Sprintf(tc.txt.insights.achCoverage, 4, 5), tc.txt.insights.achCompletionGauge)

			// Verify 100% Perfected row.
			perfRow := findComponentByKey(achView, "ach-perfected-701")
			if perfRow == nil || perfRow.Title != "Perfected Odyssey" || perfRow.Badge == nil || perfRow.Badge.Text != "100%" ||
				perfRow.Thumbnail == nil || perfRow.Action == nil || perfRow.Action.ID != "library-game-701" {
				t.Fatalf("unexpected perfected row: %+v", perfRow)
			}

			// Verify Sprint Board rows + progress bars (702 at 90%, 703 at 75%).
			sprintRow := findComponentByKey(achView, "ach-sprint-702")
			if sprintRow == nil || sprintRow.Value != "90%" || sprintRow.Badge == nil ||
				sprintRow.Badge.Text != fmt.Sprintf(tc.txt.insights.sprintLeftBadge, 1) ||
				sprintRow.Action == nil || sprintRow.Action.ID != "library-game-702" {
				t.Fatalf("unexpected sprint row 702: %+v", sprintRow)
			}
			sprintBar := findComponentByKey(achView, "ach-sprint-progress-702")
			if sprintBar == nil || sprintBar.Type != wire.ComponentProgress || sprintBar.Ratio == nil || *sprintBar.Ratio != 0.9 {
				t.Fatalf("unexpected sprint progress bar 702: %+v", sprintBar)
			}
			sprintBar2 := findComponentByKey(achView, "ach-sprint-progress-703")
			if sprintBar2 == nil || sprintBar2.Ratio == nil || *sprintBar2.Ratio != 0.75 {
				t.Fatalf("unexpected sprint progress bar 703: %+v", sprintBar2)
			}
			// 704 (10%) must not appear in perfected or sprint board.
			if findComponentByKey(achView, "ach-sprint-704") != nil || findComponentByKey(achView, "ach-perfected-704") != nil {
				t.Fatal("10% game 704 should not appear in perfected or sprint board")
			}

			// Click Sprint game 702 -> opens Game Detail showing easiest locked achievement -> Back returns to Achievements!
			detail := act(t, h, nav, achView, sprintRow.Action.ID, nil)
			dRaw, _ := json.Marshal(detail)
			if err := exttest.CheckView(dRaw, false); err != nil {
				t.Fatalf("sprint click-through detail failed exttest.CheckView: %v", err)
			}
			contains(t, string(dRaw), "Almost There RPG", "Final Boss Sprint", "68.5%")
			back := popTo(t, h, nav, detail, achView)
			if back.Tabs != nil || findSectionByKey(back, "steam-insights-nav") == nil || back.Sections[0].Items[0].Value != insightsViewAchievements {
				t.Fatalf("back from sprint detail did not return to Insights Achievements: tabs=%+v sec0=%+v", back.Tabs, back.Sections[0])
			}
		})
	}

	// Empty state when no games are perfected or >=75%.
	t.Run("empty_perfected_and_sprint", func(t *testing.T) {
		fEmpty := newFakeSteam(t, time.Second)
		fEmpty.reply(ownedPath, http.StatusOK, `{"response":{"game_count":1,"games":[{"appid":801,"name":"Just Started","playtime_forever":60}]}}`)
		fEmpty.reply(recentPath, http.StatusOK, `{"response":{"total_count":0}}`)
		fEmpty.reply(wishlistPath, http.StatusOK, `{"response":{"items":[]}}`)
		fEmpty.reply(achievementsPath, http.StatusOK, `{"playerstats":{"success":true,"gameName":"Just Started","achievements":[{"apiname":"A1","achieved":1},{"apiname":"A2","achieved":0},{"apiname":"A3","achieved":0},{"apiname":"A4","achieved":0}]}}`)
		hEmpty := startTestHost(t, fEmpty, fixtureID, "US", t.TempDir())
		nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: "en"}
		v := act(t, hEmpty, nav, viewAnswer(t, hEmpty, nav), recapAction, nil)
		v = act(t, hEmpty, nav, v, insightsViewAction, map[string]string{insightsViewField: insightsViewAchievements})
		raw, _ := json.Marshal(v)
		if err := exttest.CheckView(raw, false); err != nil {
			t.Fatalf("empty showcase failed exttest.CheckView: %v", err)
		}
		if findComponentByKey(v, "ach-perfected-empty") == nil || findComponentByKey(v, "ach-sprint-empty") == nil {
			t.Fatalf("expected both empty states in achievements view: %s", raw)
		}
	})
}

func TestInsightsValueLocalOnlyAndOnDemandHydrationBilingual(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	games := []game{
		{AppID: 901, Name: "Cached Indie", PlaytimeForever: 600},   // 10h; cached ¥10.00 -> ¥1.00/h
		{AppID: 902, Name: "Marathon Epic", PlaytimeForever: 1200}, // 20h; unpriced until hydrated (¥17.00 -> ¥0.85/h)
		{AppID: 903, Name: "Short Co-op", PlaytimeForever: 300},    // 5h; unpriced until hydrated (¥15.00 -> ¥3.00/h)
		{AppID: 904, Name: "Unplayed Title", PlaytimeForever: 0},   // 0h; not hydrated, not ranked
	}
	ownedRaw, _ := json.Marshal(map[string]any{"response": map[string]any{"game_count": len(games), "games": games}})
	f.reply(ownedPath, http.StatusOK, string(ownedRaw))
	f.reply(recentPath, http.StatusOK, `{"response":{"total_count":0}}`)
	f.reply(wishlistPath, http.StatusOK, `{"response":{"items":[]}}`)

	prices := map[string]int{"902": 1700, "903": 1500}
	f.handle(appDetailsPath, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		id := q.Get("appids")
		if q.Get("filters") != "price_overview" || q.Get("cc") != "CN" {
			t.Errorf("unexpected hydration request query: %s", r.URL.RawQuery)
		}
		cents := prices[id]
		_, _ = fmt.Fprintf(w, `{%q:{"success":true,"data":{"price_overview":{"currency":"CNY","final":%d}}}}`, id, cents)
	})

	dir := t.TempDir()
	// Pre-seed local persistent Store cache with 1 game's CN price BEFORE starting the host!
	seedDisk := newCacheDisk(dir, config{}.cacheLimit())
	seedData := newSteamData(config{SteamID: fixtureID, CountryCode: "CN"}, f.key, dir, f.http, cacheEnv{disk: seedDisk, now: time.Now})
	seedData.publicStore.details.Read(context.Background(), "CN/schinese/901", publicStoreDetailTTL, false, func(context.Context) (*publicStoreGameDetail, problem) {
		return &publicStoreGameDetail{AppID: 901, Price: &storePrice{Currency: "CNY", Final: 1000}}, ""
	})

	h := startTestHost(t, f, fixtureID, "CN", dir)

	// Step 1: Open Insights -> Value in both locales; MUST make ZERO Store appDetails network calls!
	for _, tc := range []struct {
		locale string
		txt    *text
	}{
		{"en-US", &english},
		{"zh-Hans-CN", &chinese},
	} {
		nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: tc.locale}
		overview := viewAnswer(t, h, nav)
		insights := act(t, h, nav, overview, recapAction, nil)
		valView := act(t, h, nav, insights, insightsViewAction, map[string]string{insightsViewField: insightsViewValue})

		raw, _ := json.Marshal(valView)
		if err := exttest.CheckView(raw, false); err != nil {
			t.Fatalf("local-only value view (%s) failed exttest.CheckView: %v", tc.locale, err)
		}
		assertNoPlayIconInView(t, "insights-value-local-"+tc.locale, &valView)
		if f.hit(appDetailsPath) != 0 {
			t.Fatalf("opening Value tab made %d unexpected Store price network calls", f.hit(appDetailsPath))
		}

		stats := findComponentByKey(valView, "insights-value-stats")
		if stats == nil || len(stats.Stats) != 4 ||
			stats.Stats[0].Value != "1 / 4" || stats.Stats[1].Value != "¥10.00" ||
			stats.Stats[2].Value != "¥1.00/h" || stats.Stats[3].Value != "1" {
			t.Fatalf("unexpected local-only value stats (%s): %+v", tc.locale, stats)
		}
		if findComponentByKey(valView, "insights-hydrate-value-btn") == nil {
			t.Fatalf("expected on-demand hydrate button when unpriced games exist (%s)", tc.locale)
		}
		row := findComponentByKey(valView, "value-game-901")
		if row == nil || row.Value != "¥1.00/h" || row.Action == nil || row.Action.ID != "library-game-901" {
			t.Fatalf("unexpected cached value row (%s): %+v", tc.locale, row)
		}
	}

	// Step 2: Explicitly trigger insights-hydrate-value button -> fetches missing played games (902 & 903) and returns Toast!
	navZH := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: "zh-Hans-CN"}
	overview := viewAnswer(t, h, navZH)
	insights := act(t, h, navZH, overview, recapAction, nil)
	valView := act(t, h, navZH, insights, insightsViewAction, map[string]string{insightsViewField: insightsViewValue})

	var res wire.ActionResult
	req := navZH
	req.Action, req.State = insightsHydrateValueAction, valView.State
	if err := h.Call("ui.action", req, &res); err != nil {
		t.Fatalf("insights-hydrate-value action failed: %v", err)
	}
	if res.View == nil {
		t.Fatal("insights-hydrate-value returned nil view")
	}
	hydratedRaw, _ := json.Marshal(res.View)
	if err := exttest.CheckView(hydratedRaw, false); err != nil {
		t.Fatalf("hydrated value view failed exttest.CheckView: %v", err)
	}
	assertNoPlayIconInView(t, "insights-value-hydrated", res.View)
	if f.hit(appDetailsPath) != 2 {
		t.Fatalf("expected exactly 2 Store hydration calls (902 & 903), got %d", f.hit(appDetailsPath))
	}
	if !strings.Contains(res.Toast, "3") {
		t.Fatalf("expected hydration toast mentioning 3 priced games, got %q", res.Toast)
	}

	stats := findComponentByKey(*res.View, "insights-value-stats")
	if stats == nil || stats.Stats[0].Value != "3 / 4" || stats.Stats[1].Value != "¥42.00" ||
		stats.Stats[2].Value != "¥0.85/h" || stats.Stats[3].Value != "3" {
		t.Fatalf("unexpected hydrated value stats: %+v", stats)
	}
	// Verify ranking order: #1 Marathon Epic (¥0.85/h), #2 Cached Indie (¥1.00/h), #3 Short Co-op (¥3.00/h).
	rank1 := findComponentByKey(*res.View, "value-game-902")
	rank2 := findComponentByKey(*res.View, "value-game-901")
	rank3 := findComponentByKey(*res.View, "value-game-903")
	if rank1 == nil || !strings.HasPrefix(rank1.Title, "#1 ") || rank1.Value != "¥0.85/h" ||
		rank1.Badge == nil || rank1.Badge.Text != chinese.insights.valueBestBadge ||
		rank2 == nil || !strings.HasPrefix(rank2.Title, "#2 ") || rank2.Value != "¥1.00/h" ||
		rank3 == nil || !strings.HasPrefix(rank3.Title, "#3 ") || rank3.Value != "¥3.00/h" {
		t.Fatalf("unexpected best value ranking: %+v / %+v / %+v", rank1, rank2, rank3)
	}

	// Click #1 best value game -> opens Game Detail -> Back returns to Insights Value!
	detail := act(t, h, navZH, *res.View, rank1.Action.ID, nil)
	if detail.Title != "Marathon Epic" {
		t.Fatalf("value row click opened %q, want Marathon Epic", detail.Title)
	}
	back := popTo(t, h, navZH, detail, *res.View)
	if back.Tabs != nil || findSectionByKey(back, "steam-insights-nav") == nil || back.Sections[0].Items[0].Value != insightsViewValue {
		t.Fatalf("back from value detail did not return to Insights Value: tabs=%+v sec0=%+v", back.Tabs, back.Sections[0])
	}

	// Invalid insights subview or hydrate action outside Insights tab is rejected cleanly.
	for _, badCase := range []struct {
		state  string
		action string
		values map[string]string
	}{
		{valView.State, insightsViewAction, map[string]string{insightsViewField: "bogus"}},
		{overview.State, insightsViewAction, map[string]string{insightsViewField: insightsViewValue}},
		{overview.State, insightsHydrateValueAction, nil},
	} {
		badReq := navZH
		badReq.Action, badReq.State, badReq.Values = badCase.action, badCase.state, badCase.values
		var extErr *ext.Error
		if err := h.Call("ui.action", badReq, nil); !errors.As(err, &extErr) || extErr.Code != "invalid" {
			t.Errorf("expected invalid error for action=%s values=%v, got %v", badCase.action, badCase.values, err)
		}
	}

	// Empty local cache case: 0 cached prices -> graceful empty state & hydrate CTA, 0 Store requests.
	t.Run("empty_local_cache", func(t *testing.T) {
		fEmpty := newFakeSteam(t, time.Second)
		fEmpty.reply(ownedPath, http.StatusOK, string(ownedRaw))
		fEmpty.reply(recentPath, http.StatusOK, `{"response":{"total_count":0}}`)
		fEmpty.reply(wishlistPath, http.StatusOK, `{"response":{"items":[]}}`)
		hEmpty := startTestHost(t, fEmpty, fixtureID, "US", t.TempDir())
		nav := wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: 12, Locale: "en-US"}
		v := act(t, hEmpty, nav, viewAnswer(t, hEmpty, nav), recapAction, nil)
		v = act(t, hEmpty, nav, v, insightsViewAction, map[string]string{insightsViewField: insightsViewValue})
		raw, _ := json.Marshal(v)
		if err := exttest.CheckView(raw, false); err != nil {
			t.Fatalf("empty value view failed exttest.CheckView: %v", err)
		}
		if fEmpty.hit(appDetailsPath) != 0 {
			t.Fatalf("empty local value view made %d Store calls", fEmpty.hit(appDetailsPath))
		}
		st := findComponentByKey(v, "insights-value-stats")
		if st == nil || st.Stats[0].Value != "0 / 4" || st.Stats[1].Value != "—" || st.Stats[2].Value != "—" {
			t.Fatalf("unexpected empty value stats: %+v", st)
		}
		if findComponentByKey(v, "value-ranking-empty") == nil || findComponentByKey(v, "insights-hydrate-value-btn") == nil {
			t.Fatalf("expected empty ranking state and hydrate CTA: %s", raw)
		}
	})
}

func TestInsightsValueAndChartHelpers(t *testing.T) {
	if got := formatCurrencyUnits64("CNY", 123456); got != "¥1234.56" {
		t.Errorf("formatCurrencyUnits64(CNY, 123456) = %q, want ¥1234.56", got)
	}
	if got := formatCurrencyUnits64("USD", 500000000); got != "$5000000.00" {
		t.Errorf("formatCurrencyUnits64(USD, 500000000) = %q", got)
	}
	if got := formatCostPerHour("CNY", 85); got != "¥0.85/h" {
		t.Errorf("formatCostPerHour(CNY, 85) = %q, want ¥0.85/h", got)
	}
	if got := formatCostPerHour("CNY", 0.2); got != "<¥0.01/h" {
		t.Errorf("formatCostPerHour(CNY, 0.2) = %q, want <¥0.01/h", got)
	}
	if got := formatCostPerHour("USD", 0); got != "—" {
		t.Errorf("formatCostPerHour(USD, 0) = %q, want —", got)
	}

	// Verify downsamplePlaytimeSnapshots bounds >30 snapshots while preserving first and last day.
	snaps := make([]PlaytimeSnapshot, 90)
	base := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	for i := range snaps {
		snaps[i] = PlaytimeSnapshot{At: base.AddDate(0, 0, i), TotalMinutes: uint64(100 + i*10)}
	}
	sampled := downsamplePlaytimeSnapshots(snaps, insightsTrendChartMaxPoints)
	if len(sampled) != insightsTrendChartMaxPoints || !sampled[0].At.Equal(snaps[0].At) || !sampled[len(sampled)-1].At.Equal(snaps[89].At) {
		t.Fatalf("unexpected downsampled snapshots: len=%d first=%v last=%v", len(sampled), sampled[0].At, sampled[len(sampled)-1].At)
	}
}

func TestV09V10ColumnsGaugesTablesAndLocalFiltersBilingual(t *testing.T) {
	now := time.Date(2026, time.December, 12, 12, 0, 0, 0, time.UTC)
	friendID := syntheticFriendID(1)
	f := newFakeSteam(t, time.Second)
	games := []game{
		{AppID: firstApp, Name: "Coop Odyssey", PlaytimeForever: 600, Playtime2Weeks: 120},
		{AppID: secondApp, Name: "Arena Clash", PlaytimeForever: 300},
	}
	ownedRaw, _ := json.Marshal(map[string]any{"response": map[string]any{"game_count": len(games), "games": games}})
	f.reply(ownedPath, http.StatusOK, string(ownedRaw))
	f.reply(recentPath, http.StatusOK, fmt.Sprintf(`{"response":{"total_count":1,"games":[{"appid":%d,"name":"Coop Odyssey","playtime_2weeks":120,"playtime_forever":600}]}}`, firstApp))
	f.reply(wishlistPath, http.StatusOK, `{"response":{"items":[]}}`)
	f.reply(friendListPath, http.StatusOK, fmt.Sprintf(`{"friendslist":{"friends":[{"steamid":%q,"relationship":"friend"}]}}`, friendID))
	f.handle(playerPath, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("steamids") == fixtureID {
			_, _ = fmt.Fprintf(w, `{"response":{"players":[{"steamid":%q,"personaname":"Self","communityvisibilitystate":3,"personastate":1}]}}`, fixtureID)
			return
		}
		_, _ = fmt.Fprintf(w, `{"response":{"players":[{"steamid":%q,"personaname":"SquadMate","communityvisibilitystate":3,"personastate":1,"gameid":%q,"gameextrainfo":"Coop Odyssey"}]}}`, friendID, appIDText(firstApp))
	})
	f.handle(storeBrowsePath, func(w http.ResponseWriter, r *http.Request) {
		sendFriendCategories(w, []uint32{firstApp, secondApp}, map[uint32][]int{
			firstApp:  {1, 38}, // Multi-player + Online Co-op
			secondApp: {1, 36}, // Multi-player + Online PvP
		})
	})

	dir := t.TempDir()
	// Seed multi-day playtime + recap snapshots so Insights Recap activates v15 local period switching.
	ptStore := NewPlaytimeSnapshotStore(dir)
	requireStoreOK(t, ptStore.Record(fixtureID, PlaytimeSnapshot{At: now.AddDate(0, 0, -20), OwnedGames: 2, TotalMinutes: 700, UnplayedGames: 0}))
	requireStoreOK(t, ptStore.Record(fixtureID, PlaytimeSnapshot{At: now.AddDate(0, 0, -2), OwnedGames: 2, TotalMinutes: 840, UnplayedGames: 0}))
	_, err := ptStore.observeRecap(fixtureID, recapSnapshot{
		At:       now.AddDate(0, 0, -10),
		Minutes:  map[uint32]uint32{firstApp: 420, secondApp: 280},
		Statuses: map[uint32]BacklogStatus{firstApp: BacklogQueued, secondApp: BacklogPlaying},
	})
	requireStoreOK(t, err)
	requireStoreOK(t, NewBacklogStore(dir).Set(fixtureID, firstApp, BacklogEntry{Status: BacklogPlaying}))

	// Seed cached price so Insights Value emits sortable table + clickable rows.
	seedDisk := newCacheDisk(dir, config{}.cacheLimit())
	seedData := newSteamData(config{SteamID: fixtureID, CountryCode: "US"}, f.key, dir, f.http, cacheEnv{disk: seedDisk, now: func() time.Time { return now }})
	seedData.publicStore.details.Read(context.Background(), "US/english/"+appIDText(firstApp), publicStoreDetailTTL, false, func(context.Context) (*publicStoreGameDetail, problem) {
		return &publicStoreGameDetail{AppID: firstApp, Price: &storePrice{Currency: "USD", Final: 1999}}, ""
	})

	steam := &app{}
	h := startInboxTestHost(t, f, steam, func() time.Time { return now }, dir, "zh-Hans", `"country_code":"US","friends_radar_enabled":true`)

	for _, locale := range []string{"en-US", "zh-Hans"} {
		t.Run(locale, func(t *testing.T) {
			nav15 := dslNav(15, locale)
			overview := viewAnswer(t, h, nav15)

			// V09: Library uses Section.Columns=2 and NEVER puts library games in View.Model.
			lib := act(t, h, nav15, overview, tabAction, map[string]string{tabField: tabLibrary})
			requireStoreOK(t, checkDSLVersion(lib, 15))
			assertNoDevJargonInView(t, "v09-library-"+locale, lib)
			if lib.Model != nil {
				t.Fatalf("V09 library must not pack full library into View.Model: %+v", lib.Model)
			}
			if libSec := findSectionByKey(lib, "library-games"); libSec == nil || libSec.Columns != 2 {
				t.Fatalf("V09 library-games expected Columns=2: %+v", libSec)
			}

			// V09: My Guides uses layout=columns.
			guides := detailActionView(t, steam, nav15, overview, topicsAction, nil)
			requireStoreOK(t, checkDSLVersion(guides, 15))
			assertNoDevJargonInView(t, "v09-guides-"+locale, guides)
			if guides.Layout != wire.LayoutColumns {
				t.Fatalf("V09 My Guides expected layout=columns, got %q", guides.Layout)
			}

			// V10: Insights Recap v15 uses layout=columns + local control_bar + visible period switching.
			recap15 := detailActionView(t, steam, nav15, overview, recapAction, nil)
			requireStoreOK(t, checkDSLVersion(recap15, 15))
			assertNoDevJargonInView(t, "v10-recap15-"+locale, recap15)
			if recap15.Layout != wire.LayoutColumns || recap15.Model == nil || findComponentByKey(recap15, "recap-period-bar") == nil {
				t.Fatalf("V10 recap v15 missing columns layout, model, or period control_bar: layout=%q model=%+v", recap15.Layout, recap15.Model)
			}

			// V10: Insights Achievements uses layout=columns + Tile.gauge for completion ratio.
			ach15 := detailActionView(t, steam, nav15, recap15, insightsViewAction, map[string]string{insightsViewField: insightsViewAchievements})
			requireStoreOK(t, checkDSLVersion(ach15, 15))
			assertNoDevJargonInView(t, "v10-ach15-"+locale, ach15)
			if ach15.Layout != wire.LayoutColumns {
				t.Fatalf("V10 achievements expected layout=columns, got %q", ach15.Layout)
			}
			if g := findTileByKey(ach15, "insights-ach-gauges", "insights-ach-completion-gauge"); g == nil || g.Gauge == nil || g.Image != nil || g.Spark != nil {
				t.Fatalf("V10 achievements missing valid completion gauge tile: %+v", g)
			}

			// V10: Insights Value uses layout=columns + sortable table on v15 (and non-sortable on v12).
			val15 := detailActionView(t, steam, nav15, recap15, insightsViewAction, map[string]string{insightsViewField: insightsViewValue})
			requireStoreOK(t, checkDSLVersion(val15, 15))
			assertNoDevJargonInView(t, "v10-val15-"+locale, val15)
			tbl15 := findComponentByKey(val15, "insights-value-table")
			if val15.Layout != wire.LayoutColumns || tbl15 == nil || tbl15.Type != wire.ComponentTable || !tbl15.Sortable {
				t.Fatalf("V10 value v15 missing layout=columns or sortable table: layout=%q tbl=%+v", val15.Layout, tbl15)
			}
			contains(t, tbl15.Caption, "USD")

			// V10: Friends Co-op v15 uses layout=columns + local mode filter control_bar across Online Co-op & PvP.
			coop15 := detailActionView(t, steam, nav15, overview, friendCoopPrefix+friendID, nil)
			requireStoreOK(t, checkDSLVersion(coop15, 15))
			assertNoDevJargonInView(t, "v10-coop15-"+locale, coop15)
			if coop15.Layout != wire.LayoutColumns || findComponentByKey(coop15, "coop-mode-bar") == nil {
				t.Fatalf("V10 coop v15 missing layout=columns or coop-mode-bar: layout=%q", coop15.Layout)
			}
			coopKeys := []string{"coop-game-" + appIDText(firstApp), "coop-game-" + appIDText(secondApp)}
			if got := visibleDSLKeys(t, coop15, map[string]any{coopModeModelKey: coopModeOnlineCoop}, coopKeys...); len(got) != 1 || got[0] != coopKeys[0] {
				t.Fatalf("V10 coop online_coop filter = %v, want [%s]", got, coopKeys[0])
			}
			if got := visibleDSLKeys(t, coop15, map[string]any{coopModeModelKey: coopModePvP}, coopKeys...); len(got) != 1 || got[0] != coopKeys[1] {
				t.Fatalf("V10 coop pvp filter = %v, want [%s]", got, coopKeys[1])
			}

			// V10: Storage page uses layout=columns.
			storage := act(t, h, nav15, lib, storageAction, nil)
			requireStoreOK(t, checkDSLVersion(storage, 15))
			assertNoDevJargonInView(t, "v10-storage-"+locale, storage)
			if storage.Layout != wire.LayoutColumns {
				t.Fatalf("V10 storage expected layout=columns, got %q", storage.Layout)
			}
		})
	}
}
