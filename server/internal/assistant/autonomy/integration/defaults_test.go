package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
)

var allPolicies = []string{"", settings.OrchestrationGuided, settings.LegacyOrchestrationModelLed, settings.OrchestrationAutonomous, "unknown_future_value"}

func isAutonomous(policy string) bool { return policy == settings.OrchestrationAutonomous }

func TestBoolSettingDefaultsByTier(t *testing.T) {
	on, off := true, false
	keys := []string{"assistant.pr_events_route_to_agent"}
	for _, policy := range allPolicies {
		for _, key := range keys {
			if got := autonomy.BoolSetting(policy, key, nil); got != isAutonomous(policy) {
				t.Errorf("%q %s unset = %v, want %v", policy, key, got, isAutonomous(policy))
			}
			// A value the owner set wins in every tier, including off under autonomous.
			if !autonomy.BoolSetting(policy, key, &on) || autonomy.BoolSetting(policy, key, &off) {
				t.Errorf("%q %s: a saved value did not win", policy, key)
			}
		}
		// Every other off-by-default setting stays off when unset, whatever the tier; the prompt-slimming switches go
		// through PromptSlimSetting instead.
		for _, key := range []string{"assistant.conversation_topics_context", "assistant.approval_plain_explain", "assistant.prompt_runtime_slim", settings.PromptWorkerSlimKey, ""} {
			if autonomy.BoolSetting(policy, key, nil) {
				t.Errorf("%q %s unset is on", policy, key)
			}
		}
	}
}

// The prompt-slimming switches are on under autonomous whatever is saved, and exactly what is saved otherwise.
func TestPromptSlimSettingIsSavedOrAutonomous(t *testing.T) {
	on, off := true, false
	for _, policy := range allPolicies {
		for _, saved := range []*bool{nil, &off, &on} {
			want := isAutonomous(policy) || saved == &on
			if got := autonomy.PromptSlimSetting(policy, saved); got != want {
				t.Errorf("%q saved %v = %v, want %v", policy, saved, got, want)
			}
		}
	}
	for _, tc := range []struct {
		policy string
		saved  *bool
		want   string
	}{
		{settings.OrchestrationAutonomous, nil, "true (effective: true, source: orchestration_policy=autonomous, stored: unset)"},
		{settings.OrchestrationAutonomous, &off, "true (effective: true, source: orchestration_policy=autonomous, stored: false)"},
		{settings.OrchestrationAutonomous, &on, "true (effective: true, source: setting+orchestration_policy=autonomous, stored: true)"},
		{settings.OrchestrationGuided, &on, "true (effective: true, source: setting, stored: true)"},
		{settings.LegacyOrchestrationModelLed, &off, "false (effective: false, source: setting, stored: false)"},
		{"", nil, "false (effective: false, source: default, stored: unset)"},
	} {
		if got := autonomy.PromptSlimStatus(tc.policy, tc.saved); got != tc.want {
			t.Errorf("PromptSlimStatus(%q, %v) = %q, want %q", tc.policy, tc.saved, got, tc.want)
		}
	}
}

func TestReworkRoundsDefaultsByTier(t *testing.T) {
	three, zero := 3, 0
	for _, policy := range allPolicies {
		want := 0 // the caller's own default (2)
		if isAutonomous(policy) {
			want = autonomy.AutonomousMaxReworkRounds
		}
		if got := autonomy.ReworkRounds(policy, nil); got != want {
			t.Errorf("%q unset = %d, want %d", policy, got, want)
		}
		if got := autonomy.ReworkRounds(policy, &three); got != 3 {
			t.Errorf("%q saved 3 = %d", policy, got)
		}
		if got := autonomy.ReworkRounds(policy, &zero); got != 0 {
			t.Errorf("%q saved 0 = %d, want it passed through to the caller's range check", policy, got)
		}
	}
	if autonomy.AutonomousMaxReworkRounds != 5 {
		t.Fatalf("AutonomousMaxReworkRounds = %d", autonomy.AutonomousMaxReworkRounds)
	}
}

func TestRelayHopsAndSnapshotBudgetByTier(t *testing.T) {
	for _, policy := range allPolicies {
		hops, budget := autonomy.RelayMaxHops(policy, 3), autonomy.SnapshotBudget(policy, 6000)
		wantHops, wantBudget := 3, 6000
		if isAutonomous(policy) {
			wantHops, wantBudget = 5, 9000
		}
		if hops != wantHops || budget != wantBudget {
			t.Errorf("%q: hops %d budget %d, want %d %d", policy, hops, budget, wantHops, wantBudget)
		}
	}
	// Never below the base a caller passes, even if it grows past the autonomous value.
	if got := autonomy.RelayMaxHops(settings.OrchestrationAutonomous, 7); got != 7 {
		t.Fatalf("autonomous hops with base 7 = %d", got)
	}
	if got := autonomy.SnapshotBudget(settings.OrchestrationAutonomous, 12000); got != 12000 {
		t.Fatalf("autonomous budget with base 12000 = %d", got)
	}
}

func TestStallStaysWithSupervisorByTier(t *testing.T) {
	for _, policy := range allPolicies {
		if got := autonomy.StallStaysWithSupervisor(policy, "keep_waiting", "external"); got != isAutonomous(policy) {
			t.Errorf("%q keep_waiting external = %v", policy, got)
		}
		// A wait on the owner, or no keep_waiting policy, still asks the owner in every tier.
		for _, tc := range [][2]string{{"keep_waiting", "owner_decision"}, {"keep_waiting", "owner_action"}, {"keep_waiting", ""}, {"", "external"}} {
			if autonomy.StallStaysWithSupervisor(policy, tc[0], tc[1]) {
				t.Errorf("%q %v stays with the supervisor", policy, tc)
			}
		}
	}
}

func TestParkedStallStaysWithSupervisorByTier(t *testing.T) {
	for _, policy := range allPolicies {
		if got := autonomy.ParkedStallStaysWithSupervisor(policy, true); got != isAutonomous(policy) {
			t.Errorf("%q parked externally = %v", policy, got)
		}
		if autonomy.ParkedStallStaysWithSupervisor(policy, false) {
			t.Errorf("%q: a to-do not parked externally stays with the supervisor", policy)
		}
	}
}

// The default-on prompt-slimming switches (prompt_runtime_slim, prompt_context_dedup) are on when unset across all
// tiers, honor explicit false under guided, and stay on under autonomous whatever is stored.
func TestPromptSlimDefaultOnSettingAndStatus(t *testing.T) {
	on, off := true, false
	for _, policy := range allPolicies {
		for _, saved := range []*bool{nil, &off, &on} {
			want := isAutonomous(policy) || saved == nil || *saved
			if got := autonomy.PromptSlimDefaultOnSetting(policy, saved); got != want {
				t.Errorf("%q saved %v = %v, want %v", policy, saved, got, want)
			}
		}
	}
	for _, tc := range []struct {
		policy string
		saved  *bool
		want   string
	}{
		{settings.OrchestrationAutonomous, nil, "true (effective: true, source: orchestration_policy=autonomous, stored: unset)"},
		{settings.OrchestrationAutonomous, &off, "true (effective: true, source: orchestration_policy=autonomous, stored: false)"},
		{settings.OrchestrationAutonomous, &on, "true (effective: true, source: setting+orchestration_policy=autonomous, stored: true)"},
		{settings.OrchestrationGuided, &on, "true (effective: true, source: setting, stored: true)"},
		{settings.OrchestrationGuided, &off, "false (effective: false, source: setting, stored: false)"},
		{settings.LegacyOrchestrationModelLed, &off, "false (effective: false, source: setting, stored: false)"},
		{settings.OrchestrationGuided, nil, "true (effective: true, source: default, stored: unset)"},
		{"", nil, "true (effective: true, source: default, stored: unset)"},
	} {
		if got := autonomy.PromptSlimDefaultOnStatus(tc.policy, tc.saved); got != tc.want {
			t.Errorf("PromptSlimDefaultOnStatus(%q, %v) = %q, want %q", tc.policy, tc.saved, got, tc.want)
		}
	}
}

type effectiveDefaultsView struct {
	OrchestrationPolicy  string   `json:"orchestration_policy"`
	MaxReworkRounds      int      `json:"max_rework_rounds"`
	PREventsRouteToAgent bool     `json:"pr_events_route_to_agent"`
	PromptRuntimeSlim    bool     `json:"prompt_runtime_slim"`
	PromptContextDedup   bool     `json:"prompt_context_dedup"`
	PromptWorkerSlim     bool     `json:"prompt_worker_slim"`
	LimitFallbacks       []string `json:"limit_fallbacks"`
	LimitFallbacksOff    bool     `json:"limit_fallbacks_off"`
}

// TestEffectiveDefaultsInAssistantView reads GET /api/v1/assistant through each tier: guided and model_led show the
// default-on prompt_runtime_slim and prompt_context_dedup (with prompt_worker_slim still off), autonomous turns on its
// own defaults, saved values win (except prompt-slimming switches staying on under autonomous), and going back to
// guided restores the guided defaults because nothing was written into the saved settings.
func TestEffectiveDefaultsInAssistantView(t *testing.T) {
	st := &autonomyMemStore{MemStore: &platformtest.MemStore{}}
	hub := newAutonomyTestHub(assistant.Device{ID: "server", Name: "Server", Home: "/home/dev", Online: true, Reachable: true})
	read := func(saved map[string]any) effectiveDefaultsView {
		t.Helper()
		if err := st.PutSetting(context.Background(), "assistant", saved); err != nil {
			t.Fatal(err)
		}
		rec := doHTTPWithManager(t, newPolicyService(t, "assistant", st, hub), "GET", "/api/v1/assistant", "assistant", "full", "")
		var v effectiveDefaultsView
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &v) != nil {
			t.Fatalf("GET: %d %s", rec.Code, rec.Body.String())
		}
		return v
	}
	old := effectiveDefaultsView{OrchestrationPolicy: settings.OrchestrationGuided, MaxReworkRounds: 2,
		PromptRuntimeSlim: true, PromptContextDedup: true}
	if got := read(map[string]any{}); !viewEqual(got, old) {
		t.Fatalf("default = %+v, want %+v", got, old)
	}
	// A stored retired model_led reads as guided, with guided's defaults.
	if got := read(map[string]any{"orchestration_policy": "model_led"}); !viewEqual(got, old) {
		t.Fatalf("model_led = %+v, want %+v", got, old)
	}
	// Explicit false under guided opts out of prompt_runtime_slim and prompt_context_dedup cleanly.
	optOut := effectiveDefaultsView{OrchestrationPolicy: settings.OrchestrationGuided, MaxReworkRounds: 2}
	if got := read(map[string]any{"orchestration_policy": "guided", "prompt_runtime_slim": false, "prompt_context_dedup": false}); !viewEqual(got, optOut) {
		t.Fatalf("guided explicit opt-out = %+v, want %+v", got, optOut)
	}
	auto := effectiveDefaultsView{OrchestrationPolicy: settings.OrchestrationAutonomous, MaxReworkRounds: 5,
		PREventsRouteToAgent: true, PromptRuntimeSlim: true, PromptContextDedup: true, PromptWorkerSlim: true}
	if got := read(map[string]any{"orchestration_policy": "autonomous"}); !viewEqual(got, auto) {
		t.Fatalf("autonomous = %+v, want %+v", got, auto)
	}
	// A saved value wins under autonomous, except that the prompt-slimming switches stay on with the tier.
	explicit := map[string]any{"orchestration_policy": "autonomous", "max_rework_rounds": 3, "pr_events_route_to_agent": false,
		"prompt_runtime_slim": false, "prompt_context_dedup": false, "prompt_worker_slim": false, "limit_fallbacks_off": true}
	want := effectiveDefaultsView{OrchestrationPolicy: settings.OrchestrationAutonomous, MaxReworkRounds: 3, LimitFallbacksOff: true,
		PromptRuntimeSlim: true, PromptContextDedup: true, PromptWorkerSlim: true}
	if got := read(explicit); !viewEqual(got, want) {
		t.Fatalf("autonomous with saved values = %+v, want %+v", got, want)
	}
	// Back to guided: the guided defaults, at once.
	if got := read(map[string]any{"orchestration_policy": "guided"}); !viewEqual(got, old) {
		t.Fatalf("back to guided = %+v, want %+v", got, old)
	}
	// Saved values under guided are kept as they are.
	explicit = map[string]any{"orchestration_policy": "guided", "max_rework_rounds": 4, "pr_events_route_to_agent": true,
		"prompt_runtime_slim": true, "prompt_context_dedup": true, "prompt_worker_slim": true}
	want = effectiveDefaultsView{OrchestrationPolicy: settings.OrchestrationGuided, MaxReworkRounds: 4,
		PREventsRouteToAgent: true, PromptRuntimeSlim: true, PromptContextDedup: true, PromptWorkerSlim: true}
	if got := read(explicit); !viewEqual(got, want) {
		t.Fatalf("guided with saved values = %+v, want %+v", got, want)
	}
}

func viewEqual(a, b effectiveDefaultsView) bool {
	return a.OrchestrationPolicy == b.OrchestrationPolicy && a.MaxReworkRounds == b.MaxReworkRounds &&
		a.PREventsRouteToAgent == b.PREventsRouteToAgent && a.PromptRuntimeSlim == b.PromptRuntimeSlim &&
		a.PromptContextDedup == b.PromptContextDedup && a.PromptWorkerSlim == b.PromptWorkerSlim &&
		slices.Equal(a.LimitFallbacks, b.LimitFallbacks) && a.LimitFallbacksOff == b.LimitFallbacksOff
}
