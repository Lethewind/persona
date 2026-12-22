package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

func refreshDetail(t *testing.T, application *app, nav wire.UIParams, view wire.View, model map[string]any) wire.View {
	t.Helper()
	for _, action := range wire.Actions(&view) {
		if action.ID != "refresh" {
			continue
		}
		values := make(map[string]string)
		for key, binding := range action.ValueBindings {
			value, err := wire.EvalExpr(binding, model)
			requireStoreOK(t, err)
			values[key] = value.(string)
		}
		if len(values) != len(model) {
			t.Fatalf("refresh did not capture local tab: %v", values)
		}
		updated := detailActionView(t, application, nav, view, action.ID, values)
		requireStoreOK(t, checkDSLVersion(updated, nav.UIVersion))
		if updated.Tabs != nil || !hasAction(updated, "back") || !hasAction(updated, "refresh") {
			t.Fatalf("refresh left detail: %s", updated.State)
		}
		return updated
	}
	t.Fatalf("no refresh action on %q", view.Title)
	return wire.View{}
}

func TestCurrentDetailRefresh(t *testing.T) {
	for _, version := range []int{12, 15} {
		t.Run(fmt.Sprintf("v%d", version), func(t *testing.T) {
			fake := newFakeSteam(t, time.Second)
			application := &app{}
			host := startCacheHost(t, application, fake.http, fake.key, t.TempDir(), fmt.Sprintf(`{"steam_id":%q,"country_code":"US"}`, fixtureID), time.Now)
			nav := dslNav(version, "en")
			home := viewAnswer(t, host, nav)
			id := appIDText(firstApp)
			gameView := act(t, host, nav, home, "library-game-"+id, nil)
			gameView = act(t, host, nav, gameView, backlogEditToggleAction, nil)
			seedBacklogGames(t, fake, []game{{AppID: firstApp, Name: "Updated game", PlaytimeForever: 471}}, nil, 1)
			fake.reply(achievementsPath, http.StatusOK, `{"playerstats":{"success":true,"achievements":[{"achieved":1}]}}`)
			fake.reply(newsForAppPath, http.StatusOK, fmt.Sprintf(`{"appnews":{"appid":%d,"newsitems":[{"gid":"88","date":1731000000,"title":"New patch","feedname":"steam_community_announcements"}]}}`, firstApp))
			refreshed := refreshDetail(t, application, nav, gameView, nil)
			raw, _ := json.Marshal(refreshed)
			contains(t, string(raw), "Updated game", english.playtime(471), "1 / 1", "New patch", "backlog-save")
			popTo(t, host, nav, refreshed, home)

			wish := act(t, host, nav, home, "wish-game-"+id, nil)
			wish = act(t, host, nav, wish, wishlistTargetEditToggleAction, nil)
			seedInboxWishlist(t, fake, inboxFixtureGame{appid: firstApp, final: 123, discount: 60})
			refreshed = refreshDetail(t, application, nav, wish, nil)
			raw, _ = json.Marshal(refreshed)
			contains(t, string(raw), "$1.23", wishlistTargetSaveAction)
			popTo(t, host, nav, refreshed, home)
		})
	}
}

func TestSavedGuideRefreshIsLocal(t *testing.T) {
	for _, version := range []int{12, 15} {
		t.Run(fmt.Sprintf("v%d", version), func(t *testing.T) {
			fake := newFakeSteam(t, time.Second)
			application := &app{}
			startCacheHost(t, application, fake.http, fake.key, t.TempDir(), fmt.Sprintf(`{"steam_id":%q}`, fixtureID), time.Now)
			id := appIDText(firstApp)
			blocked := []string{playerPath, ownedPath, wishlistPath, appDetailsPath, appReviewsPath + id, newsForAppPath}
			for _, path := range blocked {
				fake.reply(path, http.StatusServiceUnavailable, "unavailable")
			}
			name := "Saved adventure"
			save := func(body string) {
				t.Helper()
				_, err := application.stores.topics.Upsert(GameTopicUpdate{
					AppID: firstApp, GameName: &name,
					Sections: []TopicSection{{ID: "intro", Title: "Opening", Kind: "overview", Markdown: "First turn"}, {ID: "boss", Title: "Boss", Kind: "tips", Markdown: body}},
					Tables:   []TopicTable{{ID: "items", Title: "Items", Columns: []string{"Item"}, Rows: [][]string{{"Elixir"}}}},
				}, time.Now())
				requireStoreOK(t, err)
			}
			save("Old strategy")
			nav := dslNav(version, "en")
			guide := detailActionView(t, application, nav, wire.View{}, openTopicPrefix+id, nil)
			guide = detailActionView(t, application, nav, guide, topicActionID(t, guide, "topic-sec-pick-1"), nil)
			save("Updated local strategy")
			var model map[string]any
			if version >= 15 {
				model = map[string]any{topicViewModelKey: topicViewSections}
			}
			updated := refreshDetail(t, application, nav, guide, model)
			raw, _ := json.Marshal(updated)
			contains(t, string(raw), name, "Updated local strategy", "topic-section-md-"+id)
			if version >= 15 {
				updated = refreshDetail(t, application, nav, updated, map[string]any{topicViewModelKey: topicViewTables})
				if string(updated.Model.AdditionalProperties[topicViewModelKey]) != `"tables"` {
					t.Fatal("refresh lost the local guide tab")
				}
			} else {
				updated = detailActionView(t, application, nav, updated, topicViewAction, map[string]string{topicViewField: topicViewTables})
			}
			raw, _ = json.Marshal(updated)
			contains(t, string(raw), "Elixir")
			for _, path := range blocked {
				if fake.hit(path) != 0 {
					t.Errorf("saved guide should not depend on %s", path)
				}
			}
		})
	}
}

func TestGameDetailDoesNotWaitForSlowNews(t *testing.T) {
	for _, version := range []int{12, 15} {
		t.Run(fmt.Sprintf("v%d", version), func(t *testing.T) {
			fake := newFakeSteam(t, 10*time.Second)
			fake.handle(newsForAppPath, func(_ http.ResponseWriter, request *http.Request) { <-request.Context().Done() })
			fake.reply(appDetailsPath, http.StatusServiceUnavailable, "unavailable")
			fake.reply(storeBrowsePath, http.StatusServiceUnavailable, "unavailable")
			dir := t.TempDir()
			requireStoreOK(t, NewBacklogStore(dir).Set(fixtureID, firstApp, BacklogEntry{Rating: 5, Note: "Return to the tower"}))
			host := startTestHost(t, fake, fixtureID, "US", dir)
			nav := dslNav(version, "en")
			start := time.Now()
			detail := act(t, host, nav, wire.View{}, "library-game-"+appIDText(firstApp), nil)
			if elapsed := time.Since(start); elapsed >= batchTimeout/2 {
				t.Fatalf("v%d: slow news held up the detail for %s", version, elapsed)
			}
			raw, _ := json.Marshal(detail)
			contains(t, string(raw), english.playtime(200), "2 / 3", "Return to the tower", "★ 5")
			if fake.hit(newsForAppPath) == 0 || fake.hit(appDetailsPath) != 0 {
				t.Fatal("expected optional news but no blocking Store detail lookup")
			}
		})
	}
}

func TestStoreDetailStartsBeforeWishlistCompletes(t *testing.T) {
	for _, version := range []int{12, 15} {
		t.Run(fmt.Sprintf("v%d", version), func(t *testing.T) {
			fake := newFakeSteam(t, 2*time.Second)
			started := make(chan struct{})
			fake.handle(wishlistPath, func(writer http.ResponseWriter, _ *http.Request) {
				select {
				case <-started:
					writer.WriteHeader(http.StatusServiceUnavailable)
				case <-time.After(time.Second):
					t.Error("store detail was blocked on the wishlist")
				}
			})
			id := appIDText(firstApp)
			fake.handle(appDetailsPath, func(writer http.ResponseWriter, _ *http.Request) {
				close(started)
				fmt.Fprintf(writer, `{"%s":{"success":true,"data":{"steam_appid":%s,"name":"Fresh store page","price_overview":{"currency":"USD","initial":499,"final":499}}}}`, id, id)
			})
			fake.reply(appReviewsPath+id, http.StatusServiceUnavailable, "")
			application := &app{}
			startCacheHost(t, application, fake.http, fake.key, t.TempDir(), fmt.Sprintf(`{"steam_id":%q,"country_code":"US"}`, fixtureID), time.Now)
			view := detailActionView(t, application, dslNav(version, "en"), wire.View{}, openStorePagePrefix+id, nil)
			raw, _ := json.Marshal(view)
			contains(t, string(raw), "Fresh store page", "$4.99")
			if fake.hit(wishlistPath) == 0 {
				t.Fatal("store detail skipped the account lookup")
			}
		})
	}
}
