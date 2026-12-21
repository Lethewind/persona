package supervisequeue

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func deadlineObservation() Observation {
	return ObserveStall("sample", "overdue@first", StuckOverdue, "lead", "", 0, 0, time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC), time.Time{})
}

func restartIncidents(t *testing.T, m Incidents) Incidents {
	t.Helper()
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var restored Incidents
	if err := json.Unmarshal(raw, &restored); err != nil {
		t.Fatal(err)
	}
	return restored
}

func TestDeadlineFollowupSurvivesRestartsAndPastEdits(t *testing.T) {
	o := deadlineObservation()
	start := o.now
	var m Incidents
	var escalation, last string
	for _, step := range []struct {
		elapsed time.Duration
		want    int
	}{
		{0, wake},
		{29 * time.Minute, quiet},
		{30 * time.Minute, escalate},
		{31 * time.Minute, quiet},
		{2*time.Hour - time.Second, quiet},
		{2 * time.Hour, wake},
		{2 * time.Hour, quiet},
		{3 * time.Hour, quiet},
		{8*time.Hour - time.Second, quiet},
		{8 * time.Hour, wake},
		{26 * time.Hour, wake},
		{26*time.Hour + time.Minute, quiet},
	} {
		o.now = start.Add(step.elapsed)
		o.minutes = int(step.elapsed.Minutes())
		o.detail = StuckTaskDetail(o.cause, o.minutes, "", "")
		got, changed := m.Sweep([]Observation{o}, nil, nil, "main", 30*time.Minute, 1)
		if step.want == quiet {
			if len(got) != 0 || changed {
				t.Fatalf("unexpected change at %s: %+v", step.elapsed, got)
			}
			continue
		}
		if !changed || len(got) != 1 || got[0].escalation != (step.want == escalate) || got[0].incident.Detail != o.detail {
			t.Fatalf("at %s: %+v", step.elapsed, got)
		}
		n := got[0]
		if !n.escalation {
			if !OverdueSignal(n.incident.Key) || last == n.incident.Key || !n.incident.ReceivedAt.IsZero() {
				t.Fatalf("reused receipt: %+v", n)
			}
			last = n.incident.Key
			m[o.task].ReceivedAt = o.now.Add(time.Minute)
		} else {
			escalation = "escalated@" + last
			if !OverdueSignal(escalation) || !n.incident.ReceivedAt.Equal(start.Add(time.Minute)) || !strings.Contains(n.incident.Detail, "30 minutes") {
				t.Fatalf("missing context: %+v", n)
			}
		}
		m = restartIncidents(t, m)
		if escalation != "" && !m[o.task].MatchesEscalation(escalation) {
			t.Fatal("a repeat invalidated the deferred escalation")
		}
		o.key = "overdue@earlier"
	}
}

func TestDeadlineResetAndSuppression(t *testing.T) {
	o := deadlineObservation()
	var m Incidents
	sweep := func(want int) {
		t.Helper()
		got, _ := m.Sweep([]Observation{o}, nil, nil, "main", time.Hour, 1)
		if want == quiet && len(got) != 0 || want != quiet && (len(got) != 1 || got[0].escalation != (want == escalate)) {
			t.Fatalf("want %v, got %+v", want, got)
		}
	}
	sweep(wake)
	old := m[o.task].Key
	o.now = o.now.Add(time.Hour)
	o.progress = o.now
	sweep(quiet)
	if got, changed := m.Sweep(nil, nil, map[string]bool{o.task: true}, "main", time.Hour, 1); changed || len(got) != 0 || m[o.task] == nil {
		t.Fatal("temporary hold lost the cycle")
	}
	o.now = o.now.Add(time.Hour)
	sweep(wake)
	o.now = o.now.Add(time.Hour)
	sweep(escalate)
	if !m.ForgetDeadline(o.task) || m.ForgetDeadline(o.task) {
		t.Fatal("future edit did not end exactly one cycle")
	}
	m = restartIncidents(t, m)
	o.now = o.now.Add(time.Minute)
	sweep(wake)
	if i := m[o.task]; i.Repeated || i.Key == old || !i.EscalatedAt.IsZero() || i.MatchesEscalation("escalated@"+old) {
		t.Fatalf("old cycle survived: %+v", i)
	}
	if got, changed := m.Sweep(nil, nil, nil, "main", time.Hour, 1); !changed || len(got) != 0 || len(m) != 0 {
		t.Fatal("closed task retained")
	}
}

func TestDeadlineRequiresDistinctRecipientAndBudget(t *testing.T) {
	for _, main := range []string{"", "lead", "main"} {
		o := deadlineObservation()
		peer := o
		peer.task = "peer"
		var m Incidents
		for pass := 0; pass < 2; pass++ {
			got, _ := m.Sweep([]Observation{o, peer}, nil, nil, main, time.Hour, 1)
			if len(got) != 1 || got[0].escalation {
				t.Fatalf("wake budget: %+v", got)
			}
		}
		o.now = o.now.Add(time.Hour)
		peer.now = o.now
		got, _ := m.Sweep([]Observation{o, peer}, nil, nil, main, time.Hour, 1)
		if main == "main" {
			if len(got) != 1 || !got[0].escalation || !m[peer.task].EscalatedAt.IsZero() {
				t.Fatalf("escalation budget: %+v", got)
			}
		} else if len(got) != 0 {
			t.Fatalf("escalated without a distinct recipient: %+v", got)
		}
	}
}

func TestLegacyDeadlineAndOtherStretches(t *testing.T) {
	o := deadlineObservation()
	var m Incidents
	if err := json.Unmarshal([]byte(`{"sample":{"key":"overdue@legacy","cause":"overdue","supervisor":"lead","woke_at":"2026-01-01T10:00:00Z","escalated_at":"2026-01-01T10:30:00Z"}}`), &m); err != nil {
		t.Fatal(err)
	}
	o.now = o.now.Add(2 * time.Hour)
	got, _ := m.Sweep([]Observation{o}, nil, nil, "main", time.Hour, 1)
	if len(got) != 1 || got[0].escalation || !got[0].incident.MatchesEscalation("escalated@overdue@legacy") {
		t.Fatalf("lost legacy evidence: %+v", got)
	}
	o.key, o.cause = "stopped@sample", StuckStopped
	m.Sweep([]Observation{o}, nil, nil, "main", time.Hour, 1)
	if m.ForgetDeadline(o.task) || OverdueSignal(o.key) {
		t.Fatal("deadline reset touched another cause")
	}
	o.now = o.now.Add(10 * time.Hour)
	got, _ = m.Sweep([]Observation{o}, nil, nil, "main", time.Hour, 1)
	if len(got) != 1 || !got[0].escalation {
		t.Fatalf("other causes must not repeat: %+v", got)
	}
}

func TestDeadlineRetryFloorSurvivesHoldLoss(t *testing.T) {
	now := deadlineObservation().now
	for _, busy := range []string{"", "main"} {
		var hold Hold
		var floor time.Time
		for _, gap := range []time.Duration{HoldMin, 2 * HoldMin, 4 * HoldMin, HoldMax, HoldMax} {
			hold, floor = hold.DeferDeadline(now, floor, busy)
			if !floor.Equal(now.Add(gap)) || !(Hold{}).Due(floor).Equal(floor) {
				t.Fatalf("lost retry floor for %q at %v", busy, now)
			}
			now = floor
		}
	}
}

func TestDeadlineHoldsOnlyPreserveDeadlineIncidents(t *testing.T) {
	for _, cause := range []string{StuckOverdue, StuckStopped, StuckNoProgress, StuckNotStarted} {
		m := Incidents{"held": {Cause: cause}, "unread": {Cause: cause}}
		got, changed := m.Sweep(nil, map[string]bool{"unread": true}, map[string]bool{"held": true}, "main", time.Hour, 1)
		if len(got) > 0 || m["unread"] == nil || (m["held"] != nil) != (cause == StuckOverdue) || changed != (cause != StuckOverdue) {
			t.Fatalf("incorrect retention for %s: %+v", cause, m)
		}
	}
}

func TestDeadlineTransferPreservesEscalationAndRespectsBudget(t *testing.T) {
	var m Incidents
	o := deadlineObservation()
	sweep := func(budget int) []Notice {
		got, _ := m.Sweep([]Observation{o}, nil, nil, "main", time.Hour, budget)
		return got
	}
	sweep(1)
	o.now = o.now.Add(time.Hour)
	sweep(1)
	key := m[o.task].EscalationKey
	if key == "" {
		t.Fatal("missing escalation")
	}
	o.now = o.now.Add(time.Minute)
	o.supervisor = "next"
	if got := sweep(0); len(got) != 0 || m[o.task].Supervisor != "lead" {
		t.Fatal("transfer consumed without budget")
	}
	got := sweep(1)
	if len(got) != 1 || got[0].escalation || m[o.task].Supervisor != "next" || m[o.task].EscalationKey != key || m[o.task].EscalatedAt.IsZero() {
		t.Fatalf("lost transfer or original escalation: %+v", got)
	}
	m = restartIncidents(t, m)
	o.now = o.now.Add(time.Hour)
	if len(sweep(1)) != 0 {
		t.Fatal("duplicate escalation after transfer")
	}
}
