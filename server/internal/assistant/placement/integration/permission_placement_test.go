package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// A task that names no computer but names a capability is placed by its Start card only on a computer whose launcher
// can start it. healthy-disk, which placement prefers, lists a Codex launcher without Full access; the card offers the
// task on low-disk in Full access rather than a task nobody can start, and does not lower the mode to fit.
func TestStartCardPlacesTaskOnlyWhereItsModeStarts(t *testing.T) {
	svc, hub, _, st := newIntegrationService(t, map[string]any{"enabled": true})
	hub.mu.Lock()
	for _, id := range []string{"hub-box", "low-disk", "healthy-disk"} {
		hub.launchers[id] = []proto.Launcher{{Name: "codex", Agent: "codex", Source: "zshrc"}}
	}
	hub.launchers["healthy-disk"][0].PermissionModes = proto.PermissionModeSetOf(proto.ModeDefault)
	hub.mu.Unlock()
	raw, err := json.Marshal([]map[string]any{{
		"title": "Journal", "prompt": "Write a journal", "cwd": "/work/repo", "role": "worker",
		"launcher": "codex", "capability": "full", "permission": proto.ModeBypass,
	}})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := st.CreateTaskPlan(context.Background(), db.TaskPlanRow{ID: "plan_place_full", Conversation: "main-sess", State: "open", Tasks: raw, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/task-plans/plan_place_full/permission-preview", strings.NewReader(`{}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("permission preview = %d %s", rec.Code, rec.Body.String())
	}
	var review assistantwire.PlanPermissionReview
	if err := json.Unmarshal(rec.Body.Bytes(), &review); err != nil {
		t.Fatal(err)
	}
	if p := review.Permissions[0]; p.Machine != "low-disk" || p.Reason != "" || p.Effective != proto.ModeBypass {
		t.Fatalf("placed review = %+v, want Full access on low-disk, the computer whose launcher takes it", p)
	}
}
