package briefingadapt

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
)

type setupOverrideTasks struct {
	*fakeTasks
	onSetupFor func(ctx context.Context, now time.Time, loc *time.Location, lang, web string) *modapi.BriefSetup
}

func (f *setupOverrideTasks) SetupFor(ctx context.Context, now time.Time, loc *time.Location, lang, web string) *modapi.BriefSetup {
	if f.onSetupFor != nil {
		return f.onSetupFor(ctx, now, loc, lang, web)
	}
	return f.fakeTasks.SetupFor(ctx, now, loc, lang, web)
}

func TestPrepareDegradesSetupOnTimeoutWithoutCancellingParent(t *testing.T) {
	prevTimeout := setupTimeout
	setupTimeout = 30 * time.Millisecond
	t.Cleanup(func() { setupTimeout = prevTimeout })

	h := newFakeHost(t)
	var seenDeadline bool
	var seenTimeoutErr error
	tasks := &setupOverrideTasks{
		fakeTasks: h.tasks,
		onSetupFor: func(ctx context.Context, _ time.Time, _ *time.Location, _, _ string) *modapi.BriefSetup {
			deadline, ok := ctx.Deadline()
			seenDeadline = ok && time.Until(deadline) <= 2*setupTimeout
			<-ctx.Done()
			seenTimeoutErr = ctx.Err()
			// Return a non-nil block after expiration to verify Prepare still degrades f.Setup to nil.
			return &modapi.BriefSetup{
				Week:        "2026-W50",
				Suggestions: []modapi.BriefSetupSuggestion{{ID: "delegate", Text: "example"}},
			}
		},
	}
	r := New(testResolve, h.t.Logf, tasks, h.todos, h.inbox, h.later, h.dayRecap, h.schedule, h.feed, h.delivery, h.prompts)

	parentCtx, cancelParent := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancelParent()

	now := time.Now().UTC()
	task := modapi.BriefTaskInfo{ID: "morning", Label: "Morning Briefing", Facts: true}
	text, skipped, prepared := r.Prepare(parentCtx, task, now, nil)

	if !seenDeadline {
		t.Fatal("SetupFor did not receive a bounded child deadline")
	}
	if seenTimeoutErr != context.DeadlineExceeded {
		t.Fatalf("SetupFor context error = %v, want %v", seenTimeoutErr, context.DeadlineExceeded)
	}
	if parentCtx.Err() != nil {
		t.Fatalf("parent dispatch context was cancelled by SetupFor timeout: %v", parentCtx.Err())
	}
	if skipped || !prepared || text == "" {
		t.Fatalf("Prepare = (textLen=%d, skipped=%v, prepared=%v), want prepared briefing without skipping", len(text), skipped, prepared)
	}
	run := r.ofTask(task.ID)
	if run == nil || run.Facts == nil {
		t.Fatal("expected prepared BriefRun facts to be stored")
	}
	if run.Facts.Setup != nil {
		t.Fatalf("expected timed-out SetupFor to degrade to nil Setup, got %+v", run.Facts.Setup)
	}
}

func TestPreparePreservesSetupWhenWithinBudget(t *testing.T) {
	prevTimeout := setupTimeout
	setupTimeout = time.Second
	t.Cleanup(func() { setupTimeout = prevTimeout })

	h := newFakeHost(t)
	want := &modapi.BriefSetup{
		Week:        "2026-W50",
		Suggestions: []modapi.BriefSetupSuggestion{{ID: "delegate", Text: "Enable delegate"}},
	}
	h.tasks.setup = want
	r := newRunner(h)

	now := time.Now().UTC()
	task := modapi.BriefTaskInfo{ID: "morning", Label: "Morning Briefing", Facts: true}
	text, skipped, prepared := r.Prepare(t.Context(), task, now, nil)
	if skipped || !prepared || text == "" {
		t.Fatalf("Prepare = (textLen=%d, skipped=%v, prepared=%v), want prepared briefing", len(text), skipped, prepared)
	}
	run := r.ofTask(task.ID)
	if run == nil || run.Facts == nil || run.Facts.Setup == nil || run.Facts.Setup.Week != want.Week {
		t.Fatalf("expected Setup block to be preserved, got %+v", run)
	}
}
