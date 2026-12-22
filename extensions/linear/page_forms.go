package main

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func field(kind, name, label, value string, choices []wire.Choice) wire.Component {
	return wire.Component{Type: wire.ComponentField, Kind: kind, Name: name, Label: label, Value: value, Choices: choices}
}

func teamChoices(teams []team, byKey bool) []wire.Choice {
	var out []wire.Choice
	for _, tm := range teams {
		val := tm.ID
		if byKey {
			val = cmpOr(tm.Key, tm.ID)
		}
		out = append(out, wire.Choice{Value: val, Title: choiceTitle(cmpOr(tm.Name, tm.Key, tm.ID))})
	}
	return out
}

func userChoices(t *texts, ws workspace, empty string) []wire.Choice {
	out := []wire.Choice{{Value: "", Title: empty}}
	if ws.Viewer.ID != "" {
		out = append(out, wire.Choice{Value: ws.Viewer.ID, Title: choiceTitle(t.s("me") + " · " + ws.Viewer.label())})
	}
	for _, u := range ws.Users {
		if u.ID != ws.Viewer.ID {
			out = append(out, wire.Choice{Value: u.ID, Title: choiceTitle(u.label())})
		}
	}
	return out
}

func priorityChoices(t *texts) []wire.Choice {
	var out []wire.Choice
	for _, p := range []int{0, 1, 2, 3, 4} {
		out = append(out, wire.Choice{Value: strconv.Itoa(p), Title: t.s("p." + strconv.Itoa(p))})
	}
	return out
}

func (a *app) createView(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	t := textsFor(r.Locale)
	teams, err := a.teamsRead(ctx)
	if err != nil {
		return nil, err
	}
	ws, err := a.workspaceRead(ctx)
	if err != nil {
		return nil, err
	}
	choices := teamChoices(teams, false)
	if len(choices) == 0 {
		return nil, errors.New("Linear has no accessible team")
	}
	team := choices[0].Value
	if tm := findTeam(teams, st.F.Team); tm != nil {
		team = tm.ID
	}
	projects := []wire.Choice{{Value: "", Title: t.s("noProject")}}
	for _, p := range ws.Projects {
		projects = append(projects, wire.Choice{Value: p.ID, Title: choiceTitle(p.Name)})
	}
	projects = ensureChoice(projects, st.Create.ProjectID, "")
	cycles := []wire.Choice{{Value: "", Title: t.s("none")}}
	for _, c := range ws.Cycles {
		title := c.title()
		if c.Team != nil {
			title = c.Team.Name + " · " + title
		}
		cycles = append(cycles, wire.Choice{Value: c.ID, Title: choiceTitle(title)})
	}
	var labels []wire.Choice
	for _, l := range ws.Labels {
		title := l.Name
		if l.Team != nil {
			title += " · " + l.Team.Name
		}
		labels = append(labels, wire.Choice{Value: l.ID, Title: choiceTitle(title)})
	}
	sec := wire.Section{Columns: 2, Items: []wire.Component{
		field(wire.FieldKindChoice, "team_id", t.s("team"), team, choices),
		field(wire.FieldKindText, "title", t.s("name"), "", nil),
		field(wire.FieldKindChoice, "priority", t.s("priority"), "0", priorityChoices(t)),
		field(wire.FieldKindChoice, "assignee_id", t.s("assignee"), ws.Viewer.ID, userChoices(t, ws, t.s("unassigned"))),
		field(wire.FieldKindChoice, "project_id", t.s("project"), st.Create.ProjectID, projects),
		field(wire.FieldKindChoice, "cycle_id", t.s("cycle"), "", cycles),
		field(wire.FieldKindDate, "due_date", t.s("due"), "", nil),
	}}
	if len(labels) > 0 {
		sec.Items = append(sec.Items, field(wire.FieldKindMultichoice, "label_ids", t.s("labels"), "[]", labels))
	}
	sec.Items = append(sec.Items,
		field(wire.FieldKindMultiline, "description", t.s("description"), "", nil),
		wire.Component{Type: wire.ComponentButton, Title: t.s("review"), Action: &wire.Action{ID: "review-create", Submit: true}},
	)
	return &wire.View{Title: t.s("create"), State: encodeState(st), Sections: []wire.Section{sec}}, nil
}

func (a *app) reviewCreateView(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	t := textsFor(r.Locale)
	teams, err := a.teamsRead(ctx)
	if err != nil {
		return nil, err
	}
	ws, _ := a.workspaceRead(ctx)
	teamName := st.Create.TeamID
	for _, tm := range teams {
		if tm.ID == st.Create.TeamID {
			teamName = tm.Name
		}
	}
	title := clipText(cmpOr(strings.TrimSpace(st.Create.Title), t.s("create")), 2000)
	header := wire.Component{Type: wire.ComponentHeader, Title: title, Subtitle: clipText(teamName, 2000)}
	fact := func(label, value string) {
		if value != "" {
			header.Facts = append(header.Facts, wire.Fact{Label: label, Value: clipText(value, 200)})
		}
	}
	if st.Create.Priority != nil {
		fact(t.s("priority"), t.s("p."+strconv.Itoa(*st.Create.Priority)))
	}
	for _, u := range append([]user{ws.Viewer}, ws.Users...) {
		if u.ID != "" && u.ID == st.Create.AssigneeID {
			fact(t.s("assignee"), u.label())
			break
		}
	}
	fact(t.s("project"), findNamed(ws.Projects, st.Create.ProjectID))
	for _, c := range ws.Cycles {
		if c.ID == st.Create.CycleID {
			fact(t.s("cycle"), c.title())
		}
	}
	fact(t.s("due"), st.Create.DueDate)
	var names []string
	for _, l := range ws.Labels {
		for _, id := range st.Create.LabelIDs {
			if l.ID == id {
				names = append(names, l.Name)
			}
		}
	}
	fact(t.s("labels"), strings.Join(names, ", "))
	items := []wire.Component{header, {Type: wire.ComponentText, Text: clipText(t.s("team")+": "+teamName, 2000)}}
	if strings.TrimSpace(st.Create.Description) != "" {
		items = append(items, richText(st.Create.Description, maxViewItems-len(items)-2)...)
	}
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.s("confirm"), Action: &wire.Action{ID: "confirm-create", Confirm: clipText(t.s("create")+"\n"+title, 1800)}})
	return &wire.View{Title: t.s("review"), State: encodeState(st), Sections: []wire.Section{{Items: items}}}, nil
}

func (a *app) projectCreateView(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	t := textsFor(r.Locale)
	teams, err := a.teamsRead(ctx)
	if err != nil {
		return nil, err
	}
	ws, err := a.workspaceRead(ctx)
	if err != nil {
		return nil, err
	}
	tc := teamChoices(teams, false)
	if len(tc) == 0 {
		return nil, errors.New("Linear has no accessible team")
	}
	team := tc[0].Value
	if tm := findTeam(teams, cmpOr(st.PF.Team, st.F.Team)); tm != nil {
		team = tm.ID
	}
	sel, _ := json.Marshal([]string{team})
	sec := wire.Section{Columns: 2, Items: []wire.Component{
		field(wire.FieldKindText, "name", t.s("name"), "", nil),
		field(wire.FieldKindMultichoice, "team_ids", t.s("teams"), string(sel), tc),
		field(wire.FieldKindText, "description", t.s("summary"), "", nil),
	}}
	if len(ws.Statuses) > 0 {
		var sc []wire.Choice
		def := ""
		for _, s := range ws.Statuses {
			sc = append(sc, wire.Choice{Value: s.ID, Title: choiceTitle(s.Name)})
			if def == "" && s.Type == "planned" {
				def = s.ID
			}
		}
		sec.Items = append(sec.Items, field(wire.FieldKindChoice, "status_id", t.s("status"), cmpOr(def, sc[0].Value), sc))
	}
	inits := []wire.Choice{{Value: "", Title: t.s("none")}}
	for _, in := range ws.Initiatives {
		inits = append(inits, wire.Choice{Value: in.ID, Title: choiceTitle(in.Name)})
	}
	sec.Items = append(sec.Items,
		field(wire.FieldKindChoice, "lead_id", t.s("lead"), ws.Viewer.ID, userChoices(t, ws, t.s("none"))),
		field(wire.FieldKindDate, "start_date", t.s("start"), "", nil),
		field(wire.FieldKindDate, "target_date", t.s("target"), "", nil),
		field(wire.FieldKindChoice, "initiative_id", t.s("initiative"), st.PF.Initiative, ensureChoice(inits, st.PF.Initiative, "")),
		wire.Component{Type: wire.ComponentButton, Title: t.s("create.project"), Action: &wire.Action{ID: "confirm-project-create", Submit: true, Confirm: clipText(t.s("create.project")+"?", 1800)}},
	)
	return &wire.View{Title: t.s("create.project"), State: encodeState(st), Sections: []wire.Section{sec}}, nil
}

// filtersView edits every filter at once and applies them with one press.
func (a *app) filtersView(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	t := textsFor(r.Locale)
	teams, err := a.teamsRead(ctx)
	if err != nil {
		return nil, err
	}
	ws, err := a.workspaceRead(ctx)
	if err != nil {
		return nil, err
	}
	any := wire.Choice{Value: "", Title: t.s("any")}
	tc := append([]wire.Choice{{Value: "", Title: t.s("allTeams")}}, teamChoices(teams, true)...)
	sec := wire.Section{Columns: 2}
	if st.Tab == tabRoadmap {
		var sc []wire.Choice
		for _, s := range append([]string{"active", "all"}, projectStatusTypes...) {
			sc = append(sc, wire.Choice{Value: s, Title: t.s("ps." + s)})
		}
		inits := []wire.Choice{{Value: "", Title: t.s("allInitiatives")}}
		for _, in := range ws.Initiatives {
			inits = append(inits, wire.Choice{Value: in.ID, Title: choiceTitle(in.Name)})
		}
		sec.Items = append(sec.Items,
			field(wire.FieldKindChoice, "team", t.s("team"), st.PF.Team, ensureChoice(tc, st.PF.Team, "")),
			field(wire.FieldKindChoice, "pstatus", t.s("status"), cmpOr(st.PF.Status, "active"), sc),
			field(wire.FieldKindChoice, "initiative", t.s("initiative"), st.PF.Initiative, ensureChoice(inits, st.PF.Initiative, "")),
		)
	} else {
		projects := []wire.Choice{any, {Value: "none", Title: t.s("noProject")}}
		for _, p := range ws.Projects {
			projects = append(projects, wire.Choice{Value: p.ID, Title: choiceTitle(p.Name)})
		}
		cycles := []wire.Choice{any, {Value: "active", Title: t.s("s.started")}, {Value: "none", Title: t.s("none")}}
		for _, c := range ws.Cycles {
			title := c.title()
			if c.Team != nil {
				title = c.Team.Name + " · " + title
			}
			cycles = append(cycles, wire.Choice{Value: c.ID, Title: choiceTitle(title)})
		}
		users := []wire.Choice{any, {Value: "me", Title: t.s("me")}, {Value: "none", Title: t.s("unassigned")}}
		for _, u := range ws.Users {
			users = append(users, wire.Choice{Value: u.ID, Title: choiceTitle(u.label())})
		}
		var states []wire.Choice
		for _, s := range append([]string{"open", "all"}, stateTypes...) {
			states = append(states, wire.Choice{Value: s, Title: t.s("s." + s)})
		}
		prios := append([]wire.Choice{any}, priorityChoices(t)...)
		labels := []wire.Choice{any}
		for _, l := range ws.Labels {
			labels = append(labels, wire.Choice{Value: l.ID, Title: choiceTitle(l.Name)})
		}
		inits := []wire.Choice{any}
		for _, in := range ws.Initiatives {
			inits = append(inits, wire.Choice{Value: in.ID, Title: choiceTitle(in.Name)})
		}
		f := st.F
		sec.Items = append(sec.Items,
			field(wire.FieldKindChoice, "team", t.s("team"), f.Team, ensureChoice(tc, f.Team, "")),
			field(wire.FieldKindChoice, "state", t.s("state"), cmpOr(f.State, "open"), states),
			field(wire.FieldKindChoice, "project", t.s("project"), f.Project, ensureChoice(projects, f.Project, "")),
			field(wire.FieldKindChoice, "cycle", t.s("cycle"), f.Cycle, ensureChoice(cycles, f.Cycle, "")),
			field(wire.FieldKindChoice, "priority", t.s("priority"), f.Priority, prios),
			field(wire.FieldKindChoice, "label", t.s("labels"), f.Label, ensureChoice(labels, f.Label, "")),
			field(wire.FieldKindChoice, "initiative", t.s("initiative"), f.Initiative, ensureChoice(inits, f.Initiative, "")),
		)
		if st.Tab != tabMy {
			sec.Items = append(sec.Items, field(wire.FieldKindChoice, "assignee", t.s("assignee"), f.Assignee, ensureChoice(users, f.Assignee, "")))
		}
	}
	sec.Items = append(sec.Items,
		wire.Component{Type: wire.ComponentButton, Title: t.s("apply"), Action: &wire.Action{ID: "apply-filters", Submit: true}},
		wire.Component{Type: wire.ComponentButton, Title: t.s("clear"), Action: &wire.Action{ID: "clear-filters"}},
		wire.Component{Type: wire.ComponentButton, Title: t.s("back"), Action: &wire.Action{ID: "back"}},
	)
	return &wire.View{Title: t.s("filters"), State: encodeState(st), Sections: []wire.Section{sec}}, nil
}
