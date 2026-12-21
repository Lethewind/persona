package bgjob

import (
	"context"
	"regexp"
	"strings"
	"testing"
	"time"

	w "github.com/nwverse/persona/server/internal/bgjobwire"
)

func TestDigestAcceptsAnInFlightStallChainTransition(t *testing.T) {
	opened := time.Now().Add(-10 * time.Minute)
	f := &fixture{}
	f.j = w.Job{ID: "job_chain", SupervisorID: "lead", Title: "Example", Enabled: true,
		IncidentSeq: 2, AlertState: "stalled", ObservedState: w.StateUnavailable,
		ReasonCode: "resting_overdue", IncidentOpenedAt: &opened}
	wake := w.Wake{JobID: f.j.ID, Supervisor: f.j.SupervisorID, IncidentSeq: 2, AlertState: "resting_overdue"}
	if entry, valid, retry := DigestEntry(context.Background(), f, wake, Alert, "lead", ""); !valid || retry {
		t.Fatalf("resting_overdue wake was rejected after latch transition: entry=%+v retry=%t", entry, retry)
	}
}

func TestDigestDurationWordingAndLatestReason(t *testing.T) {
	now := time.Now()
	opened := now.Add(-30 * time.Minute)
	stopped := now.Add(-20 * time.Minute)
	cases := []struct {
		name      string
		alert     string
		observed  w.JobState
		want      string
		wantSince *time.Time
		notWant   string
	}{
		{name: "waiting confirmation", alert: "waiting_confirmation", observed: w.StateWaitingConfirmation,
			want: "waiting for confirmation for", wantSince: &opened, notWant: "stopped for"},
		{name: "running stalled", alert: "stalled", observed: w.StateRunning,
			want: "stalled for", wantSince: &opened, notWant: "stopped for"},
		{name: "failed", alert: "failed", observed: w.StateFailed,
			want: "failed for", wantSince: &stopped, notWant: "stopped for"},
		{name: "paused", alert: "paused", observed: w.StatePaused,
			want: "stopped for", wantSince: &stopped},
		{name: "unavailable", alert: "stalled", observed: w.StateUnavailable,
			want: "stopped for", wantSince: &stopped, notWant: "stalled for"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := &fixture{}
			f.j = w.Job{ID: "job_duration", SupervisorID: "lead", Title: "Example", Enabled: true,
				IncidentSeq: 1, AlertState: tc.alert, ObservedState: tc.observed,
				ReasonCode: "episode_reason", LatestReasonCode: "latest_detail",
				IncidentOpenedAt: &opened, StoppedAt: &stopped, UpdatedAt: now}
			wake := w.Wake{JobID: f.j.ID, Supervisor: f.j.SupervisorID, IncidentSeq: 1, AlertState: tc.alert}
			entry, valid, retry := DigestEntry(context.Background(), f, wake, Alert, "lead", "")
			if !valid || retry {
				t.Fatalf("DigestEntry valid=%t retry=%t", valid, retry)
			}
			pattern := regexp.MustCompile(regexp.QuoteMeta(tc.want) + ` \d+ minutes`)
			if !pattern.MatchString(entry.Detail) {
				t.Fatalf("detail lacks %q duration: %s", tc.want, entry.Detail)
			}
			if tc.notWant != "" && strings.Contains(entry.Detail, tc.notWant) {
				t.Fatalf("detail used misleading %q: %s", tc.notWant, entry.Detail)
			}
			if wording, since := incidentDuration(f.j); wording != tc.want || since == nil || !since.Equal(*tc.wantSince) {
				t.Fatalf("incidentDuration = %q, %v; want %q, %v", wording, since, tc.want, tc.wantSince)
			}
			if tc.alert == "stalled" && (!strings.Contains(entry.Detail, "episode_reason=episode_reason") ||
				!strings.Contains(entry.Detail, "latest_reason=latest_detail")) {
				t.Fatalf("stalled digest lacks separate episode/latest reasons: %s", entry.Detail)
			}
		})
	}
}
