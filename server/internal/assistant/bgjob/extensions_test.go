package bgjob

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	w "github.com/nwverse/persona/server/internal/bgjobwire"
	"github.com/nwverse/persona/server/internal/connector"
)

type pausedProbe struct{ until time.Time }

func (p pausedProbe) Error() string         { return "probe_backoff" }
func (p pausedProbe) RetryAfter() time.Time { return p.until }

type jobFleet struct {
	*fixture
	jobs              []w.Job
	hints             chan w.JobHint
	scans, hintWrites atomic.Int64
	scoped            bool
}

func (f *jobFleet) JobStore() Store            { return f }
func (f *jobFleet) JobHints() <-chan w.JobHint { return f.hints }
func (f *jobFleet) DueSupervisedJobs(_ context.Context, now time.Time, _ string) ([]w.Job, error) {
	f.scans.Add(1)
	var due []w.Job
	for _, j := range f.jobs {
		if j.Enabled && !j.NextPollAt.After(now) {
			due = append(due, j)
		}
	}
	return due, nil
}
func (f *jobFleet) SaveSupervisedJob(_ context.Context, j w.Job) error {
	for i, v := range f.jobs {
		if v.ID == j.ID && v.Revision == j.Revision {
			j.Revision++
			f.jobs[i] = j
			return nil
		}
	}
	return errors.New("revision mismatch")
}
func (f *jobFleet) WakeSupervisedJobs(_ context.Context, h w.JobHint) error {
	f.hintWrites.Add(1)
	for i, j := range f.jobs {
		if j.ProbeTarget == string(h.ExtensionID) && j.ProbeSpec.JobKey == h.JobKey {
			f.jobs[i].NextPollAt = time.Now()
		}
	}
	return nil
}
func (f *jobFleet) ProbeJob(ctx context.Context, id string, spec w.ProbeSpec) (w.JobSnapshot, error) {
	main, guest, ok := connector.ToolCallScopeOf(ctx)
	f.scoped = ok && main && !guest
	return f.fixture.ProbeJob(ctx, id, spec)
}
func fleet(t *testing.T, n int) (Module, *jobFleet) {
	t.Helper()
	_, base := registered(t)
	f := &jobFleet{fixture: base, hints: make(chan w.JobHint, 64)}
	for _, key := range []string{"a", "b"}[:n] {
		j := base.j
		j.ID = w.JobID(key)
		j.ProbeKind = "extension_rpc"
		j.ProbeTarget = "demo"
		j.ProbeSpec = w.ProbeSpec{JobKey: key}
		j.NextPollAt = time.Now()
		f.jobs = append(f.jobs, j)
		f.snapshots = append(f.snapshots, w.JobSnapshot{JobKey: key, State: w.StateRunning, Cursor: "one"})
	}
	var b Binding
	b.Bind(f)
	return WithExtensions(f, f, &b), f
}

func TestJobsBatchTimeoutAlertsEveryJob(t *testing.T) {
	m, f := fleet(t, 2)
	start := f.jobs[0].NextPollAt.Add(time.Second)
	f.readErr = context.DeadlineExceeded
	for i := range 3 {
		now := start.Add(time.Duration(i) * time.Minute)
		if i == 2 {
			f.readErr = pausedProbe{now.Add(10 * time.Minute)}
		}
		m.round(t.Context(), "", now, false)
		if f.reads != i+1 {
			t.Fatalf("reads=%d after round %d", f.reads, i)
		}
	}
	if len(f.wakes) != 2 || f.wakes[0].JobID == f.wakes[1].JobID {
		t.Fatal(f.wakes)
	}
	for _, j := range f.jobs {
		if j.AlertState != "probe_error" || j.ConsecutiveProbeErr != 3 || j.IncidentOpenedAt == nil {
			t.Fatal(j)
		}
	}
}

func TestJobsBackoffEscalatesAndRecovers(t *testing.T) {
	m, f := fleet(t, 1)
	start := f.jobs[0].NextPollAt
	f.readErr = context.DeadlineExceeded
	for i := range 2 {
		m.round(t.Context(), "", start.Add(time.Duration(i)*time.Minute), false)
	}
	opened := start.Add(2 * time.Minute)
	tick := func(at time.Time) {
		f.jobs[0].NextPollAt = at
		m.round(t.Context(), "", at, false)
	}
	f.readErr = pausedProbe{opened.Add(10 * time.Minute)}
	tick(opened)
	incident := f.jobs[0].IncidentKey
	if incident == "" || len(f.wakes) != 1 {
		t.Fatal(f.jobs)
	}
	tick(opened.Add(time.Minute))
	if j := f.jobs[0]; j.AlertState != "probe_error" || j.IncidentKey != incident || j.ConsecutiveProbeErr != 3 || !j.NextPollAt.Equal(opened.Add(10*time.Minute)) {
		t.Fatal(j)
	}
	f.readErr = pausedProbe{opened.Add(35 * time.Minute)}
	tick(opened.Add(25 * time.Minute))
	if !f.jobs[0].NextPollAt.Equal(opened.Add(30 * time.Minute)) {
		t.Fatal(f.jobs)
	}
	m.round(t.Context(), "", opened.Add(30*time.Minute), false)
	if f.jobs[0].EscalatedAt == nil || f.kinds[len(f.kinds)-1] != Escalated || f.targets[len(f.targets)-1] != "main" {
		t.Fatal(f.jobs, f.kinds, f.targets)
	}
	f.readErr = nil
	m.round(t.Context(), "", opened.Add(35*time.Minute), false)
	if j := f.jobs[0]; j.IncidentKey != "" || j.AlertState != "healthy" || j.ConsecutiveProbeErr != 0 || j.ObservedState != w.StateRunning {
		t.Fatal(j)
	}
}

func TestJobsChangedLoop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, f := fleet(t, 1)
		f.jobs[0].NextPollAt = time.Now().Add(time.Hour)
		m.extensions.Bind(nil)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go m.loop(ctx)
		synctest.Wait()
		if f.scans.Load() != 1 || f.reads != 0 {
			t.Fatal(f.scans.Load(), f.reads)
		}
		for range 32 {
			f.hints <- w.JobHint{ExtensionID: "demo", JobKey: "a"}
		}
		m.extensions.Bind(f)
		<-time.After(5 * time.Second)
		synctest.Wait()
		if f.hintWrites.Load() != 1 || f.scans.Load() != 3 || f.reads != 1 || f.jobs[0].ObservedState != w.StateRunning || len(f.wakes) > 0 {
			t.Fatal(f.hintWrites.Load(), f.scans.Load(), f.reads, f.jobs)
		}
	})
}

func TestJobsExtensionStallAndRest(t *testing.T) {
	for _, state := range []w.JobState{w.StateRunning, w.StateResting} {
		m, f := fleet(t, 1)
		now := f.jobs[0].NextPollAt
		want := "stalled"
		if state == w.StateResting {
			want = "resting_overdue"
			resume := now.Add(time.Minute)
			f.snapshots[0].State = state
			f.snapshots[0].ResumeAt = &resume
		}
		m.round(t.Context(), "", now, false)
		m.round(t.Context(), "", now.Add(17*time.Minute), false)
		if j := f.jobs[0]; j.AlertState != want || len(f.wakes) != 1 {
			t.Fatal(j, f.wakes)
		}
		m.round(t.Context(), "", now.Add(47*time.Minute), false)
		if f.jobs[0].EscalatedAt == nil || f.targets[len(f.targets)-1] != "main" || f.reads != 4 {
			t.Fatal(f.jobs, f.targets, f.reads)
		}
	}
}

func TestJobsToolScopeRevocationAndCursor(t *testing.T) {
	m, f := fleet(t, 1)
	j := &f.jobs[0]
	j.ProbeKind = "extension_read_tool"
	j.ProbeSpec.Tool = "sync_status"
	f.snapshots[0].Cursor = "Bearer abcdefghijklmnopqrstuvwxyz"
	m.round(t.Context(), "", j.NextPollAt, false)
	if !f.scoped || j.LastCursor != "[redacted]" {
		t.Fatal(f.scoped, j)
	}
	f.snapshots[0].Cursor = strings.Repeat("x", 300)
	m.round(t.Context(), "", j.NextPollAt, false)
	if len(j.LastCursor) != 256 {
		t.Fatal(j)
	}
	f.private = true
	m.round(t.Context(), "", j.NextPollAt, false)
	if j.Enabled || f.reads != 2 {
		t.Fatal(j, f.reads)
	}
}
func TestJobsInvalidRegistration(t *testing.T) {
	m, f := fleet(t, 1)
	f.caller.MainSpace = true
	for _, spec := range []string{`{"job_key":"one","probe_args":{}}`, `{"job_key":"one","tool":"search"}`, `{"job_key":"one","tool":"sync_status","probe_args":{"x":"` + strings.Repeat("a", 2048) + `"}}`} {
		kind := "extension_rpc"
		if strings.Contains(spec, "tool") {
			kind = "extension_read_tool"
		}
		args := json.RawMessage(`{"title":"Sync","probe_kind":"` + kind + `","probe_target":"demo","probe_spec":` + spec + `}`)
		if _, err := m.call(t.Context(), "bgjob_register", args); !errors.Is(err, errInvalid) || f.reads != 0 {
			t.Fatal(err)
		}
	}
	f.snapshots[0].State = w.StateUnavailable
	if _, err := m.call(t.Context(), "bgjob_register", json.RawMessage(`{"title":"Sync","probe_kind":"extension_rpc","probe_target":"demo","probe_spec":{"job_key":"a"}}`)); err == nil || err.Error() != "unavailable" {
		t.Fatal(err)
	}
}
