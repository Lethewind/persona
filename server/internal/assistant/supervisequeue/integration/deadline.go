// Package integration holds the supervisequeue tests that import the assistant package. They live here, not in supervisequeue, so
// building supervisequeue's own tests does not compile the assistant package a second time: the assistant depends on supervisequeue,
// and Go recompiles everything that depends on a package whose in-package tests change it.
//
//persona:layer testkit
package integration

import (
	"strings"
	"testing"
	"time"
)

// Deadline exercises the real service through the root test's private operations.
type Deadline struct {
	Edit   func(*time.Time)
	Watch  func(time.Time) []Wake
	Follow func(time.Time)
	State  func(string, time.Time)
}

type Wake struct {
	Kind, Key, Detail, To string
	Holds                 func() bool
}

func (d Deadline) expect(t *testing.T, at time.Time, kind string) Wake {
	t.Helper()
	got := d.Watch(at)
	if kind == "" && len(got) == 0 {
		return Wake{}
	}
	if len(got) != 1 || got[0].Kind != kind {
		t.Fatalf("at %v expected %q, got %+v", at, kind, got)
	}
	return got[0]
}

func (d Deadline) CheckCycle(t *testing.T, grace time.Duration) {
	start := time.Now()
	due := start.Add(10 * time.Minute)
	d.Edit(&due)
	d.expect(t, start.Add(5*time.Minute), "")
	first := d.expect(t, start.Add(20*time.Minute), "stuck")
	if !strings.HasPrefix(first.Key, "overdue@") || !strings.Contains(first.Detail, "past its due time") || first.To != "conv_lead" {
		t.Fatalf("wrong deadline wake: %+v", first)
	}
	d.expect(t, start.Add(25*time.Minute), "")
	up := d.expect(t, start.Add(21*time.Minute+grace), "stuck_escalated")
	if up.To != "conv1" {
		t.Fatalf("wrong escalation: %+v", up)
	}
	d.expect(t, start.Add(54*time.Minute), "")
	// Its supervisor moves the deadline: nothing more until that one passes.
	future := start.Add(3 * time.Hour)
	d.Edit(&future)
	d.expect(t, start.Add(55*time.Minute), "")
	if first.Holds() {
		t.Fatal("old deadline still held")
	}
	// Its supervisor follows the task up before the new deadline, which keeps the hour-long causes quiet, so the
	// new deadline is what is told.
	d.Follow(start.Add(150 * time.Minute))
	d.expect(t, start.Add(170*time.Minute), "")
	if second := d.expect(t, start.Add(185*time.Minute), "stuck"); second.Key == first.Key {
		t.Fatal("reused deadline key")
	}
}

func (d Deadline) CheckEdits(t *testing.T) {
	now := time.Now()
	past := now.Add(-time.Hour)
	d.Edit(&past)
	first := d.expect(t, now, "stuck")
	earlier := past.Add(-time.Hour)
	d.Edit(&earlier)
	d.expect(t, now.Add(time.Minute), "")
	if !first.Holds() {
		t.Fatal("shortening lost the wake")
	}
	future := now.Add(5 * time.Minute)
	d.Edit(&future)
	if first.Holds() {
		t.Fatal("postponement left a pending wake")
	}
	second := d.expect(t, future, "stuck")
	if first.Key == second.Key {
		t.Fatal("deadline at the exact boundary did not start a new cycle")
	}
	d.Edit(nil)
	d.expect(t, future.Add(time.Minute), "")
	if second.Holds() {
		t.Fatal("cleared deadline still delivers")
	}
}

func CheckDeadlineHolds(t *testing.T, newTask func(*testing.T) Deadline) {
	for _, state := range []string{"parked", "needs_user", "user_check", "closed", "cancelled", "card", "decision", "wait"} {
		t.Run(state, func(t *testing.T) {
			d := newTask(t)
			now := time.Now()
			past := now.Add(-time.Minute)
			d.Edit(&past)
			wake := d.expect(t, now, "stuck")
			d.State(state, now)
			if wake.Holds() {
				t.Fatalf("held wake survived %s", state)
			}
			d.expect(t, now.Add(30*time.Minute), "")
			d.expect(t, now.Add(3*time.Hour), "")
		})
	}
}

func (d Deadline) CheckWorker(t *testing.T) {
	now := time.Now()
	due := now.Add(-time.Hour)
	d.Edit(&due)
	d.State("working", now)
	first := d.expect(t, now, "stuck")
	d.State("progress", now.Add(time.Minute))
	d.expect(t, now.Add(2*time.Minute), "")
	if !first.Holds() {
		t.Fatal("worker activity discarded a supervisor reminder")
	}
	d.expect(t, now.Add(31*time.Minute), "stuck_escalated")
	d.State("stopped", now.Add(32*time.Minute))
	stopped := d.expect(t, now.Add(93*time.Minute), "stuck")
	if !strings.HasPrefix(stopped.Key, "stopped@") {
		t.Fatalf("stopped worker masked: %+v", stopped)
	}
}

type PlanReceipt struct {
	Text, ID string
	DueAt    *time.Time
}

func CheckPlanDeadlines(t *testing.T, autoDueMin time.Duration, plan func(map[string]any) PlanReceipt, create func(time.Time) string) {
	// No due: twice the 30-minute estimate is under the floor, so two hours from the start.
	before := time.Now()
	todo := plan(map[string]any{"title": "sample auto deadline"})
	after := time.Now()
	if todo.DueAt == nil || todo.DueAt.Before(before.Add(autoDueMin).Add(-time.Minute)) || todo.DueAt.After(after.Add(autoDueMin)) {
		t.Fatalf("auto due = %v, want about %s after the start", todo.DueAt, autoDueMin)
	}
	if !strings.Contains(todo.Text, "Task 1 due: ") || !strings.Contains(todo.Text, "(auto: twice the 30-minute estimate") {
		t.Fatalf("receipt does not tell the auto deadline:\n%s", todo.Text)
	}

	// An explicit due wins.
	want := time.Now().Add(5 * time.Hour).UTC().Truncate(time.Second)
	todo = plan(map[string]any{"title": "sample explicit deadline", "due": want.Format(time.RFC3339)})
	if todo.DueAt == nil || !todo.DueAt.Equal(want) {
		t.Fatalf("explicit due = %v, want %s", todo.DueAt, want)
	}
	if !strings.Contains(todo.Text, "(as given") {
		t.Fatalf("receipt does not tell the given deadline:\n%s", todo.Text)
	}

	// A task on a to-do that has a deadline keeps it.
	kept := time.Now().Add(30 * time.Hour).UTC().Truncate(time.Second)
	held := create(kept)
	todo = plan(map[string]any{"title": "sample kept deadline", "todo_id": held})
	if todo.ID != held || todo.DueAt == nil || !todo.DueAt.Equal(kept) {
		t.Fatalf("reused to-do %s due = %v, want its own %s", todo.ID, todo.DueAt, kept)
	}
	if !strings.Contains(todo.Text, "(kept from its to-do)") {
		t.Fatalf("receipt does not tell the kept deadline:\n%s", todo.Text)
	}
}

func CheckDeadlineRelay(t *testing.T, floor func() time.Time, release func(), restore func(), restart func(), deliver func() bool) {
	t.Helper()
	first := floor()
	if !first.After(time.Now()) {
		t.Fatal("busy supervisor lost the retry floor")
	}
	release()
	if !floor().IsZero() {
		t.Fatal("turn release left a durable timer")
	}
	restore()
	next := floor()
	if !next.After(first) {
		t.Fatal("merging a stronger hold did not advance the retry floor")
	}
	restart()
	if got := floor(); !got.Equal(next) {
		t.Fatalf("restored floor %v, want %v", got, next)
	}
	if !deliver() {
		t.Fatal("decision did not reach idle main with background holding enabled")
	}
}
