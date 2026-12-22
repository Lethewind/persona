package a2ahop

import (
	"context"
	"strings"
	"testing"
	"unicode/utf8"
)

type receiptBudgetDeps struct {
	Deps
	allow  bool
	called int
}

func (d *receiptBudgetDeps) RelayCanExpandEvent(context.Context, string, string) bool {
	return d.allow
}

func (d *receiptBudgetDeps) BudgetSystemEvent(context.Context, string, string, SystemEventView) (string, error) {
	d.called++
	return "retained-summary", nil
}

func TestBudgetA2AReceiptMatchesExpandAccess(t *testing.T) {
	long := strings.Repeat("é\n", eventA2ABytes)
	for _, tc := range []struct {
		name  string
		allow bool
	}{
		{name: "receiver without expand access keeps complete receipt"},
		{name: "receiver with expand access keeps retained summary", allow: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deps := &receiptBudgetDeps{allow: tc.allow}
			eng := New(deps, nil, nil)
			got, err := eng.BudgetA2AReceipt(t.Context(), &a2aTask{ID: "task-1"}, &a2aEvent{Kind: "status", State: a2aComplete, Text: long},
				a2aRef{Machine: "server", Session: "target"}, a2aRef{Machine: "server", Session: "source"})
			if err != nil {
				t.Fatal(err)
			}
			if tc.allow {
				if got != "retained-summary" || deps.called != 1 {
					t.Fatalf("got %q with %d summary calls, want one retained summary", got, deps.called)
				}
				return
			}
			if !utf8.ValidString(got) || len(got) > eventA2ABytes || !strings.HasSuffix(got, "…") || deps.called != 0 {
				t.Fatalf("invalid bounded receipt: %d bytes, valid=%v, suffix=%q, calls=%d", len(got), utf8.ValidString(got), got[len(got)-1:], deps.called)
			}
		})
	}
}
