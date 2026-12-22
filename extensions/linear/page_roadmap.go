package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	timelineMonths = 5
	timelineRows   = 60
)

var projectStatusRank = map[string]int{"started": 0, "planned": 1, "paused": 2, "backlog": 3, "completed": 4, "canceled": 5}

func (a *app) roadmapView(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	t := textsFor(r.Locale)
	key, _ := json.Marshal(st.PF)
	page, err := cachedRead(a, "projects:"+string(key), func() (connection[project], error) {
		return a.client.projects(ctx, st.PF, "")
	})
	if err != nil {
		return nil, err
	}
	ws, err := a.workspaceRead(ctx)
	if err != nil {
		return nil, err
	}
	items := page.Nodes
	slices.SortStableFunc(items, func(x, y project) int {
		return cmp.Or(cmp.Compare(projectStatusRank[statusType(x)], projectStatusRank[statusType(y)]), compareDates(x.TargetDate, y.TargetDate))
	})
	inits := []wire.Choice{{Value: "", Title: t.s("allInitiatives")}}
	found := st.PF.Initiative == ""
	for _, in := range ws.Initiatives {
		inits = append(inits, wire.Choice{Value: in.ID, Title: choiceTitle(cmpOr(in.Name, in.ID))})
		found = found || in.ID == st.PF.Initiative
	}
	if !found {
		inits = append(inits, wire.Choice{Value: st.PF.Initiative, Title: clipText(st.PF.Initiative, 40)})
	}
	v := &wire.View{
		Title: t.s("page"), State: encodeState(st), RefreshAfter: 300,
		Tabs:   tabsFor(t, st, strconv.Itoa(len(items))),
		Search: &wire.Search{Placeholder: t.s("search.projects"), Value: st.PF.Query, Action: wire.Action{ID: "search"}},
		Filter: &wire.Filter{Name: "initiative", Title: t.s("initiative"), Choices: inits, Value: st.PF.Initiative, Action: wire.Action{ID: "initiative"}},
	}
	bar := wire.Section{Key: "toolbar", Span: wire.SectionSpanFull, Columns: 3, Items: []wire.Component{
		{Type: wire.ComponentRow, Key: "tb-project", Title: t.s("create.project"), Icon: "plus",
			Action: &wire.Action{ID: "create-project", Push: &wire.Push{State: encodeState(withDraft(pushState(st, modeProjectCreate))), Title: t.s("create.project")}}},
		{Type: wire.ComponentRow, Key: "tb-filters", Title: teamTitle(t, st.PF.Team), Icon: "search", Action: &wire.Action{ID: "filters"}},
	}}
	if st.PF.Team != "" || st.PF.Initiative != "" || st.PF.Query != "" || (st.PF.Status != "" && st.PF.Status != "active") {
		bar.Items = append(bar.Items, wire.Component{Type: wire.ComponentRow, Key: "tb-clear", Title: t.s("clear"), Icon: "minus", Action: &wire.Action{ID: "clear-filters"}})
	}
	var sc []wire.Choice
	for _, s := range []string{"active", "started", "planned", "completed", "all"} {
		sc = append(sc, wire.Choice{Value: s, Title: t.s("ps." + s)})
	}
	bar.Items = append(bar.Items, segmented("pstatus", cmpOr(st.PF.Status, "active"), sc))
	if len(items) > 0 {
		bar.Items = append(bar.Items, roadmapStats(t, items))
	}
	v.Sections = append(v.Sections, bar)
	if len(items) == 0 {
		v.Sections = append(v.Sections, wire.Section{Items: []wire.Component{{Type: wire.ComponentEmpty, Title: t.s("noProjects"), Icon: "folder"}}})
		return v, nil
	}
	if tl, ok := timeline(t, items, time.Now()); ok {
		v.Sections = append(v.Sections, wire.Section{Key: "timeline", Title: t.s("timeline"), Span: wire.SectionSpanFull, Items: []wire.Component{tl}})
	}
	byStatus := map[string]*wire.Section{}
	var order []string
	for _, p := range items {
		typ := statusType(p)
		sec := byStatus[typ]
		if sec == nil {
			title := t.s("ps." + typ)
			if typ == "" {
				title = t.s("unknown")
			}
			sec = &wire.Section{Key: "ps-" + cmpOr(typ, "none"), Title: title, Span: wire.SectionSpanFull, Columns: 2, Collapsible: wire.SectionFoldFlagTrue}
			if typ == "completed" || typ == "canceled" {
				sec.Collapsed = wire.SectionFoldFlagTrue
			}
			byStatus[typ] = sec
			order = append(order, typ)
		}
		sec.Items = append(sec.Items, projectRow(t, st, p, ws))
	}
	for _, typ := range order {
		sec := byStatus[typ]
		sec.Title = clipText(fmt.Sprintf("%s · %d", sec.Title, len(sec.Items)), 2000)
		v.Sections = append(v.Sections, *sec)
	}
	return v, nil
}

func teamTitle(t *texts, team string) string {
	if team == "" {
		return t.s("filters")
	}
	return t.s("team") + ": " + clipText(team, 40)
}

func statusType(p project) string {
	if p.Status == nil {
		return ""
	}
	return p.Status.Type
}

// compareDates puts known dates first, earliest first.
func compareDates(x, y string) int {
	switch {
	case x == y:
		return 0
	case x == "":
		return 1
	case y == "":
		return -1
	}
	return strings.Compare(x, y)
}

func roadmapStats(t *texts, items []project) wire.Component {
	var started, risk int
	var sum float64
	soon := 0
	horizon := time.Now().AddDate(0, 0, 90).Format(time.DateOnly)
	today := time.Now().Format(time.DateOnly)
	for _, p := range items {
		if statusType(p) == "started" {
			started++
		}
		if p.Health == "atRisk" || p.Health == "offTrack" {
			risk++
		}
		if p.TargetDate != "" && p.TargetDate >= today && p.TargetDate <= horizon {
			soon++
		}
		sum += p.Progress
	}
	riskTone := ""
	if risk > 0 {
		riskTone = wire.ToneCaution
	}
	return wire.Component{Type: wire.ComponentStatGrid, Stats: []wire.Stat{
		{Label: t.s("stat.projects"), Value: strconv.Itoa(len(items))},
		{Label: t.s("ps.started"), Value: strconv.Itoa(started)},
		{Label: t.s("stat.atRisk"), Value: strconv.Itoa(risk), Tone: riskTone},
		{Label: t.s("stat.avg"), Value: fmt.Sprintf("%d%%", int(sum/float64(len(items))*100+0.5))},
		{Label: t.s("stat.dueQuarter"), Value: strconv.Itoa(soon)},
	}}
}

// projectRow shows a project with its whole name: status, dates, lead, teams and initiative
// underneath, progress at the end; its menu changes the status in place.
func projectRow(t *texts, st pageState, p project, ws workspace) wire.Component {
	var parts []string
	if p.Status != nil {
		parts = append(parts, p.Status.Name)
	}
	if p.StartDate != "" || p.TargetDate != "" {
		parts = append(parts, cmpOr(p.StartDate, "…")+" → "+cmpOr(p.TargetDate, "…"))
	}
	parts = append(parts, p.Lead.label())
	var keys []string
	for _, tm := range p.Teams.Nodes {
		keys = append(keys, cmpOr(tm.Key, tm.Name))
	}
	parts = append(parts, strings.Join(keys, ", "))
	for _, in := range p.Initiatives.Nodes {
		parts = append(parts, "◇ "+in.Name)
	}
	row := wire.Component{Type: wire.ComponentRow, Key: boundedKey("project-", p.ID), Title: clipText(cmpOr(strings.TrimSpace(p.Name), t.s("untitled")), 2000),
		Subtitle: clipText(strings.Join(nonEmpty(parts), " · "), 2000), Value: fmt.Sprintf("%d%%", int(min(max(p.Progress, 0), 1)*100+0.5)),
		Icon: "chart", IconColor: cmpOr(projectColor(statusType(p)), "gray"), Badge: healthBadge(t, p.Health)}
	if p.ID == "" {
		return row
	}
	ps := pushState(st, modeProject)
	ps.ProjectID = p.ID
	row.Action = &wire.Action{ID: "project", Values: map[string]string{"id": p.ID}, Push: &wire.Push{State: encodeState(ps), Title: clipText(cmpOr(p.Name, t.s("projects")), 200)}}
	for _, typ := range []string{"started", "completed", "paused"} {
		if statusType(p) == typ || len(row.Actions) == 3 {
			continue
		}
		id, err := resolveStatus(ws, "", typ)
		if err != nil {
			continue
		}
		row.Actions = append(row.Actions, wire.RowAction{Title: clipText(t.f("setStatus", t.s("ps."+typ)), 200), Icon: map[string]string{"started": "play", "completed": "check", "paused": "pause"}[typ],
			Action: wire.Action{ID: "project-status", Values: map[string]string{"id": p.ID, "status": id}}})
	}
	return row
}

func projectColor(typ string) string {
	switch typ {
	case "started":
		return "amber"
	case "planned":
		return "blue"
	case "paused":
		return "orange"
	case "completed":
		return "green"
	case "canceled":
		return "red"
	}
	return ""
}

// timeline draws the roadmap as a table: a project per row, a month per column, a bar where
// it runs and ◆ in the month it is due. The months start with the previous one.
func timeline(t *texts, items []project, now time.Time) (wire.Component, bool) {
	first := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC).AddDate(0, -1, 0)
	cols := []wire.TableColumn{{Title: t.s("projects")}, {Title: t.s("progress"), Align: wire.TableAlignEnd}}
	var months []time.Time
	for i := range timelineMonths {
		m := first.AddDate(0, i, 0)
		months = append(months, m)
		cols = append(cols, wire.TableColumn{Title: monthTitle(t, m)})
	}
	var rows [][]string
	var styles []wire.TableCellStyle
	for _, p := range items {
		if p.StartDate == "" && p.TargetDate == "" || len(rows) == timelineRows {
			continue
		}
		start, _ := time.Parse(time.DateOnly, p.StartDate)
		end, _ := time.Parse(time.DateOnly, p.TargetDate)
		if p.StartDate == "" {
			start = end
		}
		if p.TargetDate == "" {
			end = months[len(months)-1].AddDate(0, 1, -1)
		}
		row := []string{clipText(cmpOr(p.Name, t.s("untitled")), 200), fmt.Sprintf("%d%%", int(min(max(p.Progress, 0), 1)*100+0.5))}
		tone := projectStatusTone(statusType(p))
		if p.Health == "atRisk" {
			tone = wire.ToneCaution
		} else if p.Health == "offTrack" {
			tone = wire.ToneDanger
		}
		for i, m := range months {
			next := m.AddDate(0, 1, 0)
			cell := ""
			switch {
			case p.TargetDate != "" && !end.Before(m) && end.Before(next):
				cell = "━━◆"
			case !start.After(next.AddDate(0, 0, -1)) && !end.Before(m):
				cell = "━━━━"
			}
			if cell != "" {
				styles = append(styles, wire.TableCellStyle{Row: len(rows), Col: 2 + i, Tone: tone})
			}
			row = append(row, cell)
		}
		rows = append(rows, row)
	}
	if len(rows) == 0 {
		return wire.Component{}, false
	}
	return wire.Component{Type: wire.ComponentTable, Columns: cols, Rows: rows, CellStyles: styles}, true
}

func monthTitle(t *texts, m time.Time) string {
	if t == locales["zh-Hans"] || t == locales["ja"] {
		return fmt.Sprintf("%d/%d", m.Year()%100, int(m.Month()))
	}
	return m.Format("Jan 06")
}
