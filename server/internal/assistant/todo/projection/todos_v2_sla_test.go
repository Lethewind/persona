package projection

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestProjectionPendingReviewSLA(t *testing.T) {
	since := testNow
	base := Facts{
		ID:        "todo_pr_sla",
		Title:     "Wait for supervisor review",
		CreatedAt: since.Add(-time.Hour),
		UpdatedAt: since,
		Origin:    "conv_main",
		Agents:    []Agent{{MachineID: "m1", SessionID: "s1", Title: "Worker"}},
		Sessions:  []proto.Session{{MachineID: "m1", SessionID: "s1", State: proto.StateIdle, StateSince: since, UpdatedAt: since}},
		Supervision: &Supervision{
			Supervisor:   "conv_lead",
			State:        reviewPending,
			PendingSince: at(since),
			UpdatedAt:    since,
		},
	}

	wantEscalateAt := since.Add(24 * time.Hour).UTC()

	running := base
	running.Sessions = []proto.Session{{MachineID: "m1", SessionID: "s1", State: proto.StateWorking, UpdatedAt: since}}
	VisitRows([]Facts{base, running}, since.Add(time.Hour), func(i int, v assistantwire.TodoSummary, _ *assistantwire.TodoWait, board string, _ assistantwire.TodoBlockerID) {
		if got, want := board, []string{string(assistantwire.TodoBoardSectionKeyPendingReview), ""}[i]; got != want || v.Section != assistantwire.TodoListSectionWorking {
			t.Errorf("row %d: board=%q (want %q), compatibility section=%q (want working)", i, got, want, v.Section)
		}
	})

	for _, tc := range []struct {
		name string
		at   time.Time
	}{
		{"<2h", since.Add(time.Hour)},
		{"2h..24h", since.Add(12 * time.Hour)},
		{"just_before_24h", since.Add(24*time.Hour - time.Second)},
	} {
		v := View(base, tc.at)
		if v.Phase != assistantwire.TodoPhaseWorking || v.Section != assistantwire.TodoListSectionWorking || v.Reason != assistantwire.TodoReasonPersonaWorking {
			t.Fatalf("%s: got phase=%q section=%q reason=%q, want working/working/persona_working", tc.name, v.Phase, v.Section, v.Reason)
		}
		if !v.NextChangeAt.Equal(wantEscalateAt) {
			t.Fatalf("%s: next_change_at=%v, want %v", tc.name, v.NextChangeAt, wantEscalateAt)
		}
		counts := Counts([]Facts{base}, []assistantwire.TodoSummary{v})
		if counts.NeedsYou != 0 || counts.InProgress != 1 {
			t.Fatalf("%s: counts=%+v, want needs_you=0 in_progress=1", tc.name, counts)
		}
	}

	for _, tc := range []struct {
		name string
		at   time.Time
	}{
		{"at_24h", since.Add(24 * time.Hour)},
		{"after_24h", since.Add(25 * time.Hour)},
	} {
		v := View(base, tc.at)
		if v.Phase != assistantwire.TodoPhaseNeedsYou || v.Section != assistantwire.TodoListSectionNeedsYou || v.Reason != assistantwire.TodoReasonOwnerDecides {
			t.Fatalf("%s: got phase=%q section=%q reason=%q, want needs_you/needs_you/owner_decides", tc.name, v.Phase, v.Section, v.Reason)
		}
		counts := Counts([]Facts{base}, []assistantwire.TodoSummary{v})
		if counts.NeedsYou != 1 || counts.InProgress != 0 {
			t.Fatalf("%s: counts=%+v, want needs_you=1 in_progress=0", tc.name, counts)
		}
	}
}

func TestTodoProjectionTimeBoundariesGolden(t *testing.T) {
	zone := time.FixedZone("owner", 8*60*60)
	day := time.Date(2026, 11, 11, 0, 0, 0, 0, zone)
	since := day.Add(-2 * time.Hour)
	facts := Facts{ID: "todo_review", CreatedAt: since, UpdatedAt: since, DueDate: "2026-11-11", Loc: zone,
		PendingReviewSLAHours: 12, Supervision: &Supervision{State: reviewPending, PendingSince: &since, UpdatedAt: since}}
	escalation := since.Add(12 * time.Hour)
	if got := NextReadBoundary(&facts, since); !got.Equal(day) {
		t.Fatalf("first board wake = %v, want local midnight %v", got, day)
	}
	if got := NextReadBoundary(&facts, day); !got.Equal(escalation) {
		t.Fatalf("review wake = %v, want %v", got, escalation)
	}
	if before := View(facts, escalation.Add(-time.Nanosecond)); before.Reason != assistantwire.TodoReasonPersonaWorking || !before.NextChangeAt.Equal(escalation) {
		t.Fatalf("before review escalation: %+v", before)
	}
	if at := View(facts, escalation); at.Reason != assistantwire.TodoReasonOwnerDecides || at.Section != assistantwire.TodoListSectionNeedsYou {
		t.Fatalf("at review escalation: %+v", at)
	}
	if got := NextReadBoundary(&facts, escalation); !got.Equal(day.AddDate(0, 0, 1)) {
		t.Fatalf("next wake after escalation = %v, want end of due day", got)
	}
}

func TestTodoProjectionStepSLAGolden(t *testing.T) {
	since := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	deadline := since.Add(12 * time.Hour)
	parent := Facts{ID: "todo_parent", CreatedAt: since, UpdatedAt: since, PendingReviewSLAHours: 12, Steps: []Facts{{
		ID: "todo_step", CreatedAt: since, UpdatedAt: since, PendingReviewSLADisabled: true,
		Supervision: &Supervision{State: reviewPending, PendingSince: &since},
	}}}
	for _, canonical := range []*assistantwire.TodoDisplayState{nil, {Section: "todo", Lifecycle: "open", ExecutionState: "idle"}} {
		parent.Canonical = canonical
		if before := View(parent, deadline.Add(-time.Nanosecond)); before.Section != assistantwire.TodoListSectionWorking {
			t.Fatalf("step did not inherit the parent's quiet window: %+v", before)
		}
		if wake := NextReadBoundary(&parent, since); !wake.Equal(deadline) {
			t.Fatalf("step wake = %v, want %v", wake, deadline)
		}
		want := assistantwire.TodoListSectionNeedsYou
		if canonical != nil {
			want = assistantwire.TodoListSectionTodo
		}
		if at := View(parent, deadline); at.Section != want {
			t.Fatalf("parent with state %+v at step deadline: %+v, want %s", canonical, at, want)
		}
		if !parent.Steps[0].PendingReviewSLADisabled || parent.Steps[0].PendingReviewSLAHours != 0 {
			t.Fatal("rollup mutated the step's own SLA")
		}
	}
}

func TestProjectionPendingReviewSLAPreferences(t *testing.T) {
	base := time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)
	makeFacts := func(hours int, disabled bool) Facts {
		since := base
		return Facts{
			ID:                       "todo_pr_sla",
			Title:                    "Pending review task",
			CreatedAt:                base.Add(-time.Hour),
			UpdatedAt:                base,
			PendingReviewSLAHours:    hours,
			PendingReviewSLADisabled: disabled,
			Supervision: &Supervision{
				State:        reviewPending,
				Supervisor:   "conv_sup",
				PendingSince: &since,
				UpdatedAt:    base,
			},
		}
	}

	// SLA=0 (disabled): surfaces immediately to needs_you.
	imm := View(makeFacts(0, true), base.Add(time.Second))
	if imm.Section != assistantwire.TodoListSectionNeedsYou || imm.Reason != assistantwire.TodoReasonOwnerDecides {
		t.Fatalf("SLA=0 view = %+v, want needs_you/owner_decides", imm)
	}

	// SLA=12/24/48h: quiet in working before deadline, escalates to needs_you at deadline.
	for _, hours := range []int{12, 24, 48} {
		f := makeFacts(hours, false)
		before := View(f, base.Add(time.Duration(hours)*time.Hour-time.Minute))
		if before.Section != assistantwire.TodoListSectionWorking || before.Reason != assistantwire.TodoReasonPersonaWorking {
			t.Fatalf("SLA=%dh before deadline: got %+v, want working/persona_working", hours, before)
		}
		wantChange := base.Add(time.Duration(hours) * time.Hour)
		if !before.NextChangeAt.Equal(wantChange) {
			t.Fatalf("SLA=%dh next_change_at = %v, want %v", hours, before.NextChangeAt, wantChange)
		}
		at := View(f, wantChange)
		if at.Section != assistantwire.TodoListSectionNeedsYou || at.Reason != assistantwire.TodoReasonOwnerDecides {
			t.Fatalf("SLA=%dh at deadline: got %+v, want needs_you/owner_decides", hours, at)
		}
	}
}

func TestProjectionCanWaitSLAPreferences(t *testing.T) {
	base := time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)
	makeFacts := func(hours int, disabled bool) Facts {
		return Facts{
			ID:                 "todo_cw_sla",
			Title:              "Can-wait decision task",
			CreatedAt:          base.Add(-time.Hour),
			UpdatedAt:          base,
			CanWaitSLAHours:    hours,
			CanWaitSLADisabled: disabled,
			Ask: &Ask{
				Outcome:     outcomeDecide,
				Verdict:     "decide",
				Question:    "Pick color?",
				AskedAt:     base,
				ForBriefing: true,
			},
		}
	}

	// SLA=0 (disabled): never auto-escalates even after 200h.
	never := View(makeFacts(0, true), base.Add(200*time.Hour))
	if never.Section != assistantwire.TodoListSectionNeedsYou || !never.CanWait {
		t.Fatalf("SLA=0 can_wait = %+v, want needs_you with deferred urgency", never)
	}
	if !never.NextChangeAt.IsZero() {
		t.Fatalf("SLA=0 can_wait next_change_at = %v, want zero", never.NextChangeAt)
	}

	// SLA=24/48/72h: stays visible and loses deferred urgency at the deadline.
	for _, hours := range []int{24, 48, 72} {
		f := makeFacts(hours, false)
		before := View(f, base.Add(time.Duration(hours)*time.Hour-time.Minute))
		if before.Section != assistantwire.TodoListSectionNeedsYou || !before.CanWait {
			t.Fatalf("SLA=%dh before deadline: got %+v, want needs_you with deferred urgency", hours, before)
		}
		wantChange := base.Add(time.Duration(hours) * time.Hour)
		if !before.NextChangeAt.Equal(wantChange) {
			t.Fatalf("SLA=%dh next_change_at = %v, want %v", hours, before.NextChangeAt, wantChange)
		}
		at := View(f, wantChange)
		if at.Section != assistantwire.TodoListSectionNeedsYou || at.CanWait {
			t.Fatalf("SLA=%dh at deadline: got %+v, want needs_you (CanWait=false)", hours, at)
		}
	}
}

func TestProjectionCanWaitAging(t *testing.T) {
	askedAt := testNow
	base := Facts{
		ID:        "todo_can_wait_sla",
		Title:     "Pick rollout window",
		CreatedAt: askedAt.Add(-time.Hour),
		UpdatedAt: askedAt,
		Origin:    "conv_main",
		Ask: &Ask{
			Outcome:     outcomeDecide,
			Verdict:     reviewNeedsUser,
			AskedAt:     askedAt,
			Question:    "Ship today or tomorrow?",
			Recommend:   "Tomorrow",
			ForBriefing: true,
			Options: []assistantwire.OwnerAskOption{
				{Label: "Today", LeadsTo: "Faster"},
				{Label: "Tomorrow", LeadsTo: "Safer"},
			},
		},
	}

	wantAgeAt := askedAt.Add(48 * time.Hour).UTC()

	for _, tc := range []struct {
		name string
		at   time.Time
	}{
		{"12h", askedAt.Add(12 * time.Hour)},
		{"just_before_48h", askedAt.Add(48*time.Hour - time.Second)},
	} {
		v := View(base, tc.at)
		if v.Phase != assistantwire.TodoPhaseNeedsYou || v.Section != assistantwire.TodoListSectionNeedsYou || !v.CanWait {
			t.Fatalf("%s: got phase=%q section=%q can_wait=%t, want needs_you/needs_you/true", tc.name, v.Phase, v.Section, v.CanWait)
		}
		if len(v.Asks) != 1 || !v.Asks[0].CanWait {
			t.Fatalf("%s: asks=%+v, want single can_wait ask", tc.name, v.Asks)
		}
		if !v.NextChangeAt.Equal(wantAgeAt) {
			t.Fatalf("%s: next_change_at=%v, want %v", tc.name, v.NextChangeAt, wantAgeAt)
		}
		if counts := Counts([]Facts{base}, []assistantwire.TodoSummary{v}); counts.NeedsYou != 1 {
			t.Fatalf("%s: needs_you=%d, want 1", tc.name, counts.NeedsYou)
		}
	}

	for _, tc := range []struct {
		name string
		at   time.Time
	}{
		{"at_48h", askedAt.Add(48 * time.Hour)},
		{"after_48h", askedAt.Add(49 * time.Hour)},
	} {
		v := View(base, tc.at)
		if v.Phase != assistantwire.TodoPhaseNeedsYou || v.Section != assistantwire.TodoListSectionNeedsYou || v.Reason != assistantwire.TodoReasonOwnerDecides || v.CanWait {
			t.Fatalf("%s: got phase=%q section=%q reason=%q can_wait=%t, want needs_you/needs_you/owner_decides/false", tc.name, v.Phase, v.Section, v.Reason, v.CanWait)
		}
		if len(v.Asks) != 1 || v.Asks[0].CanWait {
			t.Fatalf("%s: asks=%+v, want single active ask with can_wait=false", tc.name, v.Asks)
		}
		if counts := Counts([]Facts{base}, []assistantwire.TodoSummary{v}); counts.NeedsYou != 1 {
			t.Fatalf("%s: needs_you=%d, want 1", tc.name, counts.NeedsYou)
		}
	}
}

// A due day whose midnight does not exist (America/Havana 2025-03-09 00:00 -> 01:00) starts at the jump, not at 23:00
// the evening before: the due end, the due day and NextReadBoundary all land on the real boundary.
func TestDueMomentsMidnightGap(t *testing.T) {
	loc, err := time.LoadLocation("America/Havana")
	if err != nil {
		t.Skip("no zone data:", err)
	}
	now := time.Date(2025, 3, 9, 4, 30, 0, 0, time.UTC) // 2025-03-08 23:30 EST
	day8 := Facts{ID: "a", DueDate: "2025-03-08", Loc: loc}
	day9 := Facts{ID: "b", DueDate: "2025-03-09", Loc: loc}
	at8, dayAt8, allDay, ok := DueMoments(&day8)
	if !ok || !allDay || !at8.Equal(time.Date(2025, 3, 9, 5, 0, 0, 0, time.UTC)) || !dayAt8.Equal(time.Date(2025, 3, 8, 5, 0, 0, 0, time.UTC)) {
		t.Fatalf("due 2025-03-08: at %v day %v allDay %v ok %v", at8, dayAt8, allDay, ok)
	}
	at9, dayAt9, allDay, ok := DueMoments(&day9)
	if !ok || !allDay || !at9.Equal(time.Date(2025, 3, 10, 4, 0, 0, 0, time.UTC)) || !dayAt9.Equal(time.Date(2025, 3, 9, 5, 0, 0, 0, time.UTC)) {
		t.Fatalf("due 2025-03-09: at %v day %v allDay %v ok %v", at9, dayAt9, allDay, ok)
	}
	if got := NextReadBoundary(&day9, now); !got.Equal(dayAt9) {
		t.Errorf("NextReadBoundary = %v, want the start of the due day %v", got, dayAt9)
	}
}
