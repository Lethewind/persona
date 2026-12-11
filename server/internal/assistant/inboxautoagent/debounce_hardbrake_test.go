package inboxautoagent_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestDirectAndGroupChatDebounceLogic(t *testing.T) {
	if !inboxautoagent.IsDirectChatItem("dm", false, false, false, false, false, false) {
		t.Fatal("kind=dm should be a direct chat")
	}
	if !inboxautoagent.IsDirectChatItem("", true, false, false, false, false, false) {
		t.Fatal("non-group Lark chat should be a direct chat")
	}
	if !inboxautoagent.IsDirectChatItem("dm", true, false, true, false, false, false) {
		t.Fatal("grouped dm item should remain a direct chat")
	}
	if inboxautoagent.IsDirectChatItem("group", true, true, true, false, false, false) {
		t.Fatal("group chat must not be a direct chat")
	}
	if inboxautoagent.IsDirectChatItem("bot", true, false, false, false, false, false) {
		t.Fatal("bot chat must not be a direct chat")
	}
	if inboxautoagent.IsDirectChatItem("dm", false, false, false, true, false, false) {
		t.Fatal("mail must not be a direct chat")
	}

	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	cfgDMOnly := assistantwire.InboxAgentConfig{DMDebounceSeconds: 15, GroupDebounceSeconds: 0}
	cfgGroupOnly := assistantwire.InboxAgentConfig{DMDebounceSeconds: 0, GroupDebounceSeconds: 30}

	if d := inboxautoagent.ChatDebounceDuration("dm", true, false, false, false, false, false, 0, cfgDMOnly); d != 15*time.Second {
		t.Fatalf("DM debounce duration = %v, want 15s", d)
	}
	if d := inboxautoagent.ChatDebounceDuration("group", true, true, true, false, false, false, 0, cfgDMOnly); d != 0 {
		t.Fatalf("group duration when only DM debounce set = %v, want 0", d)
	}
	if d := inboxautoagent.ChatDebounceDuration("dm", true, false, false, false, false, false, 0, cfgGroupOnly); d != 0 {
		t.Fatalf("DM duration when only group debounce set = %v, want 0 (backward compat)", d)
	}

	// PlanChatMessageNote coalesces rapid DM bursts and skips when user note is pending or scopedOnly.
	type testNote struct {
		name, text string
		deferred   bool
	}
	pending := []testNote{{name: "new_messages", text: "msg 1"}}
	out, deadline, coalesced := inboxautoagent.PlanChatMessageNote(
		pending, testNote{name: "new_messages", text: "msg 1 + msg 2"},
		func(n testNote) bool { return !n.deferred && n.name == "new_messages" },
		false, false, "dm", true, false, false, false, false, false, 0,
		now, now, now, cfgDMOnly,
	)
	if !coalesced || len(out) != 1 || out[0].text != "msg 1 + msg 2" || !deadline.Equal(now.Add(15*time.Second)) {
		t.Fatalf("DM PlanChatMessageNote = (%+v, %v, %v)", out, deadline, coalesced)
	}
	_, dUser, cUser := inboxautoagent.PlanChatMessageNote(
		pending, testNote{name: "new_messages", text: "msg 3"},
		func(n testNote) bool { return !n.deferred && n.name == "new_messages" },
		true, false, "dm", true, false, false, false, false, false, 0,
		now, now, now, cfgDMOnly,
	)
	if cUser || !dUser.IsZero() {
		t.Fatalf("user pending must bypass DM debounce: (%v, %v)", dUser, cUser)
	}
}

func TestActiveChatCooldownTrackerAndDuration(t *testing.T) {
	// Canonical key matches grouped and ungrouped Lark items for the same chat.
	k1 := inboxautoagent.ChatCooldownKey("lark", "dm", 1, "oc_dm_1", "", "chat:oc_dm_1", true, false, false, false, false, false)
	k2 := inboxautoagent.ChatCooldownKey("lark", "dm", 1, "oc_dm_1", "chat:oc_dm_1", "", true, false, true, false, false, false)
	if k1 == "" || k1 != k2 {
		t.Fatalf("canonical Lark keys mismatch: %q vs %q", k1, k2)
	}
	if mailKey := inboxautoagent.ChatCooldownKey("mail", "mail", 0, "", "", "uid:1", false, false, false, true, false, false); mailKey != "" {
		t.Fatalf("mail must not produce cooldown key: %q", mailKey)
	}

	var tracker inboxautoagent.ActiveChatTracker
	base := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	tracker.Record(k1, base, base)
	// Older reply timestamp must not wind back recorded active time.
	tracker.Record(k1, base.Add(-30*time.Second), base.Add(5*time.Second))
	if rem := tracker.Remaining(k1, 180*time.Second, base.Add(30*time.Second)); rem != 150*time.Second {
		t.Fatalf("remaining = %v, want 150s", rem)
	}
	if rem := tracker.Remaining(k1, 180*time.Second, base.Add(180*time.Second)); rem != 0 {
		t.Fatalf("remaining at exact expiry = %v, want 0", rem)
	}
	if rem := tracker.Remaining(k1, 0, base.Add(1*time.Second)); rem != 0 {
		t.Fatalf("disabled cooldown remaining = %v, want 0", rem)
	}

	// Cooldown boosts start buffer up to min(max(base*2, 60s), 120s, cooldownRemaining).
	cfg := assistantwire.InboxAgentConfig{DMDebounceSeconds: 15}
	if d := inboxautoagent.ChatDebounceDuration("dm", true, false, false, false, false, false, 150*time.Second, cfg); d != 60*time.Second {
		t.Fatalf("boosted DM debounce with 150s remaining = %v, want 60s", d)
	}
	// Smooth taper when remaining < 60s (but never below base 15s).
	if d := inboxautoagent.ChatDebounceDuration("dm", true, false, false, false, false, false, 25*time.Second, cfg); d != 25*time.Second {
		t.Fatalf("tapered DM debounce with 25s remaining = %v, want 25s", d)
	}
	if d := inboxautoagent.ChatDebounceDuration("dm", true, false, false, false, false, false, 10*time.Second, cfg); d != 15*time.Second {
		t.Fatalf("base-floored DM debounce with 10s remaining = %v, want 15s", d)
	}
	// Large base (90s) caps boost at 120s.
	cfgLarge := assistantwire.InboxAgentConfig{DMDebounceSeconds: 90}
	if d := inboxautoagent.ChatDebounceDuration("dm", true, false, false, false, false, false, 180*time.Second, cfgLarge); d != 120*time.Second {
		t.Fatalf("capped boost = %v, want 120s", d)
	}
}

func TestSecondLevelAutoStartDelayBackwardCompat(t *testing.T) {
	// Default (both nil) -> 300s / 5m.
	var def assistantwire.InboxAgentConfig
	if def.EffectiveAutoStartDelaySeconds() != 300 || def.EffectiveAutoStartDelayMinutes() != 5 || inboxautoagent.EffectiveDelay(def) != 5*time.Minute {
		t.Fatalf("default delay = %ds / %dm / %v", def.EffectiveAutoStartDelaySeconds(), def.EffectiveAutoStartDelayMinutes(), inboxautoagent.EffectiveDelay(def))
	}
	// Legacy minutes-only config -> seconds derived seamlessly.
	legacy := assistantwire.InboxAgentConfig{Enabled: true, AutoStartAgent: true, AutoStartDelayMinutes: intPtr(3)}
	if legacy.EffectiveAutoStartDelaySeconds() != 180 || inboxautoagent.EffectiveDelay(legacy) != 3*time.Minute {
		t.Fatalf("legacy 3m delay = %ds / %v", legacy.EffectiveAutoStartDelaySeconds(), inboxautoagent.EffectiveDelay(legacy))
	}
	// Sub-minute 30s config takes precedence over legacy minutes.
	sec30 := assistantwire.InboxAgentConfig{Enabled: true, AutoStartAgent: true, AutoStartDelayMinutes: intPtr(5), AutoStartDelaySeconds: intPtr(30)}
	if sec30.EffectiveAutoStartDelaySeconds() != 30 || sec30.EffectiveAutoStartDelayMinutes() != 0 || inboxautoagent.EffectiveDelay(sec30) != 30*time.Second {
		t.Fatalf("30s delay = %ds / %dm / %v", sec30.EffectiveAutoStartDelaySeconds(), sec30.EffectiveAutoStartDelayMinutes(), inboxautoagent.EffectiveDelay(sec30))
	}
	allowed, mins, secs := inboxautoagent.PromptAutoStartDelay(sec30, "", time.Now(), time.UTC)
	if !allowed || mins != 0 || secs != 30 {
		t.Fatalf("PromptAutoStartDelay(30s) = (%v, %d, %d)", allowed, mins, secs)
	}
	// Clamping upper bound (3600s) and lower bound (0s).
	clamped := assistantwire.InboxAgentConfig{AutoStartDelaySeconds: intPtr(9999)}
	if clamped.EffectiveAutoStartDelaySeconds() != 3600 || clamped.EffectiveAutoStartDelayMinutes() != 60 {
		t.Fatalf("clamped max = %ds / %dm", clamped.EffectiveAutoStartDelaySeconds(), clamped.EffectiveAutoStartDelayMinutes())
	}
	// ApplyTwinChanged syncs both directions.
	var cfg assistantwire.InboxAgentConfig
	inboxautoagent.ApplyTwinChanged(&cfg, assistantwire.InboxTwinChanged{
		Enabled:                   true,
		AutoStartAgent:            true,
		AutoStartDelaySeconds:     intPtr(30),
		DMDebounceSeconds:         intPtr(15),
		ActiveChatCooldownSeconds: intPtr(240),
	})
	if cfg.EffectiveAutoStartDelaySeconds() != 30 || cfg.EffectiveAutoStartDelayMinutes() != 0 ||
		cfg.EffectiveDMDebounceSeconds() != 15 || cfg.EffectiveActiveChatCooldownSeconds() != 240 {
		t.Fatalf("ApplyTwinChanged(seconds) = %+v", cfg)
	}
	inboxautoagent.ApplyTwinChanged(&cfg, assistantwire.InboxTwinChanged{
		Enabled:               true,
		AutoStartAgent:        true,
		AutoStartDelayMinutes: intPtr(2),
	})
	if cfg.EffectiveAutoStartDelaySeconds() != 120 || cfg.EffectiveAutoStartDelayMinutes() != 2 {
		t.Fatalf("ApplyTwinChanged(legacy minutes) = %+v", cfg)
	}
}

func TestHardBrakeQueueSuppressionAndEligibility(t *testing.T) {
	var q inboxautoagent.HardBrakeQueue
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)

	q.Enqueue(inboxautoagent.NewHardBrakeTarget("i1", "self_replied", "m1", "twin-1", "", ""))
	q.Enqueue(inboxautoagent.NewHardBrakeTarget("i1", "self_replied", "", "", "m1", "auto-1"))
	got, ok := q.Take("i1")
	if !ok || got.TwinSession() != "twin-1" || got.AutoSession() != "auto-1" {
		t.Fatalf("merged hard-brake target = %+v, ok=%v", got, ok)
	}
	if _, again := q.Take("i1"); again {
		t.Fatal("Take must consume target once")
	}

	q.Suppress("m1", "twin-1", now, 5*time.Minute)
	if !q.IsSuppressed("m1", "twin-1", now.Add(4*time.Minute)) {
		t.Fatal("expected twin-1 suppressed inside TTL")
	}
	if q.IsSuppressed("m1", "twin-1", now.Add(6*time.Minute)) {
		t.Fatal("expected twin-1 suppression expired after TTL")
	}
	q.Suppress("m1", "auto-1", now, 5*time.Minute)
	q.Unsuppress("m1", "auto-1")
	if q.IsSuppressed("m1", "auto-1", now.Add(time.Second)) {
		t.Fatal("Unsuppress must clear suppression immediately")
	}

	// All 5 interactive kinds produce fail-closed deny/dismiss resolutions.
	for _, kind := range []string{proto.IxPermission, proto.IxPlan, proto.IxScreen, proto.IxQuestion, proto.IxElicitation} {
		res, handled := inboxautoagent.ClosedSessionInteractionResolution(kind)
		if !handled {
			t.Fatalf("kind %q not handled", kind)
		}
		if kind == proto.IxPermission && (res.Allow == nil || *res.Allow) {
			t.Fatalf("permission must resolve Allow=false: %+v", res)
		}
		if kind == proto.IxPlan && (res.Approve == nil || *res.Approve) {
			t.Fatalf("plan must resolve Approve=false: %+v", res)
		}
		if (kind == proto.IxScreen || kind == proto.IxQuestion || kind == proto.IxElicitation) && !res.Dismiss {
			t.Fatalf("kind %q must resolve Dismiss=true: %+v", kind, res)
		}
	}

	if !inboxautoagent.AutoAgentStopEligible(false, true, false, false, true, true, false, true, false) {
		t.Fatal("eligible auto-agent should be stoppable")
	}
	if inboxautoagent.AutoAgentStopEligible(false, true, false, false, true, true, true, true, false) {
		t.Fatal("assistant/main session must never be eligible")
	}
	if inboxautoagent.AutoAgentStopEligible(false, true, false, true, true, true, false, true, false) {
		t.Fatal("shared open item session must never be eligible")
	}
	if inboxautoagent.AutoAgentStopEligible(false, true, false, false, true, true, false, true, true) {
		t.Fatal("session with blocking non-standalone todo must never be eligible")
	}
	if got := inboxautoagent.AutoAgentStoppedChainKey("self_replied"); got != "assistant-inbox_chain.auto_agent_stopped_replied" {
		t.Fatalf("chain key for self_replied = %q", got)
	}
	if got := inboxautoagent.AutoAgentStoppedChainKey("user"); got != "assistant-inbox_chain.auto_agent_stopped_closed" {
		t.Fatalf("chain key for user = %q", got)
	}
	if got := inboxautoagent.HardBrakeSettleTrigger("user"); got != "archived" {
		t.Fatalf("settle trigger for user = %q, want archived", got)
	}
}
