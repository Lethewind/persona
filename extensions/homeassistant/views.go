package main

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// This file is the page's presentation: it turns the home, the page's state and the asking app into a wire.View.
// The data (states, areas, history, the logbook) comes from the helpers in page.go and the connector.

// renderTabs is 家 / 动态 / 自动化, with how many alarms there are on 家.
func renderTabs(r *ext.UIRequest, st pageState, v *wire.View, alarms int, rooms []*Area, t *uiTexts) {
	cur := st.Tab
	if cur == "" {
		cur = "home"
	}
	tabList := t.tabChoices()
	switch {
	case r.UIVersion >= 4:
		v.Tabs = &wire.Tabs{Name: "tab", Value: tabValue(st, rooms), Action: wire.Action{ID: "tab"}, Items: tabItems(rooms, alarms, t)}
	case r.UIVersion >= 2:
		v.Sections = append(v.Sections, wire.Section{Items: []wire.Component{{Type: "segmented", Name: "tab", Value: cur,
			Choices: tabList, Action: &wire.Action{ID: "tab"}}}})
	default:
		var rows []wire.Component
		for _, c := range tabList {
			row := wire.Component{Type: "row", Title: c.Title, Action: &wire.Action{ID: "tab:" + c.Value}}
			if c.Value == cur {
				row.Badge = &wire.Badge{Text: t.currentBadge, Tone: "positive"}
			}
			rows = append(rows, row)
		}
		v.Sections = append(v.Sections, wire.Section{Items: rows})
	}
}

// alarmCount is how many alarms the overview's 需要注意 draws (a device's alarms; see gatherHome).
func alarmCount(hm *home, reg *Registry) int {
	n := 0
	for _, s := range hm.States {
		if al, ok := alertOf(s); ok && al.tone == "danger" && hm.visible(s.EntityID) && !regHidden(reg, s.EntityID) {
			n++
		}
	}
	return n
}

// roomPage is one area: a header with its figures, then its devices (a section per kind), sensors or everything.
func (a *app) roomPage(r *ext.UIRequest, hm *home, reg *Registry, st pageState, v *wire.View, tabbed bool, t *uiTexts) {
	ar := hm.areaByID(st.Area)
	if ar == nil {
		v.Sections = append(v.Sections, wire.Section{Items: []wire.Component{{Type: "text", Text: t.errText(errNoEntity), Style: "secondary"}}})
		return
	}
	v.Title = ar.Name
	sum := roomSummary(hm, reg, *ar)
	// the way back to the overview (re-choosing the tab it is on does nothing): a breadcrumb, a 返回 button before UI
	// version 4; none when the room has a tab of its own (roomTabs), which is the way back
	if !tabbed {
		v.Sections = append(v.Sections, crumbs(r, []wire.Crumb{{Title: t.homeTitle, Action: &wire.Action{ID: "home"}}, {Title: ar.Name}}, "home", t))
	}
	if r.UIVersion >= 6 {
		if row, ok := a.scenesRow(hm, reg, ar, t); ok {
			v.Sections = append(v.Sections, wire.Section{Items: []wire.Component{row}})
		}
	}
	if r.UIVersion >= 2 {
		// the room's air first: that is what one opens a room for; the devices' state follows it
		var stats []wire.Stat
		if len(sum.temp) > 0 {
			stats = append(stats, wire.Stat{Label: t.statTemp, Value: tempText(avg(sum.temp))})
		}
		if len(sum.humid) > 0 {
			stats = append(stats, wire.Stat{Label: t.statHumidity, Value: humidText(avg(sum.humid))})
		}
		// a room's tab shows its tiles right under it: how many there are and how many are on would only repeat them
		if len(stats) == 0 && !tabbed {
			n := sum.devices
			if r.UIVersion >= 6 { // its remotes' tiles follow its devices' (roomTiles, #922)
				n += len(remotes(hm, reg, ar))
			}
			stats = append(stats, wire.Stat{Label: t.statDevices, Value: strconv.Itoa(n)})
		}
		if !tabbed {
			stats = append(stats, wire.Stat{Label: t.statOn, Value: strconv.Itoa(sum.on), Tone: toneWhen(sum.on > 0, "positive")})
		}
		if sum.offline > 0 {
			stats = append(stats, wire.Stat{Label: t.statOffline, Value: strconv.Itoa(sum.offline), Tone: "caution"})
		}
		if len(stats) > 0 {
			v.Sections = append(v.Sections, wire.Section{Items: []wire.Component{{Type: "stat_grid", Stats: stats}}})
		}
	} else {
		line := roomLine(sum, t)
		if air := t.airText(sum.temp, sum.humid); air != "" {
			line += " · " + air
		}
		v.Sections = append(v.Sections, wire.Section{Items: []wire.Component{{Type: "text", Text: line, Style: "secondary"}}})
	}
	kindControl(r, st, v, t)
	switch {
	case st.Kind == "devices" && r.UIVersion >= 6:
		a.roomTiles(r, hm, reg, ar, st, v, t)
	case st.Kind == "devices":
		if r.UIVersion >= 2 && a.hasQuick(hm, reg, ar) {
			pick := wire.Component{Type: "segmented", Name: "pick", Value: "toggle", Action: &wire.Action{ID: "pick"},
				Choices: []wire.Choice{{Value: "toggle", Title: t.tapToToggle}, {Value: "open", Title: t.tapToOpen}}}
			if st.Pick {
				pick.Value = "open"
			}
			v.Sections = append(v.Sections, wire.Section{Title: t.tapDeviceTitle, Items: []wire.Component{pick}})
		}
		a.roomDevices(r, hm, reg, ar, st, v, t)
	default:
		a.roomEntities(r, hm, reg, ar, st, v, t)
	}
	v.Sections = append(v.Sections, footer(t))
}

// roomSummary is an area's figures as its page draws them: a device's main entities (its settings folded away),
// what is on and offline, and the room's temperature and humidity (airOf, as the overview's tile says them).
func roomSummary(hm *home, reg *Registry, ar Area) areaSummary {
	var sum areaSummary
	sum.temp, sum.humid = airOf(hm, reg, &ar)
	for _, dr := range deviceRows(hm, reg, &ar) {
		if !counted(dr.s) { // as the overview's tile counts
			continue
		}
		sum.devices++
		if dr.s.Unavailable() {
			sum.offline++
			continue
		}
		if stateTone(dr.s) == "positive" {
			sum.on++
			if len(sum.notable) < 12 {
				sum.notable = append(sum.notable, dr.s)
			}
		}
	}
	return sum
}

// roomLine is a room's one-line summary under its name.
func roomLine(sum areaSummary, t *uiTexts) string { return t.deviceCount(sum.devices) }

// kindControl switches an area between its devices, its sensors and everything.
func kindControl(r *ext.UIRequest, st pageState, v *wire.View, t *uiTexts) {
	choices := t.kindChoices()
	if r.UIVersion >= 2 {
		v.Sections = append(v.Sections, wire.Section{Items: []wire.Component{{Type: "segmented", Name: "kind", Value: st.Kind,
			Choices: choices, Action: &wire.Action{ID: "kind"}}}})
		return
	}
	var rows []wire.Component
	for _, k := range choices {
		c := wire.Component{Type: "row", Title: k.Title, Action: &wire.Action{ID: "kind:" + k.Value}}
		if k.Value == st.Kind {
			c.Badge = &wire.Badge{Text: t.currentBadge, Tone: "positive"}
		}
		rows = append(rows, c)
	}
	v.Sections = append(v.Sections, wire.Section{Items: rows})
}

// hasQuick says whether the room has a device whose row can turn it on or off: only then does the tap mode matter.
func (a *app) hasQuick(hm *home, reg *Registry, ar *Area) bool {
	for _, dr := range deviceRows(hm, reg, ar) {
		s := dr.s
		if !slices.Contains(quickDomains, s.Domain()) || (s.State != "on" && s.State != "off") || a.canWrite(s.Domain(), false) != nil {
			continue
		}
		return true
	}
	return false
}

// roomDevices is an area's devices, a section per kind (灯, 开关, 空调…): a light's or a switch's row turns it on or
// off (st.Pick: opens it), the rest open.
func (a *app) roomDevices(r *ext.UIRequest, hm *home, reg *Registry, ar *Area, st pageState, v *wire.View, t *uiTexts) {
	var shown []devRow
	offline := 0
	for _, dr := range deviceRows(hm, reg, ar) {
		if dr.s.Unavailable() && !st.Offline {
			offline++
			continue
		}
		shown = append(shown, dr)
	}
	sort.SliceStable(shown, func(i, j int) bool {
		di, dj := domainRank(shown[i].s.Domain()), domainRank(shown[j].s.Domain())
		if di != dj {
			return di < dj
		}
		return shortName(hm, shown[i].s) < shortName(hm, shown[j].s)
	})
	quick, n := false, 0
	for i := 0; i < len(shown); {
		d := shown[i].s.Domain()
		j := i
		for j < len(shown) && shown[j].s.Domain() == d {
			j++
		}
		sec := wire.Section{Title: fmt.Sprintf("%s · %d", t.domainName(d), j-i)}
		for _, dr := range shown[i:j] {
			if n == rowsMost {
				sec.Footer = t.listTruncFooter(rowsMost)
				break
			}
			row, q := a.deviceRow(hm, dr, st.Pick, t)
			quick = quick || q
			sec.Items = append(sec.Items, row)
			n++
		}
		if len(sec.Items) > 0 {
			v.Sections = append(v.Sections, sec)
		}
		i = j
	}
	if len(shown) == 0 && offline == 0 {
		v.Sections = append(v.Sections, wire.Section{Items: []wire.Component{emptyItem(r, t.noDevicesTitle, t.noDevicesDetail)}})
	}
	more := offlineRow(offline, st.Offline, t)
	if r.UIVersion < 2 { // before the segmented control, the mode is a row
		switch {
		case st.Pick:
			more = append(more, wire.Component{Type: "row", Title: t.switchBackToggle, Subtitle: t.tapCurrentlyOpen, Action: &wire.Action{ID: "pick"}})
		case quick:
			more = append(more, wire.Component{Type: "row", Title: t.adjustSettings, Subtitle: t.tapHereToOpen, Action: &wire.Action{ID: "pick"}})
		}
	}
	if len(more) > 0 {
		v.Sections = append(v.Sections, wire.Section{Items: more})
	}
}

// roomTiles is an area's devices on UI version 6: a tile each, by kind, with its switch (a tap opens it; its settings
// are folded into it), its remotes after them (remoteTile), the dials of what is on, and the offline ones behind a row.
func (a *app) roomTiles(r *ext.UIRequest, hm *home, reg *Registry, ar *Area, st pageState, v *wire.View, t *uiTexts) {
	var shown []devRow
	offline := 0
	for _, dr := range deviceRows(hm, reg, ar) {
		if dr.s.Unavailable() && !st.Offline {
			offline++
			continue
		}
		shown = append(shown, dr)
	}
	sort.SliceStable(shown, func(i, j int) bool {
		di, dj := domainRank(shown[i].s.Domain()), domainRank(shown[j].s.Domain())
		if di != dj {
			return di < dj
		}
		return shortName(hm, shown[i].s) < shortName(hm, shown[j].s)
	})
	var tiles []wire.Tile
	var dials []wire.Component
	for _, dr := range shown {
		if len(tiles) == tilesMost {
			break
		}
		tile := a.deviceTileL(hm, dr.s, false, t)
		if dr.folded > 0 {
			tile.Subtitle = clip(strings.TrimPrefix(tile.Subtitle+" · "+t.foldedCount(dr.folded), " · "), 80)
		}
		tiles = append(tiles, tile)
		if row, ok := a.dialRow(hm, dr.s, false, t); ok && len(dials) < dialsMost {
			dials = append(dials, row)
		}
	}
	rms := remotes(hm, reg, ar)
	for _, rm := range rms {
		if len(tiles) < tilesMost {
			tiles = append(tiles, a.remoteTile(hm, rm, a.loc(), t))
		}
	}
	if len(tiles) > 0 {
		sec := wire.Section{Title: fmt.Sprintf("%s · %d", t.devicesTitle, len(shown)+len(rms)), Items: []wire.Component{{Type: "grid", Key: "devices", Tiles: tiles, MaxColumns: deviceColumns}}}
		if len(shown)+len(rms) > len(tiles) {
			sec.Footer = t.listTruncFooter(len(tiles))
		}
		v.Sections = append(v.Sections, sec)
	}
	if len(dials) > 0 {
		v.Sections = append(v.Sections, wire.Section{Title: fmt.Sprintf("%s · %d", t.controlsTitle, len(dials)), Items: dials})
	}
	if len(shown) == 0 && len(rms) == 0 && offline == 0 {
		v.Sections = append(v.Sections, wire.Section{Items: []wire.Component{emptyItem(r, t.noDevicesTitle, t.noDevicesDetail)}})
	}
	if more := offlineRow(offline, st.Offline, t); len(more) > 0 {
		v.Sections = append(v.Sections, wire.Section{Items: more})
	}
}

// roomEntities is an area's sensors or everything, one row each.
func (a *app) roomEntities(r *ext.UIRequest, hm *home, reg *Registry, ar *Area, st pageState, v *wire.View, t *uiTexts) {
	var shown []State
	offline, diag := 0, 0
	for _, e := range ar.Entities {
		s, ok := hm.ByID[e]
		if !ok || !inKind(st.Kind, s) {
			continue
		}
		if st.Kind == "sensors" && reg != nil && reg.Entities[e].EntityCategory == "diagnostic" {
			diag++
			continue
		}
		if s.Unavailable() && !st.Offline {
			offline++
			continue
		}
		shown = append(shown, s)
	}
	sort.SliceStable(shown, func(i, j int) bool {
		di, dj := domainRank(shown[i].Domain()), domainRank(shown[j].Domain())
		if di != dj {
			return di < dj
		}
		return shown[i].Name() < shown[j].Name()
	})
	sec := wire.Section{Title: fmt.Sprintf("%s · %d", t.kindTitle(st.Kind), len(shown))}
	for i, s := range shown {
		if i == rowsMost {
			sec.Footer = t.listTruncFooter(rowsMost)
			break
		}
		sec.Items = append(sec.Items, entityRow(hm, s, false, t))
	}
	if len(shown) == 0 {
		sec.Items = append(sec.Items, emptyItem(r, t.emptyKindTitle(st.Kind), t.useSearchDetail))
	}
	if diag > 0 && sec.Footer == "" {
		sec.Footer = t.diagFooter(diag)
	}
	sec.Items = append(sec.Items, offlineRow(offline, st.Offline, t)...)
	v.Sections = append(v.Sections, sec)
}

// searchPage finds any entity by name, id, area or kind.
func (a *app) searchPage(r *ext.UIRequest, hm *home, st pageState, v *wire.View, t *uiTexts) {
	found := hm.match(st.Q, hm.areaByID(st.Area), "", st.Offline)
	sec := wire.Section{Title: t.searchSectionTitle(st.Q, len(found))}
	for i, s := range found {
		if i == searchMost {
			sec.Footer = t.searchTruncFooter(searchMost)
			break
		}
		sec.Items = append(sec.Items, entityRow(hm, s, true, t))
	}
	if len(found) == 0 {
		sec.Items = append(sec.Items, emptyItem(r, t.noMatchesTitle, t.noMatchesDetail))
	}
	if !st.Offline {
		sec.Items = append(sec.Items, wire.Component{Type: "row", Title: t.includeOffline, Action: &wire.Action{ID: "offline"}})
	}
	sec.Items = append(sec.Items, wire.Component{Type: "button", Title: t.back, Action: &wire.Action{ID: "clear"}})
	if r.UIVersion < 3 {
		v.Sections = append(v.Sections, searchField(st.Q, t))
	}
	v.Sections = append(v.Sections, sec, footer(t))
}

// entityPage is one entity: a header, its controls (and the progress bars of what it can dim or move), the rest of
// its device, its last 24 hours and its attributes.
func (a *app) entityPage(ctx context.Context, r *ext.UIRequest, hm *home, reg *Registry, st *pageState, v *wire.View, t *uiTexts) {
	v.RefreshAfter = refreshEntity
	s, ok := hm.ByID[st.Entity]
	if !ok || !hm.visible(st.Entity) {
		v.Sections = []wire.Section{crumbs(r, entityPath(hm, st, st.Entity, t), "back", t),
			{Items: []wire.Component{{Type: "text", Text: t.errText(errNoEntity), Style: "secondary"}}}}
		return
	}
	v.Title = clip(s.Name(), 60)
	if r.UIVersion >= 4 {
		v.Sections = append(v.Sections, wire.Section{Items: []wire.Component{entityHeader(hm, s, r.Location(), t)}})
	} else {
		v.Sections = append(v.Sections, crumbs(r, entityPath(hm, st, clip(shortName(hm, s), 40), t), "back", t))
		facts := []string{t.domainName(s.Domain())}
		if n := hm.areaName(s.EntityID); n != "" {
			facts = append(facts, n)
		}
		facts = append(facts, t.changedPrefix+s.LastChanged.In(r.Location()).Format("01-02 15:04"))
		head := wire.Section{}
		head.Items = append(head.Items,
			wire.Component{Type: "metric", Label: t.statusLabel, Value: orDash(t.stateText(s)), Detail: t.detail(s), Tone: stateTone(s)},
			wire.Component{Type: "text", Text: strings.Join(facts, " · ") + "\n" + s.EntityID, Style: "caption"})
		v.Sections = append(v.Sections, head)
	}

	if cam, ok := cameraSection(r, s, time.Now()); ok {
		v.Sections = append(v.Sections, cam)
	}
	if ctl := a.controlSection(r, s, t); len(ctl.Items) > 0 {
		if p := progressItems(s, t); len(p) > 0 {
			ctl.Items = append(p, ctl.Items...)
		}
		v.Sections = append(v.Sections, ctl)
	} else if p := progressItems(s, t); len(p) > 0 {
		v.Sections = append(v.Sections, wire.Section{Title: t.statusLabel, Items: p})
	}

	if sec, ok := deviceSection(hm, reg, s, st.Sub, t); ok {
		v.Sections = append(v.Sections, sec)
	}
	if hist := a.historySection(ctx, s, r.Location(), t); len(hist.Items) > 0 {
		v.Sections = append(v.Sections, hist)
	}

	var keys []string
	for k := range s.Attributes {
		if !slices.Contains(noisyAttrs, k) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	if len(keys) == 0 {
		return
	}
	if !st.Attrs {
		v.Sections = append(v.Sections, wire.Section{Items: []wire.Component{{Type: "row", Title: t.attrsTitle(len(keys)),
			Subtitle: clip(strings.Join(keys, t.listSep), 60), Action: &wire.Action{ID: "attrs"}}}})
		return
	}
	attrs := wire.Section{Title: t.attrsTitle(len(keys))}
	if r.UIVersion >= 3 {
		tbl := wire.Component{Type: "table", Columns: []wire.TableColumn{{Title: t.attrNameCol}, {Title: t.attrValueCol}}}
		for _, k := range keys {
			if len(tbl.Rows) == 100 {
				break
			}
			tbl.Rows = append(tbl.Rows, []string{k, clip(attrText(s.Attributes[k]), 300)})
		}
		attrs.Items = append(attrs.Items, tbl)
	} else {
		sep := "："
		if !t.isZH {
			sep = ": "
		}
		var lines []string
		for _, k := range keys {
			lines = append(lines, k+sep+clip(attrText(s.Attributes[k]), 120))
		}
		attrs.Items = append(attrs.Items, wire.Component{Type: "text", Text: clip(strings.Join(lines, "\n"), 1900), Style: "secondary"})
	}
	attrs.Items = append(attrs.Items, wire.Component{Type: "row", Title: t.hideAttrs, Action: &wire.Action{ID: "attrs"}})
	v.Sections = append(v.Sections, attrs)
}

// entityHeader is an entity's head: its name, what it is, its state and where it belongs.
func entityHeader(hm *home, s State, loc *time.Location, t *uiTexts) wire.Component {
	h := wire.Component{Type: "header", Title: clip(s.Name(), 80), Subtitle: t.detail(s)}
	if st := t.stateText(s); st != "" {
		h.Badges = append(h.Badges, wire.Badge{Text: clip(st, 12), Tone: stateTone(s)})
	}
	h.Facts = append(h.Facts, wire.Fact{Label: t.factType, Value: t.domainName(s.Domain())})
	if n := hm.areaName(s.EntityID); n != "" {
		h.Facts = append(h.Facts, wire.Fact{Label: t.factArea, Value: n})
	}
	h.Facts = append(h.Facts, wire.Fact{Label: t.factChanged, Value: s.LastChanged.In(loc).Format("01-02 15:04")})
	return h
}

// progressItems are the entity's dials: a light's brightness, a cover's position, a player's volume.
func progressItems(s State, t *uiTexts) []wire.Component {
	var out []wire.Component
	add := func(key, label string, ratio float64, detail string) {
		if ratio < 0 {
			ratio = 0
		}
		if ratio > 1 {
			ratio = 1
		}
		out = append(out, wire.Component{Type: "progress", Key: "progress-" + key, Label: label, Ratio: &ratio, Detail: detail})
	}
	switch s.Domain() {
	case "light":
		if b, ok := s.num("brightness"); ok && b > 0 {
			add("brightness", t.labelBrightness, b/255, fmt.Sprintf("%.0f%%", b/255*100))
		}
	case "fan":
		if p, ok := s.num("percentage"); ok && p > 0 {
			add("percentage", t.labelSpeed, p/100, fmt.Sprintf("%.0f%%", p))
		}
	case "cover", "valve":
		if p, ok := s.num("current_position"); ok {
			add("position", t.labelPosition, p/100, fmt.Sprintf("%.0f%%", p))
		}
	case "media_player":
		if v, ok := s.num("volume_level"); ok && v > 0 {
			add("volume", t.labelVolume, v, fmt.Sprintf("%.0f%%", v*100))
		}
	}
	return out
}

// logPage is 动态: the logbook of the last logHours, a section a day, newest first; an entity that changed more
// than noisyMost times is one row.
func (a *app) logPage(ctx context.Context, r *ext.UIRequest, hm *home, reg *Registry, st pageState, v *wire.View, t *uiTexts) {
	v.Title = t.activityTab
	if r.UIVersion >= 2 {
		which := "devices"
		if st.LogAll {
			which = "all"
		}
		v.Sections = append(v.Sections, wire.Section{Items: []wire.Component{{Type: "segmented", Name: "log", Value: which,
			Choices: []wire.Choice{{Value: "devices", Title: t.logDevices}, {Value: "all", Title: t.logAll}},
			Action:  &wire.Action{ID: "log"}}}})
	} else {
		title := t.logShowAllRow
		if st.LogAll {
			title = t.logDevicesOnly
		}
		v.Sections = append(v.Sections, wire.Section{Items: []wire.Component{{Type: "row", Title: title, Action: &wire.Action{ID: "log"}}}})
	}
	h, _, _ := a.client()
	to := time.Now()
	entries, err := h.Logbook(ctx, to.Add(-logHours*time.Hour), to, "")
	if err != nil {
		v.Sections = append(v.Sections, wire.Section{Items: []wire.Component{{Type: "text", Text: clip(t.logErrPrefix+t.errText(err), 1900), Style: "secondary"}}}, footer(t))
		return
	}
	if !st.LogAll {
		entries = onlyDeviceLog(hm, entries)
	}
	kept, count := keepLog(hm, withoutDiagnostics(hm, reg, entries), nil)
	loc := r.Location()
	now := time.Now().In(loc)

	type day struct {
		key, title string
		items      []wire.Component
	}
	var days []*day
	shown := map[string]bool{}
	rows := 0
	for i := len(kept) - 1; i >= 0; i-- {
		e := kept[i]
		if rows == logRows {
			break
		}
		at := e.When.In(loc)
		what, where, by := logPartsL(hm, e, t)
		sub := []string{}
		if n := count[e.EntityID]; e.EntityID != "" && n > logPageNoisy {
			if shown[e.EntityID] {
				continue
			}
			shown[e.EntityID] = true
			what = t.logChangedTitle(logName(hm, e), n)
			by = t.logLastState(entryStateTextL(hm, e, t))
		}
		for _, p := range []string{where, by} {
			if p != "" {
				sub = append(sub, p)
			}
		}
		row := wire.Component{Type: "row", Title: clip(what, 80), Subtitle: clip(strings.Join(sub, " · "), 120),
			Value: at.Format("15:04")}
		if _, ok := hm.ByID[e.EntityID]; ok {
			row.Action = openAction(e.EntityID)
		}
		key := at.Format("2006-01-02")
		var d *day
		for _, x := range days {
			if x.key == key {
				d = x
			}
		}
		if d == nil {
			d = &day{key: key, title: t.dayTitle(at, now)}
			days = append(days, d)
		}
		d.items = append(d.items, row)
		rows++
	}
	if rows == 0 {
		v.Sections = append(v.Sections, wire.Section{Items: []wire.Component{emptyItem(r, t.logEmptyTitle(logHours, st.LogAll), t.logSwitchToAll)}}, footer(t))
		return
	}
	footerText := ""
	if rows == logRows {
		footerText = t.logTruncFooter(logRows)
	}
	for i, d := range days {
		sec := wire.Section{Title: fmt.Sprintf("%s · %d", d.title, len(d.items)), Items: d.items}
		if i == len(days)-1 {
			sec.Footer = footerText
		}
		v.Sections = append(v.Sections, sec)
	}
	v.Sections = append(v.Sections, footer(t))
}

// onlyDeviceLog keeps the changes a person makes or sees at home: lights, switches, covers, locks, climates,
// players, automations and scenes. Sensors, people and trackers are for the 全部 choice.
func onlyDeviceLog(hm *home, entries []LogEntry) []LogEntry {
	out := make([]LogEntry, 0, len(entries))
	for _, e := range entries {
		if e.EntityID == "" { // the home itself starting, a service answering
			out = append(out, e)
			continue
		}
		s, ok := hm.ByID[e.EntityID]
		if !ok {
			continue
		}
		d := s.Domain()
		if slices.Contains(deviceDomains, d) || d == "automation" || d == "button" || d == "input_button" {
			out = append(out, e)
		}
	}
	return out
}

// withoutDiagnostics leaves out what is not something happening in the home: a signal strength, an uptime, a clock
// sensor or a template helper changing every minute. The registry's diagnostic category is the first filter; the
// rest are the names Home Assistant's own helpers carry.
func withoutDiagnostics(hm *home, reg *Registry, entries []LogEntry) []LogEntry {
	out := make([]LogEntry, 0, len(entries))
	for _, e := range entries {
		if noisyLog(hm, reg, e) {
			continue
		}
		out = append(out, e)
	}
	return out
}

func noisyLog(hm *home, reg *Registry, e LogEntry) bool {
	if reg != nil {
		if re, ok := reg.Entities[e.EntityID]; ok && re.EntityCategory == "diagnostic" {
			return true
		}
	}
	s, ok := hm.ByID[e.EntityID]
	name := strings.TrimSpace(e.Name)
	if ok {
		name = strings.TrimSpace(s.Name())
	} else if name == "" {
		return false
	}
	switch name {
	case "时间", "日期", "日期和时间", "日期时间":
		return true
	}
	if strings.Contains(name, "自定义属性") || strings.Contains(name, "调试") {
		return true
	}
	if s.Domain() == "person" || s.Domain() == "device_tracker" {
		if _, err := time.Parse(time.RFC3339Nano, e.State); err == nil {
			return true
		}
	}
	if s.Domain() != "sensor" {
		return false
	}
	if strings.Contains(name, "时间") || strings.Contains(name, "日期") {
		return true
	}
	switch s.attr("device_class") {
	case "timestamp", "duration":
		return true
	}
	id := strings.ToLower(e.EntityID)
	for _, x := range []string{"sensor.time", "sensor.date", "date_time", "uptime", "_runtime", "_time"} {
		if strings.Contains(id, x) {
			return true
		}
	}
	return false
}

// dayTitle is a log day's section title: 今天, 昨天, else its date and weekday.
func dayTitle(day time.Time, now time.Time) string {
	return zhTexts.dayTitle(day, now)
}

// autoPage is 自动化: the automations (opened: 启用 / 停用, 触发一次), scripts and scenes (run from the row), each
// asking first.
func (a *app) autoPage(r *ext.UIRequest, hm *home, v *wire.View, t *uiTexts) {
	v.Title = t.automationsTab
	loc := r.Location()
	n := 0
	for _, d := range []string{"automation", "script", "scene"} {
		var items []wire.Component
		for _, s := range hm.States {
			if s.Domain() != d || !hm.visible(s.EntityID) {
				continue
			}
			if n == rowsMost {
				break
			}
			items = append(items, a.autoRow(s, loc, t))
			n++
		}
		if len(items) == 0 {
			continue
		}
		sec := wire.Section{Title: t.autoSectionTitle(d, len(items)), Items: items}
		switch d {
		case "automation":
			sec.Footer = t.autoFooter
		case "script", "scene":
			sec.Footer = t.scriptSceneFoot
		}
		v.Sections = append(v.Sections, sec)
	}
	if n == 0 {
		v.Sections = append(v.Sections, wire.Section{Items: []wire.Component{emptyItem(r, t.noAutoTitle, t.noAutoDetail)}})
	}
	v.Sections = append(v.Sections, footer(t))
}

// autoRow is an automation, script or scene: its state, when it last ran, and the tap its kind allows.
func (a *app) autoRow(s State, loc *time.Location, t *uiTexts) wire.Component {
	row := wire.Component{Type: "row", Key: ref("", s.EntityID), Title: clip(s.Name(), 80), Action: openAction(s.EntityID)}
	last := s.attr("last_triggered")
	if s.Domain() == "scene" {
		last = s.State
	}
	if at, err := time.Parse(time.RFC3339Nano, last); err == nil {
		row.Value = at.In(loc).Format("01-02 15:04")
	}
	switch s.Domain() {
	case "script":
		row.Subtitle = t.tapToRunScript
	case "scene":
		row.Subtitle = t.tapToRunScene
	}
	switch {
	case s.Unavailable():
		row.Badge = &wire.Badge{Text: t.badgeOffline, Tone: "caution"}
		return row
	case s.Domain() == "automation" && s.State == "on":
		row.Badge = &wire.Badge{Text: t.badgeEnabled, Tone: "positive"}
	case s.Domain() == "automation":
		row.Badge = &wire.Badge{Text: t.badgeDisabled, Tone: "neutral"}
	case s.Domain() == "script" && s.State == "on":
		row.Badge = &wire.Badge{Text: t.badgeRunning, Tone: "positive"}
	}
	if s.Domain() == "automation" || a.canWrite(s.Domain(), false) != nil {
		return row
	}
	switch {
	case s.Domain() == "scene":
		row.Action = rowDo(s.EntityID, "turn_on")
		row.Action.Confirm = t.confirmRunScene(s.Name())
	case s.State == "on":
		row.Action = rowDo(s.EntityID, "turn_off")
		row.Action.Confirm = t.confirmStopScript(s.Name())
	default:
		row.Action = rowDo(s.EntityID, "turn_on")
		row.Action.Confirm = t.confirmRunScript(s.Name())
	}
	return row
}

// toneWhen is a stat's tone only when it says something (a zero does not need a color).
func toneWhen(on bool, tone string) string {
	if on {
		return tone
	}
	return ""
}
