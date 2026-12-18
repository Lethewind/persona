package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/modapi"
)

// quietWireStore fills the one history read the Core detail route makes that the generic in-memory store declines:
// FeedByRef is empty for a freshly created task, so the timeline projection has no plan/feed rows.
type quietWireStore struct {
	*prereqTestStore
}

func (s *quietWireStore) FeedByRef(context.Context, string, []string, int) ([]db.FeedRow, error) {
	return nil, nil
}

// TestCoreTaskDetailAlwaysEmitsQuietKey pins the P1 contract from the W2-S1 review: GET /api/v1/tasks/{id} must
// serialize "quiet" on the detail task object even when it is false, because the shipped Apple and Android strict
// decoders require the key (CoreTaskWire.swift / CoreTaskDetail.kt). The list TaskSummary keeps "quiet" optional and
// omits it for a non-quiet task. The assertions inspect the raw JSON keys rather than a re-marshalled struct, which is
// what let the regression pass the typed list/detail parity guard.
func TestCoreTaskDetailAlwaysEmitsQuietKey(t *testing.T) {
	st := &quietWireStore{prereqTestStore: newPrereqTestStore()}
	svc := assistant.New(assistant.Options{
		ID:      "assistant",
		Hub:     prereqTestHub{},
		Devices: devices.New(devices.Options{}),
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
	})

	do := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		var reader = strings.NewReader(body)
		req := httptest.NewRequest(method, path, reader)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Persona-Role", "full")
		req.Header.Set("X-Persona-Manager", "assistant")
		w := httptest.NewRecorder()
		svc.ServeHTTP(w, req)
		return w
	}
	requireStatus := func(w *httptest.ResponseRecorder, want int, what string) {
		t.Helper()
		if w.Code != want {
			t.Fatalf("%s -> %d, want %d: %s", what, w.Code, want, w.Body.String())
		}
	}
	createTask := func(title string) string {
		t.Helper()
		w := do(http.MethodPost, "/api/v1/todos", `{"title":"`+title+`"}`)
		requireStatus(w, http.StatusOK, "create "+title)
		var out struct {
			Todo struct {
				ID string `json:"id"`
			} `json:"todo"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.Todo.ID == "" {
			t.Fatalf("create %q: %v %s", title, err, w.Body.String())
		}
		return out.Todo.ID
	}

	loudID := createTask("Loud task")
	mutedID := createTask("Muted task")
	requireStatus(do(http.MethodPut, "/api/v1/tasks/"+mutedID+"/quiet", `{"quiet":true}`), http.StatusOK, "mute")

	// strictDetail mirrors a strict decoder that requires the quiet key: a *bool stays nil when the key is absent.
	strictDetail := func(id string) map[string]json.RawMessage {
		t.Helper()
		w := do(http.MethodGet, "/api/v1/tasks/"+id, "")
		requireStatus(w, http.StatusOK, "detail "+id)
		var envelope struct {
			Task map[string]json.RawMessage `json:"task"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
			t.Fatalf("detail %s: %v %s", id, err, w.Body.String())
		}
		if envelope.Task == nil {
			t.Fatalf("detail %s has no task object: %s", id, w.Body.String())
		}
		return envelope.Task
	}
	assertQuietKey := func(raw map[string]json.RawMessage, want bool) {
		t.Helper()
		key, ok := raw["quiet"]
		if !ok {
			t.Fatalf("detail task omitted required \"quiet\" key: %s", mustJSON(raw))
		}
		var got bool
		if err := json.Unmarshal(key, &got); err != nil || got != want {
			t.Fatalf("detail quiet = %s (%v), want %t", string(key), err, want)
		}
		// The key must decode into a required, non-pointer Bool in the strict client contract.
		var strict struct {
			Quiet *bool `json:"quiet"`
		}
		if err := json.Unmarshal(mustJSON(raw), &strict); err != nil {
			t.Fatalf("strict decode: %v", err)
		}
		if strict.Quiet == nil {
			t.Fatal("strict decoder found no required quiet value")
		}
		if *strict.Quiet != want {
			t.Fatalf("strict quiet = %t, want %t", *strict.Quiet, want)
		}
	}

	assertQuietKey(strictDetail(loudID), false)
	assertQuietKey(strictDetail(mutedID), true)

	// The list summary keeps quiet optional: a non-quiet row omits the key; a muted row carries true.
	w := do(http.MethodGet, "/api/v1/tasks", "")
	requireStatus(w, http.StatusOK, "list")
	var list struct {
		Tasks []map[string]json.RawMessage `json:"tasks"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
		t.Fatalf("list decode: %v %s", err, w.Body.String())
	}
	byID := map[string]map[string]json.RawMessage{}
	for _, row := range list.Tasks {
		var id string
		if err := json.Unmarshal(row["id"], &id); err != nil {
			t.Fatalf("list row id: %v", err)
		}
		byID[id] = row
	}
	loudRow, ok := byID[loudID]
	if !ok {
		t.Fatalf("loud task %s missing from list of %d", loudID, len(list.Tasks))
	}
	if _, present := loudRow["quiet"]; present {
		t.Fatalf("list must omit quiet for a non-quiet task, got %s", mustJSON(loudRow))
	}
	mutedRow, ok := byID[mutedID]
	if !ok {
		t.Fatalf("muted task %s missing from list", mutedID)
	}
	if q, present := mutedRow["quiet"]; !present {
		t.Fatal("list must include quiet:true for a muted task")
	} else {
		var got bool
		if err := json.Unmarshal(q, &got); err != nil || !got {
			t.Fatalf("muted list quiet = %s, want true", string(q))
		}
	}
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		return []byte("<marshal error>")
	}
	return b
}
