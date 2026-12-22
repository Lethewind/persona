package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type permissionSettingsHub struct {
	*batchTestHub
	sends atomic.Int64
}

func newPermissionSettingsHub() *permissionSettingsHub {
	return &permissionSettingsHub{batchTestHub: newBatchTestHub("en", false, assistant.Device{ID: "server", Online: true})}
}

func (h *permissionSettingsHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	if call.Method == assistantwire.DeviceSessionSend || call.Method == assistantwire.DeviceSessionStart {
		h.sends.Add(1)
	}
	return h.batchTestHub.DeviceCall(ctx, call)
}

func newPermissionManager(t *testing.T, hub *permissionSettingsHub, st *platformtest.MemStore, id string) *assistant.Service {
	t.Helper()
	s := assistant.New(assistant.Options{
		ID: id, Hub: hub,
		Store: func() assistant.Store { return st },
		Logf:  safeBatchLogf(t),
	})
	t.Cleanup(s.Close)
	return s
}

type permissionSettingsView struct {
	assistant.Settings
	Manager            string `json:"manager"`
	PermissionDefaults struct {
		Version int      `json:"version"`
		Manager string   `json:"manager"`
		Modes   []string `json:"modes"`
	} `json:"permission_defaults"`
}

func permissionSettingsRequest(t *testing.T, s *assistant.Service, method, path, target, role, body string) (*httptest.ResponseRecorder, permissionSettingsView) {
	t.Helper()
	w := assistantHTTPRequest(t, s, method, path, target, role, body)
	var view permissionSettingsView
	if w.Code == http.StatusOK {
		if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil {
			t.Fatal(err)
		}
	}
	return w, view
}

func readReadonlyMode(t *testing.T, s *assistant.Service, id string) string {
	t.Helper()
	w, view := permissionSettingsRequest(t, s, http.MethodGet, "/api/v1/assistant", id, "full", "")
	if w.Code != http.StatusOK {
		t.Fatalf("read mode: %d %s", w.Code, w.Body)
	}
	return view.ReadonlyMode
}

func storedPermissionSettings(t *testing.T, st *platformtest.MemStore) assistant.Settings {
	t.Helper()
	var settings assistant.Settings
	if _, err := st.Setting(t.Context(), "assistant", &settings); err != nil {
		t.Fatal(err)
	}
	return settings
}

func TestDefaultPermissionSettingsScopeAndReload(t *testing.T) {
	st := &platformtest.MemStore{}
	f := newPermissionSettingsHub()
	if err := st.PutSetting(t.Context(), "assistant", assistant.Settings{
		Main: "existing-main", Launcher: "claude", Former: []assistant.FormerMain{{MachineID: "server", SessionID: "old-main"}},
	}); err != nil {
		t.Fatal(err)
	}
	s := newPermissionManager(t, f, st, "assistant")
	w, view := permissionSettingsRequest(t, s, "GET", "/api/v1/assistant", "assistant", "full", "")
	if w.Code != 200 || view.Manager != "assistant" || view.DefaultPermissionMode != "" || view.PermissionDefaults.Version != 1 ||
		view.PermissionDefaults.Manager != view.Manager || !reflect.DeepEqual(view.PermissionDefaults.Modes, proto.PermissionModes) {
		t.Fatalf("legacy defaults: %d %+v", w.Code, view)
	}
	before := storedPermissionSettings(t, st)
	w, _ = permissionSettingsRequest(t, s, "PUT", "/api/v1/assistant?manager=m-other", "assistant", "full", `{"default_permission_mode":"bypassPermissions","main":"-"}`)
	if got := storedPermissionSettings(t, st); w.Code != 400 || !reflect.DeepEqual(got, before) {
		t.Fatalf("conflicting targets changed settings: %d %+v", w.Code, got)
	}
	for _, tc := range []struct {
		target, role, body string
		code               int
	}{
		{"", "full", `{"default_permission_mode":"bypassPermissions","main":"-"}`, 400},
		{"m-other", "full", `{"default_permission_mode":"bypassPermissions","main":"-"}`, 403},
		{"assistant", "answer", `{"default_permission_mode":"bypassPermissions"}`, 403},
		{"assistant", "extension", `{"default_permission_mode":"bypassPermissions"}`, 403},
		{"assistant", "full", `{"default_permission_mode":"","main":"-"}`, 400},
		{"assistant", "full", `{"default_permission_mode":null,"main":"-"}`, 400},
		{"assistant", "full", `{"default_permission_mode":false,"main":"-"}`, 400},
		{"assistant", "full", `{"default_permission_mode":"unsafe","launcher":"codex-l","main":"-"}`, 400},
	} {
		puts := st.Puts()
		w, _ := permissionSettingsRequest(t, s, "PUT", "/api/v1/assistant", tc.target, tc.role, tc.body)
		got := storedPermissionSettings(t, st)
		if w.Code != tc.code || !reflect.DeepEqual(got, before) || st.Puts() != puts || f.sends.Load() != 0 {
			t.Fatalf("non-atomic refusal: %+v -> %d %s; %+v", tc, w.Code, w.Body, got)
		}
	}
	for _, mode := range proto.PermissionModes {
		w, view := permissionSettingsRequest(t, s, "PUT", "/api/v1/assistant?manager=assistant", "", "full", `{"default_permission_mode":"`+mode+`"}`)
		if w.Code != 200 || view.DefaultPermissionMode != mode || view.Main != before.Main || view.Launcher != before.Launcher || !reflect.DeepEqual(view.Former, before.Former) {
			t.Fatalf("save %s: %d %+v", mode, w.Code, view)
		}
	}
	// Reconstruct the service with only its serialized store; no preferences cache survives.
	reloaded := newPermissionManager(t, f, st, "assistant")
	w, view = permissionSettingsRequest(t, reloaded, "GET", "/api/v1/assistant", "assistant", "full", "")
	if w.Code != 200 || view.DefaultPermissionMode != proto.ModeBypass || view.Main != before.Main {
		t.Fatalf("reload: %d %+v", w.Code, view)
	}
	w, view = permissionSettingsRequest(t, reloaded, "PUT", "/api/v1/assistant", "", "full", `{"main_tasks_quiet":false}`)
	if w.Code != 200 || view.DefaultPermissionMode != proto.ModeBypass {
		t.Fatalf("sparse legacy save reset permission: %d %+v", w.Code, view)
	}
	w, view = permissionSettingsRequest(t, reloaded, "PUT", "/api/v1/assistant", "assistant", "full", `{"default_permission_mode":"default"}`)
	if w.Code != 200 || view.DefaultPermissionMode != "default" {
		t.Fatalf("explicit default: %d %+v", w.Code, view)
	}
}

func TestDefaultPermissionManagersKeepIndependentStores(t *testing.T) {
	stores := []*platformtest.MemStore{{}, {}}
	ids := []string{"assistant", "m-example"}
	modes := []string{proto.ModeBypass, "plan"}
	f := newPermissionSettingsHub()
	for pass := 0; pass < 2; pass++ {
		for i, id := range ids {
			st := stores[i]
			s := newPermissionManager(t, f, st, id)
			if pass == 0 {
				w, _ := permissionSettingsRequest(t, s, "PUT", "/api/v1/assistant", id, "full", `{"default_permission_mode":"`+modes[i]+`"}`)
				if w.Code != 200 {
					t.Fatalf("save %s: %d %s", id, w.Code, w.Body)
				}
			}
			w, view := permissionSettingsRequest(t, s, "GET", "/api/v1/assistant", id, "full", "")
			if w.Code != 200 || view.Manager != id || view.DefaultPermissionMode != modes[i] || view.PermissionDefaults.Manager != id || view.PermissionDefaults.Version != 1 {
				t.Fatalf("pass %d %s: %d %+v", pass, id, w.Code, view)
			}
		}
	}
}

func TestReadonlyModeSettingsHTTP(t *testing.T) {
	st := &platformtest.MemStore{}
	f := newPermissionSettingsHub()
	s := newPermissionManager(t, f, st, "assistant")
	w, view := permissionSettingsRequest(t, s, "GET", "/api/v1/assistant", "assistant", "full", "")
	if w.Code != http.StatusOK || view.ReadonlyMode != "sandbox" {
		t.Fatalf("default: %d %+v", w.Code, view)
	}
	before := storedPermissionSettings(t, st)
	for _, bad := range []string{`""`, `null`, `true`, `17`, `{}`, `"unknown"`, `"PROMPT"`} {
		w, _ := permissionSettingsRequest(t, s, "PUT", "/api/v1/assistant", "assistant", "full",
			`{"readonly_mode":`+bad+`,"notes":"must not be saved"}`)
		if got := storedPermissionSettings(t, st); w.Code != http.StatusBadRequest || !reflect.DeepEqual(got, before) {
			t.Fatalf("invalid %s: %d %+v", bad, w.Code, got)
		}
	}
	for _, tc := range []struct {
		path, target, role string
		status             int
	}{
		{"/api/v1/assistant", "", "full", http.StatusBadRequest},
		{"/api/v1/assistant", "m-other", "full", http.StatusForbidden},
		{"/api/v1/assistant?manager=m-other", "assistant", "full", http.StatusBadRequest},
		{"/api/v1/assistant", "assistant", "answer", http.StatusForbidden},
		{"/api/v1/assistant", "assistant", "extension", http.StatusForbidden},
	} {
		w, _ := permissionSettingsRequest(t, s, "PUT", tc.path, tc.target, tc.role, `{"readonly_mode":"prompt"}`)
		if got := storedPermissionSettings(t, st); w.Code != tc.status || !reflect.DeepEqual(got, before) {
			t.Fatalf("scope %+v: %d %+v", tc, w.Code, got)
		}
	}
	for _, mode := range []string{"prompt", "sandbox"} {
		w, view := permissionSettingsRequest(t, s, "PUT", "/api/v1/assistant", "assistant", "full",
			`{"readonly_mode":"`+mode+`"}`)
		if w.Code != http.StatusOK || view.ReadonlyMode != mode {
			t.Fatalf("save %s: %d %+v", mode, w.Code, view)
		}
		s = newPermissionManager(t, f, st, "assistant")
		if got := readReadonlyMode(t, s, "assistant"); got != mode {
			t.Fatalf("reload = %q, want %q", got, mode)
		}
	}
	if err := st.PutSetting(t.Context(), "assistant", assistant.Settings{ReadonlyMode: "unknown"}); err != nil {
		t.Fatal(err)
	}
	s = newPermissionManager(t, f, st, "assistant")
	if got := readReadonlyMode(t, s, "assistant"); got != "sandbox" {
		t.Fatalf("unknown saved mode did not fail safe: %q", got)
	}
}

func TestReadonlyModeManagersKeepIndependentSettings(t *testing.T) {
	f := newPermissionSettingsHub()
	stores := []*platformtest.MemStore{{}, {}}
	ids := []string{"assistant", "m-example"}
	for pass := 0; pass < 2; pass++ {
		for i, id := range ids {
			store := stores[i]
			s := newPermissionManager(t, f, store, id)
			if pass == 0 && i == 0 {
				w, _ := permissionSettingsRequest(t, s, "PUT", "/api/v1/assistant", id, "full", `{"readonly_mode":"prompt"}`)
				if w.Code != http.StatusOK {
					t.Fatalf("save: %d %s", w.Code, w.Body)
				}
			}
			want := "sandbox"
			if i == 0 {
				want = "prompt"
			}
			if got := readReadonlyMode(t, s, id); got != want {
				t.Fatalf("pass %d manager %s: %q, want %q", pass, id, got, want)
			}
		}
	}
}
