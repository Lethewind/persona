package schedule

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/spaceprofile/spaceprofileadapt"
	"github.com/nwverse/persona/server/internal/modapi"
)

type testSlotConsumer struct {
	occurrences []modapi.ScheduleOccurrence
	err         error
}

func (c *testSlotConsumer) DispatchSchedule(_ context.Context, occ modapi.ScheduleOccurrence) error {
	c.occurrences = append(c.occurrences, occ)
	return c.err
}

func ownedSpec(key string) modapi.OwnedTaskSpec {
	return modapi.OwnedTaskSpec{
		Slot:         "okr-collection",
		Key:          key,
		Direction:    "dir-1",
		Tenure:       "tenure-1",
		Title:        "OKR collection",
		Repeat:       RepeatInterval,
		EveryMinutes: 60,
	}
}

func TestOwnedTaskLifecycleIsExactAndDisabledFirst(t *testing.T) {
	ctx := t.Context()
	c, _, _ := newBusyScheduleHarness(t, "unused")

	first, err := c.EnsureOwnedTask(ctx, "task-workspace", ownedSpec("b/dir/tenure"))
	if err != nil {
		t.Fatal(err)
	}
	if first.Enabled {
		t.Fatal("owned task must be created disabled")
	}
	if first.Owner == nil || first.Owner.Key != "b/dir/tenure" || first.Owner.Module != "task-workspace" ||
		first.Owner.Generation != 1 || first.Owner.Tenure != "tenure-1" || first.Owner.Direction != "dir-1" {
		t.Fatalf("owner marker = %+v", first.Owner)
	}
	if first.At.IsZero() {
		t.Fatal("interval task needs a next run cursor even while disabled")
	}

	again, err := c.EnsureOwnedTask(ctx, "task-workspace", ownedSpec("b/dir/tenure"))
	if err != nil || again.ID != first.ID {
		t.Fatalf("EnsureTask must be idempotent: %+v %v", again, err)
	}

	armed, err := c.SetOwnedTaskEnabled(ctx, "task-workspace", "b/dir/tenure", true)
	if err != nil || !armed.Enabled {
		t.Fatalf("arm: %+v %v", armed, err)
	}
	// Arming sets the next run from now, never replaying the disabled window.
	if armed.At.Before(time.Now().Add(-time.Second)) {
		t.Fatalf("armed cursor in the past: %v", armed.At)
	}

	if err := c.RetireOwnedTask(ctx, "task-workspace", "b/dir/tenure", modapi.OwnedScheduleID(first.ID)); err != nil {
		t.Fatal(err)
	}
	off, ok, err := c.OwnedTask(ctx, "task-workspace", "b/dir/tenure")
	if err != nil || !ok || off.Enabled {
		t.Fatalf("retire did not disable: ok=%v off=%+v err=%v", ok, off, err)
	}

	if text := c.DescribeScheduleScope(ctx, "", spaceprofileadapt.DefaultScope("")); strings.Contains(text, first.ID) || !strings.Contains(text, "- (none)") {
		t.Fatalf("retired owned task should be invisible: %s", text)
	}

	// A wrong task id must not retire the binding.
	if err := c.RetireOwnedTask(ctx, "task-workspace", "b/dir/tenure", "ot_other"); !errors.Is(err, ErrOwnedTask) {
		t.Fatalf("wrong identity retire = %v, want ErrOwnedTask", err)
	}
	// Another module cannot address the key.
	if _, ok, err := c.OwnedTask(ctx, "other-module", "b/dir/tenure"); err != nil || ok {
		t.Fatalf("other module saw the binding: ok=%v err=%v", ok, err)
	}
}

func TestGenericTaskAPIsIgnoreOwnedTask(t *testing.T) {
	ctx := t.Context()
	c, _, _ := newBusyScheduleHarness(t, "unused")
	task, err := c.EnsureOwnedTask(ctx, "task-workspace", ownedSpec("b/k"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.SetOwnedTaskEnabled(ctx, "task-workspace", "b/k", true); err != nil {
		t.Fatal(err)
	}

	if views := c.TaskViews(ctx); len(views) != 0 {
		t.Fatalf("owned task leaked into TaskViews: %+v", views)
	}

	if deleted, err := c.DeleteTask(ctx, task.ID); err != nil || deleted {
		t.Fatalf("generic delete owned: deleted=%v err=%v", deleted, err)
	}
	if _, err := c.RunTaskNow(ctx, task.ID, time.Now()); !errors.Is(err, errTaskNotFound) {
		t.Fatalf("generic run owned = %v, want not found", err)
	}
	if _, err := c.ChangeNextSkip(ctx, task.ID, time.Now(), "token", false); err != nil &&
		!errors.Is(err, errSkipNextGone) && !errors.Is(err, ErrScheduleSave) {
		t.Fatalf("skip owned = %v, want gone or unsupported-store", err)
	}
}

// TestModuleOwnerTaskIsFrozenBeforeAnyDispatchMode asserts PR A isolation: a
// task carrying the top-level owner marker never reaches the owned-slot
// consumer or the script executor through the generic attempt entry, and the
// result carries no run record. The Core owned-schedule port itself stays for
// a later change; its module-scoped entry points are covered separately.
func TestModuleOwnerTaskIsFrozenBeforeAnyDispatchMode(t *testing.T) {
	ctx := t.Context()
	c, _, _ := newBusyScheduleHarness(t, "unused")
	task, err := c.EnsureOwnedTask(ctx, "task-workspace", ownedSpec("b/k"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.SetOwnedTaskEnabled(ctx, "task-workspace", "b/k", true); err != nil {
		t.Fatal(err)
	}

	consumer := &testSlotConsumer{}
	c.SetOwnedSlotResolver(func(Task) (modapi.ScheduleConsumer, error) { return consumer, nil })

	now := time.Now().UTC()
	result := c.runTaskOnce(task, now, now, false, false, 0, nil)
	if !result.handled || result.err != nil {
		t.Fatalf("frozen task returns an empty handled result: handled=%v err=%v", result.handled, result.err)
	}
	if result.run.ID != "" || result.run.Status != "" {
		t.Fatalf("frozen task must not produce a run record: %+v", result.run)
	}
	if len(consumer.occurrences) != 0 {
		t.Fatalf("owned consumer called %d times for a frozen task", len(consumer.occurrences))
	}
}
