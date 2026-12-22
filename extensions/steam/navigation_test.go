package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"
)

func TestLibraryGameGuideAndComposeStack(t *testing.T) {
	fake := newFakeSteam(t, time.Second)
	games := make([]game, pageSize+1)
	for index := range games {
		games[index] = game{AppID: firstApp + uint32(index), Name: fmt.Sprintf("Rally %02d", index), PlaytimeForever: 60}
	}
	seedBacklogGames(t, fake, games, nil, len(games))
	application := &app{}
	host := startCacheHost(t, application, fake.http, fake.key, t.TempDir(), fmt.Sprintf(`{"steam_id":%q}`, fixtureID), time.Now)
	selected := games[pageSize]
	id := appIDText(selected.AppID)
	for _, version := range []int{12, 15} {
		t.Run(fmt.Sprintf("v%d", version), func(t *testing.T) {
			nav := dslNav(version, "en")
			list := act(t, host, nav, viewAnswer(t, host, nav), tabAction, map[string]string{tabField: tabLibrary})
			list = act(t, host, nav, list, "search", map[string]string{"q": "Rally"})
			list = act(t, host, nav, list, "sort", map[string]string{"order": sortName})
			list = act(t, host, nav, list, playStatusAction, map[string]string{playStatusField: playStatusPlayed})
			list = act(t, host, nav, list, "library-next", nil)
			rows := componentRows(list.Sections[0])
			if len(rows) != 1 || rows[0].Title != selected.Name {
				t.Fatalf("expected last filtered game, got %+v", rows)
			}
			detail := pushedView(t, host, nav, actionResult(t, host, nav, list, rows[0].Action.ID, nil))
			detail = act(t, host, nav, detail, backlogEditToggleAction, nil)
			guide := pushedView(t, host, nav, actionResult(t, host, nav, detail, findComponentByKey(detail, openTopicPrefix+id).Action.ID, nil))
			for range 2 {
				compose := actionResult(t, host, nav, guide, buildTopicPrefix+id, nil)
				if compose.OpenURL != topicComposeURL(topicBuildPromptID, topicBuildPromptText) || compose.View != nil || compose.Pop || compose.Push != nil {
					t.Fatalf("compose changed the Steam stack: %+v", compose)
				}
				active, err := application.stores.topics.Context()
				if err != nil || active == nil || active.AppID != selected.AppID || active.GameName != selected.Name || active.Kind != "topic_build" {
					t.Fatalf("wrong AI context: %+v, %v", active, err)
				}
				nav.State = guide.State
				reopened := viewAnswer(t, host, nav)
				if reopened.State != guide.State || !hasAction(reopened, buildTopicPrefix+id) {
					t.Fatal("reopening Steam after compose lost the selected guide")
				}
				guide = reopened
			}
			gameBack := popTo(t, host, nav, guide, detail)
			if gameBack.Title != selected.Name || gameBack.State != detail.State || !hasAction(gameBack, "backlog-save") {
				t.Fatal("first Back lost the game or its open editor")
			}
			listBack := popTo(t, host, nav, gameBack, list)
			var restored pageState
			requireStoreOK(t, json.Unmarshal([]byte(listBack.State), &restored))
			if listBack.State != list.State || restored.LibraryPage != 1 || restored.Query != "Rally" || restored.Sort != sortName || restored.PlayStatus != playStatusPlayed {
				t.Fatalf("second Back lost the original list: %+v", restored)
			}
		})
	}
}

func TestWishlistStoreShortcutStack(t *testing.T) {
	fake := newFakeSteam(t, time.Second)
	items := make([]inboxFixtureGame, pageSize+1)
	for index := range items {
		items[index] = inboxFixtureGame{appid: firstApp + uint32(index), final: 499, discount: 50}
		fake.reply(appReviewsPath+appIDText(items[index].appid), http.StatusOK, `{"success":1,"query_summary":{"total_reviews":0}}`)
	}
	seedInboxWishlist(t, fake, items...)
	fake.reply(appDetailsPath, http.StatusServiceUnavailable, "")
	application := &app{}
	host := startPublicSteamHost(t, fake, application, t.TempDir(), fmt.Sprintf(`{"steam_id":%q}`, fixtureID))
	for _, version := range []int{12, 15} {
		t.Run(fmt.Sprintf("v%d", version), func(t *testing.T) {
			nav := dslNav(version, "en")
			list := act(t, host, nav, viewAnswer(t, host, nav), tabAction, map[string]string{tabField: tabWishlist})
			list = act(t, host, nav, list, wishFilterAction, map[string]string{wishFilterField: wishFilterDiscount})
			list = act(t, host, nav, list, "wishlist-next", nil)
			rows := componentRows(list.Sections[0])
			if len(rows) != 1 || len(rows[0].Actions) != 1 {
				t.Fatalf("missing store shortcut on second page: %+v", rows)
			}
			store := pushedView(t, host, nav, actionResult(t, host, nav, list, rows[0].Actions[0].Action.ID, nil))
			if findSectionByKey(store, "store-summary") == nil {
				t.Fatal("wishlist shortcut did not open the store")
			}
			back := popTo(t, host, nav, store, list)
			var restored pageState
			requireStoreOK(t, json.Unmarshal([]byte(back.State), &restored))
			if restored.Tab != tabWishlist || restored.WishFilter != wishFilterDiscount || restored.WishPage != 1 || componentRows(back.Sections[0])[0].Key != rows[0].Key {
				t.Fatalf("lost filtered wishlist position: %+v", restored)
			}
		})
	}
}
