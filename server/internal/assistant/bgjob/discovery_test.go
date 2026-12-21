package bgjob

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistant/bgjob/model/modeladapt"
	w "github.com/nwverse/persona/server/internal/bgjobwire"
)

type discoveryFleet struct {
	*reconcileFixture
	providers []string
}

func (f *discoveryFleet) JobProviders() []string { return f.providers }

func (f *reconcileFixture) SupervisedJobByDedupKey(_ context.Context, key string) (w.Job, error) {
	for _, j := range f.jobs {
		if j.DedupKey == key {
			return j, nil
		}
	}
	return w.Job{}, pgx.ErrNoRows
}

func discoveryModule(f *reconcileFixture, providers ...string) *Module {
	fleet := &discoveryFleet{reconcileFixture: f, providers: providers}
	var binding Binding
	binding.Bind(fleet)
	m := New(f, f)
	m.extensions = &binding
	return &m
}

func TestLongRunningDiscoveryEnrollsOnceAndPreservesExistingRows(t *testing.T) {
	now := time.Date(2030, 2, 3, 10, 0, 0, 0, time.UTC)
	f := newReconcileFixture()
	f.fixture.snapshots = []w.JobSnapshot{
		{JobKey: "job-a", State: w.StateRunning, LongRunning: true},
		{JobKey: "job-b", State: w.StateRunning},
	}
	m := discoveryModule(f, "alpha")
	m.discoverLongRunning(t.Context(), f, now)
	if len(f.jobs) != 1 || f.saves != 1 {
		t.Fatalf("declared line enrollment jobs=%d saves=%d", len(f.jobs), f.saves)
	}
	var created w.Job
	for _, j := range f.jobs {
		created = j
	}
	if created.ProbeKind != "extension_rpc" || created.ProbeTarget != "alpha" ||
		created.ProbeSpec.JobKey != "job-a" || created.SupervisorID != "bg" ||
		!created.Enabled || created.RequireCursorMove || created.ManagementMode != "managed" ||
		created.DedupKey == "" || !created.NextPollAt.Equal(now) {
		t.Fatalf("unexpected managed registration: %+v", created)
	}

	m.discoverNext = time.Time{}
	m.discoverLongRunning(t.Context(), f, now.Add(10*time.Minute))
	if len(f.jobs) != 1 || f.saves != 1 {
		t.Fatalf("duplicate enrollment jobs=%d saves=%d", len(f.jobs), f.saves)
	}

	probe := modeladapt.Registration(w.Job{ProbeKind: "extension_rpc", ProbeTarget: "alpha",
		ProbeSpec: w.ProbeSpec{JobKey: "job-disabled"}})
	disabled := w.Job{ID: "existing", DedupKey: probe.DedupKey, Enabled: false, Revision: 2}
	f.jobs[string(disabled.ID)] = disabled
	m.ensureLongRunningJob(t.Context(), f, f, "alpha", "job-disabled", "bg", now)
	if got := f.jobs[string(disabled.ID)]; got.Enabled || got.Revision != 2 {
		t.Fatalf("existing disabled row was changed: %+v", got)
	}
}

func TestLongRunningDiscoverySkipsUnroutableOwner(t *testing.T) {
	now := time.Date(2030, 2, 3, 11, 0, 0, 0, time.UTC)
	f := newReconcileFixture()
	f.profile = ownerProfile{}
	f.fixture.snapshots = []w.JobSnapshot{{JobKey: "job-a", State: w.StateRunning, LongRunning: true}}
	m := discoveryModule(f, "alpha")
	m.discoverLongRunning(t.Context(), f, now)
	if len(f.jobs) != 0 || f.saves != 0 {
		t.Fatalf("unroutable line was enrolled: jobs=%d saves=%d", len(f.jobs), f.saves)
	}
}

func TestDiscoveryLateBindingAndInvalidKeys(t *testing.T) {
	f := newReconcileFixture()
	var b Binding
	m := WithExtensions(f, f, &b)
	now := time.Now()
	m.discoverLongRunning(t.Context(), f, now)
	if !m.discoverNext.IsZero() || m.rates == nil {
		t.Fatal("unbound scan consumed interval or tracker missing")
	}
	f.fixture.snapshots = []w.JobSnapshot{{JobKey: "bad|key", LongRunning: true}, {JobKey: " padded", LongRunning: true}, {JobKey: "valid", LongRunning: true}}
	b.Bind(&discoveryFleet{reconcileFixture: f, providers: []string{"alpha"}})
	m.discoverLongRunning(t.Context(), f, now.Add(time.Second))
	if len(f.jobs) != 1 {
		t.Fatalf("jobs: %+v", f.jobs)
	}
	for _, j := range f.jobs {
		if j.ProbeSpec.JobKey != "valid" {
			t.Fatal("invalid job key admitted")
		}
	}
}
