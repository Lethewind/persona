package main

import "encoding/json"

type issue struct {
	ID               string                         `json:"id"`
	Identifier       string                         `json:"identifier"`
	Title            string                         `json:"title"`
	Description      string                         `json:"description"`
	Priority         int                            `json:"priority"`
	Estimate         *float64                       `json:"estimate"`
	URL              string                         `json:"url"`
	BranchName       string                         `json:"branchName"`
	DueDate          string                         `json:"dueDate"`
	CreatedAt        string                         `json:"createdAt"`
	UpdatedAt        string                         `json:"updatedAt"`
	State            state                          `json:"state"`
	Team             struct{ ID, Key, Name string } `json:"team"`
	Assignee         *user                          `json:"assignee"`
	Project          *named                         `json:"project"`
	Cycle            *cycle                         `json:"cycle"`
	ProjectMilestone *named                         `json:"projectMilestone"`
	Parent           *issueRef                      `json:"parent"`
	Labels           connection[label]              `json:"labels"`
	Children         connection[issue]              `json:"children"`
	Attachments      connection[attachment]         `json:"attachments"`
	Comments         connection[comment]            `json:"comments"`
}

type named struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type issueRef struct {
	ID         string `json:"id"`
	Identifier string `json:"identifier"`
	Title      string `json:"title"`
}

type label struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Color string `json:"color"`
	Team  *named `json:"team"`
}

type attachment struct {
	ID         string `json:"id"`
	Title      string `json:"title"`
	Subtitle   string `json:"subtitle"`
	URL        string `json:"url"`
	SourceType string `json:"sourceType"`
}

type user struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	DisplayName string `json:"displayName"`
	Active      *bool  `json:"active,omitempty"`
}

func (u *user) label() string {
	if u == nil {
		return ""
	}
	if u.DisplayName != "" {
		return u.DisplayName
	}
	return u.Name
}

type comment struct {
	ID        string `json:"id"`
	Body      string `json:"body"`
	CreatedAt string `json:"createdAt"`
	User      *user  `json:"user"`
}

type team struct {
	ID     string            `json:"id"`
	Key    string            `json:"key"`
	Name   string            `json:"name"`
	States connection[state] `json:"states"`
}

type state struct {
	ID       string  `json:"id"`
	Name     string  `json:"name"`
	Type     string  `json:"type"`
	Color    string  `json:"color,omitempty"`
	Position float64 `json:"position"`
}

type cycle struct {
	ID       string  `json:"id"`
	Number   int     `json:"number"`
	Name     string  `json:"name"`
	StartsAt string  `json:"startsAt"`
	EndsAt   string  `json:"endsAt"`
	Progress float64 `json:"progress"`
	Team     *named  `json:"team"`
}

// title is the cycle's name, or "Cycle N" when Linear has none.
func (c *cycle) title() string {
	if c == nil {
		return ""
	}
	if c.Name != "" {
		return c.Name
	}
	return "Cycle " + itoa(c.Number)
}

type projectStatus struct {
	ID       string  `json:"id"`
	Name     string  `json:"name"`
	Type     string  `json:"type"`
	Color    string  `json:"color"`
	Position float64 `json:"position"`
}

type milestone struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	Description string  `json:"description"`
	TargetDate  string  `json:"targetDate"`
	Progress    float64 `json:"progress"`
}

type project struct {
	ID          string                `json:"id"`
	Name        string                `json:"name"`
	Description string                `json:"description"`
	Content     string                `json:"content"`
	URL         string                `json:"url"`
	Color       string                `json:"color"`
	Health      string                `json:"health"`
	Progress    float64               `json:"progress"`
	StartDate   string                `json:"startDate"`
	TargetDate  string                `json:"targetDate"`
	UpdatedAt   string                `json:"updatedAt"`
	Status      *projectStatus        `json:"status"`
	Lead        *user                 `json:"lead"`
	Teams       connection[named2]    `json:"teams"`
	Initiatives connection[named]     `json:"initiatives"`
	Milestones  connection[milestone] `json:"projectMilestones"`
	Issues      connection[issue]     `json:"issues"`
}

// named2 is a team reference with its key.
type named2 struct {
	ID   string `json:"id"`
	Key  string `json:"key"`
	Name string `json:"name"`
}

type initiative struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	Description string            `json:"description"`
	Status      string            `json:"status"`
	TargetDate  string            `json:"targetDate"`
	URL         string            `json:"url"`
	Owner       *user             `json:"owner"`
	Projects    connection[named] `json:"projects"`
}

type connection[T any] struct {
	Nodes    []T `json:"nodes"`
	PageInfo struct {
		HasNextPage bool   `json:"hasNextPage"`
		EndCursor   string `json:"endCursor"`
	} `json:"pageInfo"`
}

type viewer struct {
	ID             string            `json:"id"`
	Name           string            `json:"name"`
	DisplayName    string            `json:"displayName"`
	AssignedIssues connection[issue] `json:"assignedIssues"`
}

type graphRequest struct {
	Query     string         `json:"query"`
	Variables map[string]any `json:"variables,omitempty"`
}

type graphResponse struct {
	Data   json.RawMessage `json:"data"`
	Errors []struct {
		Message    string `json:"message"`
		Extensions struct {
			Code                   string `json:"code"`
			UserPresentableMessage string `json:"userPresentableMessage"`
		} `json:"extensions"`
	} `json:"errors"`
}
