// Package inboxautoagent holds the scheduling, concurrency throttling, safety guardrail wrapping,
// and owner push notification helpers for optional Inbox AI twin auto-started Agents.
//
//persona:layer library
package inboxautoagent

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

const (
	// MaxPerSweep caps how many due kind="agent" suggestions one sweep launches in a single pass.
	MaxPerSweep = 2

	guardrailStart = "[Auto-started Inbox Agent Guardrails]"
	guardrailEnd   = "[End Guardrails]"

	guardrailBody = guardrailStart + "\n" +
		"This Agent was started automatically from an Inbox suggestion without prior manual confirmation.\n" +
		"- Limit your work strictly to read-only investigation, analysis, local files/artifacts, and draft preparation.\n" +
		"- NEVER send messages, emails, comments, or notifications to external chats, groups, or recipients.\n" +
		"- NEVER deploy, modify production systems, approve requests, or perform irreversible external actions.\n" +
		"- NEVER delete user data.\n" +
		"- Summarize your findings, local outputs, and recommended reply clearly when done so the owner can review and decide.\n" +
		guardrailEnd
)

// EffectiveDelay returns the configured wait window as a Duration, preferring AutoStartDelaySeconds when set
// and preserving explicit 0 (immediate) while defaulting unset pointers to DefaultInboxAutoStartDelaySeconds.
func EffectiveDelay(cfg assistantwire.InboxAgentConfig) time.Duration {
	return time.Duration(cfg.EffectiveAutoStartDelaySeconds()) * time.Second
}

// AutoAgentConcurrency returns the maximum number of auto-started Inbox Agents allowed to run
// concurrently under cfg.
func AutoAgentConcurrency(cfg assistantwire.InboxAgentConfig) int {
	return cfg.EffectiveConcurrency()
}

// ShouldSchedule reports whether a newly submitted Inbox suggestion is eligible to receive an
// auto_start_at deadline. At most one auto-start runs per itemLast to prevent runaway agent loops.
func ShouldSchedule(cfg assistantwire.InboxAgentConfig, kind string, handback, fromHandoff, itemOpen bool, itemLast, lastAutoStartOf string) bool {
	if !cfg.Enabled || !cfg.AutoStartAgent || !itemOpen || handback || fromHandoff || kind != "agent" {
		return false
	}
	if itemLast != "" && itemLast == lastAutoStartOf {
		return false
	}
	return true
}

// ScheduleAt computes the persisted UTC auto_start_at timestamp for an eligible suggestion,
// or nil when auto-start is disabled.
func ScheduleAt(cfg assistantwire.InboxAgentConfig, now time.Time) *time.Time {
	if !cfg.Enabled || !cfg.AutoStartAgent {
		return nil
	}
	at := now.UTC().Add(EffectiveDelay(cfg))
	return &at
}

// DueCandidates filters items whose scheduled timestamp is due at or before now, sorts them
// deterministically by (at, id), and caps the batch by available concurrency and maxPerSweep.
func DueCandidates[T any](items []T, at func(T) time.Time, id func(T) string, now time.Time, runningAgents, maxConcurrent, maxPerSweep int) []T {
	avail := max(maxConcurrent, 1) - max(runningAgents, 0)
	if avail <= 0 {
		return nil
	}
	limit := avail
	if maxPerSweep > 0 && maxPerSweep < limit {
		limit = maxPerSweep
	}
	now = now.UTC()
	due := make([]T, 0, len(items))
	for _, it := range items {
		ts := at(it)
		if id(it) == "" || ts.IsZero() || ts.After(now) {
			continue
		}
		due = append(due, it)
	}
	if len(due) == 0 {
		return nil
	}
	slices.SortFunc(due, func(a, b T) int {
		if d := at(a).Compare(at(b)); d != 0 {
			return d
		}
		return cmp.Compare(id(a), id(b))
	})
	if len(due) > limit {
		due = due[:limit]
	}
	return due
}

// WrapPrompt prepends the auto-started Inbox Agent safety guardrails to prompt. Idempotent.
func WrapPrompt(prompt string) string {
	trimmed := strings.TrimSpace(prompt)
	if strings.HasPrefix(trimmed, guardrailStart) {
		return trimmed
	}
	if trimmed == "" {
		return guardrailBody
	}
	return guardrailBody + "\n\n" + trimmed
}

// StripPromptGuardrail removes the prepended auto-start guardrail block so chain labels and titles
// display the task instruction itself.
func StripPromptGuardrail(prompt string) string {
	trimmed := strings.TrimSpace(prompt)
	if !strings.HasPrefix(trimmed, guardrailStart) {
		return prompt
	}
	if _, after, ok := strings.Cut(trimmed, guardrailEnd); ok {
		return strings.TrimSpace(after)
	}
	return prompt
}

// MatchesStoppedAgent reports whether a stopped Agent session corresponds to a tracked auto-started Agent.
func MatchesStoppedAgent(trackedMachine, trackedSession, stoppedMachine, stoppedSession string, current bool) bool {
	if trackedSession != "" {
		return trackedSession == stoppedSession && (trackedMachine == "" || stoppedMachine == "" || trackedMachine == stoppedMachine)
	}
	return current
}

// ShouldNotifyOnSuggestion reports whether a newly saved suggestion warrants an owner review push
// after an auto-started Agent finished (every reviewable suggestion that remains open for the user).
func ShouldNotifyOnSuggestion(kind, outcome string, handback bool) bool {
	if kind == "" {
		return false
	}
	if kind == "conclusion" && outcome == "done" && !handback {
		return false
	}
	return true
}

// ReadyNotificationID returns the deterministic deduplication ID for a completion review push.
func ReadyNotificationID(itemID string, version int) string {
	return fmt.Sprintf("inbox-auto-agent-ready-%s-%d", itemID, version)
}

// FailedNotificationID returns the deterministic deduplication ID for an auto-start failure push.
func FailedNotificationID(itemID string, triggerVersion int) string {
	return fmt.Sprintf("inbox-auto-agent-failed-%s-%d", itemID, triggerVersion)
}

// BuildReadyNotification constructs the localized decision-gated push notification when an
// auto-started Agent has finished and the AI twin produced a reviewable suggestion.
func BuildReadyNotification(lang i18n.Lang, itemID, itemTitle, suggestionText, suggestionNote, machineID, sessionID string, version int) assistantwire.Notification {
	title := clipLine(itemTitle, 60)
	if title == "" {
		title = itemID
	}
	summary := clipLine(suggestionText, 140)
	if summary == "" {
		summary = clipLine(suggestionNote, 140)
	}
	if summary == "" {
		summary = i18n.T(lang, "assistant-inbox_agent.auto_agent_ready_fallback_summary")
	}
	path := "/inbox/" + itemID
	return assistantwire.Notification{
		ID:        ReadyNotificationID(itemID, version),
		Kind:      assistantwire.NotifyPush,
		Title:     i18n.T(lang, "assistant-inbox_agent.auto_agent_ready_title"),
		Body:      i18n.T(lang, "assistant-inbox_agent.auto_agent_ready_body", i18n.Args{"title": title, "summary": summary, "path": path}),
		DeviceID:  machineID,
		SessionID: sessionID,
		GateClass: assistantwire.PushGateDecision,
	}
}

// BuildFailedNotification constructs the localized decision-gated push notification when an
// auto-started Agent failed to start, failed during execution, or timed out.
func BuildFailedNotification(lang i18n.Lang, itemID, itemTitle, reason, machineID, sessionID string, triggerVersion int) assistantwire.Notification {
	title := clipLine(itemTitle, 60)
	if title == "" {
		title = itemID
	}
	cleanReason := clipLine(reason, 140)
	if cleanReason == "" {
		cleanReason = i18n.T(lang, "assistant-inbox_agent.auto_agent_failed_fallback_reason")
	}
	path := "/inbox/" + itemID
	return assistantwire.Notification{
		ID:        FailedNotificationID(itemID, triggerVersion),
		Kind:      assistantwire.NotifyPush,
		Title:     i18n.T(lang, "assistant-inbox_agent.auto_agent_failed_title"),
		Body:      i18n.T(lang, "assistant-inbox_agent.auto_agent_failed_body", i18n.Args{"title": title, "reason": cleanReason, "path": path}),
		DeviceID:  machineID,
		SessionID: sessionID,
		GateClass: assistantwire.PushGateDecision,
	}
}

func clipLine(s string, maxRunes int) string {
	s = strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	r := []rune(s)
	return strings.TrimSpace(string(r[:maxRunes])) + "…"
}
