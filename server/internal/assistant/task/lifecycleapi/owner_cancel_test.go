package lifecycleapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/lifecycleapi"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

func setOwnerDeviceHeaders(r *http.Request) {
	r.Header.Set(assistantwire.RoleHeader, "full")
	r.Header.Set(assistantwire.PersonHeader, "1")
}

func TestOwnPersonFullDeviceGate(t *testing.T) {
	for _, tc := range []struct {
		name   string
		role   string
		person string
		ext    string
		want   bool
	}{
		{name: "owner_full_device", role: "full", person: "1", want: true},
		{name: "missing_headers", want: false},
		{name: "full_without_person_master_token", role: "full", want: false},
		{name: "full_person_zero", role: "full", person: "0", want: false},
		{name: "full_with_extension_header", role: "full", person: "1", ext: "ext-a", want: false},
		{name: "extension_role", role: "extension", person: "1", ext: "ext-a", want: false},
		{name: "readonly_role", role: "readonly", person: "1", want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/todos/t1/cancel", nil)
			if tc.role != "" {
				req.Header.Set(assistantwire.RoleHeader, tc.role)
			}
			if tc.person != "" {
				req.Header.Set(assistantwire.PersonHeader, tc.person)
			}
			if tc.ext != "" {
				req.Header.Set(assistantwire.ExtensionHeader, tc.ext)
			}
			if got := lifecycleapi.OwnPersonFullDevice(req); got != tc.want {
				t.Fatalf("OwnPersonFullDevice = %v, want %v", got, tc.want)
			}
		})
	}

	t.Run("rejects_multi_header_smuggling", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			edit func(*http.Request)
		}{
			{
				name: "duplicate_role_header",
				edit: func(r *http.Request) {
					r.Header.Add(assistantwire.RoleHeader, "full")
					r.Header.Add(assistantwire.RoleHeader, "readonly")
					r.Header.Set(assistantwire.PersonHeader, "1")
				},
			},
			{
				name: "duplicate_person_header",
				edit: func(r *http.Request) {
					r.Header.Set(assistantwire.RoleHeader, "full")
					r.Header.Add(assistantwire.PersonHeader, "1")
					r.Header.Add(assistantwire.PersonHeader, "0")
				},
			},
			{
				name: "second_extension_value_non_empty",
				edit: func(r *http.Request) {
					r.Header.Set(assistantwire.RoleHeader, "full")
					r.Header.Set(assistantwire.PersonHeader, "1")
					r.Header.Add(assistantwire.ExtensionHeader, "")
					r.Header.Add(assistantwire.ExtensionHeader, "ext-a")
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodPost, "/api/v1/todos/t1/decisions", nil)
				tc.edit(req)
				if lifecycleapi.OwnPersonFullDevice(req) {
					t.Fatalf("%s: OwnPersonFullDevice unexpectedly returned true", tc.name)
				}
			})
		}
	})
}

type captureCancelHost struct {
	mu            sync.Mutex
	calls         int
	gotDecisionID string
	err           error
}

func (h *captureCancelHost) TodosReadable(_ context.Context, _ http.ResponseWriter) bool { return true }

func (h *captureCancelHost) CancelAndReply(ctx context.Context, w http.ResponseWriter, _ *http.Request, _, _ string, _ *int64) error {
	h.mu.Lock()
	h.calls++
	h.gotDecisionID = lifecycleapi.OwnerCancelDecision(ctx)
	err := h.err
	h.mu.Unlock()
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/json")
	return json.NewEncoder(w).Encode(map[string]any{"ok": true})
}

func TestServeCancelOwnerCancelDecisionIdentityAndErrors(t *testing.T) {
	t.Run("non_owner_device_rejected_403", func(t *testing.T) {
		for _, hdrs := range []map[string]string{
			{},
			{assistantwire.RoleHeader: "full"},
			{assistantwire.RoleHeader: "full", assistantwire.PersonHeader: "1", assistantwire.ExtensionHeader: "ext-1"},
		} {
			h := &captureCancelHost{}
			req := httptest.NewRequest(http.MethodPost, "/api/v1/todos/t1/cancel", strings.NewReader(`{"owner_cancel_decision_id":"dec_1"}`))
			for k, v := range hdrs {
				req.Header.Set(k, v)
			}
			req.SetPathValue("id", "t1")
			rec := httptest.NewRecorder()
			lifecycleapi.ServeCancel(h)(rec, req)
			if rec.Code != http.StatusForbidden || h.calls != 0 {
				t.Fatalf("hdrs=%v: status=%d calls=%d, want 403/0", hdrs, rec.Code, h.calls)
			}
		}
	})

	t.Run("owner_device_passes_decision_id_and_maps_conflict", func(t *testing.T) {
		h := &captureCancelHost{}
		req := httptest.NewRequest(http.MethodPost, "/api/v1/todos/t1/cancel", strings.NewReader(`{"owner_cancel_decision_id":"  dec_1  "}`))
		setOwnerDeviceHeaders(req)
		req.SetPathValue("id", "t1")
		rec := httptest.NewRecorder()
		lifecycleapi.ServeCancel(h)(rec, req)
		if rec.Code != http.StatusOK || h.gotDecisionID != "dec_1" {
			t.Fatalf("status=%d decision=%q, want 200/dec_1", rec.Code, h.gotDecisionID)
		}

		h.err = taskapp.ErrOwnerCancelRecovery
		req2 := httptest.NewRequest(http.MethodPost, "/api/v1/todos/t1/cancel", strings.NewReader(`{"owner_cancel_decision_id":"dec_bad"}`))
		setOwnerDeviceHeaders(req2)
		req2.SetPathValue("id", "t1")
		rec2 := httptest.NewRecorder()
		lifecycleapi.ServeCancel(h)(rec2, req2)
		if rec2.Code != http.StatusConflict || !strings.Contains(rec2.Body.String(), `"state_conflict"`) {
			t.Fatalf("status=%d body=%s, want 409 state_conflict", rec2.Code, rec2.Body.String())
		}
	})
}

func TestParsePatchOwnerCancelValidation(t *testing.T) {
	t.Run("non_owner_device_403", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPatch, "/api/v1/todos/t1", strings.NewReader(`{"done":true,"owner_cancel_decision_id":"dec_1"}`))
		req.Header.Set(assistantwire.RoleHeader, "full")
		rec := httptest.NewRecorder()
		_, _, _, _, _, _, _, _, ok := lifecycleapi.ParsePatchRequest(rec, req, true, false, "", "")
		if ok || rec.Code != http.StatusForbidden {
			t.Fatalf("ok=%v code=%d, want false/403", ok, rec.Code)
		}
	})

	t.Run("requires_done_true", func(t *testing.T) {
		for _, body := range []string{
			`{"owner_cancel_decision_id":"dec_1"}`,
			`{"done":false,"owner_cancel_decision_id":"dec_1"}`,
		} {
			req := httptest.NewRequest(http.MethodPatch, "/api/v1/todos/t1", strings.NewReader(body))
			setOwnerDeviceHeaders(req)
			rec := httptest.NewRecorder()
			_, _, _, _, _, _, _, _, ok := lifecycleapi.ParsePatchRequest(rec, req, true, false, "", "")
			if ok || rec.Code != http.StatusBadRequest {
				t.Fatalf("body=%s: ok=%v code=%d, want false/400", body, ok, rec.Code)
			}
		}
	})

	t.Run("rejects_mixed_unrelated_edits", func(t *testing.T) {
		for _, body := range []string{
			`{"done":true,"owner_cancel_decision_id":"dec_1","title":"Changed"}`,
			`{"done":true,"owner_cancel_decision_id":"dec_1","notes":"Changed"}`,
			`{"done":true,"owner_cancel_decision_id":"dec_1","priority":"high"}`,
			`{"done":true,"owner_cancel_decision_id":"dec_1","project":"proj"}`,
			`{"done":true,"owner_cancel_decision_id":"dec_1","part_of":"p1"}`,
			`{"done":true,"owner_cancel_decision_id":"dec_1","owner_requested":true}`,
		} {
			req := httptest.NewRequest(http.MethodPatch, "/api/v1/todos/t1", strings.NewReader(body))
			setOwnerDeviceHeaders(req)
			rec := httptest.NewRecorder()
			_, _, _, _, _, _, _, _, ok := lifecycleapi.ParsePatchRequest(rec, req, true, false, "", "")
			if ok || rec.Code != http.StatusBadRequest {
				t.Fatalf("body=%s: ok=%v code=%d, want false/400", body, ok, rec.Code)
			}
		}
	})

	t.Run("accepts_done_true_with_version_and_close_guard_fields", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPatch, "/api/v1/todos/t1", strings.NewReader(`{"done":true,"expected_version":4,"require_close_guard":true,"force":true,"force_reason":"stop now","owner_cancel_decision_id":" dec_1 "}`))
		setOwnerDeviceHeaders(req)
		rec := httptest.NewRecorder()
		edit, _, _, _, force, forceReason, decID, reqGuard, ok := lifecycleapi.ParsePatchRequest(rec, req, true, false, "", "")
		if !ok || edit.Done == nil || !*edit.Done || edit.ExpectedVersion == nil || *edit.ExpectedVersion != 4 || !force || forceReason != "stop now" || decID != "dec_1" || !reqGuard {
			t.Fatalf("unexpected parse result: ok=%v edit=%+v force=%v reason=%q dec=%q guard=%v", ok, edit, force, forceReason, decID, reqGuard)
		}
	})
}

func TestServeDeleteOwnerCancelContract(t *testing.T) {
	t.Run("query_and_body_parsing_and_identity", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			target   string
			body     string
			ownerDev bool
			wantCode int
			wantDec  string
			wantVer  *int64
		}{
			{name: "ordinary_delete", target: "/api/v1/todos/t1", wantCode: 200},
			{name: "query_owner_device", target: "/api/v1/todos/t1?owner_cancel_decision_id=dec_1&expected_version=2", ownerDev: true, wantCode: 200, wantDec: "dec_1", wantVer: ptrInt64(2)},
			{name: "body_owner_device", target: "/api/v1/todos/t1", body: `{"owner_cancel_decision_id":"dec_2","expected_version":5}`, ownerDev: true, wantCode: 200, wantDec: "dec_2", wantVer: ptrInt64(5)},
			{name: "matching_query_and_body", target: "/api/v1/todos/t1?owner_cancel_decision_id=dec_1&expected_version=2", body: `{"owner_cancel_decision_id":"dec_1","expected_version":2}`, ownerDev: true, wantCode: 200, wantDec: "dec_1", wantVer: ptrInt64(2)},
			{name: "matching_repeats", target: "/api/v1/tasks/t1?owner_cancel_decision_id=dec_1&owner_cancel_decision_id=+dec_1+&expected_version=02&expected_version=2", body: `{"owner_cancel_decision_id":"dec_1","expected_version":2}`, ownerDev: true, wantCode: 200, wantDec: "dec_1", wantVer: ptrInt64(2)},
			{name: "conflicting_repeated_decision", target: "/api/v1/todos/t1?owner_cancel_decision_id=dec_1&owner_cancel_decision_id=dec_2&owner_cancel_decision_id=dec_1", body: `{"owner_cancel_decision_id":"dec_1"}`, ownerDev: true, wantCode: 400},
			{name: "conflicting_repeated_version", target: "/api/v1/tasks/t1?owner_cancel_decision_id=dec_1&expected_version=0&expected_version=2", ownerDev: true, wantCode: 400},
			{name: "malformed_later_version", target: "/api/v1/todos/t1?owner_cancel_decision_id=dec_1&expected_version=2&expected_version=bad", ownerDev: true, wantCode: 400},
			{name: "negative_later_version", target: "/api/v1/todos/t1?owner_cancel_decision_id=dec_1&expected_version=2&expected_version=-1", ownerDev: true, wantCode: 400},
			{name: "blank_cannot_hide_decision", target: "/api/v1/todos/t1?owner_cancel_decision_id=&owner_cancel_decision_id=dec_1", wantCode: 403},
			{name: "blank_cannot_hide_version", target: "/api/v1/todos/t1?expected_version=&expected_version=0", ownerDev: true, wantCode: 400},
			{name: "conflicting_decision_id", target: "/api/v1/todos/t1?owner_cancel_decision_id=dec_1", body: `{"owner_cancel_decision_id":"dec_2"}`, ownerDev: true, wantCode: 400},
			{name: "conflicting_expected_version", target: "/api/v1/todos/t1?owner_cancel_decision_id=dec_1&expected_version=1", body: `{"expected_version":2}`, ownerDev: true, wantCode: 400},
			{name: "expected_version_without_decision", target: "/api/v1/todos/t1?expected_version=2", ownerDev: true, wantCode: 400},
			{name: "negative_expected_version", target: "/api/v1/todos/t1?owner_cancel_decision_id=dec_1&expected_version=-1", ownerDev: true, wantCode: 400},
			{name: "non_owner_device_403", target: "/api/v1/todos/t1?owner_cancel_decision_id=dec_1", ownerDev: false, wantCode: 403},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var gotDec string
				var gotVer *int64
				var deleteCalls int
				h := lifecycleapi.ServeDelete(
					func(context.Context, http.ResponseWriter) bool { return true },
					func(ctx context.Context, w http.ResponseWriter, _ *http.Request, _ string) error {
						deleteCalls++
						gotDec = lifecycleapi.OwnerCancelDecision(ctx)
						gotVer = lifecycleapi.OwnerCancelExpectedVersion(ctx)
						w.WriteHeader(http.StatusOK)
						return nil
					},
					func(error) bool { return false },
					func(error) bool { return false },
					func(context.Context, string, error) {},
				)
				req := httptest.NewRequest(http.MethodDelete, tc.target, strings.NewReader(tc.body))
				if tc.ownerDev {
					setOwnerDeviceHeaders(req)
				} else {
					req.Header.Set(assistantwire.RoleHeader, "full")
				}
				req.SetPathValue("id", "t1")
				rec := httptest.NewRecorder()
				h(rec, req)
				wantCalls := 0
				if tc.wantCode == http.StatusOK {
					wantCalls = 1
				}
				if deleteCalls != wantCalls {
					t.Errorf("delete called %d times, want %d", deleteCalls, wantCalls)
				}
				if rec.Code != tc.wantCode {
					t.Fatalf("status=%d body=%s, want %d", rec.Code, rec.Body.String(), tc.wantCode)
				}
				if tc.wantCode == 200 {
					if gotDec != tc.wantDec || (tc.wantVer == nil) != (gotVer == nil) || (tc.wantVer != nil && *gotVer != *tc.wantVer) {
						t.Fatalf("got dec=%q ver=%v, want %q/%v", gotDec, gotVer, tc.wantDec, tc.wantVer)
					}
				}
			})
		}
	})

	t.Run("maps_state_and_version_conflicts", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			err  error
			code string
		}{
			{name: "owner_cancel_invalid", err: taskapp.ErrOwnerCancelRecovery, code: "state_conflict"},
			{name: "version_conflict", err: db.NewTodoVersionConflict(1, 3), code: "version_conflict"},
		} {
			h := lifecycleapi.ServeDelete(
				func(context.Context, http.ResponseWriter) bool { return true },
				func(context.Context, http.ResponseWriter, *http.Request, string) error { return tc.err },
				func(error) bool { return false },
				func(error) bool { return false },
				func(context.Context, string, error) {},
			)
			req := httptest.NewRequest(http.MethodDelete, "/api/v1/todos/t1?owner_cancel_decision_id=dec_1", nil)
			setOwnerDeviceHeaders(req)
			req.SetPathValue("id", "t1")
			rec := httptest.NewRecorder()
			h(rec, req)
			if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"`+tc.code+`"`) {
				t.Fatalf("%s: status=%d body=%s, want 409 %s", tc.name, rec.Code, rec.Body.String(), tc.code)
			}
		}
	})
}

func waitGroupBoundedLifecycle(t *testing.T, wg *sync.WaitGroup, timeout time.Duration, label string) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		t.Fatalf("%s timed out after %v", label, timeout)
	}
}

func TestExecuteAndPatchOwnerCancelRecovery(t *testing.T) {
	t.Run("db_backed_store_without_atomic_interface_fails_closed", func(t *testing.T) {
		_, _, err := lifecycleapi.ExecuteOwnerCancelRecovery(context.Background(), struct{}{}, true, "todo_child", "", nil, time.Now(), false, "dec_1", "todo:decision@", time.RFC3339Nano, nil)
		if err == nil || !strings.Contains(err.Error(), "atomic owner-cancellation recovery") {
			t.Fatalf("expected fail-closed error, got %v", err)
		}
	})

	t.Run("storeless_clock_rollback_and_zero_time_share_monotonic_timestamp", func(t *testing.T) {
		base := time.Date(2026, 12, 28, 7, 0, 0, 0, time.UTC)
		invRaw, _ := json.Marshal(map[string]any{
			"version": 1, "confirmed": 1,
			"items": []map[string]any{{
				"id":          "f1",
				"summary":     "Finding 1",
				"next":        "Action 1",
				"source":      "audit#1",
				"reported_at": base.Add(time.Second),
				"disposition": map[string]any{"id": "f1", "follow_up_todo_id": "todo_child"},
			}},
		})
		sources := []db.TodoSupervisionRow{{TodoID: "todo_parent", InvestigationFindings: invRaw, UpdatedAt: base.Add(3 * time.Second)}}
		scopeHash, err := taskapp.OwnerCancelIntentScopeHash("todo_child", sources)
		if err != nil {
			t.Fatal(err)
		}
		cur := db.TodoRow{
			ID: "todo_child", StateRevision: 4, CreatedAt: base, UpdatedAt: base.Add(20 * time.Second),
		}
		dec := db.TodoDecisionRow{
			ID: "dec_intent_1", TodoID: "todo_child",
			Question: taskapp.DefaultOwnerCancelIntentQuestion, Choice: taskapp.DefaultOwnerCancelIntentChoice,
			Source: db.DecisionManual, SourceMessage: taskapp.OwnerCancelIntentSourceMessage("dec_intent_1", scopeHash, ""),
			CreatedAt: base.Add(30 * time.Second),
		}
		decisions := []db.TodoDecisionRow{dec}

		// Rolled-back request timestamp must advance strictly past cur.UpdatedAt and decision.CreatedAt.
		rolledBack := base.Add(-time.Hour)
		ver := cur.StateRevision
		row, updated, err := lifecycleapi.ExecuteOwnerCancelRecovery(context.Background(), nil, false, "todo_child", "Owner stopped", &ver, rolledBack, false, dec.ID, "todo:decision@", time.RFC3339Nano,
			func() (db.TodoRow, *db.TodoSupervisionRow, []db.TodoDecisionRow, json.RawMessage, []db.TodoSupervisionRow, error) {
				return cur, nil, decisions, nil, sources, nil
			})
		if err != nil {
			t.Fatalf("store-less recovery with rolled-back clock failed: %v", err)
		}
		wantStamp := db.MonotonicTodoRecoveryTimestamp(rolledBack, cur, decisions, dec)
		if row.DoneAt == nil || !row.DoneAt.Equal(wantStamp) || !row.UpdatedAt.Equal(wantStamp) {
			t.Fatalf("store-less stamp mismatch: done_at=%v updated_at=%v want=%v", row.DoneAt, row.UpdatedAt, wantStamp)
		}
		if !row.DoneAt.After(dec.CreatedAt) || !row.UpdatedAt.After(cur.UpdatedAt) {
			t.Fatalf("store-less clock regressed: done_at=%v updated_at=%v dec=%v cur=%v", row.DoneAt, row.UpdatedAt, dec.CreatedAt, cur.UpdatedAt)
		}
		if len(updated) != 1 || !updated[0].UpdatedAt.Equal(wantStamp) {
			t.Fatalf("store-less parent updated_at=%v want=%v", updated[0].UpdatedAt, wantStamp)
		}

		// Zero timestamp samples in-lock time and still advances past a future-skewed decision timestamp.
		future := time.Now().UTC().Truncate(time.Microsecond).Add(2 * time.Hour)
		futureDec := dec
		futureDec.CreatedAt = future
		row2, _, err := lifecycleapi.ExecuteOwnerCancelRecovery(context.Background(), nil, false, "todo_child", "Owner stopped", &ver, time.Time{}, false, futureDec.ID, "todo:decision@", time.RFC3339Nano,
			func() (db.TodoRow, *db.TodoSupervisionRow, []db.TodoDecisionRow, json.RawMessage, []db.TodoSupervisionRow, error) {
				return cur, nil, []db.TodoDecisionRow{futureDec}, nil, sources, nil
			})
		if err != nil {
			t.Fatalf("store-less recovery with zero time failed: %v", err)
		}
		if row2.DoneAt == nil || !row2.DoneAt.Equal(future.Add(time.Microsecond)) || !row2.UpdatedAt.Equal(future.Add(time.Microsecond)) {
			t.Fatalf("zero-time future-skew stamp mismatch: done_at=%v updated_at=%v want=%v", row2.DoneAt, row2.UpdatedAt, future.Add(time.Microsecond))
		}
	})

	t.Run("patch_preserves_unknown_fields_and_siblings_and_advances_updated_at", func(t *testing.T) {
		now := time.Date(2026, 12, 26, 3, 0, 0, 0, time.UTC)
		futureUpdated := now.Add(5 * time.Second)
		srcRaw, _ := json.Marshal(map[string]any{
			"version":   1,
			"confirmed": 1,
			"extra_top": "keep-me",
			"items": []map[string]any{{
				"id":        "f1",
				"extra_row": "keep-item",
				"disposition": map[string]any{
					"id":                 "f1",
					"follow_up_todo_ids": []string{"todo_sibling", "todo_child"},
				},
				"owner_abandoned_follow_ups": map[string]any{
					"todo_sibling": map[string]any{"id": "dec_sib", "todo_id": "todo_sibling", "choice": "Stop"},
				},
				"deleted_abandoned_follow_ups": map[string]any{
					"todo_sibling": "dec_sib",
					"todo_child":   "dec_old",
				},
			}},
		})
		src := db.TodoSupervisionRow{TodoID: "todo_parent", InvestigationFindings: srcRaw, UpdatedAt: futureUpdated}
		dec := db.TodoDecisionRow{ID: "dec_child", TodoID: "todo_child", Choice: "Stop work", CreatedAt: now}

		// Cancel mode clears child from deleted_abandoned_follow_ups while preserving sibling and advancing UpdatedAt.
		cancelled, err := lifecycleapi.PatchSourceSupervisionForOwnerCancel(src, []int{0}, "todo_child", dec, now, false)
		if err != nil {
			t.Fatal(err)
		}
		if !cancelled.UpdatedAt.After(futureUpdated) {
			t.Fatalf("UpdatedAt did not strictly advance: got %v, prev %v", cancelled.UpdatedAt, futureUpdated)
		}
		var doc map[string]any
		if err := json.Unmarshal(cancelled.InvestigationFindings, &doc); err != nil {
			t.Fatal(err)
		}
		if doc["extra_top"] != "keep-me" {
			t.Fatalf("lost extra top-level field: %+v", doc)
		}
		item := doc["items"].([]any)[0].(map[string]any)
		if item["extra_row"] != "keep-item" {
			t.Fatalf("lost extra item field: %+v", item)
		}
		delMap := item["deleted_abandoned_follow_ups"].(map[string]any)
		if delMap["todo_sibling"] != "dec_sib" || delMap["todo_child"] != nil {
			t.Fatalf("unexpected deleted map after cancel patch: %+v", delMap)
		}

		// Delete mode sets deleted_abandoned_follow_ups[todo_child] = dec.ID while preserving sibling.
		deleted, err := lifecycleapi.PatchSourceSupervisionForOwnerCancel(cancelled, []int{0}, "todo_child", dec, now, true)
		if err != nil {
			t.Fatal(err)
		}
		if !deleted.UpdatedAt.After(cancelled.UpdatedAt) {
			t.Fatalf("UpdatedAt did not advance on delete patch: got %v, prev %v", deleted.UpdatedAt, cancelled.UpdatedAt)
		}
		var doc2 map[string]any
		if err := json.Unmarshal(deleted.InvestigationFindings, &doc2); err != nil {
			t.Fatal(err)
		}
		delMap2 := doc2["items"].([]any)[0].(map[string]any)["deleted_abandoned_follow_ups"].(map[string]any)
		if delMap2["todo_sibling"] != "dec_sib" || delMap2["todo_child"] != "dec_child" {
			t.Fatalf("unexpected deleted map after delete patch: %+v", delMap2)
		}
	})

	t.Run("concurrent_http_serve_cancel_and_delete_race", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		h := &captureCancelHost{}
		cancelHandler := lifecycleapi.ServeCancel(h)
		deleteHandler := lifecycleapi.ServeDelete(
			func(context.Context, http.ResponseWriter) bool { return true },
			func(ctx context.Context, w http.ResponseWriter, _ *http.Request, _ string) error {
				if err := ctx.Err(); err != nil {
					return err
				}
				if lifecycleapi.OwnerCancelDecision(ctx) == "dec_bad" {
					return errors.Join(taskapp.ErrOwnerCancelRecovery)
				}
				w.WriteHeader(http.StatusOK)
				return nil
			},
			func(error) bool { return false },
			func(error) bool { return false },
			func(context.Context, string, error) {},
		)
		var wg sync.WaitGroup
		for i := range 16 {
			wg.Add(2)
			go func() {
				defer wg.Done()
				req := httptest.NewRequest(http.MethodPost, "/api/v1/todos/t1/cancel", strings.NewReader(`{"owner_cancel_decision_id":"dec_1"}`)).WithContext(ctx)
				setOwnerDeviceHeaders(req)
				req.SetPathValue("id", "t1")
				rec := httptest.NewRecorder()
				cancelHandler(rec, req)
				if rec.Code != http.StatusOK {
					t.Errorf("cancel status=%d", rec.Code)
				}
			}()
			go func(idx int) {
				defer wg.Done()
				dec := "dec_1"
				want := http.StatusOK
				if idx%2 == 1 {
					dec = "dec_bad"
					want = http.StatusConflict
				}
				req := httptest.NewRequest(http.MethodDelete, "/api/v1/todos/t1?owner_cancel_decision_id="+dec, nil).WithContext(ctx)
				setOwnerDeviceHeaders(req)
				req.SetPathValue("id", "t1")
				rec := httptest.NewRecorder()
				deleteHandler(rec, req)
				if rec.Code != want {
					t.Errorf("delete idx=%d status=%d want=%d", idx, rec.Code, want)
				}
			}(i)
		}
		waitGroupBoundedLifecycle(t, &wg, 10*time.Second, "concurrent http serve cancel and delete")
	})
}

func ptrInt64(v int64) *int64 { return &v }

type memIntentStore struct {
	mu           sync.Mutex
	cur          db.TodoRow
	decisions    []db.TodoDecisionRow
	sources      []db.TodoSupervisionRow
	onLockBefore func()
}

func (s *memIntentStore) IssueOwnerCancelIntent(
	ctx context.Context,
	id string,
	version *int64,
	plan func(db.TodoRow, []db.TodoDecisionRow, []db.TodoSupervisionRow) (db.TodoDecisionRow, bool, error),
) (db.TodoDecisionRow, bool, error) {
	if err := ctx.Err(); err != nil {
		return db.TodoDecisionRow{}, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return db.TodoDecisionRow{}, false, err
	}
	if s.onLockBefore != nil {
		s.onLockBefore()
	}
	if s.cur.ID != id {
		return db.TodoDecisionRow{}, false, db.ErrTodoNotFound
	}
	if err := db.CheckExpectedVersion(version, s.cur.StateRevision); err != nil {
		return db.TodoDecisionRow{}, false, err
	}
	all := make([]db.TodoDecisionRow, 0, len(s.decisions))
	for _, d := range s.decisions {
		if d.TodoID == id {
			all = append(all, d)
		}
	}
	row, insert, err := plan(s.cur, all, s.sources)
	if err != nil || !insert {
		return row, false, err
	}
	if row.SupersedesID != "" {
		for i := range s.decisions {
			if s.decisions[i].ID == row.SupersedesID {
				s.decisions[i].SupersededBy = row.ID
			}
		}
	}
	s.decisions = append(s.decisions, row)
	s.cur.UpdatedAt = row.CreatedAt
	return row, true, nil
}

func TestServeTodoDecisionCreateOwnerCancelIntent(t *testing.T) {
	base := time.Date(2026, 12, 28, 3, 0, 0, 0, time.UTC)
	invRaw, _ := json.Marshal(map[string]any{
		"version": 1, "confirmed": 1,
		"items": []map[string]any{{
			"id":          "f1",
			"reported_at": base.Add(time.Second),
			"disposition": map[string]any{"id": "f1", "follow_up_todo_id": "t1"},
		}},
	})

	newHandler := func(store any) (http.HandlerFunc, *atomic.Int64) {
		var seq atomic.Int64
		var notifies atomic.Int64
		h := lifecycleapi.ServeTodoDecisionCreate(
			func(r *http.Request) bool {
				role := r.Header.Get(assistantwire.RoleHeader)
				return role == "" || role == "full" || role == "extension"
			},
			func(_ context.Context, _ http.ResponseWriter) (any, bool) { return store, true },
			func(id string) bool { return id == "t1" },
			func(w http.ResponseWriter, _ *http.Request, _, _ string) { w.WriteHeader(http.StatusOK) },
			func() string { return fmt.Sprintf("dec_%d", seq.Add(1)) },
			func() time.Time { return base.Add(10 * time.Second) },
			func(s string) string { return strings.TrimSpace(s) },
			func(_ context.Context, _ any, _ db.TodoDecisionRow) (bool, error) { return true, nil },
			func(_ context.Context, _ db.TodoDecisionRow) { notifies.Add(1) },
			func(w http.ResponseWriter, err error) { http.Error(w, err.Error(), http.StatusInternalServerError) },
		)
		return h, &notifies
	}

	t.Run("identity_and_validation_gates", func(t *testing.T) {
		st := &memIntentStore{
			cur:     db.TodoRow{ID: "t1", StateRevision: 2, CreatedAt: base},
			sources: []db.TodoSupervisionRow{{TodoID: "p1", InvestigationFindings: invRaw}},
		}
		h, notifies := newHandler(st)

		// Non-full-device callers rejected with 403.
		for _, tc := range []struct {
			name string
			hdrs map[string]string
		}{
			{name: "anonymous_no_headers", hdrs: map[string]string{}},
			{name: "full_without_person", hdrs: map[string]string{assistantwire.RoleHeader: "full"}},
			{name: "full_person_zero", hdrs: map[string]string{assistantwire.RoleHeader: "full", assistantwire.PersonHeader: "0"}},
			{name: "readonly", hdrs: map[string]string{assistantwire.RoleHeader: "readonly", assistantwire.PersonHeader: "1"}},
			{name: "answer_only", hdrs: map[string]string{assistantwire.RoleHeader: "answer", assistantwire.PersonHeader: "1"}},
			{name: "extension_role", hdrs: map[string]string{assistantwire.RoleHeader: "extension", assistantwire.ExtensionHeader: "ext-1", assistantwire.PersonHeader: "1"}},
			{name: "full_with_extension_header", hdrs: map[string]string{assistantwire.RoleHeader: "full", assistantwire.PersonHeader: "1", assistantwire.ExtensionHeader: "ext-1"}},
		} {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/todos/t1/decisions", strings.NewReader(`{"owner_cancel_intent":true,"expected_version":2}`))
			for k, v := range tc.hdrs {
				req.Header.Set(k, v)
			}
			req.SetPathValue("id", "t1")
			rec := httptest.NewRecorder()
			h(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("%s: status=%d body=%s, want 403", tc.name, rec.Code, rec.Body.String())
			}
		}

		// Invalid field combinations rejected with 400.
		for _, body := range []string{
			`{"owner_cancel_intent":true,"expected_version":-1}`,
			`{"owner_cancel_intent":true,"source":"card"}`,
			`{"owner_cancel_intent":true,"source":"outcome"}`,
			`{"owner_cancel_intent":true,"source":"reported"}`,
			`{"owner_cancel_intent":true,"ref":"ext-ref"}`,
			`{"owner_cancel_intent":true,"idempotency_key":"bad\nkey"}`,
			`{"owner_cancel_intent":true,"idempotency_key":"` + strings.Repeat("k", lifecycleapi.DecisionRefMax+1) + `"}`,
			`{"question":"Q","choice":"C","expected_version":2}`,
			`{"question":"Q","choice":"C","expected_version":-1}`,
			`{"question":"Q","choice":"C","idempotency_key":"k1"}`,
		} {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/todos/t1/decisions", strings.NewReader(body))
			setOwnerDeviceHeaders(req)
			req.SetPathValue("id", "t1")
			rec := httptest.NewRecorder()
			h(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("body=%s: status=%d body=%s, want 400", body, rec.Code, rec.Body.String())
			}
		}

		// Stale or non-existent supersedes_id on owner_cancel_intent fails closed with 409 state_conflict.
		supReq := httptest.NewRequest(http.MethodPost, "/api/v1/todos/t1/decisions", strings.NewReader(`{"owner_cancel_intent":true,"expected_version":2,"supersedes_id":"dec_old"}`))
		setOwnerDeviceHeaders(supReq)
		supReq.SetPathValue("id", "t1")
		supRec := httptest.NewRecorder()
		h(supRec, supReq)
		if supRec.Code != http.StatusConflict || !strings.Contains(supRec.Body.String(), `"state_conflict"`) {
			t.Fatalf("stale supersedes_id: status=%d body=%s, want 409 state_conflict", supRec.Code, supRec.Body.String())
		}

		// Missing target returns 404 before body decode (preserving regular POST /decisions 404 compatibility).
		for _, body := range []string{`{invalid-json`, `{"question":"","choice":""}`, `{"owner_cancel_intent":true}`} {
			missReq := httptest.NewRequest(http.MethodPost, "/api/v1/todos/missing/decisions", strings.NewReader(body))
			setOwnerDeviceHeaders(missReq)
			missReq.SetPathValue("id", "missing")
			missRec := httptest.NewRecorder()
			h(missRec, missReq)
			if missRec.Code != http.StatusNotFound {
				t.Fatalf("missing todo body=%s: status=%d body=%s, want 404", body, missRec.Code, missRec.Body.String())
			}
		}

		// Version conflict returns 409 version_conflict with current_version=2 and inserts nothing.
		req := httptest.NewRequest(http.MethodPost, "/api/v1/todos/t1/decisions", strings.NewReader(`{"owner_cancel_intent":true,"expected_version":1}`))
		setOwnerDeviceHeaders(req)
		req.SetPathValue("id", "t1")
		rec := httptest.NewRecorder()
		h(rec, req)
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"version_conflict"`) || !strings.Contains(rec.Body.String(), `"current_version":2`) {
			t.Fatalf("version conflict: status=%d body=%s", rec.Code, rec.Body.String())
		}
		if notifies.Load() != 0 || len(st.decisions) != 0 {
			t.Fatalf("rejected calls mutated state: notifies=%d decisions=%d", notifies.Load(), len(st.decisions))
		}
	})

	t.Run("timestamp_sampled_inside_lock_and_clamped_past_updated_at", func(t *testing.T) {
		var clockMu sync.Mutex
		clock := base.Add(2 * time.Second)
		st := &memIntentStore{
			cur:     db.TodoRow{ID: "t1", StateRevision: 2, CreatedAt: base, UpdatedAt: base.Add(20 * time.Second)},
			sources: []db.TodoSupervisionRow{{TodoID: "p1", InvestigationFindings: invRaw}},
			onLockBefore: func() {
				clockMu.Lock()
				clock = base.Add(25 * time.Second)
				clockMu.Unlock()
			},
		}
		var seq atomic.Int64
		h := lifecycleapi.ServeTodoDecisionCreate(
			func(*http.Request) bool { return true },
			func(context.Context, http.ResponseWriter) (any, bool) { return st, true },
			func(id string) bool { return id == "t1" },
			func(http.ResponseWriter, *http.Request, string, string) {},
			func() string { return fmt.Sprintf("dec_%d", seq.Add(1)) },
			func() time.Time {
				clockMu.Lock()
				defer clockMu.Unlock()
				return clock
			},
			func(s string) string { return strings.TrimSpace(s) },
			func(context.Context, any, db.TodoDecisionRow) (bool, error) { return true, nil },
			nil,
			func(w http.ResponseWriter, err error) { http.Error(w, err.Error(), http.StatusInternalServerError) },
		)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/todos/t1/decisions", strings.NewReader(`{"owner_cancel_intent":true,"expected_version":2}`))
		setOwnerDeviceHeaders(req)
		req.SetPathValue("id", "t1")
		rec := httptest.NewRecorder()
		h(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("issue status=%d body=%s", rec.Code, rec.Body.String())
		}
		var out struct {
			Decision db.TodoDecisionRow `json:"decision"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if !out.Decision.CreatedAt.Equal(base.Add(25 * time.Second)) {
			t.Fatalf("CreatedAt=%v, want in-lock clock %v", out.Decision.CreatedAt, base.Add(25*time.Second))
		}
	})

	t.Run("store_without_atomic_intent_interface_fails_closed_503", func(t *testing.T) {
		h, _ := newHandler(struct{}{})
		req := httptest.NewRequest(http.MethodPost, "/api/v1/todos/t1/decisions", strings.NewReader(`{"owner_cancel_intent":true,"expected_version":0}`))
		setOwnerDeviceHeaders(req)
		req.SetPathValue("id", "t1")
		rec := httptest.NewRecorder()
		h(rec, req)
		if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), `"store_unavailable"`) {
			t.Fatalf("unsupported store: status=%d body=%s, want 503 store_unavailable", rec.Code, rec.Body.String())
		}
	})

	t.Run("cancelled_context_fails_promptly_without_mutation", func(t *testing.T) {
		st := &memIntentStore{
			cur:     db.TodoRow{ID: "t1", StateRevision: 4, CreatedAt: base, UpdatedAt: base.Add(time.Second)},
			sources: []db.TodoSupervisionRow{{TodoID: "p1", InvestigationFindings: invRaw}},
		}
		h, notifies := newHandler(st)
		canceledCtx, cancel := context.WithCancel(t.Context())
		cancel()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/todos/t1/decisions", strings.NewReader(`{"owner_cancel_intent":true,"expected_version":4}`)).WithContext(canceledCtx)
		setOwnerDeviceHeaders(req)
		req.SetPathValue("id", "t1")
		rec := httptest.NewRecorder()
		h(rec, req)
		if rec.Code == http.StatusOK || len(st.decisions) != 0 || notifies.Load() != 0 {
			t.Fatalf("cancelled ctx unexpectedly mutated state: status=%d decisions=%d notifies=%d", rec.Code, len(st.decisions), notifies.Load())
		}
	})

	t.Run("concurrent_duplicate_issuance_and_late_retry_race", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()

		st := &memIntentStore{
			cur:     db.TodoRow{ID: "t1", StateRevision: 4, CreatedAt: base, UpdatedAt: base.Add(time.Second)},
			sources: []db.TodoSupervisionRow{{TodoID: "p1", InvestigationFindings: invRaw}},
		}
		h, notifies := newHandler(st)

		const workers = 16
		var wg sync.WaitGroup
		ids := make([]string, workers)
		var insertedCount atomic.Int64
		for i := range workers {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				req := httptest.NewRequest(http.MethodPost, "/api/v1/todos/t1/decisions", strings.NewReader(`{"owner_cancel_intent":true,"expected_version":4,"reason":"Stop follow-up","idempotency_key":"idem-key-alpha"}`)).WithContext(ctx)
				setOwnerDeviceHeaders(req)
				req.SetPathValue("id", "t1")
				rec := httptest.NewRecorder()
				h(rec, req)
				if rec.Code != http.StatusOK {
					t.Errorf("worker %d: status=%d body=%s", idx, rec.Code, rec.Body.String())
					return
				}
				var out struct {
					Decision db.TodoDecisionRow `json:"decision"`
					Inserted bool               `json:"inserted"`
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
					t.Errorf("worker %d decode: %v", idx, err)
					return
				}
				ids[idx] = out.Decision.ID
				if out.Inserted {
					insertedCount.Add(1)
				}
			}(i)
		}
		waitGroupBoundedLifecycle(t, &wg, 10*time.Second, "concurrent duplicate issuance phase 1")

		if insertedCount.Load() != 1 || notifies.Load() != 1 || len(st.decisions) != 1 {
			t.Fatalf("inserted=%d notifies=%d stored=%d, want 1/1/1", insertedCount.Load(), notifies.Load(), len(st.decisions))
		}
		firstID := ids[0]
		for i := range workers {
			if ids[i] == "" || ids[i] != firstID {
				t.Fatalf("worker %d got id %q, want %q", i, ids[i], firstID)
			}
		}

		// Race an intentional replacement from device B (supersedes_id=firstID) against late retries from device A.
		var replacedID atomic.Value
		for i := range 12 {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				var body string
				if idx%3 == 0 {
					body = fmt.Sprintf(`{"owner_cancel_intent":true,"expected_version":4,"reason":"Second client reason","supersedes_id":%q,"idempotency_key":"idem-key-beta"}`, firstID)
				} else if idx%3 == 1 {
					body = `{"owner_cancel_intent":true,"expected_version":4,"reason":"Stop follow-up","idempotency_key":"idem-key-alpha"}`
				} else {
					body = `{"owner_cancel_intent":true,"expected_version":4,"reason":"Late conflicting without fence"}`
				}
				req := httptest.NewRequest(http.MethodPost, "/api/v1/todos/t1/decisions", strings.NewReader(body)).WithContext(ctx)
				setOwnerDeviceHeaders(req)
				req.SetPathValue("id", "t1")
				rec := httptest.NewRecorder()
				h(rec, req)
				switch idx % 3 {
				case 0:
					if rec.Code != http.StatusOK {
						t.Errorf("device B replace idx=%d: status=%d body=%s, want 200", idx, rec.Code, rec.Body.String())
						return
					}
					var out struct {
						Decision db.TodoDecisionRow `json:"decision"`
					}
					if err := json.Unmarshal(rec.Body.Bytes(), &out); err == nil && out.Decision.ID != "" {
						replacedID.Store(out.Decision.ID)
					}
				case 1:
					if rec.Code != http.StatusOK && rec.Code != http.StatusConflict {
						t.Errorf("device A late retry idx=%d: status=%d body=%s, want 200 or 409", idx, rec.Code, rec.Body.String())
					}
				case 2:
					if rec.Code != http.StatusConflict {
						t.Errorf("un-fenced overwrite idx=%d: status=%d body=%s, want 409", idx, rec.Code, rec.Body.String())
					}
				}
			}(i)
		}
		waitGroupBoundedLifecycle(t, &wg, 10*time.Second, "concurrent replace vs late retry phase 2")

		finalID, _ := replacedID.Load().(string)
		if finalID == "" || finalID == firstID || len(st.decisions) != 2 {
			t.Fatalf("finalID=%q firstID=%q decisions=%+v", finalID, firstID, st.decisions)
		}
		// Late retry from device A after device B won must deterministically return 409.
		lateReq := httptest.NewRequest(http.MethodPost, "/api/v1/todos/t1/decisions", strings.NewReader(`{"owner_cancel_intent":true,"expected_version":4,"reason":"Stop follow-up","idempotency_key":"idem-key-alpha"}`)).WithContext(ctx)
		setOwnerDeviceHeaders(lateReq)
		lateReq.SetPathValue("id", "t1")
		lateRec := httptest.NewRecorder()
		h(lateRec, lateReq)
		if lateRec.Code != http.StatusConflict {
			t.Fatalf("post-replace late retry: status=%d body=%s, want 409", lateRec.Code, lateRec.Body.String())
		}
	})
}
