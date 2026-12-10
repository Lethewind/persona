package inboxautoagent

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func intPtr(v int) *int { return &v }

type testCandidate struct {
	id  string
	at  time.Time
	ver int
}

func TestEffectiveDelayAndScheduleAt(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	// Unset delay defaults to 5 minutes.
	cfg := assistantwire.InboxAgentConfig{Enabled: true, AutoStartAgent: true}
	if got := EffectiveDelay(cfg); got != 5*time.Minute {
		t.Fatalf("default delay = %v, want 5m", got)
	}
	if at := ScheduleAt(cfg, now); at == nil || !at.Equal(now.Add(5*time.Minute)) {
		t.Fatalf("ScheduleAt(default) = %v, want +5m", at)
	}

	// Explicit 0 starts immediately (AutoStartAt == now).
	cfg.AutoStartDelayMinutes = intPtr(0)
	if got := EffectiveDelay(cfg); got != 0 {
		t.Fatalf("zero delay = %v, want 0", got)
	}
	if at := ScheduleAt(cfg, now); at == nil || !at.Equal(now) {
		t.Fatalf("ScheduleAt(0) = %v, want %v", at, now)
	}

	// Clamping out-of-range config values.
	cfg.AutoStartDelayMinutes = intPtr(-3)
	if got := EffectiveDelay(cfg); got != 0 {
		t.Fatalf("negative delay = %v, want 0", got)
	}
	cfg.AutoStartDelayMinutes = intPtr(120)
	if got := EffectiveDelay(cfg); got != 60*time.Minute {
		t.Fatalf("oversized delay = %v, want 60m", got)
	}

	// Disabled twin or disabled auto-start returns nil.
	if at := ScheduleAt(assistantwire.InboxAgentConfig{Enabled: false, AutoStartAgent: true}, now); at != nil {
		t.Fatalf("ScheduleAt(twin off) = %v, want nil", at)
	}
	if at := ScheduleAt(assistantwire.InboxAgentConfig{Enabled: true, AutoStartAgent: false}, now); at != nil {
		t.Fatalf("ScheduleAt(auto off) = %v, want nil", at)
	}
}

func TestShouldSchedule(t *testing.T) {
	on := assistantwire.InboxAgentConfig{Enabled: true, AutoStartAgent: true}
	if !ShouldSchedule(on, "agent", false, false, true, "m2", "m1") {
		t.Fatal("expected eligible agent suggestion to schedule")
	}
	if !ShouldSchedule(on, "agent", false, false, true, "", "") {
		t.Fatal("expected item with empty Last to schedule")
	}
	// Anti-loop: already auto-started for this exact itemLast.
	if ShouldSchedule(on, "agent", false, false, true, "m2", "m2") {
		t.Fatal("must not re-auto-start for the same itemLast")
	}
	// Disallowed shapes.
	if ShouldSchedule(on, "reply", false, false, true, "m2", "") {
		t.Fatal("reply must not schedule auto-start")
	}
	if ShouldSchedule(on, "agent", true, false, true, "m2", "") {
		t.Fatal("handback must not schedule auto-start")
	}
	if ShouldSchedule(on, "agent", false, true, true, "m2", "") {
		t.Fatal("handoff-origin suggestion must not schedule auto-start")
	}
	if ShouldSchedule(on, "agent", false, false, false, "m2", "") {
		t.Fatal("closed item must not schedule auto-start")
	}
	if ShouldSchedule(assistantwire.InboxAgentConfig{Enabled: true, AutoStartAgent: false}, "agent", false, false, true, "m2", "") {
		t.Fatal("disabled auto-start must not schedule")
	}
}

func TestDueCandidatesOrderAndConcurrencyCap(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 10, 0, 0, time.UTC)
	cands := []testCandidate{
		{id: "b", ver: 1, at: now.Add(-1 * time.Minute)},
		{id: "future", ver: 1, at: now.Add(2 * time.Minute)},
		{id: "a", ver: 1, at: now.Add(-1 * time.Minute)},
		{id: "earliest", ver: 1, at: now.Add(-3 * time.Minute)},
		{id: "zero"},
	}
	getAt := func(c testCandidate) time.Time { return c.at }
	getID := func(c testCandidate) string { return c.id }

	// Concurrency 3, 0 running, maxPerSweep 2 -> earliest, a.
	got := DueCandidates(cands, getAt, getID, now, 0, 3, MaxPerSweep)
	if len(got) != 2 || got[0].id != "earliest" || got[1].id != "a" {
		t.Fatalf("DueCandidates(0, 3, 2) = %+v, want [earliest, a]", got)
	}

	// Concurrency 2, 1 running -> only 1 slot available -> earliest.
	got = DueCandidates(cands, getAt, getID, now, 1, 2, MaxPerSweep)
	if len(got) != 1 || got[0].id != "earliest" {
		t.Fatalf("DueCandidates(1, 2, 2) = %+v, want [earliest]", got)
	}

	// Concurrency exhausted -> nil.
	if got := DueCandidates(cands, getAt, getID, now, 2, 2, MaxPerSweep); len(got) != 0 {
		t.Fatalf("DueCandidates(2, 2, 2) = %+v, want empty", got)
	}
}

func TestWrapAndStripPromptGuardrail(t *testing.T) {
	raw := "Inspect the weekly metrics query and prepare a summary table."
	wrapped := WrapPrompt(raw)
	if !strings.HasPrefix(wrapped, guardrailStart) {
		t.Fatalf("wrapped prompt missing guardrail prefix: %q", wrapped)
	}
	for _, want := range []string{"NEVER send messages", "NEVER deploy", "NEVER delete user data", raw} {
		if !strings.Contains(wrapped, want) {
			t.Fatalf("wrapped prompt missing %q: %q", want, wrapped)
		}
	}
	// Idempotent wrapping.
	if again := WrapPrompt(wrapped); again != wrapped {
		t.Fatalf("WrapPrompt not idempotent:\n%s\nvs\n%s", again, wrapped)
	}
	// Stripping restores the original prompt cleanly.
	if stripped := StripPromptGuardrail(wrapped); stripped != raw {
		t.Fatalf("StripPromptGuardrail = %q, want %q", stripped, raw)
	}
	if unchanged := StripPromptGuardrail(raw); unchanged != raw {
		t.Fatalf("StripPromptGuardrail altered plain prompt: %q", unchanged)
	}
}

func TestNotificationsInAllLanguages(t *testing.T) {
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		ready := BuildReadyNotification(lang, "item-1", "Weekly metrics request", "Draft reply with updated numbers", "", "box-1", "sess-1", 4)
		if ready.ID != "inbox-auto-agent-ready-item-1-4" || ready.Kind != assistantwire.NotifyPush || ready.GateClass != assistantwire.PushGateDecision {
			t.Fatalf("lang=%s ready meta mismatch: %+v", lang, ready)
		}
		if ready.DeviceID != "box-1" || ready.SessionID != "sess-1" {
			t.Fatalf("lang=%s ready routing mismatch: %+v", lang, ready)
		}
		if ready.Title == "" || !strings.Contains(ready.Body, "Weekly metrics request") || !strings.Contains(ready.Body, "/inbox/item-1") {
			t.Fatalf("lang=%s ready content mismatch: %+v", lang, ready)
		}

		failed := BuildFailedNotification(lang, "item-1", "Weekly metrics request", "Timed out", "box-1", "sess-1", 2)
		if failed.ID != "inbox-auto-agent-failed-item-1-2" || failed.Kind != assistantwire.NotifyPush || failed.GateClass != assistantwire.PushGateDecision {
			t.Fatalf("lang=%s failed meta mismatch: %+v", lang, failed)
		}
		if failed.Title == "" || !strings.Contains(failed.Body, "Timed out") || !strings.Contains(failed.Body, "/inbox/item-1") {
			t.Fatalf("lang=%s failed content mismatch: %+v", lang, failed)
		}
	}
}

func TestMatchesStoppedAgentAndShouldNotify(t *testing.T) {
	if !MatchesStoppedAgent("m1", "s-sub", "m1", "s-sub", false) {
		t.Fatal("exact machine+session must match")
	}
	if MatchesStoppedAgent("m1", "s-sub", "m1", "s-other", true) {
		t.Fatal("different session must not match when tracked session is recorded")
	}
	if !MatchesStoppedAgent("", "", "m1", "s-sub", true) {
		t.Fatal("unrecorded session falls back to current")
	}

	if !ShouldNotifyOnSuggestion("reply", "", false) || !ShouldNotifyOnSuggestion("conclusion", "fyi", false) || !ShouldNotifyOnSuggestion("todo", "", false) {
		t.Fatal("reviewable suggestions must notify")
	}
	if ShouldNotifyOnSuggestion("conclusion", "done", false) {
		t.Fatal("auto-filed conclusion(done) must not notify as reviewable")
	}
	if ShouldNotifyOnSuggestion("", "", false) {
		t.Fatal("empty kind must not notify")
	}
}
