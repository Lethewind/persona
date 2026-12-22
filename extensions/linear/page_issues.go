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

var stateRank = map[string]int{"triage": 0, "backlog": 1, "unstarted": 2, "started": 3, "completed": 4, "canceled": 5}

func stateIcon(typ string) (string, string) {
	switch typ {
	case "triage":
		return "warning", "orange"
	case "backlog":
		return "list", "gray"
	case "unstarted":
		return "pause", "gray"
	case "started":
		return "play", "amber"
	case "completed":
		return "check", "green"
	case "canceled":
		return "stop", "gray"
	}
	return "list", "gray"
}

func stateTone(typ string) string {
	switch typ {
	case "started":
		return wire.ToneCaution
	case "completed":
		return wire.TonePositive
	case "canceled":
		return wire.ToneNeutral
	}
	return wire.ToneNeutral
}

func priorityBadge(t *texts, p int) *wire.Badge {
	switch p {
	case 1:
		return &wire.Badge{Text: t.s("p.1"), Tone: wire.ToneDanger}
	case 2:
		return &wire.Badge{Text: t.s("p.2"), Tone: wire.ToneCaution}
	}
	return nil
}

func tabsFor(t *texts, st pageState, badge string) *wire.Tabs {
	items := make([]wire.Tab, 0, len(tabs))
	for _, v := range tabs {
		tab := wire.Tab{Value: v, Title: t.s("tab." + v)}
		if v == st.Tab {
			tab.Badge = badge
		}
		items = append(items, tab)
	}
	return &wire.Tabs{Name: "tab", Value: st.Tab, Items: items, Action: wire.Action{ID: "tab"}}
}

func teamFilter(t *texts, teams []team, value string) *wire.Filter {
	choices := []wire.Choice{{Value: "", Title: t.s("allTeams")}}
	found := value == ""
	for _, tm := range teams {
		key := cmpOr(tm.Key, tm.ID)
		choices = append(choices, wire.Choice{Value: key, Title: clipText(cmpOr(tm.Name, key), 200)})
		found = found || key == value
	}
	if !found {
		choices = append(choices, wire.Choice{Value: value, Title: clipText(value, 200)})
	}
	if len(choices) < 2 {
		return nil
	}
	return &wire.Filter{Name: "team", Title: t.s("team"), Choices: choices, Value: value, Action: wire.Action{ID: "team"}}
}

func segmented(name, value string, choices []wire.Choice) wire.Component {
	return wire.Component{Type: wire.ComponentSegmented, Name: name, Value: value, Choices: choices, Action: &wire.Action{ID: name}}
}

// loadIssues reads the first page and the pages Load more added, each cached briefly.
func (a *app) loadIssues(ctx context.Context, f issueFilter, st pageState) ([]issue, bool, error) {
	order := "updatedAt"
	if st.Order == "created" {
		order = "createdAt"
	}
	key, _ := json.Marshal(f)
	var all []issue
	cursor := ""
	for page := 0; page <= st.Pages; page++ {
		c := cursor
		conn, err := cachedRead(a, "issues:"+string(key)+":"+order+":"+c, func() (connection[issue], error) {
			return a.client.issues(ctx, f, c, order)
		})
		if err != nil {
			return nil, false, err
		}
		all = append(all, conn.Nodes...)
		if !conn.PageInfo.HasNextPage || conn.PageInfo.EndCursor == "" {
			return dedupe(all), false, nil
		}
		cursor = conn.PageInfo.EndCursor
	}
	return dedupe(all), true, nil
}

func dedupe(items []issue) []issue {
	seen := map[string]bool{}
	out := items[:0]
	for _, it := range items {
		if it.ID == "" || seen[it.ID] {
			continue
		}
		seen[it.ID] = true
		out = append(out, it)
	}
	return out
}

func (a *app) issuesView(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	t := textsFor(r.Locale)
	teams, err := a.teamsRead(ctx)
	if err != nil {
		return nil, err
	}
	f := st.F
	if st.Tab == tabMy {
		f.Assignee = "me"
	}
	items, hasMore, err := a.loadIssues(ctx, f, st)
	if err != nil {
		return nil, err
	}
	sortIssues(items, st.Order)
	group := cmpOr(st.Group, "state")
	v := &wire.View{
		Title: t.s("page"), State: encodeState(st), RefreshAfter: 120,
		Tabs:   tabsFor(t, st, strconv.Itoa(len(items))),
		Search: &wire.Search{Placeholder: t.s("search"), Value: st.F.Query, Action: wire.Action{ID: "search"}},
		Filter: teamFilter(t, teams, st.F.Team),
	}
	v.Sections = append(v.Sections, a.toolbar(ctx, t, st, items))
	if len(items) == 0 {
		empty := t.s("noIssues")
		if st.Tab == tabMy && f.active() == 1 && f.Query == "" {
			empty = t.s("noAssigned")
		}
		v.Sections = append(v.Sections, wire.Section{Span: wire.SectionSpanFull, Items: []wire.Component{{Type: wire.ComponentEmpty, Title: empty, Icon: "check",
			Button: &wire.EmptyButton{Title: t.s("create"), Action: createAction(t, st, "")}}}})
		return v, nil
	}
	moves := stateMoves(teams)
	budget := maxViewItems - 20
	if st.Tab == tabBoard {
		v.Layout = wire.LayoutColumns
		v.Sections = append(v.Sections, boardSections(t, st, teams, items, moves, &budget)...)
	} else {
		v.Sections = append(v.Sections, listSections(t, st, group, items, moves, &budget)...)
	}
	if hasMore && st.Pages < maxPages {
		last := &v.Sections[len(v.Sections)-1]
		last.More = &wire.More{Title: t.s("more"), Action: wire.Action{ID: "more"}}
	}
	return v, nil
}

func createAction(t *texts, st pageState, projectID string) wire.Action {
	ps := pushState(st, modeCreate)
	ps.DraftID, ps.Create = randomID(), createArgs{ProjectID: projectID}
	return wire.Action{ID: "create", Values: map[string]string{"project_id": projectID}, Push: &wire.Push{State: encodeState(ps), Title: t.s("create")}}
}

// toolbar is the first, full-width section: quick actions, grouping and order, the filters
// in force and, on My issues, a glance at what needs attention.
func (a *app) toolbar(ctx context.Context, t *texts, st pageState, items []issue) wire.Section {
	sec := wire.Section{Key: "toolbar", Span: wire.SectionSpanFull, Columns: 3}
	filterTitle := t.s("filters")
	if n := st.F.active(); n > 0 {
		filterTitle = t.f("filters.n", n)
	}
	sec.Items = append(sec.Items,
		wire.Component{Type: wire.ComponentRow, Key: "tb-create", Title: t.s("create"), Icon: "plus", Action: ptr(createAction(t, st, ""))},
		wire.Component{Type: wire.ComponentRow, Key: "tb-filters", Title: filterTitle, Icon: "search", Action: &wire.Action{ID: "filters"}},
	)
	if st.F.active() > 0 || st.F.Query != "" {
		sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentRow, Key: "tb-clear", Title: t.s("clear"), Icon: "minus", Action: &wire.Action{ID: "clear-filters"}})
	} else {
		sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentRow, Key: "tb-project", Title: t.s("create.project"), Icon: "folder",
			Action: &wire.Action{ID: "create-project", Push: &wire.Push{State: encodeState(withDraft(pushState(st, modeProjectCreate))), Title: t.s("create.project")}}})
	}
	if summary := a.filterSummary(ctx, t, st.F); summary != "" {
		sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentText, Text: clipText(summary, 2000), Style: wire.TextStyleSecondary})
	}
	if st.Tab != tabBoard {
		gc := make([]wire.Choice, 0, len(groups))
		for _, g := range groups {
			gc = append(gc, wire.Choice{Value: g, Title: t.s("g." + g)})
		}
		sec.Items = append(sec.Items, segmented("group", cmpOr(st.Group, "state"), gc))
	}
	oc := make([]wire.Choice, 0, len(orders))
	for _, o := range orders {
		oc = append(oc, wire.Choice{Value: o, Title: t.s("o." + o)})
	}
	sec.Items = append(sec.Items, segmented("order", cmpOr(st.Order, "updated"), oc))
	if st.Tab == tabMy && len(items) > 0 {
		var started, overdue, soon, urgent int
		today := time.Now().Format(time.DateOnly)
		week := time.Now().AddDate(0, 0, 7).Format(time.DateOnly)
		for _, it := range items {
			if it.State.Type == "started" {
				started++
			}
			if it.DueDate != "" && it.DueDate < today {
				overdue++
			} else if it.DueDate != "" && it.DueDate <= week {
				soon++
			}
			if it.Priority == 1 {
				urgent++
			}
		}
		stat := func(label string, n int, tone string) wire.Stat {
			if n == 0 {
				tone = ""
			}
			return wire.Stat{Label: label, Value: strconv.Itoa(n), Tone: tone}
		}
		sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentStatGrid, Stats: []wire.Stat{
			stat(t.s("inProgress"), started, ""), stat(t.s("overdue"), overdue, wire.ToneDanger),
			stat(t.s("dueSoon"), soon, wire.ToneCaution), stat(t.s("urgent"), urgent, wire.ToneDanger),
		}})
	}
	return sec
}

func withDraft(st pageState) pageState {
	st.DraftID = randomID()
	return st
}

func ptr[T any](v T) *T { return &v }

// filterSummary names the filters in force in words, resolving IDs where it can.
func (a *app) filterSummary(ctx context.Context, t *texts, f issueFilter) string {
	if f.active() == 0 {
		return ""
	}
	ws, _ := a.workspaceRead(ctx)
	var parts []string
	add := func(label, val string) { parts = append(parts, label+" "+val) }
	if f.Team != "" {
		add(t.s("team"), f.Team)
	}
	if f.Project != "" {
		add(t.s("project"), nameOf(t, f.Project, func(id string) string { return findNamed(ws.Projects, id) }))
	}
	if f.Cycle != "" {
		add(t.s("cycle"), nameOf(t, f.Cycle, func(id string) string {
			for _, c := range ws.Cycles {
				if c.ID == id {
					return c.title()
				}
			}
			return ""
		}))
	}
	if f.Assignee != "" {
		add(t.s("assignee"), nameOf(t, f.Assignee, func(id string) string {
			for _, u := range ws.Users {
				if u.ID == id {
					return u.label()
				}
			}
			return ""
		}))
	}
	if f.State != "" && f.State != "open" {
		add(t.s("state"), t.s("s."+f.State))
	}
	if f.Priority != "" {
		add(t.s("priority"), t.s("p."+f.Priority))
	}
	if f.Label != "" {
		add(t.s("labels"), nameOf(t, f.Label, func(id string) string {
			for _, l := range ws.Labels {
				if l.ID == id {
					return l.Name
				}
			}
			return ""
		}))
	}
	if f.Initiative != "" {
		add(t.s("initiative"), nameOf(t, f.Initiative, func(id string) string {
			for _, in := range ws.Initiatives {
				if in.ID == id {
					return in.Name
				}
			}
			return ""
		}))
	}
	return t.s("filters") + ": " + strings.Join(parts, " · ")
}

func findNamed(list []named, id string) string {
	for _, n := range list {
		if n.ID == id {
			return n.Name
		}
	}
	return ""
}

func nameOf(t *texts, v string, lookup func(string) string) string {
	switch v {
	case "me":
		return t.s("me")
	case "none":
		return t.s("none")
	case "active":
		return t.s("s.started")
	}
	return cmpOr(lookup(v), clipText(v, 12))
}

// move is one workflow step a row offers: a target state in the issue's team.
type move struct{ ID, Name, Type string }

// stateMoves lists, per team, the states sorted by type and position.
func stateMoves(teams []team) map[string][]move {
	out := map[string][]move{}
	for _, tm := range teams {
		states := slices.Clone(tm.States.Nodes)
		slices.SortStableFunc(states, func(x, y state) int {
			return cmp.Or(cmp.Compare(stateRank[x.Type], stateRank[y.Type]), cmp.Compare(x.Position, y.Position))
		})
		for _, s := range states {
			out[tm.ID] = append(out[tm.ID], move{s.ID, s.Name, s.Type})
		}
	}
	return out
}

// nextMoves are the states an issue most likely goes to next: the first state of the next
// kind (todo → in progress → done), and done itself.
func nextMoves(moves []move, cur state) []move {
	var out []move
	rank := stateRank[cur.Type]
	for _, m := range moves {
		if m.ID != cur.ID && stateRank[m.Type] > rank && m.Type != "canceled" {
			out = append(out, m)
			break
		}
	}
	for _, m := range moves {
		if m.Type == "completed" && m.ID != cur.ID && (len(out) == 0 || out[0].ID != m.ID) {
			out = append(out, m)
			break
		}
	}
	return out
}

func issueContext(item issue, t *texts) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s\n", item.Identifier, item.Title)
	if item.URL != "" {
		b.WriteString(item.URL + "\n")
	}
	fmt.Fprintf(&b, "%s: %s · %s: %s", t.s("state"), item.State.Name, t.s("priority"), t.s("p."+strconv.Itoa(item.Priority)))
	if item.Assignee != nil {
		fmt.Fprintf(&b, " · %s: %s", t.s("assignee"), item.Assignee.label())
	}
	if item.Project != nil {
		fmt.Fprintf(&b, " · %s: %s", t.s("project"), item.Project.Name)
	}
	if item.DueDate != "" {
		fmt.Fprintf(&b, " · %s: %s", t.s("due"), item.DueDate)
	}
	if item.Description != "" {
		b.WriteString("\n\n" + clipText(item.Description, 3000))
	}
	return clipText(b.String(), 4000)
}

func detailPush(t *texts, st pageState, item issue) *wire.Action {
	ps := pushState(st, modeIssue)
	ps.IssueID = item.ID
	return &wire.Action{ID: "detail", Values: map[string]string{"id": item.ID}, Push: &wire.Push{State: encodeState(ps), Title: clipText(cmpOr(item.Identifier, t.s("issues")), 200)}}
}

func issueRow(t *texts, st pageState, item issue, moves map[string][]move, compact bool) wire.Component {
	title := clipText(strings.TrimSpace(item.Identifier+" "+item.Title), 2000)
	if title == "" {
		title = clipText(cmpOr(strings.TrimSpace(item.ID), t.s("untitled")), 2000)
	}
	var parts []string
	if !compact {
		parts = append(parts, item.State.Name)
	}
	if item.Assignee != nil && st.Tab != tabMy {
		parts = append(parts, item.Assignee.label())
	}
	if item.Project != nil && st.Group != "project" {
		parts = append(parts, item.Project.Name)
	}
	if item.Cycle != nil {
		parts = append(parts, item.Cycle.title())
	}
	if item.DueDate != "" {
		due := t.s("due") + " " + item.DueDate
		if item.DueDate < time.Now().Format(time.DateOnly) && item.State.Type != "completed" && item.State.Type != "canceled" {
			due = "⚠ " + t.s("overdue") + " " + item.DueDate
		}
		parts = append(parts, due)
	}
	for i, l := range item.Labels.Nodes {
		if i == 3 {
			break
		}
		parts = append(parts, "#"+l.Name)
	}
	icon, color := stateIcon(item.State.Type)
	row := wire.Component{Type: wire.ComponentRow, Key: boundedKey("issue-", item.ID), Title: title, Subtitle: clipText(strings.Join(nonEmpty(parts), " · "), 2000),
		Icon: icon, IconColor: color, Badge: priorityBadge(t, item.Priority), Action: detailPush(t, st, item)}
	if item.ID == "" {
		row.Action = nil
		return row
	}
	for i, m := range nextMoves(moves[item.Team.ID], item.State) {
		row.Actions = append(row.Actions, wire.RowAction{Title: clipText(t.f("moveTo", m.Name), 200), Icon: map[bool]string{true: "check", false: "play"}[m.Type == "completed"], Swipe: i == 0,
			Action: wire.Action{ID: "move", Values: map[string]string{"id": item.ID, "state": m.ID}}})
	}
	row.Actions = append(row.Actions, wire.RowAction{Title: t.s("ask"), Icon: "robot", Action: wire.Action{ID: "ask", Values: map[string]string{"id": item.ID}}})
	row.Actions = append(row.Actions, wire.RowAction{Title: t.s("copy"), Icon: "share", Action: wire.Action{ID: "copy", Copy: &wire.CopyAction{Text: issueContext(item, t), Toast: t.s("copied")}}})
	return row
}

func nonEmpty(in []string) []string {
	out := in[:0]
	for _, s := range in {
		if strings.TrimSpace(s) != "" {
			out = append(out, s)
		}
	}
	return out
}

type issueGroup struct {
	key, title string
	rank       []int
	tone       string
	items      []issue
	done       bool
}

func groupIssues(t *texts, group string, items []issue) []*issueGroup {
	byKey := map[string]*issueGroup{}
	var out []*issueGroup
	for _, it := range items {
		var g issueGroup
		switch group {
		case "priority":
			g = issueGroup{key: strconv.Itoa(it.Priority), title: t.s("p." + strconv.Itoa(it.Priority)), rank: []int{priorityRank(it.Priority)}}
		case "assignee":
			if it.Assignee == nil {
				g = issueGroup{key: "", title: t.s("unassigned"), rank: []int{1}}
			} else {
				g = issueGroup{key: it.Assignee.ID, title: it.Assignee.label()}
			}
		case "project":
			if it.Project == nil {
				g = issueGroup{key: "", title: t.s("noProject"), rank: []int{1}}
			} else {
				g = issueGroup{key: it.Project.ID, title: it.Project.Name}
			}
		case "none":
			g = issueGroup{key: "all", title: t.f("results", len(items))}
		default:
			g = issueGroup{key: it.State.Name + "\x00" + it.State.Type, title: cmpOr(it.State.Name, t.s("unknown")), rank: []int{stateRank[it.State.Type], int(it.State.Position * 1000)},
				done: it.State.Type == "completed" || it.State.Type == "canceled"}
		}
		if cur := byKey[g.key]; cur != nil {
			cur.items = append(cur.items, it)
			continue
		}
		g.items = []issue{it}
		byKey[g.key] = &g
		out = append(out, &g)
	}
	slices.SortStableFunc(out, func(x, y *issueGroup) int {
		if c := slices.Compare(x.rank, y.rank); c != 0 {
			return c
		}
		if group == "assignee" || group == "project" {
			return strings.Compare(strings.ToLower(x.title), strings.ToLower(y.title))
		}
		return 0
	})
	return out
}

func listSections(t *texts, st pageState, group string, items []issue, moves map[string][]move, budget *int) []wire.Section {
	var out []wire.Section
	for _, g := range groupIssues(t, group, items) {
		if *budget <= 0 {
			break
		}
		sec := wire.Section{Key: boundedKey("g-", g.key), Title: clipText(fmt.Sprintf("%s · %d", g.title, len(g.items)), 2000), Span: wire.SectionSpanFull, Collapsible: wire.SectionFoldFlagTrue}
		if g.done {
			sec.Collapsed = wire.SectionFoldFlagTrue
		}
		for _, it := range g.items {
			if *budget <= 0 {
				break
			}
			sec.Items = append(sec.Items, issueRow(t, st, it, moves, group == "state"))
			*budget--
		}
		out = append(out, sec)
	}
	return out
}

// boardSections are the board's columns: one card per workflow state, in workflow order. With
// one team filtered the team's own states show even when empty, as Linear's board does.
func boardSections(t *texts, st pageState, teams []team, items []issue, moves map[string][]move, budget *int) []wire.Section {
	var out []wire.Section
	var columns []*issueGroup
	if tm := findTeam(teams, st.F.Team); tm != nil {
		for _, m := range moves[tm.ID] {
			if m.Type == "canceled" || (st.F.State != "all" && st.F.State != "" && st.F.State != m.Type) || (st.F.State == "" && m.Type == "completed") {
				continue
			}
			columns = append(columns, &issueGroup{key: m.ID, title: m.Name})
		}
		idx := map[string]*issueGroup{}
		for _, c := range columns {
			idx[c.key] = c
		}
		for _, it := range items {
			if c := idx[it.State.ID]; c != nil {
				c.items = append(c.items, it)
			}
		}
	} else {
		columns = groupIssues(t, "state", items)
	}
	for _, c := range columns {
		sec := wire.Section{Key: boundedKey("col-", c.key), Title: clipText(fmt.Sprintf("%s · %d", c.title, len(c.items)), 2000)}
		for _, it := range c.items {
			if *budget <= 0 {
				break
			}
			sec.Items = append(sec.Items, issueRow(t, st, it, moves, true))
			*budget--
		}
		if len(sec.Items) == 0 {
			sec.Items = []wire.Component{{Type: wire.ComponentText, Text: "—", Style: wire.TextStyleSecondary}}
		}
		out = append(out, sec)
	}
	return out
}

func findTeam(teams []team, v string) *team {
	if v == "" {
		return nil
	}
	for i, tm := range teams {
		if tm.ID == v || strings.EqualFold(tm.Key, v) || strings.EqualFold(tm.Name, v) {
			return &teams[i]
		}
	}
	return nil
}
