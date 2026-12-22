package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type resultHub struct {
	*rrHub
	corrected atomic.Bool
	attempts  atomic.Int32
}

func (h *resultHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	if p.Method == assistantwire.DeviceAssistantSend {
		h.attempts.Add(1)
		if !h.corrected.Load() {
			return nil, &rpc.Error{Code: proto.CodeOrchestratorOverrideUnsupported, Message: "model mismatch", Data: json.RawMessage(`{"delivered":"none","retryable":false}`)}
		}
		return json.RawMessage(`{"queued":true,"queued_durable":true}`), nil
	}
	return h.rrHub.DeviceCall(ctx, p)
}

// Fail only the turn ledger write that records a refusal. Relay state remains writable.
type refusalStore struct{ *db.DB }

func (st refusalStore) CompareSettingRevision(ctx context.Context, key string, expectedRev int64, value any) (int64, bool, error) {
	if key == "assistant.task_turns" {
		raw, err := json.Marshal(value)
		if err != nil {
			return 0, false, err
		}
		if strings.Contains(string(raw), `"orchestrator_conflict":true`) {
			return 0, false, errors.New("turn ledger write failed")
		}
	}
	return st.DB.CompareSettingRevision(ctx, key, expectedRev, value)
}

func resultService(t *testing.T, hub *resultHub, store assistant.Store) *assistant.Service {
	t.Helper()
	s := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return store }, Logf: safeTestLogf(t)})
	t.Cleanup(s.Close)
	return s
}

func readResult(t *testing.T, s *assistant.Service, id string) assistantwire.TaskResultReport {
	t.Helper()
	status, body := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/todos/"+id, nil)
	var detail struct {
		Todo struct {
			Result assistantwire.TaskResultReport `json:"result_report"`
		} `json:"todo"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &detail) != nil {
		t.Fatalf("read result: %d %s", status, body)
	}
	return detail.Todo.Result
}

func postResult(t *testing.T, s *assistant.Service, id string, result assistantwire.TaskResultID) int {
	t.Helper()
	status, _ := resumeHTTPJSON(t, s, http.MethodPost, "/api/v1/todos/"+id+"/send-result", map[string]assistantwire.TaskResultID{"result_id": result})
	return status
}

func reviewParent(h *resultHub, busy bool) proto.Session {
	row := proto.Session{SessionID: "main0001", MachineID: "server", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle}
	if busy {
		row.Status = proto.StatusWorking
		row.State = proto.StateWorking
	}
	h.setSessions("server", row)
	return row
}

func finishReviewTask(t *testing.T, s *assistant.Service, h *resultHub, worker string) {
	t.Helper()
	ref := assistant.SessionRef{MachineID: "box", SessionID: worker}
	s.TurnStarted(t.Context(), ref)
	now := time.Now().UTC()
	h.setItems(worker, closedCodexItems(now, "ordinary-result", "The requested checks passed.")...)
	h.setSessions("box", rr5Codex(worker, "box", "Codex parent", proto.StatusDone, proto.StateUnread, now, 31))
	s.TurnEnded(t.Context(), ref)
}

func TestTaskResultOrdinaryReviewModelRefusal(t *testing.T) {
	t.Cleanup(assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond))
	first, hub, database, id, worker := setupRRTaskWithDB(t, false)
	first.Close()
	h := &resultHub{rrHub: hub}
	s := resultService(t, h, database)
	finishReviewTask(t, s, h, worker)
	waitSettleUntil(t, "retryable model conflict", 7*time.Second, func() bool {
		return readResult(t, s, id).State == assistantwire.TaskResultRetryable
	})
	result := readResult(t, s, id)
	if !result.CanSend || result.ID == "" || !strings.Contains(result.Reason, "Antigravity") || result.Conversation != "main0001" {
		t.Fatalf("missing recovery: %+v", result)
	}
	if h.attempts.Load() != 1 {
		t.Fatalf("repeated initial send: %d", h.attempts.Load())
	}
	before := rr5RawTodo(t, s, id)["supervision"].(map[string]any)
	h.corrected.Store(true)
	for range 2 {
		if status := postResult(t, s, id, result.ID); status != http.StatusOK && status != http.StatusAccepted {
			t.Fatalf("retry after changing models: %d", status)
		}
	}
	waitSettleUntil(t, "the parent to receive the result", 7*time.Second, func() bool {
		return readResult(t, s, id).State == assistantwire.TaskResultDelivered
	})
	if h.judgeCalls.Load() != 1 || h.attempts.Load() != 2 {
		t.Fatalf("retry repeated work: judgments=%d sends=%d", h.judgeCalls.Load(), h.attempts.Load())
	}
	after := rr5RawTodo(t, s, id)["supervision"].(map[string]any)
	if after["state"] != "pending_review" || after["round"] != before["round"] || after["pending_since"] != before["pending_since"] {
		t.Fatalf("retry changed the pending review: %+v", after)
	}
}

func queuedResult(t *testing.T, database *db.DB) map[string]any {
	t.Helper()
	var state struct {
		Queue map[string][]map[string]any `json:"queue"`
	}
	if _, err := database.Setting(t.Context(), "assistant.relay", &state); err != nil {
		t.Fatal(err)
	}
	if q := state.Queue["main0001"]; len(q) > 0 {
		return q[0]
	}
	return nil
}

func TestTaskResultModelRefusalRecoversWriteAfterRestart(t *testing.T) {
	t.Cleanup(assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond))
	for _, tc := range []struct {
		name, refusal string
		queued        bool
		state         assistantwire.TaskResultState
	}{
		{name: "direct", state: assistantwire.TaskResultRetryable},
		{name: "queued", queued: true, state: assistantwire.TaskResultRetryable},
		{name: "unknown refusal", refusal: "from-newer-manager", queued: true, state: assistantwire.TaskResultUnconfirmed},
		{name: "invalid delivered refusal", refusal: "delivered", queued: true, state: assistantwire.TaskResultUnconfirmed},
		{name: "empty refusal", queued: true, state: assistantwire.TaskResultUnconfirmed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first, hub, database, id, worker := setupRRTaskWithDB(t, false)
			first.Close()
			h := &resultHub{rrHub: hub}
			reviewParent(h, tc.queued)
			s := resultService(t, h, refusalStore{database})
			finishReviewTask(t, s, h, worker)
			if tc.queued {
				waitSettleUntil(t, "queued review", 7*time.Second, func() bool { return queuedResult(t, database) != nil })
				s.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: []proto.Session{reviewParent(h, false)}})
			}
			waitSettleUntil(t, "durable refusal receipt", 7*time.Second, func() bool {
				return queuedResult(t, database)["review_refusal"] == string(assistantwire.TaskResultRetryable)
			})
			s.Close()
			if tc.queued {
				// A concurrent withdrawal or exhausted confirmation count cannot
				// erase a pending ledger write or restore the refused text.
				var state map[string]any
				if _, err := database.Setting(t.Context(), "assistant.relay", &state); err != nil {
					t.Fatal(err)
				}
				msg := state["queue"].(map[string]any)["main0001"].([]any)[0].(map[string]any)
				msg["withdrawn"], msg["confirm_fails"] = true, 3
				if tc.state == assistantwire.TaskResultUnconfirmed {
					msg["review_refusal"] = tc.refusal
				}
				if err := database.PutSetting(t.Context(), "assistant.relay", state); err != nil {
					t.Fatal(err)
				}
			}
			h.corrected.Store(true)
			next := resultService(t, h, database)
			next.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: []proto.Session{reviewParent(h, false)}})
			waitSettleUntil(t, "ledger receipt after restart", 7*time.Second, func() bool {
				return queuedResult(t, database) == nil && readResult(t, next, id).State == tc.state
			})
			result := readResult(t, next, id)
			if result.CanSend != (tc.state == assistantwire.TaskResultRetryable) || result.ID == "" || h.attempts.Load() != 1 {
				t.Fatalf("restart replayed a refusal: %+v attempts=%d", result, h.attempts.Load())
			}
			if !result.CanSend {
				if status := postResult(t, next, id, result.ID); status != http.StatusOK || h.attempts.Load() != 1 {
					t.Fatalf("unknown refusal became retryable: HTTP %d attempts=%d", status, h.attempts.Load())
				}
			}
			next.TurnStarted(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: worker})
			waitSettleUntil(t, "new work invalidates old result", 4*time.Second, func() bool { return readResult(t, next, id).ID == "" })
			if status := postResult(t, next, id, result.ID); status != http.StatusConflict {
				t.Fatalf("retry after new work: %d", status)
			}
		})
	}
}
