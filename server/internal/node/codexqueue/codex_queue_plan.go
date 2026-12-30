package codexqueue

import "github.com/nwverse/persona/server/internal/rpc"

// codexSubmission describes the information needed to match a queue entry.
// The app-server wire format stays with the connection that decodes it.
type codexSubmission interface {
	HasID() bool
	Text() string
	TextOnly() bool
}

// codexSteerInput is an optional capability for entries that retain their raw
// wire input items. Steer-now reconstructs the submission from those items, so
// the entry must prove every item can be forwarded intact. Entries without this
// capability keep the text-only guard: steering their text would drop content.
type codexSteerInput interface {
	SteerInputsValid() *rpc.Error
}

// PlanCodexQueuedNow decides which persistent Codex queue entry a Send-now for `want`
// (the first message Persona shows as queued) must steer into the running turn.
//
// The app-server offers no atomic "send this queued item now": the node steers the same
// text (`turn/steer`, delivered at the next tool boundary without interrupting) and then
// deletes the persistent entry so Codex does not deliver it again at turn end. The match
// therefore has to be unique: with no entries the queue lives only in the TUI's memory
// (nothing safe to reconcile), and several same-text entries cannot be told apart.
func PlanCodexQueuedNow[T codexSubmission](want string, entries []T) (T, *rpc.Error) {
	return planCodexQueuedEntry(want, entries, true)
}

// PlanCodexQueuedStart selects a unique persistent Codex queue entry to start on an idle
// interrupted thread via `thread/queue/start`. Unlike steering into a running turn, Codex
// starts the stored submission intact by ID, so attachments and non-text inputs stay preserved.
func PlanCodexQueuedStart[T codexSubmission](want string, entries []T) (T, *rpc.Error) {
	var zero T
	if len(entries) == 0 {
		return zero, &rpc.Error{Code: "nothing_queued", Message: "Nothing is queued for the Codex conversation any more."}
	}
	if want == "" && len(entries) == 1 && entries[0].HasID() {
		return entries[0], nil
	}
	return planCodexQueuedEntry(want, entries, false)
}

func planCodexQueuedEntry[T codexSubmission](want string, entries []T, requireTextOnly bool) (T, *rpc.Error) {
	var zero T
	if want == "" {
		return zero, &rpc.Error{Code: "nothing_queued", Message: "Nothing is queued for the Codex conversation any more."}
	}
	if len(entries) == 0 {
		return zero, &rpc.Error{Code: "send_now_unsupported", Message: "This Codex surface keeps its queue in the terminal, so Persona cannot send it now without risking a duplicate."}
	}
	if !entries[0].HasID() || !codexQueueTextMatches(want, entries[0].Text()) {
		return zero, &rpc.Error{Code: "send_now_unrecognized", Message: "The displayed message is no longer first in the Codex queue."}
	}
	for _, other := range entries[1:] {
		if other.HasID() && codexQueueTextMatches(want, other.Text()) {
			return zero, &rpc.Error{Code: "send_now_unrecognized", Message: "Several identical Codex messages are queued; Persona cannot tell which one to send now."}
		}
	}
	entry := entries[0]
	if requireTextOnly {
		// The steer carries the entry's preserved input items when it can
		// validate them; otherwise fall back to the text-only guard so a
		// caller that reconstructs just text never silently drops items.
		if steerable, ok := any(entry).(codexSteerInput); ok {
			if perr := steerable.SteerInputsValid(); perr != nil {
				return zero, perr
			}
		} else if !entry.TextOnly() {
			return zero, &rpc.Error{Code: "send_now_unsupported", Message: "The queued Codex entry carries an attachment or non-text input, so Persona cannot safely send only its text and remove it."}
		}
	}
	return entry, nil
}

// codexQueueTextMatches compares the queue text Persona projected (parsed from the screen
// or transcript) with the app-server's stored text. Codex prefixes terminal queue rows with
// "↳ " and Persona's parse may trim surrounding whitespace; compare trimmed, and accept a
// projected prefix only when the stored text is longer (a one-line truncation).
func codexQueueTextMatches(projected, stored string) bool {
	p := codexNormalizeQueueText(projected)
	s := codexNormalizeQueueText(stored)
	if p == "" || s == "" {
		return false
	}
	if p == s {
		return true
	}
	const minPrefix = 24
	if len(p) >= minPrefix && len(s) > len(p) && s[:len(p)] == p {
		return true
	}
	if len(s) >= minPrefix && len(p) > len(s) && p[:len(s)] == s {
		return true
	}
	return false
}

func codexNormalizeQueueText(s string) string {
	out := make([]rune, 0, len(s))
	space := false
	for _, r := range s {
		if r == '↳' {
			continue
		}
		if r == ' ' || r == '\n' || r == '\t' || r == '\r' {
			space = true
			continue
		}
		if space && len(out) > 0 {
			out = append(out, ' ')
		}
		space = false
		out = append(out, r)
	}
	return string(out)
}
