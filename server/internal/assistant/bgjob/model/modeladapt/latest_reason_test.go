package modeladapt

import (
	"testing"
	"time"

	w "github.com/nwverse/persona/server/internal/bgjobwire"
)

func TestLatestReasonDoesNotLeakAcrossRecoveryAndANewIncident(t *testing.T) {
	now := time.Date(2030, 1, 2, 10, 30, 0, 0, time.UTC)
	opened := now.Add(-30 * time.Minute)
	j := w.Job{UpdatedAt: now, ObservedState: w.StateUnavailable, AlertState: "stalled", ReasonCode: "stalled",
		LatestReasonCode: "old_outage_detail", IncidentSeq: 3, IncidentOpenedAt: &opened,
		LastCursor: "before", RequireCursorMove: true, StepTimeoutSec: 900, MaxRestSec: 86400, PollIntervalSec: 60}
	recovered := Observe(j, w.JobSnapshot{State: w.StateRunning, ReasonCode: "running", Cursor: "after"})
	if recovered.AlertState != "healthy" || recovered.IncidentOpenedAt != nil {
		t.Fatalf("episode did not recover: %+v", recovered)
	}
	if recovered.LatestReasonCode != "running" {
		t.Fatalf("recovery inherited stale diagnostic: %q", recovered.LatestReasonCode)
	}

	recovered.UpdatedAt = now.Add(time.Minute)
	fresh := Observe(recovered, w.JobSnapshot{State: w.StateFailed})
	if fresh.IncidentSeq != 4 || fresh.LatestReasonCode != "" {
		t.Fatalf("new incident inherited the previous diagnostic: seq=%d latest=%q", fresh.IncidentSeq, fresh.LatestReasonCode)
	}
}

func TestRestingOverdueToUnavailableKeepsTheSameChainEpisode(t *testing.T) {
	now := time.Date(2030, 1, 2, 10, 30, 0, 0, time.UTC)
	resume := now.Add(-20 * time.Minute)
	opened := now.Add(-10 * time.Minute)
	escalated := now.Add(-2 * time.Minute)
	j := w.Job{UpdatedAt: now, ObservedState: w.StateResting, AlertState: "resting_overdue",
		ReasonCode: "resting_overdue", IncidentSeq: 4, IncidentKey: "episode-4",
		IncidentOpenedAt: &opened, EscalatedAt: &escalated, NotifyCount: 1,
		ResumeAt: &resume, StepTimeoutSec: 900, MaxRestSec: 86400, PollIntervalSec: 60}
	got := Observe(j, w.JobSnapshot{State: w.StateUnavailable, ReasonCode: "extension_unavailable"})
	if got.AlertState != "stalled" || got.ReasonCode != "resting_overdue" || got.LatestReasonCode != "extension_unavailable" {
		t.Fatalf("unexpected transition diagnostics: %+v", got)
	}
	if got.IncidentSeq != 4 || got.IncidentKey != "episode-4" || got.IncidentOpenedAt == nil ||
		!got.IncidentOpenedAt.Equal(opened) || got.EscalatedAt == nil || !got.EscalatedAt.Equal(escalated) ||
		got.NotifyCount != 1 {
		t.Fatalf("overdue→unavailable reset the existing incident clock: %+v", got)
	}
}

func TestLatchedStalledDiagnosticAdvancesWithoutChangingEpisode(t *testing.T) {
	now := time.Date(2030, 1, 2, 10, 30, 0, 0, time.UTC)
	opened := now.Add(-30 * time.Minute)
	escalated := now.Add(-10 * time.Minute)
	notified := now.Add(-5 * time.Minute)
	acked := now.Add(-4 * time.Minute)
	j := w.Job{UpdatedAt: now, ObservedState: w.StateRunning, AlertState: "stalled", ReasonCode: "stalled",
		LatestReasonCode: "extension_unavailable", IncidentSeq: 7, IncidentKey: "episode-7",
		IncidentOpenedAt: &opened, EscalatedAt: &escalated, LastNotifiedAt: &notified, NotifyCount: 2,
		AckedAt: &acked, StepTimeoutSec: 900, MaxRestSec: 86400, PollIntervalSec: 60}

	got := Observe(j, w.JobSnapshot{State: w.StateUnavailable, ReasonCode: "driver_self_stop:asked"})
	if got.AlertState != "stalled" || got.ReasonCode != "stalled" {
		t.Fatalf("episode reason changed: alert=%q reason=%q", got.AlertState, got.ReasonCode)
	}
	if got.LatestReasonCode != "driver_self_stop:asked" {
		t.Fatalf("latest diagnostic = %q", got.LatestReasonCode)
	}
	if got.IncidentSeq != 7 || got.IncidentKey != "episode-7" || got.IncidentOpenedAt == nil ||
		!got.IncidentOpenedAt.Equal(opened) || got.EscalatedAt == nil || !got.EscalatedAt.Equal(escalated) ||
		got.NotifyCount != 2 || got.LastNotifiedAt == nil || !got.LastNotifiedAt.Equal(notified) ||
		got.AckedAt == nil || !got.AckedAt.Equal(acked) {
		t.Fatalf("latched episode identity, clock or acknowledgement changed: %+v", got)
	}

	got.UpdatedAt = now.Add(time.Minute)
	again := Observe(got, w.JobSnapshot{State: w.StateUnavailable, ReasonCode: "stop_file"})
	if again.LatestReasonCode != "stop_file" || again.ReasonCode != "stalled" || again.IncidentSeq != 7 ||
		again.IncidentOpenedAt == nil || !again.IncidentOpenedAt.Equal(opened) {
		t.Fatalf("second diagnostic update changed the episode: %+v", again)
	}
	again.UpdatedAt = now.Add(2 * time.Minute)
	empty := Observe(again, w.JobSnapshot{State: w.StateUnavailable})
	if empty.LatestReasonCode != "stop_file" || empty.IncidentSeq != 7 {
		t.Fatalf("empty diagnostic must persist only within the same episode: %+v", empty)
	}
}
