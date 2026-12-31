package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

// legacyFindingsStore adds Done handling to dispositionTestStore so todo_complete
// and PATCH /api/v1/todos/{id} persist closure without Postgres.
type legacyFindingsStore struct {
	*dispositionTestStore
}

func (s *legacyFindingsStore) AutoSeeTodo(_ context.Context, id string, _ time.Time, _ *time.Time, at time.Time) (*db.TodoRow, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.todos[id]
	if !ok {
		return nil, false, nil
	}
	cur.SeenAt = &at
	s.todos[id] = cur
	cp := cur
	return &cp, true, nil
}

func (s *legacyFindingsStore) EditTodo(ctx context.Context, id string, e db.TodoEdit, updatedAt time.Time) (*db.TodoRow, error) {
	row, err := s.dispositionTestStore.EditTodo(ctx, id, e, updatedAt)
	if err != nil {
		return nil, err
	}
	if e.Done != nil {
		s.mu.Lock()
		cur := s.todos[id]
		if *e.Done {
			at := updatedAt
			cur.DoneAt = &at
			cur.DoneBy = ""
		} else {
			cur.DoneAt = nil
			cur.DoneBy = ""
		}
		s.todos[id] = cur
		cp := cur
		s.mu.Unlock()
		return &cp, nil
	}
	return row, nil
}

func (s *legacyFindingsStore) DeleteTodo(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.todos[id]; !ok {
		return db.ErrTodoNotFound
	}
	delete(s.todos, id)
	delete(s.sups, id)
	return nil
}

type legacyFindingsDevices struct {
	*devices.Devices
	hub *readonlyFollowupHub
}

func (d *legacyFindingsDevices) Has(id string) bool         { return id == "box" || id == "server" }
func (d *legacyFindingsDevices) Canonical(id string) string { return id }
func (d *legacyFindingsDevices) Summary(id string) (devices.Summary, bool) {
	if !d.Has(id) {
		return devices.Summary{}, false
	}
	return devices.Summary{ID: id, Name: id, Online: true, Reachable: true}, true
}
func (d *legacyFindingsDevices) List() []devices.Summary {
	return []devices.Summary{
		{ID: "server", Name: "Server", Online: true, Reachable: true},
		{ID: "box", Name: "Box", Online: true, Reachable: true},
	}
}
func (d *legacyFindingsDevices) ConnectedNodeIDs() []string { return []string{"server", "box"} }
func (d *legacyFindingsDevices) Shown(id string) (devices.Shown, bool) {
	return devices.Shown{Listed: d.Has(id)}, d.Has(id)
}
func (d *legacyFindingsDevices) Session(id, sid string) (proto.Session, bool) {
	rows, ok := d.Sessions(id)
	return sessionIn(rows, ok, sid)
}

func (d *legacyFindingsDevices) Sessions(id string) ([]proto.Session, bool) {
	if !d.Has(id) {
		return nil, false
	}
	d.hub.mu.Lock()
	defer d.hub.mu.Unlock()
	return append([]proto.Session(nil), d.hub.sessions[id]...), true
}
func (d *legacyFindingsDevices) Call(ctx context.Context, id, method string, params any) (json.RawMessage, error) {
	raw, _ := json.Marshal(params)
	return d.hub.DeviceCall(ctx, assistant.DeviceCall{Device: id, Method: method, Params: raw})
}

func newLegacyFindingsFixture(t *testing.T) (*dispositionFixture, *legacyFindingsStore) {
	t.Helper()
	store := &legacyFindingsStore{dispositionTestStore: newDispositionTestStore()}
	fx := newDispositionFixture(t)
	fx.s = newService(assistant.Options{
		Hub:     fx.hub,
		Devices: &legacyFindingsDevices{Devices: devices.New(devices.Options{}), hub: fx.hub},
		Store:   func() assistant.Store { return store },
		Logf:    func(string, ...any) {},
	})
	if err := store.PutSetting(t.Context(), "assistant", map[string]any{
		"machine_id":   "server",
		"main":         "conv1",
		"tasks_kernel": true,
	}); err != nil {
		t.Fatal(err)
	}
	return fx, store
}

func seedLegacyInvestigationTodo(t *testing.T, fx *dispositionFixture, store *legacyFindingsStore, id string, round int, rawFindings string) {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Second)
	if err := store.CreateTodo(t.Context(), db.TodoRow{
		ID:        id,
		Title:     "Task " + id,
		Origin:    "conv1",
		ItemType:  db.ItemTypeTask,
		CreatedAt: now,
		UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.PutTodoSupervision(t.Context(), db.TodoSupervisionRow{
		TodoID:                id,
		Supervisor:            "conv1",
		State:                 "pending_review",
		Round:                 round,
		Reviews:               json.RawMessage(`[]`),
		InvestigationFindings: json.RawMessage(rawFindings),
		UpdatedAt:             now,
	}); err != nil {
		t.Fatal(err)
	}
}

func patchTodoDone(t *testing.T, s *assistant.Service, id string) (int, string) {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPatch, "/api/v1/todos/"+id, strings.NewReader(`{"done":true}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(assistant.RoleHeader, "full")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	return w.Code, w.Body.String()
}

func deleteTodoStatus(t *testing.T, s *assistant.Service, id string) (int, string) {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodDelete, "/api/v1/todos/"+id, nil)
	req.Header.Set(assistant.RoleHeader, "full")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	return w.Code, w.Body.String()
}

func legacyParkArgs(todoID string) map[string]any {
	return map[string]any{
		"todo_id":    todoID,
		"verdict":    "parked",
		"reason":     "Waiting for external confirmation.",
		"waiting_on": "someone_else",
		"until":      "3d",
		"evidence": map[string]any{
			"kind":       "person_reply",
			"next_actor": "external",
			"target":     "external team",
			"wake":       "External team replies with confirmation.",
			"contact": map[string]any{
				"channel": "GitHub discussion",
				"url":     "https://example.com/messages/42",
				"sender":  "task supervisor",
				"sent_at": time.Now().Add(-time.Minute).UTC().Format(time.RFC3339),
				"request": "Please confirm.",
				"status":  "sent",
			},
		},
	}
}

func newServiceWithStore(t *testing.T, fx *dispositionFixture, store *legacyFindingsStore) *assistant.Service {
	t.Helper()
	return newService(assistant.Options{
		Hub:     fx.hub,
		Devices: &legacyFindingsDevices{Devices: devices.New(devices.Options{}), hub: fx.hub},
		Store:   func() assistant.Store { return store },
		Logf:    func(string, ...any) {},
	})
}

func TestLegacyZeroInvestigationFindingsCloseAndRead(t *testing.T) {
	legacyJSON := `{"version":0,"round":0,"items":null}`
	withRejectionsJSON := `{"version":0,"round":0,"items":null,"closeout_rejections":{"count":2,"last_reason":"Review the current investigation findings before parking or closing this task.","last_at":"2026-12-19T10:00:00Z"}}`

	t.Run("task_review_accepted_and_read_semantics", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			raw  string
		}{
			{"plain_zero", legacyJSON},
			{"with_closeout_rejections", withRejectionsJSON},
		} {
			t.Run(tc.name, func(t *testing.T) {
				fx, store := newLegacyFindingsFixture(t)
				id := "todo_" + tc.name
				seedLegacyInvestigationTodo(t, fx, store, id, 0, tc.raw)

				got := fx.tool("conv1", "todo_get", map[string]any{"id": id})
				if got.IsError {
					t.Fatalf("todo_get failed: %+v", got)
				}
				if strings.Contains(got.Content[0].Text, "investigation_findings:") {
					t.Fatalf("todo_get leaked legacy empty investigation_findings:\n%s", got.Content[0].Text)
				}

				readFindings := fx.tool("conv1", "task_review", map[string]any{"todo_id": id, "verdict": "findings"})
				if readFindings.IsError || readFindings.Content[0].Text != "This task has no investigation findings report." {
					t.Fatalf("findings read = %+v", readFindings)
				}

				reviewZero := fx.tool("conv1", "task_review", map[string]any{
					"todo_id":         id,
					"verdict":         "findings",
					"findings_review": map[string]any{"version": 0},
				})
				if !reviewZero.IsError || !strings.Contains(reviewZero.Content[0].Text, "this task has no investigation findings report to review") {
					t.Fatalf("findings review v0 = %+v", reviewZero)
				}
				if tc.name == "plain_zero" {
					rows, err := store.ListTodoSupervision(t.Context())
					if err != nil {
						t.Fatal(err)
					}
					for _, r := range rows {
						if r.TodoID == id && strings.Contains(string(r.InvestigationFindings), "closeout_rejections") {
							t.Fatalf("findings review v0 unexpectedly wrote closeout_rejections: %s", r.InvestigationFindings)
						}
					}
				}

				accept := fx.tool("conv1", "task_review", map[string]any{
					"todo_id": id,
					"verdict": "accepted",
					"note":    "Verified legacy completed task.",
				})
				if accept.IsError {
					t.Fatalf("task_review accepted failed: %+v", accept)
				}
				row, err := store.GetTodo(t.Context(), id)
				if err != nil || row.DoneAt == nil {
					t.Fatalf("expected closed todo, got row=%+v err=%v", row, err)
				}
			})
		}
	})

	t.Run("todo_complete_and_http_patch_close_legacy_zero", func(t *testing.T) {
		fx, store := newLegacyFindingsFixture(t)
		seedLegacyInvestigationTodo(t, fx, store, "todo_complete_legacy", 2, legacyJSON)
		seedLegacyInvestigationTodo(t, fx, store, "todo_patch_legacy", 0, legacyJSON)

		res := fx.tool("conv1", "todo_complete", map[string]any{"id": "todo_complete_legacy"})
		if res.IsError || !strings.Contains(res.Content[0].Text, "Completed:") {
			t.Fatalf("todo_complete failed: %+v", res)
		}
		row, err := store.GetTodo(t.Context(), "todo_complete_legacy")
		if err != nil || row.DoneAt == nil {
			t.Fatalf("todo_complete did not persist DoneAt: row=%+v err=%v", row, err)
		}

		status, body := patchTodoDone(t, fx.s, "todo_patch_legacy")
		if status != http.StatusOK {
			t.Fatalf("PATCH done=true status=%d body=%s", status, body)
		}
		patched, err := store.GetTodo(t.Context(), "todo_patch_legacy")
		if err != nil || patched.DoneAt == nil {
			t.Fatalf("PATCH done=true did not persist DoneAt: row=%+v err=%v", patched, err)
		}
		if status, body := deleteTodoStatus(t, fx.s, "todo_patch_legacy"); status != http.StatusOK {
			t.Fatalf("DELETE legacy zero todo status=%d want=200 body=%s", status, body)
		}
		if _, err := store.GetTodo(t.Context(), "todo_patch_legacy"); err == nil {
			t.Fatalf("expected legacy zero todo to be removed by DELETE")
		}
	})

	t.Run("real_and_partial_reports_stay_fail_closed", func(t *testing.T) {
		reportedAt := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339)
		itemJSON := `[{"id":"f1","summary":"Real finding","next":"Fix real finding","source":"log:1"}]`
		cases := []struct {
			name        string
			raw         string
			wantBlocked bool
			wantSubstr  string
		}{
			{"v1_unconfirmed_items", `{"version":1,"confirmed":0,"round":0,"reported_at":"` + reportedAt + `","worker":{"machine_id":"box","session_id":"w1"},"items":` + itemJSON + `}`, true, "Review the current investigation"},
			{"v1_confirmed_undisposed_items", `{"version":1,"confirmed":1,"round":0,"reported_at":"` + reportedAt + `","worker":{"machine_id":"box","session_id":"w1"},"items":` + itemJSON + `}`, true, "f1"},
			{"v1_stale_empty", `{"version":1,"confirmed":1,"round":0,"stale":true,"reported_at":"` + reportedAt + `","worker":{"machine_id":"box","session_id":"w1"},"items":[]}`, true, "Review the current investigation"},
			{"v1_current_empty", `{"version":1,"confirmed":1,"round":0,"reported_at":"` + reportedAt + `","worker":{"machine_id":"box","session_id":"w1"},"items":[]}`, false, ""},
			{"v0_with_reported_at", `{"version":0,"round":0,"reported_at":"` + reportedAt + `","items":null}`, true, "Review the current investigation"},
			{"v0_with_worker", `{"version":0,"round":0,"worker":{"machine_id":"box","session_id":"w1"},"items":null}`, true, "Review the current investigation"},
			{"v0_with_items", `{"version":0,"round":0,"items":` + itemJSON + `}`, true, "Review the current investigation"},
			{"v0_with_items_empty_initialized", `{"version":0,"round":0,"items":[]}`, true, "Review the current investigation"},
			{"v0_with_stale", `{"version":0,"round":0,"stale":true,"items":null}`, true, "Review the current investigation"},
			{"v0_with_round", `{"version":0,"round":1,"items":null}`, true, "Review the current investigation"},
			{"v0_with_confirmed", `{"version":0,"confirmed":1,"round":0,"items":null}`, true, "Review the current investigation"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				fx, store := newLegacyFindingsFixture(t)
				id := "todo_" + tc.name
				patchID := "todo_patch_" + tc.name
				seedLegacyInvestigationTodo(t, fx, store, id, 0, tc.raw)
				seedLegacyInvestigationTodo(t, fx, store, patchID, 0, tc.raw)

				accept := fx.tool("conv1", "task_review", map[string]any{
					"todo_id": id,
					"verdict": "accepted",
					"note":    "Attempt close.",
				})
				if accept.IsError != tc.wantBlocked {
					t.Fatalf("task_review accepted IsError=%t want=%t resp=%+v", accept.IsError, tc.wantBlocked, accept)
				}
				if tc.wantSubstr != "" && !strings.Contains(accept.Content[0].Text, tc.wantSubstr) {
					t.Fatalf("task_review accepted text = %q, want substring %q", accept.Content[0].Text, tc.wantSubstr)
				}

				status, body := patchTodoDone(t, fx.s, patchID)
				if tc.wantBlocked {
					if status != http.StatusConflict {
						t.Fatalf("PATCH done=true status=%d want=409 body=%s", status, body)
					}
				} else {
					if status != http.StatusOK {
						t.Fatalf("PATCH done=true status=%d want=200 body=%s", status, body)
					}
				}
			})
		}
	})

	t.Run("task_review_cancelled_with_live_worker_and_closeout_rejections", func(t *testing.T) {
		ctx := t.Context()
		now := time.Now().UTC().Truncate(time.Second)
		reportedAt := now.Add(-time.Minute).Format(time.RFC3339)
		itemJSON := `[{"id":"f1","summary":"Real finding","next":"Fix real finding","source":"log:1"}]`

		fx, store := newLegacyFindingsFixture(t)
		legacyID := "todo_cancel_legacy_live"
		realID := "todo_cancel_real_live"
		seedLegacyInvestigationTodo(t, fx, store, legacyID, 0, withRejectionsJSON)
		seedLegacyInvestigationTodo(t, fx, store, realID, 1, `{"version":1,"confirmed":0,"round":0,"stale":false,"reported_at":"`+reportedAt+`","worker":{"machine_id":"box","session_id":"worker_real_live"},"items":`+itemJSON+`}`)
		if _, err := store.LinkTodoAgentWithSource(ctx, legacyID, "box", "worker_legacy_live", "Worker", "/code/app", "claude", "", "", "", now); err != nil {
			t.Fatal(err)
		}
		if _, err := store.LinkTodoAgentWithSource(ctx, realID, "box", "worker_real_live", "Worker", "/code/app", "claude", "", "", "", now); err != nil {
			t.Fatal(err)
		}
		fx.hub.setSessions("box",
			proto.Session{SessionID: "worker_legacy_live", MachineID: "box", Status: proto.StatusWorking, Agent: "claude"},
			proto.Session{SessionID: "worker_real_live", MachineID: "box", Status: proto.StatusWorking, Agent: "claude"},
		)

		cancelLegacy := fx.tool("conv1", "task_review", map[string]any{
			"todo_id": legacyID,
			"verdict": "cancelled",
			"note":    "Cancel legacy zero-value investigation task.",
		})
		if cancelLegacy.IsError {
			t.Fatalf("cancel legacy zero-value with live worker failed: %+v", cancelLegacy)
		}
		legacyRow, err := store.GetTodo(ctx, legacyID)
		if err != nil || legacyRow.DoneAt == nil || legacyRow.DoneBy != db.DoneByCancelled {
			t.Fatalf("expected cancelled legacy todo, got row=%+v err=%v", legacyRow, err)
		}

		cancelReal := fx.tool("conv1", "task_review", map[string]any{
			"todo_id": realID,
			"verdict": "cancelled",
			"note":    "Attempt cancelling real non-current report with live worker.",
		})
		if !cancelReal.IsError || !strings.Contains(cancelReal.Content[0].Text, "Review the current investigation") {
			t.Fatalf("expected real non-current cancel refusal with live worker, got: %+v", cancelReal)
		}
		realRow, err := store.GetTodo(ctx, realID)
		if err != nil || realRow.DoneAt != nil {
			t.Fatalf("real non-current todo should remain open, got row=%+v err=%v", realRow, err)
		}
	})

	t.Run("newly_opted_in_investigation_stays_fail_closed", func(t *testing.T) {
		t.Run("task_plan_multi_issue_report_persists_required_and_blocks_all_paths", func(t *testing.T) {
			ctx := t.Context()
			fx, store := newLegacyFindingsFixture(t)
			planRes := fx.tool("conv1", "task_plan", map[string]any{"tasks": []map[string]any{{
				"title":              "Audit production failures",
				"goal":               "Classify all root causes",
				"role":               "worker",
				"machine":            "box",
				"cwd":                "/code/app",
				"workspace":          "none",
				"why":                "box has the repo",
				"prompt":             "Audit logs and report every issue.",
				"done_when":          []string{"All issues reported"},
				"readonly":           true,
				"multi_issue_report": true,
			}}})
			if planRes.IsError {
				t.Fatalf("task_plan multi_issue_report failed: %+v", planRes)
			}

			var todoID, sessionID string
			waitWorkspaceCond(t, "multi_issue_report todo and linked agent", func() bool {
				todos, err := store.ListTodos(ctx)
				if err != nil {
					return false
				}
				for _, td := range todos {
					if td.Title != "Audit production failures" {
						continue
					}
					agents, err := store.ListAllTodoAgents(ctx)
					if err != nil {
						return false
					}
					for _, a := range agents {
						if a.TodoID == td.ID && a.ReleasedAt == nil && a.DismissedAt == nil {
							todoID = td.ID
							sessionID = a.SessionID
							return true
						}
					}
				}
				return false
			})
			fx.hub.setSessions("box", proto.Session{SessionID: sessionID, MachineID: "box", Status: proto.StatusWorking, Agent: "claude"})

			rows, err := store.ListTodoSupervision(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var saved string
			for _, r := range rows {
				if r.TodoID == todoID {
					saved = string(r.InvestigationFindings)
					break
				}
			}
			if !strings.Contains(saved, `"version":0`) || !strings.Contains(saved, `"required":true`) || !strings.Contains(saved, `"items":[]`) {
				t.Fatalf("new multi_issue_report supervision row missing version:0 / required:true / items:[]: %s", saved)
			}

			accept := fx.tool("conv1", "task_review", map[string]any{
				"todo_id": todoID,
				"verdict": "accepted",
				"note":    "Attempt close before first report.",
				"checks":  []map[string]any{{"criterion": "All issues reported", "met": true, "evidence": "Preliminary check before report."}},
			})
			if !accept.IsError || !strings.Contains(accept.Content[0].Text, "Review the current investigation") {
				t.Fatalf("accepted before first report expected refusal, got: %+v", accept)
			}
			if status, body := patchTodoDone(t, fx.s, todoID); status != http.StatusConflict {
				t.Fatalf("PATCH done=true before first report status=%d want=409 body=%s", status, body)
			}
			cancel := fx.tool("conv1", "task_review", map[string]any{"todo_id": todoID, "verdict": "cancelled", "note": "Attempt cancel with live worker before first report."})
			if !cancel.IsError || !strings.Contains(cancel.Content[0].Text, "Review the current investigation") {
				t.Fatalf("cancelled with live worker before first report expected refusal, got: %+v", cancel)
			}
			// Mark the worker archived so parked and todo_complete reach the findings gate directly instead of stopping at live-worker guards.
			fx.hub.setSessions("box", proto.Session{SessionID: sessionID, MachineID: "box", Archived: true, Agent: "claude"})
			park := fx.tool("conv1", "task_review", legacyParkArgs(todoID))
			if !park.IsError || !strings.Contains(park.Content[0].Text, "Review the current investigation") {
				t.Fatalf("parked before first report expected refusal, got: %+v", park)
			}
			complete := fx.tool("conv1", "todo_complete", map[string]any{"id": todoID})
			if !complete.IsError || !strings.Contains(complete.Content[0].Text, "Review the current investigation") {
				t.Fatalf("todo_complete before first report expected refusal, got: %+v", complete)
			}
			if row, err := store.GetTodo(ctx, todoID); err != nil || row.DoneAt != nil {
				t.Fatalf("multi_issue_report todo should remain open before first report, got row=%+v err=%v", row, err)
			}

			rep := callAgentTool(t, fx.s, "box", sessionID, "report_to_supervisor", json.RawMessage(`{"kind":"done","text":"Audit clean","findings":[]}`))
			if rep.IsError {
				t.Fatalf("worker report_to_supervisor(empty) failed: %+v", rep)
			}
			acceptAfter := fx.tool("conv1", "task_review", map[string]any{
				"todo_id": todoID,
				"verdict": "accepted",
				"note":    "Close after clean first report.",
				"checks":  []map[string]any{{"criterion": "All issues reported", "met": true, "evidence": "Audit clean"}},
			})
			if acceptAfter.IsError {
				t.Fatalf("accepted after clean first report failed: %+v", acceptAfter)
			}
			if row, err := store.GetTodo(ctx, todoID); err != nil || row.DoneAt == nil {
				t.Fatalf("expected closed todo after clean first report, got row=%+v err=%v", row, err)
			}
		})

		t.Run("required_zero_without_worker_blocks_close_persists_and_reloads", func(t *testing.T) {
			ctx := t.Context()
			requiredZeroJSON := `{"version":0,"round":0,"required":true,"items":null}`
			fx, store := newLegacyFindingsFixture(t)
			acceptID := "todo_req_accept"
			completeID := "todo_req_complete"
			patchID := "todo_req_patch"
			parkID := "todo_req_park"
			persistID := "todo_req_persist"
			for _, id := range []string{acceptID, completeID, patchID, parkID, persistID} {
				seedLegacyInvestigationTodo(t, fx, store, id, 0, requiredZeroJSON)
			}

			got := fx.tool("conv1", "todo_get", map[string]any{"id": acceptID})
			if got.IsError || !strings.Contains(got.Content[0].Text, "investigation_findings:") {
				t.Fatalf("todo_get hid required investigation_findings: %+v", got)
			}
			readFindings := fx.tool("conv1", "task_review", map[string]any{"todo_id": acceptID, "verdict": "findings"})
			if readFindings.IsError || !strings.Contains(readFindings.Content[0].Text, `"required":true`) {
				t.Fatalf("findings read missing required:true: %+v", readFindings)
			}
			rev0 := fx.tool("conv1", "task_review", map[string]any{
				"todo_id":         acceptID,
				"verdict":         "findings",
				"findings_review": map[string]any{"version": 0},
			})
			if !rev0.IsError || !strings.Contains(rev0.Content[0].Text, "the investigation findings changed or have not been reported for this round. Review the current version") {
				t.Fatalf("findings_review v0 on required zero expected refusal, got: %+v", rev0)
			}
			accept := fx.tool("conv1", "task_review", map[string]any{"todo_id": acceptID, "verdict": "accepted", "note": "Attempt close."})
			if !accept.IsError || !strings.Contains(accept.Content[0].Text, "Review the current investigation") {
				t.Fatalf("accepted on required zero without worker expected refusal, got: %+v", accept)
			}
			complete := fx.tool("conv1", "todo_complete", map[string]any{"id": completeID})
			if !complete.IsError || !strings.Contains(complete.Content[0].Text, "Review the current investigation") {
				t.Fatalf("todo_complete on required zero without worker expected refusal, got: %+v", complete)
			}
			if status, body := patchTodoDone(t, fx.s, patchID); status != http.StatusConflict {
				t.Fatalf("PATCH done=true on required zero without worker status=%d want=409 body=%s", status, body)
			}
			park := fx.tool("conv1", "task_review", legacyParkArgs(parkID))
			if !park.IsError || !strings.Contains(park.Content[0].Text, "Review the current investigation") {
				t.Fatalf("parked on required zero without worker expected refusal, got: %+v", park)
			}

			// Trigger closeout_rejections and rework round increment; required:true must persist across saves and reload.
			_ = fx.tool("conv1", "task_review", map[string]any{
				"todo_id":         persistID,
				"verdict":         "findings",
				"findings_review": map[string]any{"version": 0},
			})
			_ = fx.tool("conv1", "task_review", map[string]any{
				"todo_id": persistID,
				"verdict": "rework",
				"note":    "Please submit a findings report.",
			})
			rows, err := store.ListTodoSupervision(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var saved string
			var savedRound int
			for _, r := range rows {
				if r.TodoID == persistID {
					saved = string(r.InvestigationFindings)
					savedRound = r.Round
					break
				}
			}
			if savedRound != 1 || !strings.Contains(saved, `"required":true`) || !strings.Contains(saved, `"closeout_rejections"`) {
				t.Fatalf("expected persisted round=1 with required:true and closeout_rejections, got round=%d raw=%s", savedRound, saved)
			}

			fx.s = newServiceWithStore(t, fx, store)
			if res := fx.tool("conv1", "task_review", map[string]any{"todo_id": persistID, "verdict": "accepted", "note": "Attempt close after reload."}); !res.IsError || !strings.Contains(res.Content[0].Text, "Review the current investigation") {
				t.Fatalf("post-reload accepted on required zero expected refusal, got: %+v", res)
			}
			if res := fx.tool("conv1", "todo_complete", map[string]any{"id": persistID}); !res.IsError || !strings.Contains(res.Content[0].Text, "Review the current investigation") {
				t.Fatalf("post-reload todo_complete on required zero expected refusal, got: %+v", res)
			}
			if status, body := patchTodoDone(t, fx.s, persistID); status != http.StatusConflict {
				t.Fatalf("post-reload PATCH done=true on required zero status=%d want=409 body=%s", status, body)
			}
			if row, err := store.GetTodo(ctx, persistID); err != nil || row.DoneAt != nil {
				t.Fatalf("reloaded required todo should remain open, got row=%+v err=%v", row, err)
			}
		})

		checkRollback := func(t *testing.T, readonly bool) {
			ctx := t.Context()
			fx, store := newLegacyFindingsFixture(t)
			// A writable plan waits for approval when the originating turn is unknown.
			fx.hub.setConvItems("conv1", proto.Item{Role: "user", Kind: proto.KindText, Text: "Audit rollback safety."})
			planRes := fx.tool("conv1", "task_plan", map[string]any{"tasks": []map[string]any{{
				"title":              "Audit rollback safety",
				"goal":               "Classify all rollback hazards",
				"role":               "worker",
				"machine":            "box",
				"cwd":                "/code/app",
				"workspace":          "none",
				"why":                "box has the repo",
				"prompt":             "Audit rollback paths and report every issue.",
				"done_when":          []string{"Rollback audit reported"},
				"readonly":           readonly,
				"multi_issue_report": true,
			}}})
			if planRes.IsError {
				t.Fatalf("task_plan multi_issue_report failed: %+v", planRes)
			}

			var todoID, sessionID string
			waitWorkspaceCond(t, "rollback multi_issue_report todo and linked agent", func() bool {
				todos, err := store.ListTodos(ctx)
				if err != nil {
					return false
				}
				for _, td := range todos {
					if td.Title != "Audit rollback safety" {
						continue
					}
					agents, err := store.ListAllTodoAgents(ctx)
					if err != nil {
						return false
					}
					for _, a := range agents {
						if a.TodoID == td.ID && a.ReleasedAt == nil && a.DismissedAt == nil {
							todoID = td.ID
							sessionID = a.SessionID
							return true
						}
					}
				}
				return false
			})

			var stages map[string]struct {
				Readonly bool `json:"readonly"`
			}
			if _, err := store.Setting(ctx, db.TodoStagesKey, &stages); err != nil || stages[todoID].Readonly != readonly {
				t.Fatalf("stored readonly = %v, want %v (err=%v)", stages[todoID].Readonly, readonly, err)
			}

			// Simulate a pre-#35997 hub that does not know the "required" JSON field:
			// decoding and re-marshaling drops "required" while keeping non-nil "items": [].
			type pre35997Investigation struct {
				Version    uint64            `json:"version"`
				Confirmed  uint64            `json:"confirmed,omitempty"`
				Round      int               `json:"round"`
				Stale      bool              `json:"stale,omitempty"`
				ReportedAt time.Time         `json:"reported_at,omitzero"`
				Items      []json.RawMessage `json:"items"`
				Rejections json.RawMessage   `json:"closeout_rejections,omitempty"`
			}
			storedSupervision := func() db.TodoSupervisionRow {
				t.Helper()
				reads := dispositionReviewTxReads{store.dispositionTestStore}
				row, ok, err := reads.TodoSupervisionForReview(ctx, todoID)
				if err != nil || !ok {
					t.Fatalf("missing supervision for %s: %v", todoID, err)
				}
				return row
			}
			sup := storedSupervision()
			if !strings.Contains(string(sup.InvestigationFindings), `"required":true`) {
				t.Fatalf("missing opt-in before rollback: %s", sup.InvestigationFindings)
			}
			var oldHub pre35997Investigation
			if err := json.Unmarshal(sup.InvestigationFindings, &oldHub); err != nil {
				t.Fatalf("pre-#35997 unmarshal failed: %v (raw=%s)", err, sup.InvestigationFindings)
			}
			if oldHub.Version != 0 || oldHub.Confirmed != 0 || oldHub.Round != 0 || oldHub.Stale ||
				!oldHub.ReportedAt.IsZero() || oldHub.Items == nil || len(oldHub.Items) != 0 {
				t.Fatalf("expected only empty items to mark the opt-in after rollback, raw=%s", sup.InvestigationFindings)
			}
			rewritten, err := json.Marshal(oldHub)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(rewritten), `"required"`) || !strings.Contains(string(rewritten), `"items":[]`) {
				t.Fatalf("simulated rollback payload unexpected: %s", rewritten)
			}
			sup.InvestigationFindings = rewritten
			if err := store.PutTodoSupervision(ctx, sup); err != nil {
				t.Fatal(err)
			}

			// Upgrade/reload a fresh service from the store carrying the rolled-back row.
			fx.s = newServiceWithStore(t, fx, store)
			fx.hub.setSessions("box", proto.Session{SessionID: sessionID, MachineID: "box", Status: proto.StatusWorking, Agent: "claude"})

			if got := fx.tool("conv1", "todo_get", map[string]any{"id": todoID}); got.IsError || !strings.Contains(got.Content[0].Text, "investigation_findings:") {
				t.Fatalf("todo_get hid rollback-preserved investigation_findings: %+v", got)
			}
			if accept := fx.tool("conv1", "task_review", map[string]any{
				"todo_id": todoID,
				"verdict": "accepted",
				"note":    "Attempt close after rollback round-trip.",
				"checks":  []map[string]any{{"criterion": "Rollback audit reported", "met": true, "evidence": "none"}},
			}); !accept.IsError || !strings.Contains(accept.Content[0].Text, "Review the current investigation") {
				t.Fatalf("accepted after rollback round-trip expected refusal, got: %+v", accept)
			}
			if status, body := patchTodoDone(t, fx.s, todoID); status != http.StatusConflict {
				t.Fatalf("PATCH done=true after rollback round-trip status=%d want=409 body=%s", status, body)
			}
			if cancel := fx.tool("conv1", "task_review", map[string]any{
				"todo_id": todoID,
				"verdict": "cancelled",
				"note":    "Attempt live-worker cancel after rollback round-trip.",
			}); !cancel.IsError || !strings.Contains(cancel.Content[0].Text, "Review the current investigation") {
				t.Fatalf("cancelled with live worker after rollback round-trip expected refusal, got: %+v", cancel)
			}
			fx.hub.setSessions("box", proto.Session{SessionID: sessionID, MachineID: "box", Archived: true, Agent: "claude"})
			if park := fx.tool("conv1", "task_review", legacyParkArgs(todoID)); !park.IsError || !strings.Contains(park.Content[0].Text, "Review the current investigation") {
				t.Fatalf("parked after rollback round-trip expected refusal, got: %+v", park)
			}
			if complete := fx.tool("conv1", "todo_complete", map[string]any{"id": todoID}); !complete.IsError || !strings.Contains(complete.Content[0].Text, "Review the current investigation") {
				t.Fatalf("todo_complete after rollback round-trip expected refusal, got: %+v", complete)
			}
			if row, err := store.GetTodo(ctx, todoID); err != nil || row.DoneAt != nil {
				t.Fatalf("expected open todo after refused closeout, got row=%+v err=%v", row, err)
			}

			// Submitting a clean v1 report recovers and allows acceptance.
			rep := callAgentTool(t, fx.s, "box", sessionID, "report_to_supervisor", json.RawMessage(`{"kind":"done","text":"Rollback audit clean","findings":[]}`))
			if rep.IsError {
				t.Fatalf("worker report_to_supervisor(empty) failed: %+v", rep)
			}
			var recovered pre35997Investigation
			raw := storedSupervision().InvestigationFindings
			if err := json.Unmarshal(raw, &recovered); err != nil || recovered.Version != 1 || recovered.Confirmed != 1 || recovered.Stale {
				t.Fatalf("expected a confirmed v1 report, got %s (err=%v)", raw, err)
			}
			acceptAfter := fx.tool("conv1", "task_review", map[string]any{
				"todo_id": todoID,
				"verdict": "accepted",
				"note":    "Close after clean v1 report.",
				"checks":  []map[string]any{{"criterion": "Rollback audit reported", "met": true, "evidence": "Rollback audit clean"}},
			})
			if acceptAfter.IsError {
				t.Fatalf("accepted after clean report failed: %+v", acceptAfter)
			}
			if row, err := store.GetTodo(ctx, todoID); err != nil || row.DoneAt == nil {
				t.Fatalf("expected closed todo after clean report, got row=%+v err=%v", row, err)
			}
		}
		t.Run("multi_issue_report_survives_pre_35997_rollback_round_trip", func(t *testing.T) {
			checkRollback(t, true)
		})
		t.Run("multi_issue_report_without_readonly_survives_pre_35997_rollback_round_trip", func(t *testing.T) {
			checkRollback(t, false)
		})

		t.Run("readonly_task_with_legacy_rejections_still_requires_findings", func(t *testing.T) {
			fx, store := newLegacyFindingsFixture(t)
			id := "todo_readonly_legacy_rejections"
			seedLegacyInvestigationTodo(t, fx, store, id, 0, withRejectionsJSON)
			if err := store.PutSetting(t.Context(), db.TodoStagesKey, map[string]any{id: map[string]bool{"readonly": true}}); err != nil {
				t.Fatal(err)
			}
			accept := fx.tool("conv1", "task_review", map[string]any{
				"todo_id": id,
				"verdict": "accepted",
				"note":    "Attempt closing readonly task with legacy rejections placeholder.",
			})
			if !accept.IsError || !strings.Contains(accept.Content[0].Text, "findings_required") {
				t.Fatalf("readonly task with legacy rejections expected findings_required, got: %+v", accept)
			}
		})
	})

	t.Run("corrupt_decode_stays_fail_closed_persists_and_recovers", func(t *testing.T) {
		const (
			itemsObjectJSON   = `{"version":0,"round":0,"items":{}}`
			versionStringJSON = `{"version":"1"}`
			overflowJSON      = `{"version":18446744073709551616}`
			partialV1JSON     = `{"version":1,"confirmed":1,"items":{}}`
			nullLiteralJSON   = `null`
			malformedJSON     = `{"version":1`
		)

		t.Run("close_read_review_and_park_blocked", func(t *testing.T) {
			cases := []struct {
				name string
				raw  string
			}{
				{"items_object", itemsObjectJSON},
				{"version_string", versionStringJSON},
				{"version_uint_overflow", overflowJSON},
				{"partial_v1_items_object", partialV1JSON},
				{"json_null_literal", nullLiteralJSON},
				{"malformed_json", malformedJSON},
			}
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					ctx := t.Context()
					fx, store := newLegacyFindingsFixture(t)
					acceptID := "todo_corrupt_accept_" + tc.name
					completeID := "todo_corrupt_complete_" + tc.name
					patchID := "todo_corrupt_patch_" + tc.name
					parkID := "todo_corrupt_park_" + tc.name
					// Seed all todos before the first tool call triggers ensureTodosLoaded().
					seedLegacyInvestigationTodo(t, fx, store, acceptID, 0, tc.raw)
					seedLegacyInvestigationTodo(t, fx, store, completeID, 0, tc.raw)
					seedLegacyInvestigationTodo(t, fx, store, patchID, 0, tc.raw)
					seedLegacyInvestigationTodo(t, fx, store, parkID, 0, tc.raw)

					got := fx.tool("conv1", "todo_get", map[string]any{"id": acceptID})
					if got.IsError {
						t.Fatalf("todo_get failed: %+v", got)
					}
					if !strings.Contains(got.Content[0].Text, "investigation_findings:") {
						t.Fatalf("todo_get hid corrupt investigation_findings:\n%s", got.Content[0].Text)
					}

					readFindings := fx.tool("conv1", "task_review", map[string]any{"todo_id": acceptID, "verdict": "findings"})
					if readFindings.IsError {
						t.Fatalf("findings read failed: %+v", readFindings)
					}
					if readFindings.Content[0].Text == "This task has no investigation findings report." {
						t.Fatalf("findings read misreported corrupt payload as unreported: %q", readFindings.Content[0].Text)
					}
					if !strings.Contains(readFindings.Content[0].Text, `"stale":true`) {
						t.Fatalf("findings read missing stale:true marker: %q", readFindings.Content[0].Text)
					}

					for _, ver := range []int{0, 1} {
						rev := fx.tool("conv1", "task_review", map[string]any{
							"todo_id":         acceptID,
							"verdict":         "findings",
							"findings_review": map[string]any{"version": ver},
						})
						if !rev.IsError || !strings.Contains(rev.Content[0].Text, "the investigation findings changed or have not been reported for this round. Review the current version") {
							t.Fatalf("findings review v%d expected fail-closed refusal, got: %+v", ver, rev)
						}
					}

					accept := fx.tool("conv1", "task_review", map[string]any{
						"todo_id": acceptID,
						"verdict": "accepted",
						"note":    "Attempt closing corrupt payload.",
					})
					if !accept.IsError || !strings.Contains(accept.Content[0].Text, "Review the current investigation") {
						t.Fatalf("task_review accepted expected refusal, got: %+v", accept)
					}
					if row, err := store.GetTodo(ctx, acceptID); err != nil || row.DoneAt != nil {
						t.Fatalf("acceptID should stay open, got row=%+v err=%v", row, err)
					}

					complete := fx.tool("conv1", "todo_complete", map[string]any{"id": completeID})
					if !complete.IsError || !strings.Contains(complete.Content[0].Text, "Review the current investigation") {
						t.Fatalf("todo_complete expected refusal, got: %+v", complete)
					}
					if row, err := store.GetTodo(ctx, completeID); err != nil || row.DoneAt != nil {
						t.Fatalf("completeID should stay open, got row=%+v err=%v", row, err)
					}

					status, body := patchTodoDone(t, fx.s, patchID)
					if status != http.StatusConflict {
						t.Fatalf("PATCH done=true status=%d want=409 body=%s", status, body)
					}
					if row, err := store.GetTodo(ctx, patchID); err != nil || row.DoneAt != nil {
						t.Fatalf("patchID should stay open, got row=%+v err=%v", row, err)
					}

					park := fx.tool("conv1", "task_review", legacyParkArgs(parkID))
					if !park.IsError || !strings.Contains(park.Content[0].Text, "Review the current investigation") {
						t.Fatalf("task_review parked expected refusal, got: %+v", park)
					}

					delStatus, delBody := deleteTodoStatus(t, fx.s, patchID)
					if delStatus != http.StatusConflict || !strings.Contains(delBody, "Review the current investigation") {
						t.Fatalf("DELETE corrupt todo status=%d want=409 body=%s", delStatus, delBody)
					}
					if _, err := store.GetTodo(ctx, patchID); err != nil {
						t.Fatalf("corrupt todo was deleted despite guard: err=%v", err)
					}
				})
			}
		})

		t.Run("cancelled_with_live_worker_blocked", func(t *testing.T) {
			cases := []struct {
				name    string
				raw     string
				session string
			}{
				{"items_object", itemsObjectJSON, "worker_corrupt_items"},
				{"version_string", versionStringJSON, "worker_corrupt_version"},
				{"partial_v1_items_object", partialV1JSON, "worker_corrupt_partial_v1"},
			}
			ctx := t.Context()
			now := time.Now().UTC().Truncate(time.Second)
			fx, store := newLegacyFindingsFixture(t)
			var sessions []proto.Session
			for _, tc := range cases {
				id := "todo_corrupt_cancel_" + tc.name
				seedLegacyInvestigationTodo(t, fx, store, id, 0, tc.raw)
				if _, err := store.LinkTodoAgentWithSource(ctx, id, "box", tc.session, "Worker", "/code/app", "claude", "", "", "", now); err != nil {
					t.Fatal(err)
				}
				sessions = append(sessions, proto.Session{SessionID: tc.session, MachineID: "box", Status: proto.StatusWorking, Agent: "claude"})
			}
			fx.hub.setSessions("box", sessions...)

			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					id := "todo_corrupt_cancel_" + tc.name
					cancel := fx.tool("conv1", "task_review", map[string]any{
						"todo_id": id,
						"verdict": "cancelled",
						"note":    "Attempt cancelling corrupt payload with live worker.",
					})
					if !cancel.IsError || !strings.Contains(cancel.Content[0].Text, "Review the current investigation") {
						t.Fatalf("cancel expected refusal, got: %+v", cancel)
					}
					if row, err := store.GetTodo(ctx, id); err != nil || row.DoneAt != nil {
						t.Fatalf("cancelled corrupt todo should stay open, got row=%+v err=%v", row, err)
					}
				})
			}
		})

		t.Run("persists_fail_closed_across_supervision_update_and_reload", func(t *testing.T) {
			ctx := t.Context()
			fx, store := newLegacyFindingsFixture(t)
			id := "todo_corrupt_persist"
			seedLegacyInvestigationTodo(t, fx, store, id, 0, itemsObjectJSON)

			// Trigger both closeout_rejections (via failed findings_review v0) and round advance (via rework).
			_ = fx.tool("conv1", "task_review", map[string]any{
				"todo_id":         id,
				"verdict":         "findings",
				"findings_review": map[string]any{"version": 0},
			})
			_ = fx.tool("conv1", "task_review", map[string]any{
				"todo_id": id,
				"verdict": "rework",
				"note":    "Please submit a clean findings report.",
			})

			rows, err := store.ListTodoSupervision(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var saved json.RawMessage
			var savedRound int
			for _, r := range rows {
				if r.TodoID == id {
					saved = r.InvestigationFindings
					savedRound = r.Round
					break
				}
			}
			if savedRound != 1 || !strings.Contains(string(saved), `"stale":true`) || !strings.Contains(string(saved), `"closeout_rejections"`) {
				t.Fatalf("supervision update lost fail-closed state: round=%d raw=%s", savedRound, saved)
			}

			// Simulate hub restart reload from the same store via supervisionFromRow.
			fx.s = newServiceWithStore(t, fx, store)

			accept := fx.tool("conv1", "task_review", map[string]any{
				"todo_id": id,
				"verdict": "accepted",
				"note":    "Attempt closing after reload.",
			})
			if !accept.IsError || !strings.Contains(accept.Content[0].Text, "Review the current investigation") {
				t.Fatalf("post-reload accepted expected refusal, got: %+v", accept)
			}
			complete := fx.tool("conv1", "todo_complete", map[string]any{"id": id})
			if !complete.IsError || !strings.Contains(complete.Content[0].Text, "Review the current investigation") {
				t.Fatalf("post-reload todo_complete expected refusal, got: %+v", complete)
			}
			status, body := patchTodoDone(t, fx.s, id)
			if status != http.StatusConflict {
				t.Fatalf("post-reload PATCH done=true status=%d want=409 body=%s", status, body)
			}
			delStatus, delBody := deleteTodoStatus(t, fx.s, id)
			if delStatus != http.StatusConflict {
				t.Fatalf("post-reload DELETE status=%d want=409 body=%s", delStatus, delBody)
			}
			if row, err := store.GetTodo(ctx, id); err != nil || row.DoneAt != nil {
				t.Fatalf("reloaded corrupt todo should stay open, got row=%+v err=%v", row, err)
			}
		})

		t.Run("worker_rereport_v1_recovers", func(t *testing.T) {
			t.Run("items_object_recovers_with_findings", func(t *testing.T) {
				ctx := t.Context()
				now := time.Now().UTC().Truncate(time.Second)
				fx, store := newLegacyFindingsFixture(t)
				id := "todo_corrupt_recover_items"
				const worker = "worker_recover_items"
				seedLegacyInvestigationTodo(t, fx, store, id, 0, itemsObjectJSON)
				if _, err := store.LinkTodoAgentWithSource(ctx, id, "box", worker, "Worker", "/code/app", "claude", "", "", "", now); err != nil {
					t.Fatal(err)
				}

				res := callAgentTool(t, fx.s, "box", worker, "report_to_supervisor", json.RawMessage(`{"kind":"done","text":"Re-reported findings","findings":[{"id":"f1","summary":"Recovered issue","next":"Verify recovered issue","source":"log:1"}]}`))
				if res.IsError {
					t.Fatalf("worker report_to_supervisor failed: %+v", res)
				}
				rows, err := store.ListTodoSupervision(ctx)
				if err != nil {
					t.Fatal(err)
				}
				var saved string
				for _, r := range rows {
					if r.TodoID == id {
						saved = string(r.InvestigationFindings)
						break
					}
				}
				if !strings.Contains(saved, `"version":1`) || strings.Contains(saved, `"stale":true`) {
					t.Fatalf("unexpected recovered row: %s", saved)
				}

				blocked := fx.tool("conv1", "task_review", map[string]any{
					"todo_id": id,
					"verdict": "accepted",
					"note":    "Attempt closing before confirming v1.",
				})
				if !blocked.IsError || !strings.Contains(blocked.Content[0].Text, "Review the current investigation") {
					t.Fatalf("expected unconfirmed v1 report to block accept, got: %+v", blocked)
				}

				confirm := fx.tool("conv1", "task_review", map[string]any{
					"todo_id": id,
					"verdict": "findings",
					"findings_review": map[string]any{
						"version": 1,
						"dispositions": []map[string]any{
							{"id": "f1", "done_evidence": "Verified recovered issue"},
						},
					},
				})
				if confirm.IsError {
					t.Fatalf("confirm recovered v1 failed: %+v", confirm)
				}

				accept := fx.tool("conv1", "task_review", map[string]any{
					"todo_id": id,
					"verdict": "accepted",
					"note":    "Close after confirming recovered v1.",
					"checks":  []map[string]any{{"criterion": "Verify recovered issue", "met": true, "evidence": "Verified recovered issue"}},
				})
				if accept.IsError {
					t.Fatalf("accept after confirming recovered v1 failed: %+v", accept)
				}
				if row, err := store.GetTodo(ctx, id); err != nil || row.DoneAt == nil {
					t.Fatalf("expected recovered todo to close, got row=%+v err=%v", row, err)
				}
			})

			t.Run("version_string_recovers_with_empty_findings", func(t *testing.T) {
				ctx := t.Context()
				now := time.Now().UTC().Truncate(time.Second)
				fx, store := newLegacyFindingsFixture(t)
				id := "todo_corrupt_recover_empty"
				const worker = "worker_recover_empty"
				seedLegacyInvestigationTodo(t, fx, store, id, 0, versionStringJSON)
				if _, err := store.LinkTodoAgentWithSource(ctx, id, "box", worker, "Worker", "/code/app", "claude", "", "", "", now); err != nil {
					t.Fatal(err)
				}
				if got := fx.tool("conv1", "todo_get", map[string]any{"id": id}); got.IsError {
					t.Fatalf("todo_get before recovery failed: %+v", got)
				}
				if delStatus, delBody := deleteTodoStatus(t, fx.s, id); delStatus != http.StatusConflict {
					t.Fatalf("DELETE before recovery status=%d want=409 body=%s", delStatus, delBody)
				}

				res := callAgentTool(t, fx.s, "box", worker, "report_to_supervisor", json.RawMessage(`{"kind":"done","text":"No issues found","findings":[]}`))
				if res.IsError {
					t.Fatalf("worker report_to_supervisor(empty) failed: %+v", res)
				}
				rows, err := store.ListTodoSupervision(ctx)
				if err != nil {
					t.Fatal(err)
				}
				var saved string
				for _, r := range rows {
					if r.TodoID == id {
						saved = string(r.InvestigationFindings)
						break
					}
				}
				if !strings.Contains(saved, `"version":1`) || !strings.Contains(saved, `"confirmed":1`) || strings.Contains(saved, `"stale":true`) {
					t.Fatalf("unexpected recovered empty row: %s", saved)
				}

				accept := fx.tool("conv1", "task_review", map[string]any{
					"todo_id": id,
					"verdict": "accepted",
					"note":    "Close after recovered explicit empty v1.",
				})
				if accept.IsError {
					t.Fatalf("accept after recovered empty v1 failed: %+v", accept)
				}
				if row, err := store.GetTodo(ctx, id); err != nil || row.DoneAt == nil {
					t.Fatalf("expected recovered empty todo to close, got row=%+v err=%v", row, err)
				}
				if delStatus, delBody := deleteTodoStatus(t, fx.s, id); delStatus != http.StatusOK {
					t.Fatalf("DELETE after clean v1 recovery status=%d want=200 body=%s", delStatus, delBody)
				}
				if _, err := store.GetTodo(ctx, id); err == nil {
					t.Fatalf("expected recovered todo to be removed after DELETE")
				}
			})
		})
	})
}
