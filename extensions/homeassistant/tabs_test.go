package main

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Room tabs, the scenes row and 全关 (#634).
func TestRoomTabsScenesAndAllOff(t *testing.T) {
	r := newRichHA(t)
	r.put(State{EntityID: "scene.movie", State: "2026-01-02T03:04:05+00:00", Attributes: map[string]any{"friendly_name": "客厅观影"}})
	r.areas = areasJSON([][3]any{
		{"living", "客厅", []string{"light.living", "light.ceiling", auxSwitch, "switch.ceiling_power_default", "switch.living_plug",
			"switch.living_hidden", speaker, "scene.movie"}},
		{"bedroom", "卧室", []string{"light.bed"}},
		{"empty", "储物间", []string{}}})
	a := richApp(t, r, Config{})
	v, got := renderV(t, a, 6, nil)

	// the rooms with devices are tabs, the empty one is not
	contains(t, got, `[tabs tab="home" home=全屋 room:living=客厅 room:bedroom=卧室 log=动态 auto=自动化]`)
	// 全关 counts what it turns off in the whole home: the lamps (the one in no area too) and the plug, not the lamp's
	// own switch nor a hidden one
	row := tilesOf(v, "scenes")
	if len(row) != 3 || row[2].Title != "新建" || row[0].Title != "全关" || row[0].Subtitle != "4 个开着" || !strings.Contains(row[0].Action.Confirm, "全屋") ||
		row[1].Title != "观影" || !strings.HasPrefix(row[1].Action.ID, "do:scene.movie|turn_on") || row[1].Action.Confirm == "" {
		t.Errorf("the scenes row: %+v", row)
	}

	// a room's tab opens the room, its row its own 全关
	res, st := actV(t, a, 6, pageState{}, "tab", map[string]string{"tab": "room:living"})
	if st.Area != "living" || res.View.Tabs.Value != "room:living" {
		t.Fatalf("the room's tab: %+v, tab %q", st, res.View.Tabs.Value)
	}
	room := tilesOf(res.View, "scenes")
	if len(room) == 0 || room[0].Title != "全关" || room[0].Action.Values["area"] != "living" || !strings.Contains(room[0].Action.Confirm, "客厅") {
		t.Errorf("the room's row: %+v", room)
	}

	// 全关 in the living room: one call per domain, only what the row counted
	r.mu.Lock()
	r.calls = nil
	r.mu.Unlock()
	res, _ = actV(t, a, 6, st, room[0].Action.ID, room[0].Action.Values)
	r.mu.Lock()
	calls := slices.Clone(r.calls)
	r.mu.Unlock()
	if !slices.Equal(calls, []string{"light.turn_off [light.living light.ceiling] {}", "switch.turn_off [switch.living_plug] {}"}) || res.Toast != "关掉了 3 个" {
		t.Errorf("全关: %q, toast %q", calls, res.Toast)
	}
	// an area the page does not know: nothing
	r.mu.Lock()
	r.calls = nil
	r.mu.Unlock()
	unknown := maps.Clone(room[0].Action.Values)
	unknown["area"] = "nowhere"
	if res, _ = actV(t, a, 6, st, "alloff", unknown); r.lastCall() != "" || !strings.Contains(res.Toast, "重新确认") {
		t.Errorf("全关 somewhere else: %q %q", r.lastCall(), res.Toast)
	}

	// more rooms than the tab bar takes: the old tabs and the area filter
	var many [][3]any
	for _, n := range []string{"a", "b", "c", "d", "e", "f"} {
		r.put(State{EntityID: "light.room_" + n, State: "off", Attributes: map[string]any{"friendly_name": "房间" + n + "灯"}})
		many = append(many, [3]any{n, "房间" + n, []string{"light.room_" + n}})
	}
	r.areas = areasJSON(many)
	b := richApp(t, r, Config{})
	v, got = renderV(t, b, 6, nil)
	contains(t, got, `[tabs tab="home" home=家 log=动态 auto=自动化]`)
	if v.Filter == nil {
		t.Errorf("no area filter without room tabs:\n%s", got)
	}
}

func TestAllOffConfirmation(test *testing.T) {
	for _, scope := range []string{"home", "room"} {
		for _, cache := range []string{"warm", "expired"} {
			for _, change := range []string{"add", "remove", "swap", "legacy", "scope", "read-error", "hidden", "area-error", "registry-error", "unchanged"} {
				test.Run(scope+"/"+cache+"/"+change, func(test *testing.T) {
					checkAllOffConfirmation(test, scope, cache, change)
				})
			}
		}
	}
}

func checkAllOffConfirmation(test *testing.T, scope, cache, change string) {
	server := newRichHA(test)
	ids := []string{"light.a", "light.b", "light.c", "light.d"}
	server.state = map[string]State{}
	server.areas = areasJSON([][3]any{{"living", "客厅", ids}})
	set := func(entity, state string) {
		server.put(State{EntityID: entity, State: state, Attributes: map[string]any{"friendly_name": entity}})
	}
	for _, entity := range ids[:3] {
		set(entity, "on")
	}
	set("light.d", "off")
	var failRead atomic.Bool
	server.more = func(response http.ResponseWriter, request *http.Request) bool {
		if request.URL.Path == "/api/states" && failRead.Swap(false) {
			response.WriteHeader(http.StatusServiceUnavailable)
			return true
		}
		return server.serve(response, request)
	}
	extension := richApp(test, server, Config{})
	state := pageState{}
	view, _ := renderV(test, extension, 6, nil)
	if scope == "room" {
		result, next := actV(test, extension, 6, state, "tab", map[string]string{"tab": "room:living"})
		state, view = next, result.View
	}
	row := tilesOf(view, "scenes")
	if len(row) == 0 || row[0].Action == nil || row[0].Action.ID != "alloff" || !strings.Contains(row[0].Action.Confirm, "3 个") {
		test.Fatalf("expected confirmation for three lights, got %+v", row)
	}
	action := row[0].Action
	values := maps.Clone(action.Values)
	switch change {
	case "add":
		set("light.d", "on")
	case "remove":
		set("light.a", "off")
	case "swap":
		set("light.a", "off")
		set("light.d", "on")
	case "legacy":
		values = map[string]string{"area": values["area"]}
	case "scope":
		if scope == "room" {
			values["area"] = ""
		} else {
			values["area"] = "living"
		}
	case "read-error":
		failRead.Store(true)
	case "hidden":
		server.ws.mu.Lock()
		server.ws.entities = []map[string]any{{"entity_id": "light.a", "hidden_by": "user"}}
		server.ws.mu.Unlock()
	case "area-error":
		server.mu.Lock()
		server.areas = "invalid"
		server.mu.Unlock()
	case "registry-error":
		server.ws.mu.Lock()
		server.ws.entities = []map[string]any{{"entity_id": false}}
		server.ws.mu.Unlock()
	}
	if cache == "expired" {
		client, _, _ := extension.client()
		client.mu.Lock()
		client.statesAt = time.Time{}
		client.mu.Unlock()
	}
	result, _ := actV(test, extension, 6, state, action.ID, values)
	server.mu.Lock()
	calls := slices.Clone(server.calls)
	server.mu.Unlock()
	test.Logf("%s calls=%q toast=%q", action.Confirm, calls, result.Toast)
	if change == "unchanged" {
		if !slices.Equal(calls, []string{"light.turn_off [light.a light.b light.c] {}"}) || result.Toast != "关掉了 3 个" {
			test.Error("expected only the three confirmed lights to turn off")
		}
		return
	}
	if len(calls) != 0 || !strings.Contains(result.Toast, "重新确认") {
		test.Error("expected no service call and a request to confirm again")
	}
	refreshed := tilesOf(result.View, "scenes")
	if len(refreshed) == 0 || refreshed[0].Action == nil || refreshed[0].Action.ID != "alloff" {
		test.Fatal("missing refreshed confirmation")
	}
	if change == "add" || change == "remove" || change == "swap" || change == "hidden" {
		if maps.Equal(refreshed[0].Action.Values, action.Values) {
			test.Error("the refreshed action still refers to the original selection")
		}
	}
}

func TestAllOffRetryLocale(test *testing.T) {
	server := newRichHA(test)
	extension := richApp(test, server, Config{})
	view, _ := renderV(test, extension, 6, nil)
	action := tilesOf(view, "scenes")[0].Action
	server.put(State{EntityID: "light.extra", State: "on"})
	for locale, prompt := range map[string]string{"zh-Hans": "重新确认", "ja_JP": "もう一度確認", "en-US": "confirm again"} {
		for _, values := range []map[string]string{nil, action.Values} {
			request := reqV(6, pageState{}, action.ID, values)
			request.Locale = locale
			result, err := extension.action(context.Background(), request)
			if err != nil {
				test.Fatal(err)
			}
			test.Logf("%s last call=%q toast=%q", locale, server.lastCall(), result.Toast)
			if server.lastCall() != "" || !strings.Contains(result.Toast, prompt) {
				test.Errorf("expected a localized retry prompt for %s without any service call", locale)
			}
		}
	}
}

type offRegistryDelay func()

func (delay offRegistryDelay) MarshalJSON() ([]byte, error) {
	delay()
	return []byte("true"), nil
}

func TestAllOffLateAreaRead(test *testing.T) {
	checkAllOffLateRead(test, "areas")
}

func TestAllOffLateRegistryRead(test *testing.T) {
	checkAllOffLateRead(test, "registry")
}

func checkAllOffLateRead(test *testing.T, source string) {
	server := newRichHA(test)
	extension := richApp(test, server, Config{})
	var pending, checking atomic.Bool
	captured := make(chan struct{})
	release := make(chan struct{})
	finished := make(chan error, 1)
	server.more = func(response http.ResponseWriter, request *http.Request) bool {
		if source == "areas" && request.URL.Path == "/api/template" && pending.Swap(false) {
			server.mu.Lock()
			previous := server.areas
			server.mu.Unlock()
			close(captured)
			select {
			case <-release:
				fmt.Fprint(response, previous)
			case <-request.Context().Done():
			}
			return true
		}
		if request.URL.Path == "/api/states" && checking.Swap(false) {
			close(release)
			if err := <-finished; err != nil {
				test.Error(err)
			}
		}
		return server.serve(response, request)
	}
	result, state := actV(test, extension, 6, pageState{}, "tab", map[string]string{"tab": "room:living"})
	action := tilesOf(result.View, "scenes")[0].Action
	client, _, _ := extension.client()
	client.mu.Lock()
	client.areasAt, client.regAt = time.Time{}, time.Time{}
	client.mu.Unlock()
	pending.Store(true)
	if source == "registry" {
		server.ws.mu.Lock()
		server.ws.devices[0]["delay"] = offRegistryDelay(func() {
			if !pending.Swap(false) {
				return
			}
			for _, entity := range server.ws.entities {
				if entity["entity_id"] == "switch.living_plug" {
					entity["hidden_by"] = "user"
				}
			}
			close(captured)
			select {
			case <-release:
			case <-test.Context().Done():
			}
		})
		server.ws.mu.Unlock()
	}
	go func() {
		if source == "registry" {
			_, err := client.Registry(test.Context())
			finished <- err
			return
		}
		_, err := client.Areas(test.Context())
		finished <- err
	}()
	select {
	case <-captured:
	case err := <-finished:
		test.Fatalf("expected an in-flight %s request, got %v", source, err)
	}
	if source == "areas" {
		server.mu.Lock()
		server.areas = areasJSON([][3]any{{"living", "客厅", []string{"light.living", "light.ceiling"}}})
		server.mu.Unlock()
	}
	checking.Store(true)
	result, _ = actV(test, extension, 6, state, action.ID, action.Values)
	server.mu.Lock()
	defer server.mu.Unlock()
	test.Logf("%s calls=%q toast=%q", action.Confirm, server.calls, result.Toast)
	if checking.Load() || len(server.calls) != 0 || !strings.Contains(result.Toast, "重新确认") {
		test.Fatalf("a late %s response must not authorize the previous room selection", source)
	}
	if refreshed := tilesOf(result.View, "scenes"); len(refreshed) == 0 || refreshed[0].Subtitle != "2 个开着" {
		test.Error("the refreshed room should only offer the two remaining lights")
	}
}

func TestAllOffRoomMembership(test *testing.T) {
	server := newRichHA(test)
	extension := richApp(test, server, Config{})
	result, state := actV(test, extension, 6, pageState{}, "tab", map[string]string{"tab": "room:living"})
	action := tilesOf(result.View, "scenes")[0].Action
	server.mu.Lock()
	server.areas = areasJSON([][3]any{{"living", "客厅", []string{"light.living", "light.ceiling"}}})
	server.mu.Unlock()
	result, _ = actV(test, extension, 6, state, action.ID, action.Values)
	test.Logf("%s last call=%q toast=%q", action.Confirm, server.lastCall(), result.Toast)
	if server.lastCall() != "" || !strings.Contains(result.Toast, "重新确认") {
		test.Fatal("a plug left the room, so no domain should receive a command")
	}
	refreshed := tilesOf(result.View, "scenes")[0].Action
	server.mu.Lock()
	server.areas = areasJSON([][3]any{{"living", "客厅", []string{"light.ceiling", "light.living"}}})
	server.mu.Unlock()
	result, _ = actV(test, extension, 6, state, refreshed.ID, refreshed.Values)
	test.Logf("%s last call=%q toast=%q", refreshed.Confirm, server.lastCall(), result.Toast)
	if server.lastCall() != "light.turn_off [light.ceiling light.living] {}" || result.Toast != "关掉了 2 个" {
		test.Error("reordering the same two lights should preserve the selection")
	}
}
