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

// ceilingWrapperPlan is a plan of one workspace-capped task on a herdr computer whose role "dev" runs a shell wrapper
// of Claude Code (nothing proves the agent it runs), asking for the default mode.
func ceilingWrapperPlan(t *testing.T) (*permTestHub, *assistant.Service, string) {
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
	return hub, svc, createPlanID(t, svc, []map[string]any{{"title": "Prices", "prompt": "Fix prices", "machine": "box",
		"cwd": "/code/app", "tier": "dev", "capability": "workspace", "permission": proto.ModeDefault}})
}

// ceilingStart posts a permission-start as the owner and returns its status, whatever it is.
func ceilingStart(svc *assistant.Service, planID string, body map[string]any) (int, string) {
	data, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/task-plans/"+planID+"/permission-start", bytes.NewReader(data))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Persona-Role", "full")
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

// The owner's confirmation never starts a workspace-capped task in Full access, even after the card's edit asks for
// it: the start is refused (at permission-start or at the launch check) and nothing starts. A mode under the ceiling
// that the owner confirms still starts in it.
func TestOwnerConfirmationKeepsTheWorkspaceCeiling(t *testing.T) {
	for _, tc := range []struct {
		name, mode string
		starts     bool
	}{
		{name: "full access", mode: proto.ModeBypass},
		{name: "accept edits", mode: "acceptEdits", starts: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hub, svc, planID := ceilingWrapperPlan(t)
			edits := []map[string]any{{"permission": tc.mode}}
			var review w.PlanPermissionReview
			raw := permHTTP(t, svc, http.MethodPost, "/api/v1/task-plans/"+planID+"/permission-preview", map[string]any{"tasks": edits}, "", http.StatusOK)
			if err := json.Unmarshal(raw, &review); err != nil {
				t.Fatal(err)
			}
			t.Logf("preview: %+v", review.Permissions[0])
			body := map[string]any{"tasks": edits, "permissions": review.Permissions, "confirm_unverified": []int{0}}
			code, out := ceilingStart(svc, planID, body)
			if tc.starts {
				if code != http.StatusOK {
					t.Fatalf("the owner's confirmation of %s under the ceiling was refused: %d %s", tc.mode, code, out)
				}
				waitWorkspaceCond(t, "confirmed start", func() bool { return len(hub.startedList()) == 1 })
				if got := hub.startedList()[0]; got["permission_mode"] != tc.mode {
					t.Fatalf("the confirmed start = %+v, want %s", got, tc.mode)
				}
				return
			}
			if code == http.StatusOK { // accepted for dispatch: the launch check must refuse it and record why
				waitWorkspaceCond(t, "refused start", func() bool {
					raw := permHTTP(t, svc, http.MethodGet, "/api/v1/todos", nil, "", http.StatusOK)
					var list struct {
						Todos []struct {
							StartError string `json:"start_error"`
						} `json:"todos"`
					}
					return json.Unmarshal(raw, &list) == nil && len(list.Todos) == 1 && list.Todos[0].StartError != ""
				})
			}
			if starts := hub.startedList(); len(starts) != 0 {
				t.Fatalf("a confirmation started a workspace-capped task in Full access: %d %s, starts %+v", code, out, starts)
			}
		})
	}
}
