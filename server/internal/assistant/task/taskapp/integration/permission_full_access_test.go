package integration_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// A Claude Code launcher hosted by herdr whose hub-side entry for the computer lists permission modes without
// bypassPermissions: the owner's Start card offered only Ask/Accept edits and showed the task as one the computer's
// Agent "does not support Full access" for, though herdr starts Claude Code in bypassPermissions. Full access is
// confirmed and starts.
func TestHerdrClaudeWithListedModesStartsInFullAccess(t *testing.T) {
	hub := newPermTestHub(proto.Launcher{Name: "claude", DisplayName: "Claude Code"})
	hub.devices[1].Engine = proto.EngineHerdr
	hub.hello.Models.Launchers = map[string][]w.ConfiguredLauncher{"box": {{
		Launcher:  proto.Launcher{Name: "claude", PermissionModes: proto.PermissionModeSetOf(proto.ModeDefault, "acceptEdits", proto.ModePlan)},
		AgentType: "claude",
	}}}
	svc, _ := setupPermService(t, hub)
	planID := createPlanID(t, svc, []map[string]any{
		{"title": "Team directory", "prompt": "Fetch the team directory", "machine": "box", "cwd": "/code/app", "capability": "full"},
	})
	raw := permHTTP(t, svc, http.MethodPost, "/api/v1/task-plans/"+planID+"/permission-preview", map[string]any{}, "", http.StatusOK)
	var review w.PlanPermissionReview
	if err := json.Unmarshal(raw, &review); err != nil {
		t.Fatal(err)
	}
	p := review.Permissions[0]
	if review.ReadyCount != 1 || p.Reason != "" || p.Effective != proto.ModeBypass || p.Agent != "claude" || p.Host != proto.EngineHerdr {
		t.Fatalf("herdr Claude Code Full access review = %+v", review)
	}
	permHTTP(t, svc, http.MethodPost, "/api/v1/task-plans/"+planID+"/permission-start", map[string]any{"permissions": review.Permissions}, "", http.StatusOK)
	waitWorkspaceCond(t, "Full access start", func() bool { return len(hub.startedList()) == 1 })
	if got := hub.startedList()[0]["permission_mode"]; got != proto.ModeBypass {
		t.Fatalf("started in %v, want %s", got, proto.ModeBypass)
	}
}

// A task that names a capability its fixed computer cannot start is refused by task_plan itself, with the capabilities
// that computer's launcher takes, so no Start card reaches the owner with a task nobody can start in what was asked.
// Nothing is downgraded to make it fit.
func TestTaskPlanRefusesTaskItsComputerCannotStart(t *testing.T) {
	hub := newPermTestHub(proto.Launcher{Name: "claude", Agent: "claude"}, proto.Launcher{Name: "codex", Agent: "codex"})
	svc, _ := setupPermService(t, hub)
	tasks := []map[string]any{
		{"title": "Trip", "prompt": "Plan a trip", "machine": "box", "launcher": "claude", "permission": proto.ModeBypass, "workspace": "scratch"},
		{"title": "Journal", "prompt": "Write a journal", "machine": "box", "cwd": "/code/app", "launcher": "codex", "capability": "workspace"},
	}
	for _, task := range tasks {
		task["role"], task["done_when"] = "worker", []string{"Changes verified"}
	}
	out, err := runToolOn(t, svc, "server", "conv1", "task_plan", map[string]any{"tasks": tasks})
	if err == nil {
		t.Fatalf("task_plan accepted a task its computer cannot start: %s", out)
	}
	for _, want := range []string{"task 2: ", "codex on box", "default (capability=workspace)", "capability=full (bypassPermissions)"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("refusal %q lacks %q", err, want)
		}
	}
	body := permHTTP(t, svc, http.MethodGet, "/api/v1/task-plans", nil, "", http.StatusOK)
	var list struct {
		Plans []json.RawMessage `json:"plans"`
	}
	if err := json.Unmarshal(body, &list); err != nil || len(list.Plans) != 0 {
		t.Fatalf("a refused plan was saved for the owner's card: %v %s", err, body)
	}
	if len(hub.startedList()) != 0 {
		t.Fatal("a refused plan started a task")
	}
}
