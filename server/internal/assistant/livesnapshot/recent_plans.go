package livesnapshot

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// RecentPlanActionWindow bounds how long a recently started or dismissed plan stays
// visible in the live snapshot so back-to-back assistant turns immediately observe
// owner Start/Dismiss actions.
const RecentPlanActionWindow = 15 * time.Minute

// PlanTaskView is the minimal per-task projection needed to build pending and recent plan rows.
type PlanTaskView struct {
	title         string
	supervisor    string
	agyMode       string
	ownerStarted  bool
	skipped       bool
	todoID        string
	queued        bool
	errText       string
	startInFlight bool
	failedStart   bool
	done          bool
	hasAgent      bool
}

// NewPlanTaskView constructs an immutable PlanTaskView.
func NewPlanTaskView(title, supervisor, agyMode string, ownerStarted, skipped bool, todoID string, queued bool, errText string, startInFlight, failedStart, done, hasAgent bool) PlanTaskView {
	return PlanTaskView{
		title: title, supervisor: supervisor, agyMode: agyMode, ownerStarted: ownerStarted,
		skipped: skipped, todoID: todoID, queued: queued, errText: errText,
		startInFlight: startInFlight, failedStart: failedStart, done: done, hasAgent: hasAgent,
	}
}

// PlanView is the minimal plan projection needed to build snapshot rows.
type PlanView struct {
	id         string
	state      string
	resolution string
	createdAt  time.Time
	updatedAt  time.Time
	tasks      []PlanTaskView
}

// NewPlanView constructs an immutable PlanView.
func NewPlanView(id, state, resolution string, createdAt, updatedAt time.Time, tasks []PlanTaskView) PlanView {
	return PlanView{id: id, state: state, resolution: resolution, createdAt: createdAt, updatedAt: updatedAt, tasks: tasks}
}

// PlanRow builds a pending SnapshotPlan row keeping all supervisors for privacy filtering.
func PlanRow(p PlanView, loc *time.Location) prompts.SnapshotPlan {
	sp := prompts.SnapshotPlan{ID: p.id, At: p.createdAt.In(loc), Tasks: len(p.tasks)}
	for _, t := range p.tasks {
		if t.supervisor != "" {
			sp.Supervisors = append(sp.Supervisors, t.supervisor)
		}
		if len(sp.Titles) < 3 {
			title := textfmt.Clip(textfmt.OneLine(t.title), 30)
			if t.agyMode != "" {
				title += " [agy:" + t.agyMode + "]"
			}
			sp.Titles = append(sp.Titles, title)
		}
	}
	return sp
}

// BuildOpenPlans filters pending plan views against hidden private supervisors and caps the rendered list at 5.
func BuildOpenPlans(plans []PlanView, loc *time.Location, hidden map[string]bool) ([]prompts.SnapshotPlan, int) {
	var out []prompts.SnapshotPlan
	for _, p := range plans {
		row := PlanRow(p, loc)
		if len(hidden) > 0 && slices.ContainsFunc(row.Supervisors, func(id string) bool { return hidden[id] }) {
			continue
		}
		out = append(out, row)
	}
	total := len(out)
	if len(out) > 5 {
		out = out[:5]
	}
	return out, total
}

// BuildRecentPlans selects plans started or dismissed within RecentPlanActionWindow,
// newest first (at most five), filtering out hidden private supervisors.
func BuildRecentPlans(plans []PlanView, now time.Time, loc *time.Location, hidden map[string]bool) []prompts.SnapshotRecentPlan {
	var recent []PlanView
	for _, p := range plans {
		if p.state != "started" && p.state != "dismissed" {
			continue
		}
		if p.updatedAt.IsZero() || now.Sub(p.updatedAt) > RecentPlanActionWindow {
			continue
		}
		recent = append(recent, p)
	}
	if len(recent) == 0 {
		return nil
	}
	slices.SortFunc(recent, func(a, b PlanView) int {
		if c := b.updatedAt.Compare(a.updatedAt); c != 0 {
			return c
		}
		return cmp.Compare(b.id, a.id)
	})
	out := make([]prompts.SnapshotRecentPlan, 0, min(len(recent), 5))
	for _, p := range recent {
		row := recentPlanRow(p, loc)
		if len(hidden) > 0 && slices.ContainsFunc(row.Supervisors, func(id string) bool { return hidden[id] }) {
			continue
		}
		out = append(out, row)
		if len(out) >= 5 {
			break
		}
	}
	return out
}

func recentPlanRow(p PlanView, loc *time.Location) prompts.SnapshotRecentPlan {
	row := prompts.SnapshotRecentPlan{
		ID:         p.id,
		State:      p.state,
		Resolution: p.resolution,
		At:         p.updatedAt.In(loc),
		Tasks:      len(p.tasks),
	}
	for _, t := range p.tasks {
		if t.supervisor != "" {
			row.Supervisors = append(row.Supervisors, t.supervisor)
		}
		if t.ownerStarted {
			row.OwnerAction = true
		}
		if len(row.Titles) < 3 {
			title := textfmt.Clip(textfmt.OneLine(t.title), 30)
			if t.agyMode != "" {
				title += " [agy:" + t.agyMode + "]"
			}
			row.Titles = append(row.Titles, title)
		}
		if !t.skipped && t.todoID != "" {
			row.TodoIDs = append(row.TodoIDs, t.todoID)
		}
	}
	if p.state == "started" {
		row.LaunchState = PlanLaunchState(p.tasks)
	}
	return row
}

// PlanLaunchState aggregates the brief launch state of a started plan's tasks.
func PlanLaunchState(tasks []PlanTaskView) string {
	var hasStarting, hasFailed, hasWorking, hasQueued, hasDone bool
	for _, t := range tasks {
		if t.skipped {
			continue
		}
		switch {
		case t.todoID != "" && t.startInFlight:
			hasStarting = true
		case t.queued:
			hasQueued = true
		case t.errText != "" || t.failedStart:
			hasFailed = true
		case t.todoID == "":
		case t.done:
			hasDone = true
		case t.hasAgent:
			hasWorking = true
		default:
			hasStarting = true
		}
	}
	switch {
	case hasStarting:
		return "starting"
	case hasFailed:
		return "failed"
	case hasWorking:
		return "working"
	case hasQueued:
		return "queued"
	case hasDone:
		return "done"
	default:
		return ""
	}
}

// RankedTask is a sortable snapshot task entry.
type RankedTask struct {
	task         prompts.SnapshotTask
	rank         int
	open         bool
	due          time.Time
	highPriority bool
}

// NewRankedTask constructs a sortable RankedTask.
func NewRankedTask(task prompts.SnapshotTask, rank int, open bool, due time.Time, highPriority bool) RankedTask {
	return RankedTask{task: task, rank: rank, open: open, due: due, highPriority: highPriority}
}

// SortTasks orders snapshot tasks by open > active/started > imminent due > high priority > rank.
func SortTasks(all []RankedTask) []prompts.SnapshotTask {
	slices.SortStableFunc(all, func(a, b RankedTask) int {
		if a.open != b.open {
			if a.open {
				return -1
			}
			return 1
		}
		if a.task.Unstarted != b.task.Unstarted {
			if !a.task.Unstarted {
				return -1
			}
			return 1
		}
		if !a.due.Equal(b.due) {
			if !a.due.IsZero() && (b.due.IsZero() || a.due.Before(b.due)) {
				return -1
			}
			return 1
		}
		if a.highPriority != b.highPriority {
			if a.highPriority {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.rank, b.rank)
	})
	out := make([]prompts.SnapshotTask, len(all))
	for i, r := range all {
		out[i] = r.task
	}
	return out
}

// ApplyReported attaches a progress report to task, dropping an older agent plan if superseded.
func ApplyReported(task *prompts.SnapshotTask, kind string, step, steps int, text string, at time.Time, lead proto.Session, loc *time.Location) {
	task.Reported = &prompts.SnapshotReport{Kind: kind, Step: step, Steps: steps, Text: textfmt.Clip(textfmt.OneLine(text), 160), At: at.In(loc)}
	if lead.Plan != nil && at.After(lead.Plan.At) {
		task.Plan = nil
	}
}

// TaskStatus resolves the top-level snapshot state of a todo from its lifecycle flags and agents.
func TaskStatus(failedStart, done, cancelled bool, reviewState, timedOutState string, agents []proto.Session, now time.Time) string {
	switch {
	case failedStart:
		return "failed"
	case done && cancelled:
		return "cancelled"
	case done:
		return "done"
	case reviewState == timedOutState:
		return timedOutState
	default:
		return AgentState(agents, now)
	}
}

// ShowProgressReport reports whether a task's progress line should be rendered alongside or in place of its last reply.
func ShowProgressReport(st, reviewState, reviewUserCheck, taskStateSeenOpen, kind, upReportProgress, lastText string, reportAt, leadUpdatedAt time.Time, doneAt *time.Time) bool {
	resultReady := st == "done" || st == "auto_done" || st == "awaiting_review" || st == taskStateSeenOpen ||
		(reviewState == reviewUserCheck && (st == "owner_wait" || st == "followup"))
	resultAt := leadUpdatedAt
	if doneAt != nil && doneAt.After(resultAt) {
		resultAt = *doneAt
	}
	progressNewer := !reportAt.IsZero() && !resultAt.IsZero() && reportAt.After(resultAt)
	return kind != upReportProgress || lastText == "" || !resultReady || progressNewer
}

// TrackInFlight increments counter[id].
func TrackInFlight(counter *map[string]int, id string) {
	if *counter == nil {
		*counter = map[string]int{}
	}
	(*counter)[id]++
}

// ReleaseInFlight decrements counter[id] and deletes the entry when it reaches zero.
func ReleaseInFlight(counter map[string]int, id string) {
	if counter[id] <= 1 {
		delete(counter, id)
	} else {
		counter[id]--
	}
}

// PartOfParent returns the normalized parent todo ID for snapshot rollup, or "" when invalid.
func PartOfParent(id, partOf string, isAsk, isOutside bool) string {
	parent := strings.TrimSpace(partOf)
	if parent == id || isAsk || isOutside {
		return ""
	}
	return parent
}

// TodoOwner builds the SnapshotOwner attribution for a todo row.
func TodoOwner(origin, conversationID, supervisor string, undispatchedWait bool) prompts.SnapshotOwner {
	o := prompts.SnapshotOwner{Origin: origin, Supervisor: supervisor}
	if o.Origin == "" && undispatchedWait {
		o.Origin = conversationID
	}
	return o
}

// DeliveryAwaitsReview reports whether an open non-concern task with a live delivery awaits review.
func DeliveryAwaitsReview(done, isConcern, deliveryLive bool, state string) bool {
	if done || isConcern || !deliveryLive {
		return false
	}
	return state == "followup" || state == "unread" || state == "not_started"
}

// SnapshotOpenTodoRow formats a single open-todo roster entry.
func SnapshotOpenTodoRow(id, title, link string, owner prompts.SnapshotOwner, failed bool) prompts.SnapshotOpenTodo {
	return prompts.SnapshotOpenTodo{ID: id, Title: textfmt.Clip(textfmt.OneLine(title), 40), Link: link, Owner: owner, Failed: failed}
}
