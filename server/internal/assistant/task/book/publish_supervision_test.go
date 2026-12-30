package book

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"pgregory.net/rapid"
)

func TestPublishSupervisionKeepsNewerProgress(t *testing.T) {
	task := Todo{StateRevision: 4, Supervision: &Supervision{Progress: &TaskProgress{Kind: "done"}}}
	old := int64(3)
	task.PublishSupervision(&Supervision{State: ReviewNeedsUser}, db.TodoSupervisionGuard{}, nil, &old, time.Now())
	if task.StateRevision != 4 || task.Supervision.Progress == nil || task.Supervision.Progress.Kind != "done" {
		t.Fatalf("lost progress or revision: %+v", task)
	}
}

func TestPublishSupervisionRevision(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		before := rapid.Int64Range(0, 1<<50).Draw(rt, "before")
		task := Todo{StateRevision: before}
		var committed *int64
		want := before + 1
		if rapid.Bool().Draw(rt, "persisted") {
			value := rapid.Int64Range(0, 1<<50).Draw(rt, "committed")
			committed = &value
			want = max(before, value)
		}
		state := rapid.SampledFrom([]string{ReviewParked, ReviewNeedsUser, ReviewUserCheck, ReviewRework, ReviewPending}).Draw(rt, "state")
		task.PublishSupervision(&Supervision{State: state}, db.TodoSupervisionGuard{}, nil, committed, time.Now())
		if task.StateRevision != want || task.Supervision.State != state {
			rt.Fatalf("revision=%d want %d state=%s", task.StateRevision, want, task.Supervision.State)
		}
	})
}
