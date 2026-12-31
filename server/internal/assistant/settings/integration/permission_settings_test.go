package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/dbpools/pooltest"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/settings/permissions"
	"github.com/nwverse/persona/server/internal/assistant/settings/savedtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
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

type profileFields assistant.Settings // without its codec, which would hide the view's own fields

type permissionSettingsView struct {
	profileFields
	Manager            string `json:"manager"`
	ReadonlyMode       string `json:"readonly_mode"` // as sent, without the default Readonly fills in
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
		var saved assistant.Settings
		if err := errors.Join(json.Unmarshal(w.Body.Bytes(), &view), json.Unmarshal(w.Body.Bytes(), &saved)); err != nil {
			t.Fatal(err)
		}
		view.Permissions = saved.Permissions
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
	if w.Code != 200 || view.Manager != "assistant" || view.Permissions.DefaultMode() != "" || view.PermissionDefaults.Version != 1 ||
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
		body := `{"default_permission_mode":"` + mode + `"}`
		if mode == proto.ModeBypass {
			// A new full-access default needs the owner's explicit confirmation on the legacy single-write path.
			body = `{"default_permission_mode":"` + mode + `","confirm_autonomous":true}`
		}
		w, view := permissionSettingsRequest(t, s, "PUT", "/api/v1/assistant?manager=assistant", "", "full", body)
		if w.Code != 200 || view.Permissions.DefaultMode() != mode || view.Main != before.Main || view.Launcher != before.Launcher || !reflect.DeepEqual(view.Former, before.Former) {
			t.Fatalf("save %s: %d %+v", mode, w.Code, view)
		}
	}
	// Reconstruct the service with only its serialized store; no preferences cache survives.
	reloaded := newPermissionManager(t, f, st, "assistant")
	w, view = permissionSettingsRequest(t, reloaded, "GET", "/api/v1/assistant", "assistant", "full", "")
	if w.Code != 200 || view.Permissions.DefaultMode() != proto.ModeBypass || view.Main != before.Main {
		t.Fatalf("reload: %d %+v", w.Code, view)
	}
	w, view = permissionSettingsRequest(t, reloaded, "PUT", "/api/v1/assistant", "", "full", `{"main_tasks_quiet":false}`)
	if w.Code != 200 || view.Permissions.DefaultMode() != proto.ModeBypass {
		t.Fatalf("sparse legacy save reset permission: %d %+v", w.Code, view)
	}
	w, view = permissionSettingsRequest(t, reloaded, "PUT", "/api/v1/assistant", "assistant", "full", `{"default_permission_mode":"default"}`)
	if w.Code != 200 || view.Permissions.DefaultMode() != "default" {
		t.Fatalf("explicit default: %d %+v", w.Code, view)
	}
}

// A legacy client writing only default_permission_mode=bypassPermissions must confirm a NEW escalation when no tier
// is stored and orchestration is not autonomous. Reads, same-value re-saves, downgrades and ordinary modes stay open,
// and a confirmed mode-only write never derives tier/policy/watch fields.
func TestNoTierFullAccessModeConfirmationHTTP(t *testing.T) {
	codeOf := func(w *httptest.ResponseRecorder) string {
		t.Helper()
		var body struct {
			Code string `json:"code"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode error body: %s", w.Body.String())
		}
		return body.Code
	}
	for _, method := range []string{http.MethodPut, http.MethodPatch} {
		t.Run(method+"/fresh", func(t *testing.T) {
			st := &platformtest.MemStore{}
			before := assistant.Settings{Main: "existing-main", Launcher: "claude"}
			if err := st.PutSetting(t.Context(), "assistant", before); err != nil {
				t.Fatal(err)
			}
			f := newPermissionSettingsHub()
			s := newPermissionManager(t, f, st, "assistant")

			// Unconfirmed new full access is refused with the existing confirmation code, atomically with every other
			// field in the same request.
			body := `{"default_permission_mode":"bypassPermissions","notes":"must not persist"}`
			puts := st.Puts()
			w, _ := permissionSettingsRequest(t, s, method, "/api/v1/assistant", "assistant", "full", body)
			if w.Code != http.StatusBadRequest || codeOf(w) != permissions.CodeFullAccessConfirmRequired {
				t.Fatalf("unconfirmed escalation: %d %s", w.Code, w.Body.String())
			}
			if got := storedPermissionSettings(t, st); !reflect.DeepEqual(got, before) || st.Puts() != puts || f.sends.Load() != 0 {
				t.Fatalf("refusal wrote state: %+v puts=%d->%d", got, puts, st.Puts())
			}
			// An explicit false confirmation is no confirmation.
			w, _ = permissionSettingsRequest(t, s, method, "/api/v1/assistant", "assistant", "full",
				`{"default_permission_mode":"bypassPermissions","confirm_autonomous":false}`)
			if w.Code != http.StatusBadRequest || codeOf(w) != permissions.CodeFullAccessConfirmRequired {
				t.Fatalf("false confirmation: %d %s", w.Code, w.Body.String())
			}

			// A confirmed write persists only the mode: no tier, policy, reversible switch or watch derivation.
			w, view := permissionSettingsRequest(t, s, method, "/api/v1/assistant", "assistant", "full",
				`{"default_permission_mode":"bypassPermissions","confirm_autonomous":true}`)
			if w.Code != http.StatusOK || view.Permissions.DefaultMode() != proto.ModeBypass {
				t.Fatalf("confirmed escalation: %d %s", w.Code, w.Body.String())
			}
			saved := storedPermissionSettings(t, st)
			if saved.Permissions.SavedTier() != "" || saved.Permissions.SavedPolicy() != "" ||
				saved.ParkWatchAutoApprove != nil || saved.Permissions.SavedReversible() != nil ||
				saved.Main != before.Main || saved.Launcher != before.Launcher {
				t.Fatalf("confirmed mode-only write derived fields: %+v watch=%v", saved.Permissions, saved.ParkWatchAutoApprove)
			}

			// Re-saving the same stored value needs no new confirmation.
			w, _ = permissionSettingsRequest(t, s, method, "/api/v1/assistant", "assistant", "full",
				`{"default_permission_mode":"bypassPermissions"}`)
			if w.Code != http.StatusOK {
				t.Fatalf("same-value re-save: %d %s", w.Code, w.Body.String())
			}

			// Downgrades and ordinary modes are immediate; escalating again is a new write that needs confirmation.
			w, _ = permissionSettingsRequest(t, s, method, "/api/v1/assistant", "assistant", "full",
				`{"default_permission_mode":"default"}`)
			if w.Code != http.StatusOK {
				t.Fatalf("downgrade: %d %s", w.Code, w.Body.String())
			}
			w, _ = permissionSettingsRequest(t, s, method, "/api/v1/assistant", "assistant", "full",
				`{"default_permission_mode":"bypassPermissions"}`)
			if w.Code != http.StatusBadRequest || codeOf(w) != permissions.CodeFullAccessConfirmRequired {
				t.Fatalf("re-escalation: %d %s", w.Code, w.Body.String())
			}
			w, _ = permissionSettingsRequest(t, s, method, "/api/v1/assistant", "assistant", "full",
				`{"default_permission_mode":"bypassPermissions","confirm_autonomous":true}`)
			if w.Code != http.StatusOK {
				t.Fatalf("confirmed re-escalation: %d %s", w.Code, w.Body.String())
			}

			// Reload keeps the mode; the stored profile still has no explicit tier (GET projects the effective one).
			reloaded := newPermissionManager(t, f, st, "assistant")
			w, view = permissionSettingsRequest(t, reloaded, http.MethodGet, "/api/v1/assistant", "assistant", "full", "")
			if w.Code != http.StatusOK || view.Permissions.DefaultMode() != proto.ModeBypass {
				t.Fatalf("reload: %d %+v", w.Code, view.Permissions)
			}
			if stored := storedPermissionSettings(t, st); stored.Permissions.SavedTier() != "" ||
				stored.Permissions.SavedPolicy() != "" || stored.ParkWatchAutoApprove != nil {
				t.Fatalf("reload stored tier/derived fields: %+v watch=%v", stored.Permissions, stored.ParkWatchAutoApprove)
			}
		})
	}

	t.Run("legacy bypass archive is read and re-saved unchanged", func(t *testing.T) {
		for _, method := range []string{http.MethodPut, http.MethodPatch} {
			st := &platformtest.MemStore{}
			legacy := assistant.Settings{Permissions: savedtest.Mode(permissions.Settings{}, proto.ModeBypass)}
			if err := st.PutSetting(t.Context(), settings.ProfileKey, legacy); err != nil {
				t.Fatal(err)
			}
			s := newPermissionManager(t, newPermissionSettingsHub(), st, "assistant")
			w, view := permissionSettingsRequest(t, s, http.MethodGet, "/api/v1/assistant", "assistant", "full", "")
			if w.Code != http.StatusOK || view.Permissions.DefaultMode() != proto.ModeBypass {
				t.Fatalf("legacy read: %d %+v", w.Code, view.Permissions)
			}
			if stored := storedPermissionSettings(t, st); stored.Permissions.SavedTier() != "" {
				t.Fatalf("legacy archive was migrated on read: %+v", stored.Permissions)
			}
			// Same-value re-save without confirmation is the preserved old-client behavior.
			w, _ = permissionSettingsRequest(t, s, method, "/api/v1/assistant", "assistant", "full",
				`{"default_permission_mode":"bypassPermissions"}`)
			if w.Code != http.StatusOK {
				t.Fatalf("%s same-value legacy re-save: %d %s", method, w.Code, w.Body.String())
			}
			saved := storedPermissionSettings(t, st)
			if saved.Permissions.SavedTier() != "" || saved.Permissions.SavedPolicy() != "" ||
				saved.ParkWatchAutoApprove != nil {
				t.Fatalf("legacy archive was reconciled: %+v watch=%v", saved.Permissions, saved.ParkWatchAutoApprove)
			}
			// A downgrade is allowed too.
			w, _ = permissionSettingsRequest(t, s, method, "/api/v1/assistant", "assistant", "full",
				`{"default_permission_mode":"default"}`)
			if w.Code != http.StatusOK {
				t.Fatalf("%s legacy downgrade: %d %s", method, w.Code, w.Body.String())
			}
		}
	})

	t.Run("legacy autonomous policy already resolves full access", func(t *testing.T) {
		st := &platformtest.MemStore{}
		legacy := assistant.Settings{Permissions: savedtest.Autonomous(permissions.Settings{})}
		if err := st.PutSetting(t.Context(), settings.ProfileKey, legacy); err != nil {
			t.Fatal(err)
		}
		s := newPermissionManager(t, newPermissionSettingsHub(), st, "assistant")
		w, _ := permissionSettingsRequest(t, s, http.MethodPut, "/api/v1/assistant", "assistant", "full",
			`{"default_permission_mode":"bypassPermissions"}`)
		if w.Code != http.StatusOK {
			t.Fatalf("autonomous legacy mode write: %d %s", w.Code, w.Body.String())
		}
		saved := storedPermissionSettings(t, st)
		if saved.Permissions.SavedTier() != "" || saved.Permissions.SavedPolicy() != permissions.OrchestrationAutonomous ||
			saved.ParkWatchAutoApprove != nil {
			t.Fatalf("autonomous write derived tier/watch: %+v watch=%v", saved.Permissions, saved.ParkWatchAutoApprove)
		}
	})

	t.Run("explicit tier still requires confirmation for legacy mode escalation", func(t *testing.T) {
		st := &platformtest.MemStore{}
		s := newPermissionManager(t, newPermissionSettingsHub(), st, "assistant")
		w, _ := permissionSettingsRequest(t, s, http.MethodPut, "/api/v1/assistant", "assistant", "full",
			`{"permission_tier":"acceptEdits"}`)
		if w.Code != http.StatusOK {
			t.Fatalf("set tier: %d %s", w.Code, w.Body.String())
		}
		w, _ = permissionSettingsRequest(t, s, http.MethodPatch, "/api/v1/assistant", "assistant", "full",
			`{"default_permission_mode":"bypassPermissions"}`)
		if w.Code != http.StatusBadRequest || codeOf(w) != permissions.CodeFullAccessConfirmRequired {
			t.Fatalf("tiered legacy escalation: %d %s", w.Code, w.Body.String())
		}
		w, _ = permissionSettingsRequest(t, s, http.MethodPatch, "/api/v1/assistant", "assistant", "full",
			`{"default_permission_mode":"bypassPermissions","confirm_autonomous":true}`)
		if w.Code != http.StatusOK {
			t.Fatalf("confirmed tiered escalation: %d %s", w.Code, w.Body.String())
		}
		saved := storedPermissionSettings(t, st)
		if saved.Permissions.SavedTier() != proto.ModeBypass ||
			saved.Permissions.SavedPolicy() != permissions.OrchestrationAutonomous ||
			saved.ParkWatchAutoApprove == nil || !*saved.ParkWatchAutoApprove {
			t.Fatalf("tiered escalation did not derive full-access effects: %+v watch=%v", saved.Permissions, saved.ParkWatchAutoApprove)
		}
	})
}

// A member sent twice counts as encoding/json reads it: each one in turn, whatever its case, a null as not sent.
func TestReversibleApprovalSentTwice(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
		want       bool
	}{
		{"the last one counts", `{"auto_approve_reversible_settings":true,"AUTO_APPROVE_REVERSIBLE_SETTINGS":false}`, http.StatusOK, false},
		{"each one is checked", `{"auto_approve_reversible_settings":1,"auto_approve_reversible_settings":false}`, http.StatusBadRequest, true},
		{"a null last is not sent", `{"auto_approve_reversible_settings":false,"AUTO_APPROVE_REVERSIBLE_SETTINGS":null}`, http.StatusOK, true},
	} {
		for _, method := range []string{http.MethodPut, http.MethodPatch} {
			t.Run(method+" "+tc.name, func(t *testing.T) {
				st := &platformtest.MemStore{}
				if err := st.PutSetting(t.Context(), "assistant", map[string]any{"auto_approve_reversible_settings": true}); err != nil {
					t.Fatal(err)
				}
				s := newPermissionManager(t, newPermissionSettingsHub(), st, "assistant")
				w := assistantHTTPRequest(t, s, method, "/api/v1/assistant", "assistant", "full", tc.body)
				var saved struct {
					On *bool `json:"auto_approve_reversible_settings"`
				}
				if _, err := st.Setting(t.Context(), "assistant", &saved); err != nil || w.Code != tc.status || saved.On == nil || *saved.On != tc.want {
					t.Fatalf("status %d, saved %v, err %v: %s", w.Code, saved.On, err, w.Body)
				}
			})
		}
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
				body := `{"default_permission_mode":"` + modes[i] + `"}`
				if modes[i] == proto.ModeBypass {
					body = `{"default_permission_mode":"` + modes[i] + `","confirm_autonomous":true}`
				}
				w, _ := permissionSettingsRequest(t, s, "PUT", "/api/v1/assistant", id, "full", body)
				if w.Code != 200 {
					t.Fatalf("save %s: %d %s", id, w.Code, w.Body)
				}
			}
			w, view := permissionSettingsRequest(t, s, "GET", "/api/v1/assistant", id, "full", "")
			if w.Code != 200 || view.Manager != id || view.Permissions.DefaultMode() != modes[i] || view.PermissionDefaults.Manager != id || view.PermissionDefaults.Version != 1 {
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
	if err := st.PutSetting(t.Context(), "assistant", assistant.Settings{Permissions: savedtest.With(permissions.Settings{}, "readonly_mode", "unknown")}); err != nil {
		t.Fatal(err)
	}
	s = newPermissionManager(t, f, st, "assistant")
	if got := readReadonlyMode(t, s, "assistant"); got != "sandbox" {
		t.Fatalf("unknown saved mode did not fail safe: %q", got)
	}
}

func TestReadonlyModeToolConfirmation(t *testing.T) {
	yes, no := true, false
	for _, tc := range []struct {
		name   string
		answer proto.Resolution
		want   string
	}{
		{"allow", proto.Resolution{Allow: &yes}, permissions.ReadonlyPrompt},
		{"deny", proto.Resolution{Allow: &no}, permissions.ReadonlySandbox},
		{"assistant cannot approve", proto.Resolution{Allow: &yes, AnsweredBy: proto.AnsweredByAssistant}, permissions.ReadonlySandbox},
		{"dismiss", proto.Resolution{Dismiss: true}, permissions.ReadonlySandbox},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, st, f := t.Context(), &platformtest.MemStore{}, newPermissionSettingsHub()
			s := newPermissionManager(t, f, st, "assistant")
			tool := func(args string) proto.ToolResult { return callSettingsTool(ctx, s, "c1", json.RawMessage(args)) }
			for _, action := range []string{`{"action":"list","query":"assistant.readonly_mode"}`, `{"action":"get","key":"assistant.readonly_mode"}`} {
				if r := tool(action); r.IsError || !strings.Contains(r.Content[0].Text, permissions.ReadonlySandbox) {
					t.Fatalf("%s: %+v", action, r)
				}
			}
			for _, value := range []string{`null`, `""`, `true`, `"bad"`} {
				if r := tool(`{"action":"set","key":"assistant.readonly_mode","value":` + value + `}`); !r.IsError || len(f.cards) != 0 {
					t.Fatalf("invalid value %s: %+v", value, r)
				}
			}
			done := make(chan proto.ToolResult, 1)
			go func() { done <- tool(`{"action":"set","key":"assistant.readonly_mode","value":"prompt"}`) }()
			card := awaitBatchCard(t, f.batchTestHub)
			if readReadonlyMode(t, s, "assistant") != permissions.ReadonlySandbox || !strings.Contains(card.Summary, permissions.ReadonlyPrompt) ||
				!strings.Contains(card.Summary, permissions.ReadonlySandbox) || card.ToolName != "persona_settings" ||
				card.DecisionClass != proto.DecisionInPerson {
				t.Fatalf("changed before approval, or missing owner-only class/warning: %+v", card)
			}
			raw, _ := json.Marshal(tc.answer)
			if _, err := s.Action(ctx, assistant.Action{Op: "answer", InteractionID: card.ID, Answer: raw}); err != nil {
				t.Fatal(err)
			}
			select {
			case r := <-done:
				if r.IsError {
					t.Fatalf("set: %+v", r)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("settings tool did not return")
			}
			if r := tool(`{"action":"get","key":"assistant.readonly_mode"}`); r.IsError || r.Content[0].Text != tc.want {
				t.Fatalf("confirmed setting = %+v, want %q", r, tc.want)
			}
		})
	}
}

// Relaxing the read-only ceiling is owner-only: autonomous/outside turns and mixed batches keep the card; an
// assistant allow never applies, and the owner's yes/no applies or declines the whole batch.
func TestReadonlyModeOwnerApprovalInAutonomousAndOutsideTurns(t *testing.T) {
	const single = `{"action":"set","key":"assistant.readonly_mode","value":"prompt"}`
	const mixedBatch = `{"action":"batch","changes":[
		{"action":"set","key":"assistant.readonly_mode","value":"prompt"},
		{"action":"set","key":"assistant.task_lessons","value":false}]}`
	for _, tc := range []struct {
		name    string
		outside bool
		args    string
	}{
		{"autonomous clean turn single", false, single},
		{"autonomous clean turn mixed batch", false, mixedBatch},
		{"outside content turn single", true, single},
		{"outside content turn mixed batch", true, mixedBatch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, svc, hub := autonomousTurn(t, tc.outside)
			before := toolText(callSettingsTool(ctx, svc, "main-1", map[string]string{"action": "get", "key": "assistant.readonly_mode"}))
			done := make(chan proto.ToolResult, 1)
			go func() {
				done <- svc.Tool(ctx, assistant.ToolCall{Name: "persona_settings", MachineID: "server", SessionID: "main-1", Arguments: json.RawMessage(tc.args)})
			}()
			var card proto.Interaction
			select {
			case card = <-hub.cards:
			case res := <-done:
				t.Fatalf("read-only mode change ran cardlessly: %s", toolText(res))
			case <-ctx.Done():
				t.Fatal("timed out waiting for the owner card")
			}
			if card.DecisionClass != proto.DecisionInPerson {
				t.Fatalf("card class = %q, want %q", card.DecisionClass, proto.DecisionInPerson)
			}
			// An assistant-attributed allow is not the owner's approval.
			yes := true
			raw, _ := json.Marshal(proto.Resolution{Allow: &yes, AnsweredBy: proto.AnsweredByAssistant})
			if _, err := svc.Action(ctx, assistant.Action{Op: "answer", InteractionID: card.ID, Answer: raw}); err != nil {
				t.Fatal(err)
			}
			select {
			case <-done:
			case <-ctx.Done():
				t.Fatal("settings tool did not return after the assistant answer")
			}
			if after := toolText(callSettingsTool(ctx, svc, "main-1", map[string]string{"action": "get", "key": "assistant.readonly_mode"})); after != before {
				t.Fatalf("assistant answer changed read-only mode: %q -> %q", before, after)
			}
		})
	}

	// The owner's yes/no applies or declines the mixed batch.
	for _, allow := range []bool{true, false} {
		t.Run(map[bool]string{true: "owner yes", false: "owner no"}[allow], func(t *testing.T) {
			ctx, svc, hub := autonomousTurn(t, false)
			done := make(chan proto.ToolResult, 1)
			go func() {
				done <- svc.Tool(ctx, assistant.ToolCall{Name: "persona_settings", MachineID: "server", SessionID: "main-1",
					Arguments: json.RawMessage(mixedBatch)})
			}()
			var card proto.Interaction
			select {
			case card = <-hub.cards:
			case res := <-done:
				t.Fatalf("batch ran without a card: %s", toolText(res))
			case <-ctx.Done():
				t.Fatal("timed out waiting for batch card")
			}
			if card.DecisionClass != proto.DecisionInPerson {
				t.Fatalf("batch class = %q, want in_person", card.DecisionClass)
			}
			raw, _ := json.Marshal(proto.Resolution{Allow: &allow})
			if _, err := svc.Action(ctx, assistant.Action{Op: "answer", InteractionID: card.ID, Answer: raw}); err != nil {
				t.Fatal(err)
			}
			select {
			case res := <-done:
				if res.IsError {
					t.Fatalf("batch result: %+v", res)
				}
			case <-ctx.Done():
				t.Fatal("batch did not return")
			}
			wantMode, wantLessons := permissions.ReadonlySandbox, "true"
			if allow {
				wantMode, wantLessons = permissions.ReadonlyPrompt, "false"
			}
			if got := toolText(callSettingsTool(ctx, svc, "main-1", map[string]string{"action": "get", "key": "assistant.readonly_mode"})); got != wantMode {
				t.Fatalf("readonly_mode = %q, want %q", got, wantMode)
			}
			if got := toolText(callSettingsTool(ctx, svc, "main-1", map[string]string{"action": "get", "key": "assistant.task_lessons"})); got != wantLessons {
				t.Fatalf("task_lessons = %q, want %q", got, wantLessons)
			}
		})
	}
}

// Restart keeps the class in the persisted interaction; the owner applies it, an assistant answer never does.
func TestReadonlyModeOwnerApprovalRestartPostgres(t *testing.T) {
	if os.Getenv(dbtest.Env) == "" {
		t.Skip("requires " + dbtest.Env)
	}
	for _, tc := range []struct {
		name      string
		args      string
		assistant bool
	}{
		{"single owner", `{"action":"set","key":"assistant.readonly_mode","value":"prompt"}`, false},
		{"mixed batch owner", `{"action":"batch","changes":[
			{"action":"set","key":"assistant.readonly_mode","value":"prompt"},
			{"action":"set","key":"assistant.task_lessons","value":false}]}`, false},
		{"single assistant answer", `{"action":"set","key":"assistant.readonly_mode","value":"prompt"}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			url := pooltest.Migrated(t, db.ManagerSet, true)
			first, _, _ := pooltest.OpenObserved(t, url)
			initial := repositorystore.New(first)
			if err := initial.PutSetting(ctx, settings.ProfileKey, map[string]any{
				"main": "conv1", "machine_id": "server",
			}); err != nil {
				t.Fatal(err)
			}
			old, oldHub := newMenuManager(t, initial, false)
			wait, cancel := context.WithCancel(ctx)
			defer cancel()
			done := make(chan proto.ToolResult, 1)
			go func() { done <- callSettingsTool(wait, old, "conv1", json.RawMessage(tc.args)) }()
			card := awaitBatchCard(t, oldHub.batchTestHub)

			// Lose the old pool and waiter, as a restart would.
			first.Close()
			cancel()
			<-done

			second, observer, _ := pooltest.OpenObserved(t, url)
			store := repositorystore.New(second)
			restarted, _ := newMenuManager(t, store, true)
			restarted.FleetUp(ctx)

			// The stored class survived; the storage format is unchanged.
			var payload []byte
			if !pollGuidedUntil(5*time.Second, func() bool {
				return observer.QueryRow(ctx, "SELECT payload FROM interactions WHERE id=$1", card.ID).Scan(&payload) == nil
			}) {
				t.Fatalf("interaction %s was not persisted", card.ID)
			}
			var stored proto.Interaction
			if err := json.Unmarshal(payload, &stored); err != nil {
				t.Fatal(err)
			}
			if stored.DecisionClass != proto.DecisionInPerson {
				t.Fatalf("restored class = %q, want in_person", stored.DecisionClass)
			}
			if got := toolText(callSettingsTool(ctx, restarted, "conv1", map[string]string{"action": "get", "key": "assistant.readonly_mode"})); got != permissions.ReadonlySandbox {
				t.Fatalf("mode changed before the owner answered after restart: %q", got)
			}

			wantState := db.PreparedApprovalCompleted
			if tc.assistant {
				// The action records, but an assistant allow does not apply; the row ends cancelled.
				yes := true
				raw, _ := json.Marshal(proto.Resolution{Allow: &yes, AnsweredBy: proto.AnsweredByAssistant})
				if _, err := restarted.Action(ctx, assistant.Action{Op: "answer", InteractionID: card.ID, Answer: raw}); err != nil {
					t.Fatalf("assistant answer: %v", err)
				}
				if got := toolText(callSettingsTool(ctx, restarted, "conv1", map[string]string{"action": "get", "key": "assistant.readonly_mode"})); got != permissions.ReadonlySandbox {
					t.Fatalf("assistant answer after restart changed mode to %q", got)
				}
				wantState = db.PreparedApprovalCancelled
			} else {
				// The owner applies it exactly once.
				answerCard(t, ctx, restarted, card.ID, true)
				if _, err := restarted.Action(ctx, assistant.Action{Op: "answer", InteractionID: card.ID, Answer: json.RawMessage(`{"allow":true}`)}); err == nil {
					t.Fatal("duplicate owner approval succeeded")
				}
				if got := toolText(callSettingsTool(ctx, restarted, "conv1", map[string]string{"action": "get", "key": "assistant.readonly_mode"})); got != permissions.ReadonlyPrompt {
					t.Fatalf("owner approval after restart did not apply: %q", got)
				}
			}
			state, _, _, _, _, err := store.GetPreparedApproval(ctx, card.ID)
			if err != nil || state != wantState {
				t.Fatalf("prepared approval state=%q err=%v, want %q", state, err, wantState)
			}
		})
	}
}

// startsHub starts every conversation it is asked to and keeps what it was asked.
type startsHub struct {
	*permissionSettingsHub
	asked chan map[string]any
}

func (h startsHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	if call.Method != assistantwire.DeviceAssistantSend {
		return h.permissionSettingsHub.DeviceCall(ctx, call)
	}
	var params map[string]any
	if err := json.Unmarshal(call.Params, &params); err != nil {
		return nil, err
	}
	h.asked <- params
	return json.RawMessage(`{"machine_id":"server","session_id":"started"}`), nil
}

func TestDefaultPermissionSavedForBothLaunchers(t *testing.T) {
	for _, launcher := range []string{"claude", "codex-l"} {
		for _, mode := range proto.PermissionModes {
			t.Run(launcher+"/"+mode, func(t *testing.T) {
				st, f := &platformtest.MemStore{}, startsHub{newPermissionSettingsHub(), make(chan map[string]any, 1)}
				open := func() *assistant.Service {
					s := assistant.New(assistant.Options{ID: "assistant", Hub: f, Store: func() assistant.Store { return st }, Logf: safeBatchLogf(t)})
					t.Cleanup(s.Close)
					return s
				}
				if err := st.PutSetting(t.Context(), "assistant", assistant.Settings{Launcher: launcher, Main: "existing-main", MachineID: "server"}); err != nil {
					t.Fatal(err)
				}
				body := `{"default_permission_mode":"` + mode + `"}`
				if mode == proto.ModeBypass {
					body = `{"default_permission_mode":"` + mode + `","confirm_autonomous":true}`
				}
				if w, _ := permissionSettingsRequest(t, open(), "PUT", "/api/v1/assistant", "assistant", "full", body); w.Code != http.StatusOK {
					t.Fatalf("save: %d %s", w.Code, w.Body)
				}
				s := open()
				w, view := permissionSettingsRequest(t, s, "GET", "/api/v1/assistant", "assistant", "full", "")
				if w.Code != http.StatusOK || view.Permissions.DefaultMode() != mode || view.Main != "existing-main" {
					t.Fatalf("reload: %d %+v", w.Code, view)
				}
				session, err := s.Start(t.Context(), assistant.StartParams{Untitled: true})
				if err != nil {
					t.Fatal(err)
				}
				if sent := <-f.asked; sent["launcher"] != launcher || sent["permission_mode"] != mode || session.PermissionMode != mode {
					t.Fatalf("new %s session: %v %+v", launcher, sent, session)
				}
			})
		}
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

// Read-only tasks keep protection at launch and on resume; the card relaxes only future policy, not an existing ceiling.
func TestReadonlyTaskLaunchAndResumeKeepProtection(t *testing.T) {
	for _, launcher := range []string{"claude", "codex"} {
		for _, mode := range []string{permissions.ReadonlyPrompt, permissions.ReadonlySandbox} {
			t.Run(launcher+"/"+mode, func(t *testing.T) {
				ctx := t.Context()
				st := &standingHoldMemStore{fleetTestStore: newFleetTestStore()}
				if err := st.PutSetting(ctx, settings.ProfileKey, assistant.Settings{
					Main: "main-1", MachineID: "server",
					Permissions: savedtest.With(permissions.Settings{}, "readonly_mode", mode),
				}); err != nil {
					t.Fatal(err)
				}
				seedGuidedOwner(t, st, "main-1")
				hub := newGuidedPgHub()
				var startMu sync.Mutex
				var starts []map[string]any
				hub.onSessionStart = func(machine string, raw json.RawMessage) (json.RawMessage, error, bool) {
					var p map[string]any
					_ = json.Unmarshal(raw, &p)
					startMu.Lock()
					starts = append(starts, p)
					startMu.Unlock()
					hub.mu.Lock()
					hub.sessions[machine] = []proto.Session{{
						SessionID: "agent-1", MachineID: machine, Cwd: "/code/app", Launcher: launcher,
						Status:       proto.StatusOffline,
						Capabilities: &proto.SessionCapabilities{Send: false, StopCause: proto.StopUnknown},
					}}
					hub.mu.Unlock()
					return json.RawMessage(`{"session":{"session_id":"agent-1","machine_id":"box","status":"working"}}`), nil, true
				}
				startCount := func() int { startMu.Lock(); defer startMu.Unlock(); return len(starts) }
				svc := newStandingHoldMemService(t, st, &standingHoldBroadcastHub{guidedPgHub: hub})
				if _, text := callTaskPlan(t, svc, "main-1", map[string]any{
					"title": "RO", "prompt": "read only", "machine": "box", "cwd": "/code/app",
					"launcher": launcher, "readonly": true, "goal": "learn", "done_when": []string{"x"},
				}); strings.Contains(text, "needs the owner") || strings.Contains(text, "error") {
					t.Fatalf("task plan did not start: %s", text)
				}
				if !pollGuidedUntil(5*time.Second, func() bool { return startCount() == 1 }) {
					t.Fatal("task did not start")
				}
				// Sandbox keeps the hard guard; prompt uses instructions alone.
				wantEnforced := mode == permissions.ReadonlySandbox
				startMu.Lock()
				first := starts[0]
				startMu.Unlock()
				flag, sent := first["enforce_readonly"]
				if sent != wantEnforced || sent && flag != true {
					t.Fatalf("enforce_readonly=%v present=%v, want %v", flag, sent, wantEnforced)
				}
				wantMode := map[string]string{"claude": proto.ModeBypass, "codex": "default"}[launcher]
				if launcher == "codex" && mode == permissions.ReadonlySandbox {
					wantMode = proto.ModePlan
				}
				if got := first["permission_mode"]; got != wantMode {
					t.Fatalf("launch permission_mode=%v, want %s", got, wantMode)
				}
				// Resume reuses the ceiling and must not claim the guard away.
				raw, _ := json.Marshal(map[string]any{
					"machine": "box", "session_id": "agent-1", "text": "continue",
					"resume": true, "resume_why": "keep the task context",
				})
				if res := svc.Tool(ctx, assistant.ToolCall{Name: "agent_send", MachineID: "server", SessionID: "main-1", Arguments: raw}); res.IsError {
					t.Fatalf("resume: %s", toolText(res))
				}
				if !pollGuidedUntil(5*time.Second, func() bool { return startCount() == 2 }) {
					startMu.Lock()
					got := starts
					startMu.Unlock()
					t.Fatalf("resume did not start: %v", got)
				}
				startMu.Lock()
				second := starts[1]
				startMu.Unlock()
				if second["resume_session_id"] != "agent-1" {
					t.Fatalf("resume params=%v", second)
				}
				if flag, sent := second["enforce_readonly"]; sent && flag == true {
					t.Fatalf("resume must not claim the guard away: %v", second)
				}
			})
		}
	}
}

// A confirmed no-tier full-access default is persisted and inherited by a task planned after the manager reloads;
// the task planner reads the same default permission mode as a new session (#permission-default-mode-confirm).
func TestReloadedNoTierFullAccessDefaultInheritedByTaskPlan(t *testing.T) {
	ctx := t.Context()
	st := &standingHoldMemStore{fleetTestStore: newFleetTestStore()}
	if err := st.PutSetting(ctx, settings.ProfileKey, assistant.Settings{
		Main: "main-1", MachineID: "server",
	}); err != nil {
		t.Fatal(err)
	}
	seedGuidedOwner(t, st, "main-1")

	hub := newGuidedPgHub()
	var startMu sync.Mutex
	var starts []map[string]any
	hub.onSessionStart = func(machine string, raw json.RawMessage) (json.RawMessage, error, bool) {
		var params map[string]any
		_ = json.Unmarshal(raw, &params)
		startMu.Lock()
		starts = append(starts, params)
		startMu.Unlock()
		hub.mu.Lock()
		hub.sessions[machine] = []proto.Session{{
			SessionID: "agent-1", MachineID: machine, Cwd: "/code/app", Launcher: "claude",
			Status: proto.StatusOffline, Capabilities: &proto.SessionCapabilities{Send: false, StopCause: proto.StopUnknown},
		}}
		hub.mu.Unlock()
		return json.RawMessage(`{"session":{"session_id":"agent-1","machine_id":"box","status":"working"}}`), nil, true
	}
	svc := newStandingHoldMemService(t, st, &standingHoldBroadcastHub{guidedPgHub: hub})

	// The confirmed legacy single-write persists only the mode.
	w, _ := permissionSettingsRequest(t, svc, http.MethodPut, "/api/v1/assistant", "assistant", "full",
		`{"default_permission_mode":"bypassPermissions","confirm_autonomous":true}`)
	if w.Code != http.StatusOK {
		t.Fatalf("confirmed default mode write: %d %s", w.Code, w.Body.String())
	}
	svc.Close()

	// Reload: a fresh manager reads the persisted mode and a planned worker task inherits it.
	reloaded := newStandingHoldMemService(t, st, &standingHoldBroadcastHub{guidedPgHub: hub})
	t.Cleanup(reloaded.Close)
	if _, text := callTaskPlan(t, reloaded, "main-1", map[string]any{
		"title": "Run unit tests", "prompt": "run go test", "machine": "box", "cwd": "/code/app",
		"launcher": "claude", "goal": "Verify the change", "done_when": []string{"tests pass"},
	}); strings.Contains(text, "needs the owner") || strings.Contains(text, "error") {
		t.Fatalf("task plan did not start: %s", text)
	}
	if !pollGuidedUntil(5*time.Second, func() bool {
		startMu.Lock()
		defer startMu.Unlock()
		return len(starts) == 1
	}) {
		startMu.Lock()
		got := starts
		startMu.Unlock()
		t.Fatalf("timed out waiting for task start: %+v", got)
	}
	startMu.Lock()
	mode, _ := starts[0]["permission_mode"].(string)
	startMu.Unlock()
	if mode != proto.ModeBypass {
		t.Fatalf("planned task permission_mode = %q, want %q", mode, proto.ModeBypass)
	}
}
