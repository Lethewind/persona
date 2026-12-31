package integration_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestPlanStartPrefersConfirmedOverlapAfterCoveredReadonlyCandidate(t *testing.T) {
	for _, tc := range []struct {
		name        string
		explicit    bool
		sameRequest bool
	}{
		{name: "explicit reference", explicit: true},
		{name: "same request", sameRequest: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, h := newReadonlyFollowupService(t)
			const title = "Repair queue delivery"
			bID, bSession := startWritableOverlapSeed(t, s, h)
			messageID := "msg-before-plan"
			h.setConvItems("conv1", proto.Item{ID: messageID, Role: "user", Kind: proto.KindText, Text: "Investigate queue delivery", TS: time.Now().UTC()})
			aID, _ := startReadonlyAudit(t, s, h, title, false)
			if !tc.sameRequest {
				text := "Implement queue delivery separately"
				if tc.explicit {
					text += " Follow up " + aID
				}
				h.setConvItems("conv1", proto.Item{ID: "msg-plan-request", Role: "user", Kind: proto.KindText, Text: text, TS: time.Now().UTC()})
			}
			out, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{{
				"title": title, "goal": "Implement queue delivery", "role": "worker",
				"machine": "box", "cwd": "/code/app", "workspace": "none",
				"permission": "bypassPermissions", "readonly": false, "owner_step": "irreversible",
				"why": "Separate implementation from the read-only investigation", "prompt": inventoryCleanupPrompt,
				"done_when":     []string{"Queue delivery fixed and verified"},
				"distinct_from": []map[string]string{{"todo_id": aID, "reason": "Separate implementation from the read-only investigation"}},
			}}})
			if err != nil {
				t.Fatalf("task_plan: %v (%s)", err, out)
			}
			planID := cleanupPlanID.FindString(out)
			if planID == "" {
				t.Fatalf("no plan id in %s", out)
			}
			if code, body := resumeHTTPJSON(t, s, http.MethodPatch, "/api/v1/todos/"+bID, map[string]any{"title": title}); code != http.StatusOK {
				t.Fatalf("rename B = %d %s", code, body)
			}

			setOverlapSeedWorking(h, bSession)

			code, body := resumeHTTPJSON(t, s, http.MethodPost, taskPlansPath+planID+"/start", map[string]any{})
			if code != http.StatusOK {
				t.Fatalf("Start = %d %s, want confirmed B auto-coverage", code, body)
			}
			var started struct {
				Plan *assistant.TaskPlan `json:"plan"`
			}
			if err := json.Unmarshal(body, &started); err != nil || started.Plan == nil || len(started.Plan.Tasks) != 1 {
				t.Fatalf("decode Start: %v %s", err, body)
			}
			task := started.Plan.Tasks[0]
			if !task.Skipped || task.CoveredBy == nil || task.CoveredBy.TodoID.String() != bID || !task.CoveredBy.Auto {
				t.Fatalf("coverage = %+v, want automatic B %s (A %s)", task.CoveredBy, bID, aID)
			}
			if started.Plan.State != "dismissed" || started.Plan.Resolution != "covered" {
				t.Fatalf("plan = %s/%s, want dismissed/covered", started.Plan.State, started.Plan.Resolution)
			}
			if !strings.Contains(string(body), bID) {
				t.Fatalf("Start response omitted covering B: %s", body)
			}
		})
	}
}

func startWritableOverlapSeed(t *testing.T, s *assistant.Service, h *readonlyFollowupHub) (todoID, sessionID string) {
	t.Helper()
	const title = "Prepare release checklist"
	out, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{{
		"title": title, "goal": title, "role": "worker", "machine": "box", "cwd": "/code/app",
		"workspace": "none", "permission": "bypassPermissions", "readonly": false, "owner_step": "irreversible",
		"why": "Prepare the next release checklist", "prompt": "List the release artifacts and verify their versions.",
		"done_when": []string{title + " completed"},
	}}})
	if err != nil {
		t.Fatalf("seed task_plan: %v (%s)", err, out)
	}
	planID := cleanupPlanID.FindString(out)
	code, body := resumeHTTPJSON(t, s, http.MethodPost, taskPlansPath+planID+"/start", map[string]any{})
	if code != http.StatusOK {
		t.Fatalf("seed Start = %d %s", code, body)
	}
	waitWorkspaceCond(t, "seed Agent linked", func() bool {
		code, body := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/todos", nil)
		if code != http.StatusOK {
			return false
		}
		var resp struct {
			Todos []struct {
				ID     string `json:"id"`
				Title  string `json:"title"`
				Agents []struct {
					SessionID string `json:"session_id"`
				} `json:"agents"`
			} `json:"todos"`
		}
		if json.Unmarshal(body, &resp) != nil {
			return false
		}
		for _, td := range resp.Todos {
			if td.Title == title && len(td.Agents) == 1 && td.Agents[0].SessionID != "" {
				todoID, sessionID = td.ID, td.Agents[0].SessionID
				return true
			}
		}
		return false
	})
	return todoID, sessionID
}

func setOverlapSeedWorking(h *readonlyFollowupHub, sessionID string) {
	h.resumeFakeHub.mu.Lock()
	defer h.resumeFakeHub.mu.Unlock()
	for i := range h.resumeFakeHub.sessions["box"] {
		if h.resumeFakeHub.sessions["box"][i].SessionID == sessionID {
			h.resumeFakeHub.sessions["box"][i].Status = proto.StatusWorking
			h.resumeFakeHub.sessions["box"][i].State = proto.StateWorking
		}
	}
}

func TestPlanStartUncoveredSuspectedCandidateReplacesCoveredPrimary(t *testing.T) {
	s, h := newReadonlyFollowupService(t)
	const title = "Repair queue delivery"
	bID, bSession := startWritableOverlapSeed(t, s, h)
	aID, _ := startReadonlyAudit(t, s, h, title, false)
	h.setConvItems("conv1", proto.Item{ID: "msg-plan-request", Role: "user", Kind: proto.KindText,
		Text: "Implement queue delivery separately from " + aID, TS: time.Now().UTC()})
	out, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{{
		"title": title, "goal": "Implement queue delivery", "role": "worker",
		"machine": "box", "cwd": "/code/app", "workspace": "none",
		"permission": "bypassPermissions", "readonly": false, "owner_step": "irreversible",
		"why": "Separate implementation from the read-only investigation", "prompt": inventoryCleanupPrompt,
		"done_when":     []string{"Queue delivery fixed and verified"},
		"distinct_from": []map[string]string{{"todo_id": aID, "reason": "Separate implementation from the read-only investigation"}},
	}}})
	if err != nil {
		t.Fatalf("task_plan: %v (%s)", err, out)
	}
	planID := cleanupPlanID.FindString(out)
	if planID == "" {
		t.Fatalf("no plan id in %s", out)
	}
	if code, body := resumeHTTPJSON(t, s, http.MethodPatch, "/api/v1/todos/"+bID, map[string]any{"title": title}); code != http.StatusOK {
		t.Fatalf("rename B = %d %s", code, body)
	}
	// B remains active but outside the plan's cwd, so it is an uncovered suspected overlap rather than
	// a confirmed same-scope match.
	h.resumeFakeHub.mu.Lock()
	for i := range h.resumeFakeHub.sessions["box"] {
		if h.resumeFakeHub.sessions["box"][i].SessionID == bSession {
			h.resumeFakeHub.sessions["box"][i].Status = proto.StatusWorking
			h.resumeFakeHub.sessions["box"][i].State = proto.StateWorking
			h.resumeFakeHub.sessions["box"][i].Cwd = "/code/other-scope"
		}
	}
	h.resumeFakeHub.mu.Unlock()
	if code, body := resumeHTTPJSON(t, s, http.MethodPut, "/api/v1/todos/"+bID+"/agents/box/"+bSession, map[string]any{
		"title": title, "cwd": "/code/other-scope", "tool": "claude",
	}); code != http.StatusOK {
		t.Fatalf("move B to other scope = %d %s", code, body)
	}

	code, body := resumeHTTPJSON(t, s, http.MethodPost, taskPlansPath+planID+"/start", map[string]any{})
	if code != http.StatusConflict {
		t.Fatalf("plain Start = %d %s, want 409 for uncovered B", code, body)
	}
	var conflict struct {
		Conflicts []assistantwire.PlanTaskOverlap `json:"conflicts"`
	}
	if err := json.Unmarshal(body, &conflict); err != nil || len(conflict.Conflicts) != 1 {
		t.Fatalf("decode conflict: %v %s", err, body)
	}
	if got := conflict.Conflicts[0].TodoID.String(); got != bID {
		t.Fatalf("primary conflict = %s, want uncovered B %s (covered A %s must not mask it)", got, bID, aID)
	}

	code, body = resumeHTTPJSON(t, s, http.MethodPost, taskPlansPath+planID+"/start",
		map[string]any{"allow_overlap_indices": []int{0}})
	if code != http.StatusOK {
		t.Fatalf("owner override Start = %d %s", code, body)
	}
	var started struct{ Plan *assistant.TaskPlan }
	if err := json.Unmarshal(body, &started); err != nil || started.Plan == nil || len(started.Plan.Tasks) != 1 {
		t.Fatalf("decode owner Start: %v %s", err, body)
	}
	seen := map[string]bool{}
	for _, distinct := range started.Plan.Tasks[0].DistinctFrom {
		seen[distinct.TodoID] = true
	}
	if !seen[aID] || !seen[bID] {
		t.Fatalf("owner override retained only %v, want both A %s and B %s", seen, aID, bID)
	}
}
