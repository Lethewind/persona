package convpins

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/directionwake"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/schedulebackoff"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/textfmt"
)

var ErrDirectionDenied = errors.New("direction unavailable or private")

// DirectionGetID checks the caller before looking up any user-supplied ID.
func DirectionGetID(args json.RawMessage, self, main string, isLeader func(string) bool) (string, error) {
	var in struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return "", errors.New("direction id must be a string")
	}
	id := strings.TrimSpace(in.ID)
	if self != "" && self == main {
		if id == "" {
			return "", errors.New("main must specify a direction id")
		}
		if id != main {
			return id, nil
		}
	} else if self != "" && isLeader(self) && (id == "" || id == self) {
		return self, nil
	}
	return "", errors.New("only main or the direction itself can read a direction")
}

const (
	maxDirectionTasks    = 20
	maxDirectionLinks    = 6
	maxDirectionRoutines = 20
)

type directionOverview struct {
	ID           string                         `json:"id"`
	Name         string                         `json:"name"`
	Project      string                         `json:"project"`
	Notes        string                         `json:"notes"`
	Policy       assistantwire.AutoReviewPolicy `json:"auto_review_policy"`
	EndedAt      *time.Time                     `json:"ended_at,omitempty"`
	Workspaces   []string                       `json:"workspaces,omitempty"`
	Sessions     []directionSessionSummary      `json:"sessions"`
	Tasks        []directionTask                `json:"tasks"`
	MoreTasks    bool                           `json:"more_tasks,omitempty"`
	Routines     []directionRoutine             `json:"routines"`
	MoreRoutines bool                           `json:"more_routines,omitempty"`
}

type directionSessionSummary struct {
	MachineID string `json:"machine_id"`
	SessionID string `json:"session_id"`
	Title     string `json:"title"`
	Agent     string `json:"agent,omitempty"`
	Assistant bool   `json:"assistant"`
	State     string `json:"state"`
	Source    string `json:"source"`
}

type directionTask struct {
	ID           string          `json:"id"`
	Title        string          `json:"title"`
	Phase        string          `json:"phase"`
	Repositories []string        `json:"repositories,omitempty"`
	Links        []directionLink `json:"links,omitempty"`
	MoreLinks    bool            `json:"more_links,omitempty"`
}

type directionLink struct {
	Kind  string `json:"kind"`
	Ref   string `json:"ref,omitempty"`
	URL   string `json:"url,omitempty"`
	State string `json:"state"`
	Role  string `json:"role,omitempty"`
}

type directionRoutine struct {
	Name     string    `json:"name"`
	State    string    `json:"state"`
	Schedule string    `json:"schedule"`
	NextRun  time.Time `json:"next_run,omitzero"`
}

func NewDirectionOverview(id, name, project, notes string, policy assistantwire.AutoReviewPolicy, ended *time.Time) *directionOverview {
	return &directionOverview{ID: id, Name: textfmt.Clip(name, 160), Project: project, Notes: textfmt.Clip(notes, DirectionNotesMost), Policy: policy, EndedAt: ended,
		Sessions: []directionSessionSummary{}, Tasks: []directionTask{}, Routines: []directionRoutine{}}
}

func (o *directionOverview) ProjectDirs(dirs []string, private func(string) bool) {
	for _, dir := range dirs {
		_, path, prefixed := strings.Cut(dir, ":")
		if !prefixed {
			path = dir
		}
		path = strings.TrimSpace(path)
		if path != "" && !private(identity.SpaceAt(path)) {
			o.Workspaces = append(o.Workspaces, dir)
		}
	}
}

// Keep every placement, including quiet and offline sessions.
func (o *directionOverview) AddSession(machine, id, title, agent string, assistant bool, state, source string) {
	o.Sessions = append(o.Sessions, directionSessionSummary{machine, id, textfmt.Clip(title, 160), agent, assistant, state, source})
}

func (o *directionOverview) AddTask(id, title, phase, pr, state string) bool {
	if len(o.Tasks) >= maxDirectionTasks {
		o.MoreTasks = true
		return false
	}
	t := directionTask{ID: id, Title: textfmt.Clip(title, 160), Phase: phase}
	if pr != "" {
		t.Links = []directionLink{{Kind: "pr", URL: pr, State: cmp.Or(state, "unknown")}}
	}
	o.Tasks = append(o.Tasks, t)
	return true
}

// Read only the bounded set of visible tasks. Use saved bindings and observations,
// without importing links from text or refreshing any remote provider.
func (o *directionOverview) Deliveries(ctx context.Context,
	repositories func(context.Context, []string) (map[string][]repositorywire.TaskRepository, error),
	links func(context.Context, string) ([]assistantwire.TaskLinkRecord, error),
) error {
	ids := make([]string, len(o.Tasks))
	for i, t := range o.Tasks {
		ids[i] = t.ID
	}
	repos, err := repositories(ctx, ids)
	if err != nil {
		return err
	}
	for i := range o.Tasks {
		t := &o.Tasks[i]
		for _, r := range repos[t.ID] {
			t.Repositories = append(t.Repositories, cmp.Or(r.SourceSnapshot.Identity.Path, r.RepoID))
		}
		records, err := links(ctx, t.ID)
		if err != nil {
			return err
		}
		for _, r := range records {
			if r.URL != "" && len(t.Links) > 0 && t.Links[0].URL == r.URL {
				t.Links[0].Ref, t.Links[0].Role = textfmt.Clip(r.ExternalRef, 160), string(r.Role)
				if r.DeliveryState != "" {
					t.Links[0].State = string(r.DeliveryState)
				}
				continue
			}
			if len(t.Links) == maxDirectionLinks {
				t.MoreLinks = true
				break
			}
			t.Links = append(t.Links, directionLink{string(r.Kind), textfmt.Clip(r.ExternalRef, 160), r.URL, cmp.Or(string(r.DeliveryState), "unknown"), string(r.Role)})
		}
	}
	return nil
}

func (o *directionOverview) Result(ctx context.Context, sc *schedule.Component, loc *time.Location, private func(string) bool) (string, error) {
	tasks, runs, _, err := sc.PeekSchedule(ctx)
	if err != nil {
		return "", err
	}
	origins, now := schedule.OriginSessions(runs), time.Now()
	for _, t := range tasks {
		if !directionwake.FollowupFromLeader(t.SessionID, origins[t.ID], o.ID) || t.Done() || private(t.Space) || private(identity.SpaceAt(t.Cwd)) {
			continue
		}
		if t.Enabled && !t.NextRunActive(now, loc, false) {
			continue
		}
		if len(o.Routines) == maxDirectionRoutines {
			o.MoreRoutines = true
			break
		}
		row := directionRoutine{Name: textfmt.Clip(cmp.Or(t.Title, t.ID), 160), State: "paused", Schedule: schedule.RuleText(t, loc)}
		if t.Enabled {
			row.State = "active"
			row.NextRun = schedulebackoff.ClampNext(true, t.Next(now, loc), t.FailureBackoffUntil, now)
		}
		o.Routines = append(o.Routines, row)
	}
	raw, err := json.Marshal(o)
	return string(raw), err
}
