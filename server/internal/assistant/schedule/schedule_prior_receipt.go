package schedule

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedulewatch"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Limit the reconnect sweep separately from the retained run history.
// Each conversation uses a single TaskStateTurns read under a shared deadline.
const receiptSessionsPerConnect = 8

// receiptItemID preserves first-segment IDs and rejects malformed or nested scopes.
func receiptItemID(id string) (segment, source string, ok bool) {
	if !strings.HasPrefix(id, "segment:") {
		return "", id, id != ""
	}
	segment, source, ok = proto.ParseSegmentItemID(id)
	return segment, source, ok && !strings.HasPrefix(source, "segment:")
}

// Projection scopes the opener reference but leaves the native reply parent
// untouched. Check the scope of all three items before comparing physical IDs.
func nativeReceiptEnd(ask, answer, end proto.Item) bool {
	d := end.TurnDuration
	if d == nil || (d.UserItemID != "" && d.UserItemID != ask.ID) {
		return false
	}
	segment, _, inputOK := receiptItemID(ask.ID)
	replySegment, reply, replyOK := receiptItemID(answer.ID)
	endSegment, _, endOK := receiptItemID(end.ID)
	if !inputOK || !replyOK || !endOK || segment != replySegment || segment != endSegment {
		return false
	}
	line, _, _ := strings.Cut(reply, "#")
	switch d.Source {
	case "claude_turn_duration":
		return d.ParentUUID != "" && d.ParentUUID == line
	case "agy_turn_end":
		return d.UserItemID != "" && d.ParentUUID != "" && d.ParentUUID == line
	}
	return d.UserItemID != "" && d.ParentUUID == ""
}

// autoContinued reports whether it is the hub going on with the turn before it, after a model error or a usage limit, not
// a new input. An echo can lose the structured source and keep the block in the text, which an owner's message quoting
// one never passes for (prompts.ProtectUserMessage), or, from an older computer, only the retry's delivery ID.
func autoContinued(it proto.Item) bool {
	if it.Role != "user" || it.Kind != proto.KindText || it.Queued || it.Wake || it.From != "" {
		return false
	}
	if it.Source == nil && strings.HasPrefix(strings.TrimPrefix(it.ClientMsgID, proto.SegmentOnceIDPrefix), "model-retry:") {
		return true
	}
	it.ClientMsgID = ""
	source := prompts.StructuredItemSource(it)
	return source != nil && source.Kind == proto.SourceAutoContinue
}

// runTurns are the turns r's prompt, or the exact answer relay that continues it, started: last is the latest of them,
// earlier what came before the hub went on with the run by itself, without the hub's own words. current says that no
// other input followed. Both are empty when items do not hold r's input exactly once.
func runTurns(items []proto.Item, r ScheduleRun) (earlier, last []proto.Item, current bool) {
	card := r.OwnerAnswer.Card != ""
	if card && (r.OwnerAnswer.Delivery == "" || !r.WaitingAtExit) {
		return nil, nil, false
	}
	start := -1
	for i := range items {
		it := &items[i]
		if it.Role != "user" || it.Kind != proto.KindText {
			continue
		}
		if card {
			if !r.OwnerAnswer.matches(*it) {
				continue
			}
		} else {
			// ItemSource also recognizes an older node's leading provenance block.
			if source := prompts.ItemSource(*it); source == nil || source.ScheduleRunID != r.ID {
				continue
			}
			if runInput(items[i:i+1]) != r.ID {
				return nil, nil, false
			}
		}
		// Antigravity writes whole seconds, so the prompt can read up to a second before the run's own time.
		if start >= 0 || it.ID == "" || strings.TrimSpace(it.Text) == "" || it.TS.Before(r.At.Truncate(time.Second)) {
			return nil, nil, false
		}
		start = i
	}
	if start < 0 {
		return nil, nil, false
	}
	last = items[start:]
	for {
		next := 1 + slices.IndexFunc(last[1:], func(it proto.Item) bool {
			return it.Role == "user" && !it.Queued && (it.Kind == proto.KindText || it.Kind == proto.KindImage && !schedulewatch.IsToolResultMedia(it))
		})
		if next == 0 {
			return earlier, last, true
		}
		if !autoContinued(last[next]) {
			return earlier, last[:next], false
		}
		done := last[:next]
		if len(earlier) > 0 {
			done = done[1:]
		}
		earlier, last = slices.Concat(earlier, done), last[next:]
	}
}

// continuedRun reports whether the conversation's latest turn is the hub going on with r. Checks that know a run only by
// its prompt do not see that this turn is still r's.
func continuedRun(items []proto.Item, r ScheduleRun) bool {
	earlier, _, current := runTurns(items, r)
	return current && len(earlier) > 0
}

// receiptTurn is r's finished work: its input, everything it did, and the reply and end of its last turn. A turn the hub
// went on with is not an outcome, whatever it ended on. An answer without a native end still needs a verified execution
// record or the current session's stable Done reply below.
func receiptTurn(items []proto.Item, r ScheduleRun) (turn []proto.Item, current bool) {
	card := r.OwnerAnswer.Card != ""
	earlier, last, current := runTurns(items, r)
	if len(last) == 0 {
		return nil, false
	}
	turn = last
	if len(earlier) > 0 {
		turn = slices.Concat(earlier, last[1:])
	}
	// A checkpoint may follow the end. Keep the actual tail for stillEnded,
	// which has to compare the last visible item when this is the current run.
	proof := last
	for len(proof) > 0 {
		it := &proof[len(proof)-1]
		if it.Role != "system" || it.Wake || it.Injected != nil || !schedulewatch.IsCompactionNotice(*it) ||
			strings.HasPrefix(it.Text, transcript.APIErrorPrefix) {
			break
		}
		proof = proof[:len(proof)-1]
	}
	if len(proof) < 3 || card && !answerWorkRecorded(turn, r.StateClaim) {
		return nil, false
	}
	ask, end := proof[0], proof[len(proof)-1]
	native := end.Kind == TurnDurationKind
	if native {
		proof = proof[:len(proof)-1]
	} else if !card {
		return nil, false
	}
	answer := proof[len(proof)-1]
	if answer.Role != "assistant" || answer.Kind != proto.KindText || answer.Narration ||
		strings.TrimSpace(answer.Text) == "" || transcript.ReplyPlaceholder(answer.Text) || end.TS.Before(ask.TS) ||
		(!answer.TS.IsZero() && (answer.TS.Before(ask.TS) || answer.TS.After(end.TS))) {
		return nil, false
	}
	for _, it := range proof[1:] {
		if it.Kind == TurnDurationKind || it.Wake || it.Injected != nil || it.Kind == proto.KindNotice && strings.HasPrefix(it.Text, transcript.APIErrorPrefix) {
			return nil, false
		}
	}
	if !card && runInput(turn) != r.ID || native && (!nativeReceiptEnd(ask, answer, end) || !closedRun(proto.Session{}, turn)) {
		return nil, false
	}
	return turn, current
}

// receiptOutput reports whether the reply that ends a receiptTurn counts as output (runOutput). An error in words that
// turnAPIError does not know is told only by the item's flag, because the session row can be a later turn's. A tool call
// or an attempt before that reply does not make up for it.
func receiptOutput(turn []proto.Item) bool {
	for i, it := range slices.Backward(turn) {
		if it.Role == "assistant" {
			return runOutput(turn[i : i+1])
		}
	}
	return false
}

// runHistory reads r's conversation back to r's prompt.
func (c *Component) runHistory(ctx context.Context, r ScheduleRun) taskStateHistory {
	return c.readHistoryWindow(ctx, r.MachineID, r.SessionID, func(items []proto.Item) bool {
		return slices.ContainsFunc(items, func(it proto.Item) bool {
			src := prompts.ItemSource(it)
			return it.Role == "user" && src != nil && src.ScheduleRunID == r.ID
		})
	})
}

// overtakenTurn is r's own finished turn, and the model error it ended on, when its prompt is no longer the latest input:
// another one took the conversation over, or the hub went on with r by itself. It is empty while r may still go on, and
// when history does not hold both r's reply and its native end.
func (c *Component) overtakenTurn(ctx context.Context, r ScheduleRun) (turn []proto.Item, failure string) {
	ctx, cancel := context.WithTimeout(ctx, runWatchVerifyTimeout)
	defer cancel()
	history := c.runHistory(ctx, r)
	turn, current := receiptTurn(history.items, r)
	if !current {
		return turn, turnAPIError(turn)
	}
	if !continuedRun(history.items, r) {
		return nil, ""
	}
	// The latest turn is r's, so the session row speaks for it, as for a run nothing followed.
	s, ok := c.ownSession(ctx, r.MachineID, r.SessionID)
	if !ok || c.transientRetryPending(ctx, r.MachineID, r.SessionID, s) || !closedRun(s, turn) || !c.stillEnded(ctx, r.MachineID, r.SessionID, turn) {
		return nil, ""
	}
	return turn, cmp.Or(turnAPIError(turn), s.TurnError)
}

// settleOvertakenRun gives a run whose overtakenTurn ended well the effects of an ordinary success. The bounded retry is
// the whole settlement: it saves the result first, and its side effects and conclusion relay apply at most once.
func (c *Component) settleOvertakenRun(ctx context.Context, t Task, run ScheduleRun, turn []proto.Item, finishWatch func()) {
	sess := proto.Session{MachineID: run.MachineID, SessionID: run.SessionID} // the live row can be a later turn's
	run.Phase, run.overtaken = assistantwire.ScheduleSucceeded, true
	run.ToolRecovery.ShellOnly = shellOnlyTurn(run, turn)
	if summary, ok := c.prepareDetachedConclusionSummary(ctx, t, run, run.MachineID, sess, turn); ok {
		run.Summary = summary
	}
	c.retryIncompleteWatch(ctx, t, run, run.MachineID, sess, false, quietRunCall{}, turn, true, false, finishWatch)
}

func recentReceipt(r ScheduleRun, now time.Time) bool {
	return r.Phase == assistantwire.ScheduleUnconfirmed && r.ID != "" && r.RefID != "" && r.MachineID != "" && r.SessionID != "" &&
		!r.DeliveryUnknown && !r.Retried && !r.At.IsZero() && !r.At.After(now) && now.Sub(r.At) <= doneKeep
}

// reconcileReceiptHistory makes at most one bounded history read for a conversation.
// No session input, notification, grants or task state drafts are replayed.
func (c *Component) reconcileReceiptHistory(ctx context.Context, runs []ScheduleRun, latest string, reconnect bool) {
	now := c.scheduleNow()
	var history taskStateHistory
	for _, r := range runs {
		if !recentReceipt(r, now) || r.ID == latest {
			continue
		}
		if r.OwnerAnswer.Card != "" && r.OwnerAnswer.Delivery == "" {
			continue
		}
		if !history.read {
			history = c.readTaskStateHistory(ctx, r.MachineID, r.SessionID)
			if !history.read || len(history.items) == 0 {
				return
			}
		}
		if r.OwnerAnswer.Card != "" && (history.partial || history.fallback) {
			continue
		}
		turn, current := receiptTurn(history.items, r)
		// At a turn's end ReconcileRun has already read the latest turn, but knows a run only by its prompt.
		if len(turn) == 0 || (current && !reconnect && r.OwnerAnswer.Card == "" && !continuedRun(history.items, r)) {
			continue
		}
		recorded, usable := c.answerExecution(ctx, r, turn)
		if !usable {
			continue
		}
		// A newer input owns the session row. Only an end belonging to the
		// earlier input can settle it without consulting that row.
		end, _ := transcript.LastTurnEnd(turn)
		if !current && end == "" && !recorded {
			continue
		}
		text := turnAPIError(turn)
		if current {
			// A reconnect can miss the entire working-to-idle edge. Apply the
			// same live checks as ReconcileRun for a current result.
			s, ok := c.ownSession(ctx, r.MachineID, r.SessionID)
			if !ok || (s.Status != proto.StatusDone && s.Status != proto.StatusIdle) || c.transientRetryPending(ctx, r.MachineID, r.SessionID, s) {
				continue
			}
			if r.OwnerAnswer.Card != "" && s.Capabilities != nil && s.Capabilities.StopCause.UserStopped() {
				continue
			}
			if recorded && end == "" {
				// A completed answer survives the transition from Done to
				// Idle. A checkpoint by itself is never completion evidence.
				if runWorkFailure(s, turn) != "" {
					continue
				}
			} else if !closedRun(s, turn) {
				continue
			}
			if !c.stillEnded(ctx, r.MachineID, r.SessionID, turn) {
				continue
			}
			if s.TurnError != "" {
				text = s.TurnError
			}
		}
		if text == "" {
			if !receiptOutput(turn) {
				continue
			}
			var known bool
			if text, known = c.questionCheckFailure(ctx, r); !known {
				continue
			}
			r.ToolRecovery.ChecksMissing = text != ""
		}
		original := r
		if text == "" {
			if !c.recoveredRunSuccess(ctx, r, turn) {
				continue
			}
			r.ToolRecovery.ShellOnly = shellOnlyTurn(r, turn)
		}
		r.Phase = assistantwire.ScheduleSucceeded
		status := RunOK
		if text != "" {
			r.Phase = assistantwire.ScheduleFailed
			text = textfmt.Clip(textfmt.OneLine(text), 300)
			status = RunFailed
		}
		if r.Of.IsZero() {
			r.Of = r.At
		}
		if _, err := c.updateRunResult(ctx, r, status, text, false, &original, true); err != nil {
			c.host.Logf("save prior scheduled receipt %s: %v", r.ID, err)
		}
	}
}

// ReconcileMachineRuns handles a completion first observable after reconnect,
// including a manager restart with no working-to-idle edge. Keep this off the
// session-list consumer and read only recent, already dispatched conversations.
func (c *Component) ReconcileMachineRuns(ctx context.Context, machine string) {
	if machine == "" || ctx.Err() != nil || !c.host.StoreInstalled() || c.store() == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	if c.host.Hello(ctx).Assistant.Standby || !c.currentWriter() {
		return
	}
	now := c.scheduleNow()
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		return
	}
	var sessions []string
	pending := make(map[string][]ScheduleRun)
	for _, r := range sc.Runs {
		if r.MachineID != machine || !recentReceipt(r, now) {
			continue
		}
		if _, ok := pending[r.SessionID]; !ok {
			if len(sessions) >= receiptSessionsPerConnect {
				continue
			}
			sessions = append(sessions, r.SessionID)
		}
		pending[r.SessionID] = append(pending[r.SessionID], r)
	}
	sc.Mu.Unlock()
	for _, sid := range sessions {
		if ctx.Err() != nil || !c.currentWriter() {
			return
		}
		c.reconcileReceiptHistory(ctx, pending[sid], "", true)
	}
}
