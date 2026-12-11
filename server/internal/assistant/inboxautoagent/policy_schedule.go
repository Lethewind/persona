package inboxautoagent

import (
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

const (
	// PolicyAutoAgentAuto forces auto-start for a matching chat/sender/repository even when global auto-start is off
	// or limited to off-hours (still subject to TwinNever, inbox_visibility, reply_policy, and anti-loop guards).
	PolicyAutoAgentAuto = "auto"
	// PolicyAutoAgentManual disables auto-start for a matching chat/sender/repository so only a proposal card is shown.
	PolicyAutoAgentManual = "manual"

	// PauseWorkHours indicates auto-start was skipped/paused because global off-hours-only is enabled during work hours.
	PauseWorkHours = "work_hours"
	// PauseManualPolicy indicates auto-start was skipped/paused because a per-chat/sender/repo rule sets auto_agent="manual".
	PauseManualPolicy = "manual"

	// WorkdayStartHour and WorkdayEndHour define the standard local workday window [09:00, 19:00) Mon–Fri.
	WorkdayStartHour = 9
	WorkdayEndHour   = 19
)

// ValidPolicyTier reports whether tier is a valid InboxPolicy.Tier value.
func ValidPolicyTier(t string) bool {
	return t == "" || t == "action" || t == "fyi" || t == "noise"
}

// ValidPolicyTwin reports whether twin is a valid InboxPolicy.Twin value.
func ValidPolicyTwin(t string) bool {
	return t == "" || t == "first" || t == "never"
}

// ValidPolicyAutoAgent reports whether v is a valid InboxPolicy.AutoAgent value.
func ValidPolicyAutoAgent(v string) bool {
	return v == "" || v == PolicyAutoAgentAuto || v == PolicyAutoAgentManual
}

// ValidatePolicyFields returns the i18n error key for the first invalid policy field, or "" when all are valid.
func ValidatePolicyFields(tier, twin, autoAgent string) string {
	switch {
	case !ValidPolicyTier(tier):
		return "inbox-errors.policy_tier"
	case !ValidPolicyTwin(twin):
		return "inbox-errors.policy_twin"
	case !ValidPolicyAutoAgent(autoAgent):
		return "inbox-errors.policy_auto_agent"
	default:
		return ""
	}
}

// ApplyTwinChanged copies committed InboxTwinChanged settings into cfg in place.
func ApplyTwinChanged(cfg *assistantwire.InboxAgentConfig, change assistantwire.InboxTwinChanged) {
	if cfg == nil {
		return
	}
	cfg.Enabled = change.Enabled
	cfg.AutoStartAgent = change.AutoStartAgent
	if change.AutoStartDelaySeconds != nil {
		sec := *change.AutoStartDelaySeconds
		cfg.AutoStartDelaySeconds = &sec
		if change.AutoStartDelayMinutes != nil {
			m := *change.AutoStartDelayMinutes
			cfg.AutoStartDelayMinutes = &m
		} else {
			m := sec / 60
			cfg.AutoStartDelayMinutes = &m
		}
	} else if change.AutoStartDelayMinutes != nil {
		m := *change.AutoStartDelayMinutes
		cfg.AutoStartDelayMinutes = &m
		sec := m * 60
		cfg.AutoStartDelaySeconds = &sec
	}
	cfg.AutoStartOffHoursOnly = change.AutoStartOffHoursOnly
	if change.AutoStartOffHoursDelayMinutes != nil {
		d := *change.AutoStartOffHoursDelayMinutes
		cfg.AutoStartOffHoursDelayMinutes = &d
	} else {
		cfg.AutoStartOffHoursDelayMinutes = nil
	}
	if change.Concurrency > 0 {
		cfg.Concurrency = change.Concurrency
	}
	if change.GroupDebounceSeconds != nil {
		cfg.GroupDebounceSeconds = *change.GroupDebounceSeconds
	}
	if change.DMDebounceSeconds != nil {
		cfg.DMDebounceSeconds = *change.DMDebounceSeconds
	}
	if change.ActiveChatCooldownSeconds != nil {
		d := *change.ActiveChatCooldownSeconds
		cfg.ActiveChatCooldownSeconds = &d
	}
	if change.SessionReuseWindowMinutes != nil {
		m := *change.SessionReuseWindowMinutes
		cfg.SessionReuseWindowMinutes = &m
	}
}

// SelectPolicy picks the most specific matching policy according to tagRank (e.g. sender > chat > repo).
func SelectPolicy[P any, O any](
	policies []P,
	options []O,
	tagRank []string,
	itemSource string,
	policyFields func(*P) (source, tag, value string),
	optionFields func(O) (tag, value string),
) *P {
	if len(policies) == 0 || len(options) == 0 {
		return nil
	}
	var best *P
	rank := len(tagRank)
	for _, o := range options {
		oTag, oVal := optionFields(o)
		r := slices.Index(tagRank, oTag)
		if r < 0 || r >= rank {
			continue
		}
		for i := range policies {
			p := &policies[i]
			pSource, pTag, pVal := policyFields(p)
			if pSource == itemSource && pTag == oTag && pVal == oVal {
				best, rank = p, r
				break
			}
		}
	}
	return best
}

// IsWorkHours reports whether t falls within standard workday hours (Mon–Fri 09:00–19:00) in loc, the user's time zone
// (callers pass the assistant's location). Without one it reads UTC, the hub's zone, never the machine's.
func IsWorkHours(t time.Time, loc *time.Location) bool {
	if loc == nil {
		loc = time.UTC
	}
	lt := t.In(loc)
	if wd := lt.Weekday(); wd == time.Saturday || wd == time.Sunday {
		return false
	}
	mins := lt.Hour()*60 + lt.Minute()
	return mins >= WorkdayStartHour*60 && mins < WorkdayEndHour*60
}

// IsOffHours reports whether t falls outside standard workday hours in loc (weekday evenings/nights and weekends).
func IsOffHours(t time.Time, loc *time.Location) bool {
	return !IsWorkHours(t, loc)
}

// EffectiveDelayAt returns the wait duration at now in loc, applying AutoStartOffHoursDelayMinutes during off-hours when set.
func EffectiveDelayAt(cfg assistantwire.InboxAgentConfig, now time.Time, loc *time.Location) time.Duration {
	if IsOffHours(now, loc) {
		if offDelay := cfg.EffectiveAutoStartOffHoursDelayMinutes(); offDelay != nil {
			return time.Duration(*offDelay) * time.Minute
		}
	}
	return EffectiveDelay(cfg)
}

// AllowsAutoStartAt decides whether an eligible kind="agent" suggestion may auto-start at now in loc under cfg and
// per-item policyAutoAgent ("" follows global, "auto" always allows while twin is enabled, "manual" never allows).
// When disallowed due to an active restriction, pauseReason returns PauseWorkHours or PauseManualPolicy for card UI copy.
func AllowsAutoStartAt(cfg assistantwire.InboxAgentConfig, policyAutoAgent string, now time.Time, loc *time.Location) (allowed bool, pauseReason string) {
	if !cfg.Enabled {
		return false, ""
	}
	switch policyAutoAgent {
	case PolicyAutoAgentManual:
		if cfg.AutoStartAgent {
			return false, PauseManualPolicy
		}
		return false, ""
	case PolicyAutoAgentAuto:
		return true, ""
	default:
		if !cfg.AutoStartAgent {
			return false, ""
		}
		if cfg.AutoStartOffHoursOnly && IsWorkHours(now, loc) {
			return false, PauseWorkHours
		}
		return true, ""
	}
}

// PlanSchedule computes the persisted auto_start_at deadline (or pause reason) for a newly submitted suggestion.
// Safety boundaries (TwinNever, inbox_visibility, reply_policy) must also be enforced by callers.
func PlanSchedule(
	cfg assistantwire.InboxAgentConfig,
	policyAutoAgent string,
	kind string,
	handback, fromHandoff, itemOpen bool,
	itemLast, lastAutoStartOf string,
	now time.Time,
	loc *time.Location,
) (autoStartAt *time.Time, pauseReason string) {
	if !cfg.Enabled || !itemOpen || handback || fromHandoff || kind != "agent" {
		return nil, ""
	}
	if itemLast != "" && itemLast == lastAutoStartOf {
		return nil, ""
	}
	allowed, pause := AllowsAutoStartAt(cfg, policyAutoAgent, now, loc)
	if !allowed {
		return nil, pause
	}
	at := now.UTC().Add(EffectiveDelayAt(cfg, now, loc))
	return &at, ""
}

// PromptAutoStartDelay returns the effective auto-start flag and wait duration (whole minutes and total seconds)
// shown to the AI twin for a specific item.
func PromptAutoStartDelay(cfg assistantwire.InboxAgentConfig, policyAutoAgent string, now time.Time, loc *time.Location) (bool, int, int) {
	allowed, _ := AllowsAutoStartAt(cfg, policyAutoAgent, now, loc)
	sec := int(EffectiveDelayAt(cfg, now, loc) / time.Second)
	return allowed, sec / 60, sec
}

// PromptAutoStart returns the effective auto-start flag and wait minutes shown to the AI twin for a specific item.
func PromptAutoStart(cfg assistantwire.InboxAgentConfig, policyAutoAgent string, now time.Time, loc *time.Location) (bool, int) {
	allowed, mins, _ := PromptAutoStartDelay(cfg, policyAutoAgent, now, loc)
	return allowed, mins
}
