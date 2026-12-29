//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestTaskPlanSaysDuplicatesForTodoPRURL(t *testing.T) {
	s, _ := newQuietService(t)
	ctx := context.Background()
	todo, err := s.createTodo(ctx, "Repair upload parser", "Improve parsing.", "", "")
	requireSupervisionOK(t, err)
	s.todos.mu.Lock()
	s.todos.todos[todo.ID].PRURL = "https://github.com/example/project/pull/1234"
	s.todos.mu.Unlock()
	raw, _ := json.Marshal(map[string]any{"tasks": []map[string]any{{
		"title": "Coordinate release", "prompt": "Follow up on #1234", "machine": "box", "cwd": "/code/app",
		"readonly": true, "why": "The repository is on this computer.", "permission": "plan",
	}}})
	res, err := s.toolTaskPlan(ctx, "conv1", raw)
	requireSupervisionOK(t, err)
	failSupervisionIf(t, !strings.Contains(res, "Possible duplicates") || !strings.Contains(res, todo.ID) || !strings.Contains(res, "#1234"), "missing PR-linked to-do duplicate warning: %s", res)
	waitFor(t, "the new task", func() bool { return todoCount(s) == 2 })
}

// agent_start names work like it on the same computer from another conversation, with the ids agent_send needs and
// who supervises it, and still starts; another computer's work, or a to-do it says it is distinct from, is no
// duplicate (#30249).
func TestAgentStartHintsOtherConversationsWork(t *testing.T) {
	for name, c := range map[string]struct {
		machine        string
		distinct, want bool
	}{"same computer": {"box", false, true}, "another computer": {"mac", false, false}, "distinct": {"box", true, false}} {
		t.Run(name, func(t *testing.T) {
			s, f := newQuietService(t)
			setSettings(t, s, func(v *Settings) { v.Leaders = []string{"lead1"} })
			f.mu.Lock()
			f.sessions["mac"] = nil
			f.mu.Unlock()
			todo, err := s.createTodo(context.Background(), "Sign in to the example site", "notes", "conv1", "")
			requireSupervisionOK(t, err)
			requireSupervisionOK(t, s.linkTodoAgent(context.Background(), todo.ID, "box", "main0001", todo.Title, "/code/app", "claude"))
			f.setSessions("box", proto.Session{SessionID: "main0001", Cwd: "/code/app", Status: proto.StatusWorking, State: proto.StateWorking})
			args := map[string]any{"machine": c.machine, "cwd": "/code/app", "prompt": "Sign in to the example site with the saved profile"}
			if c.distinct {
				args["distinct_from"] = []map[string]string{{"todo_id": todo.ID, "reason": "another account"}}
			}
			res, err := runJSON(t, s, "lead1", "agent_start", args)
			failSupervisionIf(t, err != nil || !strings.HasPrefix(res, "Started on "), "the start: %q, %v", res, err)
			hinted := strings.Contains(res, "Possible duplicates on this computer") && strings.Contains(res, "to-do "+todo.ID) &&
				strings.Contains(res, "supervised by the main conversation (conv1): agent_send machine=box session_id=main0001")
			if hinted != c.want || !c.want && strings.Contains(res, "Possible duplicates") {
				t.Fatalf("hint %v, want %v: %s", hinted, c.want, res)
			}
		})
	}
}
