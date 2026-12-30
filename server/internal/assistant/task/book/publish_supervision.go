package book

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/freshness"
	"github.com/nwverse/persona/server/internal/db"
)

// PublishSupervision applies a successful non-closing write under the book lock.
// The storeless path advances once, including when this write cleared a failed start.
func (t *Todo) PublishSupervision(v *Supervision, guard db.TodoSupervisionGuard, direction *string, committed *int64, at time.Time) {
	next := v.Clone()
	if t.Supervision != nil {
		next.Progress = OwnCopy(t.Supervision.Progress)
	}
	if direction != nil && (!guard.DirectionIfEmpty || t.DirectionID == "") {
		t.DirectionID, t.DirectionStored = *direction, true
	}
	t.Supervision = next
	if guard.ExternalRun != nil {
		t.ExternalRun = freshness.CloneExternalRun(&guard.ExternalRun.Next)
		t.UpdatedAt = at
	}
	if committed == nil {
		t.StateRevision++
	} else {
		t.StateRevision = max(t.StateRevision, *committed)
	}
}
