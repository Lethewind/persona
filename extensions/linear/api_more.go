package main

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// issueListFields is what a list, a board and the roadmap draw for each issue.
const issueListFields = `id identifier title priority url dueDate createdAt updatedAt state { id name type color } team { id key name } assignee { id name displayName } project { id name } cycle { id number name } labels(first: 8) { nodes { id name color } }`

// graphError maps Linear's GraphQL error envelope onto the extension's errors, preferring the
// message Linear marks as safe to show a person.
func graphError(envelope graphResponse) error {
	first := envelope.Errors[0]
	switch strings.ToUpper(first.Extensions.Code) {
	case "RATELIMITED":
		return errRateLimited
	case "AUTHENTICATION_ERROR":
		return errToken
	}
	msg := first.Message
	if first.Extensions.UserPresentableMessage != "" {
		msg = first.Extensions.UserPresentableMessage
	}
	if strings.Contains(strings.ToLower(msg), "not found") {
		return fmt.Errorf("%w: %s", errNotFound, clipText(msg, 200))
	}
	return errors.New("Linear rejected the operation: " + clipText(msg, 200))
}

func itoa(n int) string { return strconv.Itoa(n) }

// issueFilter is the page's and linear_issues' filter; every field is optional.
type issueFilter struct {
	Team       string `json:"t,omitempty"`  // team id, key or name
	Project    string `json:"p,omitempty"`  // project id, or "none"
	Cycle      string `json:"cy,omitempty"` // cycle id, "none" or "active"
	Assignee   string `json:"a,omitempty"`  // user id, "me" or "none"
	State      string `json:"s,omitempty"`  // workflow state type, "open" (default) or "all"
	Priority   string `json:"pr,omitempty"` // 0–4
	Label      string `json:"l,omitempty"`  // label id
	Initiative string `json:"in,omitempty"` // initiative id (issues of its projects)
	Query      string `json:"q,omitempty"`
}

var uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

var stateTypes = []string{"triage", "backlog", "unstarted", "started", "completed", "canceled"}

func (f issueFilter) validate() error {
	for _, v := range []string{f.Team, f.Project, f.Cycle, f.Assignee, f.State, f.Priority, f.Label, f.Initiative} {
		if len(v) > 128 || strings.ContainsAny(v, "\x00\r\n") {
			return errors.New("invalid filter")
		}
	}
	if len([]rune(f.Query)) > 200 {
		return errors.New("search query is too long")
	}
	if f.State != "" && f.State != "open" && f.State != "all" && !contains(stateTypes, f.State) {
		return errors.New("state must be open, all or a workflow state type: " + strings.Join(stateTypes, ", "))
	}
	if f.Priority != "" {
		if n, err := strconv.Atoi(f.Priority); err != nil || n < 0 || n > 4 {
			return errors.New("priority must be 0–4")
		}
	}
	return nil
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// graphql turns the filter into Linear's IssueFilter. Only typed comparators are built; no
// caller text reaches the query document.
func (f issueFilter) graphql() map[string]any {
	out := map[string]any{}
	if f.Team != "" {
		or := []any{map[string]any{"key": map[string]any{"eqIgnoreCase": f.Team}}, map[string]any{"name": map[string]any{"eqIgnoreCase": f.Team}}}
		if uuidPattern.MatchString(f.Team) {
			or = append([]any{map[string]any{"id": map[string]any{"eq": f.Team}}}, or...)
		}
		out["team"] = map[string]any{"or": or}
	}
	switch f.Project {
	case "":
	case "none":
		out["project"] = map[string]any{"null": true}
	default:
		out["project"] = map[string]any{"id": map[string]any{"eq": f.Project}}
	}
	if f.Initiative != "" {
		out["project"] = map[string]any{"initiatives": map[string]any{"some": map[string]any{"id": map[string]any{"eq": f.Initiative}}}}
		if f.Project != "" && f.Project != "none" {
			out["project"] = map[string]any{"id": map[string]any{"eq": f.Project}, "initiatives": map[string]any{"some": map[string]any{"id": map[string]any{"eq": f.Initiative}}}}
		}
	}
	switch f.Cycle {
	case "":
	case "none":
		out["cycle"] = map[string]any{"null": true}
	case "active":
		out["cycle"] = map[string]any{"isActive": map[string]any{"eq": true}}
	default:
		out["cycle"] = map[string]any{"id": map[string]any{"eq": f.Cycle}}
	}
	switch f.Assignee {
	case "":
	case "me":
		out["assignee"] = map[string]any{"isMe": map[string]any{"eq": true}}
	case "none":
		out["assignee"] = map[string]any{"null": true}
	default:
		out["assignee"] = map[string]any{"id": map[string]any{"eq": f.Assignee}}
	}
	switch f.State {
	case "", "open":
		out["state"] = map[string]any{"type": map[string]any{"nin": []string{"completed", "canceled"}}}
	case "all":
	default:
		out["state"] = map[string]any{"type": map[string]any{"eq": f.State}}
	}
	if f.Priority != "" {
		n, _ := strconv.Atoi(f.Priority)
		out["priority"] = map[string]any{"eq": n}
	}
	if f.Label != "" {
		out["labels"] = map[string]any{"some": map[string]any{"id": map[string]any{"eq": f.Label}}}
	}
	if q := strings.TrimSpace(f.Query); q != "" {
		out["searchableContent"] = map[string]any{"contains": q}
	}
	return out
}

func (f issueFilter) active() int {
	n := 0
	for _, v := range []string{f.Team, f.Project, f.Cycle, f.Assignee, f.Priority, f.Label, f.Initiative} {
		if v != "" {
			n++
		}
	}
	if f.State != "" && f.State != "open" {
		n++
	}
	return n
}

const issuesQuery = `query Issues($filter: IssueFilter, $after: String, $first: Int, $orderBy: PaginationOrderBy) {
  issues(first: $first, after: $after, filter: $filter, orderBy: $orderBy) {
    nodes { ` + issueListFields + ` }
    pageInfo { hasNextPage endCursor }
  }
}`

// issuesPageSize keeps issuesQuery well under Linear's complexity limit (see the tests).
const issuesPageSize = 100

func (c *client) issues(ctx context.Context, f issueFilter, cursor, orderBy string) (connection[issue], error) {
	if orderBy != "createdAt" {
		orderBy = "updatedAt"
	}
	var out struct {
		Issues connection[issue] `json:"issues"`
	}
	err := c.call(ctx, issuesQuery, map[string]any{"filter": f.graphql(), "after": nullable(cursor), "first": issuesPageSize, "orderBy": orderBy}, &out)
	return out.Issues, err
}

const projectListFields = `id name description url color health progress startDate targetDate updatedAt status { id name type color } lead { id name displayName } teams(first: 5) { nodes { id key name } } initiatives(first: 3) { nodes { id name } }`

// projectFilter narrows the roadmap.
type projectFilter struct {
	Team       string `json:"t,omitempty"`
	Status     string `json:"s,omitempty"` // a status type, "active" (default) or "all"
	Initiative string `json:"in,omitempty"`
	Query      string `json:"q,omitempty"`
}

var projectStatusTypes = []string{"backlog", "planned", "started", "paused", "completed", "canceled"}

func (f projectFilter) validate() error {
	for _, v := range []string{f.Team, f.Status, f.Initiative} {
		if len(v) > 128 || strings.ContainsAny(v, "\x00\r\n") {
			return errors.New("invalid filter")
		}
	}
	if len([]rune(f.Query)) > 200 {
		return errors.New("search query is too long")
	}
	if f.Status != "" && f.Status != "active" && f.Status != "all" && !contains(projectStatusTypes, f.Status) {
		return errors.New("status must be active, all or one of " + strings.Join(projectStatusTypes, ", "))
	}
	return nil
}

func (f projectFilter) graphql() map[string]any {
	out := map[string]any{}
	if f.Team != "" {
		out["accessibleTeams"] = map[string]any{"some": map[string]any{"or": []any{
			map[string]any{"id": map[string]any{"eq": f.Team}},
			map[string]any{"key": map[string]any{"eqIgnoreCase": f.Team}},
			map[string]any{"name": map[string]any{"eqIgnoreCase": f.Team}},
		}}}
	}
	switch f.Status {
	case "", "active":
		out["status"] = map[string]any{"type": map[string]any{"nin": []string{"completed", "canceled"}}}
	case "all":
	default:
		out["status"] = map[string]any{"type": map[string]any{"eq": f.Status}}
	}
	if f.Initiative != "" {
		out["initiatives"] = map[string]any{"some": map[string]any{"id": map[string]any{"eq": f.Initiative}}}
	}
	if q := strings.TrimSpace(f.Query); q != "" {
		out["name"] = map[string]any{"containsIgnoreCase": q}
	}
	return out
}

const projectsQuery = `query Projects($filter: ProjectFilter, $after: String) {
  projects(first: 50, after: $after, filter: $filter, orderBy: updatedAt) {
    nodes { ` + projectListFields + ` }
    pageInfo { hasNextPage endCursor }
  }
}`

func (c *client) projects(ctx context.Context, f projectFilter, cursor string) (connection[project], error) {
	var out struct {
		Projects connection[project] `json:"projects"`
	}
	err := c.call(ctx, projectsQuery, map[string]any{"filter": f.graphql(), "after": nullable(cursor)}, &out)
	return out.Projects, err
}

const projectQuery = `query Project($id: String!) {
  project(id: $id) {
    ` + projectListFields + ` content
    projectMilestones(first: 25) { nodes { id name description targetDate progress } }
    issues(first: 100, orderBy: updatedAt) { nodes { ` + issueListFields + ` } pageInfo { hasNextPage endCursor } }
  }
}`

func (c *client) project(ctx context.Context, id string) (project, error) {
	var out struct {
		Project *project `json:"project"`
	}
	if err := c.call(ctx, projectQuery, map[string]any{"id": id}, &out); err != nil {
		return project{}, err
	}
	if out.Project == nil {
		return project{}, errNotFound
	}
	return *out.Project, nil
}

const metaQuery = `query Meta {
  viewer { id name displayName }
  projectStatuses(first: 50) { nodes { id name type color position } }
  users(first: 100, filter: { active: { eq: true } }) { nodes { id name displayName } }
  issueLabels(first: 100) { nodes { id name color team { id name } } }
  projects(first: 100, orderBy: updatedAt, filter: { status: { type: { nin: ["completed", "canceled"] } } }) { nodes { id name } }
  cycles(first: 50, filter: { isPast: { eq: false } }) { nodes { id number name startsAt endsAt progress team { id name } } }
  initiatives(first: 50) { nodes { id name status targetDate } }
}`

// workspace is the lookup data pickers and validation need; it is cached for a short while.
type workspace struct {
	Viewer      user
	Statuses    []projectStatus
	Users       []user
	Labels      []label
	Projects    []named
	Cycles      []cycle
	Initiatives []initiative
}

func (c *client) meta(ctx context.Context) (workspace, error) {
	var out struct {
		Viewer      user                      `json:"viewer"`
		Statuses    connection[projectStatus] `json:"projectStatuses"`
		Users       connection[user]          `json:"users"`
		Labels      connection[label]         `json:"issueLabels"`
		Projects    connection[named]         `json:"projects"`
		Cycles      connection[cycle]         `json:"cycles"`
		Initiatives connection[initiative]    `json:"initiatives"`
	}
	if err := c.call(ctx, metaQuery, nil, &out); err != nil {
		return workspace{}, err
	}
	return workspace{Viewer: out.Viewer, Statuses: out.Statuses.Nodes, Users: out.Users.Nodes, Labels: out.Labels.Nodes,
		Projects: out.Projects.Nodes, Cycles: out.Cycles.Nodes, Initiatives: out.Initiatives.Nodes}, nil
}

const initiativesQuery = `query Initiatives($after: String) {
  initiatives(first: 50, after: $after) {
    nodes { id name description status targetDate url owner { id name displayName } projects(first: 25) { nodes { id name } } }
    pageInfo { hasNextPage endCursor }
  }
}`

func (c *client) initiatives(ctx context.Context, cursor string) (connection[initiative], error) {
	var out struct {
		Initiatives connection[initiative] `json:"initiatives"`
	}
	err := c.call(ctx, initiativesQuery, map[string]any{"after": nullable(cursor)}, &out)
	return out.Initiatives, err
}

const cyclesQuery = `query Cycles($filter: CycleFilter) {
  cycles(first: 100, filter: $filter, orderBy: updatedAt) { nodes { id number name startsAt endsAt progress team { id name } } }
}`

func (c *client) cycles(ctx context.Context, teamID string, past bool) ([]cycle, error) {
	filter := map[string]any{}
	if !past {
		filter["isPast"] = map[string]any{"eq": false}
	}
	if teamID != "" {
		filter["team"] = map[string]any{"id": map[string]any{"eq": teamID}}
	}
	var out struct {
		Cycles connection[cycle] `json:"cycles"`
	}
	err := c.call(ctx, cyclesQuery, map[string]any{"filter": filter}, &out)
	return out.Cycles.Nodes, err
}

// mutate runs one mutation whose payload has success (and optionally an entity) under field.
func (c *client) mutate(ctx context.Context, doc, field string, vars map[string]any, entity string) (map[string]any, error) {
	var out map[string]struct {
		Success bool           `json:"success"`
		Project map[string]any `json:"project"`
		Mile    map[string]any `json:"projectMilestone"`
	}
	if err := c.call(ctx, doc, vars, &out); err != nil {
		return nil, err
	}
	res, ok := out[field]
	if !ok || !res.Success {
		return nil, fmt.Errorf("Linear did not complete %s", field)
	}
	switch entity {
	case "project":
		return res.Project, nil
	case "projectMilestone":
		return res.Mile, nil
	}
	return nil, nil
}

const projectCreateMutation = `mutation ProjectCreate($input: ProjectCreateInput!) { projectCreate(input: $input) { success project { id name url } } }`
const projectUpdateMutation = `mutation ProjectUpdate($id: String!, $input: ProjectUpdateInput!) { projectUpdate(id: $id, input: $input) { success project { id name url } } }`
const initiativeLinkMutation = `mutation InitiativeLink($input: InitiativeToProjectCreateInput!) { initiativeToProjectCreate(input: $input) { success } }`
const milestoneCreateMutation = `mutation MilestoneCreate($input: ProjectMilestoneCreateInput!) { projectMilestoneCreate(input: $input) { success projectMilestone { id name } } }`

func (c *client) projectCreate(ctx context.Context, input map[string]any) (map[string]any, error) {
	return c.mutate(ctx, projectCreateMutation, "projectCreate", map[string]any{"input": input}, "project")
}

func (c *client) projectUpdate(ctx context.Context, id string, input map[string]any) (map[string]any, error) {
	return c.mutate(ctx, projectUpdateMutation, "projectUpdate", map[string]any{"id": id, "input": input}, "project")
}

func (c *client) linkInitiative(ctx context.Context, initiativeID, projectID string) error {
	_, err := c.mutate(ctx, initiativeLinkMutation, "initiativeToProjectCreate", map[string]any{"input": map[string]any{"initiativeId": initiativeID, "projectId": projectID}}, "")
	return err
}

func (c *client) milestoneCreate(ctx context.Context, input map[string]any) (map[string]any, error) {
	return c.mutate(ctx, milestoneCreateMutation, "projectMilestoneCreate", map[string]any{"input": input}, "projectMilestone")
}
