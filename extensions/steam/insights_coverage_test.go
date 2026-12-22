package main

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

func TestRecapScopeAndPeriodBaselineDSL(t *testing.T) {
	now := time.Date(2026, 12, 2, 1, 0, 0, 0, time.UTC)
	for _, version := range []int{12, 14, 15} {
		server := newFakeSteam(t, time.Second)
		steam := &app{}
		dir := t.TempDir()
		store := NewPlaytimeSnapshotStore(dir)
		for _, at := range []time.Time{now.Add(-72 * time.Hour), now.Add(-2 * time.Hour)} {
			requireStoreOK(t, store.Record(fixtureID, PlaytimeSnapshot{At: at, OwnedGames: 2, TotalMinutes: 190}))
			_, err := store.observeRecap(fixtureID, recapSnapshot{At: at, Minutes: map[uint32]uint32{firstApp: 190, 999: 0}, Statuses: map[uint32]BacklogStatus{firstApp: BacklogQueued}})
			requireStoreOK(t, err)
		}
		host := startInboxTestHost(t, server, steam, func() time.Time { return now }, dir, "zh-Hans", `"country_code":"US"`)
		nav := dslNav(version, "zh-Hans")
		recap := detailActionView(t, steam, nav, viewAnswer(t, host, nav), recapAction, nil)
		requireStoreOK(t, checkDSLVersion(recap, version))
		raw, _ := json.Marshal(recap)
		contains(t, string(raw), "暂无对比基准")
		if version == 15 {
			if findComponentByKey(recap, "recap-backlog-progress-month") != nil || findComponentByKey(recap, "recap-backlog-progress-quarter") == nil {
				t.Fatal("baseline leaked between periods")
			}
			contains(t, string(raw), "2026-11-29", fmt.Sprintf(chinese.recap.coverage, 1, 2, 3))
		} else if findComponentByKey(recap, "recap-backlog-progress") != nil {
			t.Fatal("crossing midnight is not a full day")
		}
		result := steam.readPlaytimeRecap(t.Context(), steam.steamData, &chinese, recapQuarter, 3, false)
		if result.Delta == nil || result.Delta.PlaytimeMinutes != 10 || result.Delta.NewGames != 2 || result.Delta.Progress.AtStart != 1 {
			t.Fatalf("incorrect comparable sample: %+v", result.Delta)
		}
	}
}

func TestValueCoverageDSL(t *testing.T) {
	server := newFakeSteam(t, time.Second)
	steam := &app{}
	host := startInboxTestHost(t, server, steam, time.Now, t.TempDir(), "zh-Hans", `"country_code":"US"`)
	server.reply(wishlistPath, 200, `{"response":{"items":[]}}`)
	for _, version := range []int{12, 14, 15} {
		nav := dslNav(version, "zh-Hans")
		view := viewAnswer(t, host, nav)
		steam.publicStore.details.Read(t.Context(), "US/english/coverage", publicStoreDetailTTL, false, func(context.Context) (*publicStoreGameDetail, problem) {
			return &publicStoreGameDetail{AppID: firstApp, Price: &storePrice{Currency: "EUR", Final: 999}}, ""
		})
		steam.publicStore.details.Read(t.Context(), "US/english/free", publicStoreDetailTTL, false, func(context.Context) (*publicStoreGameDetail, problem) {
			return &publicStoreGameDetail{AppID: secondApp, IsFree: true}, ""
		})
		insights := detailActionView(t, steam, nav, view, recapAction, nil)
		for _, tab := range []string{insightsViewValue, insightsViewAchievements} {
			page := detailActionView(t, steam, nav, insights, insightsViewAction, map[string]string{insightsViewField: tab})
			requireStoreOK(t, checkDSLVersion(page, version))
			raw, _ := json.Marshal(page)
			if tab == insightsViewValue {
				contains(t, findSectionByKey(page, "insights-value-summary").Footer, "未计价 1", "免费 1", "跨币种排除 1")
				contains(t, string(raw), "0 / 3")
				assertHidden(t, string(raw), "9.99")
			} else {
				contains(t, string(raw), "已扫描 3 / 共拥有 3 款游戏", "样本达成率")
			}
		}
	}
}
