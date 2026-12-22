package dispatchwaitpg

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/dispatch/dispatchwait"
	"github.com/nwverse/persona/server/internal/assistant/dispatch/dispatchwaitwire"
)

// HandleBackgroundCompletion is the hub completion-path adapter. The existing background-job
// completion notification (bgjob StateCompleted / JobSignal) calls it with the task fact. A
// completion event may carry no deterministic wait key, so the store resolves the newest open
// wait registered for (background_task, task id). It is idempotent: the stable SourceEventID and
// the durable outcome fence make a repeated completion return Woke=false.
func HandleBackgroundCompletion(ctx context.Context, svc *dispatchwait.Service, store *Store,
	c dispatchwaitwire.BackgroundCompletion,
) (*dispatchwait.ResumeResult, error) {
	ev := dispatchwait.BackgroundEvent(c, time.Now().UTC())
	if ev.Key == "" && ev.WaitID == "" && c.TaskID != "" {
		rec, err := store.FindOpenByCondition(ctx, dispatchwait.KindBackground, string(c.TaskID))
		if err != nil {
			if !errors.Is(err, dispatchwait.ErrNotFound) {
				return nil, err
			}
			// A repeated completion after the unique hit must resolve to the terminal record so
			// Resume reports Duplicate rather than failing the callback lookup.
			rec, err = store.FindLatestByCondition(ctx, dispatchwait.KindBackground, string(c.TaskID))
			if err != nil {
				return nil, err
			}
		}
		ev.Key = rec.Key
		ev.WaitID = rec.WaitID
		if ev.Generation == 0 {
			ev.Generation = rec.Generation
		}
	}
	return svc.Resume(ctx, ev)
}
