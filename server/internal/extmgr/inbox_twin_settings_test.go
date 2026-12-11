package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/proto"
)

const inboxTwinPath = "/api/v1/settings/inbox-twin"

func TestInboxTwinSettingsHTTP(t *testing.T) {
	ctx := t.Context()
	h := newTestManager(t)
	h.store = newMemStore()
	h.cfg.Inbox.Agent.Enabled = true
	h.cfg.Inbox.Agent.Concurrency = 3
	var notifications []bool
	h.opts.Assistant = func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		if method != assistantwire.MethodInboxTwinChanged {
			t.Fatalf("unexpected method %q", method)
		}
		var change assistantwire.InboxTwinChanged
		if err := json.Unmarshal(raw, &change); err != nil {
			t.Fatal(err)
		}
		cfg, err := h.inboxConfigView(ctx)
		if err != nil || cfg.Agent.Enabled != change.Enabled {
			t.Fatalf("notification before commit: config %v, change %v, error %v", cfg.Agent.Enabled, change.Enabled, err)
		}
		notifications = append(notifications, change.Enabled)
		return json.RawMessage(`{}`), nil
	}
	mux := h.routes()
	check := func(method, body string, enabled bool, source string, writable bool) {
		t.Helper()
		code, out := call(t, mux, method, inboxTwinPath, h.cfg.Token, body)
		if code != http.StatusOK || out["enabled"] != enabled || out["source"] != source ||
			out["writable"] != writable || out["restart_required"] != false {
			t.Fatalf("%s %s: %d %v", method, body, code, out)
		}
		cfg, err := h.inboxConfigView(ctx)
		if err != nil || cfg.Agent.Enabled != enabled || cfg.Agent.Concurrency != 3 || !h.cfg.Inbox.Agent.Enabled {
			t.Fatalf("live config: %+v, file config: %+v, error: %v", cfg.Agent, h.cfg.Inbox.Agent, err)
		}
		if !strings.Contains(h.twinState(ctx), map[bool]string{true: "the AI twin is on", false: "the AI twin is off"}[enabled]) {
			t.Fatalf("wrong twin description: %s", h.twinState(ctx))
		}
		if (h.withTwinOff(ctx, "rule") == "rule") != enabled {
			t.Fatalf("wrong twin note for enabled=%v: %s", enabled, h.withTwinOff(ctx, "rule"))
		}
	}
	check(http.MethodGet, "", true, "config", true)
	check(http.MethodPut, `{"enabled":false}`, false, "database", true)
	check(http.MethodGet, "", false, "database", true)
	check(http.MethodPut, `{"enabled":true}`, true, "database", true)
	if len(notifications) != 2 || notifications[0] || !notifications[1] {
		t.Fatalf("switch notifications: %v", notifications)
	}
	for _, body := range []string{"", "null", "true", "{}", `{"enabled":null}`, `{"enabled":"false"}`,
		`{"enabled":1}`, `{"enabled":false,"extra":true}`, `{"enabled":false}{}`} {
		code, out := call(t, mux, http.MethodPut, inboxTwinPath, h.cfg.Token, body)
		if code != http.StatusBadRequest {
			t.Errorf("accepted invalid value %q: %d %v", body, code, out)
		}
	}
	if code, _ := call(t, mux, http.MethodPut, inboxTwinPath, h.cfg.Token, `{"enabled":false}`+strings.Repeat(" ", 1024)); code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized body returned %d", code)
	}
	if len(notifications) != 2 {
		t.Fatalf("invalid request changed the switch: %v", notifications)
	}
	check(http.MethodGet, "", true, "database", true)
	h.store = nil
	check(http.MethodGet, "", true, "config", false)
	code, out := call(t, mux, http.MethodPut, inboxTwinPath, h.cfg.Token, `{"enabled":false}`)
	if code != http.StatusServiceUnavailable || out["code"] != "inbox_twin_read_only" {
		t.Fatalf("PUT without database: %d %v", code, out)
	}
}

type inboxTwinFailStore struct{ Store }

func (inboxTwinFailStore) PutSetting(context.Context, string, any) error {
	return errors.New("fixture write failure")
}

func TestInboxTwinSettingsStoreFailure(t *testing.T) {
	h := newTestManager(t)
	h.store = inboxTwinFailStore{newMemStore()}
	h.opts.Assistant = func(context.Context, string, json.RawMessage) (json.RawMessage, error) {
		t.Fatal("the assistant was notified about an uncommitted change")
		return nil, nil
	}
	mux := h.routes()
	code, out := call(t, mux, http.MethodPut, inboxTwinPath, h.cfg.Token, `{"enabled":true}`)
	if code != http.StatusServiceUnavailable || out["code"] != "inbox_twin_unavailable" {
		t.Fatalf("PUT on write failure: %d %v", code, out)
	}
	h.store = newMemStore()
	if err := h.store.PutSetting(t.Context(), inboxTwinKey, "invalid"); err != nil {
		t.Fatal(err)
	}
	code, out = call(t, mux, http.MethodGet, inboxTwinPath, h.cfg.Token, "")
	if code != http.StatusServiceUnavailable || out["code"] != "inbox_twin_unavailable" {
		t.Fatalf("GET on invalid stored state: %d %v", code, out)
	}
	if _, err := h.inboxConfigView(t.Context()); err == nil {
		t.Fatal("a corrupt setting looked like a successful configuration read")
	}
}

func TestInboxTwinSettingsPostgresPersistsAcrossReload(t *testing.T) {
	database, _ := tokenRecordOn(t)
	ctx := t.Context()
	t.Cleanup(func() {
		var old json.RawMessage
		if _, err := database.TakeSetting(context.Background(), inboxTwinKey, &old); err != nil {
			t.Error(err)
		}
	})
	h := newTestManager(t)
	h.store = database
	if got, err := h.inboxTwin(ctx); err != nil || got.Enabled || got.Source != "config" {
		t.Fatalf("unset switch: %+v, %v", got, err)
	}
	mux := h.routes()
	if code, out := call(t, mux, http.MethodPut, inboxTwinPath, h.cfg.Token, `{"enabled":true}`); code != http.StatusOK {
		t.Fatalf("PUT: %d %v", code, out)
	}

	reopened, err := db.Open(ctx, os.Getenv(dbtest.Env), db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	reloaded := newTestManager(t)
	reloaded.store = reopened
	cfg, err := reloaded.inboxConfigView(ctx)
	if err != nil || !cfg.Agent.Enabled || reloaded.cfg.Inbox.Agent.Enabled {
		t.Fatalf("stored override after reload: %+v, %v", cfg.Agent, err)
	}
	if got, err := reloaded.personaSettings(ctx, "", "", json.RawMessage(`{"action":"get","key":"inbox.agent.enabled"}`)); err != nil || got != "true" {
		t.Fatalf("persona_settings get: %s, %v", got, err)
	}
}

func TestInboxTwinToolRequiresApproval(t *testing.T) {
	h := newTestManager(t)
	h.store = newMemStore()
	approved, cards := false, 0
	hubOf(h).answer = func(ix proto.Interaction) proto.Resolution {
		if ix.ToolName != "persona_settings" || ix.Kind != proto.IxPermission {
			t.Fatalf("wrong card: %+v", ix)
		}
		cards++
		return proto.Resolution{Allow: &approved}
	}
	args := json.RawMessage(`{"action":"set","key":"inbox.agent.enabled","value":true}`)
	for _, allow := range []bool{false, true} {
		approved = allow
		if _, err := h.personaSettings(t.Context(), "example", "example", args); err != nil {
			t.Fatal(err)
		}
		if state, err := h.inboxTwin(t.Context()); err != nil || state.Enabled != allow {
			t.Fatalf("after approval=%v: %+v %v", allow, state, err)
		}
	}
	if cards != 2 {
		t.Fatalf("approval cards: %d, want 2", cards)
	}
}

func TestInboxTwinAutoStartAgentSettingsHTTPAndConfig(t *testing.T) {
	ctx := t.Context()
	h := newTestManager(t)
	h.store = newMemStore()
	h.cfg.Inbox.Agent.Enabled = true
	var notifications []assistantwire.InboxTwinChanged
	h.opts.Assistant = func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		if method != assistantwire.MethodInboxTwinChanged {
			t.Fatalf("unexpected method %q", method)
		}
		var change assistantwire.InboxTwinChanged
		if err := json.Unmarshal(raw, &change); err != nil {
			t.Fatal(err)
		}
		notifications = append(notifications, change)
		return json.RawMessage(`{}`), nil
	}
	mux := h.routes()

	// Defaults: auto_start_agent=false, auto_start_delay_minutes=5.
	code, out := call(t, mux, http.MethodGet, inboxTwinPath, h.cfg.Token, "")
	if code != http.StatusOK || out["enabled"] != true || out["auto_start_agent"] != false || out["auto_start_delay_minutes"] != float64(5) || out["source"] != "config" {
		t.Fatalf("GET defaults: %d %v", code, out)
	}

	// Partial PUT updates auto_start_agent and delay=0 (immediate) without altering enabled.
	code, out = call(t, mux, http.MethodPut, inboxTwinPath, h.cfg.Token, `{"auto_start_agent":true,"auto_start_delay_minutes":0}`)
	if code != http.StatusOK || out["enabled"] != true || out["auto_start_agent"] != true || out["auto_start_delay_minutes"] != float64(0) || out["source"] != "database" {
		t.Fatalf("PUT auto_start + delay 0: %d %v", code, out)
	}
	cfg, err := h.inboxConfigView(ctx)
	if err != nil || !cfg.Agent.Enabled || !cfg.Agent.AutoStartAgent || cfg.Agent.AutoStartDelayMinutes == nil || *cfg.Agent.AutoStartDelayMinutes != 0 {
		t.Fatalf("inboxConfigView after delay 0: %+v, err=%v", cfg.Agent, err)
	}
	if cfg.Agent.EffectiveAutoStartDelayMinutes() != 0 {
		t.Fatalf("EffectiveAutoStartDelayMinutes = %d, want 0", cfg.Agent.EffectiveAutoStartDelayMinutes())
	}

	// Legacy PUT with only enabled preserves auto_start_agent and delay=0.
	code, out = call(t, mux, http.MethodPut, inboxTwinPath, h.cfg.Token, `{"enabled":false}`)
	if code != http.StatusOK || out["enabled"] != false || out["auto_start_agent"] != true || out["auto_start_delay_minutes"] != float64(0) {
		t.Fatalf("legacy PUT enabled=false clobbered auto-start fields: %d %v", code, out)
	}

	// Partial PUT updating delay to 60 preserves enabled and auto_start_agent.
	code, out = call(t, mux, http.MethodPut, inboxTwinPath, h.cfg.Token, `{"auto_start_delay_minutes":60}`)
	if code != http.StatusOK || out["enabled"] != false || out["auto_start_agent"] != true || out["auto_start_delay_minutes"] != float64(60) {
		t.Fatalf("PUT delay=60: %d %v", code, out)
	}

	if len(notifications) != 3 {
		t.Fatalf("notifications count = %d, want 3", len(notifications))
	}
	if !notifications[0].AutoStartAgent || notifications[0].AutoStartDelayMinutes == nil || *notifications[0].AutoStartDelayMinutes != 0 {
		t.Fatalf("first notification lost delay=0: %+v", notifications[0])
	}
	if notifications[1].Enabled || !notifications[1].AutoStartAgent || notifications[1].AutoStartDelayMinutes == nil || *notifications[1].AutoStartDelayMinutes != 0 {
		t.Fatalf("second notification lost preserved fields: %+v", notifications[1])
	}
	if notifications[2].AutoStartDelayMinutes == nil || *notifications[2].AutoStartDelayMinutes != 60 {
		t.Fatalf("third notification delay mismatch: %+v", notifications[2])
	}

	// Reject out-of-range, null, fractional, or wrong-typed auto-start fields.
	for _, body := range []string{
		`{"auto_start_agent":null}`,
		`{"auto_start_agent":"true"}`,
		`{"auto_start_delay_minutes":null}`,
		`{"auto_start_delay_minutes":-1}`,
		`{"auto_start_delay_minutes":61}`,
		`{"auto_start_delay_minutes":5.5}`,
		`{"auto_start_delay_minutes":"5"}`,
		`{"enabled":true,"auto_start_delay_minutes":99}`,
	} {
		code, out = call(t, mux, http.MethodPut, inboxTwinPath, h.cfg.Token, body)
		if code != http.StatusBadRequest {
			t.Errorf("accepted invalid body %s: %d %v", body, code, out)
		}
	}
	if len(notifications) != 3 {
		t.Fatalf("invalid requests emitted notifications: %+v", notifications)
	}

	// Corrupt stored delay fails closed.
	if err := h.store.PutSetting(ctx, inboxTwinAutoStartDelayKey, 999); err != nil {
		t.Fatal(err)
	}
	code, out = call(t, mux, http.MethodGet, inboxTwinPath, h.cfg.Token, "")
	if code != http.StatusServiceUnavailable || out["code"] != "inbox_twin_unavailable" {
		t.Fatalf("GET on corrupt delay: %d %v", code, out)
	}
}

func TestInboxTwinAutoStartConfigZeroDefault(t *testing.T) {
	h := newTestManager(t)
	h.store = newMemStore()
	zero := 0
	h.cfg.Inbox.Agent.Enabled = true
	h.cfg.Inbox.Agent.AutoStartAgent = true
	h.cfg.Inbox.Agent.AutoStartDelayMinutes = &zero
	got, err := h.inboxTwin(t.Context())
	if err != nil || !got.Enabled || !got.AutoStartAgent || got.AutoStartDelayMinutes != 0 || got.Source != "config" {
		t.Fatalf("config zero delay: %+v, err=%v", got, err)
	}
}

func TestInboxTwinAutoStartSelfSettingsRequireApproval(t *testing.T) {
	h := newTestManager(t)
	h.store = newMemStore()
	var cards []proto.Interaction
	hubOf(h).answer = func(ix proto.Interaction) proto.Resolution {
		cards = append(cards, ix)
		allow := true
		return proto.Resolution{Allow: &allow}
	}
	if _, err := h.personaSettings(t.Context(), "example", "example", json.RawMessage(`{"action":"set","key":"inbox.agent.auto_start_agent","value":true}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := h.personaSettings(t.Context(), "example", "example", json.RawMessage(`{"action":"set","key":"inbox.agent.auto_start_delay_minutes","value":0}`)); err != nil {
		t.Fatal(err)
	}
	if len(cards) != 2 {
		t.Fatalf("approval cards = %d, want 2", len(cards))
	}
	for i, c := range cards {
		if c.ToolName != "persona_settings" || c.Kind != proto.IxPermission || c.DecisionClass != proto.DecisionDirection {
			t.Fatalf("card %d = %+v, want persona_settings permission with DecisionDirection", i, c)
		}
	}
	state, err := h.inboxTwin(t.Context())
	if err != nil || !state.AutoStartAgent || state.AutoStartDelayMinutes != 0 {
		t.Fatalf("after self_settings: %+v, err=%v", state, err)
	}
	gotBool, err := h.personaSettings(t.Context(), "", "", json.RawMessage(`{"action":"get","key":"inbox.agent.auto_start_agent"}`))
	if err != nil || gotBool != "true" {
		t.Fatalf("get auto_start_agent = %q, err=%v", gotBool, err)
	}
	gotDelay, err := h.personaSettings(t.Context(), "", "", json.RawMessage(`{"action":"get","key":"inbox.agent.auto_start_delay_minutes"}`))
	if err != nil || gotDelay != "0" {
		t.Fatalf("get auto_start_delay_minutes = %q, err=%v", gotDelay, err)
	}
}

func TestInboxTwinOffHoursConcurrencyDebounceHTTP(t *testing.T) {
	h := newTestManager(t)
	h.store = newMemStore()
	cfgOffDelay := 2
	h.cfg.Inbox.Agent.Enabled = true
	h.cfg.Inbox.Agent.Concurrency = 3
	h.cfg.Inbox.Agent.AutoStartOffHoursDelayMinutes = &cfgOffDelay
	var notifications []assistantwire.InboxTwinChanged
	h.opts.Assistant = func(_ context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
		if method != assistantwire.MethodInboxTwinChanged {
			t.Fatalf("unexpected assistant call %s", method)
		}
		var change assistantwire.InboxTwinChanged
		if err := json.Unmarshal(params, &change); err != nil {
			t.Fatal(err)
		}
		notifications = append(notifications, change)
		return json.RawMessage(`{}`), nil
	}
	mux := h.routes()
	ctx := t.Context()

	// Initial GET exposes config defaults including concurrency=3 and off-hours delay=2.
	code, out := call(t, mux, http.MethodGet, inboxTwinPath, h.cfg.Token, "")
	if code != http.StatusOK || out["auto_start_off_hours_only"] != false ||
		out["auto_start_off_hours_delay_minutes"] != float64(2) ||
		out["concurrency"] != float64(3) || out["group_debounce_seconds"] != float64(0) {
		t.Fatalf("initial GET = %d %v", code, out)
	}

	// Partial PUT updates off-hours, concurrency, and group debounce.
	code, out = call(t, mux, http.MethodPut, inboxTwinPath, h.cfg.Token,
		`{"auto_start_agent":true,"auto_start_off_hours_only":true,"auto_start_off_hours_delay_minutes":1,"concurrency":5,"group_debounce_seconds":30}`)
	if code != http.StatusOK || out["auto_start_off_hours_only"] != true ||
		out["auto_start_off_hours_delay_minutes"] != float64(1) ||
		out["concurrency"] != float64(5) || out["group_debounce_seconds"] != float64(30) {
		t.Fatalf("PUT all new fields = %d %v", code, out)
	}
	cfg, err := h.inboxConfigView(ctx)
	if err != nil || !cfg.Agent.AutoStartOffHoursOnly || cfg.Agent.AutoStartOffHoursDelayMinutes == nil ||
		*cfg.Agent.AutoStartOffHoursDelayMinutes != 1 || cfg.Agent.Concurrency != 5 || cfg.Agent.GroupDebounceSeconds != 30 {
		t.Fatalf("inboxConfigView = %+v, err=%v", cfg.Agent, err)
	}

	// Clearing auto_start_off_hours_delay_minutes with null overrides manager.json config back to nil.
	code, out = call(t, mux, http.MethodPut, inboxTwinPath, h.cfg.Token, `{"auto_start_off_hours_delay_minutes":null}`)
	if code != http.StatusOK || out["auto_start_off_hours_delay_minutes"] != nil || out["concurrency"] != float64(5) {
		t.Fatalf("PUT clear off-hours delay = %d %v", code, out)
	}
	cfg, err = h.inboxConfigView(ctx)
	if err != nil || cfg.Agent.AutoStartOffHoursDelayMinutes != nil {
		t.Fatalf("expected nil off-hours delay after null clear, got %+v err=%v", cfg.Agent, err)
	}

	// Boundary values: off-hours delay 0, concurrency 1, debounce 120 and 0.
	code, out = call(t, mux, http.MethodPut, inboxTwinPath, h.cfg.Token,
		`{"auto_start_off_hours_delay_minutes":0,"concurrency":1,"group_debounce_seconds":120}`)
	if code != http.StatusOK || out["auto_start_off_hours_delay_minutes"] != float64(0) ||
		out["concurrency"] != float64(1) || out["group_debounce_seconds"] != float64(120) {
		t.Fatalf("PUT boundary values = %d %v", code, out)
	}

	if len(notifications) != 3 {
		t.Fatalf("notifications = %d, want 3", len(notifications))
	}
	if !notifications[0].AutoStartOffHoursOnly || notifications[0].Concurrency != 5 ||
		notifications[0].GroupDebounceSeconds == nil || *notifications[0].GroupDebounceSeconds != 30 {
		t.Fatalf("first notification mismatch: %+v", notifications[0])
	}
	if notifications[1].AutoStartOffHoursDelayMinutes != nil {
		t.Fatalf("second notification should carry nil off-hours delay: %+v", notifications[1])
	}
	if notifications[2].AutoStartOffHoursDelayMinutes == nil || *notifications[2].AutoStartOffHoursDelayMinutes != 0 ||
		notifications[2].Concurrency != 1 || notifications[2].GroupDebounceSeconds == nil || *notifications[2].GroupDebounceSeconds != 120 {
		t.Fatalf("third notification mismatch: %+v", notifications[2])
	}

	// Reject invalid values for all new fields.
	for _, body := range []string{
		`{"auto_start_off_hours_only":null}`,
		`{"auto_start_off_hours_only":"true"}`,
		`{"auto_start_off_hours_delay_minutes":-1}`,
		`{"auto_start_off_hours_delay_minutes":61}`,
		`{"auto_start_off_hours_delay_minutes":"1"}`,
		`{"concurrency":null}`,
		`{"concurrency":0}`,
		`{"concurrency":6}`,
		`{"concurrency":"2"}`,
		`{"group_debounce_seconds":null}`,
		`{"group_debounce_seconds":-1}`,
		`{"group_debounce_seconds":121}`,
		`{"group_debounce_seconds":"30"}`,
	} {
		code, out = call(t, mux, http.MethodPut, inboxTwinPath, h.cfg.Token, body)
		if code != http.StatusBadRequest {
			t.Errorf("accepted invalid body %s: %d %v", body, code, out)
		}
	}
	if len(notifications) != 3 {
		t.Fatalf("invalid requests emitted notifications: %+v", notifications)
	}

	// Corrupt stored values fail closed.
	for key, bad := range map[string]any{
		inboxTwinConcurrencyKey:            99,
		inboxTwinGroupDebounceKey:          999,
		inboxTwinAutoStartOffHoursDelayKey: 99,
	} {
		corrupt := newTestManager(t)
		corrupt.store = newMemStore()
		if err := corrupt.store.PutSetting(ctx, key, bad); err != nil {
			t.Fatal(err)
		}
		c, resp := call(t, corrupt.routes(), http.MethodGet, inboxTwinPath, corrupt.cfg.Token, "")
		if c != http.StatusServiceUnavailable || resp["code"] != "inbox_twin_unavailable" {
			t.Fatalf("corrupt %s returned %d %v", key, c, resp)
		}
	}
}

func TestInboxTwinPolicyConcurrencySelfSettingsRequireApproval(t *testing.T) {
	h := newTestManager(t)
	h.store = newMemStore()
	var cards []proto.Interaction
	hubOf(h).answer = func(ix proto.Interaction) proto.Resolution {
		cards = append(cards, ix)
		allow := true
		return proto.Resolution{Allow: &allow}
	}
	for _, payload := range []string{
		`{"action":"set","key":"inbox.agent.auto_start_off_hours_only","value":true}`,
		`{"action":"set","key":"inbox.agent.auto_start_off_hours_delay_minutes","value":1}`,
		`{"action":"set","key":"inbox.agent.concurrency","value":4}`,
		`{"action":"set","key":"inbox.agent.group_debounce_seconds","value":30}`,
		`{"action":"set","key":"inbox.agent.auto_start_off_hours_delay_minutes","value":null}`,
	} {
		if _, err := h.personaSettings(t.Context(), "example", "example", json.RawMessage(payload)); err != nil {
			t.Fatalf("personaSettings %s: %v", payload, err)
		}
	}
	if len(cards) != 5 {
		t.Fatalf("approval cards = %d, want 5", len(cards))
	}
	for i, c := range cards {
		if c.ToolName != "persona_settings" || c.Kind != proto.IxPermission || c.DecisionClass != proto.DecisionDirection {
			t.Fatalf("card %d = %+v, want DecisionDirection", i, c)
		}
	}
	state, err := h.inboxTwin(t.Context())
	if err != nil || !state.AutoStartOffHoursOnly || state.AutoStartOffHoursDelayMinutes != nil ||
		state.Concurrency != 4 || state.GroupDebounceSeconds != 30 {
		t.Fatalf("final state = %+v, err=%v", state, err)
	}
}

func TestInboxTwinSecondLevelDelayDMDebounceAndActiveCooldown(t *testing.T) {
	ctx := t.Context()
	h := newTestManager(t)
	h.store = newMemStore()
	var notifications []assistantwire.InboxTwinChanged
	h.opts.Assistant = func(_ context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
		if method == assistantwire.MethodInboxTwinChanged {
			var ch assistantwire.InboxTwinChanged
			if err := json.Unmarshal(params, &ch); err != nil {
				t.Errorf("unmarshal InboxTwinChanged: %v", err)
			}
			notifications = append(notifications, ch)
			return json.RawMessage(`{}`), nil
		}
		return json.RawMessage(`{}`), nil
	}
	mux := h.routes()

	// Defaults: 300s / 5m delay, 0s DM debounce, 180s active chat cooldown.
	code, out := call(t, mux, http.MethodGet, inboxTwinPath, h.cfg.Token, "")
	if code != http.StatusOK || out["auto_start_delay_seconds"] != float64(300) || out["auto_start_delay_minutes"] != float64(5) ||
		out["dm_debounce_seconds"] != float64(0) || out["active_chat_cooldown_seconds"] != float64(180) {
		t.Fatalf("defaults = %d %v", code, out)
	}

	// Set 30s sub-minute auto-start delay, 15s DM debounce, and 240s active chat cooldown.
	code, out = call(t, mux, http.MethodPut, inboxTwinPath, h.cfg.Token,
		`{"auto_start_delay_seconds":30,"dm_debounce_seconds":15,"active_chat_cooldown_seconds":240}`)
	if code != http.StatusOK || out["auto_start_delay_seconds"] != float64(30) || out["auto_start_delay_minutes"] != float64(0) ||
		out["dm_debounce_seconds"] != float64(15) || out["active_chat_cooldown_seconds"] != float64(240) {
		t.Fatalf("PUT 30s/15s/240s = %d %v", code, out)
	}
	if len(notifications) != 1 || notifications[0].AutoStartDelaySeconds == nil || *notifications[0].AutoStartDelaySeconds != 30 ||
		notifications[0].DMDebounceSeconds == nil || *notifications[0].DMDebounceSeconds != 15 ||
		notifications[0].ActiveChatCooldownSeconds == nil || *notifications[0].ActiveChatCooldownSeconds != 240 {
		t.Fatalf("notification = %+v", notifications)
	}

	// Verify inbox.config propagates all three new fields.
	cfgView, err := h.inboxConfigView(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if cfgView.Agent.EffectiveAutoStartDelaySeconds() != 30 || cfgView.Agent.EffectiveDMDebounceSeconds() != 15 ||
		cfgView.Agent.EffectiveActiveChatCooldownSeconds() != 240 {
		t.Fatalf("inboxConfigView.Agent = %+v", cfgView.Agent)
	}

	// Legacy minutes-only PUT syncs auto_start_delay_seconds back to minutes * 60.
	code, out = call(t, mux, http.MethodPut, inboxTwinPath, h.cfg.Token, `{"auto_start_delay_minutes":2}`)
	if code != http.StatusOK || out["auto_start_delay_minutes"] != float64(2) || out["auto_start_delay_seconds"] != float64(120) {
		t.Fatalf("legacy minutes PUT = %d %v", code, out)
	}

	// Setting 0 disables active chat cooldown cleanly.
	code, out = call(t, mux, http.MethodPut, inboxTwinPath, h.cfg.Token, `{"active_chat_cooldown_seconds":0}`)
	if code != http.StatusOK || out["active_chat_cooldown_seconds"] != float64(0) {
		t.Fatalf("disable cooldown PUT = %d %v", code, out)
	}

	// Reject out-of-range and bad types for all three new fields.
	for _, body := range []string{
		`{"auto_start_delay_seconds":null}`,
		`{"auto_start_delay_seconds":-1}`,
		`{"auto_start_delay_seconds":3601}`,
		`{"auto_start_delay_seconds":"30"}`,
		`{"dm_debounce_seconds":null}`,
		`{"dm_debounce_seconds":-1}`,
		`{"dm_debounce_seconds":121}`,
		`{"active_chat_cooldown_seconds":null}`,
		`{"active_chat_cooldown_seconds":-1}`,
		`{"active_chat_cooldown_seconds":1801}`,
	} {
		code, out = call(t, mux, http.MethodPut, inboxTwinPath, h.cfg.Token, body)
		if code != http.StatusBadRequest {
			t.Errorf("accepted invalid body %s: %d %v", body, code, out)
		}
	}

	// Corrupt stored values fail closed.
	for key, bad := range map[string]any{
		inboxTwinAutoStartDelaySecondsKey: 9999,
		inboxTwinDMDebounceKey:            999,
		inboxTwinActiveChatCooldownKey:    9999,
	} {
		corrupt := newTestManager(t)
		corrupt.store = newMemStore()
		if err := corrupt.store.PutSetting(ctx, key, bad); err != nil {
			t.Fatal(err)
		}
		c, resp := call(t, corrupt.routes(), http.MethodGet, inboxTwinPath, corrupt.cfg.Token, "")
		if c != http.StatusServiceUnavailable || resp["code"] != "inbox_twin_unavailable" {
			t.Fatalf("corrupt %s returned %d %v", key, c, resp)
		}
	}

	// persona_settings requires owner approval for all three new keys and handles 30s -> 0m transition cleanly.
	var cards []proto.Interaction
	hubOf(h).answer = func(ix proto.Interaction) proto.Resolution {
		cards = append(cards, ix)
		allow := true
		return proto.Resolution{Allow: &allow}
	}
	for _, payload := range []string{
		`{"action":"set","key":"inbox.agent.auto_start_delay_seconds","value":30}`,
		`{"action":"set","key":"inbox.agent.dm_debounce_seconds","value":20}`,
		`{"action":"set","key":"inbox.agent.active_chat_cooldown_seconds","value":300}`,
		`{"action":"set","key":"inbox.agent.auto_start_delay_minutes","value":0}`,
	} {
		if _, err := h.personaSettings(ctx, "example", "example", json.RawMessage(payload)); err != nil {
			t.Fatalf("personaSettings %s: %v", payload, err)
		}
	}
	if len(cards) != 4 {
		t.Fatalf("approval cards = %d, want 4", len(cards))
	}
	state, err := h.inboxTwin(ctx)
	if err != nil || state.AutoStartDelaySeconds != 0 || state.AutoStartDelayMinutes != 0 ||
		state.DMDebounceSeconds != 20 || state.ActiveChatCooldownSeconds != 300 {
		t.Fatalf("final self-settings state = %+v, err=%v", state, err)
	}

	// Same-chat session reuse window defaults to 20 min, accepts 0..60, rejects out-of-range, and requires approval via persona_settings.
	if state.SessionReuseWindowMinutes != assistantwire.DefaultInboxSessionReuseMinutes {
		t.Fatalf("default SessionReuseWindowMinutes = %d, want %d", state.SessionReuseWindowMinutes, assistantwire.DefaultInboxSessionReuseMinutes)
	}
	code, out = call(t, mux, http.MethodPut, inboxTwinPath, h.cfg.Token, `{"session_reuse_window_minutes":30}`)
	if code != http.StatusOK || out["session_reuse_window_minutes"] != float64(30) {
		t.Fatalf("PUT session_reuse_window_minutes=30 -> %d %v", code, out)
	}
	cfgView, err = h.inboxConfigView(ctx)
	if err != nil || cfgView.Agent.EffectiveSessionReuseWindowMinutes() != 30 {
		t.Fatalf("inboxConfigView.Agent.SessionReuseWindowMinutes = %+v, err=%v", cfgView.Agent.SessionReuseWindowMinutes, err)
	}
	code, out = call(t, mux, http.MethodPut, inboxTwinPath, h.cfg.Token, `{"session_reuse_window_minutes":0}`)
	if code != http.StatusOK || out["session_reuse_window_minutes"] != float64(0) {
		t.Fatalf("PUT session_reuse_window_minutes=0 -> %d %v", code, out)
	}
	for _, body := range []string{
		`{"session_reuse_window_minutes":null}`,
		`{"session_reuse_window_minutes":-1}`,
		`{"session_reuse_window_minutes":61}`,
		`{"session_reuse_window_minutes":"20"}`,
	} {
		code, out = call(t, mux, http.MethodPut, inboxTwinPath, h.cfg.Token, body)
		if code != http.StatusBadRequest {
			t.Errorf("accepted invalid session_reuse_window_minutes body %s: %d %v", body, code, out)
		}
	}
	corruptReuse := newTestManager(t)
	corruptReuse.store = newMemStore()
	if err := corruptReuse.store.PutSetting(ctx, inboxTwinSessionReuseKey, 99); err != nil {
		t.Fatal(err)
	}
	if c, resp := call(t, corruptReuse.routes(), http.MethodGet, inboxTwinPath, corruptReuse.cfg.Token, ""); c != http.StatusServiceUnavailable || resp["code"] != "inbox_twin_unavailable" {
		t.Fatalf("corrupt %s returned %d %v", inboxTwinSessionReuseKey, c, resp)
	}
	if _, err := h.personaSettings(ctx, "example", "example", json.RawMessage(`{"action":"set","key":"inbox.agent.session_reuse_window_minutes","value":25}`)); err != nil {
		t.Fatalf("personaSettings session_reuse_window_minutes: %v", err)
	}
	if len(cards) != 5 {
		t.Fatalf("approval cards after session reuse = %d, want 5", len(cards))
	}
	state, err = h.inboxTwin(ctx)
	if err != nil || state.SessionReuseWindowMinutes != 25 {
		t.Fatalf("final SessionReuseWindowMinutes = %d, err=%v", state.SessionReuseWindowMinutes, err)
	}
}
