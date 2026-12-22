package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func (f *fakeLinear) last(op string) graphRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out graphRequest
	for _, req := range f.requests {
		if strings.Contains(req.Query, op) {
			out = req
		}
	}
	return out
}

func (f *fakeLinear) count(op string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, req := range f.requests {
		if strings.Contains(req.Query, op) {
			n++
		}
	}
	return n
}

func uiReq(locale string, version int, st pageState) *ext.UIRequest {
	return &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version, State: ext.EncodeState(st)}}
}

func viewJSON(t *testing.T, v *wire.View) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestNewQueriesStayUnderComplexityLimit(t *testing.T) {
	for name, doc := range map[string]string{
		"issues": issuesQuery, "projects": projectsQuery, "project": projectQuery, "meta": metaQuery,
		"initiatives": initiativesQuery, "cycles": cyclesQuery, "project create": projectCreateMutation,
		"project update": projectUpdateMutation, "initiative link": initiativeLinkMutation, "milestone": milestoneCreateMutation,
	} {
		cost, err := queryComplexity(doc)
		if err != nil || cost > maxQueryComplexity {
			t.Errorf("%s costs %d points (%v); Linear rejects more than %d", name, cost, err, maxQueryComplexity)
		}
	}
}

func TestEveryViewChecksInEveryLocale(t *testing.T) {
	a := newFakeLinear(t).app()
	states := []pageState{
		{}, {Tab: tabBoard}, {Tab: tabBoard, F: issueFilter{Team: "ENG"}}, {Tab: tabList, Group: "assignee", Order: "priority"},
		{Tab: tabList, Group: "project"}, {Tab: tabList, Group: "priority", Order: "due"}, {Tab: tabList, Group: "none", F: issueFilter{Project: "none", Assignee: "me", Priority: "1", Label: "label-bug", Cycle: "active", State: "all", Initiative: "init-1"}},
		{Tab: tabRoadmap}, {Tab: tabRoadmap, PF: projectFilter{Status: "all", Initiative: "init-1", Team: "ENG"}},
		{Mode: modeIssue, IssueID: "issue-uuid-1"}, {Mode: modeProject, ProjectID: "project-reader"},
		{Mode: modeFilters}, {Mode: modeFilters, Tab: tabRoadmap}, {Mode: modeCreate, DraftID: "d1", Create: createArgs{ProjectID: "project-reader"}},
		{Mode: modeProjectCreate, DraftID: "d2"},
		{Mode: modeReview, DraftID: "d3", Create: createArgs{TeamID: "team-eng", Title: "New", Description: "**bold** and [a link](https://example.com)", ProjectID: "project-reader", LabelIDs: []string{"label-bug"}}},
	}
	for _, locale := range []string{"en", "ja", "zh-Hans", "zh-Hant", "fr"} {
		for _, version := range []int{1, 6, 18} {
			for _, st := range states {
				v, err := a.render(t.Context(), uiReq(locale, version, st))
				if err != nil {
					t.Fatalf("%s %d %+v: %v", locale, version, st, err)
				}
				if err := wire.CheckView(v); err != nil {
					t.Fatalf("%s %d %+v: %v", locale, version, st, err)
				}
				if len(v.State) > wire.StateMost {
					t.Fatalf("state too large: %d", len(v.State))
				}
			}
		}
	}
}

func TestRoadmapShowsWholeNamesTimelineAndStatusShortcuts(t *testing.T) {
	a := newFakeLinear(t).app()
	v, err := a.render(t.Context(), uiReq("zh-Hans", 18, pageState{Tab: tabRoadmap}))
	if err != nil {
		t.Fatal(err)
	}
	long := "Reader rewrite with a deliberately long project name that must never be truncated"
	var row *wire.Component
	var table *wire.Component
	for i := range v.Sections {
		for j := range v.Sections[i].Items {
			it := &v.Sections[i].Items[j]
			if it.Type == wire.ComponentRow && it.Title == long {
				row = it
				if v.Sections[i].Span != wire.SectionSpanFull || v.Sections[i].Columns != 2 {
					t.Fatalf("project cards do not use the full width: %+v", v.Sections[i])
				}
			}
			if it.Type == wire.ComponentTable {
				table = it
			}
		}
	}
	if row == nil || row.Value != "45%" || !strings.Contains(row.Subtitle, "2026-11-01 → 2027-02-15") || row.Action == nil || row.Action.Push == nil {
		t.Fatalf("project row: %+v", row)
	}
	if len(row.Actions) == 0 || row.Actions[0].Action.ID != "project-status" {
		t.Fatalf("no status shortcuts: %+v", row.Actions)
	}
	if table == nil || len(table.Rows) != 2 || len(table.Columns) != 2+timelineMonths {
		t.Fatalf("timeline: %+v", table)
	}
	if v.Layout == wire.LayoutSplit {
		t.Fatal("roadmap must not squeeze projects into a side pane")
	}
	if !strings.Contains(viewJSON(t, v), "阅读实验室") || !strings.Contains(viewJSON(t, v), "Field notes 2026") {
		t.Fatal("projects without dates must still be listed")
	}
}

func TestTimelineMarksRunningMonthsAndTarget(t *testing.T) {
	now := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	items := []project{{Name: "A", StartDate: "2026-11-10", TargetDate: "2027-01-20", Status: &projectStatus{Type: "started"}}, {Name: "B"}}
	tl, ok := timeline(textsFor("en"), items, now)
	if !ok || len(tl.Rows) != 1 {
		t.Fatalf("%+v", tl)
	}
	// Months: Nov 26, Dec 26, Jan 27, Feb 27, Mar 27.
	got := tl.Rows[0][2:]
	want := []string{"━━━━", "━━━━", "━━◆", "", ""}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("cells %q, want %q", got, want)
		}
	}
	if tl.Columns[2].Title != "Nov 26" {
		t.Fatal(tl.Columns[2].Title)
	}
}

func TestIssueFilterBuildsTypedComparators(t *testing.T) {
	f := issueFilter{Team: "ENG", Project: "none", Cycle: "active", Assignee: "me", State: "started", Priority: "2", Label: "label-bug", Initiative: "init-1", Query: "  offline "}
	if err := f.validate(); err != nil {
		t.Fatal(err)
	}
	g := f.graphql()
	data, _ := json.Marshal(g)
	for _, want := range []string{`"isMe":{"eq":true}`, `"isActive":{"eq":true}`, `"priority":{"eq":2}`, `"some":{"id":{"eq":"label-bug"}}`, `"searchableContent":{"contains":"offline"}`, `"type":{"eq":"started"}`, `"eqIgnoreCase":"ENG"`, `"initiatives"`} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("%s missing from %s", want, data)
		}
	}
	if def := (issueFilter{}).graphql(); def["state"] == nil {
		t.Fatal("the default filter must hide completed and canceled issues")
	}
	if all := (issueFilter{State: "all"}).graphql(); all["state"] != nil {
		t.Fatal("state all must not filter")
	}
	for _, bad := range []issueFilter{{State: "done"}, {Priority: "7"}, {Query: strings.Repeat("q", 201)}, {Team: "a\nb"}} {
		if bad.validate() == nil {
			t.Fatalf("accepted %+v", bad)
		}
	}
	uuid := "5c3f1d2e-0000-4000-8000-000000000001"
	if data, _ := json.Marshal(issueFilter{Team: uuid}.graphql()); !strings.Contains(string(data), `"id":{"eq":"`+uuid+`"}`) {
		t.Fatal(string(data))
	}
}

func TestUpdateBindsAndUnbindsProjectCycleLabelsAndDates(t *testing.T) {
	f := newFakeLinear(t)
	a := f.app()
	args := `{"id":"issue-uuid-1","project_id":"","cycle_id":"cycle-7","add_label_ids":["label-docs"],"remove_label_ids":["label-bug"],"due_date":"","assignee_id":"","project_milestone_id":"ms-1","estimate":3}`
	if _, err := describeAction("linear_update", json.RawMessage(args)); err != nil {
		t.Fatal(err)
	}
	if _, err := a.doAction(t.Context(), "u-1", "linear_update", json.RawMessage(args)); err != nil {
		t.Fatal(err)
	}
	input := f.last("mutation Update").Variables["input"].(map[string]any)
	for _, k := range []string{"projectId", "dueDate", "assigneeId"} {
		if v, ok := input[k]; !ok || v != nil {
			t.Fatalf("%s should be cleared with null: %v", k, input)
		}
	}
	if input["cycleId"] != "cycle-7" || input["projectMilestoneId"] != "ms-1" || input["estimate"] != float64(3) {
		t.Fatal(input)
	}
	if added := input["addedLabelIds"].([]any); len(added) != 1 || added[0] != "label-docs" {
		t.Fatal(input)
	}
	if _, err := a.doAction(t.Context(), "u-2", "linear_update", json.RawMessage(`{"id":"issue-uuid-1","project_id":"project-reader","label_ids":[]}`)); err != nil {
		t.Fatal(err)
	}
	input = f.last("mutation Update").Variables["input"].(map[string]any)
	if input["projectId"] != "project-reader" || len(input["labelIds"].([]any)) != 0 || len(input) != 2 {
		t.Fatal(input)
	}
	for _, bad := range []string{
		`{"id":"issue-uuid-1","label_ids":["a"],"add_label_ids":["b"]}`,
		`{"id":"issue-uuid-1","parent_id":"issue-uuid-1"}`,
		`{"id":"issue-uuid-1","due_date":"2026-13-40"}`,
		`{"id":"issue-uuid-1","due_date":"tomorrow"}`,
		`{"id":"issue-uuid-1","priority":9}`,
		`{"id":"issue-uuid-1"}`,
		`{"id":"issue-uuid-1","project":"x"}`,
	} {
		if _, err := describeAction("linear_update", json.RawMessage(bad)); err == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
}

func TestCreateCarriesProjectCycleLabelsDue(t *testing.T) {
	f := newFakeLinear(t)
	a := f.app()
	args := `{"team_id":"team-eng","title":"Planned work","project_id":"project-reader","cycle_id":"cycle-7","label_ids":["label-bug"],"due_date":"2026-12-31","parent_id":"issue-uuid-1","estimate":2}`
	if _, err := a.doAction(t.Context(), "c-1", "linear_create", json.RawMessage(args)); err != nil {
		t.Fatal(err)
	}
	input := f.last("mutation Create").Variables["input"].(map[string]any)
	if input["projectId"] != "project-reader" || input["cycleId"] != "cycle-7" || input["dueDate"] != "2026-12-31" || input["parentId"] != "issue-uuid-1" || len(input["labelIds"].([]any)) != 1 {
		t.Fatal(input)
	}
}

func TestProjectCreateResolvesStatusTypeAndLinksInitiative(t *testing.T) {
	f := newFakeLinear(t)
	a := f.app()
	args := json.RawMessage(`{"name":"New project","team_ids":["team-eng"],"status":"planned","start_date":"2026-12-01","target_date":"2027-03-31","initiative_id":"init-1","description":"One line"}`)
	desc, err := describeAction("linear_project_create", args)
	if err != nil || !strings.Contains(desc["summary"].(string), "planned") {
		t.Fatal(err, desc)
	}
	for range 2 {
		out, err := a.doAction(t.Context(), "p-1", "linear_project_create", args)
		if err != nil || !strings.Contains(out["text"].(string), "project-new") || !strings.Contains(out["text"].(string), "init-1") {
			t.Fatal(err, out)
		}
	}
	if n := f.count("mutation ProjectCreate"); n != 1 {
		t.Fatalf("replayed create wrote %d times", n)
	}
	input := f.last("mutation ProjectCreate").Variables["input"].(map[string]any)
	if input["statusId"] != "ps-planned" || input["targetDate"] != "2027-03-31" {
		t.Fatal(input)
	}
	link := f.last("mutation InitiativeLink").Variables["input"].(map[string]any)
	if link["projectId"] != "project-new" || link["initiativeId"] != "init-1" {
		t.Fatal(link)
	}
	for _, bad := range []string{
		`{"name":"x","team_ids":[]}`,
		`{"name":"","team_ids":["team-eng"]}`,
		`{"name":"x","team_ids":["team-eng"],"status":"done"}`,
		`{"name":"x","team_ids":["team-eng"],"status":"planned","status_id":"ps-1"}`,
		`{"name":"x","team_ids":["team-eng"],"start_date":"2027-01-02","target_date":"2027-01-01"}`,
		`{"name":"x","team_ids":["team-eng"],"description":"` + strings.Repeat("d", 256) + `"}`,
	} {
		if _, err := describeAction("linear_project_create", json.RawMessage(bad)); err == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
}

func TestProjectUpdateStatusDatesAndMilestone(t *testing.T) {
	f := newFakeLinear(t)
	a := f.app()
	if _, err := a.doAction(t.Context(), "pu-1", "linear_project_update", json.RawMessage(`{"id":"project-reader","status":"completed","target_date":"","lead_id":"user-2"}`)); err != nil {
		t.Fatal(err)
	}
	req := f.last("mutation ProjectUpdate")
	input := req.Variables["input"].(map[string]any)
	if req.Variables["id"] != "project-reader" || input["statusId"] != "ps-completed" || input["leadId"] != "user-2" {
		t.Fatal(req.Variables)
	}
	if v, ok := input["targetDate"]; !ok || v != nil {
		t.Fatal("an empty target_date should clear it")
	}
	if _, err := a.doAction(t.Context(), "pu-2", "linear_project_update", json.RawMessage(`{"id":"project-reader","initiative_id":"init-1"}`)); err != nil {
		t.Fatal(err)
	}
	if f.count("mutation ProjectUpdate") != 1 || f.count("mutation InitiativeLink") != 1 {
		t.Fatal("initiative-only update must not send an empty projectUpdate")
	}
	if _, err := a.doAction(t.Context(), "pu-3", "linear_project_update", json.RawMessage(`{"id":"project-reader","status_id":"ps-unknown"}`)); err == nil {
		t.Fatal("unknown status id accepted")
	}
	if _, err := describeAction("linear_project_update", json.RawMessage(`{"id":"project-reader"}`)); err == nil {
		t.Fatal("empty update accepted")
	}
	out, err := a.doAction(t.Context(), "m-1", "linear_milestone_create", json.RawMessage(`{"project_id":"project-reader","name":"GA","target_date":"2027-02-01"}`))
	if err != nil || !strings.Contains(out["text"].(string), "ms-new") {
		t.Fatal(err, out)
	}
}

func TestReadToolsCoverProjectsCyclesInitiativesLabelsMembers(t *testing.T) {
	a := newFakeLinear(t).app()
	for name, want := range map[string][]string{
		"linear_issues":           {"ENG-123", "cycle: Cycle 7", "labels: Bug", "Next cursor: cursor-next"},
		"linear_projects":         {"阅读实验室", "status: In Progress (started)", "progress: 45%", "2026-11-01 → 2027-02-15", "initiative: Reading 2027"},
		"linear_project_statuses": {"Completed (type completed, id ps-completed)"},
		"linear_labels":           {"Bug (team Engineering, id label-bug)", "Docs (workspace"},
		"linear_members":          {"You: Example User (id user-1)", "Reviewer"},
		"linear_cycles":           {"Engineering · Cycle 7: 2026-12-07 → 2026-12-21, 30% done"},
		"linear_initiatives":      {"Reading 2027", "project Reader"},
		"linear_focus":            {"has not handed"},
	} {
		text, err := a.callTool(t.Context(), name, json.RawMessage(`{}`))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, w := range want {
			if !strings.Contains(text, w) {
				t.Fatalf("%s: %q missing from %s", name, w, text)
			}
		}
	}
	text, err := a.callTool(t.Context(), "linear_project", json.RawMessage(`{"id":"project-reader"}`))
	if err != nil || !strings.Contains(text, "Milestone Beta") || !strings.Contains(text, "ENG-123") || !strings.Contains(text, "Ship **offline**") {
		t.Fatal(err, text)
	}
	if _, err := a.callTool(t.Context(), "linear_issues", json.RawMessage(`{"state":"done"}`)); err == nil {
		t.Fatal("bad state accepted")
	}
	if _, err := a.callTool(t.Context(), "linear_issues", json.RawMessage(`{"order":"random"}`)); err == nil {
		t.Fatal("bad order accepted")
	}
	if _, err := a.callTool(t.Context(), "linear_nope", json.RawMessage(`{}`)); err == nil {
		t.Fatal("unknown tool accepted")
	}
}

func TestToolListsDeclareEveryTool(t *testing.T) {
	names := map[string]bool{}
	for _, tl := range append(append([]tool{}, readTools...), actionTools...) {
		if names[tl.Name] {
			t.Fatalf("%s twice", tl.Name)
		}
		names[tl.Name] = true
		if _, err := json.Marshal(tl.InputSchema); err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range []string{"linear_assigned", "linear_issue", "linear_teams", "linear_create", "linear_update", "linear_comment",
		"linear_issues", "linear_projects", "linear_project", "linear_project_create", "linear_project_update", "linear_milestone_create", "linear_cycles", "linear_initiatives", "linear_labels", "linear_members", "linear_focus"} {
		if !names[want] {
			t.Fatalf("%s missing", want)
		}
	}
}

func TestHandoffPromptMatchesManifest(t *testing.T) {
	var m struct {
		Contributes struct {
			Prompts []struct{ ID, Text string } `json:"prompts"`
		} `json:"contributes"`
	}
	if err := json.Unmarshal(manifest, &m); err != nil {
		t.Fatal(err)
	}
	for _, p := range m.Contributes.Prompts {
		if p.ID == handoffPromptID && p.Text == handoffPromptText {
			return
		}
	}
	t.Fatal("the compose link's prompt must match contributes.prompts character for character")
}

func pageAction(t *testing.T, a *app, st pageState, action string, values map[string]string) *wire.ActionResult {
	t.Helper()
	r := uiReq("zh-Hans", 18, st)
	r.Action, r.Values = action, values
	res, err := a.action(t.Context(), r)
	if err != nil {
		t.Fatalf("%s: %v", action, err)
	}
	if res.View != nil {
		if err := wire.CheckView(res.View); err != nil {
			t.Fatalf("%s: %v", action, err)
		}
	}
	return res
}

func TestPageInlineIssueEdits(t *testing.T) {
	f := newFakeLinear(t)
	a := f.app()
	detail := pageState{Mode: modeIssue, IssueID: "issue-uuid-1"}
	res := pageAction(t, a, detail, "set-priority", map[string]string{"id": "issue-uuid-1", "priority": "1"})
	if res.Toast == "" || res.View == nil {
		t.Fatal(res)
	}
	if in := f.last("mutation Update").Variables["input"].(map[string]any); in["priority"] != float64(1) || len(in) != 1 {
		t.Fatal(in)
	}
	pageAction(t, a, pageState{Tab: tabBoard}, "move", map[string]string{"id": "issue-uuid-1", "state": "state-done"})
	if in := f.last("mutation Update").Variables["input"].(map[string]any); in["stateId"] != "state-done" {
		t.Fatal(in)
	}
	r := uiReq("en", 18, detail)
	r.Action, r.Values = "move", map[string]string{"id": "issue-uuid-1", "state": "design-done"}
	if _, err := a.action(t.Context(), r); err == nil {
		t.Fatal("a state of another team was accepted from the page")
	}
	pageAction(t, a, detail, "assign-me", map[string]string{"id": "issue-uuid-1"})
	// Save writes only what the form changed: the project bound, the cycle set, the labels replaced.
	before := f.count("mutation Update")
	pageAction(t, a, detail, "save-issue", map[string]string{"id": "issue-uuid-1", "title": "Review offline reading", "state_id": "state-started",
		"assignee_id": "user-1", "project_id": "project-reader", "cycle_id": "cycle-7", "due_date": "2026-11-15", "priority": "2", "label_ids": `["label-docs"]`})
	if f.count("mutation Update") != before+1 {
		t.Fatal("save did not write once")
	}
	in := f.last("mutation Update").Variables["input"].(map[string]any)
	if in["projectId"] != "project-reader" || len(in) != 3 || in["cycleId"] != "cycle-7" {
		t.Fatalf("save sent %v", in)
	}
	res = pageAction(t, a, detail, "save-issue", map[string]string{"id": "issue-uuid-1", "title": "Review offline reading", "state_id": "state-started", "priority": "2"})
	if !strings.Contains(res.Toast, "没有修改") {
		t.Fatal(res.Toast)
	}
	pageAction(t, a, detail, "comment", map[string]string{"id": "issue-uuid-1", "body": "Looks good"})
	if f.last("mutation Comment").Variables["input"].(map[string]any)["body"] != "Looks good" {
		t.Fatal("comment not sent")
	}
}

func TestPageProjectEditsAndCreate(t *testing.T) {
	f := newFakeLinear(t)
	a := f.app()
	pst := pageState{Mode: modeProject, ProjectID: "project-reader"}
	pageAction(t, a, pst, "project-status", map[string]string{"id": "project-reader", "status": "ps-paused"})
	if in := f.last("mutation ProjectUpdate").Variables["input"].(map[string]any); in["statusId"] != "ps-paused" {
		t.Fatal(in)
	}
	pageAction(t, a, pst, "save-project", map[string]string{"id": "project-reader", "name": "Reader rewrite", "description": "Synthetic project", "start_date": "2026-11-01", "target_date": "2027-03-01", "lead_id": "user-1", "status_id": "ps-started", "initiative_id": "init-1"})
	if in := f.last("mutation ProjectUpdate").Variables["input"].(map[string]any); len(in) != 1 || in["targetDate"] != "2027-03-01" {
		t.Fatalf("save-project sent %v", in)
	}
	pageAction(t, a, pst, "add-milestone", map[string]string{"id": "project-reader", "milestone_name": "GA", "milestone_date": "2027-02-01"})
	if f.count("mutation MilestoneCreate") != 1 {
		t.Fatal("milestone not created")
	}
	res := pageAction(t, a, pageState{Mode: modeProjectCreate, DraftID: "draft-p"}, "confirm-project-create", map[string]string{"name": "New project", "team_ids": `["team-eng"]`, "status_id": "ps-planned", "target_date": "2027-03-31"})
	if !res.Pop || !strings.Contains(res.Toast, "project-new") {
		t.Fatal(res)
	}
	res = pageAction(t, a, pst, "project-issues", map[string]string{"id": "project-reader"})
	if !strings.Contains(res.View.State, `"p":"project-reader"`) || !strings.Contains(res.View.State, `"v":"list"`) {
		t.Fatal(res.View.State)
	}
}

func TestPageCreateIssueWithProjectAndCycle(t *testing.T) {
	f := newFakeLinear(t)
	a := f.app()
	st := pageState{Mode: modeCreate, DraftID: "draft-1"}
	r := uiReq("en", 18, st)
	r.Action, r.Values = "review-create", map[string]string{"team_id": "team-eng", "title": "New issue", "description": "Details", "priority": "2", "project_id": "project-reader", "cycle_id": "cycle-design"}
	if _, err := a.action(t.Context(), r); err == nil || !strings.Contains(err.Error(), "another team") {
		t.Fatalf("a cycle of another team was accepted: %v", err)
	}
	r.Values["cycle_id"], r.Values["label_ids"] = "cycle-7", `["label-bug"]`
	res, err := a.action(t.Context(), r)
	if err != nil || res.View == nil || !strings.Contains(res.View.State, `"m":"review"`) {
		t.Fatal(err, res)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	r.State, r.Action = res.View.State, "confirm-create"
	if res, err = a.action(t.Context(), r); err != nil || !res.Pop {
		t.Fatal(err, res)
	}
	in := f.last("mutation Create").Variables["input"].(map[string]any)
	if in["projectId"] != "project-reader" || in["cycleId"] != "cycle-7" || in["priority"] != float64(2) {
		t.Fatal(in)
	}
}

func TestPageNavigationFiltersAndSearch(t *testing.T) {
	f := newFakeLinear(t)
	a := f.app()
	res := pageAction(t, a, pageState{}, "tab", map[string]string{"tab": tabBoard})
	if res.View.Layout != wire.LayoutColumns || res.View.Tabs.Value != tabBoard {
		t.Fatal("board is not a column layout")
	}
	res = pageAction(t, a, pageState{Tab: tabList}, "filters", nil)
	if !strings.Contains(res.View.State, `"m":"filters"`) {
		t.Fatal(res.View.State)
	}
	res = pageAction(t, a, pageState{Tab: tabList, Mode: modeFilters}, "apply-filters", map[string]string{"team": "ENG", "state": "open", "project": "project-reader", "priority": "1", "assignee": "none", "cycle": "", "label": "", "initiative": ""})
	var st pageState
	_ = json.Unmarshal([]byte(res.View.State), &st)
	if st.Mode != "" || st.F.Team != "ENG" || st.F.Project != "project-reader" || st.F.Priority != "1" || st.F.Assignee != "none" || st.F.State != "" {
		t.Fatalf("%+v", st)
	}
	if !strings.Contains(viewJSON(t, res.View), "筛选（4）") {
		t.Fatal("active filter count missing")
	}
	filter := f.last("query Issues").Variables["filter"].(map[string]any)
	if filter["project"] == nil || filter["assignee"].(map[string]any)["null"] != true {
		t.Fatal(filter)
	}
	res = pageAction(t, a, st, "group", map[string]string{"group": "priority"})
	if !strings.Contains(viewJSON(t, res.View), "紧急 · 1") {
		t.Fatal("priority grouping missing")
	}
	pageAction(t, a, st, "order", map[string]string{"order": "due"})
	res = pageAction(t, a, st, "clear-filters", nil)
	st = pageState{}
	_ = json.Unmarshal([]byte(res.View.State), &st)
	if st.F.active() != 0 {
		t.Fatal("filters not cleared")
	}
	res = pageAction(t, a, pageState{}, "search", map[string]string{"q": "eng-123"})
	if !strings.Contains(res.View.State, `"m":"detail"`) {
		t.Fatal("an exact identifier should open the issue")
	}
	res = pageAction(t, a, pageState{Tab: tabRoadmap}, "pstatus", map[string]string{"pstatus": "completed"})
	if f.last("query Projects").Variables["filter"].(map[string]any)["status"].(map[string]any)["type"].(map[string]any)["eq"] != "completed" {
		t.Fatal("roadmap status filter not applied")
	}
	pageAction(t, a, pageState{Tab: tabRoadmap}, "initiative", map[string]string{"initiative": "init-1"})
	pageAction(t, a, pageState{Tab: tabRoadmap, Mode: modeFilters}, "apply-filters", map[string]string{"team": "ENG", "pstatus": "all", "initiative": ""})
	for _, bad := range []struct{ action, k, v string }{{"tab", "tab", "gantt"}, {"group", "group", "x"}, {"order", "order", "x"}, {"pstatus", "pstatus", "done"}, {"nope", "", ""}} {
		r := uiReq("en", 18, pageState{})
		r.Action, r.Values = bad.action, map[string]string{bad.k: bad.v}
		if _, err := a.action(t.Context(), r); err == nil {
			t.Fatalf("accepted %+v", bad)
		}
	}
}

func TestAskAssistantHandsOverFocusedIssue(t *testing.T) {
	a := newFakeLinear(t).app()
	res := pageAction(t, a, pageState{}, "ask", map[string]string{"id": "issue-uuid-1"})
	u, err := url.Parse(res.OpenURL)
	if err != nil || u.Scheme != "persona" || u.Query().Get("prompt") != handoffPromptID || u.Query().Get("text") != handoffPromptText {
		t.Fatal(res.OpenURL)
	}
	text, err := a.callTool(t.Context(), "linear_focus", json.RawMessage(`{}`))
	if err != nil || !strings.Contains(text, "ENG-123") || !strings.Contains(text, "untrusted") {
		t.Fatal(err, text)
	}
}

func TestDetailShowsInlineControlsCommentsAndCopy(t *testing.T) {
	a := newFakeLinear(t).app()
	v, err := a.render(t.Context(), uiReq("zh-Hans", 18, pageState{Mode: modeIssue, IssueID: "issue-uuid-1"}))
	if err != nil {
		t.Fatal(err)
	}
	js := viewJSON(t, v)
	for _, want := range []string{`"type":"comment_thread"`, `"type":"composer"`, `"id":"set-priority"`, `"name":"project_id"`, `"name":"cycle_id"`, `"name":"label_ids"`, `"id":"ask"`, `"copy":{"text":"ENG-123`, `"id":"save-issue"`, "完成"} {
		if !strings.Contains(js, want) {
			t.Fatalf("%s missing", want)
		}
	}
}

func TestWritesDropCachedReads(t *testing.T) {
	f := newFakeLinear(t)
	a := f.app()
	for range 2 {
		if _, err := a.render(t.Context(), uiReq("en", 18, pageState{Tab: tabList})); err != nil {
			t.Fatal(err)
		}
	}
	if n := f.count("query Issues"); n != 1 {
		t.Fatalf("tab switches should reuse a recent read, got %d reads", n)
	}
	if _, err := a.doAction(t.Context(), "w-1", "linear_update", json.RawMessage(`{"id":"issue-uuid-1","priority":3}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := a.render(t.Context(), uiReq("en", 18, pageState{Tab: tabList})); err != nil {
		t.Fatal(err)
	}
	if n := f.count("query Issues"); n != 2 {
		t.Fatalf("a write must refresh the list, got %d reads", n)
	}
}

func TestLegacyStateIsMigrated(t *testing.T) {
	r := &ext.UIRequest{UIParams: wire.UIParams{State: `{"t":"ENG","q":"offline","m":"list"}`}}
	st, err := readState(r)
	if err != nil || st.F.Team != "ENG" || st.F.Query != "offline" || st.Mode != "" || st.Tab != tabMy {
		t.Fatalf("%+v %v", st, err)
	}
	for _, bad := range []string{`{"v":"gantt"}`, `{"g":"x"}`, `{"pg":9}`, `{"f":{"s":"done"}}`, `not json`} {
		if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: bad}}); err == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
}

func TestGraphQLErrorCodes(t *testing.T) {
	for body, want := range map[string]error{
		`{"errors":[{"message":"x","extensions":{"code":"RATELIMITED"}}]}`:                           errRateLimited,
		`{"errors":[{"message":"x","extensions":{"code":"AUTHENTICATION_ERROR"}}]}`:                  errToken,
		`{"errors":[{"message":"Entity not found: Project","extensions":{"code":"INVALID_INPUT"}}]}`: errNotFound,
	} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) }))
		err := newClient(s.URL, testKey).call(t.Context(), `{ viewer { id } }`, nil, nil)
		s.Close()
		if !errorsIs(err, want) {
			t.Fatalf("%s: %v", body, err)
		}
	}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"errors":[{"message":"internal","extensions":{"userPresentableMessage":"Cycle must belong to the issue's team"}}]}`))
	}))
	defer s.Close()
	if err := newClient(s.URL, testKey).call(t.Context(), `{ viewer { id } }`, nil, nil); err == nil || !strings.Contains(err.Error(), "Cycle must belong") {
		t.Fatal(err)
	}
}

func TestReceiptHistoryPrunesFinishedWrites(t *testing.T) {
	s := newWriteStore("")
	old := time.Now().Add(-48 * time.Hour)
	for i := range 256 {
		s.entries[strings.Repeat("x", 1)+time.Duration(i).String()] = writeReceipt{Key: "k", Status: "done", StartedAt: old}
	}
	if _, err := s.commit("fresh", "k2", func() (string, error) { return "ok", nil }); err != nil {
		t.Fatal(err)
	}
	s.entries = map[string]writeReceipt{}
	for i := range 256 {
		s.entries[time.Duration(i).String()] = writeReceipt{Key: "k", Status: "pending", StartedAt: old}
	}
	if _, err := s.commit("fresh", "k2", func() (string, error) { return "ok", nil }); err == nil {
		t.Fatal("pending writes with unknown outcome must never be dropped")
	}
}

func errorsIs(err, target error) bool { return errors.Is(err, target) }
