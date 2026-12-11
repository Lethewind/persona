package inboxautoagent

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestPolicyValidationAndSelection(t *testing.T) {
	if !ValidPolicyAutoAgent("") || !ValidPolicyAutoAgent(PolicyAutoAgentAuto) || !ValidPolicyAutoAgent(PolicyAutoAgentManual) {
		t.Fatal("valid auto_agent values rejected")
	}
	if ValidPolicyAutoAgent("always") || ValidPolicyAutoAgent("never") {
		t.Fatal("invalid auto_agent values accepted")
	}
	if key := ValidatePolicyFields("action", "first", "auto"); key != "" {
		t.Fatalf("valid fields returned error key %q", key)
	}
	if key := ValidatePolicyFields("action", "first", "bogus"); key != "inbox-errors.policy_auto_agent" {
		t.Fatalf("invalid auto_agent key = %q", key)
	}

	type pol struct{ source, tag, value, auto string }
	type opt struct{ tag, value string }
	rank := []string{"sender", "chat", "repo"}
	policies := []pol{
		{source: "lark", tag: "repo", value: "org/r", auto: "manual"},
		{source: "lark", tag: "chat", value: "c1", auto: "auto"},
		{source: "mail", tag: "sender", value: "u1", auto: "manual"},
	}
	opts := []opt{{tag: "chat", value: "c1"}, {tag: "sender", value: "u1"}}
	got := SelectPolicy(policies, opts, rank, "lark",
		func(p *pol) (string, string, string) { return p.source, p.tag, p.value },
		func(o opt) (string, string) { return o.tag, o.value })
	if got == nil || got.tag != "chat" || got.auto != "auto" {
		t.Fatalf("chat policy = %+v, want chat/auto", got)
	}
	// Adding a same-source sender policy overrides chat policy.
	policies = append(policies, pol{source: "lark", tag: "sender", value: "u1", auto: "manual"})
	got = SelectPolicy(policies, opts, rank, "lark",
		func(p *pol) (string, string, string) { return p.source, p.tag, p.value },
		func(o opt) (string, string) { return o.tag, o.value })
	if got == nil || got.tag != "sender" || got.auto != "manual" {
		t.Fatalf("sender policy = %+v, want sender/manual", got)
	}
}

func TestWorkHoursAndOffHoursDelay(t *testing.T) {
	shanghai, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		ts   time.Time
		loc  *time.Location
		work bool
	}{
		{"Mon 08:59 off-hours", time.Date(2026, 12, 7, 8, 59, 0, 0, shanghai), shanghai, false},
		{"Mon 09:00 work-hours", time.Date(2026, 12, 7, 9, 0, 0, 0, shanghai), shanghai, true},
		{"Wed 14:30 work-hours", time.Date(2026, 12, 9, 14, 30, 0, 0, shanghai), shanghai, true},
		{"Fri 18:59 work-hours", time.Date(2026, 12, 11, 18, 59, 0, 0, shanghai), shanghai, true},
		{"Fri 19:00 off-hours", time.Date(2026, 12, 11, 19, 0, 0, 0, shanghai), shanghai, false},
		{"Sat 11:00 off-hours", time.Date(2026, 12, 12, 11, 0, 0, 0, shanghai), shanghai, false},
		{"Sun 15:00 off-hours", time.Date(2026, 12, 13, 15, 0, 0, 0, shanghai), shanghai, false},
		// Same instant: Thu 03:00 UTC is Thu 11:00 in Shanghai (work) and Wed 22:00 in New York (off-hours).
		{"Same UTC instant Shanghai work", time.Date(2026, 12, 10, 3, 0, 0, 0, time.UTC), shanghai, true},
		{"Same UTC instant NY off-hours", time.Date(2026, 12, 10, 3, 0, 0, 0, time.UTC), ny, false},
	}
	for _, tc := range cases {
		if got := IsWorkHours(tc.ts, tc.loc); got != tc.work {
			t.Errorf("%s: IsWorkHours = %v, want %v", tc.name, got, tc.work)
		}
		if got := IsOffHours(tc.ts, tc.loc); got == tc.work {
			t.Errorf("%s: IsOffHours = %v, want %v", tc.name, got, !tc.work)
		}
	}

	cfg := assistantwire.InboxAgentConfig{
		Enabled:                       true,
		AutoStartAgent:                true,
		AutoStartDelayMinutes:         intPtr(10),
		AutoStartOffHoursDelayMinutes: intPtr(1),
	}
	workInstant := time.Date(2026, 12, 10, 14, 0, 0, 0, shanghai)
	offInstant := time.Date(2026, 12, 10, 21, 0, 0, 0, shanghai)
	if got := EffectiveDelayAt(cfg, workInstant, shanghai); got != 10*time.Minute {
		t.Fatalf("work delay = %v, want 10m", got)
	}
	if got := EffectiveDelayAt(cfg, offInstant, shanghai); got != 1*time.Minute {
		t.Fatalf("off-hours delay = %v, want 1m", got)
	}
	cfg.AutoStartOffHoursDelayMinutes = intPtr(0)
	if got := EffectiveDelayAt(cfg, offInstant, shanghai); got != 0 {
		t.Fatalf("off-hours zero delay = %v, want 0", got)
	}
	cfg.AutoStartOffHoursDelayMinutes = nil
	if got := EffectiveDelayAt(cfg, offInstant, shanghai); got != 10*time.Minute {
		t.Fatalf("off-hours fallback delay = %v, want 10m", got)
	}
}

func TestAllowsAutoStartAtAndPlanScheduleMatrix(t *testing.T) {
	shanghai, _ := time.LoadLocation("Asia/Shanghai")
	workTime := time.Date(2026, 12, 10, 14, 0, 0, 0, shanghai)
	offTime := time.Date(2026, 12, 10, 21, 0, 0, 0, shanghai)

	// 1. Twin disabled -> never allowed even with policy="auto".
	offTwin := assistantwire.InboxAgentConfig{Enabled: false, AutoStartAgent: true}
	if ok, pause := AllowsAutoStartAt(offTwin, PolicyAutoAgentAuto, offTime, shanghai); ok || pause != "" {
		t.Fatalf("twin disabled allowed=%v pause=%q", ok, pause)
	}

	// 2. Global auto-start off, policy="auto" -> allowed!
	globalOff := assistantwire.InboxAgentConfig{Enabled: true, AutoStartAgent: false, AutoStartDelayMinutes: intPtr(3)}
	if at, pause := PlanSchedule(globalOff, PolicyAutoAgentAuto, "agent", false, false, true, "m1", "", workTime, shanghai); at == nil || !at.Equal(workTime.UTC().Add(3*time.Minute)) || pause != "" {
		t.Fatalf("globalOff + policy=auto -> at=%v pause=%q", at, pause)
	}
	if at, pause := PlanSchedule(globalOff, "", "agent", false, false, true, "m1", "", workTime, shanghai); at != nil || pause != "" {
		t.Fatalf("globalOff + follow -> at=%v pause=%q", at, pause)
	}

	// 3. Global auto-start on, policy="manual" -> paused with PauseManualPolicy.
	globalOn := assistantwire.InboxAgentConfig{Enabled: true, AutoStartAgent: true, AutoStartDelayMinutes: intPtr(5)}
	if at, pause := PlanSchedule(globalOn, PolicyAutoAgentManual, "agent", false, false, true, "m1", "", offTime, shanghai); at != nil || pause != PauseManualPolicy {
		t.Fatalf("globalOn + policy=manual -> at=%v pause=%q", at, pause)
	}

	// 4. Off-hours only during work hours -> paused with PauseWorkHours; during off-hours -> schedules with off-hours delay.
	offOnly := assistantwire.InboxAgentConfig{
		Enabled:                       true,
		AutoStartAgent:                true,
		AutoStartDelayMinutes:         intPtr(10),
		AutoStartOffHoursOnly:         true,
		AutoStartOffHoursDelayMinutes: intPtr(1),
	}
	if at, pause := PlanSchedule(offOnly, "", "agent", false, false, true, "m1", "", workTime, shanghai); at != nil || pause != PauseWorkHours {
		t.Fatalf("offOnly work hours -> at=%v pause=%q, want nil/work_hours", at, pause)
	}
	if at, pause := PlanSchedule(offOnly, "", "agent", false, false, true, "m1", "", offTime, shanghai); at == nil || !at.Equal(offTime.UTC().Add(time.Minute)) || pause != "" {
		t.Fatalf("offOnly off hours -> at=%v pause=%q, want +1m", at, pause)
	}
	// Per-chat policy="auto" overrides off-hours-only during work hours.
	if at, pause := PlanSchedule(offOnly, PolicyAutoAgentAuto, "agent", false, false, true, "m1", "", workTime, shanghai); at == nil || !at.Equal(workTime.UTC().Add(10*time.Minute)) || pause != "" {
		t.Fatalf("offOnly + policy=auto during work hours -> at=%v pause=%q, want +10m", at, pause)
	}
	// Anti-loop still blocks policy="auto" on same itemLast.
	if at, pause := PlanSchedule(offOnly, PolicyAutoAgentAuto, "agent", false, false, true, "m1", "m1", workTime, shanghai); at != nil || pause != "" {
		t.Fatalf("anti-loop bypassed: at=%v pause=%q", at, pause)
	}
}
