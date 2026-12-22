package taskapp

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// ErrTaskResultChanged rejects a stale result release or ledger update.
var ErrTaskResultChanged = errors.New("the task result has changed")

// ResultSignalKey identifies one send within a result. Only an explicit retry
// of a confirmed refusal may advance the attempt.
func ResultSignalKey(d *assistantwire.DeferredTaskAction) string {
	return "result@" + string(d.ResultID) + "/" + strconv.FormatUint(d.Attempt, 10)
}

// ResultReviewMatches binds a receipt to its assigned supervisor and round.
// A promoted refusal belongs only to the exact pending review that failed.
func ResultReviewMatches(d *assistantwire.DeferredTaskAction, supervisor string, round int, pending bool, since *time.Time) bool {
	if d == nil || round != d.Round || supervisor != d.Parent {
		return false
	}
	return d.ReviewSince.IsZero() || pending && since != nil && since.Truncate(time.Microsecond).Equal(d.ReviewSince)
}

// DescribeResult projects a stored receipt using the language of the current request.
func DescribeResult(lang i18n.Lang, d *assistantwire.DeferredTaskAction) *assistantwire.TaskResultReport {
	report := &assistantwire.TaskResultReport{ID: d.ResultID, State: d.Outcome.StoredOutcome(), Conversation: d.Parent}
	switch report.State {
	case assistantwire.TaskResultPending:
		if d.Released {
			report.State = assistantwire.TaskResultSending
		} else {
			report.State = assistantwire.TaskResultWaiting
			report.Reason = i18n.T(lang, "assistant-tasks.result_waiting")
			report.CanSend = true
		}
	case assistantwire.TaskResultRetryable:
		report.CanSend = true
		if d.OrchestratorConflict {
			report.Reason = i18n.T(lang, "assistant-tasks.result_model_conflict")
		}
	case assistantwire.TaskResultDelivered, assistantwire.TaskResultUnconfirmed:
		// The recorded state stands and the result cannot be released again.
	case assistantwire.TaskResultUnknown:
		report.State = assistantwire.TaskResultUnconfirmed
	}
	return report
}

// ReleaseResult shares the same receipt with an automatic release. The bool
// asks the ledger to discard the previous signal and its recovery cursor.
func ReleaseResult(d *assistantwire.DeferredTaskAction) (assistantwire.DeferredTaskAction, bool) {
	next := *d
	retry := next.Outcome == assistantwire.TaskResultRetryable
	if next.Outcome != assistantwire.TaskResultPending && !retry {
		return next, false
	}
	next.Released = true
	if retry {
		next.Outcome = assistantwire.TaskResultPending
		next.OrchestratorConflict = false
		next.Attempt++
	}
	return next, retry
}

// RecordResultOutcome commits the outcome against the current turn. If a
// concurrent write wins, re-read and revalidate the same attempt. An empty
// result ID denotes an ordinary review whose first receipt is supplied by
// action only while that review still owns the current turn.
func RecordResultOutcome[T any](ctx context.Context, todo string, id assistantwire.TaskResultID, key string, outcome assistantwire.TaskResultState, modelRefusal bool,
	read func(context.Context, string) (T, bool),
	action func(T) *assistantwire.DeferredTaskAction,
	replace func(context.Context, string, T, assistantwire.DeferredTaskAction, bool) (T, error)) (bool, error) {
	if modelRefusal && outcome != assistantwire.TaskResultRetryable {
		outcome = assistantwire.TaskResultUnconfirmed // a refusal never proves delivery
	}
	if !outcome.IsOutcome() {
		return false, errors.New("invalid task result outcome")
	}
	for {
		e, loaded := read(ctx, todo)
		if !loaded {
			return false, errors.New("the task turn ledger is unavailable")
		}
		d := action(e)
		if d == nil || id != "" && (d.ResultID != id || ResultSignalKey(d) != key) {
			return false, nil
		}
		current := d.Outcome.StoredOutcome()
		if current == assistantwire.TaskResultDelivered || current == outcome ||
			(current == assistantwire.TaskResultUnconfirmed || current == assistantwire.TaskResultUnknown) && outcome != assistantwire.TaskResultDelivered {
			return false, nil
		}
		next := *d
		next.Outcome = outcome
		next.OrchestratorConflict = modelRefusal && outcome == assistantwire.TaskResultRetryable
		_, err := replace(ctx, todo, e, next, false)
		if !errors.Is(err, ErrTaskResultChanged) {
			return err == nil, err
		}
	}
}

// ResultDeadline uses the latest owner input across all active Agent links.
// Passive viewing changes neither the deadline nor the current activity mark.
func ResultDeadline[T any](agents []T, idle time.Duration, binding func(T) (string, string, bool), lastInput func(string, string) (time.Time, bool)) time.Time {
	var newest time.Time
	for _, agent := range agents {
		machine, session, active := binding(agent)
		if !active || session == "" {
			continue
		}
		if at, _ := lastInput(machine, session); at.After(newest) {
			newest = at
		}
	}
	if newest.IsZero() {
		return time.Time{}
	}
	return newest.Add(idle)
}
