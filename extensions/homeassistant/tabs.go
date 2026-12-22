package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// Room tabs and the scenes row (#634): a small home (at most roomTabsMost rooms with devices, Home Assistant's own
// areas, UI version 6) has its rooms as tabs on top, between 全屋 and 动态 / 自动化, as a home app has them; a room's
// tab is the room's page without a breadcrumb (the tabs are the way back), and the area filter goes (the tabs are it).
// 全屋 and each room start with a row of scenes: 全关 when something is on, then Home Assistant's scenes and scripts;
// 全屋's starts with the user's own shortcuts and ends with 新建, which makes one (shortcuts.go, #639).

const (
	roomTabsMost = 5 // 全屋 + rooms + 动态 + 自动化 within a tab bar's 8
	roomTab      = "room:"
	scenesMost   = 20 // a carousel takes 20
)

// offDomains are what 全关 turns off.
var offDomains = []string{"light", "switch", "fan"}

// roomTabs are the rooms that get a tab: the areas with a device or a remote, in Home Assistant's order; nil when the
// home has more than roomTabsMost of them, none, or no areas of its own, or the app draws no tiles.
func roomTabs(r *ext.UIRequest, hm *home, reg *Registry) []*Area {
	if r.UIVersion < 6 || hm.ByType {
		return nil
	}
	var out []*Area
	for i := range hm.Areas {
		ar := &hm.Areas[i]
		if len(deviceRows(hm, reg, ar)) > 0 || len(remotes(hm, reg, ar)) > 0 {
			out = append(out, ar)
		}
	}
	// a room's tab says its id (roomTab): an id longer than a tab's value takes leaves the home without them
	if len(out) > roomTabsMost || slices.ContainsFunc(out, func(ar *Area) bool { return len(roomTab)+len(ar.ID) > idMost }) {
		return nil
	}
	return out
}

// tabValue is the tab st is on: a room's (room:<id>) when it is on a room that has a tab, else its own.
func tabValue(st pageState, rooms []*Area) string {
	if st.Area != "" && slices.ContainsFunc(rooms, func(ar *Area) bool { return ar.ID == st.Area }) {
		return roomTab + st.Area
	}
	if st.Tab == "" {
		return "home"
	}
	return st.Tab
}

// tabItems are the tabs: 家 (全屋 when the rooms follow it), the rooms, 动态, 自动化.
func tabItems(rooms []*Area, alarms int, t *uiTexts) []wire.Tab {
	var out []wire.Tab
	for _, c := range t.tabChoices() {
		tab := wire.Tab{Value: c.Value, Title: c.Title}
		if c.Value == "home" {
			if alarms > 0 {
				tab.Badge = fmt.Sprint(min(alarms, 99))
			}
			if len(rooms) > 0 {
				tab.Title = t.allHomeTab
			}
			out = append(out, tab)
			for _, ar := range rooms {
				out = append(out, wire.Tab{Value: roomTab + ar.ID, Title: clip(ar.Name, 20)})
			}
			continue
		}
		out = append(out, tab)
	}
	return out
}

// offTargets are what 全关 turns off in ar (the whole home when nil): the lights, switches and fans that are on, that
// the page shows, that are not a device's setting or accessory switch, of a domain the settings allow.
func (a *app) offTargets(hm *home, reg *Registry, ar *Area) []State {
	var ids []string
	if ar != nil {
		ids = ar.Entities
	} else {
		for _, s := range hm.States {
			ids = append(ids, s.EntityID)
		}
	}
	var out []State
	for _, e := range ids {
		s, ok := hm.ByID[e]
		d := s.Domain()
		if !ok || s.State != "on" || !slices.Contains(offDomains, d) || !hm.visible(e) || regHidden(reg, e) ||
			reg.skip(e, hm.ByID) != "" || a.canWrite(d, false) != nil {
			continue
		}
		out = append(out, s)
	}
	return out
}

func offSelection(area string, targets []State) string {
	ids := make([]string, 0, len(targets))
	for _, target := range targets {
		ids = append(ids, target.EntityID)
	}
	slices.Sort(ids)
	encoded, _ := json.Marshal(ids)
	return pinKey(area, encoded)
}

// scenesRow is the row at the top of 全屋 (ar nil) or a room: 全关 when something is on there, then its scenes and
// scripts (asking first, as their rows do). ok is false when it has none of them.
func (a *app) scenesRow(hm *home, reg *Registry, ar *Area, t *uiTexts) (wire.Component, bool) {
	var tiles []wire.Tile
	where, id := t.allOffWhereHome, ""
	if ar != nil {
		where, id = ar.Name, ar.ID
	}
	// the user's own shortcuts first (shortcuts.go), on 全屋
	mine := map[string]bool{}
	if ar == nil {
		tiles = append(tiles, a.shortcutTiles(hm, t)...)
		for _, sc := range hm.Shortcuts {
			mine[sc.entity()] = true
		}
	}
	if on := a.offTargets(hm, reg, ar); len(on) > 0 {
		tiles = append(tiles, wire.Tile{Key: "alloff", Title: t.allOffTitle, Subtitle: t.countOnUnits(len(on)), Icon: "power", Color: "gray",
			Action: &wire.Action{ID: "alloff", Values: map[string]string{"area": id, "selection": offSelection(id, on)},
				Confirm: t.allOffConfirm(where, len(on))}})
	}
	ids := hm.States
	if ar != nil {
		ids = nil
		for _, e := range ar.Entities {
			if s, ok := hm.ByID[e]; ok {
				ids = append(ids, s)
			}
		}
	}
	for _, s := range ids {
		d := s.Domain()
		if (d != "scene" && d != "script") || mine[s.EntityID] || !hm.visible(s.EntityID) || regHidden(reg, s.EntityID) || offline(s) ||
			len(tiles) == scenesMost {
			continue
		}
		row := a.autoRow(s, a.loc(), t)
		tile := wire.Tile{Key: ref("sc:", s.EntityID), Title: clip(shortName(hm, s), 40), Icon: entityIcon(s), Color: "amber",
			Active: d == "script" && s.State == "on", Action: row.Action}
		if row.Action == nil || !strings.HasPrefix(row.Action.ID, "do") {
			tile.Action = openAction(s.EntityID)
		}
		tiles = append(tiles, tile)
	}
	if ar == nil && a.canMakeShortcuts(hm) {
		tiles = append(tiles[:min(len(tiles), scenesMost-1)], newShortcutTile(t))
	}
	if len(tiles) == 0 {
		return wire.Component{}, false
	}
	return wire.Component{Type: "carousel", Key: "scenes", Width: "narrow", Tiles: tiles}, true
}

var offPrompts = map[string]struct{ unverified, changed error }{
	"zh": {
		unverified: errors.New("没能核对要关闭的设备，没有执行全关。请重新确认。"),
		changed:    errors.New("要关闭的设备变了，没有执行全关。请重新确认。"),
	},
	"en": {
		unverified: errors.New("We couldn't verify the devices. Nothing was turned off. Please confirm again."),
		changed:    errors.New("The device list changed. Nothing was turned off. Please confirm again."),
	},
	"ja": {
		unverified: errors.New("対象の機器を確認できなかったため、何もオフにしていません。もう一度確認してください。"),
		changed:    errors.New("対象の機器が変わったため、何もオフにしていません。もう一度確認してください。"),
	},
}

func (extension *app) allOff(ctx context.Context, request *ext.UIRequest) (string, error) {
	t := textsFor(request.Locale)
	language, _, _ := strings.Cut(strings.ReplaceAll(strings.TrimSpace(request.Locale), "_", "-"), "-")
	var prompts struct{ unverified, changed error }
	switch strings.ToLower(language) {
	case "", "zh":
		prompts = offPrompts["zh"]
	case "ja":
		prompts = offPrompts["ja"]
	default:
		prompts = offPrompts["en"]
	}
	area, selection := request.Values["area"], request.Values["selection"]
	client, config, _ := extension.client()
	if selection == "" || !client.configured() {
		return "", prompts.unverified
	}
	states, err := client.States(ctx, 0)
	if err != nil {
		return "", prompts.unverified
	}
	metadata := &ha{base: client.base, token: client.token, http: client.http}
	areas, err := metadata.Areas(ctx)
	if err != nil {
		return "", prompts.unverified
	}
	defer metadata.closeWS()
	registry, err := metadata.Registry(ctx)
	if err != nil {
		return "", prompts.unverified
	}
	client.mu.Lock()
	client.areas, client.areasAt = areas, metadata.areasAt
	client.reg, client.regAt = registry, metadata.regAt
	client.mu.Unlock()
	current := buildHome(config, states, areas, nil)
	var room *Area
	if area != "" {
		room = current.areaByID(area)
		if room == nil {
			return "", prompts.unverified
		}
	}
	if active, _, _ := extension.client(); active != client {
		return "", prompts.unverified
	}
	targets := extension.offTargets(current, registry, room)
	if len(targets) == 0 || selection != offSelection(area, targets) {
		return "", prompts.changed
	}
	byDomain := map[string][]string{}
	for _, target := range targets {
		domain := target.Domain()
		byDomain[domain] = append(byDomain[domain], target.EntityID)
	}
	for _, domain := range offDomains {
		if len(byDomain[domain]) == 0 {
			continue
		}
		if _, err := extension.run(ctx, call{Domain: domain, Service: "turn_off", Entities: byDomain[domain]}); err != nil {
			return "", err
		}
	}
	return t.allOffDone(len(targets)), nil
}
