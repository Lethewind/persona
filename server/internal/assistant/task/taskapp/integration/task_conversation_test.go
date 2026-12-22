package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/taskconversation"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type independentTaskHub struct {
	*workspaceStartHub
	taskMu     sync.Mutex
	database   *db.DB
	fail       bool
	delivered  map[string]string
	beforeSend func(proto.Session)
}

func (h *independentTaskHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	if p.Method == assistantwire.DeviceAssistantSend {
		var params map[string]any
		if err := json.Unmarshal(p.Params, &params); err != nil {
			return nil, err
		}
		if params["session_id"] == nil || params["session_id"] == "" {
			h.wsMu.Lock()
			h.backendStarts = append(h.backendStarts, params)
			h.nextSessionSeq++
			sid := fmt.Sprintf("sess-fresh-%d", h.nextSessionSeq)
			h.wsMu.Unlock()
			session := proto.Session{MachineID: p.Device, SessionID: sid, Assistant: true, Status: proto.StatusIdle, UpdatedAt: time.Now().UTC()}
			h.resumeFakeHub.mu.Lock()
			h.resumeFakeHub.sessions[p.Device] = append(h.resumeFakeHub.sessions[p.Device], session)
			h.resumeFakeHub.mu.Unlock()
			return json.Marshal(map[string]any{"session_id": sid})
		}
	}
	if p.Method == proto.MethodStartStatus {
		h.wsMu.Lock()
		sid := h.nextSessionSeq
		h.wsMu.Unlock()
		if sid == 1 {
			return json.Marshal(proto.StartStatus{State: proto.StartStatusStarted, SessionID: "sess-fresh-1"})
		}
	}
	if p.Method == assistantwire.DeviceSessionSendOnce {
		var in struct {
			SessionID string `json:"session_id"`
			Text      string `json:"text"`
			ID        string `json:"client_msg_id"`
		}
		if err := json.Unmarshal(p.Params, &in); err != nil {
			return nil, err
		}
		session := proto.Session{MachineID: p.Device, SessionID: in.SessionID}
		if h.beforeSend != nil {
			h.beforeSend(session)
		}
		h.taskMu.Lock()
		defer h.taskMu.Unlock()
		if h.fail {
			return nil, errors.New("temporary first delivery failure")
		}
		h.delivered[in.ID] = in.Text
		return json.RawMessage(`{"ok":true}`), nil
	}
	return h.workspaceStartHub.DeviceCall(ctx, p)
}
func newIndependentTaskService(t *testing.T, database *db.DB) (*assistant.Service, *independentTaskHub) {
	t.Helper()
	h := &independentTaskHub{workspaceStartHub: newWorkspaceStartHub("/example/home", "/code/app"), database: database, delivered: map[string]string{}}
	s := restartIndependentTaskService(t, h, database)
	requireCleanupHTTP(t, s, http.MethodPut, "/api/v1/assistant", map[string]string{"machine_id": "server", "main": "conv1"})
	return s, h
}
func restartIndependentTaskService(t *testing.T, h *independentTaskHub, database *db.DB) *assistant.Service {
	t.Helper()
	options := assistant.Options{Hub: h, Logf: func(string, ...any) {}}
	if database != nil {
		store := repositorystore.New(database)
		options.Store = func() assistant.Store { return store }
	}
	s := assistant.New(options)
	t.Cleanup(s.Close)
	return s
}

type independentTaskReceipt struct {
	Session proto.Session `json:"session"`
	TaskID  string        `json:"task_id"`
}

func startIndependentTask(t *testing.T, s *assistant.Service, text, op string, status int) independentTaskReceipt {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"task": true, "prompt": text, "machine_id": "server"})
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/assistant/conversations", strings.NewReader(string(body)))
	r.Header.Set(assistant.RoleHeader, "full")
	if op != "" {
		r.Header.Set("X-Persona-Op-Id", op)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	var receipt independentTaskReceipt
	if w.Code != status || json.Unmarshal(w.Body.Bytes(), &receipt) != nil || receipt.Session.SessionID == "" || receipt.TaskID == "" {
		t.Fatalf("task start: %d %s", w.Code, w.Body)
	}
	return receipt
}

func TestTaskConversationAPICreatesIndependentTasksWithoutAGroup(t *testing.T) {
	s, h := newIndependentTaskService(t, nil)
	a := startIndependentTask(t, s, "TASK_A_PRIVATE_MARKER", "", http.StatusOK)
	b := startIndependentTask(t, s, "TASK_B_PRIVATE_MARKER", "", http.StatusOK)
	if a.Session.SessionID == b.Session.SessionID || a.TaskID == b.TaskID || len(h.delivered) != 2 {
		t.Fatalf("tasks shared execution: A=%+v B=%+v", a, b)
	}
	for _, receipt := range []independentTaskReceipt{a, b} {
		row := request[struct {
			Todo assistant.Todo `json:"todo"`
		}](t, s, http.MethodGet, "/api/v1/todos/"+receipt.TaskID, "full", nil, http.StatusOK).Todo
		if row.Thread != nil || row.Origin != "conv1" || row.Supervision == nil || len(row.Agents) != 1 || row.Agents[0].SessionID != receipt.Session.SessionID {
			t.Fatalf("task lost isolation or overview supervision: %+v", row)
		}
	}
	got := s.Context(t.Context(), assistant.ContextParams{MachineID: "server", SessionID: b.Session.SessionID, PrepareRecovery: true})
	if !strings.Contains(got.Text, "TASK_B_PRIVATE_MARKER") || strings.Contains(got.Text+got.Recovery, "TASK_A_PRIVATE_MARKER") {
		t.Fatalf("B inherited A: %+v", got)
	}
}

func TestTaskConversationPersistsBindingBeforeDeliveryAndAcrossRestart(t *testing.T) {
	database := openIsolatedManagerDB(t)
	s, h := newIndependentTaskService(t, database)
	checked := false
	h.beforeSend = func(session proto.Session) {
		row, err := database.GetTodo(t.Context(), taskconversation.ID(session))
		if err != nil || row == nil {
			t.Fatalf("instruction preceded task persistence: %v", err)
		}
		links, err := database.ListAllTodoAgents(t.Context())
		if err != nil || len(links) != 1 || links[0].TodoID != row.ID || links[0].SessionID != session.SessionID || links[0].Via != taskconversation.Via {
			t.Fatalf("instruction preceded its binding: %+v %v", links, err)
		}
		checked = true
	}
	receipt := startIndependentTask(t, s, "PERSISTED_TASK_REQUEST", "", http.StatusOK)
	if !checked {
		t.Fatal("first delivery was not checked")
	}
	s.Close()
	restored := restartIndependentTaskService(t, h, database)
	got := restored.Context(t.Context(), assistant.ContextParams{MachineID: "server", SessionID: receipt.Session.SessionID, PrepareRecovery: true})
	if !strings.Contains(got.Text, receipt.TaskID) || !strings.Contains(got.Text, "PERSISTED_TASK_REQUEST") {
		t.Fatalf("restart lost task context: %+v", got)
	}
}

func TestTaskConversationUnknownStartReconcilesWithoutAnotherExecution(t *testing.T) {
	database := openIsolatedManagerDB(t)
	s, h := newIndependentTaskService(t, database)
	h.fail = true
	first := startIndependentTask(t, s, "RECOVERED_ORIGINAL_REQUEST", "00000000-0000-4000-8000-000000000017", http.StatusServiceUnavailable)
	s.Close()
	h.fail = false
	restored := restartIndependentTaskService(t, h, database)
	second := startIndependentTask(t, restored, "RECOVERED_ORIGINAL_REQUEST", "00000000-0000-4000-8000-000000000017", http.StatusOK)
	if first.Session.SessionID != second.Session.SessionID || first.TaskID != second.TaskID || len(h.backendStarts) != 1 || len(h.delivered) != 1 {
		t.Fatalf("recovery created another execution: first=%+v second=%+v starts=%d deliveries=%v", first, second, len(h.backendStarts), h.delivered)
	}
}

func TestTaskConversationAPIRejectsReadOnlyAndMain(t *testing.T) {
	s, h := newIndependentTaskService(t, nil)
	request[struct{}](t, s, http.MethodPost, "/api/v1/assistant/conversations", "readonly", map[string]any{"task": true, "prompt": "work"}, http.StatusForbidden)
	request[struct{}](t, s, http.MethodPost, "/api/v1/assistant/conversations", "full", map[string]any{"task": true, "prompt": "work", "main": true}, http.StatusConflict)
	if len(h.backendStarts) != 0 || len(h.delivered) != 0 {
		t.Fatal("refused input started work")
	}
}

func TestTaskConversationToolUsesTheSameTaskEntry(t *testing.T) {
	s, h := newIndependentTaskService(t, nil)
	out, err := runToolJSON(t, s, "conv1", "conversation_new", map[string]any{"task": true, "text": "Write a travel checklist", "machine_id": "server"})
	if err != nil || !strings.Contains(out, "Task: todo_") || len(h.delivered) != 1 {
		t.Fatalf("tool lost task mode: %s %v", out, err)
	}
}
