package taskapp

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestTaskResultReviewBoundToPendingRound(t *testing.T) {
	now := time.Now().UTC()
	d := &assistantwire.DeferredTaskAction{Parent: "reviewer", Round: 4, ReviewSince: now.Truncate(time.Microsecond)}
	if !ResultReviewMatches(d, "reviewer", 4, true, &now) {
		t.Fatal("lost the pending review at database precision")
	}
	later := now.Add(time.Second)
	if ResultReviewMatches(d, "other", 4, true, &now) || ResultReviewMatches(d, "reviewer", 5, true, &now) ||
		ResultReviewMatches(d, "reviewer", 4, false, &now) || ResultReviewMatches(d, "reviewer", 4, true, &later) ||
		ResultReviewMatches(d, "reviewer", 4, true, nil) {
		t.Fatal("an old result moved between review rounds")
	}
}

func TestTaskResultOutcomeOnlyAdvancesCurrentAttempt(t *testing.T) {
	ctx := t.Context()
	d := assistantwire.DeferredTaskAction{ResultID: "original", Parent: "reviewer", Released: true}
	key := ResultSignalKey(&d)
	writes := 0
	raced := false
	record := func(outcome assistantwire.TaskResultState) bool {
		changed, err := RecordResultOutcome(ctx, "task", d.ResultID, key, outcome, outcome != assistantwire.TaskResultDelivered,
			func(context.Context, string) (assistantwire.DeferredTaskAction, bool) { return d, true },
			func(snapshot assistantwire.DeferredTaskAction) *assistantwire.DeferredTaskAction { return &snapshot },
			func(_ context.Context, _ string, old, next assistantwire.DeferredTaskAction, retry bool) (assistantwire.DeferredTaskAction, error) {
				if old != d || retry {
					t.Fatal("outcome recording tried to release a new attempt")
				}
				if !raced {
					raced = true
					return old, ErrTaskResultChanged
				}
				d = next
				writes++
				return next, nil
			})
		if err != nil {
			t.Fatal(err)
		}
		return changed
	}
	if !record(assistantwire.TaskResultRetryable) || record(assistantwire.TaskResultRetryable) || writes != 1 {
		t.Fatalf("duplicate refusal: writes=%d", writes)
	}
	if report := DescribeResult(i18n.En, &d); !report.CanSend || report.Reason == "" || report.ID != "original" {
		t.Fatalf("missing retry: %+v", report)
	}
	var retry bool
	d, retry = ReleaseResult(&d)
	if !retry || d.OrchestratorConflict || d.Outcome != "" || ResultSignalKey(&d) == key || record(assistantwire.TaskResultRetryable) {
		t.Fatal("a delayed refusal changed the new attempt")
	}
	key = ResultSignalKey(&d)
	if !record(assistantwire.TaskResultUnconfirmed) || record(assistantwire.TaskResultRetryable) {
		t.Fatal("a later refusal made an uncertain delivery retryable")
	}
	if report := DescribeResult(i18n.En, &d); report.CanSend || report.Reason != "" || report.State != assistantwire.TaskResultUnconfirmed {
		t.Fatalf("ambiguous delivery offered retry: %+v", report)
	}
	if !record(assistantwire.TaskResultDelivered) || record(assistantwire.TaskResultRetryable) || writes != 3 {
		t.Fatalf("confirmed outcome changed: %+v, writes=%d", d, writes)
	}
	d.Outcome = assistantwire.TaskResultUnknown
	if record(assistantwire.TaskResultRetryable) || record(assistantwire.TaskResultUnconfirmed) || writes != 3 {
		t.Fatalf("unknown outcome was overwritten: %+v, writes=%d", d, writes)
	}
	if !record(assistantwire.TaskResultDelivered) || writes != 4 {
		t.Fatal("an authoritative receipt did not resolve the unknown outcome")
	}
}

func TestTaskResultUnknownStoredOutcomeCannotRelease(t *testing.T) {
	for _, raw := range []string{`"from-newer-manager"`, `"waiting"`, `"sending"`, `""`, `null`, `42`} {
		t.Run(raw, func(t *testing.T) {
			var action assistantwire.DeferredTaskAction
			data := []byte(`{"result_id":"original","outcome":` + raw + `,"attempt":2}`)
			if err := json.Unmarshal(data, &action); err != nil {
				t.Fatal(err)
			}
			if state := action.Outcome.StoredOutcome(); state != assistantwire.TaskResultUnknown {
				t.Fatalf("stored state = %q, want unknown", state)
			}
			if report := DescribeResult(i18n.En, &action); report.ID != "original" || report.State != assistantwire.TaskResultUnconfirmed || report.CanSend {
				t.Fatalf("unknown outcome appeared actionable: %+v", report)
			}
			if next, retry := ReleaseResult(&action); retry || next != action {
				t.Fatalf("unknown outcome changed delivery attempts: %+v, retry=%v", next, retry)
			}
		})
	}
	var oldAction assistantwire.DeferredTaskAction
	if err := json.Unmarshal([]byte(`{"result_id":"legacy"}`), &oldAction); err != nil {
		t.Fatal(err)
	}
	if report := DescribeResult(i18n.En, &oldAction); report.State != assistantwire.TaskResultWaiting || !report.CanSend {
		t.Fatalf("an old action without an outcome cannot be sent: %+v", report)
	}
}
