package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func (a *app) issueView(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	item, err := a.client.issue(ctx, st.IssueID)
	a.record(err)
	if err != nil {
		return nil, err
	}
	teams, err := a.teamsRead(ctx)
	if err != nil {
		return nil, err
	}
	ws, err := a.workspaceRead(ctx)
	if err != nil {
		return nil, err
	}
	return detailView(r, st, item, teams, ws), nil
}

func choiceTitle(s string) string { return clipText(strings.TrimSpace(s), 200) }

// detailView is the issue page: what it is, what can be done to it at once, its properties
// as one form, then its description, sub-issues, links and discussion.
func detailView(r *ext.UIRequest, st pageState, item issue, teams []team, ws workspace) *wire.View {
	t := textsFor(r.Locale)
	viewTitle := clipText(cmpOr(strings.TrimSpace(item.Identifier), strings.TrimSpace(item.Title), strings.TrimSpace(item.ID), t.s("issues")), 2000)
	v := &wire.View{Title: viewTitle, State: encodeState(st)}
	used := 0

	header := wire.Component{Type: wire.ComponentHeader, Title: clipText(cmpOr(strings.TrimSpace(item.Title), viewTitle), 2000),
		Subtitle: clipText(strings.TrimSpace(item.Identifier+" · "+item.Team.Name), 2000)}
	if item.State.Name != "" {
		header.Badges = append(header.Badges, wire.Badge{Text: clipText(item.State.Name, 40), Tone: stateTone(item.State.Type)})
	}
	if b := priorityBadge(t, item.Priority); b != nil {
		header.Badges = append(header.Badges, *b)
	}
	fact := func(label, value string) {
		if strings.TrimSpace(value) != "" {
			header.Facts = append(header.Facts, wire.Fact{Label: label, Value: clipText(value, 200)})
		}
	}
	fact(t.s("assignee"), cmpOr(item.Assignee.label(), t.s("unassigned")))
	if item.Project != nil {
		fact(t.s("project"), item.Project.Name)
	}
	if item.ProjectMilestone != nil {
		fact(t.s("milestone"), item.ProjectMilestone.Name)
	}
	if item.Cycle != nil {
		fact(t.s("cycle"), item.Cycle.title())
	}
	fact(t.s("due"), item.DueDate)
	if item.Estimate != nil {
		fact(t.s("estimate"), strconv.FormatFloat(*item.Estimate, 'f', -1, 64))
	}
	var labels []string
	for _, l := range item.Labels.Nodes {
		labels = append(labels, l.Name)
	}
	fact(t.s("labels"), strings.Join(labels, ", "))
	if item.Parent != nil {
		fact(t.s("parent"), item.Parent.Identifier+" "+item.Parent.Title)
	}
	top := wire.Section{Key: "head", Items: []wire.Component{header}}

	// Quick actions: the next workflow steps, take it, hand it over, copy it, open it.
	quick := wire.Section{Key: "quick", Columns: 3}
	if item.ID != "" {
		for _, m := range nextMoves(stateMoves(teams)[item.Team.ID], item.State) {
			title := t.f("moveTo", m.Name)
			icon := "play"
			if m.Type == "completed" {
				title, icon = t.s("complete"), "check"
			} else if m.Type == "started" {
				title = t.s("start.work")
			}
			quick.Items = append(quick.Items, wire.Component{Type: wire.ComponentRow, Key: boundedKey("mv-", m.ID), Title: clipText(title, 200), Icon: icon,
				Action: &wire.Action{ID: "set-state", Values: map[string]string{"id": item.ID, "state": m.ID}}})
		}
		if ws.Viewer.ID != "" && (item.Assignee == nil || item.Assignee.ID != ws.Viewer.ID) {
			quick.Items = append(quick.Items, wire.Component{Type: wire.ComponentRow, Key: "assign-me", Title: t.s("assignMe"), Icon: "person",
				Action: &wire.Action{ID: "assign-me", Values: map[string]string{"id": item.ID}}})
		}
		quick.Items = append(quick.Items,
			wire.Component{Type: wire.ComponentRow, Key: "ask", Title: t.s("ask"), Icon: "robot", Action: &wire.Action{ID: "ask", Values: map[string]string{"id": item.ID}}},
			wire.Component{Type: wire.ComponentRow, Key: "copy", Title: t.s("copy"), Icon: "share", Action: &wire.Action{ID: "copy", Copy: &wire.CopyAction{Text: issueContext(item, t), Toast: t.s("copied")}}},
		)
		if item.BranchName != "" {
			quick.Items = append(quick.Items, wire.Component{Type: wire.ComponentRow, Key: "copy-branch", Title: t.s("copyBranch"), Icon: "branch",
				Action: &wire.Action{ID: "copy-branch", Copy: &wire.CopyAction{Text: clipText(item.BranchName, 400), Toast: t.s("copied")}}})
		}
	}
	if httpsLink(item.URL) {
		quick.Items = append(quick.Items, wire.Component{Type: wire.ComponentLink, Title: t.s("open"), URL: item.URL})
	}
	if item.ID != "" {
		pc := make([]wire.Choice, 0, 5)
		for _, p := range []int{1, 2, 3, 4, 0} {
			pc = append(pc, wire.Choice{Value: strconv.Itoa(p), Title: t.s("p." + strconv.Itoa(p))})
		}
		quick.Items = append(quick.Items, wire.Component{Type: wire.ComponentSegmented, Name: "priority", Value: strconv.Itoa(max(0, min(item.Priority, 4))), Choices: pc,
			Action: &wire.Action{ID: "set-priority", Values: map[string]string{"id": item.ID}}})
	}
	v.Sections = append(v.Sections, top, quick)
	used += len(top.Items) + len(quick.Items)

	if item.ID != "" {
		props := propertiesSection(t, item, teams, ws)
		used += len(props.Items)
		v.Sections = append(v.Sections, props)
	}

	if strings.TrimSpace(item.Description) != "" {
		desc := richText(item.Description, min(maxDescItems, maxViewItems-used))
		used += len(desc)
		v.Sections = append(v.Sections, wire.Section{Key: "desc", Title: t.s("description"), Items: desc})
	}
	if len(item.Children.Nodes) > 0 && used < maxViewItems {
		sec := wire.Section{Key: "children", Title: fmt.Sprintf("%s · %d", t.s("subIssues"), len(item.Children.Nodes)), Collapsible: wire.SectionFoldFlagTrue}
		for _, c := range item.Children.Nodes {
			if used >= maxViewItems-20 {
				break
			}
			icon, color := stateIcon(c.State.Type)
			row := wire.Component{Type: wire.ComponentRow, Key: boundedKey("child-", c.ID), Title: clipText(cmpOr(strings.TrimSpace(c.Identifier+" "+c.Title), t.s("untitled")), 2000),
				Subtitle: clipText(strings.Join(nonEmpty([]string{c.State.Name, c.Assignee.label()}), " · "), 2000), Icon: icon, IconColor: color, Badge: priorityBadge(t, c.Priority)}
			if c.ID != "" {
				row.Action = detailPush(t, st, c)
			}
			sec.Items = append(sec.Items, row)
			used++
		}
		v.Sections = append(v.Sections, sec)
	}
	if len(item.Attachments.Nodes) > 0 && used < maxViewItems {
		sec := wire.Section{Key: "links", Title: t.s("links")}
		for _, at := range item.Attachments.Nodes {
			if !httpsLink(at.URL) || used >= maxViewItems-10 {
				continue
			}
			title := cmpOr(strings.TrimSpace(at.Title), at.URL)
			if at.Subtitle != "" {
				title += " — " + at.Subtitle
			}
			sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentLink, Title: clipText(title, 2000), URL: at.URL})
			used++
		}
		if len(sec.Items) > 0 {
			v.Sections = append(v.Sections, sec)
		}
	}
	sec := wire.Section{Key: "comments", Title: fmt.Sprintf("%s · %d", t.s("comments"), len(item.Comments.Nodes))}
	if len(item.Comments.Nodes) > 0 {
		var comments []wire.Comment
		var extra []wire.Component
		for _, c := range item.Comments.Nodes {
			author := cmpOr(strings.TrimSpace(c.User.label()), t.s("unknown"))
			cm := wire.Comment{ID: clipText(c.ID, 256), Author: clipText(author, 200), At: parseTime(c.CreatedAt)}
			if md, ok := checkedMarkdown(c.Body); ok {
				cm.Body = md
			} else if strings.TrimSpace(c.Body) != "" {
				extra = append(extra, textComponents(c.Body)...)
			}
			comments = append(comments, cm)
		}
		sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentCommentThread, Comments: comments})
		sec.Items = append(sec.Items, capComponents(extra, max(0, maxViewItems-used-4))...)
	}
	if item.ID != "" {
		sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentComposer, Name: "body", Placeholder: t.s("comment.placeholder"),
			Buttons: []wire.ComposerButton{{Title: t.s("comment"), Action: wire.Action{ID: "comment", Submit: true, Values: map[string]string{"id": item.ID}}}}})
	}
	if len(sec.Items) > 0 {
		v.Sections = append(v.Sections, sec)
	}
	return v
}

// propertiesSection is the issue's editable properties: one Save writes what changed.
func propertiesSection(t *texts, item issue, teams []team, ws workspace) wire.Section {
	sec := wire.Section{Key: "props", Title: t.s("properties"), Columns: 2, Collapsible: wire.SectionFoldFlagTrue}
	var states []wire.Choice
	for _, m := range stateMoves(teams)[item.Team.ID] {
		states = append(states, wire.Choice{Value: m.ID, Title: choiceTitle(m.Name)})
	}
	if len(states) > 0 {
		sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentField, Kind: wire.FieldKindChoice, Name: "state_id", Label: t.s("state"), Value: item.State.ID, Choices: ensureChoice(states, item.State.ID, item.State.Name)})
	}
	users := []wire.Choice{{Value: "", Title: t.s("unassigned")}}
	for _, u := range ws.Users {
		users = append(users, wire.Choice{Value: u.ID, Title: choiceTitle(u.label())})
	}
	assignee := ""
	if item.Assignee != nil {
		assignee = item.Assignee.ID
		users = ensureChoice(users, assignee, item.Assignee.label())
	}
	sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentField, Kind: wire.FieldKindChoice, Name: "assignee_id", Label: t.s("assignee"), Value: assignee, Choices: users})
	projects := []wire.Choice{{Value: "", Title: t.s("noProject")}}
	for _, p := range ws.Projects {
		projects = append(projects, wire.Choice{Value: p.ID, Title: choiceTitle(p.Name)})
	}
	project := ""
	if item.Project != nil {
		project = item.Project.ID
		projects = ensureChoice(projects, project, item.Project.Name)
	}
	sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentField, Kind: wire.FieldKindChoice, Name: "project_id", Label: t.s("project"), Value: project, Choices: projects})
	cycles := []wire.Choice{{Value: "", Title: t.s("none")}}
	for _, c := range ws.Cycles {
		if c.Team == nil || c.Team.ID == item.Team.ID {
			cycles = append(cycles, wire.Choice{Value: c.ID, Title: choiceTitle(c.title() + " · " + dateOnly(c.StartsAt) + " → " + dateOnly(c.EndsAt))})
		}
	}
	cyc := ""
	if item.Cycle != nil {
		cyc = item.Cycle.ID
		cycles = ensureChoice(cycles, cyc, item.Cycle.title())
	}
	sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentField, Kind: wire.FieldKindChoice, Name: "cycle_id", Label: t.s("cycle"), Value: cyc, Choices: cycles})
	var labels []wire.Choice
	for _, l := range ws.Labels {
		if l.Team == nil || l.Team.ID == item.Team.ID {
			labels = append(labels, wire.Choice{Value: l.ID, Title: choiceTitle(l.Name)})
		}
	}
	var have []string
	for _, l := range item.Labels.Nodes {
		have = append(have, l.ID)
		labels = ensureChoice(labels, l.ID, l.Name)
	}
	if len(labels) > 0 {
		val, _ := json.Marshal(nonNil(have))
		sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentField, Kind: wire.FieldKindMultichoice, Name: "label_ids", Label: t.s("labels"), Value: clipText(string(val), 2000), Choices: labels})
	}
	sec.Items = append(sec.Items,
		wire.Component{Type: wire.ComponentField, Kind: wire.FieldKindDate, Name: "due_date", Label: t.s("due"), Value: item.DueDate},
		wire.Component{Type: wire.ComponentField, Kind: wire.FieldKindText, Name: "title", Label: t.s("name"), Value: clipText(item.Title, 2000)},
		wire.Component{Type: wire.ComponentButton, Title: t.s("save"), Action: &wire.Action{ID: "save-issue", Submit: true, Values: map[string]string{"id": item.ID},
			Confirm: clipText(t.f("confirmSave", cmpOr(item.Identifier, item.Title)), 1800)}},
	)
	return sec
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// ensureChoice keeps the current value selectable even when it is not in the cached lists.
func ensureChoice(choices []wire.Choice, value, title string) []wire.Choice {
	if value == "" {
		return choices
	}
	for _, c := range choices {
		if c.Value == value {
			return choices
		}
	}
	return append(choices, wire.Choice{Value: value, Title: choiceTitle(cmpOr(title, value))})
}

func (a *app) projectView(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	p, err := a.client.project(ctx, st.ProjectID)
	a.record(err)
	if err != nil {
		return nil, err
	}
	ws, err := a.workspaceRead(ctx)
	if err != nil {
		return nil, err
	}
	teams, err := a.teamsRead(ctx)
	if err != nil {
		return nil, err
	}
	return projectDetailView(r, st, p, ws, teams), nil
}

func healthBadge(t *texts, h string) *wire.Badge {
	switch h {
	case "onTrack":
		return &wire.Badge{Text: t.s("health.onTrack"), Tone: wire.TonePositive}
	case "atRisk":
		return &wire.Badge{Text: t.s("health.atRisk"), Tone: wire.ToneCaution}
	case "offTrack":
		return &wire.Badge{Text: t.s("health.offTrack"), Tone: wire.ToneDanger}
	}
	return nil
}

func projectStatusTone(typ string) string {
	switch typ {
	case "started":
		return wire.TonePositive
	case "paused":
		return wire.ToneCaution
	case "canceled":
		return wire.ToneDanger
	}
	return wire.ToneNeutral
}

func projectDetailView(r *ext.UIRequest, st pageState, p project, ws workspace, teams []team) *wire.View {
	t := textsFor(r.Locale)
	name := clipText(cmpOr(strings.TrimSpace(p.Name), t.s("untitled")), 2000)
	v := &wire.View{Title: name, State: encodeState(st)}
	header := wire.Component{Type: wire.ComponentHeader, Title: name, Subtitle: clipText(p.Description, 2000)}
	if p.Status != nil && p.Status.Name != "" {
		header.Badges = append(header.Badges, wire.Badge{Text: clipText(p.Status.Name, 40), Tone: projectStatusTone(p.Status.Type)})
	}
	if b := healthBadge(t, p.Health); b != nil {
		header.Badges = append(header.Badges, *b)
	}
	fact := func(label, value string) {
		if strings.TrimSpace(value) != "" {
			header.Facts = append(header.Facts, wire.Fact{Label: label, Value: clipText(value, 200)})
		}
	}
	fact(t.s("lead"), p.Lead.label())
	fact(t.s("start"), p.StartDate)
	fact(t.s("target"), p.TargetDate)
	var teamNames, inits []string
	for _, tm := range p.Teams.Nodes {
		teamNames = append(teamNames, cmpOr(tm.Name, tm.Key))
	}
	for _, in := range p.Initiatives.Nodes {
		inits = append(inits, in.Name)
	}
	fact(t.s("teams"), strings.Join(teamNames, ", "))
	fact(t.s("initiative"), strings.Join(inits, ", "))
	ratio := min(max(p.Progress, 0), 1)
	done := 0
	for _, it := range p.Issues.Nodes {
		if it.State.Type == "completed" {
			done++
		}
	}
	top := wire.Section{Key: "head", Items: []wire.Component{header,
		{Type: wire.ComponentProgress, Label: t.s("progress"), Ratio: &ratio, Detail: fmt.Sprintf("%d%% · %d/%d", int(ratio*100+0.5), done, len(p.Issues.Nodes))}}}
	if len(ws.Statuses) > 0 && p.ID != "" {
		// A segmented holds five: the usual lifecycle, with backlog in place of canceled for a
		// project still in the backlog. Other statuses stay in the edit form.
		types := []string{"planned", "started", "paused", "completed", "canceled"}
		cur, curType := "", ""
		if p.Status != nil {
			cur, curType = p.Status.ID, p.Status.Type
		}
		if curType == "backlog" {
			types[4] = "backlog"
		}
		var choices []wire.Choice
		for _, typ := range types {
			id := ""
			if typ == curType {
				id = cur
			} else {
				id, _ = resolveStatus(ws, "", typ)
			}
			if id != "" {
				choices = append(choices, wire.Choice{Value: id, Title: t.s("ps." + typ)})
			}
		}
		if cur != "" && slices.ContainsFunc(choices, func(c wire.Choice) bool { return c.Value == cur }) {
			top.Items = append(top.Items, wire.Component{Type: wire.ComponentSegmented, Name: "status", Value: cur, Choices: choices,
				Action: &wire.Action{ID: "project-status", Values: map[string]string{"id": p.ID}}})
		}
	}
	v.Sections = append(v.Sections, top)
	quick := wire.Section{Key: "quick", Columns: 3}
	if p.ID != "" {
		quick.Items = append(quick.Items, wire.Component{Type: wire.ComponentRow, Key: "new-issue", Title: t.s("create"), Icon: "plus", Action: ptr(createAction(t, st, p.ID))})
		fs := pushState(st, "")
		fs.Tab, fs.F = tabList, issueFilter{Project: p.ID, State: "all"}
		quick.Items = append(quick.Items, wire.Component{Type: wire.ComponentRow, Key: "all-issues", Title: t.s("projectIssues"), Icon: "list",
			Action: &wire.Action{ID: "project-issues", Values: map[string]string{"id": p.ID}, Push: &wire.Push{State: encodeState(fs), Title: name}}})
	}
	if httpsLink(p.URL) {
		quick.Items = append(quick.Items, wire.Component{Type: wire.ComponentLink, Title: t.s("open"), URL: p.URL})
	}
	if len(quick.Items) > 0 {
		v.Sections = append(v.Sections, quick)
	}
	if p.ID != "" {
		v.Sections = append(v.Sections, projectEditSection(t, p, ws))
	}
	used := 20
	if len(p.Milestones.Nodes) > 0 || p.ID != "" {
		sec := wire.Section{Key: "milestones", Title: fmt.Sprintf("%s · %d", t.s("milestones"), len(p.Milestones.Nodes)), Collapsible: wire.SectionFoldFlagTrue}
		for _, m := range p.Milestones.Nodes {
			mr := min(max(m.Progress, 0), 1)
			sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentProgress, Key: boundedKey("ms-", m.ID), Label: clipText(cmpOr(m.Name, t.s("untitled")), 2000), Ratio: &mr,
				Detail: clipText(strings.Join(nonEmpty([]string{fmt.Sprintf("%d%%", int(mr*100+0.5)), m.TargetDate}), " · "), 2000)})
			used++
		}
		if p.ID != "" {
			sec.Items = append(sec.Items,
				wire.Component{Type: wire.ComponentField, Kind: wire.FieldKindText, Name: "milestone_name", Label: t.s("milestone.name")},
				wire.Component{Type: wire.ComponentField, Kind: wire.FieldKindDate, Name: "milestone_date", Label: t.s("target")},
				wire.Component{Type: wire.ComponentButton, Title: t.s("milestone.add"), Action: &wire.Action{ID: "add-milestone", Submit: true, Values: map[string]string{"id": p.ID}}},
			)
		}
		v.Sections = append(v.Sections, sec)
	}
	if strings.TrimSpace(p.Content) != "" {
		desc := richText(p.Content, maxDescItems/2)
		used += len(desc)
		v.Sections = append(v.Sections, wire.Section{Key: "content", Title: t.s("description"), Items: desc, Collapsible: wire.SectionFoldFlagTrue})
	}
	if len(p.Issues.Nodes) > 0 {
		budget := maxViewItems - used - 10
		moves := stateMoves(teams)
		ist := st
		ist.Group = "state"
		for _, sec := range listSections(t, ist, "state", p.Issues.Nodes, moves, &budget) {
			sec.Title = t.s("issues") + " · " + sec.Title
			v.Sections = append(v.Sections, sec)
		}
	}
	return v
}

func projectEditSection(t *texts, p project, ws workspace) wire.Section {
	sec := wire.Section{Key: "edit", Title: t.s("edit.project"), Columns: 2, Collapsible: wire.SectionFoldFlagTrue, Collapsed: wire.SectionFoldFlagTrue}
	statuses := []wire.Choice{}
	for _, s := range ws.Statuses {
		statuses = append(statuses, wire.Choice{Value: s.ID, Title: choiceTitle(s.Name)})
	}
	cur := ""
	if p.Status != nil {
		cur = p.Status.ID
		statuses = ensureChoice(statuses, cur, p.Status.Name)
	}
	leads := []wire.Choice{{Value: "", Title: t.s("none")}}
	for _, u := range ws.Users {
		leads = append(leads, wire.Choice{Value: u.ID, Title: choiceTitle(u.label())})
	}
	lead := ""
	if p.Lead != nil {
		lead = p.Lead.ID
		leads = ensureChoice(leads, lead, p.Lead.label())
	}
	inits := []wire.Choice{{Value: "", Title: t.s("none")}}
	for _, in := range ws.Initiatives {
		inits = append(inits, wire.Choice{Value: in.ID, Title: choiceTitle(in.Name)})
	}
	initVal := ""
	if len(p.Initiatives.Nodes) > 0 {
		initVal = p.Initiatives.Nodes[0].ID
		inits = ensureChoice(inits, initVal, p.Initiatives.Nodes[0].Name)
	}
	sec.Items = append(sec.Items,
		wire.Component{Type: wire.ComponentField, Kind: wire.FieldKindText, Name: "name", Label: t.s("name"), Value: clipText(p.Name, 2000)},
		wire.Component{Type: wire.ComponentField, Kind: wire.FieldKindText, Name: "description", Label: t.s("summary"), Value: clipText(p.Description, 2000)},
	)
	if len(statuses) > 0 {
		sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentField, Kind: wire.FieldKindChoice, Name: "status_id", Label: t.s("status"), Value: cmpOr(cur, statuses[0].Value), Choices: statuses})
	}
	sec.Items = append(sec.Items,
		wire.Component{Type: wire.ComponentField, Kind: wire.FieldKindChoice, Name: "lead_id", Label: t.s("lead"), Value: lead, Choices: leads},
		wire.Component{Type: wire.ComponentField, Kind: wire.FieldKindDate, Name: "start_date", Label: t.s("start"), Value: p.StartDate},
		wire.Component{Type: wire.ComponentField, Kind: wire.FieldKindDate, Name: "target_date", Label: t.s("target"), Value: p.TargetDate},
		wire.Component{Type: wire.ComponentField, Kind: wire.FieldKindChoice, Name: "initiative_id", Label: t.s("initiative"), Value: initVal, Choices: inits},
		wire.Component{Type: wire.ComponentButton, Title: t.s("save"), Action: &wire.Action{ID: "save-project", Submit: true, Values: map[string]string{"id": p.ID},
			Confirm: clipText(t.f("confirmSave", p.Name), 1800)}},
	)
	return sec
}
