package modelswitch

import "strings"

// PollVerdict is the untyped outcome of one /model confirmation poll. The
// constants are untyped integers so the application package adds no named
// primitive record.
const (
	PollContinue = iota
	PollRecorded
	PollConfirmed
	PollPicker
)

// ClassifyModelScreen classifies one screen read during the /model confirmation
// poll. It is pure; the root performs reads, sleeps and esc handling.
func ClassifyModelScreen(screen, model, cmd, before string, queued, recorded bool) int {
	if recorded {
		return PollRecorded
	}
	if ModelPicker(screen) {
		return PollPicker
	}
	flat := strings.Join(strings.Fields(screen), " ")
	if queued && (screen == before || !strings.Contains(flat, cmd)) {
		return PollContinue
	}
	if ModelOutcome(screen, model) == nil {
		return PollConfirmed
	}
	return PollContinue
}

// FinalAwaitDecision classifies the end-of-poll state. Returns "ok", "ctx", or
// "unconfirmed"; shouldAwait reports whether a typed command may still be
// recorded by the transcript and an awaited switch should be stored.
func FinalAwaitDecision(recorded, confirmed, ctxDone bool, recordPath string) (state string, shouldAwait bool) {
	if recorded || confirmed {
		return "ok", false
	}
	if ctxDone {
		return "ctx", recordPath != ""
	}
	return "unconfirmed", recordPath != ""
}
