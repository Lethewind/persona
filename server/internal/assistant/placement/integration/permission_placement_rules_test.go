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

// The Start card narrows a machine-free task to the computers whose launcher starts its mode within placement's own
// rules: it never widens them (a computer dedicated to other work stays out), it judges the mode before the task's
// workspace is prepared (a ~/ path or a scratch workspace), and when no computer it may go to starts the task, the
// row names the one placement would use and says the mode is unsupported there, which task_plan refuses.

// cardRow saves tasks as an open plan and returns its first row on the owner's Start card.
func cardRow(t *testing.T, svc interface {
	ServeHTTP(http.ResponseWriter, *http.Request)
}, st interface {
	CreateTaskPlan(context.Context, db.TaskPlanRow) error
}, id string, task map[string]any) assistantwire.TaskPermissionPreview {
	t.Helper()
	raw, err := json.Marshal([]map[string]any{task})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := st.CreateTaskPlan(context.Background(), db.TaskPlanRow{ID: id, Conversation: "main-sess", State: "open", Tasks: raw, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/task-plans/"+id+"/permission-preview", strings.NewReader(`{}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("permission preview = %d %s", rec.Code, rec.Body.String())
	}
	var review assistantwire.PlanPermissionReview
	if err := json.Unmarshal(rec.Body.Bytes(), &review); err != nil {
		t.Fatal(err)
	}
	return review.Permissions[0]
}

func fullAccessTask(cwd string) map[string]any {
	return map[string]any{"title": "Journal", "prompt": "Write a journal", "cwd": cwd, "role": "worker",
		"launcher": "codex", "capability": "full", "permission": proto.ModeBypass}
}

// A ~/ path and a scratch workspace resolve only on the computer the task lands on: the card still places the task
// where its launcher takes Full access (low-disk) rather than on healthy-disk, whose launcher does not.
func TestStartCardNarrowsBeforeTheWorkspaceResolves(t *testing.T) {
	for _, tc := range []struct {
		name string
		task map[string]any
	}{
		{"home path", fullAccessTask("~/repo")},
		{"scratch workspace", func() map[string]any {
			task := fullAccessTask("")
			delete(task, "cwd")
			task["workspace"] = "scratch"
			return task
		}()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, hub, _, st := newIntegrationService(t, map[string]any{"enabled": true})
			hub.mu.Lock()
			for i := range hub.devices {
				hub.devices[i].ScratchWorkspace = true
			}
			for _, id := range []string{"hub-box", "low-disk", "healthy-disk"} {
				hub.launchers[id] = []proto.Launcher{{Name: "codex", Agent: "codex", Source: "zshrc"}}
			}
			hub.launchers["healthy-disk"][0].PermissionModes = proto.PermissionModeSetOf(proto.ModeDefault)
			hub.mu.Unlock()
			p := cardRow(t, svc, st, "plan_ws_full", tc.task)
			if p.Machine != "low-disk" || p.Reason == "unsupported" {
				t.Fatalf("placed row = %+v, want it on low-disk, whose launcher takes Full access", p)
			}
		})
	}
}

// A computer dedicated to GPU work stays out of a task that asks for no GPU, though it is the only one whose launcher
// takes Full access: the row names a computer the task may go to and says the mode is unsupported there.
func TestStartCardKeepsDedicatedComputersOut(t *testing.T) {
	svc, hub, _, st := newIntegrationService(t, map[string]any{
		"enabled":  true,
		"machines": map[string]any{"low-disk": map[string]any{"dedicated_capabilities": []string{"gpu"}}},
	})
	hub.mu.Lock()
	for _, id := range []string{"hub-box", "low-disk", "healthy-disk"} {
		hub.launchers[id] = []proto.Launcher{{Name: "codex", Agent: "codex", Source: "zshrc"}}
	}
	hub.launchers["healthy-disk"][0].PermissionModes = proto.PermissionModeSetOf(proto.ModeDefault)
	hub.launchers["hub-box"][0].PermissionModes = proto.PermissionModeSetOf(proto.ModeDefault)
	hub.mu.Unlock()
	p := cardRow(t, svc, st, "plan_dedicated", fullAccessTask("/work/repo"))
	if p.Machine == "low-disk" || p.Machine == "" || p.Reason != "unsupported" {
		t.Fatalf("placed row = %+v, want an unsupported row on a computer other than the GPU-dedicated low-disk", p)
	}
}

// When no computer the task may go to starts it, an offline computer changes nothing: the row is unsupported on the
// computer placement would use, as without it. It used to lose its computer and read unverified, so task_plan let it
// through as a row nobody could start.
func TestStartCardNoComputerStartsWithAnOfflinePeer(t *testing.T) {
	for _, offline := range []bool{false, true} {
		t.Run(map[bool]string{false: "without an offline computer", true: "with an offline computer"}[offline], func(t *testing.T) {
			svc, hub, _, st := newIntegrationService(t, map[string]any{"enabled": true})
			hub.mu.Lock()
			if !offline {
				hub.devices = hub.devices[:3]
			}
			for _, id := range []string{"hub-box", "low-disk", "healthy-disk"} {
				hub.launchers[id] = []proto.Launcher{{Name: "codex", Agent: "codex", Source: "zshrc", PermissionModes: proto.PermissionModeSetOf(proto.ModeDefault)}}
			}
			hub.mu.Unlock()
			p := cardRow(t, svc, st, "plan_none_full", fullAccessTask("/work/repo"))
			if p.Reason != "unsupported" || p.Machine != "healthy-disk" {
				t.Fatalf("row = %+v, want unsupported on healthy-disk", p)
			}
		})
	}
}

// When the hub is the only computer a machine-free task may go to and it is short of disk for now, the hub is still
// one placement considered: the row says the mode is unsupported there, not unverified with no computer.
func TestStartCardJudgesTheHubWhenItIsTheOnlyComputer(t *testing.T) {
	svc, hub, devs, st := newIntegrationService(t, map[string]any{"enabled": true})
	hub.mu.Lock()
	for i := range hub.devices {
		if hub.devices[i].ID != "hub-box" {
			hub.devices[i].Online, hub.devices[i].Reachable = false, false
		}
	}
	hub.launchers["hub-box"] = []proto.Launcher{{Name: "codex", Agent: "codex", Source: "zshrc", PermissionModes: proto.PermissionModeSetOf(proto.ModeDefault)}}
	hub.mu.Unlock()
	devs.mu.Lock()
	devs.samples["hub-box"] = makeSample(0.5, 32, 31, 1, proto.DiskSpace{Mount: "/", Free: 100 * (1 << 20), Total: 500 * testGiB})
	devs.mu.Unlock()
	if p := cardRow(t, svc, st, "plan_hub_only", fullAccessTask("/work/repo")); p.Reason != "unsupported" || p.Machine != "hub-box" {
		t.Fatalf("row = %+v, want unsupported on hub-box", p)
	}
}
