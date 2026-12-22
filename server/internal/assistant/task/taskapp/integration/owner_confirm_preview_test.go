package integration_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/models"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// wrapperPlan is a plan of one task on a herdr computer whose role "dev" runs a shell wrapper of Claude Code (nothing
// proves the agent it runs), with the task's own fields over the defaults.
// wrapperPlan plans one task on a shell wrapper of Claude Code. earlier, when set, is the mode the task is then saved
// in as an earlier hub saved it (savedEarlier): task_plan now refuses a task its card would show as unsupported, so
// such a row reaches a card only from before.
func wrapperPlan(t *testing.T, task map[string]any, earlier string) (*permTestHub, *assistant.Service, string) {
	t.Helper()
	hub := newPermTestHub(proto.Launcher{Name: "cc-wrap", Source: "zshrc"})
	hub.devices[1].Engine = proto.EngineHerdr
	svc, database := setupPermService(t, hub)
	profile := models.ModelProfiles{Profiles: []models.ModelProfile{{
		ID: "work", Name: "Work", DefaultRole: "dev", Tiers: map[string]models.ModelTier{"dev": {Launcher: "cc-wrap"}},
	}}}
	if err := database.PutSetting(t.Context(), models.ModelProfilesKey, profile); err != nil {
		t.Fatal(err)
	}
	if err := database.PutSetting(t.Context(), models.ModelProfileStateKey, models.ModelProfileState{Active: "work"}); err != nil {
		t.Fatal(err)
	}
	row := map[string]any{"title": "Prices", "prompt": "Fix prices", "machine": "box", "cwd": "/code/app", "tier": "dev", "permission": proto.ModeBypass}
	for k, v := range task {
		row[k] = v
	}
	id := createPlanID(t, svc, []map[string]any{row})
	if earlier != "" {
		id = savedEarlier(t, database, id, 0, earlier)
	}
	return hub, svc, id
}

func previewRow(t *testing.T, svc *assistant.Service, planID string, body map[string]any) (w.PlanPermissionReview, w.TaskPermissionPreview) {
	t.Helper()
	var review w.PlanPermissionReview
	raw := permHTTP(t, svc, http.MethodPost, "/api/v1/task-plans/"+planID+"/permission-preview", body, "", http.StatusOK)
	if err := json.Unmarshal(raw, &review); err != nil {
		t.Fatal(err)
	}
	return review, review.Permissions[0]
}

// A plan task whose role's launcher is a shell wrapper of Claude Code (nothing proves the agent it runs) previews as
// unverified. The owner may confirm it at the permission the plan itself asks for, without editing the task first:
// the preview names that permission as requested and offers the confirmation, and the confirmed start runs in it.
func TestUnverifiedWrapperRowIsOwnerConfirmableAtThePlansPermission(t *testing.T) {
	hub, svc, planID := wrapperPlan(t, nil, "")
	review, p := previewRow(t, svc, planID, map[string]any{})
	if p.Reason != "unverified" || p.Requested != proto.ModeBypass || !p.OwnerConfirmable ||
		p.Agent != "claude" || p.Launcher != "cc-wrap" || p.RoleLabel != "dev" {
		t.Fatalf("the wrapper's row is not offered for the owner's confirmation at the plan's permission: %+v", p)
	}
	permHTTP(t, svc, http.MethodPost, "/api/v1/task-plans/"+planID+"/permission-start", map[string]any{
		"permissions": review.Permissions, "confirm_unverified": []int{0},
	}, "", http.StatusOK)
	waitWorkspaceCond(t, "confirmed start", func() bool { return len(hub.startedList()) == 1 })
	if got := hub.startedList()[0]; got["permission_mode"] != proto.ModeBypass || got["launcher"] != "cc-wrap" {
		t.Fatalf("the confirmed start = %+v", got)
	}
}

// A task capped at workspace never reaches Full access through the owner's confirmation, whether the plan or an edit
// on the card asks for it: its unverified row reads unsupported, as a verified row over the ceiling does, offers no
// confirmation, and a confirmation sent anyway starts nothing.
func TestUnverifiedWrapperRowKeepsTheWorkspaceCeiling(t *testing.T) {
	for _, tc := range []struct {
		name    string
		task    map[string]any
		earlier string
		edits   []map[string]any
	}{
		{name: "plan", task: map[string]any{"capability": "workspace", "permission": proto.ModeDefault}, earlier: proto.ModeBypass},
		{name: "edit", task: map[string]any{"capability": "workspace", "permission": proto.ModeDefault},
			edits: []map[string]any{{"permission": proto.ModeBypass}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hub, svc, planID := wrapperPlan(t, tc.task, tc.earlier)
			body := map[string]any{}
			if tc.edits != nil {
				body["tasks"] = tc.edits
			}
			review, p := previewRow(t, svc, planID, body)
			t.Logf("preview: %+v", p)
			if p.Reason != "unsupported" || p.OwnerConfirmable || p.Requested != proto.ModeBypass || p.UnverifiedCause != "" {
				t.Errorf("a workspace-capped wrapper row asking for Full access = %+v, want unsupported and not confirmable", p)
			}
			body["permissions"], body["confirm_unverified"] = review.Permissions, []int{0}
			code, raw := permStatus(svc, "/api/v1/task-plans/"+planID+"/permission-start", body)
			if code == http.StatusOK || len(hub.startedList()) > 0 {
				t.Fatalf("a confirmation started a workspace-capped task: %d %s, starts %+v", code, raw, hub.startedList())
			}
		})
	}
}

// task_plan itself refuses the plan that asks a workspace-capped wrapper task for Full access: its card could only show
// it as unsupported.
func TestTaskPlanRefusesAWrapperTaskOverItsWorkspaceCeiling(t *testing.T) {
	hub := newPermTestHub(proto.Launcher{Name: "cc-wrap", Source: "zshrc"})
	hub.devices[1].Engine = proto.EngineHerdr
	svc, _ := setupPermService(t, hub)
	out, err := runToolOn(t, svc, "server", "conv1", "task_plan", map[string]any{"tasks": []map[string]any{{
		"title": "Prices", "prompt": "Fix prices", "machine": "box", "cwd": "/code/app", "launcher": "cc-wrap",
		"permission": proto.ModeBypass, "capability": "workspace", "role": "worker", "done_when": []string{"Done"},
	}}})
	refusedPlan(t, svc, hub, err, out, "task 1: cc-wrap on box", "bypassPermissions (capability=workspace)")
}

// permStatus posts body as the owner and returns the status and body, whatever they are.
func permStatus(svc *assistant.Service, path string, body map[string]any) (int, string) {
	data, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(data))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Persona-Role", "full")
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}
