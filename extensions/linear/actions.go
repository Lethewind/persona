package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

type createArgs struct {
	TeamID             string   `json:"team_id"`
	Title              string   `json:"title"`
	Description        string   `json:"description,omitempty"`
	AssigneeID         string   `json:"assignee_id,omitempty"`
	Priority           *int     `json:"priority,omitempty"`
	StateID            string   `json:"state_id,omitempty"`
	ProjectID          string   `json:"project_id,omitempty"`
	CycleID            string   `json:"cycle_id,omitempty"`
	ProjectMilestoneID string   `json:"project_milestone_id,omitempty"`
	ParentID           string   `json:"parent_id,omitempty"`
	LabelIDs           []string `json:"label_ids,omitempty"`
	DueDate            string   `json:"due_date,omitempty"`
	Estimate           *int     `json:"estimate,omitempty"`
}

// updateArgs changes only the fields given. For the references an empty string clears them
// (unassign, remove from project/cycle/milestone/parent, clear the due date).
type updateArgs struct {
	ID                 string    `json:"id"`
	Title              *string   `json:"title,omitempty"`
	Description        *string   `json:"description,omitempty"`
	Priority           *int      `json:"priority,omitempty"`
	StateID            *string   `json:"state_id,omitempty"`
	AssigneeID         *string   `json:"assignee_id,omitempty"`
	ProjectID          *string   `json:"project_id,omitempty"`
	CycleID            *string   `json:"cycle_id,omitempty"`
	ProjectMilestoneID *string   `json:"project_milestone_id,omitempty"`
	ParentID           *string   `json:"parent_id,omitempty"`
	LabelIDs           *[]string `json:"label_ids,omitempty"`
	AddLabelIDs        []string  `json:"add_label_ids,omitempty"`
	RemoveLabelIDs     []string  `json:"remove_label_ids,omitempty"`
	DueDate            *string   `json:"due_date,omitempty"`
	Estimate           *int      `json:"estimate,omitempty"`
}

type projectCreateArgs struct {
	Name         string   `json:"name"`
	TeamIDs      []string `json:"team_ids"`
	Description  string   `json:"description,omitempty"`
	Content      string   `json:"content,omitempty"`
	StatusID     string   `json:"status_id,omitempty"`
	Status       string   `json:"status,omitempty"`
	StartDate    string   `json:"start_date,omitempty"`
	TargetDate   string   `json:"target_date,omitempty"`
	LeadID       string   `json:"lead_id,omitempty"`
	InitiativeID string   `json:"initiative_id,omitempty"`
}

type projectUpdateArgs struct {
	ID           string  `json:"id"`
	Name         *string `json:"name,omitempty"`
	Description  *string `json:"description,omitempty"`
	Content      *string `json:"content,omitempty"`
	StatusID     *string `json:"status_id,omitempty"`
	Status       *string `json:"status,omitempty"`
	StartDate    *string `json:"start_date,omitempty"`
	TargetDate   *string `json:"target_date,omitempty"`
	LeadID       *string `json:"lead_id,omitempty"`
	InitiativeID string  `json:"initiative_id,omitempty"`
}

type milestoneCreateArgs struct {
	ProjectID   string `json:"project_id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	TargetDate  string `json:"target_date,omitempty"`
}

type commentArgs struct {
	ID   string `json:"id"`
	Body string `json:"body"`
}

var datePattern = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

func validDate(d string) error {
	if !datePattern.MatchString(d) {
		return errors.New("dates are YYYY-MM-DD")
	}
	if _, err := time.Parse(time.DateOnly, d); err != nil {
		return errors.New("invalid date " + d)
	}
	return nil
}

func validText(text string, max int, multiline bool) error {
	if len([]rune(text)) > max {
		return errors.New("Linear text exceeds its documented limit")
	}
	for _, r := range text {
		if r == 0 || r < 32 && (!multiline || r != '\n' && r != '\t') {
			return errors.New("Linear text contains control characters")
		}
	}
	return nil
}

func validOptionalID(id string) error {
	if id == "" {
		return nil
	}
	return validID(id)
}

func validIDs(ids []string) error {
	if len(ids) > 50 {
		return errors.New("at most 50 labels")
	}
	for _, id := range ids {
		if err := validID(id); err != nil {
			return err
		}
	}
	return nil
}

func validPriority(p *int) error {
	if p != nil && (*p < 0 || *p > 4) {
		return errors.New("priority must be 0–4")
	}
	return nil
}

func validEstimate(e *int) error {
	if e != nil && (*e < 0 || *e > 100) {
		return errors.New("estimate must be 0–100")
	}
	return nil
}

func (a *app) teamsRead(ctx context.Context) ([]team, error) {
	a.mu.RLock()
	items, at := a.teams, a.teamsAt
	a.mu.RUnlock()
	if !at.IsZero() && time.Since(at) < 2*time.Minute {
		return items, nil
	}
	items, err := a.client.teams(ctx)
	a.record(err)
	if err != nil {
		return nil, err
	}
	a.mu.Lock()
	a.teams, a.teamsAt = items, time.Now()
	a.mu.Unlock()
	return items, nil
}

func validState(teams []team, teamID, stateID string) error {
	for _, t := range teams {
		if t.ID != teamID {
			continue
		}
		for _, s := range t.States.Nodes {
			if s.ID == stateID {
				return nil
			}
		}
		return errors.New("workflow state does not belong to the issue's team")
	}
	return errors.New("team not found; read Linear teams again")
}

func (in *createArgs) validate() error {
	if err := validID(in.TeamID); err != nil {
		return err
	}
	if err := validText(in.Title, 255, false); err != nil || strings.TrimSpace(in.Title) == "" {
		return errors.New("title is required and at most 255 characters")
	}
	if err := validText(in.Description, 100000, true); err != nil {
		return err
	}
	if err := validPriority(in.Priority); err != nil {
		return err
	}
	if err := validEstimate(in.Estimate); err != nil {
		return err
	}
	for _, id := range []string{in.AssigneeID, in.StateID, in.ProjectID, in.CycleID, in.ProjectMilestoneID, in.ParentID} {
		if err := validOptionalID(id); err != nil {
			return err
		}
	}
	if err := validIDs(in.LabelIDs); err != nil {
		return err
	}
	if in.DueDate != "" {
		return validDate(in.DueDate)
	}
	return nil
}

func (in createArgs) input() map[string]any {
	input := map[string]any{"teamId": in.TeamID, "title": in.Title}
	set := func(k, v string) {
		if v != "" {
			input[k] = v
		}
	}
	set("description", in.Description)
	set("assigneeId", in.AssigneeID)
	set("stateId", in.StateID)
	set("projectId", in.ProjectID)
	set("cycleId", in.CycleID)
	set("projectMilestoneId", in.ProjectMilestoneID)
	set("parentId", in.ParentID)
	set("dueDate", in.DueDate)
	if in.Priority != nil {
		input["priority"] = *in.Priority
	}
	if in.Estimate != nil {
		input["estimate"] = *in.Estimate
	}
	if len(in.LabelIDs) > 0 {
		input["labelIds"] = in.LabelIDs
	}
	return input
}

func (in updateArgs) validate() error {
	if err := validID(in.ID); err != nil {
		return err
	}
	if in.Title != nil {
		if err := validText(*in.Title, 255, false); err != nil || strings.TrimSpace(*in.Title) == "" {
			return errors.New("invalid title")
		}
	}
	if in.Description != nil {
		if err := validText(*in.Description, 100000, true); err != nil {
			return err
		}
	}
	if err := validPriority(in.Priority); err != nil {
		return err
	}
	if err := validEstimate(in.Estimate); err != nil {
		return err
	}
	if in.StateID != nil {
		if err := validID(*in.StateID); err != nil {
			return err
		}
	}
	for _, p := range []*string{in.AssigneeID, in.ProjectID, in.CycleID, in.ProjectMilestoneID, in.ParentID} {
		if p != nil {
			if err := validOptionalID(*p); err != nil {
				return err
			}
		}
	}
	if in.ParentID != nil && *in.ParentID == in.ID {
		return errors.New("an issue cannot be its own parent")
	}
	if in.LabelIDs != nil {
		if err := validIDs(*in.LabelIDs); err != nil {
			return err
		}
		if len(in.AddLabelIDs) > 0 || len(in.RemoveLabelIDs) > 0 {
			return errors.New("use label_ids or add_label_ids/remove_label_ids, not both")
		}
	}
	if err := validIDs(in.AddLabelIDs); err != nil {
		return err
	}
	if err := validIDs(in.RemoveLabelIDs); err != nil {
		return err
	}
	if in.DueDate != nil && *in.DueDate != "" {
		if err := validDate(*in.DueDate); err != nil {
			return err
		}
	}
	if len(in.input()) == 0 {
		return errors.New("supply at least one field to change; omitted fields remain unchanged")
	}
	return nil
}

// input is the IssueUpdateInput: only supplied fields, an empty reference as null.
func (in updateArgs) input() map[string]any {
	input := map[string]any{}
	if in.Title != nil {
		input["title"] = *in.Title
	}
	if in.Description != nil {
		input["description"] = *in.Description
	}
	if in.Priority != nil {
		input["priority"] = *in.Priority
	}
	if in.Estimate != nil {
		input["estimate"] = *in.Estimate
	}
	if in.StateID != nil {
		input["stateId"] = *in.StateID
	}
	for k, p := range map[string]*string{"assigneeId": in.AssigneeID, "projectId": in.ProjectID, "cycleId": in.CycleID,
		"projectMilestoneId": in.ProjectMilestoneID, "parentId": in.ParentID, "dueDate": in.DueDate} {
		if p != nil {
			input[k] = nullable(*p)
		}
	}
	if in.LabelIDs != nil {
		input["labelIds"] = append([]string{}, *in.LabelIDs...)
	}
	if len(in.AddLabelIDs) > 0 {
		input["addedLabelIds"] = in.AddLabelIDs
	}
	if len(in.RemoveLabelIDs) > 0 {
		input["removedLabelIds"] = in.RemoveLabelIDs
	}
	return input
}

func (in *projectCreateArgs) validate() error {
	if err := validText(in.Name, 80, false); err != nil || strings.TrimSpace(in.Name) == "" {
		return errors.New("project name is required and at most 80 characters")
	}
	if len(in.TeamIDs) == 0 || len(in.TeamIDs) > 20 {
		return errors.New("a project needs 1–20 team_ids")
	}
	for _, id := range in.TeamIDs {
		if err := validID(id); err != nil {
			return err
		}
	}
	if err := validText(in.Description, 255, false); err != nil {
		return errors.New("description is a one-line summary of at most 255 characters; put details in content")
	}
	if err := validText(in.Content, 100000, true); err != nil {
		return err
	}
	if err := validProjectStatus(in.StatusID, in.Status); err != nil {
		return err
	}
	for _, d := range []string{in.StartDate, in.TargetDate} {
		if d != "" {
			if err := validDate(d); err != nil {
				return err
			}
		}
	}
	if in.StartDate != "" && in.TargetDate != "" && in.TargetDate < in.StartDate {
		return errors.New("target date is before start date")
	}
	if err := validOptionalID(in.LeadID); err != nil {
		return err
	}
	return validOptionalID(in.InitiativeID)
}

func validProjectStatus(id, typ string) error {
	if id != "" && typ != "" {
		return errors.New("give status_id or status, not both")
	}
	if err := validOptionalID(id); err != nil {
		return err
	}
	if typ != "" && !contains(projectStatusTypes, typ) {
		return errors.New("status must be one of " + strings.Join(projectStatusTypes, ", "))
	}
	return nil
}

func (in *projectUpdateArgs) validate() error {
	if err := validID(in.ID); err != nil {
		return err
	}
	if in.Name != nil {
		if err := validText(*in.Name, 80, false); err != nil || strings.TrimSpace(*in.Name) == "" {
			return errors.New("invalid project name")
		}
	}
	if in.Description != nil {
		if err := validText(*in.Description, 255, false); err != nil {
			return errors.New("description is a one-line summary of at most 255 characters")
		}
	}
	if in.Content != nil {
		if err := validText(*in.Content, 100000, true); err != nil {
			return err
		}
	}
	if in.StatusID != nil && in.Status != nil {
		return errors.New("give status_id or status, not both")
	}
	if in.StatusID != nil {
		if err := validID(*in.StatusID); err != nil {
			return err
		}
	}
	if in.Status != nil {
		if err := validProjectStatus("", *in.Status); err != nil || *in.Status == "" {
			return errors.New("status must be one of " + strings.Join(projectStatusTypes, ", "))
		}
	}
	for _, d := range []*string{in.StartDate, in.TargetDate} {
		if d != nil && *d != "" {
			if err := validDate(*d); err != nil {
				return err
			}
		}
	}
	if in.StartDate != nil && in.TargetDate != nil && *in.StartDate != "" && *in.TargetDate != "" && *in.TargetDate < *in.StartDate {
		return errors.New("target date is before start date")
	}
	if in.LeadID != nil {
		if err := validOptionalID(*in.LeadID); err != nil {
			return err
		}
	}
	if err := validOptionalID(in.InitiativeID); err != nil {
		return err
	}
	if in.Name == nil && in.Description == nil && in.Content == nil && in.StatusID == nil && in.Status == nil && in.StartDate == nil &&
		in.TargetDate == nil && in.LeadID == nil && in.InitiativeID == "" {
		return errors.New("supply at least one field to change; omitted fields remain unchanged")
	}
	return nil
}

func (in *milestoneCreateArgs) validate() error {
	if err := validID(in.ProjectID); err != nil {
		return err
	}
	if err := validText(in.Name, 80, false); err != nil || strings.TrimSpace(in.Name) == "" {
		return errors.New("milestone name is required and at most 80 characters")
	}
	if err := validText(in.Description, 10000, true); err != nil {
		return err
	}
	if in.TargetDate != "" {
		return validDate(in.TargetDate)
	}
	return nil
}

func (in *commentArgs) validate() error {
	if err := validID(in.ID); err != nil {
		return err
	}
	if err := validText(in.Body, 100000, true); err != nil || strings.TrimSpace(in.Body) == "" {
		return errors.New("comment body is required")
	}
	return nil
}

// decodeAction decodes and validates an action's arguments without network access.
func decodeAction(name string, raw json.RawMessage) (any, error) {
	var in interface{ validate() error }
	switch name {
	case "linear_create":
		in = &createArgs{}
	case "linear_update":
		in = &updateArgs{}
	case "linear_comment":
		in = &commentArgs{}
	case "linear_project_create":
		in = &projectCreateArgs{}
	case "linear_project_update":
		in = &projectUpdateArgs{}
	case "linear_milestone_create":
		in = &milestoneCreateArgs{}
	default:
		return nil, fmt.Errorf("unknown action %q", name)
	}
	if err := decode(raw, in); err != nil {
		return nil, err
	}
	if u, ok := in.(*updateArgs); ok {
		return *u, u.validate()
	}
	return in, in.validate()
}

func describeAction(name string, raw json.RawMessage) (map[string]any, error) {
	in, err := decodeAction(name, raw)
	if err != nil {
		return nil, err
	}
	var summary string
	switch in := in.(type) {
	case *createArgs:
		summary = "Create Linear issue: " + in.Title + "\nTeam ID: " + in.TeamID
		if in.ProjectID != "" {
			summary += "\nProject ID: " + in.ProjectID
		}
		if in.CycleID != "" {
			summary += "\nCycle ID: " + in.CycleID
		}
	case updateArgs:
		data, _ := json.Marshal(in)
		summary = "Update Linear issue " + in.ID + "\nOnly these fields: " + string(data)
		if in.ProjectID != nil && *in.ProjectID == "" {
			summary += "\nRemoves the issue from its project."
		}
	case *commentArgs:
		summary = "Comment on Linear issue " + in.ID + ":\n" + in.Body
	case *projectCreateArgs:
		summary = "Create Linear project: " + in.Name + "\nTeams: " + strings.Join(in.TeamIDs, ", ")
		if st := cmpOr(in.Status, in.StatusID); st != "" {
			summary += "\nStatus: " + st
		}
		if in.StartDate != "" || in.TargetDate != "" {
			summary += "\nDates: " + cmpOr(in.StartDate, "—") + " → " + cmpOr(in.TargetDate, "—")
		}
	case *projectUpdateArgs:
		data, _ := json.Marshal(in)
		summary = "Update Linear project " + in.ID + "\nOnly these fields: " + string(data)
	case *milestoneCreateArgs:
		summary = "Create milestone " + in.Name + " in Linear project " + in.ProjectID
	}
	return map[string]any{"action": map[string]any{"name": name, "visible": "owner"}, "summary": summary}, nil
}

func cmpOr(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// resolveStatus turns a status type (started, completed…) into the workspace's first project
// status of that type.
func resolveStatus(ws workspace, id, typ string) (string, error) {
	if id != "" {
		if slices.ContainsFunc(ws.Statuses, func(s projectStatus) bool { return s.ID == id }) || len(ws.Statuses) == 0 {
			return id, nil
		}
		return "", errors.New("unknown project status; read linear_project_statuses")
	}
	if typ == "" {
		return "", nil
	}
	best := -1
	for i, s := range ws.Statuses {
		if s.Type == typ && (best < 0 || s.Position < ws.Statuses[best].Position) {
			best = i
		}
	}
	if best < 0 {
		return "", errors.New("this workspace has no project status of type " + typ)
	}
	return ws.Statuses[best].ID, nil
}

func (a *app) doAction(ctx context.Context, requestID, name string, raw json.RawMessage) (map[string]any, error) {
	in, err := decodeAction(name, raw)
	if err != nil {
		return nil, err
	}
	var key string
	var fn func() (string, error)
	keyOf := func(v map[string]any) string {
		v["action"] = name
		data, _ := json.Marshal(v)
		return string(data)
	}
	switch in := in.(type) {
	case *createArgs:
		input := in.input()
		if in.StateID != "" {
			teams, err := a.teamsRead(ctx)
			if err != nil {
				return nil, err
			}
			if err := validState(teams, in.TeamID, in.StateID); err != nil {
				return nil, err
			}
		}
		key = keyOf(map[string]any{"input": input})
		fn = func() (string, error) {
			item, err := a.client.create(ctx, input)
			if err != nil {
				return "", err
			}
			if item.ID == "" {
				return "", errors.New("Linear returned no issue ID")
			}
			return "Created Linear issue " + item.Identifier + ": " + item.Title, nil
		}
	case updateArgs:
		input := in.input()
		if in.StateID != nil {
			item, err := a.client.issue(ctx, in.ID)
			if err != nil {
				return nil, err
			}
			teams, err := a.teamsRead(ctx)
			if err != nil {
				return nil, err
			}
			if err := validState(teams, item.Team.ID, *in.StateID); err != nil {
				return nil, err
			}
		}
		key = keyOf(map[string]any{"id": in.ID, "input": input})
		fn = func() (string, error) {
			if err := a.client.update(ctx, in.ID, input); err != nil {
				return "", err
			}
			return "Updated Linear issue " + in.ID, nil
		}
	case *commentArgs:
		key = keyOf(map[string]any{"id": in.ID, "body": in.Body})
		fn = func() (string, error) {
			if err := a.client.comment(ctx, in.ID, in.Body); err != nil {
				return "", err
			}
			return "Commented on Linear issue " + in.ID, nil
		}
	case *projectCreateArgs:
		input := map[string]any{"name": in.Name, "teamIds": in.TeamIDs}
		for k, v := range map[string]string{"description": in.Description, "content": in.Content, "startDate": in.StartDate, "targetDate": in.TargetDate, "leadId": in.LeadID} {
			if v != "" {
				input[k] = v
			}
		}
		if in.StatusID != "" || in.Status != "" {
			ws, err := a.workspaceRead(ctx)
			if err != nil {
				return nil, err
			}
			id, err := resolveStatus(ws, in.StatusID, in.Status)
			if err != nil {
				return nil, err
			}
			input["statusId"] = id
		}
		key = keyOf(map[string]any{"input": input, "initiative": in.InitiativeID})
		initiative := in.InitiativeID
		fn = func() (string, error) {
			p, err := a.client.projectCreate(ctx, input)
			if err != nil {
				return "", err
			}
			id, _ := p["id"].(string)
			if id == "" {
				return "", errors.New("Linear returned no project ID")
			}
			text := "Created Linear project " + in.Name + " (id " + id + ")"
			if initiative != "" {
				if err := a.client.linkInitiative(ctx, initiative, id); err != nil {
					return text + "; linking the initiative failed: " + err.Error(), nil
				}
				text += " in initiative " + initiative
			}
			return text, nil
		}
	case *projectUpdateArgs:
		input := map[string]any{}
		if in.Name != nil {
			input["name"] = *in.Name
		}
		if in.Description != nil {
			input["description"] = *in.Description
		}
		if in.Content != nil {
			input["content"] = *in.Content
		}
		for k, p := range map[string]*string{"startDate": in.StartDate, "targetDate": in.TargetDate, "leadId": in.LeadID} {
			if p != nil {
				input[k] = nullable(*p)
			}
		}
		if in.StatusID != nil || in.Status != nil {
			ws, err := a.workspaceRead(ctx)
			if err != nil {
				return nil, err
			}
			var sid, styp string
			if in.StatusID != nil {
				sid = *in.StatusID
			} else {
				styp = *in.Status
			}
			id, err := resolveStatus(ws, sid, styp)
			if err != nil {
				return nil, err
			}
			input["statusId"] = id
		}
		key = keyOf(map[string]any{"id": in.ID, "input": input, "initiative": in.InitiativeID})
		id, initiative := in.ID, in.InitiativeID
		fn = func() (string, error) {
			if len(input) > 0 {
				if _, err := a.client.projectUpdate(ctx, id, input); err != nil {
					return "", err
				}
			}
			text := "Updated Linear project " + id
			if initiative != "" {
				if err := a.client.linkInitiative(ctx, initiative, id); err != nil {
					if len(input) == 0 {
						return "", err
					}
					return text + "; linking the initiative failed: " + err.Error(), nil
				}
				text += "; added to initiative " + initiative
			}
			return text, nil
		}
	case *milestoneCreateArgs:
		input := map[string]any{"projectId": in.ProjectID, "name": in.Name}
		if in.Description != "" {
			input["description"] = in.Description
		}
		if in.TargetDate != "" {
			input["targetDate"] = in.TargetDate
		}
		key = keyOf(map[string]any{"input": input})
		fn = func() (string, error) {
			m, err := a.client.milestoneCreate(ctx, input)
			if err != nil {
				return "", err
			}
			id, _ := m["id"].(string)
			return "Created milestone " + in.Name + " (id " + id + ")", nil
		}
	}
	text, err := a.receipts.commit(requestID, key, fn)
	if err != nil {
		return nil, err
	}
	a.record(nil)
	a.invalidate()
	if a.hub != nil {
		_ = a.hub.Invalidate(pageUI)
	}
	return map[string]any{"text": text}, nil
}
