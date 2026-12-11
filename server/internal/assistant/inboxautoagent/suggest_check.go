package inboxautoagent

import (
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
)

// ValidateSuggestionFields trims and validates an inbox_suggest payload's pure field constraints.
// reportedText should already be single-line trimmed/clipped by the caller.
func ValidateSuggestionFields(
	kind, text, outcome, machine, session, item, due, recap string,
	handback, hasFollow, hasReported, hasTaskLink bool,
	reportedText, reportedBy string,
	changesCount, mentionsCount int,
	validateTaskLink func() error,
	findPlaceholder func(string) string,
	checkDue func(string) error,
) (outKind, outText, outOutcome, outMachine, outSession, outDue, outRepBy, errMsg string) {
	outKind = strings.TrimSpace(kind)
	outText = strings.TrimSpace(text)
	outOutcome = strings.TrimSpace(outcome)
	outMachine = strings.TrimSpace(machine)
	outSession = strings.TrimSpace(session)
	outDue = strings.TrimSpace(due)
	outRepBy = reportedBy

	if outKind != "" && hasFollow {
		return outKind, outText, outOutcome, outMachine, outSession, outDue, outRepBy,
			"give either kind (reply, agent, handoff, conclusion or todo) or follow, not both: follow says this turn only waits on the other side"
	}
	if hasReported {
		outRepBy = strings.TrimSpace(reportedBy)
		if reportedText == "" {
			return outKind, outText, outOutcome, outMachine, outSession, outDue, outRepBy,
				"reported.text is required: say one thing that was actually done"
		}
		switch outRepBy {
		case "":
			outRepBy = "assistant"
		case "agent", "assistant":
		default:
			return outKind, outText, outOutcome, outMachine, outSession, outDue, outRepBy,
				fmt.Sprintf("reported.by %q: one of agent, assistant", outRepBy)
		}
	}
	if hasTaskLink && validateTaskLink != nil {
		if err := validateTaskLink(); err != nil {
			return outKind, outText, outOutcome, outMachine, outSession, outDue, outRepBy, err.Error()
		}
	}
	switch outKind {
	case "":
		if strings.TrimSpace(recap) == "" && !hasReported && !hasTaskLink && !hasFollow {
			return outKind, outText, outOutcome, outMachine, outSession, outDue, outRepBy,
				"give kind (reply, agent, handoff, conclusion or todo) with text, at least recap, a reported step, follow, or task_link"
		}
		if outSession != "" {
			return outKind, outText, outOutcome, outMachine, outSession, outDue, outRepBy,
				"session goes with kind handoff only"
		}
		return outKind, outText, outOutcome, outMachine, outSession, outDue, outRepBy, ""
	case "reply", "agent", "handoff", "conclusion", "todo":
	default:
		return outKind, outText, outOutcome, outMachine, outSession, outDue, outRepBy,
			fmt.Sprintf("kind %q: one of reply, agent, handoff, conclusion, todo", outKind)
	}
	if outText == "" {
		return outKind, outText, outOutcome, outMachine, outSession, outDue, outRepBy, "text is required"
	}
	if outKind == "reply" && !handback && findPlaceholder != nil {
		if p := findPlaceholder(outText); p != "" {
			return outKind, outText, outOutcome, outMachine, outSession, outDue, outRepBy,
				fmt.Sprintf("the reply leaves %s to fill in, and it goes out as it is: leave out what you could not find (say so in note) and submit again", p)
		}
	}
	if outKind == "handoff" {
		if strings.TrimSpace(item) != "" {
			return outKind, outText, outOutcome, outMachine, outSession, outDue, outRepBy,
				"a handoff is suggested by the conversation that processes the item, not one it was handed to"
		}
		if outMachine == "" || outSession == "" {
			return outKind, outText, outOutcome, outMachine, outSession, outDue, outRepBy,
				"handoff requires both machine and session: choose an eligible conversation listed in the prompt, or fall back to reply/agent"
		}
	} else if outSession != "" {
		return outKind, outText, outOutcome, outMachine, outSession, outDue, outRepBy,
			"session goes with kind handoff only"
	}
	if outKind == "todo" {
		if checkDue != nil {
			if err := checkDue(outDue); err != nil {
				return outKind, outText, outOutcome, outMachine, outSession, outDue, outRepBy, err.Error()
			}
		}
	} else if outDue != "" {
		return outKind, outText, outOutcome, outMachine, outSession, outDue, outRepBy, "due goes with a to-do only"
	}
	if outKind != "reply" && changesCount > 0 {
		return outKind, outText, outOutcome, outMachine, outSession, outDue, outRepBy, "changes go with a reply only"
	}
	if outKind != "reply" && mentionsCount > 0 {
		return outKind, outText, outOutcome, outMachine, outSession, outDue, outRepBy, "mentions go with a reply only"
	}
	if outKind == "conclusion" {
		switch outOutcome {
		case "":
			outOutcome = "fyi"
		case "fyi", "done":
		default:
			return outKind, outText, outOutcome, outMachine, outSession, outDue, outRepBy,
				fmt.Sprintf("outcome %q: fyi or done", outOutcome)
		}
	}
	return outKind, outText, outOutcome, outMachine, outSession, outDue, outRepBy, ""
}

// SuggestionChainText returns the localized chain label for a non-conclusion suggestion.
func SuggestionChainText(lang i18n.Lang, kind string, handback, handoffMain bool, handoffTitle string) string {
	switch {
	case handback:
		return i18n.T(lang, "assistant-inbox_chain.suggested_handback")
	case kind == "handoff":
		if handoffMain {
			return i18n.T(lang, "assistant-inbox_chain.suggested_handoff_main")
		}
		if handoffTitle != "" {
			return i18n.T(lang, "assistant-inbox_chain.suggested_handoff", i18n.Args{"title": handoffTitle})
		}
		return i18n.T(lang, "assistant-inbox_chain.suggested_handoff_generic")
	case kind == "agent":
		return i18n.T(lang, "assistant-inbox_chain.suggested_agent")
	case kind == "todo":
		return i18n.T(lang, "assistant-inbox_chain.suggested_todo")
	default:
		return i18n.T(lang, "assistant-inbox_chain.suggested_reply")
	}
}

// ReconcileSuggestionAutoStart computes whether an existing kind="agent" suggestion's auto_start_at / auto_start_paused
// fields need an update after a config or policy change.
func ReconcileSuggestionAutoStart(allowed, twinNever bool, pauseReason string, hasDeadline bool, currentPaused string) (clearDeadline bool, nextPaused string, changed bool) {
	if twinNever {
		allowed, pauseReason = false, ""
	}
	if !allowed {
		if hasDeadline || currentPaused != pauseReason {
			return true, pauseReason, true
		}
		return false, currentPaused, false
	}
	if currentPaused != "" {
		return false, "", true
	}
	return false, "", false
}

// CollectDebounceWake scans deadlines for an independent periodic sweep: it keeps any strictly future
// deadline armed on alarm and wakes wakeNow once when at least one deadline is already due.
func CollectDebounceWake(alarm *WakeAlarm, deadlines []time.Time, now time.Time, wakeNow func()) {
	dueNow, earliest := NextDebounceWake(deadlines, now)
	alarm.Sync(earliest, now, wakeNow)
	if dueNow && wakeNow != nil {
		wakeNow()
	}
}

// SyncFutureDebounceWake arms alarm only for the earliest deadline strictly after now (or stops alarm
// when none remain). It never invokes wakeNow synchronously for already-expired deadlines, preventing
// tight re-entry loops when a debounced item is held by concurrency, delivery backoff, or reply_policy.
func SyncFutureDebounceWake(alarm *WakeAlarm, deadlines []time.Time, now time.Time, wakeNow func()) {
	_, earliest := NextDebounceWake(deadlines, now)
	alarm.Sync(earliest, now, wakeNow)
}
