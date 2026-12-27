package autonomy

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestRecordReadonlyClosedPlan(t *testing.T) {
	base := NewCallerContext(settings.OrchestrationAutonomous, "server", "session")
	main := base.WithRoles(true, false, false, false)
	for _, tc := range []struct {
		name   string
		caller CallerContext
		want   bool
	}{
		{"main", main, true},
		{"leader", base.WithRoles(false, true, false, false), true},
		{"background", base.WithRoles(false, false, true, false), true},
		{"guided", NewCallerContext(settings.OrchestrationGuided, "server", "session").WithRoles(true, false, false, false), false},
		{"external", main.WithExternalDataTurn(true), false},
		{"watch", main.WithExternalWatchWake(true), false},
		{"guest", main.WithGuest(true), false},
		{"supervised task", base.WithRoles(false, false, false, true), false},
		{"schedule", base.WithTrustedSchedule(true), false},
		{"owner conversation", base.WithOwnerConversation(true), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, st := NewEngine(), newMemSettingStore()
			caller := EvaluateCallerTrust(tc.caller)
			got := e.RecordReadonlyClosedPlan(t.Context(), st, caller, "plan", 2, []string{"one", "two"})
			list, err := e.List(t.Context(), st, NewListFilter(10))
			wantEntries := 0
			if tc.want {
				wantEntries = 1
			}
			if err != nil || got != tc.want || len(list.Entries) != wantEntries {
				t.Fatalf("recorded %v, entries %+v, err %v", got, list, err)
			}
			if !tc.want {
				return
			}
			row := list.Entries[0]
			if row.CallerRole != caller.Role() || row.ActionKind != assistantwire.AutonomousActionTaskPlan || row.Target != "plan" || row.BeforeSummary != "readonly_overlap_closed" ||
				!strings.Contains(row.Summary, "2 task(s)") || !strings.Contains(row.Summary, "one, two") {
				t.Fatal(row)
			}
		})
	}
	e, st := NewEngine(), newMemSettingStore()
	caller := EvaluateCallerTrust(main)
	if e.RecordReadonlyClosedPlan(t.Context(), nil, caller, "plan", 1, []string{"one"}) ||
		e.RecordReadonlyClosedPlan(t.Context(), rejectGrantWrite{st}, caller, "plan", 1, []string{"one"}) ||
		e.RecordReadonlyClosedPlan(t.Context(), st, caller, "plan", 1, nil) {
		t.Fatal("accepted missing evidence or failed persistence")
	}
}
