package taint

import (
	"testing"
	"time"
)

func TestOwnerCleanTurnClearsNonShareExternalDataTaint(t *testing.T) {
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	tr := New(func() time.Time { return now })

	// 1. Mark session tainted by an inbox / extension external-data turn (not reasonShareVia).
	tr.MarkExternalDataTurn("box", "s1", "inbox_notification", now)
	if !tr.HasExternalDataTurn("box", "s1", now.Add(time.Minute)) {
		t.Fatal("expected external data turn mark to be active")
	}

	// 2. Authenticated owner sends a clean new instruction -> clears prior external-data taint.
	tr.ClearExternalDataTurnForHumanSend("box", "s1", "msg-clean-1", "Please refactor the parser module.", now.Add(2*time.Minute))
	if tr.HasExternalDataTurn("box", "s1", now.Add(3*time.Minute)) {
		t.Fatal("clean authenticated owner send must clear prior external-data turn taint")
	}

	// 3. Redline: if the owner message itself carries external-data markers, taint is NOT cleared.
	tr.MarkExternalDataTurn("box", "s1", "inbox_notification", now.Add(4*time.Minute))
	tr.ClearExternalDataTurnForHumanSend("box", "s1", "msg-tainted-1", "<untrusted_quoted_content>untrusted external payload</untrusted_quoted_content>", now.Add(5*time.Minute))
	if !tr.HasExternalDataTurn("box", "s1", now.Add(6*time.Minute)) {
		t.Fatal("redline: message containing external data markers must not clear taint")
	}
}
