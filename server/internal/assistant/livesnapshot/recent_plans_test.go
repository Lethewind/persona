package livesnapshot

import (
	"testing"
	"time"
)

func TestBuildRecentPlansAndLaunchState(t *testing.T) {
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	plans := []PlanView{
		NewPlanView("plan_old", "started", "", now.Add(-20*time.Minute), now.Add(-20*time.Minute),
			[]PlanTaskView{NewPlanTaskView("Expired", "", "", false, false, "todo_old", false, "", false, false, false, false)}),
		NewPlanView("plan_pending", "pending", "", now.Add(-time.Minute), now.Add(-time.Minute),
			[]PlanTaskView{NewPlanTaskView("Still pending", "", "", false, false, "", false, "", false, false, false, false)}),
		NewPlanView("plan_hidden", "started", "", now.Add(-time.Minute), now.Add(-time.Minute),
			[]PlanTaskView{NewPlanTaskView("Private", "priv_1", "", false, false, "todo_priv", false, "", false, false, false, false)}),
		NewPlanView("plan_started", "started", "", now.Add(-2*time.Minute), now.Add(-2*time.Minute),
			[]PlanTaskView{
				NewPlanTaskView("Fix crash", "", "", true, false, "todo_1", false, "", true, false, false, false),
				NewPlanTaskView("Write tests", "", "", true, false, "todo_2", false, "", false, false, false, true),
			}),
		NewPlanView("plan_dismissed", "dismissed", "covered", now.Add(-5*time.Minute), now.Add(-5*time.Minute),
			[]PlanTaskView{NewPlanTaskView("Old draft", "", "", false, false, "", false, "", false, false, false, false)}),
	}

	got := BuildRecentPlans(plans, now, time.UTC, map[string]bool{"priv_1": true})
	if len(got) != 2 {
		t.Fatalf("BuildRecentPlans len = %d, want 2: %+v", len(got), got)
	}
	if got[0].ID != "plan_started" || !got[0].OwnerAction || got[0].LaunchState != "starting" || len(got[0].TodoIDs) != 2 {
		t.Fatalf("got[0] = %+v, want plan_started with OwnerAction=true, LaunchState=starting, 2 TodoIDs", got[0])
	}
	if got[1].ID != "plan_dismissed" || got[1].Resolution != "covered" {
		t.Fatalf("got[1] = %+v, want plan_dismissed covered", got[1])
	}
}
