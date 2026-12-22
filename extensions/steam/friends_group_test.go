package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func seedGroupFriends(t *testing.T, server *fakeSteam) []string {
	t.Helper()
	var ids []string
	var players []map[string]any
	for index, name := range []string{"Ada", "Bo", "Cy", "Dee", "Eve"} {
		id := syntheticFriendID(index)
		ids = append(ids, id)
		players = append(players, map[string]any{"steamid": id, "personaname": name, "communityvisibilitystate": 3, "personastate": 1})
	}
	server.handle(friendListPath, func(writer http.ResponseWriter, request *http.Request) { sendFriendList(t, writer, request, ids) })
	server.handle(playerPath, func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Query().Get("steamids") == fixtureID {
			fmt.Fprintf(writer, `{"response":{"players":[{"steamid":%q,"personaname":"Me","communityvisibilitystate":3}]}}`, fixtureID)
			return
		}
		json.NewEncoder(writer).Encode(map[string]any{"response": map[string]any{"players": players}})
	})
	server.handle(ownedPath, func(writer http.ResponseWriter, request *http.Request) {
		id := request.URL.Query().Get("steamid")
		if id == ids[2] {
			fmt.Fprint(writer, `{"response":{}}`)
			return
		}
		games := []game{{AppID: 1, Name: "Couch"}, {AppID: 2, Name: "Arena"}, {AppID: 3, Name: "Solo"}, {AppID: 4, Name: "Mystery"}, {AppID: 5, Name: "Not shared"}}
		if id == ids[1] {
			games = games[:4]
		}
		sendFriendGames(writer, games)
	})
	server.reply(wishlistPath, 200, `{"response":{"items":[]}}`)
	server.reply(storeBrowsePath, 200, `{"response":{"store_items":[]}}`)
	server.handle(appDetailsPath, func(writer http.ResponseWriter, request *http.Request) {
		app := request.URL.Query().Get("appids")
		if app == "4" {
			http.Error(writer, "busy", 503)
			return
		}
		category := map[string]int{"1": 39, "2": 36, "3": 2, "5": 1}[app]
		fmt.Fprintf(writer, `{"%s":{"success":true,"data":{"steam_appid":%s,"categories":[{"id":%d},{"id":22}]}}}`, app, app, category)
	})
	return ids
}

func TestGroupCoopSelectionAndModes(t *testing.T) {
	for _, version := range []int{12, 14, 15} {
		t.Run(fmt.Sprint(version), func(t *testing.T) {
			server := newFakeSteam(t, time.Second)
			ids := seedGroupFriends(t, server)
			steam := &app{}
			host := startInboxTestHost(t, server, steam, time.Now, t.TempDir(), "en", `"country_code":"US","friends_radar_enabled":true`)
			nav := dslNav(version, "en")
			step := func(view wire.View, action string, values map[string]string) wire.View {
				result := detailActionView(t, steam, nav, view, action, values)
				requireStoreOK(t, checkDSLVersion(result, version))
				return result
			}
			home := viewAnswer(t, host, nav)
			pick := step(home, coopPickAction, nil)
			for _, id := range ids[:4] {
				pick = step(pick, coopTogglePrefix+id, nil)
			}
			over := nav
			over.State, over.Action = pick.State, coopTogglePrefix+ids[4]
			if _, err := steam.action(t.Context(), &ext.UIRequest{UIParams: over}); err == nil {
				t.Fatal("accepted a fifth friend")
			}
			group := step(pick, coopCompareAction, nil)
			raw, _ := json.Marshal(group)
			contains(t, string(raw), "Couch", "Arena", "Solo", "Mystery", "Cy", english.coopUI.coopUnknown, english.coopUI.privateLibrary)
			assertHidden(t, string(raw), "Not shared")
			if server.hit(appDetailsPath) != 4 {
				t.Fatalf("detail requests: %d", server.hit(appDetailsPath))
			}
			keys := []string{"coop-game-1", "coop-game-2", "coop-game-3", "coop-game-4"}
			for mode, want := range map[string][]string{coopModeOnlineCoop: {keys[0]}, coopModePvP: {keys[1]}, coopModeMultiplayer: keys[:2]} {
				if version >= 15 {
					if shown := visibleDSLKeys(t, group, map[string]any{coopModeModelKey: mode}, keys...); !slices.Equal(shown, want) {
						t.Fatalf("mode %s: %v", mode, shown)
					}
				} else {
					filtered := step(group, coopModeAction, map[string]string{coopModeModelKey: mode})
					for _, key := range keys {
						if (findComponentByKey(filtered, key) != nil) != slices.Contains(want, key) {
							t.Fatalf("mode %s: %s", mode, key)
						}
					}
				}
			}
			restored := step(group, "refresh", nil)
			var state pageState
			requireStoreOK(t, json.Unmarshal([]byte(restored.State), &state))
			if !slices.Equal(state.coopSelection(), ids[:4]) || server.hit(appDetailsPath) != 4 {
				t.Fatalf("selection/cache lost: %s, %d calls", restored.State, server.hit(appDetailsPath))
			}
		})
	}
}

func TestGroupModePagingAndReturn(t *testing.T) {
	server := newFakeSteam(t, time.Second)
	ids := seedGroupFriends(t, server)
	var games []game
	categories := make(map[uint32][]int)
	for id := uint32(1); id <= pageSize+1; id++ {
		games = append(games, game{AppID: id, Name: fmt.Sprintf("Game %d", id)})
		categories[id] = []int{38}
	}
	server.handle(ownedPath, func(writer http.ResponseWriter, request *http.Request) { sendFriendGames(writer, games) })
	server.handle(storeBrowsePath, func(writer http.ResponseWriter, request *http.Request) {
		sendFriendCategories(writer, readCategoryBatch(t, request, "US", "english"), categories)
	})
	steam := &app{}
	host := startInboxTestHost(t, server, steam, time.Now, t.TempDir(), "en", `"country_code":"US","friends_radar_enabled":true`)
	nav := dslNav(15, "en")
	group := detailActionView(t, steam, nav, viewAnswer(t, host, nav), friendCoopPrefix+ids[0], nil)
	pick := detailActionView(t, steam, nav, group, coopPickAction, nil)
	pick = detailActionView(t, steam, nav, pick, coopTogglePrefix+ids[1], nil)
	group = detailActionView(t, steam, nav, pick, coopCompareAction, nil)
	model := map[string]any{coopModeModelKey: coopModeOnlineCoop}
	var next wire.View
	for _, action := range wire.Actions(&group) {
		if action.ID == "coop-next" {
			mode, err := wire.EvalExpr(action.ValueBindings[coopModeModelKey], model)
			requireStoreOK(t, err)
			next = detailActionView(t, steam, nav, group, action.ID, map[string]string{coopModeModelKey: mode.(string)})
		}
	}
	row := findComponentByKey(next, "coop-game-"+appIDText(pageSize+1))
	if row == nil {
		t.Fatal("missing last page")
	}
	detail := detailActionView(t, steam, nav, next, row.Action.ID, nil)
	if result := actionResult(t, host, nav, detail, "back", nil); !result.Pop {
		t.Fatal("detail did not return to group")
	}
	nav.State = next.State
	back, err := steam.render(t.Context(), &ext.UIRequest{UIParams: nav})
	requireStoreOK(t, err)
	requireStoreOK(t, checkDSLVersion(*back, nav.UIVersion))
	var state pageState
	requireStoreOK(t, json.Unmarshal([]byte(back.State), &state))
	if !slices.Equal(state.coopSelection(), ids[:2]) || state.CoopMode != coopModeOnlineCoop || state.CoopPage != 1 || findComponentByKey(*back, row.Key) == nil {
		t.Fatalf("group context lost on return: %s", back.State)
	}
}
