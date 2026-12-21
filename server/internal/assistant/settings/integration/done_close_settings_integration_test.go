package integration_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
)

func TestDoneCloseMinutesHTTPDefaultValidationAndSparseWrite(t *testing.T) {
	hub := newBatchTestHub("en", false)
	store := &platformtest.MemStore{}
	s := newBatchService(t, hub, store)

	type settingsView struct {
		DoneCloseMinutes int `json:"done_close_minutes"`
		IdleCloseHours   int `json:"idle_close_hours"`
	}
	get := func() settingsView {
		t.Helper()
		rec := assistantHTTPRequest(t, s, http.MethodGet, "/api/v1/assistant", "assistant", "full", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/assistant: %d %s", rec.Code, rec.Body.String())
		}
		var view settingsView
		if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
			t.Fatal(err)
		}
		return view
	}
	if got := get(); got.DoneCloseMinutes != 30 {
		t.Fatalf("unconfigured done_close_minutes = %d, want 30", got.DoneCloseMinutes)
	}
	for _, body := range []string{`{"done_close_minutes":-1}`, `{"done_close_minutes":525601}`} {
		rec := assistantHTTPRequest(t, s, http.MethodPut, "/api/v1/assistant", "assistant", "full", body)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid PUT %s: status=%d body=%s", body, rec.Code, rec.Body.String())
		}
		if got := get(); got.DoneCloseMinutes != 30 {
			t.Fatalf("invalid write changed the value to %d", got.DoneCloseMinutes)
		}
	}
	for _, body := range []string{`{"done_close_minutes":0}`, `{"done_close_minutes":45}`} {
		rec := assistantHTTPRequest(t, s, http.MethodPut, "/api/v1/assistant", "assistant", "full", body)
		if rec.Code != http.StatusOK {
			t.Fatalf("valid PUT %s: %d %s", body, rec.Code, rec.Body.String())
		}
	}
	if got := get(); got.DoneCloseMinutes != 45 {
		t.Fatalf("done_close_minutes = %d, want 45", got.DoneCloseMinutes)
	}

	// A sparse write that omits the field preserves the stored value; explicit zero is a separate valid write.
	if rec := assistantHTTPRequest(t, s, http.MethodPut, "/api/v1/assistant", "assistant", "full", `{"idle_close_hours":6}`); rec.Code != http.StatusOK {
		t.Fatalf("sparse idle PUT: %d %s", rec.Code, rec.Body.String())
	}
	if got := get(); got.DoneCloseMinutes != 45 || got.IdleCloseHours != 6 {
		t.Fatalf("sparse write changed settings: %+v", got)
	}
	if rec := assistantHTTPRequest(t, s, http.MethodPut, "/api/v1/assistant", "assistant", "full", `{"done_close_minutes":0}`); rec.Code != http.StatusOK {
		t.Fatalf("zero PUT: %d %s", rec.Code, rec.Body.String())
	}
	if got := get(); got.DoneCloseMinutes != 0 {
		t.Fatalf("explicit zero = %d, want off", got.DoneCloseMinutes)
	}

	// persona_settings reads the same profile field and effective value; the catalog binding guard
	// separately covers listing and every catalog key's owner.
	args, _ := json.Marshal(map[string]any{"action": "get", "key": "assistant.done_close_minutes"})
	res := s.Tool(t.Context(), assistant.ToolCall{Name: "persona_settings", Arguments: args, MachineID: "server", SessionID: "settings-test"})
	if text := toolText(res); strings.TrimSpace(text) != "0" {
		t.Fatalf("persona_settings get done_close_minutes = %q, want exactly 0", text)
	}

	badArgs, _ := json.Marshal(map[string]any{"action": "set", "key": "assistant.done_close_minutes", "value": 525601})
	badRes := s.Tool(t.Context(), assistant.ToolCall{Name: "persona_settings", Arguments: badArgs, MachineID: "server", SessionID: "settings-test"})
	if text := toolText(badRes); !strings.Contains(text, "525600") {
		t.Fatalf("persona_settings set 525601 = %q, want the documented upper bound rejection", text)
	}
}
