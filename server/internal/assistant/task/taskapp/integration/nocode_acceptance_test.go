package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// nocodeHub is the read-only follow-up hub whose node also answers git.review for the Agents' directories (#36757):
// a directory in changes is a Git repository with those files changed, one in clean a repository without changes, and
// any other directory is outside Git. failGit makes every lookup fail, as an unreachable node does.
type nocodeHub struct {
	*readonlyFollowupHub
	mu      sync.Mutex
	changes map[string][]string
	clean   map[string]bool
	failGit bool
}

func (h *nocodeHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	if p.Method != "git.review" {
		return h.readonlyFollowupHub.DeviceCall(ctx, p)
	}
	var in proto.GitReviewRequest
	b, _ := json.Marshal(p.Params)
	_ = json.Unmarshal(b, &in)
	h.mu.Lock()
	defer h.mu.Unlock()
	rev := proto.GitReview{Root: in.Cwd, Scope: in.Scope}
	for _, file := range h.changes[in.Cwd] {
		rev.Files = append(rev.Files, proto.GitReviewFile{Path: file, Status: "modified", Added: 1})
	}
	switch {
	case h.failGit:
		return nil, errors.New("the node did not answer")
	case len(rev.Files) == 0 && !h.clean[in.Cwd]:
		return nil, &rpc.Error{Code: proto.CodeNotGit, Message: "not a Git repository"}
	}
	return json.Marshal(rev)
}

// nocodeCase is one supervised task with an explicit completion mode and no delivery PR, reviewed accepted.
type nocodeCase struct {
	name, mode, dir, note string
	goalGuard             bool
	doneWhen, changes     []string
	clean, failGit        bool
	bindReference, gone   bool
	refusal               string // "" when the review closes the task
}

func runNocodeCase(t *testing.T, tc nocodeCase) {
	t.Helper()
	ctx := t.Context()
	database, store := openTerminalTestDB(t)
	h := &nocodeHub{readonlyFollowupHub: &readonlyFollowupHub{
		cleanupTestHub: &cleanupTestHub{workspaceStartHub: newWorkspaceStartHub("/example/home", "/code/app")},
		items:          map[string][]proto.Item{"conv1": {{Role: "user", Kind: proto.KindText, Text: "Proceed"}}},
	}, changes: map[string][]string{tc.dir: tc.changes}, clean: map[string]bool{tc.dir: tc.clean}}
	h.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle,
		Cwd: "/home/server/.persona/assistant"})
	s := assistant.New(assistant.Options{Hub: h, Logf: func(string, ...any) {}, Store: func() assistant.Store { return store }})
	settings := map[string]any{"machine_id": "server", "main": "conv1"}
	if tc.goalGuard {
		settings["accept_goal_landing_check"] = true
	}
	requireCleanupHTTP(t, s, http.MethodPut, "/api/v1/assistant", settings)

	doneWhen := tc.doneWhen
	if len(doneWhen) == 0 {
		doneWhen = []string{"The standby service is removed", "Its data disk and cold backup are checked"}
	}
	out, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{{
		"title": "Retire the standby instance", "goal": "Remove the standby service and check its disk and backup",
		"role": "worker", "machine": "box", "cwd": tc.dir, "workspace": "none", "why": "box runs the standby service",
		"prompt": "Remove the standby service, then check its data disk and cold backup.", "done_when": doneWhen,
		"completion_mode": tc.mode,
	}}})
	planID := cleanupPlanID.FindString(out)
	if err != nil || planID == "" {
		t.Fatalf("task_plan: %s (%v)", out, err)
	}
	resumeHTTPJSON(t, s, http.MethodPost, taskPlansPath+planID+"/start", nil) // a writable plan waits for Start
	var todoID, sessionID string
	waitWorkspaceCond(t, "the task's Agent to start and link", func() bool {
		var resp struct {
			Todos []struct {
				ID     string `json:"id"`
				Agents []struct {
					SessionID string `json:"session_id"`
				} `json:"agents"`
			} `json:"todos"`
		}
		code, body := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/todos", nil)
		if code != http.StatusOK || json.Unmarshal(body, &resp) != nil {
			return false
		}
		for _, td := range resp.Todos {
			if len(td.Agents) == 1 && td.Agents[0].SessionID != "" {
				todoID, sessionID = td.ID, td.Agents[0].SessionID
				return true
			}
		}
		return false
	})
	h.resumeFakeHub.mu.Lock()
	var kept []proto.Session
	for _, c := range h.resumeFakeHub.sessions["box"] {
		if c.SessionID == sessionID {
			if tc.gone {
				continue
			}
			c.Status, c.State, c.Cwd, c.WorkspaceCwd = proto.StatusDone, proto.StateIdle, tc.dir, tc.dir
		}
		kept = append(kept, c)
	}
	h.resumeFakeHub.sessions["box"] = kept
	h.resumeFakeHub.mu.Unlock()
	h.mu.Lock()
	h.failGit = tc.failGit
	h.mu.Unlock()
	if tc.bindReference {
		if _, _, err := store.ImportTodoRepositoryLinkDetails(ctx, todoID, []repository.LinkInput{
			{URL: "https://github.com/o/r/pull/9", Role: repository.LinkRoleReference}}, "explicit"); err != nil {
			t.Fatal(err)
		}
	}

	checks := make([]map[string]any, 0, len(doneWhen))
	for _, c := range doneWhen {
		checks = append(checks, map[string]any{"criterion": c, "met": true, "evidence": "Checked on box: " + c})
	}
	note := tc.note
	if note == "" {
		note = "Checked every criterion on box"
	}
	out, err = runToolJSON(t, s, "conv1", "task_review", map[string]any{"todo_id": todoID, "verdict": "accepted",
		"note": note, "reason": "The standby service is gone and its disk and backup were checked", "checks": checks})
	row, getErr := database.GetTodo(ctx, todoID)
	if getErr != nil {
		t.Fatal(getErr)
	}
	if tc.refusal == "" {
		if err != nil || row.DoneAt == nil {
			t.Fatalf("a task with no code delivery was not accepted: %s (%v), done at %v", out, err, row.DoneAt)
		}
		return
	}
	if err == nil || !strings.Contains(err.Error(), tc.refusal) || row.DoneAt != nil {
		t.Fatalf("want the review refused with %q and the task open; got %s (%v), done at %v", tc.refusal, out, err, row.DoneAt)
	}
}

const needsPR = "requires a delivery PR"

// TestNoCodeTaskAcceptedWithoutPR: an operations task and an audit carry an explicit completion mode, but
// nothing about them is code: no repository, no PR, no code words, and their directories are outside Git or a
// repository without changes. Their supervisor accepts them directly (#36757), with the goal-landing guard on too.
func TestNoCodeTaskAcceptedWithoutPR(t *testing.T) {
	for _, tc := range []nocodeCase{
		{name: "operations task outside Git", mode: "landed", dir: "/srv/ops"},
		{name: "audit in a clean repository", mode: "verified", dir: "/code/app", clean: true},
		{name: "goal-landing guard on", mode: "landed", dir: "/srv/ops", goalGuard: true},
	} {
		t.Run(tc.name, func(t *testing.T) { runNocodeCase(t, tc) })
	}
}

// TestCodeTaskStillNeedsPR: any observed sign of code keeps the explicit mode's PR requirement exactly as before.
func TestCodeTaskStillNeedsPR(t *testing.T) {
	for _, tc := range []nocodeCase{
		{name: "changed working tree", mode: "landed", dir: "/code/app", changes: []string{"svc/main.go"}, refusal: needsPR},
		{name: "done_when asks for a merged PR", mode: "landed", dir: "/srv/ops",
			doneWhen: []string{"The fix PR is merged into main"}, refusal: needsPR},
		{name: "bound repository", mode: "verified", dir: "/srv/ops", bindReference: true, refusal: needsPR},
		{name: "goal-landing guard on", mode: "landed", dir: "/code/app", changes: []string{"svc/main.go"}, goalGuard: true,
			refusal: needsPR},
	} {
		t.Run(tc.name, func(t *testing.T) { runNocodeCase(t, tc) })
	}
}

// TestClaimedNoCodeStillNeedsPR: saying the task has no code waives nothing, and a fact that cannot be read counts as
// code.
func TestClaimedNoCodeStillNeedsPR(t *testing.T) {
	const claim = "This is a non-code operations task, so no PR is needed"
	for _, tc := range []nocodeCase{
		{name: "the supervisor's claim over a changed tree", mode: "landed", dir: "/code/app", changes: []string{"svc/main.go"},
			note: claim, refusal: needsPR},
		{name: "node lookup fails", mode: "landed", dir: "/srv/ops", failGit: true, note: claim, refusal: needsPR},
		{name: "Agent session gone", mode: "landed", dir: "/srv/ops", gone: true, note: claim, refusal: needsPR},
	} {
		t.Run(tc.name, func(t *testing.T) { runNocodeCase(t, tc) })
	}
}
